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

var errUnpin = errors.New("this conversation already has a model; choose another one instead of the engine’s default")

type threadSettings struct {
	Pinned   bool `json:"pinned"`
	Archived bool `json:"archived"`
}

type threadSummary struct {
	threadSettings
	modelChoice
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	State        string     `json:"state"`
	UpdatedAt    string     `json:"updatedAt"`
	LastFailedAt string     `json:"-"` // unchanged by proposal review or a resume
	Pending      int        `json:"pending"`
	KeepGoing    bool       `json:"keepGoing"`
	Watching     int        `json:"watching"`        // active watches
	Automatic    bool       `json:"automatic"`       // fab, not the owner, started the latest turn
	Cause        *turnCause `json:"cause,omitempty"` // why, if it did
}

func (s threadSummary) active() bool {
	return s.State == "running" || s.State == "waiting" || s.State == "paused"
}

// The conversation's current choice, as columns of turn t and settings s.
// A turn's own columns record what it ran with and never change afterwards.
const currentChoice = `COALESCE(s.model,t.model),COALESCE(s.provider,t.provider),COALESCE(s.effort,t.effort)`

// Whether Keep going is on, how many watches are active, and what fab said
// in starting turn t, if it did.
const delegation = `EXISTS(SELECT 1 FROM conversation_grants g WHERE g.conversation=t.id AND g.off_at IS NULL),
	(SELECT count(*) FROM conversation_watches c WHERE c.conversation=t.id AND c.ended=''),t.event`

type turn struct {
	Images        []ImageRef
	threadSummary             // its modelChoice is what this turn ran with
	Current       modelChoice // the conversation's, for the next turn
	Number        int
	Input, Handle string
	Failure       string
	Output        []AgentMessage
	Followups     []followup
	Event         *fabEvent // what fab said, if it started the turn
}

// A send intent is durable before calling the mailbox. An empty ref means
// the outcome is unknown, never an instruction to dispatch on restart.
type followup struct {
	Text      string `json:"text"`
	Ref       string `json:"ref"`
	After     int    `json:"after,omitempty"`     // number already confirmed before dispatch
	Interrupt string `json:"interrupt,omitempty"` // requested or interrupted
	At        string `json:"at,omitempty"`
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
	Omitted      omittedCounts    `json:"omitted"`
	Messages     []AgentMessage   `json:"messages"`
	Proposals    []threadProposal `json:"proposals"`
	Related      []discussionLink `json:"related"`
	Error        string           `json:"error,omitempty"`
	Watches      []watch          `json:"watches"`
	Grants       []grantRecord    `json:"grants"` // of Keep going, oldest first
	// Workstreams are those that watches, Fab events and Keep going name,
	// said in chat or not, as they are now. One that is gone isn't here.
	Workstreams []discussionLink `json:"workstreams"`

	openers []int // the row each turn starts at
}

// Slot is a proposal's position among all the conversation's, so it stays
// the same whichever of them are returned.
type threadProposal struct {
	proposal
	draftHistory
	Slot    int  `json:"slot"`
	Earlier bool `json:"earlier,omitempty"` // drafted before the messages returned
}

func (t thread) detail() threadDetail {
	return t.project(nil, nil, nil)
}

func (t thread) project(paths formerPaths, objects map[string]discussionLink, ps []proposal) threadDetail {
	d := threadDetail{Conversation: t.latest().threadSummary, Related: []discussionLink{}}
	d.Conversation.modelChoice = t.latest().Current
	live := map[string]*toolActivity{} // where each question can be answered
	for _, x := range t {
		// Only the replay copy needs signatures, private prompt payloads
		// and what a compaction left in context.
		x.Output = slices.Clone(x.Output)
		for i, msg := range x.Output {
			if msg.Role == summaryRole {
				x.Output[i] = AgentMessage{Role: summaryRole, Blocks: []MessageBlock{}}
				continue
			}
			x.Output[i].Compacted = false
			x.Output[i].Blocks = slices.Clone(msg.Blocks)
			for j := range x.Output[i].Blocks {
				x.Output[i].Blocks[j].Signature = ""
			}
		}
		calls := x.calls(paths)
		for _, call := range calls {
			call.display(objects)
		}
		placeProposals(x.Number, calls, ps)
		placeQuestions(x.Number, paths, calls, ps, live)
		if objects != nil {
			d.Related = append(d.Related, x.related(paths, objects, ps, calls)...)
		}
		input := textMessage("USER", x.Input)
		input.Images = x.Images
		input.TurnState, input.Event = x.State, x.Event
		d.openers = append(d.openers, len(d.Messages))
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

// Record the route the engine resolved for a turn about to start, and keep
// the conversation on it. Effort stays the owner's override.
func (s *Store) pinModel(ctx context.Context, x turn) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE conversation_turns SET model=?,provider=? WHERE id=? AND turn=?`, x.Model, x.Provider, x.ID, x.Number); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_settings(id,pinned,archived,model,provider) VALUES(?,0,0,?,?)
		ON CONFLICT(id) DO UPDATE SET model=excluded.model,provider=excluded.provider`, x.ID, x.Model, x.Provider); err != nil {
		return err
	}
	return tx.Commit()
}

