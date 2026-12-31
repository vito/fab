package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestRunner(t *testing.T, e *fakeGQL) (*Runner, context.Context) {
	t.Helper()
	r := &Runner{
		Store:        openTestStore(t),
		Factory:      &EngineFactory{Sessions: e},
		Agents:       &EngineAgents{Sessions: e},
		Sessions:     e,
		ReportsDir:   t.TempDir(),
		RetryDelay:   10 * time.Millisecond,
		PollInterval: -1,
	}
	// Cleanups run in reverse order. Stop in-flight steps before closing
	// the store or removing the directories they can still write to.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		r.Stop(time.Second)
	})
	return r, ctx
}

// merge waits for ws to deliver its pull request, then ticks: the demo's
// owner (MergeAfter 0) has merged it by then, so it is done.
func merge(t *testing.T, r *Runner, ws string) {
	t.Helper()
	ctx := context.Background()
	eventually(t, ws+" delivering, its pull request open", func() bool {
		_, st, _ := r.Store.Workstream(ctx, ws)
		return phaseOf(t, r, ws) == "deliver" && strings.Contains(string(st), `"state":"OPEN"`)
	})
	if _, err := r.Tick(ctx, ws); err != nil {
		t.Fatal(err)
	}
	eventually(t, ws+" done", func() bool { return phaseOf(t, r, ws) == "done" })
}

// eventually polls cond until it holds or 5s pass.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	eventuallyWithin(t, 5*time.Second, what, cond)
}

