package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func (f *watchFixture) question(ws string, q QuestionSpec) string {
	f.Helper()
	f.do(ws, played{Ask: &q})
	return ws + ":" + q.ID
}

func (f *watchFixture) builderAsks(id, text string, options ...string) {
	f.Helper()
	call(f.T, f.srv, "POST", "/v1/notes", map[string]any{"id": id, "kind": "QUESTION", "text": text, "by": "AGENT", "blocking": true, "options": options}, 201, nil)
}

// parks has ws's builder stop for questions, as the factory records it.
func (f *watchFixture) parks(ws string, questions ...string) {
	f.Helper()
	f.do(ws, played{Set: map[string]any{"waitingOn": questions}})
}

func (f *watchFixture) note(id string) Note {
	f.Helper()
	n, _, err := f.r.Store.Note(context.Background(), id)
	if err != nil {
		f.Fatal(err)
	}
	return n
}

// Whose decision a write is, and whether that still holds when it is made.
func TestKeepGoingAuthority(t *testing.T) {
	const steer = "/v1/workstreams/a%2Fx/steer"
	text := func(s string) map[string]string { return map[string]string{"text": s} }
	var f *watchFixture
	var p *playedTurn
	hold := func(q *playedTurn) string { p = q; return "" }
	expect := func(t *testing.T, what string, want int, path string, body any, reason, says string) {
		t.Helper()
		status, out := p.post(path, body, reason)
		if status != want || !strings.Contains(out, says) {
			t.Errorf("%s: %d %s", what, status, out)
		}
	}
	open := func(t *testing.T, on bool) string {
		p = nil
		f = newWatchFixture(t, hold)
		f.start("a/x")
		id, err := f.r.Store.accept(context.Background(), "", "earlier", "", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.r.Store.checkpoint(context.Background(), turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1}); err != nil {
			t.Fatal(err)
		}
		if on {
			f.keepGoing(id, true)
		}
		return id
	}
	began := func(t *testing.T, id string, n int) {
		t.Helper()
		eventually(t, "the turn to begin", func() bool {
			h := f.thread(id)
			return len(h) == n && h.latest().Handle != "" && p != nil && p.n == n
		})
	}

	t.Run("off", func(t *testing.T) {
		id := open(t, false)
		f.say(id, "steer it")
		began(t, id, 2)
		expect(t, "what the owner asked", 202, steer, text("as asked"), "", "")
		expect(t, "its own idea", 403, steer, text("mine"), "seems wise", "Keep going is off")
		expect(t, "switching itself on", 403, chats+"/"+id+"/keep-going", map[string]bool{"on": true}, "", "only the owner")
		if status, out := p.postAs(1, steer, text("late"), ""); status != 403 {
			t.Error("an ended turn", status, out)
		}
		f.settled("a/x")
		if told := f.told("a/x"); len(told) != 1 || told[0] != "steer by : as asked" {
			t.Errorf("%q", told)
		}
	})
	t.Run("off and woken", func(t *testing.T) {
		id := open(t, false)
		if err := addWake(context.Background(), f.r.Store.db, id, 0, wakeItem{Kind: "watch", WS: "a/x", Outcome: &watchOutcome{Reached: "done"}, key: "watch/9"}); err != nil {
			t.Fatal(err)
		}
		f.r.kickWakes()
		began(t, id, 2)
		expect(t, "no owner request", 403, steer, text("go"), "", "the owner didn't ask")
		expect(t, "its own idea", 403, steer, text("go"), "seems wise", "Keep going is off")
		expect(t, "a note", 403, "/v1/notes", map[string]any{"id": "a/y", "kind": "TASK", "text": "x", "by": "AGENT"}, "", "the owner didn't ask")
		expect(t, "a start", 403, "/v1/workstreams", map[string]any{"path": "a/y", "title": "y", "repo": "o/r"}, "", "the owner didn't ask")
		expect(t, "a prompt", 403, "/v1/prompts/a%2Fx/1", map[string]string{"answer": "allow"}, "", "")
		// The owner joins in: that is a request.
		f.say(id, "yes, steer it")
		expect(t, "asked in a follow-up", 202, steer, text("go"), "", "")
	})
	t.Run("on, then off", func(t *testing.T) {
		id := open(t, true)
		began(t, id, 2)
		if !f.thread(id).latest().Event.KeepGoing {
			t.Fatal("not told it is on")
		}
		expect(t, "its own decision", 202, steer, text("rename it"), "the API reads better", "")
		expect(t, "without saying why", 403, steer, text("x"), "", "ownDecision")
		expect(t, "a prompt", 403, "/v1/prompts/a%2Fx/1", map[string]string{"answer": "allow"}, "safe", "permission prompt is the owner's")
		f.settled("a/x")
		if told := f.told("a/x"); len(told) != 1 || !strings.HasPrefix(told[0], "steer by chief: "+chiefMark+" Why: the API reads better]\nrename it") {
			t.Errorf("%q", told)
		}
		// Another conversation has no part in it.
		first, a := p, id
		b := f.say("", "hello")
		eventually(t, "the other turn", func() bool { return p != first && f.thread(b).latest().Handle != "" })
		expect(t, "another conversation", 403, steer, text("x"), "why not", "Keep going is off")
		p = first
		f.keepGoing(a, false)
		expect(t, "off mid-turn", 403, steer, text("x"), "wise", "Keep going is off")
		expect(t, "off mid-turn, unattributed", 403, steer, text("x"), "", "switched off during this turn")
		f.keepGoing(a, true)
		expect(t, "a stale turn under a new grant", 403, steer, text("x"), "wise", "after this turn began")
		f.say(a, "do steer it")
		expect(t, "the owner's later request", 202, steer, text("x"), "", "")
		h, err := f.r.Store.grants(context.Background(), a)
		if err != nil || len(h) != 2 || h[0].OffAt == "" || h[1].OffAt != "" || len(h[0].Actions) != 1 || h[0].Actions[0].Reason != "the API reads better" || h[0].Actions[0].WS != "a/x" {
			t.Fatalf("%+v %v", h, err)
		}
		feed, _ := f.r.Store.Feed(context.Background(), "a/x", 0, 100)
		if !slices.ContainsFunc(feed, func(e FeedEntry) bool { return e.Type == "chief.acted" && strings.Contains(string(e.Data), a) }) {
			t.Error("the workstream's history doesn't say who acted")
		}
	})
	t.Run("on from the first message", func(t *testing.T) {
		open(t, false)
		begin := map[string]any{"text": "work through these tonight", "keepGoing": true}
		var d threadDetail
		call(t, f.srv, "POST", chats, begin, 202, &d)
		id := d.Conversation.ID
		began(t, id, 1)
		if !d.Conversation.KeepGoing || f.thread(id).latest().Event != nil || p.input != "work through these tonight" {
			t.Fatalf("%+v began with %q", d.Conversation, p.input)
		}
		expect(t, "its own decision", 202, steer, text("rename it"), "the API reads better", "")
		// Neither a chief nor a later message can switch it on that way.
		expect(t, "another conversation of its own", 403, chats, begin, "", "only the owner")
		call(t, f.srv, "POST", chats+"/"+id+"/messages", begin, 400, nil)
		f.keepGoing(id, false)
		expect(t, "off in its first turn", 403, steer, text("x"), "wise", "Keep going is off")
		p.set("idle", textMessage("ASSISTANT", "done"))
		f.ended(id, 1)
		f.quiet(id, 1)

		p = nil
		other := f.say("", "just look")
		began(t, other, 1)
		expect(t, "a conversation started without it", 403, steer, text("x"), "wise", "Keep going is off")
	})
	t.Run("owner only", func(t *testing.T) {
		id := open(t, true)
		began(t, id, 2)
		cap := f.question("a/x", QuestionSpec{ID: "Q-1", Kind: "gate-cap", Text: "3 rounds blocked", Options: []string{"Keep fixing", "Mark ready anyway", "Abandon"}})
		answer := func(id, a, says string, want int) {
			t.Helper()
			expect(t, a, want, "/v1/questions/"+url.PathEscape(id)+"/answer", map[string]string{"answer": a}, "reasonable", says)
		}
		answer(cap, "Abandon", "", 403)
		answer(cap, "b", "only the owner", 403)
		answer(cap, "Keep fixing\nStart with the parser.", "", 200)
		f.settled("a/x")
		told := f.told("a/x")
		// The factory still reads the option on the first line.
		if last := told[len(told)-1]; !strings.HasPrefix(last, "answered by chief: Keep fixing\n"+chiefMark) || !strings.HasSuffix(last, "Start with the parser.") {
			t.Errorf("%q", last)
		}
		qs, _ := f.r.Store.Questions(context.Background(), "a/x", false)
		if qs[0].AnsweredBy != "chief" {
			t.Errorf("%+v", qs[0])
		}
		answer(f.question("a/x", QuestionSpec{ID: "Q-2", Kind: "changed", Text: "someone pushed", Options: []string{"Review the current change"}}), "Review the current change", "only the owner", 403)
		// An owner who answers first is not answered over.
		q := f.question("a/x", QuestionSpec{ID: "Q-3", Kind: "failed", Text: "retry?", Options: []string{"Retry", "Abandon"}})
		call(t, f.srv, "POST", "/v1/questions/"+url.PathEscape(q)+"/answer", map[string]string{"answer": "Retry"}, 200, nil)
		answer(q, "Retry", "", 409)
	})
	// That a write didn't happen is what the owner found when they looked.
	t.Run("attesting no change", func(t *testing.T) {
		id := open(t, true)
		began(t, id, 2)
		const word = "I verified no change (4XV6OPIFJJCJH6NDKH6HWXI2FA)"
		ask := func(n string) string {
			return "/v1/questions/" + url.PathEscape(f.question("a/x", QuestionSpec{ID: n, Kind: "failed", Text: "Deliver failed: lost response", Options: []string{"Retry", "Abandon", word}})) + "/answer"
		}
		q := ask("Q-1")
		for _, a := range []string{word, " " + strings.ToLower(word) + "\nnothing is listed", "C", "c"} {
			expect(t, a, 403, q, map[string]string{"answer": a}, "nothing is listed", "only the owner")
		}
		expect(t, "Retry", 200, q, map[string]string{"answer": "Retry"}, "it only looks again", "")
		f.settled("a/x")
		q = ask("Q-2")
		f.say(id, "I looked, nothing opened. Tell it so.")
		expect(t, "the owner's word, passed on", 200, q, map[string]string{"answer": word}, "", "")
	})
	// With Deliver on or off, accepting a final BLOCK releases what waits on
	// the work: the owner's. Another repair, or leaving drafts, isn't.
	for name, c := range map[string]struct {
		options, his, its []string
	}{
		"final BLOCK, delivering":     {[]string{"Keep fixing", "Mark ready anyway", "Leave as draft", "Abandon"}, []string{"Mark ready anyway", " mark ready anyway\nit is fine", "B"}, []string{"Leave as draft", "Keep fixing"}},
		"final BLOCK, unopened":       {[]string{"Keep fixing", "Open anyway", "Leave as draft", "Abandon"}, []string{"Open anyway", " open anyway\nit is fine", "B"}, []string{"Leave as draft", "Keep fixing"}},
		"final BLOCK, not shown":      {[]string{"Keep fixing", "Submit anyway", "Keep the last version", "Abandon"}, []string{"Submit anyway", " submit anyway\nit is fine", "B"}, []string{"Keep the last version", "Keep fixing"}},
		"final BLOCK, not delivering": {[]string{"Keep fixing", "Finish with findings", "Abandon"}, []string{"Finish with findings", " finish with findings\nit is fine", "b"}, []string{"Keep fixing"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			id := open(t, true)
			began(t, id, 2)
			call(t, f.srv, "POST", "/v1/notes", map[string]any{"id": "b/after", "kind": "TASK", "text": "After x", "by": "USER", "blockedBy": []string{"a/x"}}, 201, nil)
			ask := func(n string) string {
				return "/v1/questions/" + url.PathEscape(f.question("a/x", QuestionSpec{ID: n, Kind: "gate-cap", Text: "Gate round 3 blocked", Options: c.options})) + "/answer"
			}
			q := ask("Q-1")
			for _, a := range c.his {
				expect(t, a, 403, q, map[string]string{"answer": a}, "it is only advisory", "only the owner")
			}
			x, err := f.r.Store.NoteIndex(ctx)
			if err != nil || !x.Blocked("b/after") || f.note("a/x").Status != "OPEN" || phaseOf(t, f.r, "a/x") != "build" {
				t.Fatal("released", err)
			}
			call(t, f.srv, "POST", q, map[string]string{"answer": c.his[0]}, 200, nil)
			f.settled("a/x")
			for i, a := range c.its {
				expect(t, a, 200, ask(fmt.Sprintf("Q-%d", i+2)), map[string]string{"answer": a}, "worth another go", "")
				f.settled("a/x")
			}
		})
	}
}

