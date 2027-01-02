package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The ledger: what the runner stores. It decides nothing; the factory
// module's step does. Events (step inputs), steps (their results) and the
// feed (what changed, for /v1/events) are append-only. Workstreams, agents,
// questions and reports are current state derived from steps.
const ledgerSchema = `
CREATE TABLE IF NOT EXISTS workstreams (
	id         TEXT PRIMARY KEY,
	title      TEXT NOT NULL,
	brief      TEXT NOT NULL DEFAULT '',
	repo       TEXT NOT NULL DEFAULT '',
	base       TEXT NOT NULL DEFAULT '',
	phase      TEXT NOT NULL,
	state      TEXT NOT NULL,          -- the factory state JSON, as of the last step
	error      TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS events (
	seq  INTEGER PRIMARY KEY AUTOINCREMENT,
	ws   TEXT NOT NULL,
	kind TEXT NOT NULL,
	body TEXT NOT NULL,                -- the event JSON passed to step
	at   TEXT NOT NULL,
	step_started_at TEXT               -- a step of it began (and, with no step row, never finished)
);
CREATE INDEX IF NOT EXISTS events_ws ON events (ws, seq);
CREATE TABLE IF NOT EXISTS steps (
	seq       INTEGER PRIMARY KEY AUTOINCREMENT,
	ws        TEXT NOT NULL,
	event_seq INTEGER NOT NULL UNIQUE,
	result    TEXT NOT NULL DEFAULT '', -- the step's JSON, verbatim
	error     TEXT NOT NULL DEFAULT '', -- why it failed or was refused
	at        TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS agents (
	handle     TEXT PRIMARY KEY,
	ws         TEXT NOT NULL,
	role       TEXT NOT NULL DEFAULT '',
	unit       TEXT NOT NULL DEFAULT '',
	state      TEXT NOT NULL DEFAULT '',
	error      TEXT NOT NULL DEFAULT '',
	waiting    INTEGER NOT NULL DEFAULT 0, -- a step asked the runner to wait on it
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	conversation    TEXT, -- its Conversation JSON, kept when it settles and before a release
	conversation_at TEXT,
	name       TEXT NOT NULL DEFAULT '',
	trace_id   TEXT NOT NULL DEFAULT '', -- the trace of the session it lives in
	span_id    TEXT NOT NULL DEFAULT ''  -- its loop span, if known
);
CREATE TABLE IF NOT EXISTS questions (
	n           INTEGER PRIMARY KEY AUTOINCREMENT,
	ws          TEXT NOT NULL,
	key         TEXT NOT NULL,         -- the module's id for it, e.g. "Q-1"
	kind        TEXT NOT NULL DEFAULT '',
	text        TEXT NOT NULL,
	options     TEXT NOT NULL DEFAULT '[]',
	recommended TEXT NOT NULL DEFAULT '',
	design      INTEGER NOT NULL DEFAULT 0,
	answer      TEXT,
	asked_at    TEXT NOT NULL,
	answered_at TEXT,
	closed_at   TEXT,                  -- a step closed it unanswered
	UNIQUE (ws, key)
);
CREATE INDEX IF NOT EXISTS questions_open ON questions (asked_at DESC, n DESC) WHERE answer IS NULL AND closed_at IS NULL;
CREATE TABLE IF NOT EXISTS reports (
	ws   TEXT NOT NULL,
	name TEXT NOT NULL,
	at   TEXT NOT NULL,
	PRIMARY KEY (ws, name)
);
CREATE TABLE IF NOT EXISTS feed (
	seq  INTEGER PRIMARY KEY AUTOINCREMENT,
	ws   TEXT NOT NULL DEFAULT '',
	type TEXT NOT NULL,
	data TEXT NOT NULL,
	at   TEXT NOT NULL,
	trace_id TEXT NOT NULL DEFAULT '', -- where it happened, if in a trace
	span_id  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS feed_ws ON feed (ws, seq);
CREATE INDEX IF NOT EXISTS feed_transitions ON feed (at DESC, seq DESC) WHERE type='transition';
CREATE TABLE IF NOT EXISTS ws_sessions (
	n            INTEGER PRIMARY KEY AUTOINCREMENT,
	ws           TEXT NOT NULL,
	trace_id     TEXT NOT NULL DEFAULT '', -- its trace ('' if the engine couldn't say)
	pid          INTEGER NOT NULL DEFAULT 0, -- its holder's
	housekeeping INTEGER NOT NULL DEFAULT 0, -- a short-lived session, in fab's trace
	started_at   TEXT NOT NULL,            -- as its holder reported it
	ended_at     TEXT,                     -- released, or found gone
	UNIQUE (ws, pid, started_at)
);
CREATE INDEX IF NOT EXISTS ws_sessions_ws ON ws_sessions (ws, n);
`

// migrations add columns newer than an existing fab.db's tables; a
// "duplicate column" error means it is already there.
var migrations = []string{
	`ALTER TABLE notes ADD COLUMN images TEXT NOT NULL DEFAULT 'null'`,
	`ALTER TABLE conversation_turns ADD COLUMN images TEXT NOT NULL DEFAULT '[]'`,
	privateImageSchema,
	`ALTER TABLE notes ADD COLUMN files TEXT NOT NULL DEFAULT 'null'`,
	`ALTER TABLE conversation_turns ADD COLUMN followups TEXT NOT NULL DEFAULT '[]'`,
	`ALTER TABLE conversation_turns ADD COLUMN failure TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE conversation_turns ADD COLUMN last_failed_at TEXT NOT NULL DEFAULT ''`,
	// Before completion times were recorded, the last update is our best estimate.
	`ALTER TABLE conversation_turns ADD COLUMN completed_at TEXT`,
	`UPDATE conversation_turns SET completed_at=updated_at WHERE completed_at IS NULL AND state IN ('idle','failed','interrupted')`,
	`CREATE INDEX IF NOT EXISTS conversation_completed ON conversation_turns(completed_at DESC, id, turn DESC) WHERE completed_at IS NOT NULL`,
	`ALTER TABLE agents ADD COLUMN conversation TEXT`,
	`ALTER TABLE agents ADD COLUMN conversation_at TEXT`,
	`ALTER TABLE events ADD COLUMN step_started_at TEXT`,
	// Provenance: where an agent lives, and where a feed entry happened.
	`ALTER TABLE agents ADD COLUMN name TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE agents ADD COLUMN trace_id TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE agents ADD COLUMN span_id TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE feed ADD COLUMN trace_id TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE feed ADD COLUMN span_id TEXT NOT NULL DEFAULT ''`,
	// Scopes: blocking questions, what a note waits on, and non-blocking context.
	`ALTER TABLE notes ADD COLUMN blocking INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE notes ADD COLUMN blocked_by TEXT NOT NULL DEFAULT '[]'`,
	`ALTER TABLE notes ADD COLUMN context TEXT NOT NULL DEFAULT '[]'`,
	// Archive titles use the path at session start, even after a move.
	`ALTER TABLE ws_sessions ADD COLUMN original TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE workstreams ADD COLUMN model_uncertain INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE conversation_turns ADD COLUMN provider TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE conversation_turns ADD COLUMN effort TEXT NOT NULL DEFAULT ''`,
	// A conversation's current choice. NULL falls back to its latest turn,
	// unlike '' (the engine's default).
	`ALTER TABLE conversation_settings ADD COLUMN model TEXT`,
	`ALTER TABLE conversation_settings ADD COLUMN provider TEXT`,
	`ALTER TABLE conversation_settings ADD COLUMN effort TEXT`,
	// What fab told a turn it started itself (fabEvent), '' for the owner's;
	// and the Keep going grant each turn acts under, 0 for none.
	`ALTER TABLE conversation_turns ADD COLUMN event TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE conversation_turns ADD COLUMN grant_id INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE questions ADD COLUMN answered_by TEXT NOT NULL DEFAULT ''`,
	// The event whose step began the wait for the owner's merge, 0 for none.
	`ALTER TABLE workstreams ADD COLUMN merge_since INTEGER NOT NULL DEFAULT 0`,
	// When a turn began, '' if from before that was kept. The indexes let the
	// list of conversations find turns without paging through their output.
	`ALTER TABLE conversation_turns ADD COLUMN started_at TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX IF NOT EXISTS owner_turns ON conversation_turns(id,turn,started_at) WHERE event=''`,
	`CREATE INDEX IF NOT EXISTS fab_turns ON conversation_turns(id,turn) WHERE event!=''`,
	// The pinned version of a workstream's Cloud engine, '' for the default
	// engine, and which engine a Cloud session got (SessionEngine).
	`ALTER TABLE workstreams ADD COLUMN engine_pin TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE ws_sessions ADD COLUMN engine TEXT NOT NULL DEFAULT ''`,
}

