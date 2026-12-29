package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// mergeWait is a's round r verified, with its pull request open.
func mergeWait(r int, to ...string) played {
	return played{To: to, Set: map[string]any{"questions": []any{}, "round": map[string]int{"build": r, "gate": r}, "synced": r,
		"gates": []any{map[string]any{"build": r, "round": r, "verdict": "PASS"}}, "prs": []any{pull(1, "OPEN", false, "owned")}}}
}

func (f *watchFixture) detail(id string) threadDetail {
	f.Helper()
	var d threadDetail
	call(f.T, f.srv, "GET", chats+"/"+id, nil, 200, &d)
	return d
}

func (f *watchFixture) answer(q, a string) {
	f.Helper()
	call(f.T, f.srv, "POST", "/v1/questions/"+url.PathEscape(q)+"/answer", map[string]string{"answer": a}, 200, nil)
	ws, _, _ := parseQuestionID(q)
	f.settled(ws)
}

func (f *watchFixture) tick(ws string) {
	f.Helper()
	if _, err := f.r.Tick(context.Background(), ws); err != nil {
		f.Fatal(err)
	}
	f.settled(ws)
}

// The owner relies on this: one watch hears each stop once, whichever way
// the switch is, until the work ends. Nothing but a new stop is news: not a
// poll, a restart, the switch, or a better reason.
func TestWatchFollowsToTheEnd(t *testing.T) {
	var told [][]string
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("on=%v", on), func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "fab.db")
			mayAct := map[int]int{}
			play := func(p *playedTurn) string {
				if p.n == 1 || strings.Contains(p.input, "again, better") {
					p.watch("a/x", fmt.Sprintf("check it against the discussion, turn %d", p.n))
				} else if strings.Contains(p.input, "repair limit") {
					mayAct[p.n], _ = p.post("/v1/notes", map[string]any{"id": "a/idea", "kind": "TASK", "text": "An idea", "by": "AGENT"}, "it follows")
				}
				return "ok"
			}
			f := openWatchFixture(t, db, play)
			f.start("a/x")
			var d threadDetail
			call(t, f.srv, "POST", chats, map[string]any{"text": "follow a/x", "keepGoing": on}, 202, &d)
			id := d.Conversation.ID
			f.ended(id, 1)
			f.do("a/x", played{To: []string{"gate"}})
			f.do("a/x", played{To: []string{"build", "gate"}}) // an ordinary kick-back
			f.quiet(id, 1)

			capped := f.question("a/x", QuestionSpec{ID: "Q-1", Kind: "gate-cap", Text: "3 rounds blocked", Options: []string{"Keep fixing", "Abandon"}})
			has(t, "event", f.ended(id, 2).Input, "a/x (Work on a/x): Gate · repair limit reached", "check it against the discussion, turn 1", "3 rounds blocked", "Keep fixing | Abandon", "You are still watching")
			if want := map[bool]int{false: 403, true: 201}[on]; mayAct[2] != want {
				t.Errorf("its own write: %d, want %d", mayAct[2], want)
			}
			f.keepGoing(id, !on)
			f.keepGoing(id, on)
			n := 2
			if on {
				n = 3 // the switch itself, not the question
				if x := f.ended(id, n); len(x.Event.Items) != 1 || x.Event.Items[0].Kind != "on" {
					t.Fatalf("%+v", x.Event)
				}
			}
			f.quiet(id, n)
			f.say(id, "again, better")
			n++
			f.ended(id, n)
			f.stop()
			f = openWatchFixture(t, db, play)
			f.quiet(id, n)

			f.answer(capped, "Keep fixing")
			f.do("a/x", played{To: []string{"build", "gate"}})
			f.quiet(id, n)
			f.do("a/x", mergeWait(4, "deliver"))
			n++
			x := f.ended(id, n)
			has(t, "event", x.Input, "Deliver · waiting for the owner's merge", fmt.Sprintf("discussion, turn %d", n-1), "Gate round 4: PASS.", "pull/1 (open, owned")
			f.tick("a/x")
			f.tick("a/x")
			f.quiet(id, n)

			// A correction instead of the merge, then the same wait.
			f.do("a/x", played{To: []string{"build", "gate"}})
			f.do("a/x", mergeWait(5, "deliver"))
			n++
			has(t, "event", f.ended(id, n).Input, "Deliver · waiting for the owner's merge", "Gate round 5: PASS.")

			f.do("a/x", played{To: []string{"done"}, Reason: "pull request #1 merged"})
			n++
			has(t, "event", f.ended(id, n).Input, "a/x (Work on a/x): Done", "pull request #1 merged", "This watch has ended")
			f.do("a/x", played{To: []string{"build", "gate"}})
			f.do("a/x", mergeWait(6, "deliver"))
			f.quiet(id, n)

			d = f.detail(id)
			if len(d.Watches) != 1 || d.Watches[0].Ended != "met" || d.Watches[0].Delivered != n || d.Watches[0].Phase != "deliver" {
				t.Fatalf("%+v", d.Watches)
			}
			var stops []string
			for _, r := range d.Watches[0].Returns {
				if r.At == "" {
					t.Error("a return without its stop's time")
				}
				stops = append(stops, r.Phase+" "+r.Label)
			}
			told = append(told, stops)
			if c := d.Conversation.Cause; c == nil || c.WS != "a/x" || c.Phase != "done" || c.More != 0 || !d.Conversation.Automatic {
				t.Errorf("%+v", c)
			}
			var list struct{ Conversations []threadSummary }
			call(t, f.srv, "GET", chats, nil, 200, &list)
			got, _ := json.Marshal(list.Conversations[0])
			want, _ := json.Marshal(d.Conversation)
			if string(got) != string(want) {
				t.Errorf("listed as %s, not %s", got, want)
			}
		})
	}
	want := []string{"gate repair limit reached", "deliver was waiting for your merge", "deliver was waiting for your merge", "done "}
	if len(told) != 2 || !slices.Equal(told[0], want) || !slices.Equal(told[1], want) {
		t.Errorf("%q", told)
	}
}