// eventuallyWithin is eventually with its own deadline, for waits on a real
// engine, which a loaded CI runner can slow well past eventually's.
func eventuallyWithin(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitReleased waits until ws is in phase with nothing left to step and its
// session's release finished: conversations kept, the session's end
// recorded. The engine having released it (e.released) comes before that,
// and a count of releases can pass between two looks.
func waitReleased(t *testing.T, r *Runner, ws, phase string) {
	t.Helper()
	eventually(t, ws+" in "+phase+", its session released", func() bool {
		if phaseOf(t, r, ws) != phase {
			return false
		}
		if evs, err := r.Store.PendingEvents(context.Background(), ws); err != nil || len(evs) > 0 {
			return false
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.released[ws]
	})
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
	var qs []Question
	eventually(t, "a question", func() bool {
		qs, _ = r.Store.Questions(ctx, w.ID, true)
		return len(qs) == 1
	})
	if p := phaseOf(t, r, w.ID); p != "gate" {
		t.Fatalf("phase %q", p)
	}
	// created, the builder's settle (again → tick), the tick that starts
	// the gate, the gate's settle.
	if n := e.callsTo(w.ID, "step("); n != 4 {
		t.Errorf("%d steps in the workstream's session, want 4", n)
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
	if qs[0].Key != "Q-1" || qs[0].ID != w.ID+":Q-1" || qs[0].Kind != "gate-incomplete" {
		t.Fatalf("questions = %+v", qs)
	}

	if _, err := r.Answer(ctx, qs[0].ID, "A"); err != nil {
		t.Fatal(err)
	}
	// Delivered is not done: it waits on the owner's merge.
	merge(t, r, w.ID)
	if _, err := r.Answer(ctx, qs[0].ID, "again"); !errors.Is(err, ErrAnswered) {
		t.Errorf("second answer: %v", err)
	}

	// The answered event carries the module's key; deliver (again) ran its
	// own tick after it.
	var kinds []string
	var answered map[string]any
	e.mu.Lock()
	for _, c := range e.calls {
		if strings.Contains(c.Query, "step(") {
			var ev map[string]any
			json.Unmarshal([]byte(c.Vars["event"].(string)), &ev)
			kinds = append(kinds, ev["kind"].(string))
			if ev["kind"] == "answered" {
				answered = ev
			}
		}
	}
	e.mu.Unlock()
	if got := strings.Join(kinds, " "); got != "created agent-settled tick agent-settled answered agent-settled tick tick" {
		t.Errorf("events stepped: %s", got)
	}
	if answered["question"] != "Q-1" || answered["answer"] != "A" {
		t.Errorf("answered event = %v", answered)
	}

	// One report: the final one, when the pull request opened.
	reports, _ := r.Store.Reports(ctx, w.ID)
	if len(reports) != 1 || reports[0].Name != "report.html" {
		t.Fatalf("reports = %+v", reports)
	}
	for _, rep := range reports {
		if !rep.Final || rep.Result == nil || rep.Previous {
			t.Error(rep)
		}
	}
	if pending, _ := r.Store.PendingEvents(ctx, w.ID); len(pending) != 0 {
		t.Errorf("pending events left: %+v", pending)
	}
}

// The demo as `fab serve --demo` runs it, with a brief asking for a stack:
// two pull requests, the upper based on the lower's branch, linked; a
// reporter agent waited on, whose settle keeps report.html; done when both
// merged.
func TestDemoStackAndReport(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{Reporter: true})
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "Split it", Brief: "Deliver it as a stack of PRs.", Repo: "vito/fab", Base: "main"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	r.Answer(ctx, w.ID+":Q-1", "A") // rerun to get the stack findings
	var st struct {
		PRs []struct {
			Branch, Base, State string
			Layer               int
			Number              *int
		} `json:"prs"`
		Stack string `json:"stack"`
	}
	eventually(t, "the final report", func() bool {
		reports, _ := r.Store.Reports(ctx, w.ID)
		return len(reports) == 1 && reports[0].Name == "report.html"
	})
	_, raw, _ := r.Store.Workstream(ctx, w.ID)
	json.Unmarshal(raw, &st)
	if len(st.PRs) != 2 || st.PRs[0].Base != "main" || st.PRs[1].Base != st.PRs[0].Branch || st.PRs[1].Layer != 2 ||
		st.PRs[0].Number == nil || st.PRs[1].Number == nil || st.Stack != "linked" {
		t.Fatalf("state %s", raw)
	}
	agents, _ := r.Store.Agents(ctx, w.ID)
	if a := agents[len(agents)-1]; a.Role != "report" {
		t.Errorf("last agent %+v, want the reporter", a)
	}
	rep, err := r.Store.finalReport(ctx, w.ID, "")
	if err != nil || rep == nil {
		t.Fatal(err)
	}
	html, err := r.Store.blobs.bucket.ReadAll(ctx, rep.Result.Files[0].SHA256)
	if err != nil || !strings.Contains(string(html), "Split it") || !strings.Contains(string(html), "Simulated delivery") {
		t.Errorf("report.html: %v %.200s", err, html)
	}
	previews := strings.Split(string(html), "Draft footer")
	if len(previews) != 3 || !strings.Contains(previews[1], "core.go:12") || strings.Contains(previews[1], "view.elm") ||
		strings.Contains(previews[1], "README.md") || strings.Contains(previews[2], "core.go") || !strings.Contains(previews[2], "view.elm:30") ||
		!strings.Contains(previews[2], "#### Unattributed findings\n\n- **R2-F3 · NIT** · `README.md:8`") || strings.Contains(string(html), "NIT #") {
		t.Errorf("unexpected demo stack footers: %s", html)
	}
	r.Tick(ctx, w.ID)
	eventually(t, "done", func() bool { return phaseOf(t, r, w.ID) == "done" })
}

// The live run's shape, through the demo factory: delivery fails (no token),
// a steer respawns the builder for round 2, the gate runs again, delivery
// fails again. A failed workstream asking to retry keeps its session (a
// retry wants its builder); abandoning it releases the session, keeping
// the agents' conversations and marking them RELEASED.
func TestFailedKeepsSessionUntilAbandoned(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{NoToken: true})
	r, ctx := newTestRunner(t, e)
	r.Forges = []Forge{&fakeGitHub{}}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "live 1", Repo: "vito/fab", Base: "main"})
	failedWith := func(key string) func() bool {
		return func() bool {
			qs, _ := r.Store.Questions(ctx, w.ID, true)
			return phaseOf(t, r, w.ID) == "failed" && len(qs) == 1 && qs[0].Key == key && qs[0].Kind == "failed"
		}
	}
	eventually(t, "failed on delivery", failedWith("Q-1"))
	if _, err := r.Steer(ctx, w.ID, "the token is set now"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "failed again after round 2", failedWith("Q-2"))
	if n, m := e.count(&e.released, w.ID), e.count(&e.opened, w.ID); n != 0 || m != 1 {
		t.Errorf("released %d, opened %d times while failed asking to retry; want 0 and 1", n, m)
	}

	qs, _ := r.Store.Questions(ctx, w.ID, false)
	if len(qs) != 2 || qs[0].ClosedAt == nil {
		t.Errorf("Q-1 should be closed by the steer's transition: %+v", qs)
	}
	var names []string
	reports, _ := r.Store.Reports(ctx, w.ID)
	for _, rep := range reports {
		names = append(names, rep.Name)
	}
	if got := strings.Join(names, " "); got != "" { // nothing delivered, so no final report
		t.Errorf("reports: %s", got)
	}
	agents, _ := r.Store.Agents(ctx, w.ID)
	builders := 0
	for _, a := range agents {
		if a.Role == "builder" {
			builders++
		}
	}
	if builders != 2 {
		t.Errorf("%d builders, want 2 (respawned by the steer)", builders)
	}
	// Failed and asking: its TASK note is still open work.
	if n, _, _ := r.Store.Note(ctx, w.ID); n.Status != "OPEN" {
		t.Errorf("TASK of a workstream that failed asking: %s", n.Status)
	}
	feed, _ := r.Store.Feed(ctx, w.ID, 0, 1000)
	sends, notes := 0, 0
	for _, f := range feed {
		switch f.Type {
		case "agent.sent":
			sends++
		case "note":
			notes++
		}
	}
	if sends < 2 || notes < 4 {
		t.Errorf("%d sends, %d notes logged", sends, notes)
	}

	// Abandon, with a note after the option (as the web sends a clicked
	// option and what you wrote): terminal, released.
	current, state, _ := r.Store.Workstream(ctx, w.ID)
	p, err := r.planAbandon(ctx, current, State(state))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.abandon(ctx, w.ID, abandonOptions{DeleteOptions: DeleteOptions{Token: p.Token}, Question: "Q-2", Answer: "Abandon\n\nnot worth it"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "abandoned and released", func() bool {
		qs, _ := r.Store.Questions(ctx, w.ID, true)
		return len(qs) == 0 && e.count(&e.released, w.ID) == 1
	})
	agents, _ = r.Store.Agents(ctx, w.ID)
	for _, a := range agents {
		conv, _, err := r.Store.StoredConversation(ctx, a.Handle)
		if a.State != "RELEASED" || err != nil || conv == nil || len(conv.Messages) == 0 {
			t.Errorf("agent %s: state %q, stored conversation %v (%v)", a.Handle, a.State, conv, err)
		}
	}
	// Abandoned: its TASK is dropped, so nothing waits on it for good.
	if n, _, _ := r.Store.Note(ctx, w.ID); n.Status != "DROPPED" {
		t.Errorf("TASK of an abandoned workstream: %s", n.Status)
	}
}

