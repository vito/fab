package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The engine crashes under a workstream: its agents are gone, and its
// holder lives on, holding a session that answers every query with
// fakeClosedError.

// lostFactory steps as the real one does where it matters here. A gate
// launches two finders on a tick, folds their settlements, and decides on
// the tick after the last: with no finder done it fails, asking to Retry;
// with one lost it asks what to do. Build replaces a missing builder on a
// tick. (fab-dev/rules checks the real rules on the same events.)
type lostFactory struct {
	e     *fakeGQL
	st    *Store
	phase string // where a new workstream starts: gate, build, or done with a reporter

	mu       sync.Mutex
	launched []string // <finder>@<head>
	builders []string
	folded   []string // <finder or reporter> <state>, once per settlement applied
	steered  []string // <builder>: <text>
}

type lostSeat struct {
	Handle  string `json:"handle"`
	Waiting bool   `json:"waiting"`
	State   string `json:"state,omitempty"`
}

type lostWork struct {
	Run    string     `json:"run"`
	Again  bool       `json:"again"`
	Agents []lostSeat `json:"agents"`
}

func (*lostFactory) Machine(context.Context, string) (Machine, error) { return demoMachine, nil }

func (f *lostFactory) Step(ctx context.Context, ws string, state State, event json.RawMessage) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var s map[string]any
	var ev struct {
		Kind, Handle, State, Error, Answer, Text string
		WaitingOn                                []string
	}
	var typed struct {
		GateWork  *lostWork
		WaitingOn []string
	}
	if err := errors.Join(json.Unmarshal(state, &s), json.Unmarshal(event, &ev), json.Unmarshal(state, &typed)); err != nil {
		return nil, err
	}
	w := s["workstream"].(map[string]any)
	work, parked := typed.GateWork, typed.WaitingOn
	res := StepResult{}
	move := func(to, reason string) {
		res.Transitions = append(res.Transitions, Transition{From: w["phase"].(string), To: to, Reason: reason})
		w["phase"] = to
	}
	ask := func(kind, text string, options ...string) {
		id := fmt.Sprintf("Q-%d", len(f.folded)+len(f.launched)+1)
		s["questions"] = []any{map[string]any{"id": id, "kind": kind, "text": text}}
		res.Questions = []QuestionSpec{{ID: id, Kind: kind, Text: text, Options: options}}
	}
	spawn := func() {
		h := fmt.Sprintf("B%d", len(f.builders)+1)
		f.builders = append(f.builders, h)
		s["agents"] = []any{map[string]any{"handle": h, "role": "builder"}}
	}
	switch phase := w["phase"].(string); {
	case ev.Kind == "created" && f.phase == "done":
		move("build", "")
		move("done", "")
		s["report"] = map[string]any{"handle": "R1", "status": "writing"}
		res.Agents = []StepAgent{{Handle: "R1", Role: "report"}}
		res.Waits = []Wait{{Agent: "R1"}}
	case ev.Kind == "created":
		move(f.phase, "")
		if f.phase == "gate" {
			s["head"] = "h1"
			res.Again = true
		} else {
			spawn()
		}
	case phase == "done" && ev.Kind == "agent-settled":
		f.folded = append(f.folded, ev.Handle+" "+ev.State)
		s["report"] = map[string]any{"status": "failed"}
	case ev.Kind == "dispatch-lost":
		move("failed", ev.Error)
		ask("dispatch-lost", ev.Error, "Retry", "Abandon")
		work = nil
	case phase == "failed" && ev.Kind == "answered" && ev.Answer == "Retry":
		move("gate", "")
		s["questions"] = []any{}
		res.Again = true
	case phase == "gate" && work == nil && ev.Kind == "tick" && len(s["questions"].([]any)) == 0:
		work = &lostWork{Run: fmt.Sprintf("run%d", len(f.launched)/2+1)}
		if _, err := f.st.db.ExecContext(ctx, `INSERT INTO reviews(ws,nonce,run,grants,journal) VALUES(?,?,?,'{}','{}')`, ws, work.Run, work.Run); err != nil {
			return nil, err
		}
		for range 2 {
			h := fmt.Sprintf("F%d", len(f.launched)+1)
			f.launched = append(f.launched, h+"@"+s["head"].(string))
			work.Agents = append(work.Agents, lostSeat{Handle: h, Waiting: true})
			res.Agents = append(res.Agents, StepAgent{Handle: h, Name: h, Role: "gate"})
		}
	case phase == "gate" && work != nil && ev.Kind == "agent-settled":
		for i, a := range work.Agents {
			if a.Waiting && a.Handle == ev.Handle {
				work.Agents[i].Waiting, work.Agents[i].State = false, ev.State
				f.folded = append(f.folded, a.Handle+" "+ev.State)
			}
		}
		res.Again = !slices.ContainsFunc(work.Agents, func(a lostSeat) bool { return a.Waiting })
		work.Again = res.Again
	case phase == "gate" && work != nil && work.Again:
		var done []string
		for _, a := range work.Agents {
			if a.State == "IDLE" {
				done = append(done, a.Handle)
			}
		}
		if work = nil; len(done) == 0 {
			move("failed", "No finder completed the review.")
			ask("failed", "No finder completed the review.", "Retry", "Abandon")
		} else {
			s["kept"] = done
			ask("gate-incomplete", "A finder did not answer.", "Rerun the gate", "Abandon")
		}
	case phase == "build" && ev.Kind == "agent-settled" && len(ev.WaitingOn) > 0:
		parked = ev.WaitingOn
	case phase == "build" && (len(parked) == 0 || ev.Kind == "steer"):
		// Any other step in Build looks at its builder.
		parked = nil
		b := State(state).Agents()[0].Handle
		f.e.mu.Lock()
		gone := f.e.lost[b]
		f.e.mu.Unlock()
		if gone {
			spawn()
		}
		if ev.Kind == "steer" {
			f.steered = append(f.steered, fmt.Sprintf("B%d: %s", len(f.builders), ev.Text))
		}
	}
	if work != nil {
		for _, a := range work.Agents {
			if a.Waiting {
				res.Waits = append(res.Waits, Wait{Agent: a.Handle})
			}
		}
	}
	s["gateWork"], s["waitingOn"] = work, nonNil(parked)
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if res.State = raw; w["phase"] == "build" && len(parked) == 0 {
		res.Waits = []Wait{{Agent: res.State.Agents()[0].Handle}}
	}
	return json.Marshal(res)
}