// Workstream is one thing asked of the factory.
type Workstream struct {
	Images    []ImageRef `json:"images,omitempty"`
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Brief     string     `json:"brief"`
	Repo      string     `json:"repo"`
	Base      string     `json:"base"`
	Phase     string     `json:"phase"`
	Error     string     `json:"error,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	// Models are what its agents converse with, kept in the factory's
	// state. Fixed at creation: fab's defaults with the owner's overrides.
	Models modelSettings `json:"models"`
	// ModelUncertain fences a builder whose model change wasn't confirmed.
	ModelUncertain bool `json:"modelUncertain,omitempty"`
	// BlockedBy, given at creation only, are notes in other scopes the
	// workstream waits on: its TASK note's blockedBy, where they are kept.
	BlockedBy []string `json:"blockedBy,omitempty"`
	// Context, given at creation only, are non-blocking cross-scope context
	// paths: its TASK note's context, where they are kept.
	Context []string `json:"context,omitempty"`
	// WaitingOn projects state.waitingOn: the builder has stopped for
	// these notes, distinct from a TASK being blocked while work runs.
	WaitingOn []string `json:"waitingOn,omitempty"`
	// Stages are those it runs, in order; given none at creation, all.
	// Kept in the factory's state, which the owner's changes update.
	Stages []string `json:"stages"`
	// Engine is "cloud" for a Dagger Cloud engine, else "" (the default).
	// Fixed at Start, with EnginePin, the version it always opens.
	Engine    string `json:"engine,omitempty"`
	EnginePin string `json:"enginePin,omitempty"`
	// PRs and Adopt are creation-only inputs for seeding a workstream
	// from existing pull requests (PR URLs or owner/repo#N).
	PRs       []string      `json:"-"`
	Adopt     bool          `json:"-"`
	seedPulls []trackedPull // resolved at creation
	original  string        // before a move; files stay there

	acceptedVersion string // creation only: adopt this exact accepted proposal
	briefBy         string // creation only: "chief" when it starts on text that isn't the owner's
}

func (w Workstream) filesID() string {
	if w.original != "" {
		return w.original
	}
	return w.ID
}

// Event is a step input, as recorded.
type Event struct {
	writer  string          // transient capability for a new builder or reporter only
	started bool            // an earlier attempt to step it began (PendingEvents)
	Seq     int64           `json:"seq"`
	WS      string          `json:"ws"`
	Kind    string          `json:"kind"`
	Body    json.RawMessage `json:"body"`
	At      time.Time       `json:"at"`
}

// AgentRow is an agent a step spawned, as the runner last saw it.
type AgentRow struct {
	Handle    string    `json:"handle"`
	WS        string    `json:"ws"`
	Role      string    `json:"role"`
	Unit      string    `json:"unit,omitempty"`
	State     string    `json:"state"`
	Error     string    `json:"error,omitempty"`
	Waiting   bool      `json:"waiting"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Name      string    `json:"name,omitempty"`
	// TraceID is the trace of the session it was spawned in, where it
	// lives; SpanID its loop span, if known (the engine doesn't say yet).
	TraceID string `json:"traceId,omitempty"`
	SpanID  string `json:"spanId,omitempty"`
}

// Question is something a step asked of you. Key is the module's id for it
// ("Q-1", unique within the workstream); ID is "<ws>:<key>".
type Question struct {
	Instance    int64      `json:"instance"` // questions.n survives neither deletion nor reuse of the same path and key
	ID          string     `json:"id"`
	WS          string     `json:"ws"`
	Key         string     `json:"key"`
	Kind        string     `json:"kind,omitempty"`
	Text        string     `json:"text"`
	Options     []string   `json:"options"`
	Recommended string     `json:"recommended,omitempty"`
	Design      bool       `json:"design"`
	Answer      *string    `json:"answer,omitempty"`
	AskedAt     time.Time  `json:"askedAt"`
	AnsweredAt  *time.Time `json:"answeredAt,omitempty"`
	AnsweredBy  string     `json:"answeredBy,omitempty"` // "chief" on its own decision, else the owner
	ClosedAt    *time.Time `json:"closedAt,omitempty"`
	// Opening is what an open "opening" question would open.
	Opening *openingDraft `json:"opening,omitempty"`
}

// Open reports whether the question still wants an answer.
func (q Question) Open() bool { return q.Answer == nil && q.ClosedAt == nil }

// Report is a rendered report, served at URL.
type Report struct {
	Final    bool      `json:"final"`
	Previous bool      `json:"previous"`
	Result   *Note     `json:"result,omitempty"`
	WS       string    `json:"ws"`
	Name     string    `json:"name"`
	URL      string    `json:"url"`
	At       time.Time `json:"at"`
}

// FeedEntry is one change, as streamed by /v1/events.
type FeedEntry struct {
	Seq  int64           `json:"seq"`
	WS   string          `json:"ws,omitempty"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
	At   time.Time       `json:"at"`
	// TraceID (and SpanID, if known) say where it happened: the trace of
	// the session a step ran in, of fab's own session for what fab did
	// there (a message you sent), of the span that asked a prompt.
	TraceID string `json:"traceId,omitempty"`
	SpanID  string `json:"spanId,omitempty"`
}

type traceKey struct{}

// TraceRef is where something happened: a trace, and a span in it if known.
type TraceRef struct {
	TraceID string `json:"traceId,omitempty"`
	SpanID  string `json:"spanId,omitempty"`
}

// WithTrace says that what is recorded under ctx (feed entries, agents
// spawned) happened in trace (and span, if set).
func WithTrace(ctx context.Context, trace, span string) context.Context {
	return context.WithValue(ctx, traceKey{}, TraceRef{TraceID: trace, SpanID: span})
}

// traceOf is the TraceRef WithTrace gave ctx, if any.
func traceOf(ctx context.Context) TraceRef {
	t, _ := ctx.Value(traceKey{}).(TraceRef)
	return t
}

// ErrNotFound is a missing workstream, question or agent.
var ErrNotFound = errors.New("not found")

func now() string { return time.Now().UTC().Format(timeFormat) }

func parseT(s string) time.Time {
	t, _ := time.Parse(timeFormat, s)
	return t
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func addFeed(ctx context.Context, tx execer, ws, typ string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	t := traceOf(ctx)
	_, err = tx.ExecContext(ctx, `INSERT INTO feed (ws, type, data, at, trace_id, span_id) VALUES (?, ?, ?, ?, ?, ?)`,
		ws, typ, string(raw), now(), t.TraceID, t.SpanID)
	return err
}

var slugRE = regexp.MustCompile(`[^a-z0-9]+`)

// Slug makes a workstream ID from a title.
func Slug(title string) string {
	s := strings.Trim(slugRE.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	if s == "" {
		s = "ws"
	}
	return s
}

// ErrInvalidWorkstream is a workstream fab can't create: a bad path, a
// repository on a host fab doesn't know, or a blockedBy naming no note.
type ErrInvalidWorkstream struct{ Reason string }

func (e ErrInvalidWorkstream) Error() string { return "invalid workstream: " + e.Reason }

// ErrExists is a workstream path that is taken: by a workstream, or by a
// QUESTION, DECISION or RESULT note.
var ErrExists = errors.New("already exists")

// CreateWorkstream records a new workstream in phase intake, with its
// initial factory state, its TASK note and its "created" event. Its ID is
// the path w.ID if set (ValidWorkstreamPath), or else a slug of the title,
// suffixed to be unique. A TASK note already at the path (work split off
// earlier) becomes the workstream's; any other note there refuses it.
func (s *Store) CreateWorkstream(ctx context.Context, w Workstream) (Workstream, Event, error) {
	if err := checkRepo(w.Repo); err != nil {
		return w, Event{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return w, Event{}, err
	}
	defer tx.Rollback()
	delegated := ownDecision(ctx) != ""
	if delegated && strings.Trim(strings.TrimSpace(w.ID), "/") == "" {
		// A repeat after a lost reply must find the first, not start another.
		return w, Event{}, ErrInvalidWorkstream{"name the exact path"}
	}
	// taken: a workstream there; or, for a slug, anything there or under
	// it (a slug that names a scope would take over what is inside it).
	taken := func(id string, slug bool) (bool, error) {
		var n int
		q := `SELECT count(*) FROM workstreams WHERE id = ?1`
		if slug {
			q = `SELECT (SELECT count(*) FROM workstreams WHERE id = ?1 OR id LIKE ?2) + (SELECT count(*) FROM notes WHERE id = ?1 OR id LIKE ?2)`
		}
		q = `SELECT (` + q + `) + EXISTS(SELECT 1 FROM former_paths WHERE old = ?1)`
		err := tx.QueryRowContext(ctx, q, id, id+"/%").Scan(&n)
		return n > 0, err
	}
	if w.ID = strings.Trim(strings.TrimSpace(w.ID), "/"); w.ID != "" {
		if err := ValidWorkstreamPath(w.ID); err != nil {
			return w, Event{}, ErrInvalidWorkstream{err.Error()}
		}
		if t, err := taken(w.ID, false); err != nil {
			return w, Event{}, err
		} else if t {
			return w, Event{}, fmt.Errorf("workstream %s: %w", w.ID, ErrExists)
		}
	} else {
		base := Slug(w.Title)
		if branchSegmentRE.MatchString(base) {
			base = "ws-" + base
		}
		w.ID = base
		for i := 2; ; i++ {
			t, err := taken(w.ID, true)
			if err != nil {
				return w, Event{}, err
			}
			if !t {
				break
			}
			w.ID = fmt.Sprintf("%s-%d", base, i)
		}
	}
	w.Phase = "intake"
	t := now()
	w.CreatedAt, w.UpdatedAt = parseT(t), parseT(t)
	task, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id=?`, w.ID))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return w, Event{}, err
	}
	if delegated && task.Kind == "TASK" && task.Status != "OPEN" {
		return w, Event{}, fmt.Errorf("TASK %s is %s, not ready to start: %w", w.ID, task.Status, ErrExists)
	}
	if err := authorize(ctx, tx, "startWorkstream", w.ID, w.ID); err != nil {
		return w, Event{}, err
	}
	if w.acceptedVersion != "" {
		if err := w.adoptAccepted(ctx, tx, task); err != nil {
			return w, Event{}, err
		}
	}
	// Starting the owner's TASK as he wrote it leaves it his. That a chief
	// started it is in the feed (authorize).
	if his := task.By == "USER" && firstLine(task.Text) == strings.TrimSpace(w.Title) && taskBrief(task.Text) == strings.TrimSpace(w.Brief); delegated && !his {
		w.briefBy = "chief"
	}
	w.Images = task.Images
	if w.Stages, err = checkStages(w.Stages); err != nil {
		return w, Event{}, ErrInvalidWorkstream{err.Error()}
	}
	if err := guardSeeds(ctx, tx, w.seedPulls); err != nil {
		return w, Event{}, err
	}
	state, err := json.Marshal(InitialState(w))
	if err != nil {
		return w, Event{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO workstreams (id, title, brief, repo, base, phase, state, created_at, updated_at, engine_pin)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, w.ID, w.Title, w.Brief, w.Repo, w.Base, w.Phase, string(state), t, t, w.EnginePin); err != nil {
		return w, Event{}, err
	}
	if err := addFeed(ctx, tx, w.ID, "workstream.created", w); err != nil {
		return w, Event{}, err
	}
	if w.acceptedVersion == "" {
		if err := putWorkstreamTask(ctx, tx, w, "OPEN", nil); err != nil {
			var invalid ErrInvalidNote
			if errors.As(err, &invalid) {
				return w, Event{}, ErrInvalidWorkstream{invalid.Reason}
			}
			return w, Event{}, err
		}
	}
	ev, err := appendEvent(ctx, tx, w.ID, map[string]any{"kind": "created"})
	if err != nil {
		return w, Event{}, err
	}
	return w, ev, tx.Commit()
}

