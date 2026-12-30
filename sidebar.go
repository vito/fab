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
	"unicode/utf8"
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
	text         TEXT NOT NULL DEFAULT '',  -- from the chief's own public reply
	next         TEXT NOT NULL DEFAULT '',
	joined       INTEGER NOT NULL DEFAULT 0, -- the owner wrote during it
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

type updateItem struct {
	WS    string `json:"workstream,omitempty"`
	Phase string `json:"phase,omitempty"`
	Label string `json:"label,omitempty"`
	Same  string `json:"same,omitempty"` // equal for the same wait, told again
}

type turnUpdate struct {
	Turn         int
	State, Ended string
	Items        []updateItem
	Text, Next   string
	Joined       bool
}

// sidebar is what a conversation's row says beyond its title and state. It
// is the owner's: a chief isn't sent it.
type sidebar struct {
	Need      *sidebarNeed      `json:"need,omitempty"`
	Updates   *sidebarUpdates   `json:"updates,omitempty"`
	Work      []sidebarWork     `json:"work"`
	Proposals []sidebarProposal `json:"proposals"`         // the newest; the conversation's pending counts all
	Through   *throughUpdate    `json:"through,omitempty"` // what dismissing it clears
}

type sidebarNeed struct {
	Kind string `json:"kind"` // answer, permission, failed or interrupted
	Text string `json:"text,omitempty"`
	More int    `json:"more,omitempty"`
}

type sidebarUpdates struct {
	Count  int    `json:"count"`
	First  int    `json:"first"`
	Text   string `json:"text,omitempty"`
	Next   string `json:"next,omitempty"`
	Again  int    `json:"again,omitempty"` // later ones that only repeat a wait
	Told   bool   `json:"told,omitempty"`  // the need says all of it
	Latest struct {
		updateItem
		State string `json:"state"`
		More  int    `json:"more,omitempty"`
	} `json:"latest"`
	Actions map[string]int  `json:"actions"` // the chief's own decisions, by verb
	Recent  []sidebarRecent `json:"recent"`  // newest first
	Since   struct {
		Why string `json:"why"` // wrote or dismissed
		At  string `json:"at,omitempty"`
	} `json:"since"`
}

type sidebarRecent struct {
	Turn  int    `json:"turn"`
	At    string `json:"at"`
	State string `json:"state"`
	Text  string `json:"text,omitempty"`
}

type sidebarWork struct {
	WS    string `json:"workstream"`
	State string `json:"state"` // running, review, merge, merged, done, question, failed, stopped or deleted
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
	return updateItem{item.WS, item.Phase, item.Label, same}
}