func (f *lostFactory) saw(list *[]string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(*list)
}

// lostRun is a workstream in a real holder, whose agents run until told
// otherwise.
type lostRun struct {
	*Runner
	t        *testing.T
	e        *fakeGQL
	f        *lostFactory
	ctx      context.Context
	stateDir string
	ws       string
}

func newLostRun(t *testing.T, phase string) *lostRun {
	t.Helper()
	x := &lostRun{t: t, ctx: t.Context(), stateDir: t.TempDir()}
	x.f = &lostFactory{phase: phase, st: openTestStore(t)}
	x.e = newFakeGQL(t, x.f)
	x.f.e = x.e
	x.restart()
	w, err := x.Create(x.ctx, Workstream{Title: "lost"})
	if err != nil {
		t.Fatal(err)
	}
	x.ws = w.ID
	x.drain()
	return x
}

// restart has a new fab take over the ledger and the holders. It steps only
// when told to (drain): the test settles its agents.
func (x *lostRun) restart() {
	x.t.Helper()
	h := testHolder(x.t, x.e, x.stateDir)
	if _, err := h.Reattach(x.ctx); err != nil {
		x.t.Fatal(err)
	}
	x.Runner = holderRunner(x.t, x.e, x.f.st, h, x.t.TempDir())
}

// drain steps what is pending, retrying as the worker does.
func (x *lostRun) drain() {
	x.t.Helper()
	var err error
	for range 5 {
		if err = x.Drain(x.ctx, x.ws); err == nil {
			return
		}
	}
	x.t.Fatalf("still can't step: %v", err)
}

func (x *lostRun) tick() {
	x.t.Helper()
	if _, err := x.Tick(x.ctx, x.ws); err != nil {
		x.t.Fatal(err)
	}
	x.drain()
}