// "When A passes review, start B, then when B passes start C; stop if
// either blocks": the chief plays its part, and fab wakes it in time, tells
// it which happened and never lets a repeated start make a second B.
func TestKeepGoingInSequence(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked=%v", blocked), func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "fab.db")
			next := map[string]string{"q/a": "q/b", "q/b": "q/c"}
			starts := map[string][]int{}
			play := func(p *playedTurn) string {
				if p.n == 1 {
					p.watch("q/a", "start q/b if it passed")
					return "watching"
				}
				for done, then := range next {
					if !strings.Contains(p.input, done+" (") {
						continue
					}
					if !strings.Contains(p.input, "Gate round 1: PASS.") || strings.Contains(p.input, "Abandoned") {
						return "stopping: it didn't pass"
					}
					body := map[string]any{"path": then, "title": then, "repo": "o/r", "brief": "next"}
					status, _ := p.post("/v1/workstreams", body, "the owner's sequence: "+done+" passed")
					again, _ := p.post("/v1/workstreams", body, "as after a lost reply")
					starts[then] = append(starts[then], status, again)
					if then != "q/c" {
						p.watch(then, "start q/c if it passed")
					}
				}
				return "ok"
			}
			f := openWatchFixture(t, db, play)
			f.start("q/a")
			id := f.say("", "Tonight, when A passes review, start B, then when B passes start C; stop if either blocks")
			f.ended(id, 1)
			f.keepGoing(id, true)
			n := len(f.thread(id)) + 1
			f.ended(id, n)
			f.stop()
			f = openWatchFixture(t, db, play) // the grant and the watch outlive fab serve
			verdict := map[bool]string{false: "PASS", true: "BLOCK"}[blocked]
			review := func(verdict string) played {
				return played{To: []string{"gate", "done"}, Reason: "gate round 1: " + verdict, Set: map[string]any{
					"round": map[string]int{"build": 1, "gate": 1}, "gates": []any{map[string]any{"build": 1, "round": 1, "verdict": verdict}}}}
			}
			f.do("q/a", review(verdict))
			f.ended(id, n+1)
			if blocked {
				if _, _, err := f.r.Store.Workstream(context.Background(), "q/b"); err != ErrNotFound {
					t.Fatal("started after a BLOCK", err)
				}
				f.quiet(id, n+1)
				return
			}
			f.settled("q/b")
			if by := f.note("q/b").By; by != "AGENT" {
				t.Error("the start reads as the owner's:", by)
			}
			f.do("q/b", review("PASS"))
			x := f.ended(id, n+2)
			has(t, "event", x.Input, "Recorded as done under Keep going", "startWorkstream q/b", "Keep going is on")
			for _, ws := range []string{"q/b", "q/c"} {
				if !slices.Equal(starts[ws], []int{201, 409}) {
					t.Errorf("starting %s twice: %v", ws, starts[ws])
				}
			}
			f.quiet(id, n+2)
		})
	}
}