// What it has stopped at when the watch is made is the receipt's to say.
func TestWatchAlreadyStopped(t *testing.T) {
	var receipts []string
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n < 3 {
			status, receipt := p.watch("a/x", "check before the merge")
			receipts = append(receipts, fmt.Sprint(status, receipt))
		}
		if p.n == 3 {
			p.post(chats+"/"+p.id+"/unwatch", map[string]string{"workstream": "/a/x"}, "")
		}
		return "ok"
	})
	f.start("a/x")
	f.do("a/x", mergeWait(1, "gate", "deliver"))
	id := f.say("", "look")
	f.ended(id, 1)
	has(t, "receipt", receipts[0], "201", `"watch"`, "waiting for the owner's merge", "pull/1")
	f.quiet(id, 1)
	f.say(id, "and again")
	f.ended(id, 2)
	has(t, "receipt", receipts[1], "waiting for the owner's merge")
	f.quiet(id, 2)
	d := f.detail(id)
	if len(d.Watches) != 1 || len(d.Watches[0].Returns) != 0 || d.Conversation.Watching != 1 {
		t.Fatalf("%+v", d.Watches)
	}
	f.say(id, "stop that")
	f.ended(id, 3)
	if w := f.detail(id).Watches; w[0].Ended != "cancelled" {
		t.Fatalf("%+v", w)
	}
	f.do("a/x", played{To: []string{"done"}})
	f.quiet(id, 3)
}

// Nothing is told that was settled while the conversation was busy, or that
// a cancelled watch had found; the rest comes as one event.
func TestWatchLooksAgain(t *testing.T) {
	var p1 *playedTurn
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n > 1 {
			return "ok"
		}
		for _, ws := range []string{"a/settled", "a/other", "a/cancelled", "a/merge", "a/gone"} {
			p.watch(ws, "see "+ws)
		}
		p1 = p
		return ""
	})
	all := []string{"a/settled", "a/other", "a/cancelled", "a/merge", "a/gone"}
	for _, ws := range all {
		f.start(ws)
	}
	id := f.say("", "watch these")
	eventually(t, "watches", func() bool { ws, _ := f.r.Store.watches(context.Background(), id); return len(ws) == len(all) })
	ask := func(ws string) string {
		return f.question(ws, QuestionSpec{ID: "Q-1", Kind: "failed", Text: "retry " + ws + "?", Options: []string{"Retry", "Abandon"}})
	}
	q := ask("a/settled")
	ask("a/other")
	ask("a/cancelled")
	f.do("a/merge", mergeWait(1, "gate", "deliver"))
	f.do("a/gone", played{To: []string{"abandoned"}, Reason: "abandoned by the owner"})
	eventually(t, "every stop noticed", func() bool {
		got, _ := f.r.Store.strings(context.Background(), `SELECT key FROM conversation_wakes WHERE turn IS NULL`)
		return len(got) == len(all)
	})
	f.answer(q, "Retry")
	f.do("a/merge", played{To: []string{"build"}})
	list, _ := f.r.Store.watches(context.Background(), id)
	call(t, f.srv, "POST", fmt.Sprintf("%s/%s/watches/%d/cancel", chats, id, list[2].ID), nil, 200, nil)
	p1.set("idle", textMessage("ASSISTANT", "watching"))
	x := f.ended(id, 2)
	var got []string
	for _, item := range x.Event.Items {
		got = append(got, item.WS)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"a/gone", "a/other"}) {
		t.Fatalf("told of %q:\n%s", got, x.Input)
	}
	if c := x.Cause; c == nil || c.More != 1 {
		t.Errorf("%+v", c)
	}
	f.quiet(id, 2)
	// The same wait, come back for good.
	f.do("a/merge", mergeWait(2, "gate", "deliver"))
	has(t, "event", f.ended(id, 3).Input, "a/merge (Work on a/merge): Deliver")
	d := f.detail(id)
	if len(d.Workstreams) != len(all) || d.Workstreams[0].Path != "a/cancelled" || d.Workstreams[2].Phase != "deliver" {
		t.Errorf("%+v", d.Workstreams)
	}
}