// A `created` step that errors leaves the workstream in intake; a tick
// retries the spawn and gets it going.
func TestStuckIntakeRecoversOnTick(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	e.failStep = "factory: cannot load module"
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "the created step refused", func() bool {
		got, _, _ := r.Store.Workstream(ctx, w.ID)
		return got.Phase == "intake" && strings.Contains(got.Error, "cannot load module")
	})
	e.mu.Lock()
	e.failStep = ""
	e.mu.Unlock()
	if _, err := r.Tick(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "building", func() bool { return phaseOf(t, r, w.ID) != "intake" })
	if got, _, _ := r.Store.Workstream(ctx, w.ID); got.Error != "" {
		t.Errorf("error not cleared: %q", got.Error)
	}
}

// Done: released, with the agents' conversations kept and served when the
// live read fails; preflight of a done workstream doesn't leave a session
// held.
func TestReleaseKeepsTranscriptsAndPreflightReleases(t *testing.T) {
	srv, r, e := apiServerWith(t)
	ctx := t.Context()
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	if _, err := r.Answer(ctx, w.ID+":Q-1", "B"); err != nil {
		t.Fatal(err)
	}
	merge(t, r, w.ID)
	// Released (in deliver waiting on the merge, and after the merge).
	waitReleased(t, r, w.ID, "done")
	before := e.count(&e.released, w.ID)
	agents, _ := r.Store.Agents(ctx, w.ID)
	if len(agents) == 0 || agents[0].State != "RELEASED" {
		t.Fatalf("agents %+v", agents)
	}

	// The engine can no longer read it: the stored copy is served.
	e.mu.Lock()
	e.noMessages = true
	e.mu.Unlock()
	var got struct {
		Messages      []AgentMessage
		LastReply     string
		StoredAt      *time.Time
		MessagesError string
	}
	call(t, srv, "GET", "/v1/agents/"+agents[0].Handle, nil, 200, &got)
	if len(got.Messages) != 2 || got.LastReply != "pushed" || got.StoredAt == nil || got.MessagesError != "" {
		t.Errorf("stored transcript: %+v", got)
	}

	call(t, srv, "GET", "/v1/workstreams/"+w.ID+"/preflight", nil, 200, nil)
	eventually(t, "preflight's session released by the worker", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return !e.open[w.ID]
	})
	if n := e.count(&e.released, w.ID); n != before+1 {
		t.Errorf("released %d times, want %d", n, before+1)
	}
}

// A preflight while a step is using the session (a steer reopening a done
// workstream) must not release it under the step.
func TestPreflightDoesNotReleaseUnderAStep(t *testing.T) {
	srv, r, e := apiServerWith(t)
	ctx := t.Context()
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	r.Answer(ctx, w.ID+":Q-1", "B")
	merge(t, r, w.ID)
	waitReleased(t, r, w.ID, "done")
	before := e.count(&e.released, w.ID)

	gate := make(chan struct{})
	e.mu.Lock()
	e.holdSteer = gate
	e.mu.Unlock()
	if _, err := r.Steer(ctx, w.ID, "one more thing"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the steer's step holding the reopened session", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.open[w.ID] && e.held
	})
	call(t, srv, "GET", "/v1/workstreams/"+w.ID+"/preflight", nil, 200, nil)
	time.Sleep(100 * time.Millisecond)
	if n := e.count(&e.released, w.ID); n != before {
		t.Errorf("released %d times during the step, want %d (the earlier releases)", n, before)
	}
	close(gate)
	eventually(t, "the steer stepped", func() bool {
		agents, _ := r.Store.Agents(ctx, w.ID)
		return len(agents) > 2
	})
}