// workstreamTaskText is a workstream's TASK note's text: its title, the
// first line, then its brief.
func workstreamTaskText(w Workstream) string {
	text := strings.TrimSpace(w.Title)
	if b := strings.TrimSpace(w.Brief); b != "" {
		text += "\n\n" + b
	}
	return text
}

// putWorkstreamTask writes w's TASK note, by whoever its text is (you, or a
// chief on its own decision), at its path: a new one, or a revision of the
// TASK already there (adopted). status is OPEN, or DONE with evidence.
func putWorkstreamTask(ctx context.Context, tx *sql.Tx, w Workstream, status string, evidence []string) error {
	labels := []string{}
	old, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id = ?`, w.ID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	case old.Kind != "TASK":
		return fmt.Errorf("%s is a %s note, and a workstream is a TASK: %w", w.ID, old.Kind, ErrExists)
	default:
		labels = old.Labels
	}
	if repo := repoName(w.Repo); repo != "" && !slices.Contains(labels, "repo:"+repo) {
		labels = append(labels, "repo:"+repo)
	}
	blockedBy := old.BlockedBy
	if w.BlockedBy != nil {
		blockedBy = []string{}
		for _, b := range w.BlockedBy {
			b = strings.Trim(strings.TrimSpace(b), "/")
			if b == "" || slices.Contains(blockedBy, b) {
				continue
			}
			blockedBy = append(blockedBy, b)
		}
	}
	for _, b := range blockedBy {
		var k int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM notes WHERE id = ?`, b).Scan(&k); err != nil {
			return err
		}
		if k == 0 || b == w.ID {
			return ErrInvalidWorkstream{fmt.Sprintf("blockedBy %s: no such note", b)}
		}
	}
	contextRefs := old.Context
	if w.Context != nil {
		var cerr error
		contextRefs, cerr = cleanContextRefs(w.ID, w.Context, blockedBy)
		if cerr != nil {
			var inv ErrInvalidNote
			if errors.As(cerr, &inv) {
				return ErrInvalidWorkstream{inv.Reason}
			}
			return cerr
		}
	} else if w.BlockedBy != nil {
		for _, c := range contextRefs {
			if slices.Contains(blockedBy, c) {
				return ErrInvalidWorkstream{fmt.Sprintf("context %s is already in blockedBy (blockedBy already folds its decisions; don't duplicate it in context)", c)}
			}
		}
	}
	for _, c := range contextRefs {
		ok, err := contextTargetExists(ctx, tx, c)
		if err != nil {
			return err
		}
		if !ok {
			return ErrInvalidWorkstream{fmt.Sprintf("context %s: no such note or scope", c)}
		}
	}
	by := "USER"
	if w.briefBy == "chief" {
		by = "AGENT"
	}
	n := Note{ID: w.ID, Kind: "TASK", Text: workstreamTaskText(w), By: by, Status: status,
		Evidence: evidence, Labels: labels, BlockedBy: blockedBy, Context: contextRefs}
	if old.ID != "" && old.Text == n.Text && old.Status == n.Status && slices.Equal(old.Labels, n.Labels) &&
		slices.Equal(old.Evidence, nonNil(n.Evidence)) && slices.Equal(old.BlockedBy, nonNil(n.BlockedBy)) &&
		slices.Equal(old.Context, nonNil(n.Context)) {
		return nil
	}
	_, err = putNote(ctx, tx, n, "note.recorded")
	return err
}

// workstreamTaskStatus is what a workstream's TASK note says of it in
// phase: DONE, with results or pull requests as evidence, once it is done;
// DROPPED on abandonment (also legacy failed without a retry); OPEN otherwise.
func workstreamTaskStatus(ws, phase string, state State) (string, []string) {
	switch {
	case phase == "done":
		return "DONE", workstreamEvidence(ws, state)
	case phase == "abandoned" || phase == "failed" && len(state.QuestionIDs()) == 0:
		return "DROPPED", []string{}
	}
	return "OPEN", []string{}
}

