package fab

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// An input is committed before anything can act on it. Only the active
// turn changes: its output is the last observed public message sequence,
// not a transcript, an engine ID or a list of commands to perform.
const conversationsSchema = `
CREATE TABLE IF NOT EXISTS conversation_turns (
	id          TEXT NOT NULL,
	turn        INTEGER NOT NULL,
	title       TEXT NOT NULL,
	model       TEXT NOT NULL,
	updated_at  TEXT NOT NULL,
	state       TEXT NOT NULL,
	input       TEXT NOT NULL,
	output      TEXT NOT NULL DEFAULT '[]',
	handle      TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (id, turn)
);
CREATE UNIQUE INDEX IF NOT EXISTS conversation_busy ON conversation_turns(id)
	WHERE state IN ('running','waiting','paused');
CREATE INDEX IF NOT EXISTS conversation_recent ON conversation_turns(updated_at DESC,id,turn DESC);
CREATE TABLE IF NOT EXISTS conversation_settings (
	id       TEXT PRIMARY KEY,
	pinned   INTEGER NOT NULL,
	archived INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS conversation_proposals (
	seq INTEGER PRIMARY KEY,
	conversation TEXT NOT NULL,
	target TEXT NOT NULL,
	pending INTEGER NOT NULL,
	record TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS one_pending ON conversation_proposals(conversation,target) WHERE pending;
CREATE INDEX IF NOT EXISTS proposal_history ON conversation_proposals(conversation,target);
`

var errBusy = errors.New("conversation is busy or not in the requested state")

type threadSettings struct {
	Pinned   bool `json:"pinned"`
	Archived bool `json:"archived"`
}

type threadSummary struct {
	threadSettings
	ID           string `json:"id"`
	Title        string `json:"title"`
	Model        string `json:"model"`
	State        string `json:"state"`
	UpdatedAt    string `json:"updatedAt"`
	LastFailedAt string `json:"-"` // unchanged by proposal review or a resume
	Pending      int    `json:"pending"`
}

func (s threadSummary) active() bool {
	return s.State == "running" || s.State == "waiting" || s.State == "paused"
}

type turn struct {
	Images []ImageRef
	threadSummary
	Number        int
	Input, Handle string
	Failure       string
	Output        []AgentMessage
	Followups     []followup
	// Only for replay. nil means the input and output suffice.
	ModelContext []AgentMessage `json:"-"`
}

// A send intent is durable before calling the mailbox. An empty ref means
// the outcome is unknown, never an instruction to dispatch on restart.
type followup struct {
	Text      string `json:"text"`
	Ref       string `json:"ref"`
	After     int    `json:"after,omitempty"`     // number already confirmed before dispatch
	Interrupt string `json:"interrupt,omitempty"` // requested or interrupted
	Header    string `json:"header,omitempty"`    // separate content block; absent on legacy sends
}

// Only mark sends absent from Dagger's committed dialogue. A send can be
// consumed between the interrupt request and our next observation.
func (x turn) markOutstanding(from, to string) bool {
	changed := false
	for _, m := range x.outstanding() {
		f := &x.Followups[m.SendIndex-1]
		if f.Interrupt == from {
			f.Interrupt = to
			changed = true
		}
	}
	return changed
}

// These rows are display-only, never part of replay or the live cursor.
func (x turn) outstanding() []AgentMessage {
	seen := map[int]bool{}
	for _, m := range x.Output {
		seen[m.SendIndex] = true
	}
	var pending []AgentMessage
	for i, f := range x.Followups {
		if !seen[i+1] {
			m := textMessage("USER", f.Text)
			m.SendIndex = i + 1
			m.Ref, m.SendState = f.Ref, "pending"
			switch {
			case f.Interrupt == "interrupted" && f.Ref != "":
				m.SendState = "interrupted"
			case f.Interrupt != "" || f.Ref == "" || !x.active():
				m.SendState = "uncertain"
			}
			pending = append(pending, m)
		}
	}
	return pending
}

type thread []turn

func (t thread) latest() turn { return t[len(t)-1] }

func textMessage(role, text string) AgentMessage {
	return AgentMessage{Role: role, Text: text, Blocks: []MessageBlock{{Kind: "TEXT", Text: text}}}
}

type threadDetail struct {
	Conversation threadSummary    `json:"conversation"`
	Messages     []AgentMessage   `json:"messages"`
	Proposals    []proposal       `json:"proposals"`
	Related      []discussionLink `json:"related"`
	Error        string           `json:"error,omitempty"`
}

