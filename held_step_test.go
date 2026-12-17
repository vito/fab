package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Disconnect in the spawn/registration gap, then lose the response after
// the factory's send. Neither a second waiter nor a lost commit can run
// the selection again, even with new delivery credentials on restart.
func TestHeldStepBoundaries(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { st.Close() }()
	w, ev, err := st.CreateWorkstream(ctx, Workstream{ID: "held", Title: "Held"})
	if err != nil {
		t.Fatal(err)
	}
	state := State(`{"workstream":{"id":"held","phase":"gate"}}`)
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	engine := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var q struct{ Variables map[string]string }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		if !strings.Contains(q.Variables["event"], `"writer":"first"`) {
			t.Error("changed credentials")
		}
		if calls.Add(1) == 1 {
			started <- struct{}{}
		}
		select {
		case <-r.Context().Done():
			t.Error("cancelled the selection")
			return
		case <-release:
		}
		fmt.Fprint(rw, `{"data":{"factory":{"step":"{\"again\":true}"}}}`)
	}))
	defer engine.Close()
	lifetime, stopHolder := context.WithCancel(ctx)
	defer stopHolder()
	info := HolderInfo{Name: w.ID, TraceID: "trace"}
	stop, err := serveSteps(lifetime, &info, &Client{BaseURL: engine.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if err = st.reserveStep(ctx, ev, info); err != nil {
		t.Fatal(err)
	}
	if err = st.StepStarted(ctx, ev.Seq); err != nil {
		t.Fatal(err)
	}
	if unsafe, err := st.InterruptedSteps(ctx); err != nil || len(unsafe) != 0 {
		t.Fatal(unsafe, err)
	}
	join := func(ctx context.Context, holder HolderInfo, writer string) (string, error) {
		input := fmt.Sprintf(`{"writer":%q}`, writer)
		result, err := st.joinStep(ctx, &ev, holder, &EngineFactory{}, state, json.RawMessage(input))
		return string(result), err
	}
	lost, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := join(lost, info, "first"); done <- err }()
	select {
	case <-started:
	case err := <-done:
		t.Fatal(err)
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("first waiter should disconnect")
	}
	st.Close()
	st, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	// The receipt may already be ready before any serve returns.
	close(release)
	wrong := info
	wrong.StepKey = "replacement"
	if _, err = join(ctx, wrong, "second"); err == nil {
		t.Fatal("accepted another holder")
	}
	for range 2 {
		if raw, err := join(ctx, info, "second"); err != nil || raw != `{"again":true}` || ev.writer != "first" {
			t.Fatal(raw, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("replayed selection")
	}
	if err = st.ApplyStep(ctx, ev, nil, StepResult{State: state, Again: true}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = join(ctx, info, "second"); err == nil {
		t.Fatal("joined committed step")
	}
	if events, err := st.PendingEvents(ctx, w.ID); err != nil || len(events) != 1 || events[0].Kind != "tick" {
		t.Fatal(events, err)
	}
}

func TestHeldReviewerRegistration(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: "gate", Title: "Gate"})
	if err != nil {
		t.Fatal(err)
	}
	if err = st.reserveStep(ctx, ev, HolderInfo{StepKey: "key", TraceID: "trace"}); err != nil {
		t.Fatal(err)
	}
	var nonce string
	if err = st.db.QueryRow(`SELECT nonce FROM held_steps`).Scan(&nonce); err != nil {
		t.Fatal(err)
	}
	h := Handler(st, &Runner{Store: st})
	post := func(path, body string, status int) string {
		t.Helper()
		rw := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/v1/workstreams/gate/reviews"+path, strings.NewReader(body))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rw, req)
		if rw.Code != status {
			t.Fatalf("%d: %s", rw.Code, rw.Body)
		}
		return rw.Body.String()
	}
	subject := fmt.Sprintf(`{"nonce":%q,"round":1,"head":"tip","branches":["a","b"],"boundaries":["lower"],"labels":["general"]}`, nonce)
	var g grants
	if err = json.Unmarshal([]byte(post("", subject, 200)), &g); err != nil {
		t.Fatal(err)
	}
	post("", strings.Replace(subject, "lower", "changed", 1), 409)
	register := func(token, name, handle string, status int) {
		post("/"+g.Run, fmt.Sprintf(`{"kind":"register","name":%q,"token":%q,"handle":%q,"state":"RUNNING"}`, name, token, handle), status)
	}
	register(g.Finders[0], "finder-general", "H", 409)
	register(g.Coordinator, "editor", "E", 409)
	register(g.Coordinator, "finder-general", "H", 200)
	register(g.Coordinator, "finder-general", "H", 200)
	register(g.Coordinator, "finder-general", "bad", 409)
	a, err := st.Agent(ctx, "H")
	if err != nil || !a.Waiting || a.Name != "r1/finder-general" || a.ReviewRun != g.Run || a.TraceID != "trace" || a.State != "RUNNING" {
		t.Fatal(a, err)
	}
	attempt, err := st.currentAttempt(ctx, "gate")
	if err != nil {
		t.Fatal(err)
	}
	if _, woke, err := st.agentSettled(ctx, "H", "STOPPED", "", attempt); err != nil || woke {
		t.Fatal("second factory event", err)
	}
	if err = st.FailStep(ctx, ev, nil, "test"); err != nil {
		t.Fatal(err)
	}
	post("/"+g.Run, fmt.Sprintf(`{"kind":"complete","token":%q}`, g.Finders[0]), 409)
	register(g.Coordinator, "finder-general", "H", 409)
	var count int
	if err = st.db.QueryRow(`SELECT count(*) FROM feed WHERE type='agent.added'`).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}
