package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary doubles as the holder (`fab hold`) and as a fake session
// command, so holders are real detached processes that outlive the Holder
// (the "fab") that started them.
func TestMain(m *testing.M) {
	if os.Getenv("FAB_TEST_CHILD") == "1" && len(os.Args) > 1 {
		switch os.Args[1] {
		case "hold":
			os.Exit(holdMain(os.Args[2:]))
		case "fake-session":
			os.Exit(fakeSessionMain(os.Args[2], os.Args[3:]))
		}
	}
	os.Exit(m.Run())
}

func holdMain(args []string) int {
	dumpEnv("hold")
	o, err := ParseHoldArgs(args)
	if err == nil {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
		defer stop()
		err = RunHold(ctx, o)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "hold:", err)
		return 1
	}
	return 0
}

// fakeSessionMain speaks the session protocol for a fakeGQL at target: it
// serves the session FAB_HOLD_NAME (the holder's) on a port of its own,
// prints it, and lives until its stdin closes. args: "slow" never reports;
// PromptQueueFlag opts the session in to the fake's prompt queue, which
// FAB_TEST_OLD_CLI=1 rejects as an older dagger CLI does.
func fakeSessionMain(target string, args []string) int {
	if slices.Contains(args, "slow") {
		io.Copy(io.Discard, os.Stdin)
		return 0
	}
	queued := slices.Contains(args, PromptQueueFlag)
	if queued && os.Getenv("FAB_TEST_OLD_CLI") == "1" {
		fmt.Fprintln(os.Stderr, "Error: unknown flag: "+PromptQueueFlag)
		return 1
	}
	name := os.Getenv("FAB_HOLD_NAME")
	dumpEnv("session")
	u, err := url.Parse(target)
	if err != nil {
		return 1
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 1
	}
	go http.Serve(ln, &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(u)
		if p := pr.In.URL.Path; strings.HasPrefix(p, "/v1/prompts") {
			pr.Out.URL.Path = "/s/" + name + p
			if queued {
				pr.Out.Header.Set(fakeOptInHeader, "1")
			}
			return
		}
		pr.Out.URL.Path = "/s/" + name + "/query"
	}})
	json.NewEncoder(os.Stdout).Encode(SessionParams{Port: ln.Addr().(*net.TCPAddr).Port, SessionToken: "tok-" + name})
	io.Copy(io.Discard, os.Stdin)
	return 0
}

// dumpEnv writes this process's environment to $FAB_TEST_ENV_DUMP.<who>, if
// that is set.
func dumpEnv(who string) {
	if p := os.Getenv("FAB_TEST_ENV_DUMP"); p != "" {
		os.WriteFile(p+"."+who, []byte(strings.Join(os.Environ(), "\n")), 0o600)
	}
}

