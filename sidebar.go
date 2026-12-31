package fab

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// What the list of conversations says happened in each while the owner was
// away: the turns fab started since he last started one, or dismissed what
// had come before. It is derived from durable records on every read, and
// never from a transcript: a turn leaves what the list says of it when it
// ends. A resumed turn takes that back until it ends again.
//
// A dismissal names the last update that was on screen, so a later one, or a
// turn that ends again, is news. Dismissals only add up. Undo takes back one
// of them, by the key its tab made for it, in whichever order the two arrive.
const sidebarSchema = `
CREATE TABLE IF NOT EXISTS conversation_updates (
	conversation TEXT NOT NULL,
	turn         INTEGER NOT NULL,
	state        TEXT NOT NULL,             -- idle, failed or interrupted
	ended        TEXT NOT NULL,             -- as conversation_turns.completed_at
	items        TEXT NOT NULL,             -- why fab started it ([]updateItem)
	PRIMARY KEY (conversation, turn)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS conversation_dismissals (
	key          TEXT PRIMARY KEY,
	conversation TEXT NOT NULL,
	turn         INTEGER NOT NULL,          -- the last update it clears
	ended        TEXT NOT NULL,
	started      TEXT NOT NULL,             -- work started by then from proposals
	at           TEXT NOT NULL,
	undone       INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS dismissals_of ON conversation_dismissals(conversation) WHERE NOT undone;
CREATE INDEX IF NOT EXISTS feed_ws_transitions ON feed(ws, seq DESC) WHERE type='transition';
`

// updateItem is one thing a turn was told of a workstream.
type updateItem struct {
	WS   string `json:"workstream,omitempty"`
	Then string `json:"then"`           // what had happened, in the list's words
	At   string `json:"at,omitempty"`   // when, if known
	Same string `json:"same,omitempty"` // equal for the same wait, told again
}

type turnUpdate struct {
	Turn         int
	State, Ended string
	Items        []updateItem
}

// sidebar is what a conversation's row says beyond its title and state. It
// is the owner's: a chief isn't sent it.
type sidebar struct {
	Need      *sidebarNeed      `json:"need,omitempty"`
	Updates   []sidebarUpdate   `json:"updates,omitempty"` // each a turn, oldest first: all that dismissing counts
	Since     *sidebarSince     `json:"since,omitempty"`   // with updates
	Work      []sidebarWork     `json:"work"`              // under way, or got somewhere no update tells of
	Proposals []sidebarProposal `json:"proposals"`         // the newest; the conversation's pending counts all
	Through   *throughUpdate    `json:"through,omitempty"` // what dismissing it clears
}

type sidebarNeed struct {
	Kind string `json:"kind"` // answer, permission, failed or interrupted
	Text string `json:"text,omitempty"`
	More int    `json:"more,omitempty"`
}

type sidebarUpdate struct {
	Turn  int            `json:"turn"`
	At    string         `json:"at"` // when it ended
	State string         `json:"state"`
	Items []*sidebarTold `json:"items"`
}