func (x *lostRun) settle(handle, state string) Event {
	x.t.Helper()
	msg := ""
	if state == "LOST" {
		x.e.lose(handle)
		msg = fakeClosedError
	}
	attempt, err := x.Store.currentAttempt(x.ctx, x.ws)
	if err != nil {
		x.t.Fatal(err)
	}
	ev, waited, err := x.Store.agentSettled(x.ctx, handle, state, msg, attempt)
	if err != nil || !waited {
		x.t.Fatalf("settle %s: waited %v, %v", handle, waited, err)
	}
	return ev
}

// throwAway refuses ev as fab used to on a closed session.
func (x *lostRun) throwAway(ev Event) {
	x.t.Helper()
	if err := x.Store.FailStep(x.ctx, ev, nil, "step failed: "+fakeClosedError); err != nil {
		x.t.Fatal(err)
	}
}

func (x *lostRun) pid() int {
	x.t.Helper()
	info, err := ReadHolderInfo(x.stateDir, x.ws)
	if err != nil {
		x.t.Fatal(err)
	}
	return info.PID
}

func (x *lostRun) refusals() (out []string) {
	x.t.Helper()
	feed, err := x.Store.Feed(x.ctx, x.ws, 0, 1000)
	if err != nil {
		x.t.Fatal(err)
	}
	for _, f := range feed {
		if f.Type == "step.refused" {
			out = append(out, string(f.Data))
		}
	}
	return out
}

func (x *lostRun) replaced(old int) {
	x.t.Helper()
	if now := x.pid(); now == old || holderAlive(old, x.ws) || !holderAlive(now, x.ws) {
		x.t.Errorf("holder %d not replaced (now %d)", old, now)
	}
}

func (x *lostRun) question(kind string) Question {
	x.t.Helper()
	qs, err := x.Store.Questions(x.ctx, x.ws, true)
	if err != nil || len(qs) != 1 || qs[0].Kind != kind {
		x.t.Fatalf("open questions %+v, %v; want one %s", qs, err, kind)
	}
	return qs[0]
}

func (x *lostRun) same(what string, got []string, want ...string) {
	x.t.Helper()
	if !slices.Equal(got, want) {
		x.t.Errorf("%s: %q; want %q", what, got, want)
	}
}

// retries has the owner retry a failed review: two new finders on the same
// head, and no builder.
func (x *lostRun) retries() {
	x.t.Helper()
	q := x.question("failed")
	if !slices.Contains(q.Options, "Retry") {
		x.t.Fatalf("no Retry: %+v", q)
	}
	x.same("finders before Retry", x.f.saw(&x.f.launched), "F1@h1", "F2@h1")
	if _, err := x.Answer(x.ctx, q.ID, "Retry"); err != nil {
		x.t.Fatal(err)
	}
	x.drain()
	x.same("finders after Retry", x.f.saw(&x.f.launched), "F1@h1", "F2@h1", "F3@h1", "F4@h1")
	x.same("builders", x.f.saw(&x.f.builders))
	if p := phaseOf(x.t, x.Runner, x.ws); p != "gate" {
		x.t.Errorf("in %s after Retry", p)
	}
}