// syncWorkstreamTask keeps ws's TASK note's status with its phase
// (workstreamTaskStatus): DONE when it is done, DROPPED when abandoned,
// OPEN again if it is reopened or retried. Nothing else of it changes;
// nothing is written if its status is already right.
func syncWorkstreamTask(ctx context.Context, tx *sql.Tx, ws, phase string, state State) error {
	old, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id = ?`, ws))
	if errors.Is(err, sql.ErrNoRows) || err == nil && old.Kind != "TASK" {
		return nil
	} else if err != nil {
		return err
	}
	want, evidence := workstreamTaskStatus(ws, phase, state)
	if old.Status == want {
		return nil
	}
	old.Status, old.Evidence = want, evidence
	_, err = putNote(ctx, tx, old, "note.recorded")
	return err
}

// workstreamEvidence is the builder's pinned evidence for a direct finish,
// otherwise the merged PRs (falling back to open PRs or the phase itself).
func workstreamEvidence(ws string, state State) []string {
	var f struct {
		ResultEvidence []string `json:"resultEvidence"`
		PRs            []struct {
			URL    string `json:"url"`
			State  string `json:"state"`
			Merged bool   `json:"merged"`
		} `json:"prs"`
	}
	json.Unmarshal(state, &f)
	if len(f.ResultEvidence) != 0 {
		return f.ResultEvidence
	}
	var merged, any []string
	for _, p := range f.PRs {
		if p.URL == "" || slices.Contains(any, p.URL) {
			continue
		}
		any = append(any, p.URL)
		if p.Merged || strings.EqualFold(p.State, "MERGED") {
			merged = append(merged, p.URL)
		}
	}
	switch {
	case len(merged) > 0:
		return merged
	case len(any) > 0:
		return any
	}
	return []string{"fab: workstream " + ws + " done"}
}

// AppendEvent records a step input for ws. body must have a "kind".
func (s *Store) AppendEvent(ctx context.Context, ws string, body map[string]any) (Event, error) {
	return s.queueEvent(ctx, ws, body, nil)
}

func (s *Store) queueEvent(ctx context.Context, ws string, body map[string]any, validate func(*sql.Tx) error) (Event, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback()
	if validate != nil {
		if err := validate(tx); err != nil {
			return Event{}, err
		}
	}
	kind, _ := body["kind"].(string)
	if err := authorize(ctx, tx, kind, ws, ws); err != nil {
		return Event{}, err
	}
	ev, err := queueEventTx(ctx, tx, ws, body)
	if err != nil {
		return Event{}, err
	}
	return ev, tx.Commit()
}

// queueEventTx also runs inside the transaction consuming a reviewed steer.
func queueEventTx(ctx context.Context, tx *sql.Tx, ws string, body map[string]any) (Event, error) {
	var phase string
	err := tx.QueryRowContext(ctx, `SELECT phase FROM workstreams WHERE id = ?`, ws).Scan(&phase)
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, ErrNotFound
	} else if err != nil {
		return Event{}, err
	}
	if phase == "abandoned" {
		return Event{}, errAbandoned
	}
	if phase == "done" && body["ifUnfinished"] == true {
		return Event{}, errAnswerFinished
	}
	return appendEvent(ctx, tx, ws, body)
}

var errAnswerFinished = errors.New("answer steer skipped: work already finished")

// Consume the queued event without a successful steer (which would stale
// reports and appear in the brief) or a failure on the workstream itself.
func (s *Store) skipAnswerSteer(ctx context.Context, ev Event) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO steps (ws, event_seq, result, error, at) VALUES (?, ?, '{}', ?, ?)`,
		ev.WS, ev.Seq, errAnswerFinished.Error(), now())
	return err
}

func appendEvent(ctx context.Context, tx *sql.Tx, ws string, body map[string]any) (Event, error) {
	kind, _ := body["kind"].(string)
	if kind == "" {
		return Event{}, errors.New("event has no kind")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return Event{}, err
	}
	t := now()
	r, err := tx.ExecContext(ctx, `INSERT INTO events (ws, kind, body, at) VALUES (?, ?, ?, ?)`, ws, kind, string(raw), t)
	if err != nil {
		return Event{}, err
	}
	seq, err := r.LastInsertId()
	if err != nil {
		return Event{}, err
	}
	ev := Event{Seq: seq, WS: ws, Kind: kind, Body: raw, At: parseT(t)}
	if kind == "tick" {
		return ev, nil // what a tick does shows as its step; most do nothing
	}
	return ev, addFeed(ctx, tx, ws, "event", ev)
}

// PendingEvents are ws's events with no step yet, oldest first.
func (s *Store) PendingEvents(ctx context.Context, ws string) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, ws, kind, body, at, step_started_at IS NOT NULL FROM events e
		WHERE ws = ? AND NOT EXISTS (SELECT 1 FROM steps s WHERE s.event_seq = e.seq)
		ORDER BY seq`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var evs []Event
	for rows.Next() {
		var e Event
		var body, at string
		if err := rows.Scan(&e.Seq, &e.WS, &e.Kind, &body, &at, &e.started); err != nil {
			return nil, err
		}
		e.Body, e.At = json.RawMessage(body), parseT(at)
		evs = append(evs, e)
	}
	return evs, rows.Err()
}

// WorkstreamsWithPending lists workstreams that have unstepped events.
func (s *Store) WorkstreamsWithPending(ctx context.Context) ([]string, error) {
	return s.strings(ctx, `SELECT DISTINCT ws FROM events e
		WHERE NOT EXISTS (SELECT 1 FROM steps s WHERE s.event_seq = e.seq) ORDER BY ws`)
}

// StepStarted marks that a step of event seq is about to run.
func (s *Store) StepStarted(ctx context.Context, seq int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE events SET step_started_at = ? WHERE seq = ?`, now(), seq)
	return err
}