// A step fab retries is its own to get past, until it has failed for a
// while. Then it is a stop, though its event is still pending.
func TestWatchOfStuckStep(t *testing.T) {
	ctx := context.Background()
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "see it through")
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "watch it")
	f.ended(id, 1)
	st := f.r.Store
	if _, err := st.AppendEvent(ctx, "a/x", map[string]any{"kind": "steer", "text": "go on"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetWorkstreamError(ctx, "a/x", "machine: connection refused"); err != nil {
		t.Fatal(err)
	}
	f.quiet(id, 1)
	if _, err := st.db.Exec(`UPDATE feed SET at=? WHERE type='workstream.error'`, time.Now().Add(-retriedFor).UTC().Format(timeFormat)); err != nil {
		t.Fatal(err)
	}
	f.r.kickWakes()
	has(t, "event", f.ended(id, 2).Input, "Build · a step couldn’t run", "connection refused")
	f.quiet(id, 2)
}

// The tick after a refused one is a retry like any other, though it comes a
// whole poll later: only its own failure is a stop.
func TestWatchOfRetriedTick(t *testing.T) {
	ctx := context.Background()
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "see it through")
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "watch it")
	f.ended(id, 1)
	st := f.r.Store
	backdate := func(kind string, by time.Duration) {
		t.Helper()
		if _, err := st.db.Exec(`UPDATE feed SET at=? WHERE ws='a/x' AND type=?`, time.Now().Add(-by).UTC().Format(timeFormat), kind); err != nil {
			t.Fatal(err)
		}
	}
	// next holds the next tick in flight during look.
	next := func(look func()) {
		t.Helper()
		steps := f.r.sessionLock("a/x")
		steps.Lock()
		defer steps.Unlock()
		if _, err := f.r.Tick(ctx, "a/x"); err != nil {
			t.Fatal(err)
		}
		look()
		if evs, err := st.PendingEvents(ctx, "a/x"); err != nil || len(evs) != 1 || evs[0].Kind != "tick" {
			t.Fatalf("not in flight: %+v %v", evs, err)
		}
	}

	f.refuse("a/x", "a hiccup")
	backdate("step.refused", 10*time.Minute)
	f.quiet(id, 1)
	next(func() { f.quiet(id, 1) })
	f.cleared("a/x")
	f.quiet(id, 1)

	// Refused again, it is one stop, whatever is in flight.
	f.refuse("a/x", "poll failed")
	backdate("step.refused", 10*time.Minute)
	f.refuse("a/x", "poll failed")
	has(t, "event", f.ended(id, 2).Input, "Build · a step couldn’t run", "poll failed")
	next(func() { f.quiet(id, 2) })
	f.cleared("a/x")
	f.quiet(id, 2)

	// Nor does one refusal hide a next tick that can't run at all.
	f.refuse("a/x", "a hiccup")
	backdate("step.refused", 10*time.Minute)
	next(func() {
		if err := st.SetWorkstreamError(ctx, "a/x", "machine: connection refused"); err != nil {
			t.Fatal(err)
		}
		f.quiet(id, 2)
		backdate("workstream.error", retriedFor)
		f.r.kickWakes()
		has(t, "event", f.ended(id, 3).Input, "Build · a step couldn’t run", "connection refused")
		f.quiet(id, 3)
	})
	f.cleared("a/x")
	f.quiet(id, 3)
}