// Overnight, with no owner around: A needs a fix in another repository that
// nobody named. The chief starts it, answers its design question, and
// carries the result back to A.
func TestKeepGoingOvernight(t *testing.T) {
	var log []string
	step := func(what string, status int, out string) {
		log = append(log, fmt.Sprintf("%s %d", what, status))
		if status >= 300 {
			log = append(log, out)
		}
	}
	f := newWatchFixture(t, func(p *playedTurn) string {
		switch {
		case p.n == 1:
			p.watch("app/a", "check it before the merge")
		case strings.Contains(p.input, "switched on Keep going"):
			s, out := p.post("/v1/workstreams", map[string]any{"path": "engine/fix", "title": "Fix the engine", "repo": "sample/engine", "brief": "app/a needs it"}, "app/a can't continue without it")
			step("start", s, out)
			s, out = p.watch("engine/fix", "tell app/a it is there")
			step("watch", s, out)
		case strings.Contains(p.input, "stopped for QUESTION engine/fix/shape"):
			s, out := p.post("/v1/notes/engine%2Ffix%2Fshape/answer", map[string]string{"answer": "A flag"}, "smallest API that serves app/a")
			step("answer", s, out)
		case strings.Contains(p.input, "engine/fix (Fix the engine): Done"):
			s, out := p.post("/v1/notes/app%2Fa%2Fengine/answer", map[string]string{"answer": "It is fixed: use the flag"}, "engine/fix is done")
			step("advance", s, out)
		}
		return "ok"
	})
	f.start("app/a")
	id := f.say("", "Keep working through this through the night")
	f.ended(id, 1)
	f.builderAsks("app/a/engine", "The engine lacks this. What now?")
	f.quiet(id, 1) // its builder is still working
	f.parks("app/a", "app/a/engine")
	has(t, "event", f.ended(id, 2).Input, "Build · waiting for an answer", "The engine lacks this. What now?", "Keep going is off")
	// The switch is news, but not that app/a is blocked.
	f.keepGoing(id, true)
	if x := f.ended(id, 3); len(x.Event.Items) != 1 || x.Event.Items[0].Kind != "on" {
		t.Fatalf("%+v", x.Event)
	}
	eventually(t, "the sibling", func() bool {
		_, _, err := f.r.Store.Workstream(context.Background(), "engine/fix")
		ws, _ := f.r.Store.watches(context.Background(), id)
		return err == nil && len(ws) == 2
	})
	f.settled("engine/fix")
	f.builderAsks("engine/fix/shape", "A flag or a new field?", "A flag", "A field")
	f.parks("engine/fix", "engine/fix/shape")
	// An answer is recorded before it is steered to its builder.
	eventually(t, "its design question answered", func() bool { return len(f.told("engine/fix")) > 0 })
	d := f.note("engine/fix/shape")
	if d.By != "AGENT" {
		t.Error("the decision reads as the owner's")
	}
	has(t, "decision", d.Text, "A flag", "Decided by the owner's chief under Keep going: smallest API that serves app/a")
	has(t, "builder", strings.Join(f.told("engine/fix"), "\n"), "steer by chief: "+chiefMark, "The owner's chief, not the owner, decided", "Why: smallest API")
	// Resolving a blocker leaves the watch for the end.
	f.do("engine/fix", played{To: []string{"gate", "done"}})
	eventually(t, "app/a told", func() bool { return len(f.told("app/a")) > 0 })
	has(t, "builder", strings.Join(f.told("app/a"), "\n"), "It is fixed: use the flag")
	n := len(f.thread(id))
	f.ended(id, n)
	f.do("app/a", played{To: []string{"gate", "deliver"}, Set: map[string]any{"round": map[string]int{"build": 1, "gate": 1}, "synced": 1, "prs": []any{pull(1, "OPEN", false, "owned")}}})
	x := f.ended(id, n+1)
	if x.Event.Items[0].Outcome.Reached != "handoff" {
		t.Fatalf("%+v", x.Event)
	}
	f.do("app/a", played{To: []string{"done"}})
	if x = f.ended(id, n+2); x.Event.Items[0].Outcome.Reached != "done" {
		t.Fatalf("%+v", x.Event)
	}
	f.quiet(id, n+2)
	want := []string{"start 201", "watch 201", "answer 200", "advance 200"}
	if !slices.Equal(log, want) {
		t.Errorf("%q, want %q", log, want)
	}
}