// stepNeverRan takes StepStarted back: the session refused the step unseen.
func (s *Store) stepNeverRan(ctx context.Context, seq int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE events SET step_started_at = NULL WHERE seq = ?`, seq)
	return err
}

// InterruptedSteps lists workstreams with an event whose step began but
// recorded nothing: fab went mid-step, and whatever the step did (a spawn,
// say) went unrecorded.
func (s *Store) InterruptedSteps(ctx context.Context) ([]string, error) {
	return s.strings(ctx, `SELECT DISTINCT ws FROM events e
		WHERE step_started_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM steps s WHERE s.event_seq = e.seq)
		AND NOT EXISTS (SELECT 1 FROM dispatches d WHERE d.seq = e.seq) ORDER BY ws`)
}

func (s *Store) strings(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

const wsCols = `id, title, brief, repo, base, phase, error, created_at, updated_at, model_uncertain, engine_pin,
	coalesce((SELECT old FROM former_paths WHERE id = workstreams.id AND files), ''),
	CASE WHEN phase = 'build' THEN json_extract(state, '$.waitingOn') END, coalesce(json_extract(state,'$.workstream.images'),'null'),
	coalesce(json_extract(state,'$.workstream.stages'),'[]'),
	coalesce(json_extract(state,'$.workstream.models'),'{}')`

func scanWS(sc interface{ Scan(...any) error }, extra ...any) (Workstream, error) {
	var w Workstream
	var c, u string
	var images, stages, models string
	var waiting sql.NullString
	cols := []any{&w.ID, &w.Title, &w.Brief, &w.Repo, &w.Base, &w.Phase, &w.Error, &c, &u, &w.ModelUncertain, &w.EnginePin, &w.original, &waiting, &images, &stages, &models}
	err := sc.Scan(append(cols, extra...)...)
	if err == nil {
		err = errors.Join(json.Unmarshal([]byte(images), &w.Images), json.Unmarshal([]byte(stages), &w.Stages), json.Unmarshal([]byte(models), &w.Models))
	}
	if err == nil && waiting.Valid {
		err = json.Unmarshal([]byte(waiting.String), &w.WaitingOn)
	}
	if w.EnginePin != "" {
		w.Engine = engineCloud
	}
	w.CreatedAt, w.UpdatedAt = parseT(c), parseT(u)
	return w, err
}

// Workstreams lists every workstream, newest first.
func (s *Store) Workstreams(ctx context.Context) ([]Workstream, error) {
	return readWorkstreams(ctx, s.db)
}

func readWorkstreams(ctx context.Context, db rowQueryer) ([]Workstream, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+wsCols+` FROM workstreams ORDER BY created_at DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Workstream{}
	for rows.Next() {
		w, err := scanWS(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// States returns every workstream's current factory state, by ID.
func (s *Store) States(ctx context.Context) (map[string]State, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, state FROM workstreams`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]State{}
	for rows.Next() {
		var id, st string
		if err := rows.Scan(&id, &st); err != nil {
			return nil, err
		}
		out[id] = State(st)
	}
	return out, rows.Err()
}

// Workstream returns one workstream and its current factory state.
func (s *Store) Workstream(ctx context.Context, id string) (Workstream, json.RawMessage, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+wsCols+`, state FROM workstreams WHERE id = ?`, id)
	var state string
	w, err := scanWS(row, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return w, nil, ErrNotFound
	}
	return w, json.RawMessage(state), err
}

// SetWorkstreamError records (or clears, with "") why ws is stuck.
func (s *Store) SetWorkstreamError(ctx context.Context, ws, msg string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cur string
	if err := tx.QueryRowContext(ctx, `SELECT error FROM workstreams WHERE id = ?`, ws).Scan(&cur); err != nil {
		return err
	}
	if cur == msg {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE workstreams SET error = ?, updated_at = ? WHERE id = ?`, msg, now(), ws); err != nil {
		return err
	}
	if err := addFeed(ctx, tx, ws, "workstream.error", map[string]string{"error": msg}); err != nil {
		return err
	}
	return tx.Commit()
}

// StepRecord is one step: its event and verbatim result or error.
type StepRecord struct {
	Seq      int64           `json:"seq"`
	EventSeq int64           `json:"eventSeq"`
	Result   json.RawMessage `json:"result,omitempty"`
	Error    string          `json:"error,omitempty"`
	At       time.Time       `json:"at"`
}

// stepFailed starts the recorded reason of a step whose factory call failed.
const stepFailed = "step failed: "

// FailStep records that ev's step failed or was refused: the event is
// consumed and the workstream's state is unchanged, but for the owner's text
// in the form that opens a pull request.
func (s *Store) FailStep(ctx context.Context, ev Event, raw []byte, reason string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO steps (ws, event_seq, result, error, at) VALUES (?, ?, ?, ?, ?)`,
		ev.WS, ev.Seq, string(raw), reason, now()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE workstreams SET error = ?, updated_at = ? WHERE id = ?`, reason, now(), ev.WS); err != nil {
		return err
	}
	if err := addFeed(ctx, tx, ev.WS, "step.refused", map[string]any{"event": ev.Seq, "kind": ev.Kind, "error": reason}); err != nil {
		return err
	}
	if ev.Kind == "answered" {
		// The state still holds the question open, so the answer didn't
		// land: reopen it to be answered again.
		var body struct {
			Question string
			Opening  *openingText
		}
		json.Unmarshal(ev.Body, &body)
		if body.Opening != nil {
			if err := keepOpening(ctx, tx, ev.WS, *body.Opening); err != nil {
				return err
			}
		}
		r, err := tx.ExecContext(ctx, `UPDATE questions SET answer = NULL, answered_at = NULL, answered_by = ''
			WHERE ws = ? AND key = ? AND closed_at IS NULL`, ev.WS, body.Question)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n > 0 {
			if err := addFeed(ctx, tx, ev.WS, "question.reopened", map[string]any{"id": questionID(ev.WS, body.Question), "key": body.Question}); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// ApplyStep persists a validated step: the new state and phase, the step
// record, agents, questions and notes, including final publication. The
// reports argument is only for importing legacy disk report metadata.
func (s *Store) ApplyStep(ctx context.Context, ev Event, raw []byte, res StepResult, reports []Report) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return s.applyStep(ctx, tx, ev, raw, res, reports)
}

func (s *Store) applyStep(ctx context.Context, tx *sql.Tx, ev Event, raw []byte, res StepResult, reports []Report) error {
	t := now()
	phase := res.State.Phase()
	var prev, prevErr string
	if err := tx.QueryRowContext(ctx, `SELECT state, error FROM workstreams WHERE id = ?`, ev.WS).Scan(&prev, &prevErr); err != nil {
		return err
	}
	// Even a quiet tick can be the one to find that nothing else is left.
	if err := noteMergeWait(ctx, tx, ev, res); err != nil {
		return err
	}
	// The step's grant ends with it; a reporter it spawned gets the token.
	if _, err := tx.ExecContext(ctx, `DELETE FROM delivery_grants WHERE ws=? AND handle=?`, ev.WS, stepGrant); err != nil {
		return err
	}
	// A tick that changed nothing (a merge poll of a PR still open, say)
	// leaves no trace but its step row: every few minutes, those would
	// push everything else out of the feed.
	quiet := ev.Kind == "tick" && prevErr == "" && quietStep(res) && sameJSON(prev, string(res.State))
	if quiet {
		if _, err := tx.ExecContext(ctx, `INSERT INTO steps (ws, event_seq, result, at) VALUES (?, ?, ?, ?)`,
			ev.WS, ev.Seq, string(raw), t); err != nil {
			return err
		}
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE workstreams SET phase = ?, state = ?, error = '', updated_at = ? WHERE id = ?`,
		phase, string(res.State), t, ev.WS); err != nil {
		return err
	}
	// A direct finish publishes the builder's report in this transaction.
	// Check it before closing the TASK (blockers derive from open tasks).
	// A build whose later stages are off is no direct finish: its report
	// is still owed.
	direct := phase == "done" && State(prev).Phase() == "build" && !reportDue(res.State)
	if direct || len(res.Reports) > 0 {
		if err := s.publishReport(ctx, tx, ev, prev, res); err != nil {
			return err
		}
	}
	if err := syncWorkstreamTask(ctx, tx, ev.WS, phase, res.State); err != nil {
		return err
	}
	if err := endNotifications(ctx, tx, ev, State(prev), res.State); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO steps (ws, event_seq, result, at) VALUES (?, ?, ?, ?)`,
		ev.WS, ev.Seq, string(raw), t); err != nil {
		return err
	}
	if err := addFeed(ctx, tx, ev.WS, "step", map[string]any{"event": ev.Seq, "kind": ev.Kind, "phase": phase}); err != nil {
		return err
	}
	for _, tr := range res.Transitions {
		if err := addFeed(ctx, tx, ev.WS, "transition", tr); err != nil {
			return err
		}
	}
	if err := endMet(ctx, tx, ev, res); err != nil {
		return err
	}
	waits := map[string]bool{}
	for _, w := range res.Waits {
		if w.Agent == "" {
			continue
		}
		// A single-use reviewer may already have settled, with its event
		// still queued. Check the wait itself, before inserting new agents:
		// an idle tick need not repeat the reviewer's registration.
		var settled bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agents
			WHERE handle=? AND role='gate' AND waiting=0)`, w.Agent).Scan(&settled); err != nil {
			return err
		}
		if !settled {
			waits[w.Agent] = true
		}
	}
	// Agents spawned by this step live in the session it ran in.
	where := traceOf(ctx)
	for _, a := range stepAgents(res) {
		known, err := ownAgent(ctx, tx, ev.WS, a.Handle)
		if err != nil {
			return err
		}
		if known {
			// Named now, perhaps, if it wasn't before.
			if _, err := tx.ExecContext(ctx, `UPDATE agents SET name = ? WHERE handle = ? AND name = '' AND ? <> ''`, a.Name, a.Handle, a.Name); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO agents (handle, ws, role, unit, name, trace_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			a.Handle, ev.WS, a.Role, a.Unit, a.Name, where.TraceID, t, t); err != nil {
			return err
		}
		if ev.writer != "" && (a.Role == "builder" || a.Role == "report") {
			if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_grants(ws,handle,role,token) VALUES(?,?,?,?)`, ev.WS, a.Handle, a.Role, ev.writer); err != nil {
				return err
			}
		}
		if err := addFeed(ctx, tx, ev.WS, "agent.added", a); err != nil {
			return err
		}
	}
	// waits is the whole set to wait on now: it replaces the last one.
	if _, err := tx.ExecContext(ctx, `UPDATE agents SET waiting = 0 WHERE ws = ? AND waiting = 1`, ev.WS); err != nil {
		return err
	}
	for h := range waits {
		if _, err := ownAgent(ctx, tx, ev.WS, h); err != nil {
			return err
		}
		// A wait on an agent the state doesn't list still gets a row.
		if _, err := tx.ExecContext(ctx, `INSERT INTO agents (handle, ws, waiting, trace_id, created_at, updated_at) VALUES (?, ?, 1, ?, ?, ?)
			ON CONFLICT (handle) DO UPDATE SET waiting = 1, updated_at = excluded.updated_at`, h, ev.WS, where.TraceID, t, t); err != nil {
			return err
		}
	}
	for _, q := range res.Questions {
		opts, _ := json.Marshal(nonNil(q.Options))
		r, err := tx.ExecContext(ctx, `INSERT INTO questions (ws, key, kind, text, options, recommended, design, asked_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (ws, key) DO NOTHING`,
			ev.WS, q.ID, q.Kind, q.Text, string(opts), q.Recommended, q.Design, t)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n > 0 {
			if err := addFeed(ctx, tx, ev.WS, "question.asked", map[string]any{"id": questionID(ev.WS, q.ID), "key": q.ID, "kind": q.Kind, "text": q.Text}); err != nil {
				return err
			}
		}
	}
	// The state lists the open questions; any other unanswered one was
	// closed by the step (a transition closes them all).
	open := map[string]bool{}
	for _, k := range res.State.QuestionIDs() {
		open[k] = true
	}
	rows, err := tx.QueryContext(ctx, `SELECT key FROM questions WHERE ws = ? AND answer IS NULL AND closed_at IS NULL`, ev.WS)
	if err != nil {
		return err
	}
	var closing []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return err
		}
		if !open[k] {
			closing = append(closing, k)
		}
	}
	rows.Close()
	for _, k := range closing {
		if _, err := tx.ExecContext(ctx, `UPDATE questions SET closed_at = ? WHERE ws = ? AND key = ?`, t, ev.WS, k); err != nil {
			return err
		}
		if err := addFeed(ctx, tx, ev.WS, "question.closed", map[string]any{"id": questionID(ev.WS, k), "key": k}); err != nil {
			return err
		}
	}
	for _, s := range res.Sends {
		if err := addFeed(ctx, tx, ev.WS, "agent.sent", map[string]any{"handle": s.Agent, "text": s.Message, "delivery": s.Delivery, "resume": s.Resume, "by": "factory"}); err != nil {
			return err
		}
	}
	for _, rep := range reports {
		if _, err := tx.ExecContext(ctx, `INSERT INTO reports (ws, name, at) VALUES (?, ?, ?)
			ON CONFLICT (ws, name) DO UPDATE SET at = excluded.at`, ev.WS, rep.Name, t); err != nil {
			return err
		}
		if err := addFeed(ctx, tx, ev.WS, "report.added", rep); err != nil {
			return err
		}
	}
	for _, n := range res.Notes {
		if err := addFeed(ctx, tx, ev.WS, "note", n); err != nil {
			return err
		}
	}
	if res.Again {
		// Persist, then step again at once: the next step is a tick.
		if _, err := appendEvent(ctx, tx, ev.WS, map[string]any{"kind": "tick"}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// errForeignAgent refuses a step that names another workstream's agent.
// Handles are unique per engine at best, and all that says which session an
// agent lives in is the workstream that owns it.
var errForeignAgent = errors.New("agent belongs to another workstream")

// ownAgent reports whether handle is recorded, as ws's.
func ownAgent(ctx context.Context, tx *sql.Tx, ws, handle string) (bool, error) {
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT ws FROM agents WHERE handle = ?`, handle).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err == nil && owner != ws {
		err = fmt.Errorf("agent %s: %w (%s)", handle, errForeignAgent, owner)
	}
	return true, err
}

// quietStep reports whether a step did nothing but return its state: no
// transitions, questions, reports, notes, sends or tick to follow.
func quietStep(res StepResult) bool {
	return len(res.Transitions) == 0 && len(res.Questions) == 0 && len(res.Reports) == 0 &&
		len(res.Notes) == 0 && len(res.Sends) == 0 && len(res.Agents) == 0 && !res.Again
}

// sameJSON reports whether two JSON texts hold the same value.
func sameJSON(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// questionID is a question's ID in the API, "<ws>:<key>": the module numbers
// questions per workstream ("Q-1").
func questionID(ws, key string) string { return ws + ":" + key }

func parseQuestionID(id string) (ws, key string, ok bool) {
	ws, key, ok = strings.Cut(id, ":")
	return ws, key, ok && ws != "" && key != ""
}

const agentCols = `handle, ws, role, unit, state, error, waiting, created_at, updated_at, name, trace_id, span_id`

func scanAgent(sc interface{ Scan(...any) error }) (AgentRow, error) {
	var a AgentRow
	var c, u string
	err := sc.Scan(&a.Handle, &a.WS, &a.Role, &a.Unit, &a.State, &a.Error, &a.Waiting, &c, &u, &a.Name, &a.TraceID, &a.SpanID)
	a.CreatedAt, a.UpdatedAt = parseT(c), parseT(u)
	return a, err
}

// Agents lists agents, of ws if set, oldest first.
func (s *Store) Agents(ctx context.Context, ws string) ([]AgentRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentCols+` FROM agents WHERE (?1 = '' OR ws = ?1) ORDER BY created_at, handle`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AgentRow{}
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Agent returns one agent by handle.
func (s *Store) Agent(ctx context.Context, handle string) (AgentRow, error) {
	a, err := scanAgent(s.db.QueryRowContext(ctx, `SELECT `+agentCols+` FROM agents WHERE handle = ?`, handle))
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	return a, err
}

// WaitingAgents are agents a step is waiting on.
func (s *Store) WaitingAgents(ctx context.Context) ([]AgentRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentCols+` FROM agents WHERE waiting = 1 ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentRow
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SetAgentState records an agent's observed state, with a feed entry when it
// changed.
func (s *Store) SetAgentState(ctx context.Context, handle, state, errMsg string) (changed bool, err error) {
	return s.setAgentState(ctx, handle, state, errMsg, "")
}

// A poll pins the attempt before contacting the engine. A delayed result
// must neither change the new assignment's agent row nor veto its finish.
func (s *Store) setAgentState(ctx context.Context, handle, state, errMsg, attempt string) (changed bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var ws, cur, curErr, trace, span string
	if err := tx.QueryRowContext(ctx, `SELECT ws, state, error, trace_id, span_id FROM agents WHERE handle = ?`, handle).Scan(&ws, &cur, &curErr, &trace, &span); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrNotFound
		}
		return false, err
	}
	terminal := state == "FAILED" || state == "STOPPED"
	if attempt != "" || terminal {
		current, err := readAttempt(ctx, tx, ws)
		if err != nil || attempt != "" && current != attempt {
			return false, err
		}
		attempt = current
	}
	if cur == state && curErr == errMsg {
		if !terminal {
			return false, nil
		}
		// Two successive assignments may fail with identical diagnostics.
		var recorded bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM feed WHERE ws=? AND type='agent.state'
			AND json_extract(data,'$.handle')=? AND json_extract(data,'$.attempt')=? AND json_extract(data,'$.state')=?)`, ws, handle, attempt, state).Scan(&recorded)
		if err != nil || recorded {
			return false, err
		}
	}
	if cur == "RELEASED" && state != "RELEASED" {
		// Its session ended: nothing observed later (a poll that raced the
		// release) brings it back.
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agents SET state = ?, error = ?, updated_at = ? WHERE handle = ?`, state, errMsg, now(), handle); err != nil {
		return false, err
	}
	// It happened in the agent's session.
	if err := addFeed(WithTrace(ctx, trace, span), tx, ws, "agent.state", map[string]string{"handle": handle, "state": state, "error": errMsg, "attempt": attempt}); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// SaveConversation keeps an agent's conversation, so it can be read after
// the agent's session ends.
func (s *Store) SaveConversation(ctx context.Context, handle string, conv Conversation) error {
	raw, err := json.Marshal(conv)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE agents SET conversation = ?, conversation_at = ? WHERE handle = ?`, string(raw), now(), handle)
	return err
}

// StoredConversation is the last conversation kept for an agent, and when.
func (s *Store) StoredConversation(ctx context.Context, handle string) (*Conversation, time.Time, error) {
	var raw, at sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT conversation, conversation_at FROM agents WHERE handle = ?`, handle).Scan(&raw, &at)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !raw.Valid) {
		return nil, time.Time{}, nil
	} else if err != nil {
		return nil, time.Time{}, err
	}
	var conv Conversation
	if err := json.Unmarshal([]byte(raw.String), &conv); err != nil {
		return nil, time.Time{}, err
	}
	return &conv, parseT(at.String), nil
}