type sidebarTold struct {
	WS      string `json:"workstream,omitempty"`
	Outcome string `json:"outcome"`
	At      string `json:"at,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
}

type sidebarSince struct {
	Why string `json:"why"` // wrote or dismissed
	At  string `json:"at,omitempty"`
}

type sidebarWork struct {
	WS    string `json:"workstream"`
	State string `json:"state"` // running, review, merge, draft (left in fab), merged, done, question, failed, stopped or deleted
	At    string `json:"at,omitempty"`
}

type sidebarProposal struct {
	Slot int    `json:"slot"`
	Path string `json:"path"`
	At   string `json:"at,omitempty"` // unknown for one from before versions were kept
}

type throughUpdate struct {
	Turn    int    `json:"turn"`
	Ended   string `json:"ended"`
	Started string `json:"started"`
}

// WHAT A TURN LEAVES

// What a wait for the merge is called once it is history. Whether it still
// stands is only known as the list is read.
const (
	reviewPassed = "review passed"
	awaitedMerge = "awaited merge" // unreviewed, or whatever the review said
	leftInFab    = "left in fab"   // its draft, so no merge to wait for
)

const stepStuck = "step stuck"

var passedReview = regexp.MustCompile(`^Gate round \d+: PASS\.$`) // of the final change (reviewStatus)

// then is what had happened, in a word or three. It stays true, and claims
// neither a merge nor a review the event doesn't have.
func (item wakeItem) then() string {
	if o := item.Outcome; o != nil {
		switch {
		case o.Reached == "handoff" && o.Held:
			return leftInFab
		case o.Reached == "handoff" && passedReview.MatchString(o.Review):
			return reviewPassed
		case o.Reached == "handoff":
			return awaitedMerge
		case o.Reached == "stopped":
			return "abandoned"
		case len(o.PRs) > 0 && !slices.ContainsFunc(o.PRs, func(p outcomePull) bool { return !strings.EqualFold(p.State, "MERGED") }):
			return "merged"
		}
		return "done"
	}
	switch item.Kind {
	case "on":
		return "switched on"
	case "error":
		return stepStuck
	case "note", "question":
	default:
		return "update"
	}
	switch item.Ask {
	case "gate-cap":
		return "repair limit"
	case "gate-incomplete":
		return "no verdict"
	case "failed":
		return "failed"
	case "changed":
		return "PR changed"
	case "pr-closed":
		return "PR closed"
	case "unlinked":
		return "stack unlinked"
	case "dispatch-lost":
		return "action lost"
	case openingKind:
		return "ready to open"
	}
	return "question"
}

func (item wakeItem) update() updateItem {
	same := item.Text
	switch {
	case item.Outcome != nil:
		// Its pull requests have no commit here. A new one is reviewed again.
		raw, _ := json.Marshal([]any{item.Outcome.PRs, item.Outcome.Review})
		same = string(raw)
	case item.Kind == "error":
		same = cause(item.Text)
	}
	if item.Label == "" || item.Kind == "on" {
		same = "" // neither how work ends nor the owner's switch is a wait
	} else {
		same = strings.Join([]string{item.Kind, item.WS, item.Phase, item.Ask, item.ID, same}, "\n")
	}
	return updateItem{item.WS, item.then(), item.At, same}
}

// recordUpdate keeps what the list says of a turn fab started, as it ends.
func recordUpdate(ctx context.Context, tx *sql.Tx, id string, number int, state, ended string) error {
	var event string
	if err := tx.QueryRowContext(ctx, `SELECT event FROM conversation_turns WHERE id=? AND turn=?`, id, number).Scan(&event); err != nil {
		return err
	}
	e, err := readEvent(event)
	if err != nil || e == nil {
		return err
	}
	items := []updateItem{}
	for _, item := range e.Items {
		items = append(items, item.update())
	}
	raw, _ := json.Marshal(items)
	_, err = tx.ExecContext(ctx, `INSERT INTO conversation_updates(conversation,turn,state,ended,items) VALUES(?,?,?,?,?)
		ON CONFLICT DO UPDATE SET state=excluded.state,ended=excluded.ended,items=excluded.items`, id, number, state, ended, string(raw))
	return err
}

// migrateUpdates records the updates of turns that ended before fab kept
// them, or kept what had happened in each. Only those the list can still
// show, and as of when they ended, which dismissals go by.
func migrateUpdates(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	type old struct {
		id           string
		turn         int
		state, ended string
	}
	var missing []old
	if err := each(ctx, tx, func(rows *sql.Rows) error {
		var x old
		err := rows.Scan(&x.id, &x.turn, &x.state, &x.ended)
		missing = append(missing, x)
		return err
	}, `SELECT t.id,t.turn,t.state,coalesce(u.ended,t.completed_at,t.updated_at)
		FROM conversation_turns t LEFT JOIN conversation_updates u ON u.conversation=t.id AND u.turn=t.turn
		WHERE t.event!='' AND t.turn>(SELECT coalesce(max(o.turn),0) FROM conversation_turns o WHERE o.id=t.id AND o.event='')
			AND (u.turn IS NULL OR u.items!='[]' AND u.items->>'$[0].then' IS NULL)
			AND t.state IN ('idle','failed','interrupted')`); err != nil || len(missing) == 0 {
		return err
	}
	for _, x := range missing {
		if err := recordUpdate(ctx, tx, x.id, x.turn, x.state, x.ended); err != nil {
			return err
		}
	}
	return tx.Commit()
}

var (
	fenced     = regexp.MustCompile("(?s)```.*?(```|$)")
	paragraphs = regexp.MustCompile(`\n[ \t]*\n`)
	notPlain   = regexp.MustCompile(`^(#{1,6} |\||!\[|>|[-*+] |\d+[.)] |<)`)
	interrupts = regexp.MustCompile(`\n[ \t]*(#{1,6} |\||>|[-*+] |1[.)] )`) // a paragraph, without a blank line
	nextStep   = regexp.MustCompile(`(?i)^(\*\*)?(next( steps?)?|recommended|recommendation)(\*\*)?\s*:(\*\*)?\s*`)
	mdLink     = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	mdEmphasis = regexp.MustCompile(`(^|\W)_([^_]+)_(\W|$)`)
)

// lead is a paragraph up to a list or the like right under it.
func lead(p string) string {
	if at := interrupts.FindStringIndex(p); at != nil {
		return p[:at[0]]
	}
	return p
}

func plainText(md string) string {
	md = mdLink.ReplaceAllString(md, "$1")
	md = strings.NewReplacer("**", "", "`", "", "~~", "").Replace(md)
	md = mdEmphasis.ReplaceAllString(md, "$1$2$3")
	return strings.Join(strings.Fields(strings.ReplaceAll(md, "*", "")), " ")
}

// sentences is as many whole ones as fit, or the start of the first.
func sentences(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	for i := limit - 1; i > 0; i-- {
		if strings.ContainsRune(".!?", r[i]) && unicode.IsSpace(r[i+1]) {
			return string(r[:i+1])
		}
	}
	for i := limit; i > 0; i-- {
		if unicode.IsSpace(r[i]) {
			return strings.TrimRight(string(r[:i]), " ,;:") + "…"
		}
	}
	return string(r[:limit]) + "…"
}

// DISMISSING

type dismissRequest struct {
	Key string `json:"key"`
	throughUpdate
}

func (s *Store) dismissUpdates(ctx context.Context, id string, in dismissRequest) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	turn, _, err := latestTurn(ctx, tx, id)
	if err != nil {
		return err
	}
	// Nobody can have seen what is still to come.
	if at := now(); in.Turn > turn || in.Turn < 0 || in.Ended > at || in.Started > at {
		return ErrInvalidNote{"dismiss updates that are listed"}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_dismissals(key,conversation,turn,ended,started,at) VALUES(?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
		in.Key, id, in.Turn, in.Ended, in.Started, now()); err != nil {
		return err
	}
	return tx.Commit()
}

// Undo can arrive before the dismissal it takes back.
func (s *Store) undoDismissal(ctx context.Context, id, key string) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO conversation_dismissals(key,conversation,turn,ended,started,at,undone)
		SELECT ?1,?2,0,'','',?3,1 WHERE EXISTS(SELECT 1 FROM conversation_turns WHERE id=?2)
		ON CONFLICT(key) DO UPDATE SET undone=1 WHERE conversation=?2`, key, id, now())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// changeDismissal is the owner's: {key, turn, ended, started} as listed, or
// {key} to undo.
func (s *server) changeDismissal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	if !ownersView(r) {
		httpError(w, http.StatusForbidden, errors.New("only the owner can dismiss updates, in fab's UI"))
		return
	}
	var in dismissRequest
	if !readBody(w, r, &in) {
		return
	}
	if in.Key == "" || len(in.Key) > 100 {
		httpError(w, http.StatusBadRequest, errors.New("key required"))
		return
	}
	var err error
	undo := strings.HasSuffix(r.Pattern, "/undo")
	if undo {
		err = s.st.undoDismissal(r.Context(), id, in.Key)
	} else {
		err = s.st.dismissUpdates(r.Context(), id, in)
	}
	var bad ErrInvalidNote
	if errors.As(err, &bad) {
		httpError(w, http.StatusBadRequest, errors.New(bad.Reason))
		return
	}
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": in.Key, "undone": undo})
}

// ownersView is a request from neither a chief nor a builder.
func ownersView(r *http.Request) bool {
	return r.Header.Get("X-Fab-Persistent") == "" && r.Header.Get("X-Fab-Client") == "" && r.Header.Get("X-Fab-Writer") == ""
}

// READING

const (
	maxListedProposals = 4
	maxNeedText        = 200
)

// each scans every row of a query.
func each(ctx context.Context, q rowQueryer, scan func(*sql.Rows) error, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

type threadAction struct {
	turn     int
	verb, ws string
}

// threadRecord is what is known of one conversation before it is summed up.
type threadRecord struct {
	threadSummary
	owner, wrote   turnMark // the last turn the owner started, and when
	cleared        turnMark // by the dismissal that reaches furthest
	clearedStarted string
	updates        []turnUpdate // since the owner's turn, dismissed or not
	actions        []threadAction
	watches        []string
	acted          []string       // the workstreams it ever started or decided something for
	started        []sidebarStart // from its proposals, since the owner's turn
	proposals      []sidebarProposal
	questions      []sidebarQuestion // the chief's own
	failure        string
	prompt         string
}

type turnMark struct {
	turn  int
	ended string
	at    string
}

type sidebarStart struct{ ws, created string }

type sidebarQuestion struct{ text, at string }

// sidebars sums up each conversation in list, in a few queries for all.
func (s *Store) sidebars(ctx context.Context, list []threadSummary) (map[string]*sidebar, error) {
	all := map[string]*threadRecord{}
	for _, c := range list {
		all[c.ID] = &threadRecord{threadSummary: c}
	}
	paths, err := s.formerPaths(ctx)
	if err != nil {
		return nil, err
	}
	const sinceOwner = `(SELECT coalesce(max(o.turn),0) FROM conversation_turns o WHERE o.id=x.conversation AND o.event='')`
	var unknown threadRecord // of another runtime: read, not kept
	of := func(id string) *threadRecord {
		if t := all[id]; t != nil {
			return t
		}
		unknown = threadRecord{}
		return &unknown
	}
	for _, read := range []struct {
		query string
		scan  func(*sql.Rows) error
	}{
		{`SELECT id,max(turn),started_at FROM conversation_turns WHERE event='' GROUP BY id`, func(rows *sql.Rows) error {
			var id string
			var m turnMark
			err := rows.Scan(&id, &m.turn, &m.at)
			of(id).owner = m
			return err
		}},
		{`SELECT conversation,turn,ended,started,at FROM conversation_dismissals WHERE NOT undone ORDER BY at`, func(rows *sql.Rows) error {
			var id, started string
			var m turnMark
			err := rows.Scan(&id, &m.turn, &m.ended, &started, &m.at)
			t := of(id)
			if m.reaches(t.cleared) {
				t.cleared = m
			}
			t.clearedStarted = max(t.clearedStarted, started)
			return err
		}},
		{`SELECT conversation,turn,state,ended,items FROM conversation_updates x WHERE turn>` + sinceOwner + ` ORDER BY conversation,turn`, func(rows *sql.Rows) error {
			var id, items string
			var u turnUpdate
			if err := rows.Scan(&id, &u.Turn, &u.State, &u.Ended, &items); err != nil {
				return err
			}
			t := of(id)
			err := json.Unmarshal([]byte(items), &u.Items)
			t.updates = append(t.updates, u)
			return err
		}},
		{`SELECT conversation,turn,verb,ws FROM conversation_actions x WHERE turn>=` + sinceOwner + ` ORDER BY id`, func(rows *sql.Rows) error {
			var id string
			var a threadAction
			err := rows.Scan(&id, &a.turn, &a.verb, &a.ws)
			a.ws = paths.current(a.ws)
			t := of(id)
			t.actions = append(t.actions, a)
			return err
		}},
		{`SELECT DISTINCT conversation,ws,verb FROM conversation_actions WHERE ws!=''`, func(rows *sql.Rows) error {
			var id, ws, verb string
			err := rows.Scan(&id, &ws, &verb)
			if t := of(id); !slices.Contains(asides, verb) {
				t.acted = append(t.acted, paths.current(ws))
			}
			return err
		}},
		{`SELECT conversation,ws FROM conversation_watches WHERE ended='' ORDER BY id`, func(rows *sql.Rows) error {
			var id, ws string
			err := rows.Scan(&id, &ws)
			t := of(id)
			t.watches = append(t.watches, paths.current(ws))
			return err
		}},
		// A slot is the proposal's place among all the conversation's. The
		// owner's own edit doesn't make it newer.
		{`SELECT conversation,target,(SELECT count(*) FROM conversation_proposals q WHERE q.conversation=p.conversation AND q.seq<p.seq),
			coalesce((SELECT max(at) FROM proposal_versions v WHERE v.proposal=p.seq AND v.author='chief'),'')
			FROM conversation_proposals p WHERE pending ORDER BY seq`, func(rows *sql.Rows) error {
			var id string
			var p sidebarProposal
			err := rows.Scan(&id, &p.Path, &p.Slot, &p.At)
			p.Path = paths.current(strings.TrimPrefix(p.Path, steerOperation+":"))
			t := of(id)
			t.proposals = append(t.proposals, p)
			return err
		}},
		// Accepting alone starts nothing. This is work there is now.
		{`SELECT p.conversation,w.id,w.created_at,o.started_at!='' AND w.created_at>o.started_at FROM conversation_proposals p LEFT JOIN former_paths f ON f.old=p.target
			JOIN workstreams w ON w.id=coalesce(f.id,p.target)
			JOIN (SELECT id,max(turn),started_at FROM conversation_turns WHERE event='' GROUP BY id) o ON o.id=p.conversation
			WHERE NOT p.pending AND w.created_at>(SELECT min(nullif(started_at,'')) FROM conversation_turns WHERE id=p.conversation)
				AND p.record->>'$.state'='accepted' AND p.record->>'$.operation' IS NULL`, func(rows *sql.Rows) error {
			var id string
			var x sidebarStart
			var recent bool
			err := rows.Scan(&id, &x.ws, &x.created, &recent)
			t := of(id)
			t.acted = append(t.acted, x.ws)
			if recent {
				t.started = append(t.started, x)
			}
			return err
		}},
		{`SELECT DISTINCT a.conversation,n.text,n.created_at FROM conversation_actions a LEFT JOIN former_paths f ON f.old=a.target
			JOIN notes n ON n.id=coalesce(f.id,a.target)
			WHERE a.verb='writeNote' AND n.kind='QUESTION' AND n.status IN ('OPEN','BLOCKED') AND n.blocking ORDER BY n.created_at`, func(rows *sql.Rows) error {
			var id string
			var q sidebarQuestion
			err := rows.Scan(&id, &q.text, &q.at)
			t := of(id)
			t.questions = append(t.questions, q)
			return err
		}},
		// Only what kind of prompt: what it asks is private.
		{`SELECT ws,type FROM prompts WHERE resolved_at IS NULL AND ws GLOB '` + chiefPrefix + `*'`, func(rows *sql.Rows) error {
			var session, kind string
			err := rows.Scan(&session, &kind)
			session = strings.TrimPrefix(session, chiefPrefix)
			of(session[:max(0, strings.LastIndex(session, "-"))]).prompt = kind
			return err
		}},
	} {
		if err := each(ctx, s.db, read.scan, read.query); err != nil {
			return nil, err
		}
	}
	var stopped []string
	for id, t := range all {
		if t.State == "failed" {
			stopped = append(stopped, id)
		}
	}
	if err := each(ctx, s.db, func(rows *sql.Rows) error {
		var id, failure string
		err := rows.Scan(&id, &failure)
		of(id).failure = failure
		return err
	}, `SELECT id,failure FROM conversation_turns t WHERE id IN (SELECT value FROM json_each(?)) AND turn=(SELECT max(turn) FROM conversation_turns WHERE id=t.id)`, jsonList(stopped)); err != nil {
		return nil, err
	}

	named := map[string]bool{}
	for _, t := range all {
		for _, ws := range slices.Concat(t.watches, t.acted, t.affected(paths)) {
			named[ws] = true
		}
	}
	work, err := s.workNow(ctx, named)
	if err != nil {
		return nil, err
	}
	// Under Keep going, what a watched workstream asks is the chief's to try
	// first, whoever else is concerned with it. Having acted on it is no sign
	// that a chief sees to it now.
	trying := map[string]bool{}
	for _, t := range all {
		if t.KeepGoing && t.State == "running" {
			for _, ws := range t.watches {
				trying[ws] = true
			}
		}
	}
	out := map[string]*sidebar{}
	for id, t := range all {
		out[id] = t.sidebar(paths, work, trying)
	}
	return out, nil
}

// reaches is whether m clears at least as much as o.
func (m turnMark) reaches(o turnMark) bool {
	return m.turn > o.turn || m.turn == o.turn && m.ended >= o.ended
}

func (t *threadRecord) dismissed() bool { return t.cleared.turn > t.owner.turn }

// fresh are the updates to show: not dismissed, or ended again since.
func (t *threadRecord) fresh() []turnUpdate {
	i := slices.IndexFunc(t.updates, func(u turnUpdate) bool {
		return !t.cleared.reaches(turnMark{turn: u.Turn, ended: u.Ended})
	})
	if i < 0 {
		return nil
	}
	return t.updates[i:]
}

func (t *threadRecord) newStarts() []sidebarStart {
	return slices.DeleteFunc(slices.Clone(t.started), func(x sidebarStart) bool { return x.created <= t.clearedStarted })
}

// Telling a workstream something, or looking at it again, doesn't affect it.
var asides = []string{"notify", "withdrawNotification", "tick", "writeNote", "answerPrompt"}

// affected are the workstreams to list, each once.
func (t *threadRecord) affected(paths formerPaths) []string {
	var out []string
	add := func(ws string) {
		if ws != "" && !slices.Contains(out, ws) {
			out = append(out, ws)
		}
	}
	for _, x := range t.newStarts() {
		add(x.ws)
	}
	fresh := t.fresh()
	if len(fresh) == 0 {
		return out
	}
	for _, u := range fresh {
		for _, item := range u.Items {
			add(paths.current(item.WS))
		}
	}
	for _, a := range t.actions {
		if !slices.Contains(asides, a.verb) && (a.turn >= fresh[0].Turn || !t.dismissed()) {
			add(a.ws)
		}
	}
	return out
}

// told is what the owner's updates say of one workstream.
type told struct {
	last, wait toldLast // of anything, and of a wait for the merge
	same       string   // last's
	all        []updateItem
}

// toldLast is the line that says something last, but for "no change", and
// since when it was so by the last turn told.
type toldLast struct {
	line *sidebarTold
	at   string
}

// tell puts each of fresh in the words of its time, and says what they told
// of each workstream. Only the last wait for a merge can still stand, and
// only if it is the one there is now, whatever else was told since. A turn
// that stopped halfway told nothing.
func tell(fresh []turnUpdate, paths formerPaths, work map[string]workNow) ([]sidebarUpdate, map[string]*told) {
	var out []sidebarUpdate
	last := map[string]*told{}
	for _, u := range fresh {
		x := sidebarUpdate{u.Turn, u.Ended, u.State, []*sidebarTold{}}
		for _, item := range u.Items {
			ws := paths.current(item.WS)
			line := &sidebarTold{ws, item.Then, item.At, ws != "" && work[ws].state == ""}
			t := last[ws]
			// A step is only told of when it gets stuck, so the same error is
			// a new one.
			again := t != nil && item.Same != "" && item.Same == t.same && item.Then != stepStuck
			if again {
				line.Outcome = "no change"
			}
			at := slices.IndexFunc(x.Items, func(o *sidebarTold) bool { return o.WS == line.WS && o.Outcome == line.Outcome })
			if at < 0 {
				x.Items = append(x.Items, line)
			} else {
				line = x.Items[at]
			}
			if u.State == "idle" {
				if t == nil {
					t = &told{}
					last[ws] = t
				}
				t.all = append(t.all, item)
				if again {
					line = t.last.line
				}
				t.last, t.same = toldLast{line, item.At}, item.Same
				if slices.Contains([]string{reviewPassed, awaitedMerge, leftInFab}, item.Then) {
					t.wait = t.last
				}
			}
		}
		out = append(out, x)
	}
	for ws, t := range last {
		if now := work[ws]; now.state == "merge" && t.wait.line != nil && now.at == t.wait.at {
			t.wait.line.Outcome = "to merge"
		}
	}
	return out, last
}

// says is whether the updates tell where the workstream is now. One that
// goes on is still going on, whatever they say.
func (t *told) says(now workNow) bool {
	if t == nil {
		return false
	}
	switch now.state {
	case "": // deleted: what they say is all there is
		return true
	case "merged", "done":
		return t.last.line.Outcome == "merged" || t.last.line.Outcome == "done"
	case "stopped":
		return t.last.line.Outcome == "abandoned"
	case "merge", "draft":
		return t.wait.line != nil && t.wait.at == now.at
	case "failed":
		return t.last.at == now.at || t.last.line.Outcome == "failed"
	case "question":
		return slices.ContainsFunc(t.all, func(item updateItem) bool {
			return slices.ContainsFunc(now.questions, func(q workQuestion) bool {
				return strings.HasSuffix(item.Same, "\n"+truncate(q.text, 2000)) // as told (stops)
			})
		})
	}
	return false
}

func (t *threadRecord) sidebar(paths formerPaths, work map[string]workNow, trying map[string]bool) *sidebar {
	out := &sidebar{Need: t.need(work, trying), Work: []sidebarWork{}, Proposals: newest(t.proposals)}
	fresh := t.fresh()
	var last map[string]*told
	out.Updates, last = tell(fresh, paths, work)
	for _, ws := range t.affected(paths) {
		if now := work[ws]; !last[ws].says(now) {
			out.Work = append(out.Work, sidebarWork{ws, cmp.Or(now.state, "deleted"), now.at})
		}
	}
	if starts := t.newStarts(); len(fresh)+len(starts) > 0 {
		through := throughUpdate{Turn: t.cleared.turn, Ended: t.cleared.ended, Started: t.clearedStarted}
		if len(fresh) > 0 {
			last := fresh[len(fresh)-1]
			through.Turn, through.Ended = last.Turn, last.Ended
		}
		for _, x := range starts {
			through.Started = max(through.Started, x.created)
		}
		out.Through = &through
	}
	if len(fresh) > 0 {
		out.Since = &sidebarSince{"wrote", t.owner.at}
		if t.dismissed() {
			out.Since = &sidebarSince{"dismissed", t.cleared.at}
		}
	}
	return out
}

// need is what only the owner can settle now. It comes from the work this
// conversation watches or has acted on, not from its updates: neither
// dismissing them nor writing here answers anything. A chief at work is
// trying to answer those of the workstreams in trying.
func (t *threadRecord) need(work map[string]workNow, trying map[string]bool) *sidebarNeed {
	switch t.State {
	case "failed":
		text := "The chief’s last turn failed."
		if why := strings.TrimSpace(firstLine(t.failure)); why != "" {
			text += " " + sentences(why, maxNeedText)
		}
		return &sidebarNeed{Kind: "failed", Text: text}
	case "interrupted":
		return &sidebarNeed{Kind: "interrupted", Text: "The chief was interrupted. What it was doing may have taken effect."}
	case "waiting":
		if t.prompt != "" && t.prompt != "approval" {
			return &sidebarNeed{Kind: "answer"}
		}
		return &sidebarNeed{Kind: "permission"}
	}
	asked := slices.Clone(t.questions)
	seen := map[string]bool{}
	for _, ws := range slices.Concat(t.watches, t.acted) {
		if seen[ws] {
			continue
		}
		seen[ws] = true
		for _, q := range work[ws].questions {
			if !trying[ws] || q.owners {
				asked = append(asked, q.sidebarQuestion)
			}
		}
	}
	asked = slices.CompactFunc(slices.SortedFunc(slices.Values(asked), func(a, b sidebarQuestion) int {
		return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.text, b.text))
	}), func(a, b sidebarQuestion) bool { return a == b })
	if len(asked) == 0 {
		return nil
	}
	return &sidebarNeed{Kind: "answer", Text: sentences(asks(asked[0].text), maxNeedText), More: len(asked) - 1}
}

// asks is a question's first plain paragraph, without its choices.
func asks(question string) string {
	for _, p := range paragraphs.Split(fenced.ReplaceAllString(question, "\n\n"), -1) {
		if p = strings.TrimSpace(p); p != "" && !notPlain.MatchString(p) && !nextStep.MatchString(p) {
			return plainText(lead(p))
		}
	}
	return plainText(firstLine(question))
}

// newest are the proposals listed by name. One whose time isn't known comes
// after all that are.
func newest(ps []sidebarProposal) []sidebarProposal {
	out := append([]sidebarProposal{}, ps...)
	slices.SortStableFunc(out, func(a, b sidebarProposal) int {
		return cmp.Or(cmp.Compare(b.At, a.At), cmp.Compare(b.Slot, a.Slot))
	})
	if len(out) > maxListedProposals {
		out = out[:maxListedProposals-1]
	}
	return out
}

// workNow is where a workstream stands, and since when.
type workNow struct {
	state, at string
	questions []workQuestion
}

type workQuestion struct {
	sidebarQuestion
	owners bool // no chief may answer it
}

func (s *Store) workNow(ctx context.Context, named map[string]bool) (map[string]workNow, error) {
	var ids []string
	for ws := range named {
		ids = append(ids, ws)
	}
	out := map[string]workNow{}
	in := jsonList(ids)
	if err := each(ctx, s.db, func(rows *sql.Rows) error {
		var q workQuestion
		var ws, kind string
		err := rows.Scan(&ws, &kind, &q.text, &q.at)
		q.owners = ownerOnlyQuestion(kind)
		w := out[ws]
		w.questions = append(w.questions, q)
		out[ws] = w
		return err
	}, `SELECT ws,kind,text,asked_at FROM questions WHERE answer IS NULL AND closed_at IS NULL AND ws IN (SELECT value FROM json_each(?1))
		UNION ALL SELECT w.id,'note',n.text,n.created_at FROM workstreams w, json_each(coalesce(w.state->'$.waitingOn','[]')) i JOIN notes n ON n.id=i.value
			WHERE w.id IN (SELECT value FROM json_each(?1)) AND n.kind='QUESTION' AND n.status IN ('OPEN','BLOCKED')
		ORDER BY 4`, in); err != nil {
		return nil, err
	}
	var erring []string
	if err := each(ctx, s.db, func(rows *sql.Rows) error {
		var ws, phase, prs, moved, merge, failure string
		if err := rows.Scan(&ws, &phase, &prs, &moved, &merge, &failure); err != nil {
			return err
		}
		w := out[ws]
		w.at = moved
		switch {
		case phase == "done":
			w.state = "done"
			var pulls []trackedPull
			if err := json.Unmarshal([]byte(prs), &pulls); err != nil {
				return fmt.Errorf("%s: %w", ws, err)
			}
			pulls = slices.DeleteFunc(pulls, func(p trackedPull) bool { return p.Retired })
			if len(pulls) > 0 && !slices.ContainsFunc(pulls, func(p trackedPull) bool { return !strings.EqualFold(p.State, "MERGED") }) {
				w.state = "merged"
			}
		case phase == "abandoned":
			w.state = "stopped"
		case len(w.questions) > 0:
			w.state, w.at = "question", w.questions[0].at
		case phase == "failed":
			w.state = "failed"
		case merge != "":
			w.state, w.at = "merge", merge
			// Left in fab, there is nothing to merge.
			var pulls []trackedPull
			if err := json.Unmarshal([]byte(prs), &pulls); err != nil {
				return fmt.Errorf("%s: %w", ws, err)
			}
			if slices.ContainsFunc(pulls, func(p trackedPull) bool { return !p.Retired && p.held() }) {
				w.state = "draft"
			}
		case phase == "gate":
			w.state = "review"
		default:
			w.state = "running"
		}
		if failure != "" && slices.Contains([]string{"running", "review"}, w.state) {
			erring = append(erring, ws)
		}
		out[ws] = w
		return nil
	}, `SELECT id,phase,iif(phase='done' OR merge_since<>0,coalesce(state->'$.prs','[]'),'[]'),
			coalesce((SELECT at FROM feed WHERE ws=w.id AND type='transition' ORDER BY seq DESC LIMIT 1),created_at),
			iif(merge_since=0,'',coalesce((SELECT at FROM steps WHERE event_seq=merge_since),updated_at)),coalesce(error,'')
		FROM workstreams w WHERE id IN (SELECT value FROM json_each(?))`, in); err != nil {
		return nil, err
	}
	// Not one fab may still get past, as for waking a chief.
	for _, ws := range erring {
		items, err := s.stops(ctx, s.db, ws)
		if err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(items, func(item wakeItem) bool { return item.Kind == "error" }); i >= 0 {
			w := out[ws]
			w.state, w.at = "failed", items[i].At
			out[ws] = w
		}
	}
	return out, nil
}