func (t thread) detail() threadDetail {
	return t.project(nil, nil, nil)
}

func (t thread) project(paths formerPaths, objects map[string]discussionLink, ps []proposal) threadDetail {
	d := threadDetail{Conversation: t.latest().threadSummary, Related: []discussionLink{}}
	for _, x := range t {
		// Only the replay copy needs signatures and private prompt payloads.
		x.Output = slices.Clone(x.Output)
		for i, msg := range x.Output {
			x.Output[i].Blocks = slices.Clone(msg.Blocks)
			for j := range x.Output[i].Blocks {
				x.Output[i].Blocks[j].Signature = ""
			}
		}
		calls := x.calls(paths)
		for _, call := range calls {
			call.display(objects)
		}
		if objects != nil {
			d.Related = append(d.Related, x.related(paths, objects, ps, calls)...)
		}
		input := textMessage("USER", x.Input)
		input.Images = x.Images
		input.TurnState = x.State
		d.Messages = append(d.Messages, input)
		pending := x.outstanding()
		for _, msg := range x.Output {
			// An uncertain attempt may precede a later confirmed send.
			for len(pending) > 0 && pending[0].SendIndex < msg.SendIndex {
				d.Messages = append(d.Messages, pending[0])
				pending = pending[1:]
			}
			d.Messages = append(d.Messages, msg)
		}
		d.Messages = append(d.Messages, pending...)
	}
	switch d.Conversation.State {
	case "interrupted":
		d.Error = "The chief was interrupted. Actions may have taken effect. Check before asking again."
	case "failed":
		d.Error = t.latest().Failure
		if d.Error == "" {
			d.Error = "The turn failed."
		}
	}
	return d
}

// Keep organization independent of checkpoints and new turns. A missing
// field leaves that choice alone, including when another tab just changed it.
func (s *Store) organizeThread(ctx context.Context, id string, pinned, archived *bool) (threadSettings, error) {
	var out threadSettings
	err := s.db.QueryRowContext(ctx, `INSERT INTO conversation_settings (id,pinned,archived)
		SELECT ?1,COALESCE(?2,0),COALESCE(?3,0) WHERE EXISTS (SELECT 1 FROM conversation_turns WHERE id=?1)
		ON CONFLICT(id) DO UPDATE SET pinned=COALESCE(?2,pinned), archived=COALESCE(?3,archived)
		RETURNING pinned,archived`, id, pinned, archived).Scan(&out.Pinned, &out.Archived)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return out, err
}

