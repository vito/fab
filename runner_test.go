package fab

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestRunner(t *testing.T, e *fakeGQL) (*Runner, context.Context) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r := &Runner{
		Store:        openTestStore(t),
		Factory:      &EngineFactory{Sessions: e},
		Agents:       &EngineAgents{Sessions: e},
		Sessions:     e,
		ReportsDir:   t.TempDir(),
		RetryDelay:   10 * time.Millisecond,
		PollInterval: -1,
	}
	return r, ctx
}

// eventually polls cond until it holds or 5s pass.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func phaseOf(t *testing.T, r *Runner, ws string) string {
	t.Helper()
	w, _, err := r.Store.Workstream(context.Background(), ws)
	if err != nil {
		t.Fatal(err)
	}
	return w.Phase
}

// The whole loop over fake GraphQL: step runs in the workstream's session,
// waits run in the control session, settles become events, answers move it
// on, and the session is released when it ends.
func TestLoopEndToEnd(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, err := r.Create(ctx, Workstream{Title: "Fix the flaky test", Brief: "it flakes", Repo: "vito/fab", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if w.ID != "fix-the-flaky-test" {
		t.Fatalf("id = %q", w.ID)
	}
	eventually(t, "deliver", func() bool { return phaseOf(t, r, w.ID) == "deliver" })

	if n := e.callsTo(w.ID, "step("); n != 3 {
		t.Errorf("%d steps in the workstream's session, want 3 (created, 2 settles)", n)
	}
	if n := e.callsTo("control", "wait"); n != 2 {
		t.Errorf("%d waits in the control session, want 2", n)
	}
	if n := e.callsTo(w.ID, "wait"); n != 0 {
		t.Errorf("waits ran in the workstream's session")
	}
	agents, _ := r.Store.Agents(ctx, w.ID)
	if len(agents) != 2 || agents[0].Role != "builder" || agents[1].Role != "gate" {
		t.Fatalf("agents = %+v", agents)
	}
	for _, a := range agents {
		if a.Waiting || a.State != "IDLE" {
			t.Errorf("agent %s: waiting=%v state=%q", a.Handle, a.Waiting, a.State)
		}
	}
	qs, _ := r.Store.Questions(ctx, w.ID, true)
	if len(qs) != 1 || qs[0].Key != "ready" || qs[0].ID != "Q-1" {
		t.Fatalf("questions = %+v", qs)
	}

	if _, err := r.Answer(ctx, qs[0].ID, "Mark ready"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "done", func() bool { return phaseOf(t, r, w.ID) == "done" })
	if _, err := r.Answer(ctx, qs[0].ID, "again"); !errors.Is(err, ErrAnswered) {
		t.Errorf("second answer: %v", err)
	}

	// The answered event carries the module's key, not the runner's ID.
	var last map[string]any
	for _, c := range e.calls {
		if strings.Contains(c.Query, "step(") {
			json.Unmarshal([]byte(c.Vars["event"].(string)), &last)
		}
	}
	if last["kind"] != "answered" || last["question"] != "ready" || last["answer"] != "Mark ready" {
		t.Errorf("last event = %v", last)
	}

	reports, _ := r.Store.Reports(ctx, w.ID)
	if len(reports) != 3 {
		t.Fatalf("reports = %+v", reports)
	}
	for _, rep := range reports {
		if _, err := os.Stat(filepath.Join(r.ReportsDir, w.ID, rep.Name)); err != nil {
			t.Error(err)
		}
	}
	eventually(t, "release", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return len(e.released) == 1 && e.released[0] == w.ID
	})
	if pending, _ := r.Store.PendingEvents(ctx, w.ID); len(pending) != 0 {
		t.Errorf("pending events left: %+v", pending)
	}
}

// badFactory returns whatever step its func makes.
type badFactory struct {
	step func(state State) StepResult
}

func (badFactory) Machine(context.Context, string) (Machine, error) { return demoMachine, nil }
func (f badFactory) Step(_ context.Context, _ string, state State, _ json.RawMessage) (json.RawMessage, error) {
	return json.Marshal(f.step(state))
}

func withPhase(t *testing.T, s State, phase string) State {
	var m map[string]any
	json.Unmarshal(s, &m)
	m["workstream"].(map[string]any)["phase"] = phase
	raw, _ := json.Marshal(m)
	return raw
}

func TestLoopRefusesBadSteps(t *testing.T) {
	for _, tc := range []struct {
		name string
		step func(t *testing.T, s State) StepResult
		want string
	}{
		{"edge not in machine", func(t *testing.T, s State) StepResult {
			return StepResult{State: withPhase(t, s, "done"), Transitions: []Transition{{From: "intake", To: "done"}}}
		}, "not in the machine"},
		{"phase without transition", func(t *testing.T, s State) StepResult {
			return StepResult{State: withPhase(t, s, "build")}
		}, "transitions end in"},
		{"wrong from", func(t *testing.T, s State) StepResult {
			return StepResult{State: withPhase(t, s, "gate"), Transitions: []Transition{{From: "build", To: "gate"}}}
		}, "starts from build"},
		{"no state", func(t *testing.T, s State) StepResult { return StepResult{} }, "no state"},
		{"report escapes", func(t *testing.T, s State) StepResult {
			return StepResult{State: s, Reports: []ReportSpec{{Name: "../x.html"}}}
		}, "plain file name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFakeGQL(t, badFactory{step: func(s State) StepResult { return tc.step(t, s) }})
			r, ctx := newTestRunner(t, e)
			w, _, err := r.Store.CreateWorkstream(ctx, Workstream{Title: "x"})
			if err != nil {
				t.Fatal(err)
			}
			if err := r.Drain(ctx, w.ID); err != nil {
				t.Fatal(err)
			}
			got, _, _ := r.Store.Workstream(ctx, w.ID)
			if got.Phase != "intake" || !strings.Contains(got.Error, tc.want) {
				t.Errorf("phase %q, error %q; want intake and %q", got.Phase, got.Error, tc.want)
			}
			if pending, _ := r.Store.PendingEvents(ctx, w.ID); len(pending) != 0 {
				t.Errorf("refused event still pending")
			}
		})
	}
}