// latePreflight opens its session only once open says so.
type latePreflight struct {
	*EngineFactory
	begun chan struct{}
	open  func() bool
}

func (f latePreflight) Preflight(ctx context.Context, ws string, state State) (json.RawMessage, error) {
	close(f.begun)
	for !f.open() && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	return f.EngineFactory.Preflight(ctx, ws, state)
}

// A preflight that begins while a release is under way reopens the session
// after it: that one is released too, not held for good.
func TestPreflightOverlappingRelease(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{MergeAfter: time.Hour})
	r, ctx := newTestRunner(t, e)
	begun := make(chan struct{})
	r.Agents = slowTranscripts{r.Agents, func() bool {
		if w, _, err := r.Store.Workstream(ctx, "x"); err != nil || w.Phase != "deliver" {
			return true
		}
		select {
		case <-begun:
			return true
		default:
			return false
		}
	}}
	r.Factory = latePreflight{r.Factory.(*EngineFactory), begun, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.released["x"]
	}}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(r.Store, r))
	t.Cleanup(srv.Close)
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	r.Answer(ctx, w.ID+":Q-1", "B")
	eventually(t, "delivered", func() bool { return phaseOf(t, r, w.ID) == "deliver" })
	call(t, srv, "GET", "/v1/workstreams/"+w.ID+"/preflight", nil, 200, nil)
	eventually(t, "preflight's session released", func() bool {
		return e.count(&e.released, w.ID) == 2 && !e.Held(w.ID)
	})
}