// Change what the next turn runs with. A failed turn's retained agent has
// the old model, so forget it: Retry then starts a new turn. The caller
// releases the returned turn's session, if any.
func (s *Store) chooseModel(ctx context.Context, id string, choice modelChoice) (*turn, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	x := turn{threadSummary: threadSummary{ID: id}}
	err = tx.QueryRowContext(ctx, `SELECT turn,state,handle,`+currentChoice+`
		FROM conversation_turns t LEFT JOIN conversation_settings s USING(id) WHERE id=? ORDER BY turn DESC LIMIT 1`, id).
		Scan(&x.Number, &x.State, &x.Handle, &x.Current.Model, &x.Current.Provider, &x.Current.Effort)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if x.active() {
		return nil, errBusy
	}
	if choice.Model == "" && x.Current.Model != "" {
		return nil, errUnpin
	}
	if choice == x.Current {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_settings(id,pinned,archived,model,provider,effort) VALUES(?,0,0,?,?,?)
		ON CONFLICT(id) DO UPDATE SET model=excluded.model,provider=excluded.provider,effort=excluded.effort`,
		id, choice.Model, choice.Provider, choice.Effort); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE conversation_turns SET handle='' WHERE id=? AND turn=?`, id, x.Number); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil || x.Handle == "" {
		return nil, err
	}
	return &x, nil
}

// Search and worker recovery need the full activity order, including archives.
func (s *Store) threads(ctx context.Context) ([]threadSummary, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,title,`+currentChoice+`,state,updated_at,last_failed_at,
		(SELECT count(*) FROM conversation_proposals WHERE conversation=t.id AND pending),
		COALESCE(pinned,0),COALESCE(archived,0),`+delegation+`
		FROM conversation_turns AS t LEFT JOIN conversation_settings AS s USING(id)
		WHERE turn=(SELECT MAX(turn) FROM conversation_turns WHERE id=t.id) ORDER BY updated_at DESC,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []threadSummary{}
	for rows.Next() {
		var c threadSummary
		var event string
		if err := rows.Scan(&c.ID, &c.Title, &c.Model, &c.Provider, &c.Effort, &c.State, &c.UpdatedAt, &c.LastFailedAt, &c.Pending, &c.Pinned, &c.Archived, &c.KeepGoing, &c.Watching, &event); err != nil {
			return nil, err
		}
		e, err := readEvent(event)
		if err != nil {
			return nil, err
		}
		c.Automatic, c.Cause = e != nil, e.cause()
		list = append(list, c)
	}
	return list, rows.Err()
}