func TestLoopStepError(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	e.failStep = "factory: boom"
	r, ctx := newTestRunner(t, e)
	w, _, _ := r.Store.CreateWorkstream(ctx, Workstream{Title: "x"})
	if err := r.Drain(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	got, _, _ := r.Store.Workstream(ctx, w.ID)
	if got.Phase != "intake" || !strings.Contains(got.Error, "boom") {
		t.Errorf("phase %q error %q", got.Phase, got.Error)
	}
}

// When the engine can't be reached, the event stays pending for a retry.
func TestLoopRetriesUnreachable(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	w, _, _ := r.Store.CreateWorkstream(ctx, Workstream{Title: "x"})
	e.srv.Close()
	if err := r.Drain(ctx, w.ID); err == nil {
		t.Fatal("drain succeeded against a closed engine")
	}
	if pending, _ := r.Store.PendingEvents(ctx, w.ID); len(pending) != 1 {
		t.Errorf("pending = %d, want 1", len(pending))
	}
}

// An agent whose session ended settles as LOST.
func TestWaitLostAgent(t *testing.T) {
	e := newFakeGQL(t, badFactory{step: func(s State) StepResult {
		var m map[string]any
		json.Unmarshal(s, &m)
		if len(m["agents"].([]any)) > 0 {
			return StepResult{State: s} // settled: nothing more to wait on
		}
		m["agents"] = []map[string]string{{"handle": "bogus-gone", "role": "builder"}}
		raw, _ := json.Marshal(m)
		return StepResult{State: raw, Waits: []Wait{{Agent: "bogus-gone"}}}
	}})
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x"})
	eventually(t, "lost", func() bool {
		a, err := r.Store.Agent(ctx, "bogus-gone")
		return err == nil && a.State == "LOST" && !a.Waiting
	})
	evs, _ := r.Store.RecentFeed(ctx, w.ID, 100)
	found := false
	for _, f := range evs {
		if f.Type == "event" && strings.Contains(string(f.Data), `"agent-settled"`) && strings.Contains(string(f.Data), "LOST") {
			found = true
		}
	}
	if !found {
		t.Error("no agent-settled LOST event")
	}
}

func TestParseMachine(t *testing.T) {
	for _, raw := range []string{
		`{"phases":["intake","build"],"transitions":[{"from":"intake","to":"build"}]}`,
		`{"transitions":{"intake":["build"]}}`,
		`{"intake":["build"]}`,
		`[{"from":"intake","to":"build"}]`,
	} {
		m, err := ParseMachine([]byte(raw))
		if err != nil {
			t.Errorf("%s: %v", raw, err)
			continue
		}
		if !m.Allows("intake", "build") || m.Allows("build", "intake") {
			t.Errorf("%s: %+v", raw, m)
		}
	}
	if _, err := ParseMachine([]byte(`"nope"`)); err == nil {
		t.Error("string machine parsed")
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Fix the Flaky test!":   "fix-the-flaky-test",
		"  ":                    "ws",
		"engine: agent dir 2.0": "engine-agent-dir-2-0",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProbeFake(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	rep, err := Probe(context.Background(), e.client("a"), e.client("b"))
	if err != nil {
		t.Fatalf("%v\n%s", err, rep)
	}
	if e.callsTo("a", "spawn(") != 2 || e.callsTo("b", "pause") != 1 || e.callsTo("b", "send(") != 1 {
		t.Errorf("calls: %+v", e.calls)
	}
}
