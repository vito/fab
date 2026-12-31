package fab

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Where a workstream has stopped: what it waits for that fab can't do
// itself. That is the workstream's to say, not an agent's or a timer's, and
// isn't idlePhase, which says whether a session can go.

// label is why, in a few words. It stays true once that is settled.
func (item wakeItem) label() string {
	switch item.Kind {
	case "on":
		return "Keep going enabled"
	case "watch":
		if item.Outcome != nil && item.Outcome.Reached == "handoff" {
			if item.Outcome.Held {
				return "its draft stays in fab"
			}
			return "was waiting for your merge"
		}
		return "" // its phase says it
	case "error":
		return "a step couldn’t run"
	}
	switch item.Ask {
	case "gate-cap":
		return "repair limit reached"
	case "gate-incomplete":
		return "review incomplete"
	case "failed":
		return "was waiting for a retry decision"
	case "changed":
		return "a pull request changed outside fab"
	case "pr-closed":
		return "a pull request was closed"
	case "unlinked":
		return "the stack wasn’t linked"
	case "dispatch-lost":
		return "lost track of an action"
	case openingKind:
		return "was waiting for you to open the pull request"
	}
	return "was waiting for an answer"
}

// stoppedIn is the phase of an item recorded without one, if it is certain.
func (item wakeItem) stoppedIn() string {
	switch {
	case item.Outcome != nil && item.Outcome.Reached == "done":
		return "done"
	case item.Outcome != nil && item.Outcome.Reached == "stopped":
		return "abandoned"
	case item.Outcome != nil, item.Ask == "pr-closed", item.Ask == "unlinked", item.Ask == openingKind:
		return "deliver"
	case item.Kind == "note":
		return "build"
	case item.Ask == "gate-cap", item.Ask == "gate-incomplete":
		return "gate"
	case item.Ask == "failed", item.Ask == "changed", item.Ask == "dispatch-lost":
		return "failed"
	}
	return ""
}

// ends is whether the item is how its workstream ended.
func (item wakeItem) ends() bool {
	return item.Outcome != nil && item.Outcome.Reached != "handoff"
}