// With FabPort, step gets factory(fab:) a Host.service tunnel to fab, made
// once per session, so builders' notes tools reach fab.
func TestStepPassesFab(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	r.Factory = &EngineFactory{Sessions: e, FabPort: 7070}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	e.mu.Lock()
	defer e.mu.Unlock()
	steps, tunnels := 0, 0
	for _, c := range e.calls {
		if strings.Contains(c.Query, "host {") {
			tunnels++
		}
		if strings.Contains(c.Query, "step(") {
			steps++
			if !strings.Contains(c.Query, "factory(fab: $fab)") || c.Vars["fab"] != "ServiceID:"+w.ID+":7070:localhost" {
				t.Errorf("step without fab: %s %v", c.Query, c.Vars["fab"])
			}
		}
	}
	if steps < 2 || tunnels != 1 {
		t.Errorf("%d steps, %d tunnels; want several steps and one tunnel", steps, tunnels)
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

// An answer whose step fails didn't land: the question reopens so it can be
// answered again.
func TestFailedAnswerReopens(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	var qs []Question
	eventually(t, "a question", func() bool { qs, _ = r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	e.mu.Lock()
	e.failStep = "factory: boom"
	e.mu.Unlock()
	if _, err := r.Answer(ctx, qs[0].ID, "B"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "reopened", func() bool {
		open, _ := r.Store.Questions(ctx, w.ID, true)
		got, _, _ := r.Store.Workstream(ctx, w.ID)
		return len(open) == 1 && strings.Contains(got.Error, "boom")
	})
	e.mu.Lock()
	e.failStep = ""
	e.mu.Unlock()
	if _, err := r.Answer(ctx, qs[0].ID, "B"); err != nil {
		t.Fatalf("answer again: %v", err)
	}
	merge(t, r, w.ID)
}

// Waiting on the owner's merge holds no session: delivered with an open PR
// releases it (keeping transcripts); a merge-poll tick reopens it only for
// the step and releases it again; a steer in deliver respawns the builder;
// and the merge, when it comes, is done.
func TestDeliverReleasesWhileWaitingOnMerge(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{MergeAfter: time.Hour})
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	r.Answer(ctx, w.ID+":Q-1", "B")

	// Delivered: released, the agents RELEASED with their transcripts.
	waitReleased(t, r, w.ID, "deliver")
	if n := e.count(&e.released, w.ID); n != 1 || e.Held(w.ID) {
		t.Fatalf("released %d times, held: %v; want once, not held", n, e.Held(w.ID))
	}
	agents, _ := r.Store.Agents(ctx, w.ID)
	for _, a := range agents {
		conv, _, _ := r.Store.StoredConversation(ctx, a.Handle)
		if a.State != "RELEASED" || conv == nil {
			t.Errorf("agent %s: %q, transcript kept: %v", a.Handle, a.State, conv != nil)
		}
	}

	// A merge poll: the tick's step reopens the session, and it is released
	// again once the step is done; the PR is still open.
	r.Tick(ctx, w.ID)
	waitReleased(t, r, w.ID, "deliver")
	if o, n := e.count(&e.opened, w.ID), e.count(&e.released, w.ID); o != 2 || n != 2 || e.Held(w.ID) {
		t.Fatalf("opened %d times, released %d, held: %v; want twice each, not held", o, n, e.Held(w.ID))
	}

	// A steer in deliver: a fresh builder, a new build round; the session
	// is held while it works.
	r.Steer(ctx, w.ID, "one more thing")
	eventually(t, "a new builder", func() bool {
		agents, _ := r.Store.Agents(ctx, w.ID)
		builders := 0
		for _, a := range agents {
			if a.Role == "builder" {
				builders++
			}
		}
		return builders == 2
	})
	// Round 2 goes through the gate and delivers a second PR; then the
	// owner merges it (MergeAfter later) and a tick sees it.
	waitReleased(t, r, w.ID, "deliver")
	_, st, _ := r.Store.Workstream(ctx, w.ID)
	if strings.Count(string(st), `"state":"OPEN"`) < 1 || strings.Count(string(st), `"number"`) != 1 {
		t.Fatalf("delivered again: %s", st)
	}
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET state = json_set(state, '$.prs[0].openedAt', '2020-01-01T00:00:00Z') WHERE id = ?`, w.ID); err != nil {
		t.Fatal(err)
	}
	r.Tick(ctx, w.ID)
	eventually(t, "merged: done", func() bool { return phaseOf(t, r, w.ID) == "done" })
}

// Ticks that change nothing (merge polls of an open PR) leave no feed rows,
// so they can't push the workstream's history out of the log; their steps
// are still recorded.
func TestQuietTicksLeaveNoFeed(t *testing.T) {
	t.Run("paused reviewer", func(t *testing.T) {
		ctx := t.Context()
		st := openTestStore(t)
		w, created, err := st.CreateWorkstream(ctx, Workstream{Title: "paused"})
		if err != nil {
			t.Fatal(err)
		}
		apply := func(ev Event, step StepResult) {
			t.Helper()
			raw, err := json.Marshal(step)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.ApplyStep(ctx, ev, raw, step, nil); err != nil {
				t.Fatal(err)
			}
		}
		step := StepResult{
			State:  State(`{"workstream":{"phase":"gate"},"gateWork":{"run":"one"}}`),
			Agents: []StepAgent{{Handle: "a", Role: "gate"}, {Handle: "b", Role: "gate"}},
			Waits:  []Wait{{Agent: "a"}, {Agent: "b"}},
		}
		apply(created, step)
		if _, err := st.SetAgentState(ctx, "a", "PAUSED", ""); err != nil {
			t.Fatal(err)
		}
		tick := func() Event {
			ev, err := st.AppendEvent(ctx, w.ID, map[string]any{"kind": "tick"})
			if err != nil {
				t.Fatal(err)
			}
			return ev
		}
		step.Agents = nil // a waiting tick repeats waits, not registrations
		before, _, _ := st.Workstream(ctx, w.ID)
		feed, _ := st.Feed(ctx, w.ID, 0, 100)
		apply(tick(), step)
		after, _, _ := st.Workstream(ctx, w.ID)
		got, _ := st.Feed(ctx, w.ID, 0, 100)
		if len(got) != len(feed) || !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatal("paused review moved in the feed")
		}
		// Clearing an earlier error bypasses the quiet fast path. Even
		// then a settlement queued during the tick must win over its waits.
		if err := st.FailStep(ctx, tick(), nil, "refused"); err != nil {
			t.Fatal(err)
		}
		ev := tick()
		attempt, err := st.currentAttempt(ctx, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, queued, err := st.agentSettled(ctx, "b", "IDLE", "", attempt); err != nil || !queued {
			t.Fatal(queued, err)
		}
		apply(ev, step)
		a, _ := st.Agent(ctx, "a")
		b, _ := st.Agent(ctx, "b")
		if !a.Waiting || a.State != "PAUSED" || b.Waiting || b.State != "IDLE" {
			t.Fatal(a, b)
		}
	})

	e := newFakeGQL(t, DemoFactory{MergeAfter: time.Hour})
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	r.Answer(ctx, w.ID+":Q-1", "B")
	waitReleased(t, r, w.ID, "deliver")
	feedLen := func() int { f, _ := r.Store.Feed(ctx, w.ID, 0, 10000); return len(f) }
	steps := func() int {
		var n int
		r.Store.db.QueryRow(`SELECT count(*) FROM steps WHERE ws = ?`, w.ID).Scan(&n)
		return n
	}
	// The gate tick changed state and must still be discoverable by kind,
	// even though ticks don't have a separate event entry.
	ticks, err := r.Store.workstreamFeed(ctx, w.ID, 0, "tick", 50)
	if err != nil || len(ticks) == 0 {
		t.Fatalf("missing gate tick: %v", err)
	}
	for _, tick := range ticks {
		var step struct{ Kind string }
		if tick.Type != "step" || json.Unmarshal(tick.Data, &step) != nil || step.Kind != "tick" {
			t.Fatalf("unexpected tick entry: %+v", tick)
		}
	}
	before, stepsBefore := feedLen(), steps()
	got, _, _ := r.Store.Workstream(ctx, w.ID)
	for i := 0; i < 5; i++ {
		r.Tick(ctx, w.ID)
	}
	eventually(t, "the ticks stepped", func() bool {
		pending, _ := r.Store.PendingEvents(ctx, w.ID)
		return len(pending) == 0 && steps() == stepsBefore+5
	})
	if n := feedLen(); n != before {
		f, _ := r.Store.Feed(ctx, w.ID, 0, 10000)
		t.Errorf("feed grew from %d to %d rows: %+v", before, n, f[before:])
	}
	if now, _, _ := r.Store.Workstream(ctx, w.ID); !now.UpdatedAt.Equal(got.UpdatedAt) {
		t.Errorf("quiet ticks bumped updated_at")
	}

	// A refusal is visible too: resuming after the gate tick should find
	// exactly that failure, not the intervening quiet polls.
	e.mu.Lock()
	e.failStep = "factory: poll failed"
	e.mu.Unlock()
	if _, err := r.Tick(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, "tick refused", func() bool {
		ws, _, _ := r.Store.Workstream(ctx, w.ID)
		return strings.Contains(ws.Error, "poll failed")
	})
	refused, err := r.Store.workstreamFeed(ctx, w.ID, ticks[len(ticks)-1].Seq, "tick", 50)
	if err != nil || len(refused) != 1 || refused[0].Type != "step.refused" || !strings.Contains(string(refused[0].Data), "poll failed") {
		t.Fatalf("expected refused tick after gate: %+v, %v", refused, err)
	}
}

// A poll that raced a release can't bring a RELEASED agent back.
func TestReleasedIsFinal(t *testing.T) {
	st := openTestStore(t)
	ctx := t.Context()
	w, ev, _ := st.CreateWorkstream(ctx, Workstream{Title: "x"})
	state, _ := json.Marshal(map[string]any{"schema": 1, "workstream": map[string]any{"id": w.ID, "phase": "intake"},
		"agents": []map[string]string{{"handle": "H", "role": "builder"}}})
	if err := st.ApplyStep(ctx, ev, nil, StepResult{State: state}, nil); err != nil {
		t.Fatal(err)
	}
	st.SetAgentState(ctx, "H", "RELEASED", "")
	if changed, _ := st.SetAgentState(ctx, "H", "IDLE", ""); changed {
		t.Error("a RELEASED agent went back to IDLE")
	}
	if a, _ := st.Agent(ctx, "H"); a.State != "RELEASED" {
		t.Errorf("state %q", a.State)
	}
}

// Workstreams in deliver are ticked on their own, shorter interval, which
// is how fab notices the owner merged; nothing else is ticked here.
func TestDeliverTicksOften(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	r.DeliverTickInterval = 30 * time.Millisecond
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	if _, err := r.Answer(ctx, w.ID+":Q-1", "B"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "merged and done, by the ticker alone", func() bool { return phaseOf(t, r, w.ID) == "done" })
	var st struct{ PRs []map[string]any }
	_, raw, _ := r.Store.Workstream(ctx, w.ID)
	json.Unmarshal(raw, &st)
	if len(st.PRs) != 1 || st.PRs[0]["state"] != "MERGED" {
		t.Errorf("prs %v", st.PRs)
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

// Shutting down lets a step in flight finish within the grace period, and
// cancels one that outlasts it, leaving its event pending for the next start.
func TestStopLetsStepsFinish(t *testing.T) {
	for _, finish := range []bool{true, false} {
		t.Run(fmt.Sprintf("finish=%v", finish), func(t *testing.T) {
			e := newFakeGQL(t, scriptFactory{})
			hold := make(chan struct{})
			t.Cleanup(func() { close(hold) }) // before the fake engine closes
			e.holdSteer = hold
			r, _ := newTestRunner(t, e)
			ctx, cancel := context.WithCancel(context.Background())
			if err := r.Start(ctx); err != nil {
				t.Fatal(err)
			}
			w, _ := r.Create(ctx, Workstream{Title: "x"})
			eventually(t, "created stepped", func() bool { p, _ := r.Store.PendingEvents(ctx, w.ID); return len(p) == 0 })
			if _, err := r.Steer(ctx, w.ID, "go"); err != nil {
				t.Fatal(err)
			}
			eventually(t, "steer held", func() bool { e.mu.Lock(); defer e.mu.Unlock(); return e.held })
			cancel()
			grace := 100 * time.Millisecond
			if finish {
				grace = 5 * time.Second
				go func() {
					time.Sleep(50 * time.Millisecond)
					e.mu.Lock()
					e.holdSteer = nil
					e.mu.Unlock()
					hold <- struct{}{}
				}()
			}
			cancelled := r.Stop(grace)
			if want := !finish; (len(cancelled) == 1 && cancelled[0] == w.ID) != want {
				t.Errorf("cancelled %v", cancelled)
			}
			pending, _ := r.Store.PendingEvents(context.Background(), w.ID)
			if finish && len(pending) != 0 {
				t.Errorf("steer still pending after a graceful stop")
			}
			if !finish && len(pending) != 1 {
				t.Errorf("%d pending after a cancelled step, want 1", len(pending))
			}
		})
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

// A waited-on agent that settles FAILED keeps why: the live run's builder
// failed with "no valid LLM endpoint configuration", and the ledger said
// nothing but FAILED.
func TestWaitFailedAgentKeepsError(t *testing.T) {
	const why = "no valid LLM endpoint configuration"
	e := newFakeGQL(t, badFactory{step: func(s State) StepResult {
		var m map[string]any
		json.Unmarshal(s, &m)
		if len(m["agents"].([]any)) > 0 {
			return StepResult{State: s}
		}
		m["agents"] = []map[string]string{{"handle": "B1", "role": "builder"}}
		raw, _ := json.Marshal(m)
		return StepResult{State: raw, Waits: []Wait{{Agent: "B1"}}}
	}})
	e.failAgents = why
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x"})
	eventually(t, "failed", func() bool {
		a, err := r.Store.Agent(ctx, "B1")
		return err == nil && a.State == "FAILED" && !a.Waiting
	})
	if a, _ := r.Store.Agent(ctx, "B1"); a.Error != why {
		t.Errorf("agent error %q, want %q", a.Error, why)
	}
	evs, _ := r.Store.RecentFeed(ctx, w.ID, 100)
	var settled, state bool
	for _, f := range evs {
		d := string(f.Data)
		switch {
		case f.Type == "event" && strings.Contains(d, `"agent-settled"`) && strings.Contains(d, why):
			settled = true
		case f.Type == "agent.state" && strings.Contains(d, "FAILED") && strings.Contains(d, why):
			state = true
		}
	}
	if !settled || !state {
		t.Errorf("error in the agent-settled event: %v, in agent.state: %v", settled, state)
	}
}

type captureEvents struct {
	scriptFactory
	events chan json.RawMessage
}

func (f captureEvents) Step(ctx context.Context, ws string, state State, event json.RawMessage) (json.RawMessage, error) {
	f.events <- event
	return f.scriptFactory.Step(ctx, ws, state, event)
}

func TestStepEnvironments(t *testing.T) {
	events := make(chan json.RawMessage, 2)
	r, ctx := newTestRunner(t, newFakeGQL(t, captureEvents{events: events}))
	r.Rules = &PromptRules{Path: filepath.Join(t.TempDir(), "fab.toml")}
	if err := r.Rules.WriteDefault(); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		select {
		case event := <-events:
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(event, &fields); err != nil || string(fields["environments"]) != want {
				t.Fatalf("expected environments %s in %s", want, event)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no step")
		}
	}
	w, err := r.Create(ctx, Workstream{Title: "tools"})
	if err != nil {
		t.Fatal(err)
	}
	check(`{"build":"dev","gate":"review","report":"report"}`)
	if err := os.WriteFile(r.Rules.Path, []byte("[environments]\ngate = 'qa'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Tick(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	check(`{"gate":"qa"}`)
}

// scriptFactory steps by event kind with canned results built on the state.
type scriptFactory map[string]func(s map[string]any) StepResult

func (scriptFactory) Machine(context.Context, string) (Machine, error) { return demoMachine, nil }
func (f scriptFactory) Step(_ context.Context, _ string, state State, event json.RawMessage) (json.RawMessage, error) {
	var s, ev map[string]any
	json.Unmarshal(state, &s)
	json.Unmarshal(event, &ev)
	step, ok := f[ev["kind"].(string)]
	if !ok {
		return json.Marshal(StepResult{State: state})
	}
	res := step(s)
	if res.State == nil {
		res.State, _ = json.Marshal(s)
	}
	return json.Marshal(res)
}

// waits is the whole set: an agent dropped from it is no longer waited on,
// and its settling makes no event. A question missing from the state is
// closed.
func TestWaitsReplaceAndQuestionsClose(t *testing.T) {
	block := make(chan struct{})
	e := newFakeGQL(t, scriptFactory{
		"created": func(s map[string]any) StepResult {
			s["agents"] = []map[string]string{{"handle": "A", "role": "builder"}}
			s["questions"] = []map[string]any{{"id": "Q-1", "kind": "failed", "text": "retry?"}}
			return StepResult{Waits: []Wait{{Agent: "A"}}, Questions: []QuestionSpec{{ID: "Q-1", Kind: "failed", Text: "retry?"}}}
		},
		"steer": func(s map[string]any) StepResult {
			s["agents"] = []map[string]string{{"handle": "A", "role": "builder"}, {"handle": "B", "role": "builder"}}
			s["questions"] = []any{}
			return StepResult{Waits: []Wait{{Agent: "B"}}, Sends: []SendSpec{{Agent: "B", Message: "hello"}}}
		},
	})
	r, ctx := newTestRunner(t, e)
	agents := &blockingAgents{Agents: r.Agents, block: map[string]chan struct{}{"A": block, "B": block}}
	r.Agents = agents
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x"})
	eventually(t, "waiting on A", func() bool { a, err := r.Store.Agent(ctx, "A"); return err == nil && a.Waiting })
	if _, err := r.Steer(ctx, w.ID, "go"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "waiting on B only", func() bool {
		a, _ := r.Store.Agent(ctx, "A")
		b, err := r.Store.Agent(ctx, "B")
		return err == nil && b.Waiting && !a.Waiting
	})
	qs, _ := r.Store.Questions(ctx, w.ID, false)
	if len(qs) != 1 || qs[0].ClosedAt == nil || qs[0].Open() {
		t.Errorf("question not closed: %+v", qs)
	}
	if _, err := r.Answer(ctx, qs[0].ID, "Retry"); !errors.Is(err, ErrAnswered) {
		t.Errorf("answering a closed question: %v", err)
	}
	close(block) // both settle; only B was still waited on
	eventually(t, "B settled", func() bool { b, _ := r.Store.Agent(ctx, "B"); return b.State == "IDLE" && !b.Waiting })
	time.Sleep(50 * time.Millisecond)
	feed, _ := r.Store.Feed(ctx, w.ID, 0, 1000)
	settles, sent := 0, 0
	for _, f := range feed {
		if f.Type == "event" && strings.Contains(string(f.Data), "agent-settled") {
			settles++
			if !strings.Contains(string(f.Data), `"handle":"B"`) {
				t.Errorf("settle event for a dropped wait: %s", f.Data)
			}
		}
		if f.Type == "agent.sent" && strings.Contains(string(f.Data), `"by":"factory"`) {
			sent++
		}
	}
	if settles != 1 || sent != 1 {
		t.Errorf("%d settle events, %d sends logged; want 1 and 1", settles, sent)
	}
}

// blockingAgents holds Wait for listed handles until their channel closes.
type blockingAgents struct {
	Agents
	block map[string]chan struct{}
}

func (b *blockingAgents) Wait(ctx context.Context, h string) (string, error) {
	if ch, ok := b.block[h]; ok {
		select {
		case <-ch:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return b.Agents.Wait(ctx, h)
}

// A run failed before waiting on notes was supported. Answering its note
// must retire the ledger's Retry/Abandon choice, not just change the phase.
func TestAnswerNoteReopensFailedBuild(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	e.failAgents = "builder failed"
	r, ctx := newTestRunner(t, e)
	r.Agents = &blockingAgents{Agents: r.Agents, block: map[string]chan struct{}{"DEMO-legacy-builder-2": make(chan struct{})}}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	const id = "legacy/design"
	yes := true
	if _, err := r.PutNote(ctx, NoteInput{ID: "legacy", Kind: "TASK", Text: "Legacy"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.PutNote(ctx, NoteInput{ID: id, Kind: "QUESTION", Text: "Which side?", Blocking: &yes}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Create(ctx, Workstream{ID: "legacy", Title: "Legacy"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "failure despite the question", func() bool {
		qs, _ := r.Store.Questions(ctx, "legacy", true)
		return len(qs) == 1 && qs[0].Kind == "failed"
	})
	if _, _, err := r.AnswerNote(ctx, id, "Left"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "reopened Build", func() bool { return phaseOf(t, r, "legacy") == "build" })
	if qs, err := r.Store.Questions(ctx, "legacy", false); err != nil || len(qs) != 1 || qs[0].ClosedAt == nil {
		t.Fatalf("failure choice not closed: %+v %v", qs, err)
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
	if e.callsTo("a", "spawn(") != 2 || e.callsTo("b", "pause") != 2 || e.callsTo("b", "resume") != 1 || e.callsTo("b", "send(") != 1 {
		t.Errorf("calls: %+v", e.calls)
	}
}
