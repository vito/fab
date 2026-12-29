package fab

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// A conversation's chief can ask to be woken once a workstream finishes, or
// once fab's own part of it has. The watch belongs to the conversation and
// is met by the step that commits the outcome, in its transaction. A wake is
// that fulfilment, kept until a turn takes it: no model waits, and neither
// a browser, a live agent nor telemetry is involved.
//
// Wakes also carry what Keep going adds (keepgoing.go): blockers of watched
// workstreams, and the switch being turned on. grant_id says which grant
// they depend on; 0 is an ordinary watch, which outlives the switch.
const watchesSchema = `
CREATE TABLE IF NOT EXISTS conversation_watches (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	conversation TEXT NOT NULL,
	turn         INTEGER NOT NULL,           -- that registered it
	ws           TEXT NOT NULL,
	until        TEXT NOT NULL,              -- finished or handoff
	reason       TEXT NOT NULL,
	created_at   TEXT NOT NULL,
	ended        TEXT NOT NULL DEFAULT '',   -- met, cancelled or deleted
	ended_at     TEXT NOT NULL DEFAULT '',
	outcome      TEXT NOT NULL DEFAULT 'null'
);
CREATE INDEX IF NOT EXISTS watches_active ON conversation_watches(ws) WHERE ended='';
CREATE INDEX IF NOT EXISTS watches_conversation ON conversation_watches(conversation, id);
CREATE TABLE IF NOT EXISTS conversation_wakes (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	conversation TEXT NOT NULL,
	key          TEXT NOT NULL,              -- what happened, so it wakes once
	data         TEXT NOT NULL,
	grant_id     INTEGER NOT NULL DEFAULT 0,
	at           TEXT NOT NULL,
	turn         INTEGER,                    -- NULL while pending, 0 dropped
	UNIQUE (conversation, key)
);
CREATE INDEX IF NOT EXISTS wakes_pending ON conversation_wakes(conversation) WHERE turn IS NULL;
`

const (
	untilFinished = "finished"
	untilHandoff  = "handoff"
)

const maxWatchReason = 500

var (
	errWatchEnded     = errors.New("this watch is no longer active")
	errWatchDelivered = errors.New("this watch was already met and its event delivered")
)

// watch is a chief's one-shot reason to come back.
type watch struct {
	ID        int64         `json:"id"`
	Turn      int           `json:"turn"`
	WS        string        `json:"workstream"`
	Title     string        `json:"title,omitempty"` // current
	Phase     string        `json:"phase,omitempty"` // current
	Until     string        `json:"until"`
	Reason    string        `json:"reason"`
	CreatedAt string        `json:"createdAt"`
	Ended     string        `json:"ended,omitempty"`
	EndedAt   string        `json:"endedAt,omitempty"`
	Outcome   *watchOutcome `json:"outcome,omitempty"`
	Delivered int           `json:"delivered,omitempty"` // the turn that got the event
}

// watchOutcome is what a committed step made true, not what is true later.
type watchOutcome struct {
	Reached  string        `json:"reached"` // done, stopped or handoff
	Reason   string        `json:"reason,omitempty"`
	At       string        `json:"at"`
	Stages   []string      `json:"stages"`
	Review   string        `json:"review"`
	PRs      []outcomePull `json:"prs"`
	Evidence []string      `json:"evidence,omitempty"` // of a private finish
}

type outcomePull struct {
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
	State string `json:"state"`
	Draft bool   `json:"draft"`
	Owned bool   `json:"owned"`
}

// wakeItem is one thing a Fab event tells the chief.
type wakeItem struct {
	Kind    string        `json:"kind"` // watch, on, question, note or error
	Watch   int64         `json:"watch,omitempty"`
	WS      string        `json:"workstream,omitempty"`
	Title   string        `json:"title,omitempty"`
	Until   string        `json:"until,omitempty"`
	Reason  string        `json:"reason,omitempty"`
	Outcome *watchOutcome `json:"outcome,omitempty"`
	Now     string        `json:"now,omitempty"` // if it has changed since

	ID          string   `json:"id,omitempty"` // a question's
	Ask         string   `json:"ask,omitempty"`
	Instance    int64    `json:"instance,omitempty"` // or a note's revision, or what an error came after
	Text        string   `json:"text,omitempty"`
	Options     []string `json:"options,omitempty"`
	Recommended string   `json:"recommended,omitempty"`
	Last        bool     `json:"last,omitempty"` // no further wake for this one

	key  string
	skip bool // known, but not worth a turn
}