// A chief's answer only restarts finished work by explicit request.
func TestKeepGoingRelay(t *testing.T) {
	var p *playedTurn
	f := newWatchFixture(t, func(q *playedTurn) string { p = q; return "" })
	f.start("a/x")
	f.builderAsks("a/x/shape", "Which?", "This", "That")
	if _, err := f.r.Create(context.Background(), Workstream{ID: "b/y", Title: "Y", Repo: "o/r", Brief: "b", BlockedBy: []string{"a/x/shape"}}); err != nil {
		t.Fatal(err)
	}
	f.settled("b/y")
	id, _ := f.r.Store.accept(context.Background(), "", "earlier", "", false)
	f.r.Store.checkpoint(context.Background(), turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1})
	f.keepGoing(id, true)
	eventually(t, "a turn", func() bool { return p != nil && f.thread(id).latest().Handle != "" })
	// It reaches every workstream waiting for it.
	status, out := p.post("/v1/notes/a%2Fx%2Fshape/answer", map[string]any{"answer": "This"}, "simpler, and b/y needs it")
	if status != 200 {
		t.Fatal(status, out)
	}
	for _, ws := range []string{"a/x", "b/y"} {
		f.settled(ws)
		has(t, ws, strings.Join(f.told(ws), "\n"), "steer by chief: "+chiefMark, "not the owner, decided", "Why: simpler, and b/y needs it")
	}
	f.builderAsks("b/y/later", "Also this?")
	f.builderAsks("b/y/more", "Add more?")
	f.do("b/y", played{To: []string{"gate", "done"}})
	status, out = p.post("/v1/notes/b%2Fy%2Flater/answer", map[string]any{"answer": "No"}, "not worth it")
	f.settled("b/y")
	if status != 200 || !strings.Contains(out, `"steered":[]`) || phaseOf(t, f.r, "b/y") != "done" {
		t.Fatal(status, out)
	}
	if d := f.note("b/y/later"); d.Kind != "DECISION" || d.By != "AGENT" || !strings.Contains(d.Text, "not worth it") {
		t.Fatal(d)
	}
	const more = "/v1/notes/b%2Fy%2Fmore/answer"
	restart := map[string]any{"answer": "Yes", "reopen": true}
	if status, out = p.postAs(p.n-1, more, restart, "old request"); status != 403 || f.note("b/y/more").Kind != "QUESTION" {
		t.Fatal(status, out)
	}
	if status, out = p.post(more, restart, "a/x needs it"); status != 200 {
		t.Fatal(status, out)
	}
	f.settled("b/y")
	if phase := phaseOf(t, f.r, "b/y"); phase != "build" {
		t.Error(phase)
	}

	// The human path is as it was.
	f.builderAsks("a/x/name", "Name?")
	call(t, f.srv, "POST", "/v1/notes/a%2Fx%2Fname/answer", map[string]string{"answer": "Bob"}, 200, nil)
	f.settled("a/x")
	told := f.told("a/x")
	if f.note("a/x/name").By != "USER" || !strings.HasPrefix(told[len(told)-1], "steer by : The owner answered note a/x/name") {
		t.Errorf("%q", told)
	}
	status, _ = p.post("/v1/notes/a%2Fx%2Fname/answer", map[string]any{"answer": "Alice"}, "better")
	if status != 409 || f.note("a/x/name").Text != "Bob" {
		t.Error("answered over the owner", status, f.note("a/x/name").Text)
	}
	if status, out := p.post("/v1/notes", map[string]any{"id": "a/x/name", "kind": "DECISION", "text": "Alice", "by": "USER"}, "better"); status < 400 {
		t.Error("rewrote the owner's decision", out)
	}
}

