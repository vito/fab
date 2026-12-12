package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Notes: the ./context successor (design v4 §5). Agents write short records
// on purpose with the notes module's note(), which posts here; fab keeps the
// latest revision of each id plus its history, and folds them into a brief.
// One id names a note for its whole life: a QUESTION is answered by a
// DECISION under the same id, which becomes DONE with evidence.
const notesSchema = `
CREATE TABLE IF NOT EXISTS notes (
	id          TEXT PRIMARY KEY,
	rev         INTEGER NOT NULL,
	kind        TEXT NOT NULL,
	text        TEXT NOT NULL,
	by          TEXT NOT NULL,
	status      TEXT NOT NULL,
	evidence    TEXT NOT NULL DEFAULT '[]',
	options     TEXT NOT NULL DEFAULT '[]',
	recommended TEXT NOT NULL DEFAULT '',
	design      INTEGER NOT NULL DEFAULT 0,
	labels      TEXT NOT NULL DEFAULT '[]',
	agent       TEXT NOT NULL DEFAULT '', -- a handle holding on the answer
	created_at  TEXT NOT NULL,
	updated_at  TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS note_revisions (
	seq    INTEGER PRIMARY KEY AUTOINCREMENT,
	id     TEXT NOT NULL,
	rev    INTEGER NOT NULL,
	record TEXT NOT NULL,                -- the Note JSON as of this revision
	at     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS note_revisions_id ON note_revisions (id, rev);
`