// Both finders are lost with their session, watched as fab serve does.
func TestLostReviewers(t *testing.T) {
	f := &lostFactory{phase: "gate", st: openTestStore(t)}
	e := newFakeGQL(t, f)
	f.e = e
	x := &lostRun{t: t, e: e, f: f, stateDir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	x.ctx = ctx
	x.restart()
	block := map[string]chan struct{}{}
	for _, h := range []string{"F1", "F2", "F3", "F4"} {
		block[h] = make(chan struct{})
	}
	x.Agents = &blockingAgents{Agents: &EngineAgents{Sessions: x.Sessions, Store: f.st}, block: block}
	t.Cleanup(func() { cancel(); x.Stop(time.Second) })
	if err := x.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, err := x.Create(ctx, Workstream{Title: "lost"})
	if err != nil {
		t.Fatal(err)
	}
	x.ws = w.ID
	waiting := func(h string) func() bool {
		return func() bool { a, err := f.st.Agent(ctx, h); return err == nil && a.Waiting }
	}
	eventually(t, "waiting on F1", waiting("F1"))
	eventually(t, "waiting on F2", waiting("F2"))
	old := x.pid()

	e.crash()
	e.lose("F1")
	e.lose("F2")
	close(block["F1"])
	close(block["F2"])
	eventually(t, "a question", func() bool { qs, _ := f.st.Questions(ctx, w.ID, true); return len(qs) == 1 })
	x.replaced(old)
	folded := f.saw(&f.folded)
	slices.Sort(folded)
	x.same("settlements", folded, "F1 LOST", "F2 LOST")
	x.same("refused", x.refusals())

	if _, err := x.Answer(ctx, x.question("failed").ID, "Retry"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "waiting on F3", waiting("F3"))
	eventually(t, "waiting on F4", waiting("F4"))
	x.same("finders", f.saw(&f.launched), "F1@h1", "F2@h1", "F3@h1", "F4@h1")
	x.same("builders", f.saw(&f.builders))
}

// One finder had finished: its result counts.
func TestLostReviewerKeepsPeersResult(t *testing.T) {
	x := newLostRun(t, "gate")
	old := x.pid()
	x.settle("F1", "IDLE")
	x.drain()
	x.e.crash()
	x.settle("F2", "LOST")
	x.drain()
	x.replaced(old)
	x.question("gate-incomplete")
	x.same("settlements", x.f.saw(&x.f.folded), "F1 IDLE", "F2 LOST")
	x.same("refused", x.refusals())
	_, state, err := x.Store.Workstream(x.ctx, x.ws)
	if err != nil || !strings.Contains(string(state), `"kept":["F1"]`) {
		t.Errorf("state %s, %v", state, err)
	}
}

// fab stops after recording the losses, before stepping them.
func TestLostReviewersAcrossRestart(t *testing.T) {
	x := newLostRun(t, "gate")
	old := x.pid()
	x.e.crash()
	x.settle("F1", "LOST")
	x.settle("F2", "LOST")
	x.restart()
	x.drain()
	x.replaced(old)
	x.same("settlements", x.f.saw(&x.f.folded), "F1 LOST", "F2 LOST")
	x.same("refused", x.refusals())
	x.retries()
}

// An earlier fab threw both settlements away. A tick puts them back, once,
// whether or not fab restarted since.
func TestStuckReviewRecovers(t *testing.T) {
	for _, restart := range []bool{true, false} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			x := newLostRun(t, "gate")
			old := x.pid()
			x.e.crash()
			x.throwAway(x.settle("F1", "LOST"))
			x.throwAway(x.settle("F2", "LOST"))
			if restart {
				x.restart()
			}
			x.tick()
			x.replaced(old)
			x.same("settlements", x.f.saw(&x.f.folded), "F1 LOST", "F2 LOST")
			if n := len(x.refusals()); n != 2 {
				t.Errorf("%d refusals; want the 2 there were", n)
			}
			x.tick() // nothing left to put back
			x.same("settlements after another tick", x.f.saw(&x.f.folded), "F1 LOST", "F2 LOST")
			x.retries()
		})
	}
}

// A lost builder's settlement can spawn, so it isn't stepped again: the next
// tick starts the replacement, in a session that lives.
func TestLostBuilder(t *testing.T) {
	x := newLostRun(t, "build")
	old := x.pid()
	x.e.crash()
	x.settle("B1", "LOST")
	x.drain()
	if n := len(x.refusals()); n != 1 {
		t.Errorf("%d refusals; want the settlement's", n)
	}
	if holderAlive(old, x.ws) || x.SessionHeld(x.ctx, x.ws) {
		t.Error("the closed session is still held")
	}
	x.same("builders", x.f.saw(&x.f.builders), "B1")
	x.tick()
	x.tick()
	x.replaced(old)
	x.same("builders", x.f.saw(&x.f.builders), "B1", "B2")
	if a, err := x.Store.Agent(x.ctx, "B2"); err != nil || !a.Waiting {
		t.Errorf("B2 not waited on: %+v, %v", a, err)
	}
}

func TestStuckBuildRecovers(t *testing.T) {
	for _, restart := range []bool{true, false} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			x := newLostRun(t, "build")
			old := x.pid()
			x.e.crash()
			x.throwAway(x.settle("B1", "LOST"))
			tick, err := x.Store.AppendEvent(x.ctx, x.ws, map[string]any{"kind": "tick"})
			if err != nil {
				t.Fatal(err)
			}
			x.throwAway(tick)
			if restart {
				x.restart()
			}
			x.tick()
			x.replaced(old)
			x.same("builders", x.f.saw(&x.f.builders), "B1", "B2")
			x.tick()
			x.same("builders after another tick", x.f.saw(&x.f.builders), "B1", "B2")
		})
	}
}