// Who started the work isn't who wrote it: the owner's TASK stays his.
func TestKeepGoingBrief(t *testing.T) {
	var p *playedTurn
	f := newWatchFixture(t, func(q *playedTurn) string { p = q; return "" })
	id, _ := f.r.Store.accept(context.Background(), "", "earlier", "", false)
	f.r.Store.checkpoint(context.Background(), turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1})
	f.keepGoing(id, true)
	eventually(t, "a turn", func() bool { return p != nil && f.thread(id).latest().Handle != "" })
	call(t, f.srv, "POST", "/v1/notes", map[string]any{"id": "b/first", "kind": "TASK", "text": "First", "by": "USER"}, 201, nil)
	for _, c := range []struct {
		path, by, text, brief string // the TASK there, and the brief it starts with
		note, state           string
	}{
		{"b/his", "USER", "Export\nAs CSV.", " As CSV.\n", "USER", ""},
		{"b/title-only", "USER", "Export", "", "USER", ""},
		{"b/changed", "USER", "Export\n\nAs CSV.", "As JSON.", "AGENT", "chief"},
		{"b/proposed", "AGENT", "Export\n\nAs CSV.", "As CSV.", "AGENT", "chief"},
		{"b/new", "", "", "As CSV.", "AGENT", "chief"},
	} {
		if c.by != "" {
			call(t, f.srv, "POST", "/v1/notes", map[string]any{"id": c.path, "kind": "TASK", "text": c.text, "by": c.by}, 201, nil)
		}
		if status, out := p.post("/v1/workstreams", map[string]any{"path": c.path, "title": "Export", "brief": c.brief, "repo": "o/r", "blockedBy": []string{"b/first"}}, "b/first can wait"); status != 201 {
			t.Fatal(c.path, status, out)
		}
		f.settled(c.path)
		_, raw, err := f.r.Store.Workstream(context.Background(), c.path)
		if err != nil {
			t.Fatal(err)
		}
		var s struct{ Workstream struct{ By string } }
		json.Unmarshal(raw, &s)
		if n := f.note(c.path); n.By != c.note || s.Workstream.By != c.state || !slices.Equal(n.BlockedBy, []string{"b/first"}) {
			t.Errorf("%s: a note by %s, a brief by %q", c.path, n.By, s.Workstream.By)
		}
		if got := f.feed(c.path, "chief.acted"); len(got) != 1 || !strings.Contains(got[0], "startWorkstream") {
			t.Errorf("%s: %q", c.path, got)
		}
	}
}

// watchedAgents can't reach the agent "gone".
type watchedAgents struct{ *DemoAgents }

func (a watchedAgents) Send(ctx context.Context, h, text string) (MessageReceipt, error) {
	if h == "gone" {
		return MessageReceipt{}, errors.New("no such agent")
	}
	return a.DemoAgents.Send(ctx, h, text)
}

func (f *watchFixture) feed(ws, kind string) []string {
	f.Helper()
	all, err := f.r.Store.Feed(context.Background(), ws, 0, 1000)
	if err != nil {
		f.Fatal(err)
	}
	var out []string
	for _, e := range all {
		if e.Type == kind {
			out = append(out, string(e.Data))
		}
	}
	return out
}