// Note is the latest revision of a note.
type Note struct {
	ID          string    `json:"id"`
	Rev         int       `json:"rev"`
	Kind        string    `json:"kind"`   // QUESTION | DECISION | TASK
	Text        string    `json:"text"`   // short Markdown
	By          string    `json:"by"`     // USER | AGENT
	Status      string    `json:"status"` // OPEN | BLOCKED | DONE | DROPPED
	Evidence    []string  `json:"evidence"`
	Options     []string  `json:"options"`
	Recommended string    `json:"recommended,omitempty"`
	Design      bool      `json:"design"`
	Labels      []string  `json:"labels"`
	Agent       string    `json:"agent,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// NeedsAnswer reports whether the note is an open question.
func (n Note) NeedsAnswer() bool {
	return n.Kind == "QUESTION" && (n.Status == "OPEN" || n.Status == "BLOCKED")
}

// WS is the workstream a note is labeled with (ws:<id>), if any.
func (n Note) WS() string {
	for _, l := range n.Labels {
		if ws, ok := strings.CutPrefix(l, "ws:"); ok {
			return ws
		}
	}
	return ""
}

// NoteInput is a note as posted. Design is a pointer: an unflagged
// QUESTION is the owner's.
type NoteInput struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	Text        string   `json:"text"`
	By          string   `json:"by"`
	Status      string   `json:"status"`
	Evidence    []string `json:"evidence"`
	Options     []string `json:"options"`
	Recommended string   `json:"recommended"`
	Design      *bool    `json:"design"`
	Labels      []string `json:"labels"`
	Agent       string   `json:"agent"`
}

// ErrInvalidNote is a note that breaks the rules.
type ErrInvalidNote struct{ Reason string }

func (e ErrInvalidNote) Error() string { return "invalid note: " + e.Reason }

// normalize validates in and fills defaults.
func (in NoteInput) normalize() (Note, error) {
	bad := func(f string, a ...any) (Note, error) { return Note{}, ErrInvalidNote{fmt.Sprintf(f, a...)} }
	n := Note{
		ID: strings.TrimSpace(in.ID), Kind: strings.ToUpper(in.Kind), Text: strings.TrimSpace(in.Text),
		By: strings.ToUpper(in.By), Status: strings.ToUpper(in.Status),
		Evidence: nonNil(in.Evidence), Options: nonNil(in.Options), Recommended: in.Recommended,
		Agent: in.Agent,
	}
	if n.ID == "" || n.Text == "" {
		return bad("id and text are required")
	}
	if !slices.Contains([]string{"QUESTION", "DECISION", "TASK"}, n.Kind) {
		return bad("kind %q is not QUESTION, DECISION or TASK", in.Kind)
	}
	if n.By == "" {
		n.By = "AGENT"
	}
	if n.By != "USER" && n.By != "AGENT" {
		return bad("by %q is not USER or AGENT", in.By)
	}
	if n.Status == "" {
		n.Status = "OPEN"
	}
	if !slices.Contains([]string{"OPEN", "BLOCKED", "DONE", "DROPPED"}, n.Status) {
		return bad("status %q is not OPEN, BLOCKED, DONE or DROPPED", in.Status)
	}
	if n.Status == "DONE" && len(n.Evidence) == 0 {
		return bad("DONE needs evidence (a commit, PR, check or span)")
	}
	if n.Kind == "QUESTION" {
		n.Design = in.Design == nil || *in.Design // an unflagged question is yours
		if n.Recommended != "" && len(n.Options) > 0 && !slices.Contains(n.Options, n.Recommended) {
			return bad("recommended %q is not one of the options", n.Recommended)
		}
	} else if len(n.Options) > 0 || n.Recommended != "" || (in.Design != nil && *in.Design) {
		return bad("options, recommended and design are for QUESTIONs only")
	}
	seen := map[string]bool{}
	n.Labels = []string{}
	for _, l := range in.Labels {
		if l = strings.TrimSpace(l); l != "" && !seen[l] {
			seen[l] = true
			n.Labels = append(n.Labels, l)
		}
	}
	return n, nil
}

// Receipt is the one line note() returns.
func (n Note) Receipt() string {
	var b strings.Builder
	fmt.Fprintf(&b, "noted %s (rev %d): %s %s", n.ID, n.Rev, n.Kind, n.Status)
	if n.NeedsAnswer() {
		if n.Design {
			b.WriteString(", the owner's to answer")
		} else {
			b.WriteString(", engineering")
		}
	}
	if len(n.Labels) > 0 {
		b.WriteString(" · " + strings.Join(n.Labels, " "))
	}
	return b.String()
}

const noteCols = `id, rev, kind, text, by, status, evidence, options, recommended, design, labels, agent, created_at, updated_at`

func scanNote(sc interface{ Scan(...any) error }) (Note, error) {
	var n Note
	var ev, opts, labels, c, u string
	err := sc.Scan(&n.ID, &n.Rev, &n.Kind, &n.Text, &n.By, &n.Status, &ev, &opts, &n.Recommended, &n.Design, &labels, &n.Agent, &c, &u)
	json.Unmarshal([]byte(ev), &n.Evidence)
	json.Unmarshal([]byte(opts), &n.Options)
	json.Unmarshal([]byte(labels), &n.Labels)
	n.Evidence, n.Options, n.Labels = nonNil(n.Evidence), nonNil(n.Options), nonNil(n.Labels)
	n.CreatedAt, n.UpdatedAt = parseT(c), parseT(u)
	return n, err
}

// PutNote records a revision of a note.
func (s *Store) PutNote(ctx context.Context, in NoteInput) (Note, error) {
	n, err := in.normalize()
	if err != nil {
		return n, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return n, err
	}
	defer tx.Rollback()
	n, err = putNote(ctx, tx, n, "note.recorded")
	if err != nil {
		return n, err
	}
	return n, tx.Commit()
}

func putNote(ctx context.Context, tx *sql.Tx, n Note, feedType string) (Note, error) {
	t := now()
	created := t
	n.Rev = 0
	old, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id = ?`, n.ID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return n, err
	default:
		// Ids are global: one workstream's note can't take over another's.
		if ws := old.WS(); ws != "" && n.WS() != "" && n.WS() != ws {
			return n, ErrInvalidNote{fmt.Sprintf("%s belongs to ws:%s; pick an id of this workstream's", n.ID, ws)}
		}
		// Only the owner answers an open question (POST /v1/notes/:id/answer).
		if old.NeedsAnswer() && n.Kind != "QUESTION" && feedType != "note.answered" {
			return n, ErrInvalidNote{fmt.Sprintf("%s is an open question: only the owner's answer closes it", n.ID)}
		}
		n.Rev = old.Rev
		created = old.CreatedAt.UTC().Format(timeFormat)
	}
	n.Rev++
	n.CreatedAt, n.UpdatedAt = parseT(created), parseT(t)
	ev, _ := json.Marshal(n.Evidence)
	opts, _ := json.Marshal(n.Options)
	labels, _ := json.Marshal(n.Labels)
	if _, err := tx.ExecContext(ctx, `INSERT INTO notes (`+noteCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET rev = excluded.rev, kind = excluded.kind, text = excluded.text, by = excluded.by,
			status = excluded.status, evidence = excluded.evidence, options = excluded.options,
			recommended = excluded.recommended, design = excluded.design, labels = excluded.labels,
			agent = excluded.agent, updated_at = excluded.updated_at`,
		n.ID, n.Rev, n.Kind, n.Text, n.By, n.Status, string(ev), string(opts), n.Recommended, n.Design,
		string(labels), n.Agent, created, t); err != nil {
		return n, err
	}
	rec, _ := json.Marshal(n)
	if _, err := tx.ExecContext(ctx, `INSERT INTO note_revisions (id, rev, record, at) VALUES (?, ?, ?, ?)`, n.ID, n.Rev, string(rec), t); err != nil {
		return n, err
	}
	return n, addFeed(ctx, tx, n.WS(), feedType, n)
}

// Note returns a note and its revisions, oldest first.
func (s *Store) Note(ctx context.Context, id string) (Note, []Note, error) {
	n, err := scanNote(s.db.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return n, nil, ErrNotFound
	} else if err != nil {
		return n, nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT record FROM note_revisions WHERE id = ? ORDER BY rev`, id)
	if err != nil {
		return n, nil, err
	}
	defer rows.Close()
	hist := []Note{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return n, nil, err
		}
		var r Note
		json.Unmarshal([]byte(raw), &r)
		hist = append(hist, r)
	}
	return n, hist, rows.Err()
}