// A steer that finds the session closed reaches the replacement builder.
func TestSteerAfterLostSession(t *testing.T) {
	for _, settled := range []bool{true, false} {
		t.Run(fmt.Sprintf("settled=%v", settled), func(t *testing.T) {
			x := newLostRun(t, "build")
			old := x.pid()
			x.e.crash()
			x.e.lose("B1")
			// Images are checked with the session before the steer is queued.
			if err := x.Factory.(*EngineFactory).checkSteerSupport(x.ctx, x.ws); err != nil {
				t.Errorf("a steer with images: %v", err)
			}
			if settled {
				x.settle("B1", "LOST")
			}
			if _, err := x.Steer(x.ctx, x.ws, "go left"); err != nil {
				t.Fatal(err)
			}
			x.drain()
			x.replaced(old)
			x.same("steers", x.f.saw(&x.f.steered), "B2: go left")
			if !settled {
				x.same("refused", x.refusals())
			}
			x.tick()
			x.same("builders", x.f.saw(&x.f.builders), "B1", "B2")
		})
	}
}

// A build parked on a question gets no ticks: only the answer can move it.
func TestAnswerAfterLostSession(t *testing.T) {
	x := newLostRun(t, "build")
	yes := true
	id := x.ws + "/side"
	if _, err := x.PutNote(x.ctx, NoteInput{ID: id, Kind: "QUESTION", Text: "Which side?", Blocking: &yes}); err != nil {
		t.Fatal(err)
	}
	x.settle("B1", "IDLE")
	x.drain()
	if w, _, err := x.Store.Workstream(x.ctx, x.ws); err != nil || len(w.WaitingOn) != 1 {
		t.Fatalf("not parked: %+v, %v", w, err)
	}
	old := x.pid()
	x.e.crash()
	x.e.lose("B1")
	if _, _, err := x.AnswerNote(x.ctx, id, "Left"); err != nil {
		t.Fatal(err)
	}
	x.drain()
	x.replaced(old)
	x.same("refused", x.refusals())
	got := x.f.saw(&x.f.steered)
	if len(got) != 1 || !strings.HasPrefix(got[0], "B2: ") || !strings.Contains(got[0], "Answer: Left") {
		t.Errorf("steers: %q; want the answer, to B2", got)
	}
	if w, _, err := x.Store.Workstream(x.ctx, x.ws); err != nil || len(w.WaitingOn) != 0 || w.Error != "" {
		t.Errorf("still parked: %+v, %v", w, err)
	}
}

// The session dies under a steer that ran: it isn't given twice, and the
// refusal says so.
func TestSteerInFlightNotRepeated(t *testing.T) {
	x := newLostRun(t, "build")
	x.e.mu.Lock()
	x.e.dieAfter = func(event string) bool { return strings.Contains(event, `"kind":"steer"`) }
	x.e.mu.Unlock()
	if _, err := x.Steer(x.ctx, x.ws, "go left"); err != nil {
		t.Fatal(err)
	}
	x.drain()
	x.same("steers", x.f.saw(&x.f.steered), "B1: go left")
	if n := len(x.refusals()); n != 1 {
		t.Errorf("%d refusals; want 1", n)
	}
}

// A finished workstream gets no ticks either: its lost reporter's settlement
// is all that can end the wait for a report.
func TestLostReporter(t *testing.T) {
	x := newLostRun(t, "done")
	x.e.crash()
	x.settle("R1", "LOST")
	x.drain()
	x.same("settlements", x.f.saw(&x.f.folded), "R1 LOST")
	x.same("refused", x.refusals())
}