// Search and worker recovery need the full activity order, including archives.
func (s *Store) threads(ctx context.Context) ([]threadSummary, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,title,model,state,updated_at,last_failed_at,
		(SELECT count(*) FROM conversation_proposals WHERE conversation=t.id AND pending),
		COALESCE(pinned,0),COALESCE(archived,0)
		FROM conversation_turns AS t LEFT JOIN conversation_settings USING(id)
		WHERE turn=(SELECT MAX(turn) FROM conversation_turns WHERE id=t.id) ORDER BY updated_at DESC,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []threadSummary{}
	for rows.Next() {
		var c threadSummary
		if err := rows.Scan(&c.ID, &c.Title, &c.Model, &c.State, &c.UpdatedAt, &c.LastFailedAt, &c.Pending, &c.Pinned, &c.Archived); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

func (s *Store) thread(ctx context.Context, id string) (thread, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT title,model,state,updated_at,turn,input,handle,output,failure,last_failed_at,followups,images,
		COALESCE(pinned,0),COALESCE(archived,0),model_context
		FROM conversation_turns LEFT JOIN conversation_settings USING(id) WHERE id=? ORDER BY turn`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var history thread
	for rows.Next() {
		var x turn
		var raw, sends, images string
		x.ID = id
		var snapshot []byte
		if err := rows.Scan(&x.Title, &x.Model, &x.State, &x.UpdatedAt, &x.Number, &x.Input, &x.Handle, &raw, &x.Failure, &x.LastFailedAt, &sends, &images, &x.Pinned, &x.Archived, &snapshot); err != nil {
			return nil, err
		}
		if snapshot != nil {
			if err := json.Unmarshal(snapshot, &x.ModelContext); err != nil {
				return nil, err
			}
		}
		if err := json.Unmarshal([]byte(images), &x.Images); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(sends), &x.Followups); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &x.Output); err != nil {
			return nil, err
		}
		history = append(history, x)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(history) == 0 {
		return nil, ErrNotFound
	}
	return history, nil
}

// Persist runtime ownership in the opaque ID. rand.Text uses base32, so
// real IDs cannot have the demo prefix even when both share a database.
const demoPrefix = "demo-"

func (s *Store) accept(ctx context.Context, id, text, model string, demo bool, uploads ...ImageUpload) (string, error) {
	if id != "" && strings.HasPrefix(id, demoPrefix) != demo {
		return "", ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var n int
	var title, state string
	if id == "" {
		id = rand.Text()
		if demo {
			id = demoPrefix + id
		}
		runes := []rune(strings.Join(strings.Fields(text), " "))
		title = string(runes[:min(len(runes), 80)])
	} else {
		err = tx.QueryRowContext(ctx, `SELECT turn,title,model,state FROM conversation_turns WHERE id=? ORDER BY turn DESC LIMIT 1`, id).Scan(&n, &title, &model, &state)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		if err != nil {
			return "", err
		}
		if (threadSummary{State: state}).active() {
			return "", errBusy
		}
	}
	refs, err := storeImages(ctx, tx, uploads)
	if err != nil {
		return "", err
	}
	images, _ := json.Marshal(refs)
	_, err = tx.ExecContext(ctx, `INSERT INTO conversation_turns(id,turn,title,model,updated_at,state,input,images) VALUES(?,?,?,?,?,'running',?,?)`, id, n+1, title, model, now(), text, string(images))
	if err != nil {
		return "", err
	}
	return id, tx.Commit()
}

// The latest turn supplies both views and the title inherited by accept.
// Checkpoints never write the title, even if the worker saw an older one.
func (s *Store) renameThread(ctx context.Context, id, title string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE conversation_turns SET title=?
		WHERE id=? AND turn=(SELECT MAX(turn) FROM conversation_turns WHERE id=?)`, title, id, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Commit before resuming: recovery observes, never retries on its own.
// The last seed prompt is new authority. Once the chief has made progress
// or received corrections, never put the opener after them again.
func (s *Store) retryTurn(ctx context.Context, x turn, resume bool) error {
	args := []any{now()}
	query := `UPDATE conversation_turns SET updated_at=?,state='running',failure='',completed_at=NULL`
	if !resume {
		input := x.Input
		if len(x.Output) > 0 {
			input = "Continue the failed turn from where it stopped. Follow my latest instructions, including corrections and cancellations. Check uncertain outcomes first and do not repeat completed actions."
		}
		query = `INSERT INTO conversation_turns(id,turn,title,model,updated_at,state,input,images)
			SELECT id,turn+1,title,model,?,'running',?,images FROM conversation_turns`
		args = append(args, input)
	}
	args = append(args, x.ID, x.Number, x.UpdatedAt, x.Handle, x.ID)
	res, err := s.db.ExecContext(ctx, query+` WHERE id=? AND turn=? AND state='failed' AND updated_at=?
		AND handle=? AND turn=(SELECT MAX(turn) FROM conversation_turns WHERE id=?)`, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errBusy
	}
	return nil
}

func (s *Store) checkpoint(ctx context.Context, x turn) error {
	if !x.active() && x.State != "failed" {
		x.Handle = ""
	}
	data, err := json.Marshal(x.Output)
	if err != nil {
		return err
	}
	sends, err := json.Marshal(x.Followups)
	if err != nil {
		return err
	}
	at := now()
	if x.State == "failed" {
		x.LastFailedAt = at
	}
	// Reviewing a proposal can advance updated_at long after a reply.
	var completed *string
	if !x.active() {
		completed = &at
	}
	var snapshot *string
	if x.State == "idle" && x.ModelContext != nil {
		b, err := json.Marshal(x.ModelContext)
		if err != nil {
			return err
		}
		snapshot = new(string(b))
	}
	res, err := s.db.ExecContext(ctx, `UPDATE conversation_turns SET output=?,state=?,handle=?,failure=?,last_failed_at=?,followups=?,updated_at=?,completed_at=?,model_context=?
		WHERE id=? AND turn=? AND state IN ('running','waiting','paused')`, string(data), x.State, x.Handle, x.Failure, x.LastFailedAt, string(sends), at, completed, snapshot, x.ID, x.Number)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errBusy
	}
	return nil
}