// Activity can say whose each of these was, without reading the text.
func TestKeepGoingFeed(t *testing.T) {
	var p *playedTurn
	f := newWatchFixture(t, func(q *playedTurn) string { p = q; return "" })
	f.start("a/x")
	id, _ := f.r.Store.accept(context.Background(), "", "earlier", "", false)
	f.r.Store.checkpoint(context.Background(), turn{threadSummary: threadSummary{ID: id, State: "idle"}, Number: 1})
	f.keepGoing(id, true)
	eventually(t, "a turn", func() bool { return p != nil && f.thread(id).latest().Handle != "" })
	for _, who := range []string{"chief", "owner"} {
		post := func(path string, body any, want int, out any) {
			t.Helper()
			if who == "owner" {
				call(t, f.srv, "POST", path, body, want, out)
				return
			}
			status, got := p.post(path, body, "it helps")
			if status != want {
				t.Fatal(path, status, got)
			}
			if out != nil {
				json.Unmarshal([]byte(got), out)
			}
		}
		var sent struct{ Notifications []Notification }
		post("/v1/notifications", map[string]any{"workstreams": []string{"a/x"}, "text": "Checks are down."}, 201, &sent)
		post(fmt.Sprintf("/v1/notifications/%d/withdraw", sent.Notifications[0].ID), map[string]any{}, 200, nil)

		// The answer readies one TASK and doesn't reach the agent of another.
		q := "a/x/" + who
		f.builderAsks(q, "Which?")
		call(t, f.srv, "POST", "/v1/notes", map[string]any{"id": "a/x/after-" + who, "kind": "TASK", "text": "After", "blockedBy": []string{q}}, 201, nil)
		post("/v1/notes/"+url.PathEscape(q)+"/answer", map[string]string{"answer": "This"}, 200, nil)
		call(t, f.srv, "POST", "/v1/notes", map[string]any{"id": "solo-" + who, "kind": "TASK", "text": "Alone"}, 201, nil)
		call(t, f.srv, "POST", "/v1/notes", map[string]any{"id": "solo-" + who + "/q", "kind": "QUESTION", "text": "ok?", "agent": "gone"}, 201, nil)
		post("/v1/notes/"+url.PathEscape("solo-"+who+"/q")+"/answer", map[string]string{"answer": "Yes"}, 200, nil)
	}
	for kind, mark := range map[string]string{"notification.recorded": `"by":"chief"`, "notification.withdrawn": `"by":"chief"`,
		"note.ready": `"decidedBy":"AGENT"`, "note.relay-failed": `"by":"chief"`} {
		ws := "a/x"
		if kind == "note.relay-failed" {
			ws = ""
		}
		if got := f.feed(ws, kind); len(got) != 2 || !strings.Contains(got[0], mark) || strings.Contains(got[1], mark) {
			t.Errorf("%s: %q", kind, got)
		}
	}
}

// One cause that keeps coming back while the owner is away stops waking the
// chief. A different one, the end and his stepping in still do.
func TestKeepGoingDoesNotSpin(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "see it through")
		}
		if _, rest, ok := strings.Cut(p.input, "Question a/x:"); ok && p.n < 6 {
			q, _, _ := strings.Cut(rest, " ")
			p.post("/v1/questions/"+url.PathEscape("a/x:"+q)+"/answer", map[string]string{"answer": "Retry"}, "worth another go")
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "see a/x through")
	f.ended(id, 1)
	f.keepGoing(id, true)
	f.ended(id, 2)
	n := 0
	ask := func(why string) string {
		n++
		return f.question("a/x", QuestionSpec{ID: fmt.Sprintf("Q-%d", n), Kind: "failed", Text: why, Options: []string{"Retry", "Abandon"}})
	}
	for i := range repeats {
		ask("push refused")
		if last := strings.Contains(f.ended(id, 3+i).Input, "You won't be woken for it again"); last != (i == repeats-1) {
			t.Errorf("round %d: last=%v", i, last)
		}
		f.settled("a/x")
	}
	ask("push refused")
	f.quiet(id, 2+repeats)
	f.do("a/x", played{Set: map[string]any{"questions": []any{}}})
	q := ask("the tests can't reach the registry")
	has(t, "event", f.ended(id, 3+repeats).Input, "can't reach the registry")
	call(t, f.srv, "POST", "/v1/questions/"+url.PathEscape(q)+"/answer", map[string]string{"answer": "Retry"}, 200, nil)
	f.settled("a/x")
	ask("push refused")
	has(t, "event", f.ended(id, 4+repeats).Input, "push refused")
	f.do("a/x", played{To: []string{"gate", "done"}, Set: map[string]any{"questions": []any{}}})
	if x := f.ended(id, 5+repeats); x.Event.Items[0].Outcome == nil {
		t.Fatalf("%+v", x.Event)
	}
}

// Switching off withdraws the switch's own event, not what the watch has to
// tell.
func TestKeepGoingOffKeepsWatches(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "report")
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "tell me when it finishes")
	f.ended(id, 1)
	f.chief.off = true
	f.keepGoing(id, true)
	f.question("a/x", QuestionSpec{ID: "Q-1", Kind: "failed", Text: "retry?", Options: []string{"Retry", "Abandon"}})
	f.keepGoing(id, false)
	f.do("a/x", played{To: []string{"gate", "done"}, Set: map[string]any{"questions": []any{}}})
	f.chief.off = false
	f.r.kickWakes()
	x := f.ended(id, 2)
	if x.Event.KeepGoing || len(x.Event.Items) != 1 || x.Event.Items[0].Kind != "watch" {
		t.Fatalf("%+v", x.Event)
	}
	f.quiet(id, 2)
}

// refuse has a tick of ws refused, by a step on ws's own worker, which may
// still be draining the last one's events: it would step a tick refused from
// here too.
func (f *watchFixture) refuse(ws, why string) {
	f.Helper()
	ctx, st := context.Background(), f.r.Store
	ev, err := st.AppendEvent(ctx, ws, map[string]any{"kind": "tick", "refuse": why})
	if err != nil {
		f.Fatal(err)
	}
	f.r.Kick(ws)
	eventually(f.T, "the tick refused", func() bool {
		evs, err := st.PendingEvents(ctx, ws)
		return err == nil && !slices.ContainsFunc(evs, func(e Event) bool { return e.Seq == ev.Seq })
	})
	if w, _, _ := st.Workstream(ctx, ws); w.Error != stepFailed+why {
		f.Fatalf("error %q, want %q", w.Error, stepFailed+why)
	}
}