// NoteQuery filters Notes.
type NoteQuery struct {
	Label  string // carries this label
	Kind   string
	Status string
	Open   bool // open questions only
}

// Notes lists the latest revision of each matching note, oldest first.
func (s *Store) Notes(ctx context.Context, q NoteQuery) ([]Note, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+noteCols+` FROM notes
		WHERE (?1 = '' OR kind = ?1) AND (?2 = '' OR status = ?2) ORDER BY created_at, id`,
		strings.ToUpper(q.Kind), strings.ToUpper(q.Status))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Note{}
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			return nil, err
		}
		if q.Label != "" && !slices.Contains(n.Labels, q.Label) {
			continue
		}
		if q.Open && !n.NeedsAnswer() {
			continue
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// AnswerNote records your answer to an open QUESTION note: a DECISION by
// USER, OPEN (decided, not done), under the same id. It returns the
// question as it was and the decision.
func (s *Store) AnswerNote(ctx context.Context, id, answer string) (question, decision Note, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return question, decision, err
	}
	defer tx.Rollback()
	question, err = scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return question, decision, ErrNotFound
	} else if err != nil {
		return question, decision, err
	}
	if !question.NeedsAnswer() {
		return question, decision, ErrAnswered
	}
	decision = Note{
		ID: id, Kind: "DECISION", Text: answer, By: "USER", Status: "OPEN",
		Evidence: []string{}, Options: []string{}, Labels: question.Labels, Agent: question.Agent,
	}
	decision, err = putNote(ctx, tx, decision, "note.answered")
	if err != nil {
		return question, decision, err
	}
	return question, decision, tx.Commit()
}