func (item wakeItem) text() string {
	if item.Kind == "on" {
		return "The owner switched on Keep going. Look at what you are watching (watches) and at the rest of this conversation's work for what is already blocked or waiting on a decision (needs, workstream), then carry on with the goal the owner gave. If they have given none, say what you would take on and stop."
	}
	where := cmp.Or(item.Phase, item.stoppedIn(), "unknown phase")
	where = strings.ToUpper(where[:1]) + where[1:]
	if !item.ends() {
		why := strings.TrimPrefix(item.label(), "was ")
		where += " · " + strings.NewReplacer("your merge", "the owner's merge", "for you to", "for the owner to").Replace(why)
	}
	out := fmt.Sprintf("%s (%s): %s", item.WS, item.Title, where)
	if item.At != "" {
		out += ", since " + item.At
	}
	out += "."
	if item.Reason != "" {
		out += fmt.Sprintf("\nWhy you are watching it: “%s”", item.Reason)
	}
	switch item.Kind {
	case "watch":
		out += "\n" + item.Outcome.text()
	case "question":
		out += fmt.Sprintf("\nQuestion %s (%s): %s", item.ID, item.Ask, item.Text)
		if item.Ask == openingKind {
			out += "\nThe owner opens it in fab's UI, where he can add a note of his own and edit the text. You can't, whoever asks: leave it in Needs you and continue what doesn't depend on it."
		} else if ownerOnlyQuestion(item.Ask) {
			out += "\nOnly the owner can answer this one: leave it in Needs you with your recommendation and continue what doesn't depend on it."
		}
	case "note":
		out += fmt.Sprintf("\nIts builder has stopped for QUESTION %s (rev %d): %s", item.ID, item.Instance, item.Text)
	case "error":
		out += "\nThe step was refused or can't run: " + item.Text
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
	switch {
	case item.ends():
		out += "\nThis watch has ended with it."
	case item.Outcome != nil && item.Instance == 0: // from before watches lasted
		out += "\nThis watch ended here. Watch it again to follow it to the end."
	case item.Last:
		out += "\nThis has come back several times. You won't be woken for it again until the owner steps in: settle the cause or leave it to them. Anything else still wakes you."
	default:
		out += "\nYou are still watching it: its next stop wakes you without asking again."
	}
	return out
}

// retriedFor is how long a step fab keeps retrying has to fail before that
// is a stop, not a hiccup.
const retriedFor = 2 * time.Minute

// stops are what ws can't get past on its own now, keyed by occurrence: the
// same one keeps its key however often it is looked at. A workstream that
// has ended isn't stopped at anything (endMet).
func (s *Store) stops(ctx context.Context, q querier, ws string) ([]wakeItem, error) {
	var state string
	var since int64
	var working, queued, ticking bool
	pending := func(op string) string {
		return `EXISTS(SELECT 1 FROM events e WHERE e.ws=workstreams.id AND e.kind` + op + `'tick' AND NOT EXISTS(SELECT 1 FROM steps s WHERE s.event_seq=e.seq))`
	}
	w, err := scanWS(q.QueryRowContext(ctx, `SELECT `+wsCols+`,state,merge_since,
		EXISTS(SELECT 1 FROM agents a WHERE a.ws=workstreams.id AND a.waiting),`+pending("!=")+`,`+pending("=")+`
		FROM workstreams WHERE id=?`, ws), &state, &since, &working, &queued, &ticking)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || howEnded(ws, w.Phase, State(state)) != "" {
		return nil, err
	}
	var out []wakeItem
	add := func(item wakeItem) {
		item.WS, item.Title, item.Phase = ws, w.Title, w.Phase
		out = append(out, item)
	}
	// What is queued (an answer, a steer) can still settle these. A tick
	// only looks again.
	if !queued {
		asked, err := openQuestions(ctx, q, ws)
		if err != nil {
			return nil, err
		}
		for _, x := range asked {
			add(wakeItem{Kind: "question", ID: x.ID, Ask: x.Kind, Instance: x.Instance, Text: truncate(x.Text, 2000), At: x.AskedAt.Format(timeFormat),
				Options: x.Options, Recommended: x.Recommended, key: fmt.Sprintf("question/%d", x.Instance)})
		}
		// While something still works, a question holds nothing up yet.
		if !working {
			for _, id := range w.WaitingOn {
				n, err := scanNote(q.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id=?`, id))
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return nil, err
				}
				if err == nil && n.NeedsAnswer() {
					add(wakeItem{Kind: "note", ID: id, Instance: int64(n.Rev), Text: truncate(n.Text, 2000), At: w.UpdatedAt.Format(timeFormat),
						Options: n.Options, Recommended: n.Recommended, key: fmt.Sprintf("note/%s@%d", id, n.Rev)})
				}
			}
		}
		if since != 0 && len(asked) == 0 {
			var at string
			if err := q.QueryRowContext(ctx, `SELECT coalesce((SELECT at FROM steps WHERE event_seq=?),'')`, since).Scan(&at); err != nil {
				return nil, err
			}
			o := outcomeOf(ws, "handoff", "", at, State(state))
			add(wakeItem{Kind: "watch", Instance: since, At: at, Outcome: &o, key: mergeKey(since)})
		}
	}
	if w.Error != "" && !working {
		item, err := stuckStep(ctx, q, w, queued || ticking)
		if err != nil {
			return nil, err
		}
		if item != nil {
			add(*item)
		}
	}
	return out, nil
}

func mergeKey(since int64) string { return fmt.Sprintf("merge/%d", since) }

func openQuestions(ctx context.Context, q rowQueryer, ws string) ([]Question, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+qCols+` FROM questions WHERE ws=? AND answer IS NULL AND closed_at IS NULL ORDER BY n`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Question
	for rows.Next() {
		x, err := scanQ(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// stuckStep is w's step error, unless fab may get past it by itself: it
// retries a step that couldn't run, and ticks again after one that failed.
func stuckStep(ctx context.Context, q querier, w Workstream, retrying bool) (*wakeItem, error) {
	since, err := lastWorked(ctx, q, w.ID)
	if err != nil {
		return nil, err
	}
	// blocked is since when what came after the last refusal couldn't run.
	var at, kind, blocked string
	var refused int
	if err := q.QueryRowContext(ctx, `WITH failed AS (SELECT seq,at,type,data FROM feed WHERE ws=?1 AND seq>?2 AND type IN ('step.refused','workstream.error')),
			last AS (SELECT seq,data->>'$.kind' AS kind FROM failed WHERE type='step.refused' ORDER BY seq DESC LIMIT 1)
		SELECT coalesce(min(at),''),count(*) FILTER (WHERE type='step.refused'),coalesce((SELECT kind FROM last),''),
			coalesce(min(at) FILTER (WHERE seq>(SELECT seq FROM last)),'')
		FROM failed`, w.ID, since).Scan(&at, &refused, &kind, &blocked); err != nil {
		return nil, err
	}
	// The tick after a refused one may well work, however much later it
	// comes. Only it being refused, or unable to run, says otherwise.
	if kind == "tick" && refused == 1 {
		if !retrying || blocked == "" {
			return nil, nil
		}
		at = blocked
	}
	if retrying && time.Since(parseT(at)) < retriedFor {
		return nil, nil
	}
	return &wakeItem{Kind: "error", Instance: since, At: at, Text: w.Error, key: fmt.Sprintf("error/%s/%d/%s", w.ID, since, cause(w.Error))}, nil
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

// repeats is how often one cause can wake a conversation with the owner
// away: if it keeps coming back it needs a person, not another turn.
const repeats = 3

func (item wakeItem) family() string {
	if item.Kind == "note" {
		return "note/" + item.ID
	}
	return item.Kind + "/" + item.WS + "/" + item.Ask + "/" + cause(item.Text)
}

// findStops records what each watched workstream has newly stopped at. It
// runs on every ledger change, so it reads only those workstreams, and a
// conversation's history only for something new.
func (r *Runner) findStops(ctx context.Context) error {
	watches, err := activeWatches(ctx, r.Store.db, `1`)
	if err != nil {
		return err
	}
	at := map[string][]wakeItem{}
	fresh := map[string][]wakeItem{}
	for _, w := range watches {
		if !r.ownsThread(w.conversation) {
			continue
		}
		items, looked := at[w.WS]
		if !looked {
			if items, err = r.Store.stops(ctx, r.Store.db, w.WS); err != nil {
				return err
			}
			at[w.WS] = items
		}
		for _, item := range items {
			var known bool
			if err := r.Store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_wakes WHERE conversation=? AND key=?)`, w.conversation, item.key).Scan(&known); err != nil {
				return err
			}
			if !known {
				item.Watch, item.Reason = w.ID, w.Reason
				fresh[w.conversation] = append(fresh[w.conversation], item)
			}
		}
	}
	for id, items := range fresh {
		if err := r.Store.recordStops(ctx, id, items); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) recordStops(ctx context.Context, id string, items []wakeItem) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.weigh(ctx, tx, id, items); err != nil {
		return err
	}
	for _, item := range items {
		// Cancelled since it was looked at?
		watches, err := activeWatches(ctx, tx, `id=?`, item.Watch)
		if err != nil {
			return err
		}
		if len(watches) == 0 {
			continue
		}
		if err := addWake(ctx, tx, id, 0, item); err != nil {
			return err
		}
		if item.skip {
			if _, err := tx.ExecContext(ctx, `UPDATE conversation_wakes SET turn=0 WHERE conversation=? AND key=? AND turn IS NULL`, id, item.key); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// weigh marks new stops not worth a turn: a cause that has come back too
// often since the owner last stepped in, and what the chief asked the owner
// itself. A wait for the merge is never one of them, nor is how the work
// ends.
//
// The owner steps in by writing here, or by answering or steering that
// workstream; an answer to a note reaches it as a steer. A chief's own
// decision is marked as by "chief" (keepgoing.go) and is none of these.
func (s *Store) weigh(ctx context.Context, tx *sql.Tx, id string, items []wakeItem) error {
	owner, err := s.lastOwnerTurn(ctx, tx, id)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT k.data FROM conversation_wakes k WHERE conversation=? AND (turn IS NULL OR turn>?)
		AND k.at>coalesce((SELECT max(answered_at) FROM questions q WHERE q.ws=k.data->>'$.workstream' AND q.answer IS NOT NULL AND q.answered_by=''),'')
		AND k.at>coalesce((SELECT max(at) FROM events e WHERE e.ws=k.data->>'$.workstream' AND e.kind='steer' AND coalesce(e.body->>'$.by','')=''),'')`, id, owner)
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := map[string]int{}
	for rows.Next() {
		var raw string
		var item wakeItem
		if err := rows.Scan(&raw); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(raw), &item); err != nil {
			return err
		}
		seen[item.family()]++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	own, err := s.strings(ctx, `SELECT DISTINCT target FROM conversation_actions WHERE conversation=? AND verb='writeNote'`, id)
	if err != nil {
		return err
	}
	for i := range items {
		item := &items[i]
		if item.Kind == "watch" {
			continue
		}
		n := seen[item.family()]
		seen[item.family()]++
		item.skip = n >= repeats || item.Kind == "note" && slices.Contains(own, item.ID)
		item.Last = n == repeats-1
	}
	return nil
}

// migrateWatches brings a fab.db from before watches lasted in line, once:
// its last statement makes the index that says so. A conversation is left
// with one active watch of a workstream, with each reason it had; what it
// was told stays told, whatever grant that was under; and what ended stays
// ended.
func migrateWatches(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var done bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='index' AND name='watch_active')`).Scan(&done); err != nil || done {
		return err
	}
	// Since when each workstream now in Deliver has waited for the merge:
	// its last step that did anything.
	rows, err := tx.QueryContext(ctx, `SELECT id,phase,state,coalesce((SELECT data->>'$.event' FROM feed WHERE ws=workstreams.id AND type='step' ORDER BY seq DESC LIMIT 1),0)
		FROM workstreams WHERE phase='deliver'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	waiting := map[string]int64{}
	for rows.Next() {
		var id, phase, state string
		var since int64
		if err := rows.Scan(&id, &phase, &state, &since); err != nil {
			return err
		}
		if awaitsMerge(phase, State(state)) {
			waiting[id] = since
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, since := range waiting {
		if _, err := tx.ExecContext(ctx, `UPDATE workstreams SET merge_since=? WHERE id=?`, since, id); err != nil {
			return err
		}
		// A watch for that wait alone has been met: the conversation knows.
		if _, err := tx.ExecContext(ctx, `INSERT INTO conversation_wakes(conversation,key,data,at,turn)
			SELECT DISTINCT conversation,?1,json_object('kind','watch','workstream',ws),?2,0 FROM conversation_watches
			WHERE ws=?3 AND ended='met' AND outcome->>'$.reached'='handoff' AND ended_at>=coalesce((SELECT at FROM steps WHERE event_seq=?4),'')
			ON CONFLICT DO NOTHING`, mergeKey(since), now(), id, since); err != nil {
			return err
		}
	}
	for _, stmt := range []string{
		`UPDATE OR IGNORE conversation_wakes SET key=substr(key,instr(key,'/')+1),grant_id=0
			WHERE grant_id!=0 AND data->>'$.kind'!='on' AND (turn IS NULL OR turn>0)`,
		`UPDATE conversation_watches AS w SET until='',reason=(SELECT group_concat(reason,'; ') FROM
				(SELECT reason FROM conversation_watches o WHERE o.ended='' AND o.conversation=w.conversation AND o.ws=w.ws GROUP BY reason ORDER BY min(o.id)))
			WHERE ended='' AND id=(SELECT min(id) FROM conversation_watches o WHERE o.ended='' AND o.conversation=w.conversation AND o.ws=w.ws)`,
		`DELETE FROM conversation_watches WHERE ended='' AND until!=''`,
		`CREATE UNIQUE INDEX watch_active ON conversation_watches(conversation,ws) WHERE ended=''`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}