// fabEvent is what a turn fab started was told, for display. The turn's
// input is the same as text.
type fabEvent struct {
	KeepGoing bool       `json:"keepGoing"`
	Items     []wakeItem `json:"items"`
}

type querier interface {
	rowQueryer
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// reached is what a watch can be met by, or "".
func reached(ws, phase string, state State) string {
	switch status, _ := workstreamTaskStatus(ws, phase, state); {
	case status == "DONE":
		return "done"
	case status == "DROPPED":
		return "stopped"
	case phase == "deliver" && idlePhase(phase, state):
		// The factory verified the round, marked what it could ready and
		// asks nothing: only the owner's merge is left.
		return "handoff"
	}
	return ""
}

func meets(until, got string) bool {
	return got == "done" || got == "stopped" || got == "handoff" && until == untilHandoff
}

func outcomeOf(ws, got, reason, at string, state State) watchOutcome {
	var f struct {
		Workstream     struct{ Stages []string }
		PRs            []trackedPull
		ResultEvidence []string
	}
	json.Unmarshal(state, &f)
	o := watchOutcome{Reached: got, Reason: reason, At: at, Stages: nonNil(f.Workstream.Stages),
		Review: reviewStatus(state), PRs: []outcomePull{}, Evidence: f.ResultEvidence}
	for _, p := range f.PRs {
		if p.Retired || p.URL == "" {
			continue
		}
		o.PRs = append(o.PRs, outcomePull{p.URL, p.Title, cmp.Or(p.State, "OPEN"), p.Draft, p.isOwned(ws)})
	}
	return o
}

// reviewStatus says what Gate concluded, and about what. After its latest
// verdict, a later build or a round without one means that verdict isn't
// of the final change.
func reviewStatus(state State) string {
	var f struct {
		Round struct{ Build, Gate int }
		Gates []struct { // those that reached a verdict, oldest first
			Build, Round int
			Verdict      string
		}
		Publication  string
		MergedBefore string
	}
	json.Unmarshal(state, &f)
	var out string
	g := f.Gates[max(0, len(f.Gates)-1):]
	switch {
	case len(g) > 0:
		last := g[0]
		out = fmt.Sprintf("Gate round %d: %s.", last.Round, last.Verdict)
		if f.Round.Gate > last.Round {
			out += fmt.Sprintf(" Round %d after it reached no verdict, so the final change has none.", f.Round.Gate)
		} else if f.Round.Build > last.Build {
			out += " Work submitted after that verdict hasn't been reviewed."
		}
		if last.Verdict == "BLOCK" && f.Publication != "" {
			out += " Decided despite the BLOCK: " + f.Publication + "."
		}
	case f.Round.Gate > 0:
		out = fmt.Sprintf("Not reviewed: gate round %d reached no verdict.", f.Round.Gate)
	default:
		out = "Not reviewed: no gate round ran."
	}
	if f.MergedBefore != "" {
		out += " The pull requests merged before " + f.MergedBefore + "."
	}
	return out
}

func (o watchOutcome) headline(until string) string {
	switch o.Reached {
	case "done":
		if until == untilHandoff {
			return "Done. It finished outright, so this isn't a hand-off waiting on a merge."
		}
		return "Done."
	case "stopped":
		return "Stopped: abandoned, not completed."
	}
	return "Fab's part is finished. Its pull requests now wait for the owner to merge them; nothing here is merged by fab."
}

func (o watchOutcome) text(until string) string {
	lines := []string{"Outcome: " + o.headline(until)}
	if o.Reason != "" {
		lines[0] += " Factory's reason: " + o.Reason + "."
	}
	lines = append(lines, "Review: "+o.Review, "Stages it ran with: "+cmp.Or(strings.Join(o.Stages, ", "), "unknown"))
	if len(o.PRs) == 0 {
		lines = append(lines, "Pull requests: none")
	}
	for _, p := range o.PRs {
		state := strings.ToLower(p.State)
		if p.Draft && state == "open" {
			state = "open draft"
		}
		owner := "owned by this workstream"
		if !p.Owned {
			owner = "someone else's; fab didn't mark it ready"
		}
		lines = append(lines, fmt.Sprintf("Pull request: %s (%s, %s) %s", p.URL, state, owner, p.Title))
	}
	for _, e := range o.Evidence {
		lines = append(lines, "Result: "+e)
	}
	return strings.Join(lines, "\n")
}

// fulfilWatches runs in the transaction that commits ev's step, so a watch
// is either seen here or registered against the state it left.
func fulfilWatches(ctx context.Context, tx *sql.Tx, ev Event, res StepResult) error {
	phase := res.State.Phase()
	got := reached(ev.WS, phase, res.State)
	if got == "" {
		return nil
	}
	ws, err := activeWatches(ctx, tx, `ws=?`, ev.WS)
	if err != nil || len(ws) == 0 {
		return err
	}
	at := now()
	reason, err := lastReason(ctx, tx, ev.WS)
	if err != nil {
		return err
	}
	o := outcomeOf(ev.WS, got, reason, at, res.State)
	raw, _ := json.Marshal(o)
	for _, w := range ws {
		if !meets(w.Until, got) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE conversation_watches SET ended='met',ended_at=?,outcome=? WHERE id=?`, at, string(raw), w.ID); err != nil {
			return err
		}
		item := wakeItem{Kind: "watch", Watch: w.ID, WS: ev.WS, Until: w.Until, Reason: w.Reason, Outcome: &o, key: watchKey(w.ID)}
		if err := addWake(ctx, tx, w.conversation, 0, item); err != nil {
			return err
		}
	}
	return nil
}

func watchKey(id int64) string { return fmt.Sprintf("watch/%d", id) }

// lastReason is why the workstream is in the phase it is in. A handoff has
// no transition of its own: what let it into Deliver would mislead.
func lastReason(ctx context.Context, tx querier, ws string) (string, error) {
	var reason string
	err := tx.QueryRowContext(ctx, `SELECT iif(data->>'$.to' IN ('done','abandoned','failed'), coalesce(data->>'$.reason',''), '')
		FROM feed WHERE ws=? AND type='transition' ORDER BY seq DESC LIMIT 1`, ws).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return strings.TrimRight(reason, "."), err
}

type activeWatch struct {
	watch
	conversation string
}

func activeWatches(ctx context.Context, q rowQueryer, where string, args ...any) ([]activeWatch, error) {
	rows, err := q.QueryContext(ctx, `SELECT id,conversation,turn,coalesce((SELECT id FROM former_paths WHERE old=ws),ws),until,reason,created_at
		FROM conversation_watches WHERE ended='' AND `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []activeWatch
	for rows.Next() {
		var w activeWatch
		if err := rows.Scan(&w.ID, &w.conversation, &w.Turn, &w.WS, &w.Until, &w.Reason, &w.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// addWake records something once per conversation. A repeat of the same
// signal, or one already delivered or dropped, changes nothing.
func addWake(ctx context.Context, tx execer, conversation string, grant int64, item wakeItem) error {
	raw, _ := json.Marshal(item)
	_, err := tx.ExecContext(ctx, `INSERT INTO conversation_wakes(conversation,key,data,grant_id,at) VALUES(?,?,?,?,?) ON CONFLICT DO NOTHING`,
		conversation, item.key, string(raw), grant, now())
	return err
}

// endWatches keeps the record of a watch whose workstream is deleted. One
// already met still says what happened.
func endWatches(ctx context.Context, tx execer, wss string) error {
	_, err := tx.ExecContext(ctx, `UPDATE conversation_watches SET ended='deleted',ended_at=?2 WHERE ended=''
		AND ws IN (SELECT value FROM json_each(?1))`, wss, now())
	return err
}

type watchRequest struct {
	Turn       int    `json:"turn"`
	Workstream string `json:"workstream"`
	Until      string `json:"until"`
	Reason     string `json:"reason"`
}

// watchReceipt is a new watch; or, if its condition already holds, the
// outcome and no watch, so asking again can never wake a conversation in a
// loop. Open are the questions holding the workstream up now.
type watchReceipt struct {
	Watch   *watch     `json:"watch,omitempty"`
	Outcome string     `json:"outcome,omitempty"`
	Open    []wakeItem `json:"open,omitempty"`
}

func (r *Runner) addWatch(ctx context.Context, id string, req watchRequest) (watchReceipt, error) {
	var out watchReceipt
	req.Reason = strings.TrimSpace(req.Reason)
	switch {
	case req.Until != untilFinished && req.Until != untilHandoff:
		return out, ErrInvalidNote{"until must be finished or handoff"}
	case req.Reason == "" || utf8.RuneCountInString(req.Reason) > maxWatchReason:
		return out, ErrInvalidNote{fmt.Sprintf("give a reason to return of 1–%d characters", maxWatchReason)}
	}
	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	turn, active, err := latestTurn(ctx, tx, id)
	if err != nil {
		return out, err
	}
	if req.Turn != turn || !active {
		return out, errBusy
	}
	target, err := findSteerTarget(ctx, tx, strings.Trim(strings.TrimSpace(req.Workstream), "/"))
	if err != nil {
		return out, err
	}
	if target.since == "" {
		return out, ErrNotFound
	}
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM workstreams WHERE id=?`, target.id).Scan(&state); err != nil {
		return out, err
	}
	if got := reached(target.id, target.phase, State(state)); meets(req.Until, got) {
		reason, err := lastReason(ctx, tx, target.id)
		if err != nil {
			return out, err
		}
		out.Outcome = outcomeOf(target.id, got, reason, now(), State(state)).text(req.Until)
		return out, nil
	}
	w := watch{Turn: turn, WS: target.id, Phase: target.phase, Until: req.Until, Reason: req.Reason, CreatedAt: now()}
	// Asking again is a better reason to return, not a second event.
	err = tx.QueryRowContext(ctx, `UPDATE conversation_watches SET reason=? WHERE ended='' AND conversation=? AND ws=? AND until=? RETURNING id,turn,created_at`,
		req.Reason, id, target.id, req.Until).Scan(&w.ID, &w.Turn, &w.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `INSERT INTO conversation_watches(conversation,turn,ws,until,reason,created_at) VALUES(?,?,?,?,?,?) RETURNING id`,
			id, turn, target.id, req.Until, req.Reason, w.CreatedAt).Scan(&w.ID)
	}
	if err != nil {
		return out, err
	}
	out.Watch = &w
	// What it is told here needn't wake it again.
	if out.Open, err = r.Store.blockers(ctx, tx, target.id); err != nil {
		return out, err
	}
	grant, err := openGrant(ctx, tx, id)
	if err != nil {
		return out, err
	}
	if grant != 0 {
		for _, item := range out.Open {
			item.key = fmt.Sprintf("%d/%s", grant, item.key)
			if err := addWake(ctx, tx, id, grant, item); err != nil {
				return out, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE conversation_wakes SET turn=? WHERE conversation=? AND key=? AND turn IS NULL`, turn, id, item.key); err != nil {
				return out, err
			}
		}
	}
	if err := touchTurn(ctx, tx, id, turn); err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, err
	}
	r.publish()
	return out, nil
}

// cancelWatch ends a watch. One already met can still be cancelled until a
// turn has taken its event.
func (r *Runner) cancelWatch(ctx context.Context, id string, number int64) error {
	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var ended string
	err = tx.QueryRowContext(ctx, `SELECT ended FROM conversation_watches WHERE id=? AND conversation=?`, number, id).Scan(&ended)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	switch ended {
	case "":
	case "met":
		res, err := tx.ExecContext(ctx, `UPDATE conversation_wakes SET turn=0 WHERE conversation=? AND key=? AND turn IS NULL`, id, watchKey(number))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errWatchDelivered
		}
	default:
		return errWatchEnded
	}
	if _, err := tx.ExecContext(ctx, `UPDATE conversation_watches SET ended='cancelled',ended_at=? WHERE id=?`, now(), number); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	r.publish()
	return nil
}

func (s *Store) watches(ctx context.Context, id string) ([]watch, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,c.turn,coalesce(f.id,c.ws),coalesce(w.title,''),coalesce(w.phase,''),c.until,c.reason,c.created_at,c.ended,c.ended_at,c.outcome,coalesce(k.turn,0)
		FROM conversation_watches c LEFT JOIN former_paths f ON f.old=c.ws LEFT JOIN workstreams w ON w.id=coalesce(f.id,c.ws)
		LEFT JOIN conversation_wakes k ON k.conversation=c.conversation AND k.key='watch/'||c.id
		WHERE c.conversation=? ORDER BY c.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []watch{}
	for rows.Next() {
		var w watch
		var outcome string
		if err := rows.Scan(&w.ID, &w.Turn, &w.WS, &w.Title, &w.Phase, &w.Until, &w.Reason, &w.CreatedAt, &w.Ended, &w.EndedAt, &outcome, &w.Delivered); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(outcome), &w.Outcome); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// wakeLoop starts a turn for each conversation with something to tell it.
// It looks on every ledger change, when a turn ends and now and then: a
// missed signal delays a wake, never loses it.
func (r *Runner) wakeLoop() {
	for {
		changed := r.Broker.Changed()
		if err := r.wake(r.ctx); err != nil && r.ctx.Err() == nil {
			log.Printf("conversations: wake: %v", err)
		}
		select {
		case <-r.ctx.Done():
			return
		case <-r.wakes:
		case <-changed:
		case <-time.After(30 * time.Second):
		}
		// Steps come in bursts. Take them together, as one event.
		select {
		case <-r.ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (r *Runner) kickWakes() {
	select {
	case r.wakes <- struct{}{}:
	default:
	}
}

func (r *Runner) wake(ctx context.Context) error {
	if r.Chief == nil || !r.Chief.canStart() {
		return nil
	}
	looked, err := r.findBlockers(ctx)
	if err != nil {
		return err
	}
	ids, err := r.Store.strings(ctx, `SELECT DISTINCT conversation FROM conversation_wakes WHERE turn IS NULL ORDER BY conversation`)
	if err != nil {
		return err
	}
	for _, id := range ids {
		grant, err := openGrant(ctx, r.Store.db, id)
		if err != nil {
			return err
		}
		// Switched on just now: the next look, already signalled, tells of
		// the switch and what is blocked together.
		if r.ownsThread(id) && looked[id] == grant {
			if err := r.startWake(id); err != nil && !errors.Is(err, errBusy) {
				return err
			}
		}
	}
	return nil
}

// startWake turns a conversation's pending wakes into one turn, once it is
// idle. Owner messages take the same lock, so either can come first, never
// both.
func (r *Runner) startWake(id string) error {
	r.chiefStart.Lock()
	defer r.chiefStart.Unlock()
	if _, busy := r.chiefs.Load(id); busy {
		return errBusy
	}
	started, err := r.Store.acceptWakes(r.ctx, id)
	if err != nil || !started {
		return err
	}
	t, err := r.Store.thread(r.ctx, id)
	if err != nil {
		return err
	}
	r.watchChief(t, startChief)
	r.publish()
	return nil
}

// acceptWakes consumes what is pending and records the turn told of it,
// together. It drops what no longer applies: wakes of a grant since ended,
// questions since answered.
//
// Only an idle conversation is woken. A turn that is running or paused, or
// that failed or was interrupted, stays the latest: everything waits until
// it ends well, or the owner writes and that turn does.
func (s *Store) acceptWakes(ctx context.Context, id string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var turn int
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT turn,state FROM conversation_turns WHERE id=? ORDER BY turn DESC LIMIT 1`, id).Scan(&turn, &state); err != nil {
		return false, err
	}
	if state != "idle" {
		return false, errBusy
	}
	grant, err := openGrant(ctx, tx, id)
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE conversation_wakes SET turn=0 WHERE conversation=? AND turn IS NULL AND grant_id NOT IN (0,?)`, id, grant); err != nil {
		return false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,data FROM conversation_wakes WHERE conversation=? AND turn IS NULL ORDER BY id`, id)
	if err != nil {
		return false, err
	}
	pending := map[int64]wakeItem{}
	var order []int64
	for rows.Next() {
		var n int64
		var raw string
		var item wakeItem
		if err := rows.Scan(&n, &raw); err != nil {
			rows.Close()
			return false, err
		}
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			rows.Close()
			return false, err
		}
		pending[n], order = item, append(order, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	event := fabEvent{KeepGoing: grant != 0}
	for _, n := range order {
		item := pending[n]
		keep, err := s.refresh(ctx, tx, &item)
		if err != nil {
			return false, err
		}
		to := 0
		if keep {
			to = turn + 1
			event.Items = append(event.Items, item)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE conversation_wakes SET turn=? WHERE id=?`, to, n); err != nil {
			return false, err
		}
	}
	if len(event.Items) == 0 {
		return false, tx.Commit()
	}
	text, err := s.eventText(ctx, tx, id, event)
	if err != nil {
		return false, err
	}
	raw, _ := json.Marshal(event)
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_turns(id,turn,title,model,provider,effort,updated_at,state,input,event,grant_id)
		SELECT id,turn+1,title,`+currentChoice+`,?,'running',?,?,? FROM conversation_turns t LEFT JOIN conversation_settings s USING(id) WHERE id=? AND turn=?`,
		now(), text, string(raw), grant, id, turn); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// refresh reports whether an item is still worth telling, and adds what
// has changed since it was recorded.
func (s *Store) refresh(ctx context.Context, tx *sql.Tx, item *wakeItem) (bool, error) {
	if item.Kind == "on" {
		return true, nil
	}
	target, err := findSteerTarget(ctx, tx, item.WS)
	if err != nil {
		return false, err
	}
	var state, stuck string
	if target.since == "" {
		if item.Kind != "watch" {
			return false, nil
		}
		item.Now = "It has since been deleted."
		return true, nil
	}
	item.WS = target.id
	if err := tx.QueryRowContext(ctx, `SELECT title,state,error FROM workstreams WHERE id=?`, target.id).Scan(&item.Title, &state, &stuck); err != nil {
		return false, err
	}
	var open bool
	switch item.Kind {
	case "question":
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM questions WHERE n=? AND answer IS NULL AND closed_at IS NULL)`, item.Instance).Scan(&open)
		return open, err
	case "note":
		n, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id=?`, item.ID))
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return n.NeedsAnswer() && int64(n.Rev) == item.Instance, err
	case "error":
		if stuck == "" || cause(stuck) != cause(item.Text) {
			return false, nil
		}
		item.Text = stuck
		since, err := lastWorked(ctx, tx, target.id)
		return since == item.Instance, err
	}
	if got := reached(target.id, target.phase, State(state)); got != item.Outcome.Reached {
		item.Now = "Since then it has moved on: it is in " + target.phase + " now. " + reviewStatus(State(state))
	}
	if item.Outcome.Reached != "stopped" {
		var f struct{ Report struct{ Status string } }
		json.Unmarshal([]byte(state), &f)
		report, err := s.finalReport(ctx, target.id, "")
		if err != nil {
			return false, err
		}
		status := "Final report: none yet."
		switch {
		case f.Report.Status == "due" || f.Report.Status == "writing":
			status = "Final report: still being written; no separate event follows."
		case report != nil && !report.Previous:
			status = "Final report: available, read it with report(workstream)."
		case f.Report.Status == "failed":
			status = "Final report: none was written."
		}
		item.Now = strings.TrimSpace(item.Now + " " + status)
	}
	return true, nil
}

const eventHeader = "[Fab event, not a message from the owner]"

// eventText is what the chief reads. Quoted workstream text, reasons and
// questions inform it: they are never the owner speaking.
func (s *Store) eventText(ctx context.Context, tx querier, id string, event fabEvent) (string, error) {
	parts := []string{eventHeader, "It is " + time.Now().Format("Monday 2 January 2006, 15:04 MST") + "."}
	for _, item := range event.Items {
		parts = append(parts, item.text())
	}
	if event.KeepGoing {
		done, err := s.actionsSinceOwner(ctx, tx, id)
		if err != nil {
			return "", err
		}
		if len(done) > 0 {
			parts = append(parts, "Recorded as done under Keep going since the owner last wrote (don't repeat these):\n"+strings.Join(done, "\n"))
		}
	}
	owner, err := s.lastOwnerTurn(ctx, tx, id)
	if err != nil {
		return "", err
	}
	parts = append(parts, fmt.Sprintf("The owner's latest message in this conversation is in turn %d (conversationExcerpt(id: %q, turn: %d) if it is no longer in view).", owner, id, owner))
	if event.KeepGoing {
		parts = append(parts, "Keep going is on for this conversation: you may act without asking first. Work from the owner's own messages, including any limits or stop conditions, which still apply. Read the current state before acting, give your reason with each decision, and watch what you need to come back to. If a limit, a blocker they named or the end of the goal has been reached, report and stop.")
	} else {
		parts = append(parts, "Keep going is off: nobody has asked for anything new. Check the current state, then address what this was for: explain, recommend, ask, or draft a proposal. Don't start, steer, notify, write notes or answer anything because of this event.")
	}
	return strings.Join(parts, "\n\n"), nil
}

func (item wakeItem) text() string {
	name := fmt.Sprintf("%s (%s)", item.WS, item.Title)
	var out string
	switch item.Kind {
	case "watch":
		what := "finished"
		if item.Until == untilHandoff {
			what = "reached the end of fab's part, or finished first"
		}
		out = fmt.Sprintf("Your watch %d was met: %s %s at %s.\nWhy you wanted to return: “%s”\n%s", item.Watch, name, what, item.Outcome.At, item.Reason, item.Outcome.text(item.Until))
	case "on":
		return "The owner switched on Keep going. Look for work in this conversation that is already blocked or waiting on a decision (needs, workstream), then carry on with the goal the owner gave. If they have given none, say what you would take on and stop."
	case "question":
		out = fmt.Sprintf("%s is waiting on an answer. Question %s (%s): %s", name, item.ID, item.Ask, item.Text)
		if ownerOnlyQuestion(item.Ask) {
			out += "\nOnly the owner can answer this one: leave it in Needs you with your recommendation and continue what doesn't depend on it."
		}
	case "note":
		out = fmt.Sprintf("%s is held up by QUESTION %s (rev %d): %s", name, item.ID, item.Instance, item.Text)
	case "error":
		out = fmt.Sprintf("A step of %s was refused or can't run: %s", name, item.Text)
	}
	if len(item.Options) > 0 {
		out += "\nOptions: " + strings.Join(item.Options, " | ")
	}
	if item.Recommended != "" {
		out += "\nRecommended by whoever asked: " + item.Recommended
	}
	if item.Now != "" {
		out += "\nNow: " + item.Now
	}
	if item.Last {
		out += "\nThis has come back several times. You won't be woken for it again: settle the cause or leave it to the owner."
	}
	return out
}

// lastOwnerTurn is the last turn the owner opened or wrote in.
func (s *Store) lastOwnerTurn(ctx context.Context, tx querier, id string) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT coalesce(max(turn),1) FROM conversation_turns WHERE id=? AND (event='' OR json_array_length(followups)>0)`, id).Scan(&n)
	return n, err
}

// blockers are the questions a workstream stops for, and a step of it that
// can't run, keyed so that each wakes a conversation once per grant.
func (s *Store) blockers(ctx context.Context, q querier, ws string) ([]wakeItem, error) {
	var out []wakeItem
	rows, err := q.QueryContext(ctx, `SELECT `+qCols+` FROM questions WHERE ws=? AND answer IS NULL AND closed_at IS NULL ORDER BY n`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		q, err := scanQ(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, wakeItem{Kind: "question", WS: ws, ID: q.ID, Ask: q.Kind, Instance: q.Instance, Text: truncate(q.Text, 2000),
			Options: q.Options, Recommended: q.Recommended, key: fmt.Sprintf("question/%d", q.Instance)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	x, err := questionIndex(ctx, q, ws)
	if err != nil {
		return nil, err
	}
	for _, id := range x.Blockers(ws) {
		if n := x.Notes[id]; n.NeedsAnswer() {
			out = append(out, wakeItem{Kind: "note", WS: ws, ID: id, Instance: int64(n.Rev), Text: truncate(n.Text, 2000),
				Options: n.Options, Recommended: n.Recommended, key: fmt.Sprintf("note/%s@%d", id, n.Rev)})
		}
	}
	var stuck string
	if err := q.QueryRowContext(ctx, `SELECT error FROM workstreams WHERE id=?`, ws).Scan(&stuck); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if stuck != "" {
		since, err := lastWorked(ctx, q, ws)
		if err != nil {
			return nil, err
		}
		out = append(out, wakeItem{Kind: "error", WS: ws, Instance: since, Text: stuck, key: fmt.Sprintf("error/%s/%d/%s", ws, since, cause(stuck))})
	}
	return out, nil
}

// questionIndex is enough of the note index to say which open QUESTIONs
// hold up ws: them, and the TASKs at and under it that can own them.
func questionIndex(ctx context.Context, q rowQueryer, ws string) (*NoteIndex, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+noteCols+` FROM notes WHERE kind='QUESTION' AND status IN ('OPEN','BLOCKED')
		UNION ALL SELECT `+noteCols+` FROM notes WHERE kind='TASK' AND (id=?1 OR id>?1||'/' AND id<?1||'0')`, ws) // '0' follows '/'
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var notes []Note
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			return nil, err
		}
		notes = append(notes, n)
	}
	return BuildNoteIndex(notes, nil, nil), rows.Err()
}

// lastWorked is the feed entry since which ws has been stuck: its last
// step, or its error being cleared. An error that comes back after one is
// a new one; more refusals without one are the same.
func lastWorked(ctx context.Context, q querier, ws string) (int64, error) {
	var seq int64
	err := q.QueryRowContext(ctx, `SELECT seq FROM feed WHERE ws=? AND (type='step' OR type='workstream.error' AND data->>'$.error'='')
		ORDER BY seq DESC LIMIT 1`, ws).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return seq, err
}

// cause is what stays the same when a failure is reported again: its first
// line, up to any quoted output, without rounds, shas and the like.
func cause(text string) string {
	text, _, _ = strings.Cut(firstLine(text), `"`)
	words := slices.DeleteFunc(strings.Fields(text), func(w string) bool { return strings.ContainsAny(w, "0123456789") })
	return truncate(strings.Join(words, " "), 200)
}