// testHolder is a Holder of test-binary holders over e, in stateDir. Holders
// left running at the end of the test are killed.
func testHolder(t *testing.T, e *fakeGQL, stateDir string) *Holder {
	t.Helper()
	t.Setenv("FAB_TEST_CHILD", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := &Holder{
		HoldCommand:  []string{exe, "hold"},
		Command:      []string{exe, "fake-session", e.srv.URL},
		Dir:          t.TempDir(),
		StateDir:     stateDir,
		StartTimeout: 10 * time.Second,
		StopTimeout:  5 * time.Second,
	}
	t.Cleanup(func() {
		matches, _ := filepath.Glob(filepath.Join(stateDir, "*.json"))
		for _, m := range matches {
			name := wsFromFile(strings.TrimSuffix(filepath.Base(m), ".json"))
			if info, err := ReadHolderInfo(stateDir, name); err == nil && holderAlive(info.PID, name) {
				syscall.Kill(-info.PID, syscall.SIGKILL)
			}
		}
	})
	return h
}

// holderRunner is a runner whose workstream sessions are held by h and whose
// control session is e's.
func holderRunner(t *testing.T, e *fakeGQL, st *Store, h *Holder, reports string) *Runner {
	sessions := &ControlSessions{Control: e.client("control"), Sessions: h}
	return &Runner{
		Store:        st,
		Factory:      &EngineFactory{Sessions: sessions},
		Agents:       &EngineAgents{Sessions: sessions},
		Sessions:     sessions,
		ReportsDir:   reports,
		RetryDelay:   10 * time.Millisecond,
		PollInterval: -1,
	}
}

// spawnsB1 spawns builder B1 on created and waits on it; its settle changes
// nothing, so the workstream stays in intake, needing its session.
func spawnsB1() scriptFactory {
	return scriptFactory{
		"created": func(s map[string]any) StepResult {
			s["agents"] = []map[string]string{{"handle": "B1", "role": "builder"}}
			return StepResult{Waits: []Wait{{Agent: "B1"}}}
		},
	}
}

// stepsIn counts the steps of kind run in session.
func (e *fakeGQL) stepsIn(session, kind string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, c := range e.calls {
		if c.Session == session && strings.Contains(c.Query, "step(") {
			if ev, _ := c.Vars["event"].(string); strings.Contains(ev, `"kind":"`+kind+`"`) {
				n++
			}
		}
	}
	return n
}

// startThenExit runs a first fab: it creates a workstream, whose builder B1
// is waited on (and never settles while this fab runs), then exits as fab
// serve does on SIGTERM, leaving the holders be.
func startThenExit(t *testing.T, e *fakeGQL, st *Store, stateDir string) (Workstream, HolderInfo) {
	t.Helper()
	h := testHolder(t, e, stateDir)
	r := holderRunner(t, e, st, h, t.TempDir())
	never := make(chan struct{})
	r.Agents = &blockingAgents{Agents: r.Agents, block: map[string]chan struct{}{"B1": never}}
	ctx, cancel := context.WithCancel(context.Background())
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, err := r.Create(ctx, Workstream{Title: "survive a restart"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "waiting on B1", func() bool { a, err := st.Agent(ctx, "B1"); return err == nil && a.Waiting })
	info, err := ReadHolderInfo(stateDir, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(holderInfoPath(stateDir, w.ID)); err != nil {
		t.Error(err)
	} else if fi.Mode().Perm() != 0o600 {
		t.Errorf("holder json mode %v; want 600", fi.Mode().Perm())
	}
	cancel()
	r.Stop(time.Second)
	return w, info
}

// Restarting fab is a non-event: the new fab reattaches to the holder, the
// wait on B1 resumes, it settles IDLE (not LOST), and the step it triggers
// runs in the same session.
func TestRestartKeepsSessions(t *testing.T) {
	e := newFakeGQL(t, spawnsB1())
	st := openTestStore(t)
	stateDir := t.TempDir()
	w, before := startThenExit(t, e, st, stateDir)
	if !holderAlive(before.PID, w.ID) {
		t.Fatal("the holder ended with its fab")
	}
	if n := e.stepsIn(w.ID, "agent-settled"); n != 0 {
		t.Fatalf("B1 settled before the restart")
	}

	h := testHolder(t, e, stateDir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	adopted, err := h.Reattach(ctx)
	if err != nil || len(adopted) != 1 || adopted[0] != w.ID {
		t.Fatalf("reattached %v, %v; want [%s]", adopted, err, w.ID)
	}
	r := holderRunner(t, e, st, h, t.TempDir())
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, "B1 settled", func() bool { a, _ := st.Agent(ctx, "B1"); return a.State == "IDLE" && !a.Waiting })
	eventually(t, "its settle stepped", func() bool { return e.stepsIn(w.ID, "agent-settled") == 1 })
	after, err := ReadHolderInfo(stateDir, w.ID)
	if err != nil || after.PID != before.PID || after.Port != before.Port {
		t.Errorf("holder after the restart: %+v, %v; want pid %d", after, err, before.PID)
	}
	if !h.Held(w.ID) || !r.SessionHeld(ctx, w.ID) {
		t.Error("session not held after the restart")
	}
	feed, _ := st.Feed(ctx, w.ID, 0, 1000)
	for _, f := range feed {
		if strings.Contains(string(f.Data), "LOST") {
			t.Errorf("LOST in the feed: %s", f.Data)
		}
	}
	if n := e.callsTo("control", "wait"); n < 1 {
		t.Error("the wait did not resume in the control session")
	}
}

func TestRestartDuringAnswerBackoffKeepsHolder(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, _, builder := waitingDemo(t, "w/q")
	ctx := t.Context()
	if _, ok, err := r.Store.AgentSettled(ctx, builder, "IDLE", ""); err != nil || !ok {
		t.Fatalf("settle: %v %v", ok, err)
	}
	drainDemo(t, r)
	if _, _, err := r.AnswerNote(ctx, "w/q", "yes"); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	h := testHolder(t, e, stateDir)
	first := holderRunner(t, e, r.Store, h, t.TempDir())
	first.Factory = refusingRelay{}
	first.RetryDelay = time.Minute
	ctx1, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := first.Start(ctx1); err != nil {
		t.Fatal(err)
	}
	eventually(t, "backoff after request refusal", func() bool {
		w, _, err := r.Store.Workstream(ctx, "w")
		return err == nil && strings.Contains(w.Error, "relay unavailable")
	})
	cancel()
	first.Stop(time.Second)
	before, err := ReadHolderInfo(stateDir, "w")
	if err != nil {
		t.Fatal(err)
	}
	if interrupted, err := r.Store.InterruptedSteps(ctx); err != nil || len(interrupted) != 0 {
		t.Fatalf("request refusal marked interrupted: %v %v", interrupted, err)
	}
	next := testHolder(t, e, stateDir)
	if adopted, err := next.Reattach(ctx); err != nil || !slices.Equal(adopted, []string{"w"}) {
		t.Fatalf("reattached: %v %v", adopted, err)
	}
	second := holderRunner(t, e, r.Store, next, t.TempDir())
	ctx2, stop := context.WithCancel(ctx)
	defer func() { stop(); second.Stop(time.Second) }()
	if err := second.Start(ctx2); err != nil {
		t.Fatal(err)
	}
	eventually(t, "retried answer", func() bool { return e.stepsIn("w", "steer") == 1 })
	after, err := ReadHolderInfo(stateDir, "w")
	if err != nil || after.PID != before.PID || after.Port != before.Port {
		t.Fatalf("holder changed: %v -> %v (%v)", before, after, err)
	}
}

// A fab killed mid-step leaves a session that may hold agents the step
// spawned but never recorded: the next fab ends that session (and only that
// one), and the step runs again in a new one.
func TestRestartInterruptedStepEndsSession(t *testing.T) {
	e := newFakeGQL(t, spawnsB1())
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) }) // before the fake engine closes
	st := openTestStore(t)
	stateDir := t.TempDir()
	h1 := testHolder(t, e, stateDir)
	r1 := holderRunner(t, e, st, h1, t.TempDir())
	never := make(chan struct{})
	r1.Agents = &blockingAgents{Agents: r1.Agents, block: map[string]chan struct{}{"B1": never}}
	ctx1, cancel1 := context.WithCancel(context.Background())
	if err := r1.Start(ctx1); err != nil {
		t.Fatal(err)
	}
	w, _ := r1.Create(ctx1, Workstream{Title: "interrupted"})
	eventually(t, "waiting on B1", func() bool { a, err := st.Agent(ctx1, "B1"); return err == nil && a.Waiting })
	before, _ := ReadHolderInfo(stateDir, w.ID)
	e.mu.Lock()
	e.holdSteer = hold
	e.mu.Unlock()
	if _, err := r1.Steer(ctx1, w.ID, "go"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "steer held", func() bool { e.mu.Lock(); defer e.mu.Unlock(); return e.held })
	// Killed: no grace, and nothing released.
	cancel1()
	r1.cancelSteps()
	e.mu.Lock()
	e.holdSteer = nil
	e.mu.Unlock()

	h2 := testHolder(t, e, stateDir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if adopted, _ := h2.Reattach(ctx); len(adopted) != 1 {
		t.Fatalf("reattached %v", adopted)
	}
	r2 := holderRunner(t, e, st, h2, t.TempDir())
	if err := r2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if holderAlive(before.PID, w.ID) {
		t.Error("the interrupted step's session lives on")
	}
	eventually(t, "steer stepped in a new session", func() bool {
		p, _ := st.PendingEvents(ctx, w.ID)
		info, err := ReadHolderInfo(stateDir, w.ID)
		return len(p) == 0 && err == nil && info.PID != before.PID
	})
}

// A holder that died while fab was down falls back to the old way: its json
// is dropped, the wait on its agent settles LOST, and the next step starts a
// new holder.
func TestRestartDeadHolderSettlesLost(t *testing.T) {
	e := newFakeGQL(t, spawnsB1())
	st := openTestStore(t)
	stateDir := t.TempDir()
	w, before := startThenExit(t, e, st, stateDir)
	syscall.Kill(before.PID, syscall.SIGKILL)
	e.lose("B1") // the engine ends its session, and B1 with it
	eventually(t, "holder gone", func() bool { return !holderAlive(before.PID, w.ID) })

	h := testHolder(t, e, stateDir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	adopted, err := h.Reattach(ctx)
	if err != nil || len(adopted) != 0 {
		t.Fatalf("reattached %v, %v; want none", adopted, err)
	}
	if _, err := ReadHolderInfo(stateDir, w.ID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dead holder's json: %v", err)
	}
	r := holderRunner(t, e, st, h, t.TempDir())
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, "B1 lost", func() bool { a, _ := st.Agent(ctx, "B1"); return a.State == "LOST" && !a.Waiting })
	eventually(t, "a new holder", func() bool {
		info, err := ReadHolderInfo(stateDir, w.ID)
		return err == nil && info.PID != before.PID && h.Held(w.ID)
	})
}

// Releasing a session stops its holder, ends its session child and removes
// its json.
func TestReleaseStopsHolder(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	stateDir := t.TempDir()
	h := testHolder(t, e, stateDir)
	ctx := context.Background()
	c, err := h.Session(ctx, "ws1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Query(ctx, `{ version }`, nil, nil); err != nil {
		t.Fatal(err)
	}
	info, err := ReadHolderInfo(stateDir, "ws1")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.HeldNames(); len(got) != 1 || got[0] != "ws1" {
		t.Errorf("held %v", got)
	}
	h.Release("ws1")
	if holderAlive(info.PID, "ws1") || h.Held("ws1") {
		t.Error("holder alive after release")
	}
	if _, err := os.Stat(holderInfoPath(stateDir, "ws1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("json after release: %v", err)
	}
	eventually(t, "session child gone", func() bool {
		qctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		return c.Query(qctx, `{ version }`, nil, nil) != nil
	})
	// A release by a fab that never adopted it stops it too.
	if _, err := h.Session(ctx, "ws2"); err != nil {
		t.Fatal(err)
	}
	info, _ = ReadHolderInfo(stateDir, "ws2")
	other := testHolder(t, e, stateDir)
	other.Release("ws2")
	if holderAlive(info.PID, "ws2") {
		t.Error("holder alive after another fab released it")
	}
}

// A workstream session is a session and a trace of its own: neither the
// holder nor its session child inherits fab's session, trace context or
// OTLP exporters, as `dagger api with-session fab serve` sets them, while
// the rest of the environment passes through.
func TestHoldersLeaveFabsSessionAndTrace(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	stateDir := t.TempDir()
	h := testHolder(t, e, stateDir)
	dump := filepath.Join(t.TempDir(), "env")
	t.Setenv("FAB_TEST_ENV_DUMP", dump)
	parent := map[string]string{
		"DAGGER_SESSION_PORT":                 "41234",
		"DAGGER_SESSION_TOKEN":                "fab-serve-token",
		"_DAGGER_NESTED_CLIENT_ID":            "",
		"TRACEPARENT":                         "00-9073388238d0d9b4c911e7e635ec5019-d71a999639131e50-01",
		"TRACESTATE":                          "dagger=1",
		"BAGGAGE":                             "k=v",
		"OTEL_EXPORTER_OTLP_ENDPOINT":         "http://127.0.0.1:41235",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT":  "http://127.0.0.1:41235/v1/traces",
		"OTEL_EXPORTER_OTLP_TRACES_LIVE":      "1",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT":    "http://127.0.0.1:41235/v1/logs",
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": "http://127.0.0.1:41235/v1/metrics",
		"OTEL_EXPORTER_OTLP_PROTOCOL":         "http/protobuf",
		"OTEL_TRACES_EXPORTER":                "otlp",
	}
	for k, v := range parent {
		t.Setenv(k, v)
	}
	t.Setenv("FAB_TEST_KEEP", "kept")
	if _, err := h.Session(context.Background(), "ws1"); err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	for _, who := range []string{"hold", "session"} {
		raw, err := os.ReadFile(dump + "." + who)
		if err != nil {
			t.Fatal(err)
		}
		env := strings.Split(string(raw), "\n")
		for _, kv := range env {
			name, _, _ := strings.Cut(kv, "=")
			if _, ok := parent[name]; ok {
				t.Errorf("%s inherited %s", who, kv)
			}
		}
		if !slices.Contains(env, "FAB_TEST_KEEP=kept") {
			t.Errorf("%s lost the rest of the environment: %v", who, env)
		}
	}
}

// A housekeeping session (a merge poll's, a preflight's) is a span of fab's
// trace, not a trace of its own: its session child gets fab's TRACEPARENT
// (and only that: no OTLP exporters, no session of fab's), it sets no title
// (fab serve's archive keeps its own), and its holder says it is
// housekeeping, in fab's trace. A workstream's own session learns its own
// trace from the engine.
func TestHousekeepingSessionJoinsFabsTrace(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	stateDir := t.TempDir()
	h := testHolder(t, e, stateDir)
	dump := filepath.Join(t.TempDir(), "env")
	t.Setenv("FAB_TEST_ENV_DUMP", dump)
	const fabTrace = "9073388238d0d9b4c911e7e635ec5019"
	parent := map[string]string{
		"DAGGER_SESSION_PORT":                "41234",
		"DAGGER_SESSION_TOKEN":               "fab-serve-token",
		"TRACEPARENT":                        "00-" + fabTrace + "-d71a999639131e50-01",
		"TRACESTATE":                         "dagger=1",
		"OTEL_EXPORTER_OTLP_ENDPOINT":        "http://127.0.0.1:41235",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://127.0.0.1:41235/v1/traces",
		"OTEL_TRACES_EXPORTER":               "otlp",
	}
	for k, v := range parent {
		t.Setenv(k, v)
	}
	ctx := context.Background()
	if _, err := h.Session(WithHousekeeping(ctx), "ws1"); err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	raw, err := os.ReadFile(dump + ".session")
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Split(string(raw), "\n")
	if !slices.Contains(env, "TRACEPARENT="+parent["TRACEPARENT"]) {
		t.Errorf("the housekeeping session didn't join fab's trace: %v", env)
	}
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if _, ok := parent[name]; ok && name != "TRACEPARENT" {
			t.Errorf("the housekeeping session inherited %s", kv)
		}
	}
	info, err := ReadHolderInfo(stateDir, "ws1")
	if err != nil {
		t.Fatal(err)
	}
	if !info.Housekeeping || info.TraceID != fabTrace || !h.Housekeeping("ws1") {
		t.Errorf("holder info %+v; want housekeeping in trace %s", info, fabTrace)
	}
	if n := e.callsTo("ws1", "setSessionTitle"); n != 0 {
		t.Errorf("a housekeeping session set its title %d times", n)
	}

	// A workstream's own session: its own trace, named by the engine.
	if _, err := h.Session(ctx, "ws2"); err != nil {
		t.Fatal(err)
	}
	info, err = ReadHolderInfo(stateDir, "ws2")
	if err != nil {
		t.Fatal(err)
	}
	if info.Housekeeping || h.Housekeeping("ws2") || info.TraceID == "" || info.TraceID == fabTrace ||
		info.CloudURL != "https://dagger.cloud/acme/traces/"+info.TraceID {
		t.Errorf("holder info %+v; want a trace of its own", info)
	}
	if n := e.callsTo("ws2", "setSessionTitle"); n != 1 {
		t.Errorf("the workstream session set its title %d times", n)
	}
}

// Holders open their sessions with PromptQueueFlag and say whether the
// session's prompts are queued: yes; no, as its command lacks the flag; no,
// as its dagger CLI rejects the flag (the session is held without it); no,
// as its engine has no queue.
func TestHolderOptsInToPromptQueue(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	e.promptQueues = true
	stateDir := t.TempDir()
	h := testHolder(t, e, stateDir)
	plain := slices.Clone(h.Command)
	ctx := context.Background()
	hold := func(name string, command []string) (*Client, HolderInfo) {
		t.Helper()
		h.Command = command
		c, err := h.Session(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		info, err := ReadHolderInfo(stateDir, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, held, ok := h.HeldSession(name); !ok || held.PromptQueue != info.PromptQueue {
			t.Errorf("%s: HeldSession %+v, %v; want %+v", name, held, ok, info)
		}
		return c, info
	}

	c, info := hold("queued", append(slices.Clone(plain), PromptQueueFlag))
	if info.PromptQueue != PromptQueueQueued {
		t.Errorf("queued: %q", info.PromptQueue)
	}
	if ps, err := c.Prompts(ctx); err != nil || len(ps) != 0 {
		t.Errorf("queued: prompts %v, %v", ps, err)
	}

	c, info = hold("unflagged", plain)
	if !strings.Contains(info.PromptQueue, "has no "+PromptQueueFlag) {
		t.Errorf("unflagged: %q", info.PromptQueue)
	}
	if _, err := c.Prompts(ctx); !errors.Is(err, ErrPromptQueueRefused) {
		t.Errorf("unflagged: prompts: %v", err)
	}

	t.Setenv("FAB_TEST_OLD_CLI", "1")
	c, info = hold("old-cli", append(slices.Clone(plain), PromptQueueFlag))
	if !strings.Contains(info.PromptQueue, "this dagger CLI has no "+PromptQueueFlag) {
		t.Errorf("old CLI: %q", info.PromptQueue)
	}
	if err := c.Query(ctx, `{ version }`, nil, nil); err != nil {
		t.Errorf("old CLI: session not held: %v", err)
	}
	t.Setenv("FAB_TEST_OLD_CLI", "")

	e.mu.Lock()
	e.promptQueues = false
	e.mu.Unlock()
	_, info = hold("old-engine", append(slices.Clone(plain), PromptQueueFlag))
	if info.PromptQueue != ErrNoPromptQueue.Error() {
		t.Errorf("old engine: %q", info.PromptQueue)
	}
	h.Close()
}

// A fab told to stop while it reattaches leaves the holders be: a ^C on a
// slow restart must not end the sessions it was keeping.
func TestReattachCancelledLeavesHolders(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	stateDir := t.TempDir()
	h1 := testHolder(t, e, stateDir)
	if _, err := h1.Session(context.Background(), "ws1"); err != nil {
		t.Fatal(err)
	}
	info, _ := ReadHolderInfo(stateDir, "ws1")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h2 := testHolder(t, e, stateDir)
	if adopted, err := h2.Reattach(ctx); len(adopted) != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("reattached %v, %v", adopted, err)
	}
	if !holderAlive(info.PID, "ws1") {
		t.Error("a cancelled reattach stopped the holder")
	}
	if _, err := ReadHolderInfo(stateDir, "ws1"); err != nil {
		t.Errorf("json: %v", err)
	}
}

// A holder whose fab died while its session was still starting is findable
// (its json has its pid, port 0) and stopped by the next fab: no agent can
// be in it, and nothing else would ever reap it.
func TestReattachStopsStartingHolder(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	stateDir := t.TempDir()
	h := testHolder(t, e, stateDir)
	// As a fab that dies right after starting it would leave it.
	cmd := exec.Command(h.HoldCommand[0], append(h.HoldCommand[1:],
		HoldOptions{Name: "ws1", StateDir: stateDir, Command: append(slices.Clone(h.Command), "slow")}.HoldArgs()...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go cmd.Wait()
	var info HolderInfo
	eventually(t, "a starting json", func() bool {
		var err error
		info, err = ReadHolderInfo(stateDir, "ws1")
		return err == nil
	})
	if info.PID != cmd.Process.Pid || info.Port != 0 {
		t.Fatalf("starting json: %+v", info)
	}
	if adopted, err := h.Reattach(context.Background()); len(adopted) != 0 || err != nil {
		t.Errorf("reattached %v, %v", adopted, err)
	}
	eventually(t, "starting holder stopped", func() bool { return !holderAlive(info.PID, "ws1") })
	if _, err := ReadHolderInfo(stateDir, "ws1"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("json: %v", err)
	}
}

// On start, holders of unknown workstreams, and of workstreams that need no
// session (here: failed with nothing to ask), are released; an active
// workstream's is kept.
func TestOrphanHoldersReaped(t *testing.T) {
	e := newFakeGQL(t, scriptFactory{
		"created": func(s map[string]any) StepResult {
			ws := s["workstream"].(map[string]any)
			if strings.HasPrefix(ws["title"].(string), "idle") {
				ws["phase"] = "failed"
				return StepResult{Transitions: []Transition{{From: "intake", To: "failed"}}}
			}
			return StepResult{}
		},
	})
	st := openTestStore(t)
	stateDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The first fab: steps both workstreams (without starting, so nothing
	// releases), and holds a session for a workstream it has no record of.
	h1 := testHolder(t, e, stateDir)
	r1 := holderRunner(t, e, st, h1, t.TempDir())
	var ids []string
	for _, title := range []string{"idle one", "busy one"} {
		w, _, err := st.CreateWorkstream(ctx, Workstream{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		if err := r1.Drain(ctx, w.ID); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, w.ID)
	}
	idle, busy := ids[0], ids[1]
	if p := phaseOf(t, r1, idle); p != "failed" {
		t.Fatalf("%s in %s", idle, p)
	}
	if _, err := h1.Session(ctx, "ghost"); err != nil {
		t.Fatal(err)
	}
	pids := map[string]int{}
	for _, n := range []string{idle, busy, "ghost"} {
		info, err := ReadHolderInfo(stateDir, n)
		if err != nil {
			t.Fatal(err)
		}
		pids[n] = info.PID
	}

	h2 := testHolder(t, e, stateDir)
	if adopted, _ := h2.Reattach(ctx); len(adopted) != 3 {
		t.Fatalf("reattached %v", adopted)
	}
	r2 := holderRunner(t, e, st, h2, t.TempDir())
	if err := r2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{idle, "ghost"} {
		eventually(t, n+" released", func() bool {
			_, err := os.Stat(holderInfoPath(stateDir, n))
			return errors.Is(err, os.ErrNotExist) && !holderAlive(pids[n], n)
		})
	}
	time.Sleep(100 * time.Millisecond)
	if !h2.Held(busy) || !holderAlive(pids[busy], busy) {
		t.Errorf("%s's session was not kept", busy)
	}
}
