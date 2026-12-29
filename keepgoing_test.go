package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
					p.watch("q/a", "finished", "start q/b if it passed")
					return "watching"
				}
				for done, then := range next {
					if !strings.Contains(p.input, "met: "+done+" ") {
						continue
					}
					if !strings.Contains(p.input, "Gate round 1: PASS.") || strings.Contains(p.input, "Stopped") {
						return "stopping: it didn't pass"
					}
					body := map[string]any{"path": then, "title": then, "repo": "o/r", "brief": "next"}
					status, _ := p.post("/v1/workstreams", body, "the owner's sequence: "+done+" passed")
					again, _ := p.post("/v1/workstreams", body, "as after a lost reply")
					starts[then] = append(starts[then], status, again)
					if then != "q/c" {
						p.watch(then, "finished", "start q/c if it passed")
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
			p.watch("app/a", "handoff", "check it before the merge")
		case strings.Contains(p.input, "is held up by QUESTION app/a/engine"):
			s, out := p.post("/v1/workstreams", map[string]any{"path": "engine/fix", "title": "Fix the engine", "repo": "sample/engine", "brief": "app/a needs it"}, "app/a can't continue without it")
			step("start", s, out)
			s, out = p.watch("engine/fix", "finished", "tell app/a it is there")
			step("watch", s, out)
		case strings.Contains(p.input, "is held up by QUESTION engine/fix/shape"):
			s, out := p.post("/v1/notes/engine%2Ffix%2Fshape/answer", map[string]string{"answer": "A flag"}, "smallest API that serves app/a")
			step("answer", s, out)
		case strings.Contains(p.input, "met: engine/fix "):
			s, out := p.post("/v1/notes/app%2Fa%2Fengine/answer", map[string]string{"answer": "It is fixed: use the flag"}, "engine/fix is done")
			step("advance", s, out)
		}
		return "ok"
	})
	f.start("app/a")
	id := f.say("", "Keep working through this through the night")
	f.ended(id, 1)
	// Already blocked before the switch: nothing new happens to it.
	f.builderAsks("app/a/engine", "The engine lacks this. What now?")
	f.quiet(id, 1)
	f.keepGoing(id, true)
	eventually(t, "the sibling", func() bool {
		_, _, err := f.r.Store.Workstream(context.Background(), "engine/fix")
		ws, _ := f.r.Store.watches(context.Background(), id)
		return err == nil && len(ws) == 2
	})
	f.settled("engine/fix")
	f.builderAsks("engine/fix/shape", "A flag or a new field?", "A flag", "A field")
	eventually(t, "its design question answered", func() bool { return f.note("engine/fix/shape").Kind == "DECISION" })
	d := f.note("engine/fix/shape")
	if d.By != "AGENT" {
		t.Error("the decision reads as the owner's")
	}
	has(t, "decision", d.Text, "A flag", "Decided by the owner's chief under Keep going: smallest API that serves app/a")
	f.settled("engine/fix")
	has(t, "builder", strings.Join(f.told("engine/fix"), "\n"), "steer by chief: "+chiefMark, "The owner's chief, not the owner, decided", "Why: smallest API")
	// Resolving a blocker leaves the watch for the end.
	f.do("engine/fix", played{To: []string{"gate", "done"}})
	eventually(t, "app/a told", func() bool { return f.note("app/a/engine").Kind == "DECISION" })
	f.settled("app/a")
	has(t, "builder", strings.Join(f.told("app/a"), "\n"), "It is fixed: use the flag")
	n := len(f.thread(id))
	f.ended(id, n)
	f.do("app/a", played{To: []string{"gate", "deliver"}, Set: map[string]any{"round": map[string]int{"build": 1, "gate": 1}, "synced": 1, "prs": []any{pull(1, "OPEN", false, "owned")}}})
	x := f.ended(id, n+1)
	if x.Event.Items[0].Outcome.Reached != "handoff" {
		t.Fatalf("%+v", x.Event)
	}
	f.quiet(id, n+1) // not again on the merge
	f.do("app/a", played{To: []string{"gate", "done"}})
	f.quiet(id, n+1)
	want := []string{"start 201", "watch 201", "answer 200", "advance 200"}
	if !slices.Equal(log, want) {
		t.Errorf("%q, want %q", log, want)
	}
}

// An answer can reach other workstreams, finished ones too. The chief is
// told before that restarts one.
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
	f.do("b/y", played{To: []string{"gate", "done"}})
	const later = "/v1/notes/b%2Fy%2Flater/answer"
	status, out = p.post(later, map[string]any{"answer": "No"}, "not worth it")
	if status != 409 || !strings.Contains(out, "reopens finished work: b/y") || f.note("b/y/later").Kind != "QUESTION" || phaseOf(t, f.r, "b/y") != "done" {
		t.Fatal(status, out)
	}
	if status, out = p.post(later, map[string]any{"answer": "Yes", "reopen": true}, "a/x needs it"); status != 200 {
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

// One cause that keeps coming back stops waking the chief, and blockers
// answered before it runs never do.
func TestKeepGoingDoesNotSpin(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "finished", "see it through")
		}
		return "ok"
	})
	f.start("a/x")
	id := f.say("", "see a/x through")
	f.ended(id, 1)
	f.keepGoing(id, true)
	f.ended(id, 2)
	for i := range repeats + 1 {
		q := f.question("a/x", QuestionSpec{ID: fmt.Sprintf("Q-%d", i+1), Kind: "failed", Text: "push refused", Options: []string{"Retry", "Abandon"}})
		if i < repeats {
			x := f.ended(id, 3+i)
			if last := strings.Contains(x.Input, "You won't be woken for it again"); last != (i == repeats-1) {
				t.Errorf("round %d: last=%v", i, last)
			}
		} else {
			f.quiet(id, 2+repeats)
		}
		call(t, f.srv, "POST", "/v1/questions/"+url.PathEscape(q)+"/answer", map[string]string{"answer": "Retry"}, 200, nil)
		f.settled("a/x")
	}
	// Its end still wakes it.
	f.do("a/x", played{To: []string{"gate", "done"}})
	x := f.ended(id, 3+repeats)
	if x.Event.Items[0].Kind != "watch" {
		t.Fatalf("%+v", x.Event)
	}
}

// Switching off drops what only the grant asked for, not the watch.
func TestKeepGoingOffKeepsWatches(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 1 {
			p.watch("a/x", "finished", "report")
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

// The provider can be away for a while in the night.
func TestKeepGoingRecovers(t *testing.T) {
	f := newWatchFixture(t, func(p *playedTurn) string {
		if p.n == 2 || p.n == 3 {
			return "FAIL"
		}
		return "ok"
	})
	f.r.RecoverDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	id := f.say("", "carry on tonight")
	f.ended(id, 1)
	f.keepGoing(id, true)
	x := f.ended(id, 4)
	if x.State != "idle" || x.Event.Items[0].Kind != "recover" {
		t.Fatalf("%s %+v", x.State, x.Event)
	}
	has(t, "event", x.Input, "Turn 3 of this conversation ended without finishing", "check before repeating anything")
	f.quiet(id, 4)
	raw, _ := json.Marshal(f.thread(id)[1].Event)
	has(t, "first event", string(raw), `"kind":"on"`)
}
