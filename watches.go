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

// A conversation's chief can watch a workstream. Whenever it can't advance
// on its own, the chief is told where it stopped and why (stops.go), until
// it is done or abandoned, or the watch is cancelled.
//
// Watches and wakes are apart. A watch is one conversation's subscription
// to one workstream. A wake is one thing that happened, keyed so that it is
// told once, and kept until a turn takes it: no model waits, and neither a
// browser, a live agent nor telemetry is involved. How a workstream ends is
// recorded by the step that commits it; its other stops are found by
// looking, and looked at again before they are told.
//
// Wakes also carry the owner switching on Keep going (keepgoing.go). Only
// that depends on a grant: grant_id is 0 for everything a watch causes,
// which is the same with the switch on or off.
const watchesSchema = `
CREATE TABLE IF NOT EXISTS conversation_watches (
	id           INTEGER PRIMARY KEY AUTOINCREMENT,
	conversation TEXT NOT NULL,
	turn         INTEGER NOT NULL,           -- that registered it
	ws           TEXT NOT NULL,
	until        TEXT NOT NULL,              -- '', since a watch lasts until the end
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

const maxWatchReason = 500

var (
	errWatchEnded     = errors.New("this watch is no longer active")
	errWatchDelivered = errors.New("this watch has ended and its last event was delivered")
	errNotWatching    = errors.New("this conversation isn’t watching that workstream")
)

// watch is a chief's reason to come back whenever a workstream stops.
type watch struct {
	ID        int64         `json:"id"`
	Turn      int           `json:"turn"`
	WS        string        `json:"workstream"`
	Title     string        `json:"title,omitempty"` // current
	Phase     string        `json:"phase,omitempty"` // current
	Reason    string        `json:"reason"`
	CreatedAt string        `json:"createdAt"`
	Ended     string        `json:"ended,omitempty"`
	EndedAt   string        `json:"endedAt,omitempty"`
	Outcome   *watchOutcome `json:"outcome,omitempty"`
	Delivered int           `json:"delivered,omitempty"` // the turn told how it ended
	Returns   []watchReturn `json:"returns"`             // the turns it caused, oldest first
}

type watchReturn struct {
	Turn  int    `json:"turn"`
	At    string `json:"at,omitempty"` // when the workstream stopped
	Phase string `json:"phase,omitempty"`
	Label string `json:"label,omitempty"`
}

// watchOutcome is what a committed step made true, not what is true later.
type watchOutcome struct {
	Reached  string        `json:"reached"` // done, stopped or handoff
	Reason   string        `json:"reason,omitempty"`
	At       string        `json:"at"`
	Stages   []string      `json:"stages"`
	Review   string        `json:"review"`
	PRs      []outcomePull `json:"prs"`
	Held     bool          `json:"held,omitempty"` // its draft was left in fab
	Evidence []string      `json:"evidence,omitempty"` // of a private finish
}

type outcomePull struct {
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
	State string `json:"state"`
	Draft bool   `json:"draft"`
	Owned bool   `json:"owned"`
}

// MarshalJSON adds what to call it, which is up to its forge.
func (p outcomePull) MarshalJSON() ([]byte, error) {
	name := p.URL
	if repo, n, ok := parsePRSelectorNumber(p.URL); ok {
		name = fmt.Sprintf("%s#%d", repo, n)
	}
	type stored outcomePull
	return json.Marshal(struct {
		stored
		Name string `json:"name"`
	}{stored(p), name})
}

// wakeItem is one thing a Fab event tells the chief. Kind watch is an
// outcome: how the workstream ended or, reached handoff, a wait for the
// owner's merge.
type wakeItem struct {
	Kind    string        `json:"kind"` // watch, on, question, note or error
	Watch   int64         `json:"watch,omitempty"`
	WS      string        `json:"workstream,omitempty"`
	Title   string        `json:"title,omitempty"`
	Reason  string        `json:"reason,omitempty"` // the watch's
	Phase   string        `json:"phase,omitempty"`  // it stopped in
	Label   string        `json:"label,omitempty"`  // why, in a few words
	At      string        `json:"at,omitempty"`     // when it stopped
	Outcome *watchOutcome `json:"outcome,omitempty"`
	Now     string        `json:"now,omitempty"` // if it has changed since

	ID          string   `json:"id,omitempty"` // a question's
	Ask         string   `json:"ask,omitempty"`
	Instance    int64    `json:"instance,omitempty"` // or a note's revision, or what an error or a wait came after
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
	At        string     `json:"at,omitempty"` // when the turn began
	Items     []wakeItem `json:"items"`
}

// turnCause is a fabEvent in a line: one item, and how many more there are.
type turnCause struct {
	Kind  string `json:"kind"`
	WS    string `json:"workstream,omitempty"`
	Phase string `json:"phase,omitempty"`
	Label string `json:"label,omitempty"`
	More  int    `json:"more,omitempty"`
}

// readEvent reads a recorded event, nil for the owner's turns. What was
// recorded before items had a phase, a label and a time says enough to tell.
func readEvent(raw string) (*fabEvent, error) {
	if raw == "" {
		return nil, nil
	}
	e := &fabEvent{}
	if err := json.Unmarshal([]byte(raw), e); err != nil {
		return nil, err
	}
	for i := range e.Items {
		item := &e.Items[i]
		if item.Outcome != nil {
			item.At = cmp.Or(item.At, item.Outcome.At)
		}
		item.Phase = cmp.Or(item.Phase, item.stoppedIn())
		item.Label = item.label()
	}
	return e, nil
}

// cause is why fab started the turn. A stop says more than the switch.
func (e *fabEvent) cause() *turnCause {
	if e == nil || len(e.Items) == 0 {
		return nil
	}
	first := e.Items[max(0, slices.IndexFunc(e.Items, func(i wakeItem) bool { return i.Kind != "on" }))]
	return &turnCause{first.Kind, first.WS, first.Phase, first.Label, len(e.Items) - 1}
}

type querier interface {
	rowQueryer
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// howEnded is done, stopped, or "" for a workstream that hasn't ended.
func howEnded(ws, phase string, state State) string {
	switch status, _ := workstreamTaskStatus(ws, phase, state); status {
	case "DONE":
		return "done"
	case "DROPPED":
		return "stopped"
	}
	return ""
}

// awaitsMerge is whether only the owner's merge is left: the factory
// verified the round, marked what it could ready and asks nothing.
func awaitsMerge(phase string, state State) bool {
	return phase == "deliver" && idlePhase(phase, state)
}

// noteMergeWait keeps which event's step a workstream has waited for the
// owner's merge since. Leaving the wait, for a question or another round,
// makes the next one a new wait.
func noteMergeWait(ctx context.Context, tx execer, ev Event, res StepResult) error {
	_, err := tx.ExecContext(ctx, `UPDATE workstreams SET merge_since=iif(?1,iif(merge_since=0,?2,merge_since),0) WHERE id=?3`,
		awaitsMerge(res.State.Phase(), res.State) && !res.Again, ev.Seq, ev.WS)
	return err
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
		o.Held = o.Held || got == "handoff" && p.held() && !p.Retired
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

func (o watchOutcome) headline() string {
	switch o.Reached {
	case "done":
		return "Done."
	case "stopped":
		return "Abandoned, not completed."
	}
	if o.Held {
		return "Its draft stays in fab, as decided on the BLOCK. No pull request was opened, so there is nothing to merge."
	}
	return "Its open pull requests wait for the owner to merge them; fab never merges. That says nothing about CI, or whether they can merge."
}

func (o watchOutcome) text() string {
	lines := []string{"Outcome: " + o.headline()}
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

// endMet runs in the transaction that commits ev's step, so a watch is
// either ended here or registered against the state it left. However the
// work moves on before the chief is told, how it ended isn't lost.
func endMet(ctx context.Context, tx *sql.Tx, ev Event, res StepResult) error {
	phase := res.State.Phase()
	got := howEnded(ev.WS, phase, res.State)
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
		if _, err := tx.ExecContext(ctx, `UPDATE conversation_watches SET ended='met',ended_at=?,outcome=? WHERE id=?`, at, string(raw), w.ID); err != nil {
			return err
		}
		item := wakeItem{Kind: "watch", Watch: w.ID, WS: ev.WS, Reason: w.Reason, Phase: phase, At: at, Outcome: &o, key: watchKey(w.ID)}
		if err := addWake(ctx, tx, w.conversation, 0, item); err != nil {
			return err
		}
	}
	return nil
}

func watchKey(id int64) string { return fmt.Sprintf("watch/%d", id) }

// lastReason is why the workstream ended.
func lastReason(ctx context.Context, tx querier, ws string) (string, error) {
	var reason string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(data->>'$.reason','')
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
	rows, err := q.QueryContext(ctx, `SELECT id,conversation,turn,coalesce((SELECT id FROM former_paths WHERE old=ws),ws),reason,created_at
		FROM conversation_watches WHERE ended='' AND `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []activeWatch
	for rows.Next() {
		var w activeWatch
		if err := rows.Scan(&w.ID, &w.conversation, &w.Turn, &w.WS, &w.Reason, &w.CreatedAt); err != nil {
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
	Reason     string `json:"reason"`
}

// watchReceipt is the watch; or, if the workstream has already ended, the
// outcome and no watch. Now says what it has already stopped at: told
// here, that doesn't wake the conversation again.
type watchReceipt struct {
	Watch   *watch `json:"watch,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	Now     string `json:"now,omitempty"`
}