// cleared waits for a step of ws that works.
func (f *watchFixture) cleared(ws string) {
	f.Helper()
	eventually(f.T, "a step that works", func() bool { w, _, _ := f.r.Store.Workstream(context.Background(), ws); return w.Error == "" })
}

// blockers are the two ways one cause keeps stopping a/x. ask stops it for
// the i-th time; the path and body say how its way is cleared.
var blockers = map[string]struct {
	ask  func(f *watchFixture, i int)
	says string
	path string
	body map[string]string
}{
	"repair limit": {func(f *watchFixture, i int) {
		f.question("a/x", QuestionSpec{ID: fmt.Sprintf("Q-%d", i), Kind: "gate-cap", Text: fmt.Sprintf("Gate round %d blocked", i), Options: []string{"Keep fixing", "Abandon"}})
	}, "repair limit reached", "/v1/workstreams/a%2Fx/steer", map[string]string{"text": "Fix the parser first."}},
	"builder's question": {func(f *watchFixture, i int) {
		f.builderAsks("a/x/shape", fmt.Sprintf("Which shape, now in draft %d?", i), "This", "That")
		f.parks("a/x", "a/x/shape")
	}, "stopped for QUESTION a/x/shape", "/v1/notes/a%2Fx%2Fshape/answer", map[string]string{"answer": "This"}},
}

// The owner's steer, or his answer to a builder, is him stepping in: he need
// not write in the conversation too for the next stop to be told.
func TestOwnerStepsInElsewhere(t *testing.T) {
	for name, b := range blockers {
		t.Run(name, func(t *testing.T) {
			f := newWatchFixture(t, func(p *playedTurn) string {
				if p.n == 1 {
					p.watch("a/x", "see it through")
				}
				return "ok"
			})
			f.start("a/x")
			id := f.say("", "see a/x through")
			f.ended(id, 1)
			for i := range repeats + 2 {
				b.ask(f, i)
				x := f.ended(id, 2+i)
				has(t, "event", x.Input, b.says)
				if strings.Contains(x.Input, "You won't be woken for it again") {
					t.Errorf("stop %d said to be the last", i)
				}
				f.quiet(id, 2+i)
				call(t, f.srv, "POST", b.path, b.body, map[bool]int{true: 202, false: 200}[strings.HasSuffix(b.path, "steer")], nil)
				f.settled("a/x")
			}
			f.quiet(id, 3+repeats)
		})
	}
}

// What the chief does about them itself isn't, nor is anything else that
// happens meanwhile: with the owner away, the limit holds.
func TestChiefCannotResetItsLimit(t *testing.T) {
	for name, b := range blockers {
		t.Run(name, func(t *testing.T) {
			f := newWatchFixture(t, func(p *playedTurn) string {
				if p.n == 1 {
					p.watch("a/x", "see it through")
				}
				if strings.Contains(p.input, b.says) {
					if status, out := p.post(b.path, b.body, "worth another go"); status >= 300 {
						p.Error(status, out)
					}
					p.watch("a/x", fmt.Sprintf("a better reason, turn %d", p.n))
				}
				return "ok"
			})
			f.start("a/x")
			f.start("b/x")
			id := f.say("", "see a/x through")
			f.ended(id, 1)
			f.keepGoing(id, true)
			f.ended(id, 2)
			n := 2
			for i := range repeats {
				b.ask(f, i)
				n++
				if last := strings.Contains(f.ended(id, n).Input, "You won't be woken for it again"); last != (i == repeats-1) {
					t.Errorf("stop %d: last=%v", i, last)
				}
				f.settled("a/x")
			}
			b.ask(f, repeats)
			f.quiet(id, n)
			f.do("a/x", played{Set: map[string]any{"questions": []any{}, "waitingOn": []any{}}})
			f.tick("a/x")
			call(t, f.srv, "POST", "/v1/workstreams/b%2Fx/steer", map[string]string{"text": "Something else."}, 202, nil)
			f.settled("b/x")
			f.keepGoing(id, false)
			f.keepGoing(id, true)
			n++
			f.ended(id, n)
			b.ask(f, repeats+1)
			f.quiet(id, n)
			// Until the owner does step in.
			call(t, f.srv, "POST", "/v1/workstreams/a%2Fx/steer", map[string]string{"text": "Try the other way."}, 202, nil)
			f.settled("a/x")
			b.ask(f, repeats+2)
			has(t, "event", f.ended(id, n+1).Input, b.says)
		})
	}
}

// A failure that lasts is one event, however often its step is refused. The
// same one after it cleared is another, but only so often; a different one
// always is.
func TestKeepGoingErrorRecurs(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "see it through")
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "see a/x through")
	f.ended(id, 1)
	f.keepGoing(id, true)
	f.ended(id, 2)
	refuse := func(why string) { t.Helper(); f.refuse("a/x", why) }
	works := func() {
		t.Helper()
		f.play("a/x", played{})
		f.cleared("a/x")
	}
	event := func(n int, says string) string {
		t.Helper()
		x := f.ended(id, n)
		if len(x.Event.Items) != 1 || x.Event.Items[0].Kind != "error" {
			t.Fatalf("%+v", x.Event)
		}
		has(t, "event", x.Input, says)
		return x.Input
	}
	n := 2
	// The next tick may well work.
	refuse("a hiccup")
	f.quiet(id, n)
	works()
	for i := range repeats {
		n++
		refuse(fmt.Sprintf("poll failed on try %d: i/o timeout", i))
		refuse(fmt.Sprintf("poll failed on try %d: i/o timeout", i+10))
		if last := strings.Contains(event(n, "i/o timeout"), "You won't be woken for it again"); last != (i == repeats-1) {
			t.Errorf("round %d: last=%v", i, last)
		}
		refuse("poll failed on try 88: i/o timeout")
		f.quiet(id, n)
		works()
	}
	refuse("poll failed on try 98: i/o timeout")
	refuse("poll failed on try 99: i/o timeout")
	f.quiet(id, n)
	works()
	refuse("the base branch was deleted")
	refuse("the base branch was deleted")
	event(n+1, "base branch was deleted")
	// Cleared before anyone was told.
	f.chief.off = true
	works()
	refuse("no space left")
	refuse("no space left")
	f.quiet(id, n+1)
	works()
	f.chief.off = false
	f.quiet(id, n+1)
}