func (s *Store) thread(ctx context.Context, id string) (thread, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT title,t.model,t.provider,t.effort,`+currentChoice+`,state,updated_at,turn,input,handle,output,failure,last_failed_at,followups,images,
		COALESCE(pinned,0),COALESCE(archived,0),`+delegation+`
		FROM conversation_turns t LEFT JOIN conversation_settings s USING(id) WHERE id=? ORDER BY turn`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var history thread
	for rows.Next() {
		var x turn
		var raw, sends, images, event string
		x.ID = id
		if err := rows.Scan(&x.Title, &x.Model, &x.Provider, &x.Effort, &x.Current.Model, &x.Current.Provider, &x.Current.Effort, &x.State, &x.UpdatedAt, &x.Number, &x.Input, &x.Handle, &raw, &x.Failure, &x.LastFailedAt, &sends, &images, &x.Pinned, &x.Archived, &x.KeepGoing, &x.Watching, &event); err != nil {
			return nil, err
		}
		if x.Event, err = readEvent(event); err != nil {
			return nil, err
		}
		x.Automatic, x.Cause = x.Event != nil, x.Event.cause()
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

// newTurn is what only a conversation's first turn chooses; later ones have
// ways of their own to change it.
type newTurn struct {
	modelChoice
	KeepGoing bool // on from this turn
}

// currentGrant is what the turn of conversation ?1 being accepted acts under.
const currentGrant = `COALESCE((SELECT id FROM conversation_grants WHERE conversation=?1 AND off_at IS NULL),0)`

func (s *Store) acceptTurn(ctx context.Context, id, text string, choice newTurn, demo bool, uploads ...ImageUpload) (string, error) {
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
		// This turn has the owner's request, so no wake tells it of the switch.
		if choice.KeepGoing {
			if _, err := grantTo(ctx, tx, id); err != nil {
				return "", err
			}
		}
	} else {
		err = tx.QueryRowContext(ctx, `SELECT turn,title,`+currentChoice+`,state
			FROM conversation_turns t LEFT JOIN conversation_settings s USING(id) WHERE id=? ORDER BY turn DESC LIMIT 1`, id).Scan(&n, &title, &choice.Model, &choice.Provider, &choice.Effort, &state)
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
	_, err = tx.ExecContext(ctx, `INSERT INTO conversation_turns(id,turn,title,model,provider,effort,updated_at,started_at,state,input,images,grant_id)
		VALUES(?1,?2,?3,?4,?5,?6,?7,?7,'running',?8,?9,`+currentGrant+`)`, id, n+1, title, choice.Model, choice.Provider, choice.Effort, now(), text, string(images))
	if err != nil {
		return "", err
	}
	return id, tx.Commit()
}

// The latest turn supplies both views and the title inherited by acceptTurn.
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
//
// A resumed turn keeps the grant it began under; a new one acts under the
// current one. Either way, retrying what fab started is no owner's request.
func (s *Store) retryTurn(ctx context.Context, x turn, resume bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	args := []any{x.ID, now()}
	query := `UPDATE conversation_turns SET updated_at=?2,state='running',failure='',completed_at=NULL`
	if !resume {
		input, event := x.Input, ""
		if len(x.Output) > 0 {
			input = "Continue the failed turn from where it stopped. Follow my latest instructions, including corrections and cancellations. Check uncertain outcomes first and do not repeat completed actions."
		}
		if x.Event != nil {
			grant, err := openGrant(ctx, tx, x.ID)
			if err != nil {
				return err
			}
			e := *x.Event
			e.At = now()
			if len(x.Output) > 0 {
				input = eventHeader + "\n\nContinue the failed turn from where it stopped, for the same reason. Follow the owner's latest instructions, including corrections and cancellations. Check uncertain outcomes first and do not repeat completed actions."
			}
			if on := grant != 0; on != e.KeepGoing || len(x.Output) > 0 {
				e.KeepGoing = on
				input += "\n\nKeep going is " + map[bool]string{true: "on", false: "off"}[on] + " for this conversation now."
			}
			raw, _ := json.Marshal(e)
			event = string(raw)
		}
		query = `INSERT INTO conversation_turns(id,turn,title,model,provider,effort,updated_at,started_at,state,input,images,event,grant_id)
			SELECT id,turn+1,title,` + currentChoice + `,?2,?2,'running',?6,images,?7,` + currentGrant + ` FROM conversation_turns t LEFT JOIN conversation_settings s USING(id)`
		args = append(args, x.Number, x.UpdatedAt, x.Handle, input, event)
	} else {
		args = append(args, x.Number, x.UpdatedAt, x.Handle)
	}
	res, err := tx.ExecContext(ctx, query+` WHERE id=?1 AND turn=?3 AND state='failed' AND updated_at=?4
		AND handle=?5 AND turn=(SELECT MAX(turn) FROM conversation_turns WHERE id=?1)`, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errBusy
	}
	if resume {
		if _, err := tx.ExecContext(ctx, `DELETE FROM conversation_updates WHERE conversation=? AND turn=?`, x.ID, x.Number); err != nil {
			return err
		}
	}
	return tx.Commit()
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE conversation_turns SET output=?,state=?,handle=?,failure=?,last_failed_at=?,followups=?,updated_at=?,completed_at=?
		WHERE id=? AND turn=? AND state IN ('running','waiting','paused')`, string(data), x.State, x.Handle, x.Failure, x.LastFailedAt, string(sends), at, completed, x.ID, x.Number)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errBusy
	}
	if completed != nil {
		if err := recordUpdate(ctx, tx, x.ID, x.Number, x.State, at, x.Output); err != nil {
			return err
		}
	}
	return tx.Commit()
}