// recordUpdate keeps what the list says of a turn fab started, as it ends.
func recordUpdate(ctx context.Context, tx *sql.Tx, id string, number int, state, ended string, output []AgentMessage) error {
	var event string
	var joined bool
	if err := tx.QueryRowContext(ctx, `SELECT event,json_array_length(followups)>0 FROM conversation_turns WHERE id=? AND turn=?`, id, number).Scan(&event, &joined); err != nil {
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
	var text, next string
	// What a turn that stopped halfway last said is no conclusion.
	if state == "idle" {
		text, next = gist(lastReply(output))
	}
	raw, _ := json.Marshal(items)
	_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO conversation_updates(conversation,turn,state,ended,items,text,next,joined) VALUES(?,?,?,?,?,?,?,?)`,
		id, number, state, ended, string(raw), text, next, joined)
	return err
}

// migrateUpdates records the updates of turns that ended before fab kept
// them. Only those the list can still show.
func migrateUpdates(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.turn FROM conversation_turns t WHERE t.event!=''
		AND t.turn>(SELECT coalesce(max(o.turn),0) FROM conversation_turns o WHERE o.id=t.id AND o.event='')
		AND NOT EXISTS(SELECT 1 FROM conversation_updates u WHERE u.conversation=t.id AND u.turn=t.turn)
		AND t.state IN ('idle','failed','interrupted')`)
	if err != nil {
		return err
	}
	var missing []turn
	for rows.Next() {
		var x turn
		if err := rows.Scan(&x.ID, &x.Number); err != nil {
			rows.Close()
			return err
		}
		missing = append(missing, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(missing) == 0 {
		return err
	}
	for _, x := range missing {
		var raw, ended string
		if err := tx.QueryRowContext(ctx, `SELECT output,state,coalesce(completed_at,updated_at) FROM conversation_turns WHERE id=? AND turn=?`, x.ID, x.Number).Scan(&raw, &x.State, &ended); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(raw), &x.Output); err != nil {
			return err
		}
		if err := recordUpdate(ctx, tx, x.ID, x.Number, x.State, ended, x.Output); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// lastReply is the text of the last thing the chief said, without its
// reasoning or its calls.
func lastReply(output []AgentMessage) string {
	for _, m := range slices.Backward(output) {
		if m.Role != "ASSISTANT" {
			continue
		}
		var text []string
		for _, b := range m.Blocks {
			if b.Kind == "TEXT" {
				text = append(text, b.Text)
			}
		}
		if s := strings.TrimSpace(strings.Join(text, "\n\n")); s != "" {
			return s
		}
	}
	return ""
}

var (
	fenced     = regexp.MustCompile("(?s)```.*?(```|$)")
	paragraphs = regexp.MustCompile(`\n[ \t]*\n`)
	notPlain   = regexp.MustCompile(`^(#{1,6} |\||!\[|>|[-*+] |\d+[.)] |<)`)
	interrupts = regexp.MustCompile(`\n[ \t]*(#{1,6} |\||>|[-*+] |1[.)] )`) // a paragraph, without a blank line
	listItem   = regexp.MustCompile(`^([-*+]|\d+[.)])[ \t]+(\[[ xX]\][ \t]+)?`)
	nextItem   = regexp.MustCompile(`\n[ \t]*([-*+]|\d+[.)])[ \t]`)
	nextStep   = regexp.MustCompile(`(?i)^(\*\*)?(next( steps?)?|recommended|recommendation)(\*\*)?\s*:(\*\*)?\s*`)
	mdLink     = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	mdEmphasis = regexp.MustCompile(`(^|\W)_([^_]+)_(\W|$)`)
)

const (
	maxGist   = 230
	maxNext   = 180
	maxRecent = 110
)

// gist is what a reply says first, in a sentence or two, and the next step if
// it labels one, the first of a list. Nothing here is written for the chief:
// no plain paragraph, no gist.
func gist(reply string) (text, next string) {
	labelled := false
	ps := paragraphs.Split(fenced.ReplaceAllString(reply, "\n\n"), -1)
	for i, p := range ps {
		p = strings.TrimSpace(p)
		label := nextStep.FindString(p)
		if label != "" {
			labelled = true
			p = p[len(label):]
		}
		if p == "" { // a label can stand over its list
			continue
		}
		switch {
		case labelled:
			if next == "" {
				next = sentences(plainText(firstStep(p)), maxNext)
				if first, size := utf8.DecodeRuneInString(next); size > 0 {
					next = string(unicode.ToUpper(first)) + next[size:]
				}
			}
			labelled = false
		case text == "" && !notPlain.MatchString(p):
			said := lead(p)
			list := p[len(said):]
			if list == "" && i+1 < len(ps) {
				list = ps[i+1]
			}
			text = sentences(introduced(plainText(said), strings.TrimSpace(list)), maxGist)
		}
	}
	return text, next
}

// introduced is what a paragraph says, given what follows it. Words that only
// introduce a list take its first item with them, or go.
func introduced(said, list string) string {
	if !strings.HasSuffix(said, ":") {
		return said
	}
	if listItem.MatchString(list) {
		step := firstStep(list)
		if item := plainText(step); item != "" && !notPlain.MatchString(step) && !strings.HasSuffix(item, ":") {
			return said + " " + item
		}
	}
	return said[:max(strings.LastIndex(said, ". "), strings.LastIndex(said, "! "), strings.LastIndex(said, "? "))+1]
}

// lead is a paragraph up to a list or the like right under it.
func lead(p string) string {
	if at := interrupts.FindStringIndex(p); at != nil {
		return p[:at[0]]
	}
	return p
}

// firstStep is what follows a label: a sentence, or the first item of a list.
func firstStep(p string) string {
	if marker := listItem.FindString(p); marker != "" {
		p = p[len(marker):]
		if at := nextItem.FindStringIndex(p); at != nil {
			p = p[:at[0]]
		}
		return p
	}
	if notPlain.MatchString(p) {
		return ""
	}
	return lead(p)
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
	manyWork           = 3 // from here an entry has a timeline and a longer summary (Sidebar.elm)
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
	own      bool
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
		{`SELECT conversation,turn,state,ended,items,text,next,joined FROM conversation_updates x WHERE turn>` + sinceOwner + ` ORDER BY conversation,turn`, func(rows *sql.Rows) error {
			var id, items string
			var u turnUpdate
			if err := rows.Scan(&id, &u.Turn, &u.State, &u.Ended, &items, &u.Text, &u.Next, &u.Joined); err != nil {
				return err
			}
			t := of(id)
			err := json.Unmarshal([]byte(items), &u.Items)
			t.updates = append(t.updates, u)
			return err
		}},
		{`SELECT conversation,turn,verb,ws,grant_id!=0 FROM conversation_actions x WHERE turn>=` + sinceOwner + ` ORDER BY id`, func(rows *sql.Rows) error {
			var id string
			var a threadAction
			err := rows.Scan(&id, &a.turn, &a.verb, &a.ws, &a.own)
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

// repeats is whether u only told the chief again of waits it had dealt with,
// and it did nothing about them. A turn that stopped halfway dealt with none.
func (t *threadRecord) repeats(u turnUpdate) bool {
	if u.Joined || u.State != "idle" || len(u.Items) == 0 || slices.ContainsFunc(t.actions, func(a threadAction) bool { return a.turn == u.Turn }) {
		return false
	}
	return !slices.ContainsFunc(u.Items, func(item updateItem) bool {
		return item.Same == "" || !slices.ContainsFunc(t.updates, func(b turnUpdate) bool {
			return b.Turn < u.Turn && b.State == "idle" && slices.ContainsFunc(b.Items, func(x updateItem) bool { return x.Same == item.Same })
		})
	})
}

// tells is whether need says all that u is about: that a turn stopped, or
// questions in asked. A turn in which the chief did something, or the owner
// wrote, is about more.
func (t *threadRecord) tells(u turnUpdate, need *sidebarNeed, asked map[string][]string, paths formerPaths) bool {
	if need == nil {
		return false
	}
	if need.Kind == "failed" || need.Kind == "interrupted" {
		return u.State != "idle"
	}
	if u.Joined || len(u.Items) == 0 || slices.ContainsFunc(t.actions, func(a threadAction) bool { return a.turn == u.Turn }) {
		return false
	}
	return !slices.ContainsFunc(u.Items, func(item updateItem) bool {
		return !slices.ContainsFunc(asked[paths.current(item.WS)], func(text string) bool {
			return strings.HasSuffix(item.Same, "\n"+truncate(text, 2000)) // as told (stops)
		})
	})
}

func (t *threadRecord) sidebar(paths formerPaths, work map[string]workNow, trying map[string]bool) *sidebar {
	out := &sidebar{Work: []sidebarWork{}, Proposals: newest(t.proposals)}
	for _, ws := range t.affected(paths) {
		out.Work = append(out.Work, sidebarWork{ws, cmp.Or(work[ws].state, "deleted"), work[ws].at})
	}
	fresh := t.fresh()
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
	var asked map[string][]string
	out.Need, asked = t.need(work, trying)
	news := fresh
	if len(out.Work) < manyWork {
		// A short entry has no room to say it twice, nor to leave out the rest.
		news = slices.DeleteFunc(slices.Clone(fresh), func(u turnUpdate) bool { return t.tells(u, out.Need, asked, paths) })
	}
	out.Updates = t.summary(fresh, news)
	return out
}

// summary is what came of fresh. Its words are from news, those that tell
// more than the need does, if any do.
func (t *threadRecord) summary(fresh, news []turnUpdate) *sidebarUpdates {
	if len(fresh) == 0 {
		return nil
	}
	last := fresh[len(fresh)-1]
	out := &sidebarUpdates{Count: len(fresh), First: fresh[0].Turn, Told: len(news) == 0, Actions: map[string]int{}, Recent: []sidebarRecent{}}
	if out.Told {
		news = fresh
	}
	out.Since.Why, out.Since.At = "wrote", t.owner.at
	if t.dismissed() {
		out.Since.Why, out.Since.At = "dismissed", t.cleared.at
	}
	// The latest reply about something new, else the first at all. One that
	// can't be summed up still outdates those before it: then the list says
	// what the turn was about.
	from := -1
	wordless := func(u turnUpdate) bool { return u.Text == "" && u.Next == "" }
	for i, u := range news {
		if u.State == "idle" && (from < 0 || !t.repeats(u) || wordless(news[from]) && !wordless(u)) {
			from = i
		}
	}
	about := news[len(news)-1]
	if from >= 0 {
		about = last
		out.Text, out.Next = news[from].Text, news[from].Next
		if wordless(news[from]) {
			about = news[from]
		}
		for _, u := range news[from+1:] {
			if t.repeats(u) {
				out.Again++
			}
		}
	}
	out.Latest.State, out.Latest.More = about.State, max(0, len(about.Items)-1)
	if len(about.Items) > 0 {
		out.Latest.updateItem = about.Items[0]
		out.Latest.Same = "" // for telling repeats, here
	}
	for _, a := range t.actions {
		if a.own && a.turn >= fresh[0].Turn && a.turn <= last.Turn {
			out.Actions[a.verb]++
		}
	}
	for _, u := range slices.Backward(fresh[max(0, len(fresh)-4):]) {
		out.Recent = append(out.Recent, sidebarRecent{u.Turn, u.Ended, u.State, sentences(u.Text, maxRecent)})
	}
	return out
}

// need is what only the owner can settle now. It comes from the work this
// conversation watches or has acted on, not from its updates: neither
// dismissing them nor writing here answers anything. With it are the
// questions it counts, by workstream. A chief at work is trying to answer
// those of the workstreams in trying.
func (t *threadRecord) need(work map[string]workNow, trying map[string]bool) (*sidebarNeed, map[string][]string) {
	switch t.State {
	case "failed":
		text := "The chief’s last turn failed."
		if why := strings.TrimSpace(firstLine(t.failure)); why != "" {
			text += " " + sentences(why, maxNeedText)
		}
		return &sidebarNeed{Kind: "failed", Text: text}, nil
	case "interrupted":
		return &sidebarNeed{Kind: "interrupted", Text: "The chief was interrupted. What it was doing may have taken effect."}, nil
	case "waiting":
		if t.prompt != "" && t.prompt != "approval" {
			return &sidebarNeed{Kind: "answer"}, nil
		}
		return &sidebarNeed{Kind: "permission"}, nil
	}
	asked, of := slices.Clone(t.questions), map[string][]string{}
	seen := map[string]bool{}
	for _, ws := range slices.Concat(t.watches, t.acted) {
		if seen[ws] {
			continue
		}
		seen[ws] = true
		for _, q := range work[ws].questions {
			if !trying[ws] || q.owners {
				asked, of[ws] = append(asked, q.sidebarQuestion), append(of[ws], q.text)
			}
		}
	}
	asked = slices.CompactFunc(slices.SortedFunc(slices.Values(asked), func(a, b sidebarQuestion) int {
		return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.text, b.text))
	}), func(a, b sidebarQuestion) bool { return a == b })
	if len(asked) == 0 {
		return nil, nil
	}
	return &sidebarNeed{Kind: "answer", Text: sentences(asks(asked[0].text), maxNeedText), More: len(asked) - 1}, of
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
	}, `SELECT id,phase,iif(phase='done',coalesce(state->'$.prs','[]'),'[]'),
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