// The wait for the merge says where the final report is, and doesn't wait
// for it.
func TestMergeWaitReport(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "check it before the merge")
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "watch it")
	f.ended(id, 1)
	wait := mergeWait(1, "gate", "deliver")
	wait.Set["report"] = map[string]any{"status": "writing"}
	f.do("a/x", wait)
	has(t, "event", f.ended(id, 2).Input, "waiting for the owner's merge", "Now: Final report: still being written; no separate event follows.")
	f.do("a/x", played{Set: map[string]any{"report": map[string]any{"status": "failed"}}})
	f.quiet(id, 2)
	f.do("a/x", played{To: []string{"build", "gate"}})
	f.do("a/x", mergeWait(2, "deliver"))
	has(t, "event", f.ended(id, 3).Input, "Now: Final report: none was written.")
}

// A fab.db whose watches were one-shot, some under a grant.
func TestMigrateWatches(t *testing.T) {
	db := filepath.Join(t.TempDir(), "fab.db")
	f := openWatchFixture(t, db, func(*playedTurn) string { return "ok" })
	for _, ws := range []string{"a/build", "a/merge", "a/asks"} {
		f.start(ws)
	}
	f.do("a/merge", mergeWait(1, "gate", "deliver"))
	f.question("a/asks", QuestionSpec{ID: "Q-1", Kind: "failed", Text: "retry?", Options: []string{"Retry", "Abandon"}})
	id := f.say("", "hello")
	other := f.say("", "hello")
	f.ended(id, 1)
	f.ended(other, 1)
	f.stop()

	raw, err := sql.Open("sqlite", "file:"+db)
	if err != nil {
		t.Fatal(err)
	}
	outcome := `{"reached":"handoff","at":"2999-01-01T00:00:00.000000000Z","stages":[],"review":"Gate round 1: PASS.","prs":[]}`
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`DROP INDEX watch_active`, nil},
		{`UPDATE workstreams SET merge_since=0`, nil},
		// Two active watches of one workstream, and one of another.
		{`INSERT INTO conversation_watches(conversation,turn,ws,until,reason,created_at) VALUES
			(?1,1,'a/build','handoff','review it','2020'),(?1,1,'a/build','finished','start the next','2020'),
			(?1,1,'a/asks','finished','see it through','2020'),(?1,1,'a/merge','finished','tidy up','2020'),(?2,1,'a/merge','finished','tidy up','2020')`, []any{id, other}},
		// Its hand-off is met but still to tell; only this one knows of it.
		{`INSERT INTO conversation_watches(conversation,turn,ws,until,reason,created_at,ended,ended_at,outcome)
			VALUES(?1,1,'a/merge','handoff','look before the merge','2020','met','2999-01-01T00:00:00.000000000Z',?2)`, []any{id, outcome}},
		{`INSERT INTO conversation_wakes(conversation,key,data,at)
			SELECT conversation,'watch/'||id,json_object('kind','watch','watch',id,'workstream',ws,'until',until,'reason',reason,'outcome',json(outcome)),'2020' FROM conversation_watches WHERE ended='met'`, nil},
		// Told of the question under a grant.
		{`INSERT INTO conversation_wakes(conversation,key,data,grant_id,at,turn)
			SELECT ?1,'7/question/'||n,'{"kind":"question","workstream":"a/asks"}',7,'2020',1 FROM questions`, []any{id}},
	} {
		if _, err := raw.Exec(q.sql, q.args...); err != nil {
			t.Fatal(q.sql, err)
		}
	}
	raw.Close()

	for range 2 { // the second time, there is nothing to do
		f = openWatchFixture(t, db, func(*playedTurn) string { return "ok" })
		x := f.ended(id, 2)
		if len(x.Event.Items) != 1 || x.Event.Items[0].Reason != "look before the merge" || x.Event.Items[0].Label != "was waiting for your merge" || x.Event.Items[0].Phase != "deliver" {
			t.Fatalf("%+v", x.Event)
		}
		if strings.Contains(x.Input, "moved on") || strings.Contains(x.Input, "still watching") {
			t.Error(x.Input)
		}
		f.quiet(id, 2)
		// The other conversation hadn't been told of that wait.
		has(t, "event", f.ended(other, 2).Input, "tidy up", "waiting for the owner's merge")
		f.quiet(other, 2)
		var active []string
		list, err := f.r.Store.watches(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range list {
			active = append(active, w.Ended+w.WS+": "+w.Reason)
		}
		if want := []string{"a/build: review it; start the next", "a/asks: see it through", "a/merge: tidy up", "meta/merge: look before the merge"}; !slices.Equal(active, want) {
			t.Fatalf("%q", active)
		}
		f.stop()
	}
	f = openWatchFixture(t, db, func(*playedTurn) string { return "ok" })
	f.do("a/merge", played{To: []string{"done"}})
	has(t, "event", f.ended(id, 3).Input, "a/merge (Work on a/merge): Done", "tidy up")
	f.ended(other, 3)
}