// The factory's own error is refused once, in a session that is kept, and no
// tick brings the event back.
func TestFactoryErrorRefusedOnce(t *testing.T) {
	x := newLostRun(t, "gate")
	old := x.pid()
	fail := func(msg string) { x.e.mu.Lock(); x.e.failStep = msg; x.e.mu.Unlock() }
	fail("agent said: " + fakeClosedError)
	x.settle("F1", "LOST")
	x.drain()
	// Even one worded like a closed session: this one answers.
	fail(fakeClosedError)
	x.settle("F2", "LOST")
	x.drain()
	fail("")
	if n := len(x.refusals()); n != 2 {
		t.Errorf("%d refusals; want 2", n)
	}
	if now := x.pid(); now != old || !holderAlive(old, x.ws) {
		t.Errorf("holder %d replaced by %d", old, now)
	}
}

func TestFactoryErrorNotRequeued(t *testing.T) {
	x := newLostRun(t, "gate")
	x.e.mu.Lock()
	x.e.failStep = "no such field"
	x.e.mu.Unlock()
	x.settle("F1", "LOST")
	x.drain()
	x.e.mu.Lock()
	x.e.failStep = ""
	x.e.mu.Unlock()
	x.tick()
	x.same("settlements", x.f.saw(&x.f.folded))
	if n := len(x.refusals()); n != 1 {
		t.Errorf("%d refusals; want 1", n)
	}
}

// The session dies under a step with effects: fab can't know what it did, so
// it asks, in a new session, and doesn't do it again.
func TestLostEffectfulStepAsks(t *testing.T) {
	f := &lostFactory{phase: "gate", st: openTestStore(t)}
	e := newFakeGQL(t, f)
	f.e = e
	x := &lostRun{t: t, e: e, f: f, ctx: t.Context(), stateDir: t.TempDir()}
	x.restart()
	old := 0
	e.dieAfter = func(event string) bool {
		if !strings.Contains(event, `"kind":"tick"`) || old != 0 {
			return false
		}
		old = x.pid()
		return true
	}
	w, err := x.Create(x.ctx, Workstream{ID: "lost", Title: "lost"})
	if err != nil {
		t.Fatal(err)
	}
	x.ws = w.ID
	x.drain()
	x.tick()
	x.question("dispatch-lost")
	x.replaced(old)
	x.same("finders", f.saw(&f.launched), "F1@h1", "F2@h1")
	var pinned int
	if err := f.st.db.QueryRow(`SELECT count(*) FROM dispatches`).Scan(&pinned); err != nil || pinned != 0 {
		t.Errorf("%d dispatches left, %v", pinned, err)
	}
}

// A session slow to answer may hold live agents: reattaching keeps it.
func TestReattachKeepsSlowSession(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	stateDir := t.TempDir()
	if _, err := testHolder(t, e, stateDir).Session(t.Context(), "ws1"); err != nil {
		t.Fatal(err)
	}
	before, err := ReadHolderInfo(stateDir, "ws1")
	if err != nil {
		t.Fatal(err)
	}
	hang := func(v bool) { e.mu.Lock(); e.hangVersion = v; e.mu.Unlock() }
	hang(true)
	h := testHolder(t, e, stateDir)
	h.ProbeTimeout = 50 * time.Millisecond
	if adopted, err := h.Reattach(t.Context()); err != nil || len(adopted) != 1 {
		t.Errorf("reattached %v, %v", adopted, err)
	}
	hang(false)
	c, info, held := h.HeldSession("ws1")
	if !held || info.PID != before.PID || !holderAlive(before.PID, "ws1") {
		t.Fatalf("held %v: %+v; want pid %d", held, info, before.PID)
	}
	if err := c.Query(t.Context(), `{ version }`, nil, nil); err != nil {
		t.Error(err)
	}
}

func TestSessionClosed(t *testing.T) {
	closed := GraphQLErrors{{Message: fakeClosedError}}
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"closed", closed, true},
		{"wrapped by fab", fmt.Errorf("factory.machine: %w", closed), true},
		{"raised by a step", GraphQLErrors{{Message: fakeClosedError, Path: []any{"factory", "step"}}}, false},
		{"quoted by an error", GraphQLErrors{{Message: "wait F1: " + fakeClosedError}}, false},
		{"among others", append(slices.Clone(closed), closed...), false},
		{"not GraphQL", errors.New(fakeClosedError), false},
		{"timeout", context.DeadlineExceeded, false},
		{"none", nil, false},
	} {
		if got := sessionClosed(c.err); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