func (s *Store) currentAttempt(ctx context.Context, ws string) (string, error) {
	return readAttempt(ctx, s.db, ws)
}

func readAttempt(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, ws string) (string, error) {
	var cur deliveryState
	err := db.QueryRowContext(ctx, `SELECT coalesce(json_extract(state,'$.round.build'),0),
		coalesce(json_extract(state,'$.round.gate'),0),coalesce(json_extract(state,'$.round.assignment'),0)
		FROM workstreams WHERE id=?`, ws).Scan(&cur.Round.Build, &cur.Round.Gate, &cur.Round.Assignment)
	return cur.attempt(), err
}

// agentSettled records that an agent settled. If a step is still waiting on
// it, it appends the agent-settled event for its workstream's next step and
// returns ok; an agent dropped from the wait set just has its state noted.
func (s *Store) agentSettled(ctx context.Context, handle, state, errMsg, attempt string) (ev Event, ok bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Event{}, false, err
	}
	defer tx.Rollback()
	var ws, trace, span string
	var waiting bool
	if err := tx.QueryRowContext(ctx, `SELECT ws, waiting, trace_id, span_id FROM agents WHERE handle = ?`, handle).Scan(&ws, &waiting, &trace, &span); err != nil {
		return Event{}, false, err
	}
	// The same handle can already be working on a newer assignment. A
	// delayed Wait must not clear its wait or record a failure against it.
	if current, err := readAttempt(ctx, tx, ws); err != nil || current != attempt {
		return Event{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agents SET state = ?, error = ?, waiting = 0, updated_at = ? WHERE handle = ?`,
		state, errMsg, now(), handle); err != nil {
		return Event{}, false, err
	}
	if err := addFeed(WithTrace(ctx, trace, span), tx, ws, "agent.state", map[string]string{"handle": handle, "state": state, "error": errMsg, "attempt": attempt}); err != nil {
		return Event{}, false, err
	}
	if waiting {
		body := map[string]any{"kind": "agent-settled", "handle": handle, "state": state}
		if errMsg != "" {
			body["error"] = errMsg
		}
		ev, err = appendEvent(ctx, tx, ws, body)
		if err != nil {
			return Event{}, false, err
		}
	}
	return ev, waiting, tx.Commit()
}

// requeueSettlements queues again each settlement a running gate still waits
// for because a closed session refused it, as fab did before it replaced such
// sessions. It repeats the event as first recorded: the agent's row may have
// changed since. Any other refusal stands.
func (s *Store) requeueSettlements(ctx context.Context, ws string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT e.body, s.error FROM workstreams w
		JOIN json_each(w.state, '$.gateWork.agents') seat
		JOIN events e ON e.seq = (SELECT max(seq) FROM events WHERE ws = w.id AND kind = 'agent-settled'
			AND json_extract(body, '$.handle') = json_extract(seat.value, '$.handle'))
		JOIN steps s ON s.event_seq = e.seq
		WHERE w.id = ? AND json_extract(seat.value, '$.waiting') ORDER BY e.seq`, ws)
	if err != nil {
		return err
	}
	defer rows.Close()
	var again []map[string]any
	for rows.Next() {
		var raw, refusal string
		if err := rows.Scan(&raw, &refusal); err != nil {
			return err
		}
		if !strings.HasPrefix(refusal, stepFailed+closedSession) {
			continue
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			return err
		}
		again = append(again, body)
	}
	if err := rows.Err(); err != nil || len(again) == 0 {
		return err
	}
	for _, body := range again {
		if _, err := appendEvent(ctx, tx, ws, body); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const qCols = `n, ws, key, kind, text, options, recommended, design, answer, asked_at, answered_at, closed_at, answered_by`

func scanQ(sc interface{ Scan(...any) error }) (Question, error) {
	var q Question
	var opts, asked string
	var answer, answered, closed sql.NullString
	err := sc.Scan(&q.Instance, &q.WS, &q.Key, &q.Kind, &q.Text, &opts, &q.Recommended, &q.Design, &answer, &asked, &answered, &closed, &q.AnsweredBy)
	q.ID = questionID(q.WS, q.Key)
	json.Unmarshal([]byte(opts), &q.Options)
	q.Options = nonNil(q.Options)
	if answer.Valid {
		q.Answer = &answer.String
	}
	q.AskedAt = parseT(asked)
	q.AnsweredAt = parseTime(answered)
	q.ClosedAt = parseTime(closed)
	return q, err
}

// Questions lists questions, of ws if set, open ones only if open; oldest
// first.
func (s *Store) Questions(ctx context.Context, ws string, open bool) ([]Question, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+qCols+` FROM questions
		WHERE (?1 = '' OR ws = ?1) AND (?2 = 0 OR (answer IS NULL AND closed_at IS NULL)) ORDER BY n`, ws, open)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Question{}
	for rows.Next() {
		q, err := scanQ(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// ErrAnswered is an answer to a question that already has one, or that a
// step closed.
var ErrAnswered = errors.New("question already answered or closed")

// AnswerQuestion records your answer and appends the answered event, which
// names the question by the module's key.
func (s *Store) AnswerQuestion(ctx context.Context, id, answer string) (Question, Event, error) {
	return s.answerExpected(ctx, id, answer, nil)
}

func (s *Store) answerExpected(ctx context.Context, id, answer string, expected *int64) (Question, Event, error) {
	ws, key, ok := parseQuestionID(id)
	if !ok {
		return Question{}, Event{}, ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Question{}, Event{}, err
	}
	defer tx.Rollback()
	q, ev, err := answerQuestion(ctx, tx, ws, key, answer, expected, nil)
	if err != nil {
		return q, ev, err
	}
	return q, ev, tx.Commit()
}

func answerQuestion(ctx context.Context, tx *sql.Tx, ws, key, answer string, expected *int64, retirement map[string]any) (Question, Event, error) {
	q, err := scanQ(tx.QueryRowContext(ctx, `SELECT `+qCols+` FROM questions WHERE ws = ? AND key = ?`, ws, key))
	if errors.Is(err, sql.ErrNoRows) {
		return q, Event{}, ErrNotFound
	} else if err != nil {
		return q, Event{}, err
	}
	if !q.Open() {
		return q, Event{}, ErrAnswered
	}
	if expected != nil && *expected != q.Instance {
		return q, Event{}, errQuestionChanged
	}
	if q.Kind == openingKind {
		return q, Event{}, errOpeningForm
	}
	by, why := "", ownDecision(ctx)
	if why != "" {
		if err := delegable(q, answer); err != nil {
			return q, Event{}, err
		}
		by = "chief"
	}
	retire := abandons(q, answer)
	// Consent to repeat a write, or to take on someone else's change, is
	// the exact option. Any other text might be a refusal.
	if (q.Kind == "dispatch-lost" || q.Kind == "changed") && !retire && (len(q.Options) == 0 || answer != q.Options[0]) {
		return q, Event{}, errExactChoice
	}
	if retire != (retirement != nil) {
		return q, Event{}, errPreviewAbandon
	}
	if err := authorize(ctx, tx, "answerQuestion", q.ID, ws); err != nil {
		return q, Event{}, err
	}
	body := retirement
	if body == nil {
		body = map[string]any{"kind": "answered", "question": q.Key, "answer": answer}
		if by != "" {
			body["by"], body["answer"] = by, attributeAnswer(ctx, q, answer)
		}
	}
	return recordAnswer(ctx, tx, q, answer, by, body)
}

// recordAnswer records q's answer and appends body, the event it makes.
func recordAnswer(ctx context.Context, tx *sql.Tx, q Question, answer, by string, body map[string]any) (Question, Event, error) {
	t := now()
	if _, err := tx.ExecContext(ctx, `UPDATE questions SET answer = ?, answered_at = ?, answered_by = ? WHERE ws = ? AND key = ?`, answer, t, by, q.WS, q.Key); err != nil {
		return q, Event{}, err
	}
	q.Answer, q.AnsweredBy = &answer, by
	at := parseT(t)
	q.AnsweredAt = &at
	feed := map[string]any{"id": q.ID, "key": q.Key, "answer": answer}
	if by != "" {
		feed["by"] = by
	}
	if err := addFeed(ctx, tx, q.WS, "question.answered", feed); err != nil {
		return q, Event{}, err
	}
	ev, err := appendEvent(ctx, tx, q.WS, body)
	if err != nil {
		return q, Event{}, err
	}
	return q, ev, nil
}

// Reports lists ws's reports, oldest first.
func (s *Store) Reports(ctx context.Context, ws string) ([]Report, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ws, name, at FROM reports WHERE ws = ? ORDER BY at, name`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Report{}
	for rows.Next() {
		var r Report
		var at string
		if err := rows.Scan(&r.WS, &r.Name, &at); err != nil {
			return nil, err
		}
		r.At, r.URL = parseT(at), reportURL(r.WS, r.Name)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	final, err := s.finalReport(ctx, ws, "")
	if err != nil {
		return nil, err
	}
	for i := range out {
		// Historical on-disk reports predate explicit publication.
		if out[i].Name != finalName {
			continue
		}
		if final != nil {
			out[i].URL += "?legacy=1"
			out[i].Previous = true
			continue
		}
		out[i].Final = true
		out[i].Previous, err = s.legacyReportPrevious(ctx, out[i])
		if err != nil {
			return nil, err
		}
	}
	if final != nil {
		out = append(out, *final)
	}
	return out, nil
}

func reportURL(ws, name string) string { return "/r/" + ws + "/" + name }

// Feed returns entries after seq, oldest first, at most limit. A workstream
// subscribes to its own events, moves and deletions, and descendant note
// writes: a new child TASK can take ownership of an existing result.
func (s *Store) Feed(ctx context.Context, ws string, after int64, limit int) ([]FeedEntry, error) {
	return s.feed(ctx, ws, after, limit, false)
}

// Scoped live pages also need to re-check dependencies when another
// workstream starts or stops waiting. Send only an invalidation, not the
// other workstream's events. Keep it on the same resumable cursor.
func (s *Store) feed(ctx context.Context, ws string, after int64, limit int, invalidate bool) ([]FeedEntry, error) {
	rows, err := s.db.QueryContext(ctx, `WITH changes AS (
		SELECT *, (?2 = '' OR ws = ?2 OR type IN ('deleted','scope.moved')
			OR (type = 'note.recorded' AND instr(ws, ?2 || '/') = 1
				AND EXISTS (SELECT 1 FROM workstreams WHERE id = ?2))) AS local
		FROM feed WHERE seq > ?1
	) SELECT `+feedCols+` FROM (
		SELECT seq, iif(local, ws, '') AS ws, iif(local, type, 'needs.changed') AS type,
			iif(local, data, '{}') AS data, at, iif(local, trace_id, '') AS trace_id, iif(local, span_id, '') AS span_id
		FROM changes
		WHERE local OR (?4 AND type IN ('workstream.created','transition','note.recorded','note.answered'))
	) ORDER BY seq LIMIT ?3`, after, ws, limit, invalidate)
	if err != nil {
		return nil, err
	}
	return scanFeed(rows)
}

// workstreamFeed is a page of one workstream's history, not a live
// subscription: no global deletion notices. Filter before the page cut.
// Ticks alone have no event row; match their visible steps instead.
func (s *Store) workstreamFeed(ctx context.Context, ws string, after int64, kind string, limit int) ([]FeedEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+feedCols+` FROM feed
		WHERE ws = ?1 AND seq > ?2 AND (?3 = '' OR type = ?3 OR
			((type = 'event' OR (?3 = 'tick' AND type IN ('step', 'step.refused')))
				AND json_extract(data, '$.kind') = ?3))
		ORDER BY seq LIMIT ?4`, ws, after, kind, limit)
	if err != nil {
		return nil, err
	}
	return scanFeed(rows)
}

// Pin disk-backed Activity links even before the first RESULT replaces
// the default viewer. Managed publications already carry a revision URL.
const feedCols = `seq, ws, type, CASE
	WHEN type = 'report.added' AND json_extract(data, '$.url') = '/r/' || ws || '/` + finalName + `'
	THEN json_set(data, '$.url', json_extract(data, '$.url') || '?legacy=1')
	ELSE data END, at, trace_id, span_id`

func scanFeed(rows *sql.Rows) ([]FeedEntry, error) {
	defer rows.Close()
	out := []FeedEntry{}
	for rows.Next() {
		var e FeedEntry
		var data, at string
		if err := rows.Scan(&e.Seq, &e.WS, &e.Type, &data, &at, &e.TraceID, &e.SpanID); err != nil {
			return nil, err
		}
		e.Data, e.At = json.RawMessage(data), parseT(at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// RecentFeed returns ws's last n entries, newest first.
func (s *Store) RecentFeed(ctx context.Context, ws string, n int) ([]FeedEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+feedCols+` FROM feed
		WHERE ws = ? ORDER BY seq DESC LIMIT ?`, ws, n)
	if err != nil {
		return nil, err
	}
	return scanFeed(rows)
}

// LastFeedSeq is the newest feed entry's seq, the cursor for "from now".
func (s *Store) LastFeedSeq(ctx context.Context) (int64, error) {
	var n sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT max(seq) FROM feed`).Scan(&n)
	return n.Int64, err
}

// AddFeed records an entry that no step made (e.g. a message you sent).
func (s *Store) AddFeed(ctx context.Context, ws, typ string, data any) error {
	return addFeed(ctx, s.db, ws, typ, data)
}

// WSSession is one engine session a workstream held: its own (a trace of
// its own, where its agents live) or a housekeeping one (in fab's trace).
// Sessions are released and reopened, so a workstream has a history.
type WSSession struct {
	WS           string     `json:"ws"`
	TraceID      string     `json:"traceId"`
	Housekeeping bool       `json:"housekeeping,omitempty"`
	PID          int        `json:"pid,omitempty"`
	StartedAt    time.Time  `json:"startedAt"`
	EndedAt      *time.Time `json:"endedAt,omitempty"`
	// Engine is the Cloud engine it ran on, nil for the default one.
	Engine *SessionEngine `json:"engine,omitempty"`
}

// NoteSession records the session ws holds now, as its holder reported it
// (idempotent), and ends any other session of ws still recorded as open:
// a workstream holds one at a time.
func (s *Store) NoteSession(ctx context.Context, ws string, info HolderInfo) error {
	started := info.Started
	if started.IsZero() {
		started = time.Now()
	}
	st := started.UTC().Format(timeFormat)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO ws_sessions (ws, trace_id, pid, housekeeping, started_at, engine) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (ws, pid, started_at) DO UPDATE SET
			trace_id = CASE WHEN excluded.trace_id = '' THEN ws_sessions.trace_id ELSE excluded.trace_id END`,
		ws, info.TraceID, info.PID, info.Housekeeping, st, sessionEngineJSON(info.Engine)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ws_sessions SET ended_at = ? WHERE ws = ? AND ended_at IS NULL AND NOT (pid = ? AND started_at = ?)`,
		now(), ws, info.PID, st); err != nil {
		return err
	}
	return tx.Commit()
}

// stepFeedTypes are the feed entries a step writes, in its session's trace.
const stepFeedTypes = `'step', 'step.refused', 'transition', 'agent.added', 'question.asked', 'question.closed', 'report.added', 'note'`

// FillSessionTraces names the traces of workstream sessions recorded
// without one (their engine had no Cloud org, so their holders couldn't
// say), from the engine's archives as indexed, once the session ended (the
// engine lists an archive then): the archive titled "fab: <ws>" that
// started while the session was opening, between the workstream's session
// before it (sessions are held one at a time) and its holder reporting it.
// Then it gives the agents spawned, and the step entries written, in such
// a session its trace. It returns how many sessions it named.
func (s *Store) FillSessionTraces(ctx context.Context) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Each unnamed ended session, and when the session before it started.
	rows, err := tx.QueryContext(ctx, `SELECT w.n, coalesce(nullif(w.original,''),w.ws), w.started_at,
			coalesce((SELECT max(p.started_at) FROM ws_sessions p WHERE p.ws = w.ws AND p.started_at < w.started_at), '')
		FROM ws_sessions w
		WHERE w.trace_id = '' AND w.housekeeping = 0 AND w.ended_at IS NOT NULL`)
	if err != nil {
		return 0, err
	}
	type unnamed struct {
		n                 int64
		ws, started, prev string
	}
	var todo []unnamed
	for rows.Next() {
		var u unnamed
		if err := rows.Scan(&u.n, &u.ws, &u.started, &u.prev); err != nil {
			rows.Close()
			return 0, err
		}
		todo = append(todo, u)
	}
	rows.Close()
	named := 0
	for _, u := range todo {
		started := parseT(u.started)
		// Opening a session (loading the workspace's modules) takes
		// minutes at most: an older archive is another session's.
		after := started.Add(-15 * time.Minute)
		if p := parseT(u.prev); u.prev != "" && p.After(after) {
			after = p
		}
		var trace string
		err := tx.QueryRowContext(ctx, `SELECT trace_id FROM sessions
			WHERE title = ? AND started_at > ? AND started_at <= ?
				AND trace_id NOT IN (SELECT trace_id FROM ws_sessions WHERE trace_id <> '')
			ORDER BY started_at DESC LIMIT 1`,
			"fab: "+u.ws, after.Format(timeFormat), started.Add(time.Minute).Format(timeFormat)).Scan(&trace)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return named, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ws_sessions SET trace_id = ? WHERE n = ?`, trace, u.n); err != nil {
			return named, err
		}
		named++
	}
	if named > 0 {
		// What happened in those sessions, by when it happened.
		inSession := func(table, at string) string {
			return `(SELECT w.trace_id FROM ws_sessions w WHERE w.ws = ` + table + `.ws AND w.housekeeping = 0 AND w.trace_id <> ''
				AND w.started_at <= ` + at + ` AND (w.ended_at IS NULL OR w.ended_at >= ` + at + `) ORDER BY w.started_at DESC LIMIT 1)`
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agents SET trace_id = coalesce(`+inSession("agents", "agents.created_at")+`, '') WHERE trace_id = ''`); err != nil {
			return named, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE feed SET trace_id = coalesce(`+inSession("feed", "feed.at")+`, '')
			WHERE trace_id = '' AND ws <> '' AND (type IN (`+stepFeedTypes+`) OR (type = 'agent.sent' AND json_extract(data, '$.by') = 'factory'))`); err != nil {
			return named, err
		}
	}
	return named, tx.Commit()
}

// EndSessionsExcept records that no workstream but those held() names
// holds a session now (they were stopped with fab, or their holders died).
// held is asked after the sessions are read, and only sessions recorded by
// then are ended: one recorded meanwhile was held before it was recorded.
func (s *Store) EndSessionsExcept(ctx context.Context, held func() []string) error {
	var last sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT max(n) FROM ws_sessions WHERE ended_at IS NULL`).Scan(&last); err != nil || !last.Valid {
		return err
	}
	raw, err := json.Marshal(nonNil(held()))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE ws_sessions SET ended_at = ? WHERE ended_at IS NULL AND n <= ?
		AND ws NOT IN (SELECT value FROM json_each(?))`, now(), last.Int64, string(raw))
	return err
}

// EndSessions records that ws holds no session now.
func (s *Store) EndSessions(ctx context.Context, ws string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE ws_sessions SET ended_at = ? WHERE ws = ? AND ended_at IS NULL`, now(), ws)
	return err
}

// WSSessions lists ws's sessions (of every workstream, if ws is ""),
// oldest first.
func (s *Store) WSSessions(ctx context.Context, ws string) ([]WSSession, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ws, trace_id, housekeeping, pid, started_at, ended_at, engine FROM ws_sessions
		WHERE (?1 = '' OR ws = ?1) ORDER BY started_at, n`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WSSession{}
	for rows.Next() {
		var w WSSession
		var started, engine string
		var ended sql.NullString
		if err := rows.Scan(&w.WS, &w.TraceID, &w.Housekeeping, &w.PID, &started, &ended, &engine); err != nil {
			return nil, err
		}
		if engine != "" {
			if err := json.Unmarshal([]byte(engine), &w.Engine); err != nil {
				return nil, err
			}
		}
		w.StartedAt, w.EndedAt = parseT(started), parseTime(ended)
		out = append(out, w)
	}
	return out, rows.Err()
}