func TestCause(t *testing.T) {
	same := [][2]string{
		{"gate round 3 blocked at 316f98f", "gate round 4 blocked at 89b04b5"},
		{"the builder failed: \"I got stuck on A\"", "the builder failed: \"I gave up on B\""},
		{"push refused\ntry 1", "push refused\nother output"},
	}
	for _, c := range same {
		if cause(c[0]) != cause(c[1]) {
			t.Errorf("%q and %q", cause(c[0]), cause(c[1]))
		}
	}
	if cause("push refused") == cause("poll refused") {
		t.Error("different causes are one")
	}
}

// Fab never starts another turn over one that failed or was cut short, with
// the switch either way. The owner's Retry still works, and what happened
// meanwhile is told once, when his turn has ended well.
func TestWakesWaitForTheOwner(t *testing.T) {
	for _, on := range []bool{false, true} {
		for _, how := range []string{"retry", "message", "compacted"} {
			t.Run(fmt.Sprintf("on=%v/%s", on, how), func(t *testing.T) {
				failing := true
				f := newWatchFixture(t, func(p *playedTurn) string {
					switch {
					case p.n == 1:
						p.watch("a/x", "look")
					case failing:
						return "FAIL"
					case how == "compacted" && p.n == 3:
						p.set("running", AgentMessage{Role: summaryRole, Text: "They discussed a/x.", Kept: 0})
					}
					return "ok"
				})
				f.start("a/x")
				id := f.say("", "watch it")
				f.ended(id, 1)
				if on {
					f.keepGoing(id, true) // its first turn fails
				} else {
					f.say(id, "how is it going?")
				}
				if x := f.ended(id, 2); x.State != "failed" {
					t.Fatal(x.State)
				}
				asked := f.thread(id).latest().Input
				f.do("a/x", played{Ask: &QuestionSpec{ID: "Q-1", Kind: "failed", Text: "retry?", Options: []string{"Retry", "Abandon"}}})
				f.quiet(id, 2)
				f.do("a/x", played{To: []string{"gate", "done"}, Set: map[string]any{"questions": []any{}}})
				f.quiet(id, 2)
				if w, _ := f.r.Store.watches(context.Background(), id); w[0].Ended != "met" || w[0].Delivered != 0 {
					t.Fatalf("%+v", w[0])
				}
				failing = false
				if how == "retry" {
					var d threadDetail
					call(t, f.srv, "GET", chats+"/"+id, nil, 200, &d)
					call(t, f.srv, "POST", chats+"/"+id+"/retry", map[string]any{"failedAt": d.Conversation.UpdatedAt}, 202, nil)
				} else {
					f.say(id, "carry on")
				}
				event := 4
				x := f.ended(id, event)
				if x.Event == nil || len(x.Event.Items) != 1 || x.Event.Items[0].Kind != "watch" || x.Event.KeepGoing != on {
					t.Fatalf("%+v", x.Event)
				}
				if last := f.thread(id)[2]; how == "retry" && last.Input != asked {
					t.Errorf("retried %q, not %q", last.Input, asked)
				}
				f.quiet(id, event)
			})
		}
	}
}

// A paused turn whose session is lost stays the owner's to continue.
func TestPausedThenLost(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("on=%v", on), func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "fab.db")
			play := func(p *playedTurn) string {
				if p.n == 1 {
					p.watch("a/x", "look")
					return "ok"
				}
				if strings.Contains(p.input, "a/x (Work on a/x): Done") && on {
					p.post("/v1/workstreams", map[string]any{"path": "a/next", "title": "next", "repo": "o/r"}, "it finished")
				}
				if p.input == "wait here" {
					return ""
				}
				return "ok"
			}
			f := openWatchFixture(t, db, play)
			f.start("a/x")
			id := f.say("", "watch it")
			f.ended(id, 1)
			n := 1
			if on {
				f.keepGoing(id, true)
				n++
				f.ended(id, n)
			}
			f.say(id, "wait here")
			n++
			eventually(t, "it to run", func() bool { return f.thread(id).latest().Handle != "" })
			call(t, f.srv, "POST", chats+"/"+id+"/pause", nil, 200, nil)
			f.stop()

			f = openWatchFixture(t, db, play)
			if x := f.ended(id, n); x.State != "interrupted" {
				t.Fatal(x.State)
			}
			f.do("a/x", played{To: []string{"gate", "done"}})
			f.quiet(id, n)
			if _, _, err := f.r.Store.Workstream(context.Background(), "a/next"); err != ErrNotFound {
				t.Fatal("acted by itself", err)
			}
			f.say(id, "go on")
			x := f.ended(id, n+2)
			if x.Event == nil || x.Event.Items[0].Kind != "watch" {
				t.Fatalf("%+v", x.Event)
			}
			f.quiet(id, n+2)
			if _, _, err := f.r.Store.Workstream(context.Background(), "a/next"); on != (err == nil) {
				t.Fatal(err)
			}
		})
	}
}