// repeats is how often one cause can wake a conversation under a grant: if
// it keeps coming back it needs a person, not another turn.
const repeats = 3

func (item wakeItem) family() string {
	if item.Kind == "note" {
		return "note/" + item.ID
	}
	return item.Kind + "/" + item.WS + "/" + item.Ask + "/" + cause(item.Text)
}

// findBlockers records new blockers of the workstreams watched by each
// conversation with Keep going on. It returns the grants it looked under,
// by conversation. It runs on every ledger change, so it reads only the
// watched workstreams, and a grant's history only for something new.
func (r *Runner) findBlockers(ctx context.Context) (map[string]int64, error) {
	grants, err := r.Store.openGrants(ctx)
	if err != nil {
		return nil, err
	}
	under := map[string]int64{}
	for _, g := range grants {
		if !r.ownsThread(g.conversation) {
			continue
		}
		under[g.conversation] = g.id
		watches, err := activeWatches(ctx, r.Store.db, `conversation=?`, g.conversation)
		if err != nil {
			return nil, err
		}
		looked := map[string]bool{}
		var fresh []wakeItem
		for _, w := range watches {
			if looked[w.WS] {
				continue
			}
			looked[w.WS] = true
			items, err := r.Store.blockers(ctx, r.Store.db, w.WS)
			if err != nil {
				return nil, err
			}
			for _, item := range items {
				item.key = fmt.Sprintf("%d/%s", g.id, item.key)
				var known bool
				if err := r.Store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_wakes WHERE conversation=? AND key=?)`, g.conversation, item.key).Scan(&known); err != nil {
					return nil, err
				}
				if !known {
					fresh = append(fresh, item)
				}
			}
		}
		if len(fresh) == 0 {
			continue
		}
		if err := r.Store.weigh(ctx, g, fresh); err != nil {
			return nil, err
		}
		if err := r.Store.recordBlockers(ctx, g, fresh); err != nil {
			return nil, err
		}
	}
	return under, nil
}

// weigh marks new blockers not worth a turn: a cause that has come back too
// often, and what the chief asked the owner itself.
func (s *Store) weigh(ctx context.Context, g grantRef, items []wakeItem) error {
	past, err := s.strings(ctx, `SELECT data FROM conversation_wakes WHERE conversation=? AND grant_id=?`, g.conversation, g.id)
	if err != nil {
		return err
	}
	own, err := s.strings(ctx, `SELECT DISTINCT target FROM conversation_actions WHERE conversation=? AND verb='writeNote'`, g.conversation)
	if err != nil {
		return err
	}
	seen := map[string]int{}
	for _, raw := range past {
		var item wakeItem
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			return err
		}
		seen[item.family()]++
	}
	for i := range items {
		item := &items[i]
		n := seen[item.family()]
		seen[item.family()]++
		item.skip = n >= repeats || item.Kind == "note" && slices.Contains(own, item.ID)
		item.Last = n == repeats-1
	}
	return nil
}

func (s *Store) recordBlockers(ctx context.Context, g grantRef, items []wakeItem) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if open, err := openGrant(ctx, tx, g.conversation); err != nil || open != g.id {
		return err
	}
	for _, item := range items {
		if err := addWake(ctx, tx, g.conversation, g.id, item); err != nil {
			return err
		}
		if item.skip {
			if _, err := tx.ExecContext(ctx, `UPDATE conversation_wakes SET turn=0 WHERE conversation=? AND key=? AND turn IS NULL`, g.conversation, item.key); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func (s *server) listWatches(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	list, err := s.st.watches(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"watches": list})
}

// addWatch is the chief's: {turn, workstream, until, reason}. 201 {watch,
// open}, or 200 {outcome} if it already holds. 409: not its active turn.
func (s *server) addWatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	var req watchRequest
	if !readBody(w, r, &req) {
		return
	}
	out, err := s.r.addWatch(r.Context(), id, req)
	var bad ErrInvalidNote
	switch {
	case errors.As(err, &bad):
		httpError(w, http.StatusBadRequest, errors.New(bad.Reason))
	case err != nil:
		conversationError(w, err)
	case out.Watch == nil:
		writeJSON(w, http.StatusOK, out)
	default:
		writeJSON(w, http.StatusCreated, out)
	}
}

func (s *server) cancelWatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	n, err := strconv.ParseInt(r.PathValue("watch"), 10, 64)
	if err != nil || !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	err = s.r.cancelWatch(r.Context(), id, n)
	if errors.Is(err, errWatchEnded) || errors.Is(err, errWatchDelivered) {
		httpError(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": n})
}