func (r *Runner) addWatch(ctx context.Context, id string, req watchRequest) (watchReceipt, error) {
	var out watchReceipt
	req.Reason = strings.TrimSpace(req.Reason)
	if req.Reason == "" || utf8.RuneCountInString(req.Reason) > maxWatchReason {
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
	if got := howEnded(target.id, target.phase, State(state)); got != "" {
		reason, err := lastReason(ctx, tx, target.id)
		if err != nil {
			return out, err
		}
		out.Outcome = outcomeOf(target.id, got, reason, now(), State(state)).text()
		return out, nil
	}
	w := watch{Turn: turn, WS: target.id, Phase: target.phase, Reason: req.Reason, CreatedAt: now(), Returns: []watchReturn{}}
	// Asking again is a better reason to return, not a second watch.
	err = tx.QueryRowContext(ctx, `UPDATE conversation_watches SET reason=? WHERE ended='' AND conversation=? AND ws=? RETURNING id,turn,created_at`,
		req.Reason, id, target.id).Scan(&w.ID, &w.Turn, &w.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `INSERT INTO conversation_watches(conversation,turn,ws,until,reason,created_at) VALUES(?,?,?,'',?,?) RETURNING id`,
			id, turn, target.id, req.Reason, w.CreatedAt).Scan(&w.ID)
	}
	if err != nil {
		return out, err
	}
	out.Watch = &w
	stops, err := r.Store.stops(ctx, tx, target.id)
	if err != nil {
		return out, err
	}
	var facts []string
	for _, item := range stops {
		item.Watch = w.ID
		facts = append(facts, item.text())
		raw, _ := json.Marshal(item)
		if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_wakes(conversation,key,data,at,turn) VALUES(?,?,?,?,?)
			ON CONFLICT DO UPDATE SET turn=excluded.turn WHERE turn IS NULL`, id, item.key, string(raw), now(), turn); err != nil {
			return out, err
		}
	}
	out.Now = strings.Join(facts, "\n\n")
	if err := touchTurn(ctx, tx, id, turn); err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, err
	}
	r.publish()
	return out, nil
}

// stopWatching is cancelWatch for a chief, which knows the workstream. There is
// at most one watch of it to cancel.
func (r *Runner) stopWatching(ctx context.Context, id, ws string) error {
	list, err := r.Store.watches(ctx, id)
	if err != nil {
		return err
	}
	ws = strings.Trim(strings.TrimSpace(ws), "/")
	if err := r.Store.db.QueryRowContext(ctx, `SELECT coalesce((SELECT id FROM former_paths WHERE old=?1),?1)`, ws).Scan(&ws); err != nil {
		return err
	}
	for _, w := range slices.Backward(list) {
		if w.WS == ws && (w.Ended == "" || w.Ended == "met" && w.Delivered == 0) {
			return r.cancelWatch(ctx, id, w.ID)
		}
	}
	return errNotWatching
}

// cancelWatch ends a watch and withdraws what it has yet to tell. One whose
// workstream has ended can still be cancelled until a turn is told.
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
	if _, err := tx.ExecContext(ctx, `DELETE FROM conversation_wakes WHERE conversation=? AND turn IS NULL AND data->>'$.watch'=?`, id, number); err != nil {
		return err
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
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,c.turn,coalesce(f.id,c.ws),coalesce(w.title,''),coalesce(w.phase,''),c.reason,c.created_at,c.ended,c.ended_at,c.outcome
		FROM conversation_watches c LEFT JOIN former_paths f ON f.old=c.ws LEFT JOIN workstreams w ON w.id=coalesce(f.id,c.ws)
		WHERE c.conversation=? ORDER BY c.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []watch{}
	at := map[int64]int{}
	for rows.Next() {
		w := watch{Returns: []watchReturn{}}
		var outcome string
		if err := rows.Scan(&w.ID, &w.Turn, &w.WS, &w.Title, &w.Phase, &w.Reason, &w.CreatedAt, &w.Ended, &w.EndedAt, &outcome); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(outcome), &w.Outcome); err != nil {
			return nil, err
		}
		at[w.ID] = len(out)
		out = append(out, w)
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	// The turns fab started say what each was told, and by which watch.
	turns, err := s.db.QueryContext(ctx, `SELECT turn,event FROM conversation_turns WHERE id=? AND event!='' ORDER BY turn`, id)
	if err != nil {
		return nil, err
	}
	defer turns.Close()
	for turns.Next() {
		var n int
		var raw string
		if err := turns.Scan(&n, &raw); err != nil {
			return nil, err
		}
		e, err := readEvent(raw)
		if err != nil {
			return nil, err
		}
		for _, item := range e.Items {
			i, ok := at[item.Watch]
			if !ok {
				continue
			}
			w, back := &out[i], watchReturn{n, item.At, item.Phase, item.Label}
			// The owner's Retry of a turn is told the same again.
			if slices.ContainsFunc(w.Returns, func(r watchReturn) bool { r.Turn = n; return r == back }) {
				continue
			}
			w.Returns = append(w.Returns, back)
			if w.Ended == "met" && item.Outcome != nil && item.Outcome.At == w.Outcome.At {
				w.Delivered = n
			}
		}
	}
	return out, turns.Err()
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
	if err := r.findStops(ctx); err != nil {
		return err
	}
	ids, err := r.Store.strings(ctx, `SELECT DISTINCT conversation FROM conversation_wakes WHERE turn IS NULL ORDER BY conversation`)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if r.ownsThread(id) {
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
// together. It drops what no longer applies: the switch since turned off,
// and stops since settled or no longer watched.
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
	rows, err := tx.QueryContext(ctx, `SELECT id,key,data FROM conversation_wakes WHERE conversation=? AND turn IS NULL ORDER BY id`, id)
	if err != nil {
		return false, err
	}
	pending := map[int64]wakeItem{}
	var order []int64
	for rows.Next() {
		var n int64
		var key, raw string
		var item wakeItem
		if err := rows.Scan(&n, &key, &raw); err != nil {
			rows.Close()
			return false, err
		}
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			rows.Close()
			return false, err
		}
		item.key = key
		pending[n], order = item, append(order, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	event := fabEvent{KeepGoing: grant != 0, At: now()}
	for _, n := range order {
		item := pending[n]
		keep, err := s.refresh(ctx, tx, id, &item)
		if err != nil {
			return false, err
		}
		if !keep {
			// Nobody was told, so stopping there again is news.
			if _, err := tx.ExecContext(ctx, `DELETE FROM conversation_wakes WHERE id=?`, n); err != nil {
				return false, err
			}
			continue
		}
		event.Items = append(event.Items, item)
		if _, err := tx.ExecContext(ctx, `UPDATE conversation_wakes SET turn=? WHERE id=?`, turn+1, n); err != nil {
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_turns(id,turn,title,model,provider,effort,updated_at,started_at,state,input,event,grant_id)
		SELECT id,turn+1,title,`+currentChoice+`,?1,?1,'running',?2,?3,?4 FROM conversation_turns t LEFT JOIN conversation_settings s USING(id) WHERE id=?5 AND turn=?6`,
		now(), text, string(raw), grant, id, turn); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// refresh reports whether an item is still worth telling, as it is now. How
// a workstream ended always is, with what has changed since.
func (s *Store) refresh(ctx context.Context, tx *sql.Tx, id string, item *wakeItem) (bool, error) {
	if item.Kind == "on" {
		return true, nil
	}
	target, err := findSteerTarget(ctx, tx, item.WS)
	if err != nil {
		return false, err
	}
	if !strings.HasPrefix(item.key, "watch/") {
		watches, err := activeWatches(ctx, tx, `conversation=? AND ws=?`, id, target.id)
		if err != nil || len(watches) == 0 {
			return false, err
		}
		stops, err := s.stops(ctx, tx, target.id)
		if err != nil {
			return false, err
		}
		i := slices.IndexFunc(stops, func(x wakeItem) bool { return x.key == item.key })
		if i < 0 {
			return false, nil
		}
		stops[i].Last, stops[i].Watch, stops[i].Reason = item.Last, watches[0].ID, watches[0].Reason
		*item = stops[i]
		if item.Outcome != nil {
			item.Now, err = s.reportStatus(ctx, tx, target.id)
		}
		return err == nil, err
	}
	if target.since == "" {
		item.Now = "It has since been deleted."
		return true, nil
	}
	item.WS = target.id
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT title,state FROM workstreams WHERE id=?`, target.id).Scan(&item.Title, &state); err != nil {
		return false, err
	}
	reached := howEnded(target.id, target.phase, State(state))
	if awaitsMerge(target.phase, State(state)) {
		reached = "handoff" // which used to end a watch
	}
	if reached != item.Outcome.Reached {
		item.Now = "Since then it has moved on: it is in " + target.phase + " now. " + reviewStatus(State(state)) + " Watch it again if you still need to follow it."
	}
	if item.Outcome.Reached != "stopped" {
		status, err := s.reportStatus(ctx, tx, target.id)
		if err != nil {
			return false, err
		}
		item.Now = strings.TrimSpace(item.Now + " " + status)
	}
	return true, nil
}

// reportStatus is where ws's final report is, for an event which doesn't
// wait for it.
func (s *Store) reportStatus(ctx context.Context, tx *sql.Tx, ws string) (string, error) {
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(state->>'$.report.status','') FROM workstreams WHERE id=?`, ws).Scan(&status); err != nil {
		return "", err
	}
	report, err := s.finalReport(ctx, ws, "")
	switch {
	case err != nil:
		return "", err
	case status == "due" || status == "writing":
		return "Final report: still being written; no separate event follows.", nil
	case report != nil && !report.Previous:
		return "Final report: available, read it with report(workstream).", nil
	case status == "failed":
		return "Final report: none was written.", nil
	}
	return "Final report: none yet.", nil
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

// lastOwnerTurn is the last turn the owner opened or wrote in.
func (s *Store) lastOwnerTurn(ctx context.Context, tx querier, id string) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT coalesce(max(turn),1) FROM conversation_turns WHERE id=? AND (event='' OR json_array_length(followups)>0)`, id).Scan(&n)
	return n, err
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

// addWatch is the chief's: {turn, workstream, reason}. 201 {watch, now}, or
// 200 {outcome} if it has already ended. 409: not its active turn.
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

// unwatch is the chief's: {workstream}.
func (s *server) unwatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	var in struct{ Workstream string }
	if !readBody(w, r, &in) {
		return
	}
	err := s.r.stopWatching(r.Context(), id, in.Workstream)
	if errors.Is(err, errNotWatching) || errors.Is(err, errWatchDelivered) || errors.Is(err, errWatchEnded) {
		httpError(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": in.Workstream})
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