// Brief folds the notes carrying label (all, if empty) into what an agent
// reads first, in the order design §5 gives: needs your answer → decided,
// not done → confirmed → agent's reading → recent sessions → handles.
// It stays under maxBriefChars (~1.5k tokens).
func (s *Store) Brief(ctx context.Context, label string) (string, error) {
	notes, err := s.Notes(ctx, NoteQuery{Label: label})
	if err != nil {
		return "", err
	}
	var needs, decided, confirmed, reading []Note
	for _, n := range notes {
		switch {
		case n.Status == "DROPPED":
		case n.NeedsAnswer():
			needs = append(needs, n)
		case n.Status == "DONE":
			confirmed = append(confirmed, n)
		case n.Kind == "DECISION" && n.By == "AGENT":
			reading = append(reading, n)
		case n.Kind != "QUESTION":
			decided = append(decided, n) // decided by you, or a TASK: not done
		}
	}
	ws, isWS := strings.CutPrefix(label, "ws:")
	var recent []Session
	var agents []AgentRow
	if label == "" || isWS {
		sessions, err := s.List(ctx, Query{})
		if err != nil {
			return "", err
		}
		for _, se := range sessions {
			if len(recent) == 5 {
				break
			}
			// fab titles a workstream's session "fab: <ws>" (Holder).
			if label == "" || se.Title == "fab: "+ws {
				recent = append(recent, se)
			}
		}
	}
	if isWS {
		agents, err = s.Agents(ctx, ws)
		if err != nil {
			return "", err
		}
	}

	var b strings.Builder
	scope := label
	if scope == "" {
		scope = "everything"
	}
	fmt.Fprintf(&b, "BRIEF · %s · %d notes · %d sessions\n", scope, len(notes), len(recent))
	section := func(title string, ns []Note, line func(Note) string) {
		if len(ns) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s\n", title)
		for _, n := range ns {
			b.WriteString(line(n) + "\n")
		}
	}
	short := func(id string) string {
		if i := strings.LastIndex(id, "/"); i >= 0 && label != "" {
			return id[i+1:]
		}
		return id
	}
	section("NEEDS YOUR ANSWER", needs, func(n Note) string {
		var opts []string
		rec := ""
		for i, o := range n.Options {
			opts = append(opts, fmt.Sprintf("%c %s", 'A'+i, o))
			if o == n.Recommended {
				rec = fmt.Sprintf(" · rec %c", 'A'+i)
			}
		}
		who := ""
		if !n.Design {
			who = " · engineering"
		}
		return fmt.Sprintf("? %s  %s  %s%s%s", short(n.ID), clip(n.Text), strings.Join(opts, " · "), rec, who)
	})
	byWho := func(n Note) string {
		if n.By == "USER" {
			return "you"
		}
		return "agent"
	}
	section("DECIDED, NOT DONE", decided, func(n Note) string {
		mark := "○"
		if n.Kind == "TASK" {
			mark = "□"
		}
		return fmt.Sprintf("%s %s  %s · %s%s", mark, short(n.ID), clip(n.Text), byWho(n), statusSuffix(n))
	})
	section("CONFIRMED", confirmed, func(n Note) string {
		return fmt.Sprintf("✓ %s  %s · %s", short(n.ID), clip(n.Text), strings.Join(n.Evidence, ", "))
	})
	section("AGENT'S READING", reading, func(n Note) string {
		return fmt.Sprintf("~ %s  %s%s", short(n.ID), clip(n.Text), statusSuffix(n))
	})
	if len(recent) > 0 {
		b.WriteString("\nRECENT SESSIONS\n")
		for _, se := range recent {
			title := se.Title
			if title == "" {
				title = "(untitled)"
			}
			fmt.Fprintf(&b, "· %s · %s · %s\n", title, se.State, se.TraceID)
		}
	}
	if len(agents) > 0 {
		b.WriteString("\nHANDLES\n")
		for _, a := range agents {
			if a.State == "STOPPED" || a.State == "LOST" {
				continue
			}
			fmt.Fprintf(&b, "· %s %s %s\n", strings.TrimSpace(a.Role+" "+a.Unit), a.Handle, strings.ToLower(a.State))
		}
	}
	out := b.String()
	if len(out) > maxBriefChars {
		// Cut at a line end, so no rune is split.
		cut := strings.LastIndex(out[:maxBriefChars], "\n")
		out = out[:cut+1] + "… (brief truncated; GET /v1/notes?label=" + label + " for everything)\n"
	}
	return out, nil
}

// maxBriefChars keeps a brief near 1.5k tokens.
const maxBriefChars = 6000

// clip is a note's text on one line, cut to fit a brief.
func clip(s string) string { return truncate(oneLine(s), 160) }

func statusSuffix(n Note) string {
	if n.Status == "OPEN" {
		return ""
	}
	return " · " + strings.ToLower(n.Status)
}
