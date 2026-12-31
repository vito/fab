package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeCloudCLI is a dagger CLI at $FAB_TEST_CLI_VERSION. It logs how it is
// called, answers `version`, and opens sessions of the engine at
// $FAB_TEST_CLOUD_URL.
func fakeCloudCLI(args []string) int {
	f, err := os.OpenFile(os.Getenv("FAB_TEST_CLOUD_LOG"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 1
	}
	fmt.Fprintln(f, strings.Join(args, " "))
	f.Close()
	if args[1] == "version" {
		fmt.Printf("version:     %s\ncommit:      0123abcd\ndirty:       no\nplatform:    linux/amd64\n", os.Getenv("FAB_TEST_CLI_VERSION"))
		return 0
	}
	if os.Getenv("FAB_TEST_CLOUD_FAIL") != "" {
		fmt.Fprintln(os.Stderr, "Error: provision engine: quota exceeded")
		return 1
	}
	return fakeSessionMain(os.Getenv("FAB_TEST_CLOUD_URL"), args[1:])
}

// cloudFixture is a runner with two disjoint engines: local, which has the
// control session and every default workstream's, and cloud.
type cloudFixture struct {
	t            *testing.T
	local, cloud *fakeGQL
	st           *Store
	h            *Holder
	r            *Runner
	srv          *httptest.Server
	log          string
	dir          string
	stop         func()
}

// spawns has the created event spawn a builder it doesn't wait on, and a
// steer another one, so nothing settles by itself.
func spawns(prefix string) scriptFactory {
	n := 0
	spawn := func(s map[string]any) StepResult {
		n++
		s["agents"] = []map[string]string{{"handle": fmt.Sprintf("%s%d", prefix, n), "role": "builder"}}
		return StepResult{}
	}
	return scriptFactory{"created": spawn, "steer": spawn}
}

func newCloudFixture(t *testing.T, cloud Factory) *cloudFixture {
	f := &cloudFixture{t: t, local: newFakeGQL(t, spawns("L")), cloud: newFakeGQL(t, cloud), st: openTestStore(t), dir: t.TempDir()}
	f.cloud.version = "v1.0.1"
	f.log = filepath.Join(f.dir, "cli.log")
	t.Setenv("FAB_TEST_CLOUD_LOG", f.log)
	t.Setenv("FAB_TEST_CLOUD_URL", f.cloud.srv.URL)
	t.Setenv("FAB_TEST_CLI_VERSION", "v1.0.1")
	t.Setenv("FAB_TEST_CLOUD_FAIL", "")
	f.configure("v1.0.1")
	f.start()
	t.Cleanup(func() { f.stop() })
	return f
}

func (f *cloudFixture) configure(version string) {
	exe, _ := os.Executable()
	cfg := fmt.Sprintf("[cloud_engine]\nversion = %q\ncli = %q\n", version, exe)
	if err := os.WriteFile(filepath.Join(f.dir, "fab.toml"), []byte(cfg), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// start is a fab serve: it reattaches to what an earlier one left.
func (f *cloudFixture) start() {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	f.h = testHolder(f.t, f.local, filepath.Join(f.dir, "sessions"))
	rules := &PromptRules{Path: filepath.Join(f.dir, "fab.toml")}
	f.h.Cloud = &CloudPlacement{Store: f.st, Rules: rules}
	if _, err := f.h.Reattach(ctx); err != nil {
		f.t.Fatal(err)
	}
	f.r = holderRunner(f.t, f.local, f.st, f.h, f.t.TempDir())
	f.r.Agents = &EngineAgents{Sessions: f.r.Sessions, Store: f.st}
	f.r.Rules = rules
	f.r.PollInterval = 20 * time.Millisecond
	if err := f.r.Start(ctx); err != nil {
		f.t.Fatal(err)
	}
	f.srv = httptest.NewServer(Handler(f.st, f.r))
	f.stop = func() {
		cancel()
		f.r.Stop(5 * time.Second)
		f.srv.Close()
	}
}

// opened is how often the CLI was told to open a session.
func (f *cloudFixture) opened() int {
	raw, _ := os.ReadFile(f.log)
	return strings.Count(string(raw), " session ")
}

func (f *cloudFixture) startWS(path, engine string) {
	f.t.Helper()
	call(f.t, f.srv, "POST", "/v1/workstreams", map[string]any{"title": path, "path": path, "engine": engine}, 201, nil)
}

type cloudDetail struct {
	wsDetail
	Sessions          []WSSession
	EngineUnavailable string
}

func (f *cloudFixture) detail(ws string) (d cloudDetail) {
	f.t.Helper()
	call(f.t, f.srv, "GET", "/v1/workstreams/"+ws, nil, 200, &d)
	return d
}

// unavailable waits for ws to say it needs the owner, and why.
func (f *cloudFixture) unavailable(ws string) string {
	f.t.Helper()
	eventually(f.t, ws+" to need an engine", func() bool { d := f.detail(ws); return d.EngineUnavailable != "" && d.Workstream.Error != "" })
	return f.detail(ws).EngineUnavailable
}

// about counts what e was asked about handle.
func about(e *fakeGQL, handle string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, c := range e.calls {
		if c.Vars["h"] == handle || strings.Contains(c.Query, `"`+handle+`"`) {
			n++
		}
	}
	return n
}

func (f *cloudFixture) agent(ws string, n int) string {
	f.t.Helper()
	eventually(f.t, ws+"'s agent", func() bool { return len(f.detail(ws).Agents) == n })
	return f.detail(ws).Agents[n-1].Handle
}

func postAs(t *testing.T, srv *httptest.Server, path string, header map[string]string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// One workstream on each engine, at once. The fakes answer for any handle, as
// if both engines had an agent of the same name, so only where fab asked says
// whether it asked the right one.
func TestCloudWorkstream(t *testing.T) {
	f := newCloudFixture(t, spawns("C"))
	f.startWS("here", "default")
	f.startWS("there", "cloud")
	here, there := f.agent("here", 1), f.agent("there", 1)
	if here != "L1" || there != "C1" {
		t.Fatalf("agents %s and %s: not on their own engines", here, there)
	}
	exe, _ := os.Executable()
	d := f.detail("there")
	if d.Workstream.Engine != "cloud" || d.Workstream.EnginePin != "v1.0.1" || d.Session != "held" || len(d.Sessions) != 1 || d.EngineUnavailable != "" ||
		d.Sessions[0].Engine == nil || *d.Sessions[0].Engine != (SessionEngine{Pin: "v1.0.1", Version: "v1.0.1", Name: "v1.0.1-engine"}) {
		t.Errorf("cloud workstream: %+v, sessions %+v", d.Workstream, d.Sessions)
	}
	if d := f.detail("here"); d.Workstream.Engine != "" || d.Sessions[0].Engine != nil {
		t.Errorf("default workstream: %+v, sessions %+v", d.Workstream, d.Sessions)
	}

	// Everything an owner or chief does to an agent goes to its engine.
	for _, h := range []string{here, there} {
		var got struct{ Live struct{ State string } }
		for _, verb := range []string{"pause", "resume"} {
			call(t, f.srv, "POST", "/v1/agents/"+h+"/"+verb, map[string]any{}, 200, nil)
		}
		call(t, f.srv, "POST", "/v1/agents/"+h+"/send", map[string]any{"text": "hello"}, 200, nil)
		call(t, f.srv, "GET", "/v1/agents/"+h, nil, 200, &got)
		if got.Live.State == "" {
			t.Errorf("%s has no live state", h)
		}
	}
	if n := about(f.local, there) + about(f.cloud, here); n != 0 {
		t.Errorf("%d queries went to the other engine", n)
	}

	// A restart reattaches to both.
	f.stop()
	f.start()
	if held := f.h.HeldNames(); !slices.Equal(held, []string{"here", "there"}) {
		t.Fatalf("held after the restart: %v", held)
	}
	call(t, f.srv, "POST", "/v1/workstreams/there/steer", map[string]any{"text": "go"}, 202, nil)
	there = f.agent("there", 2)
	if n := f.opened(); there != "C2" || n != 1 {
		t.Fatalf("after the restart: agent %s, %d engines opened; want C2 and 1", there, n)
	}

	// The holder dies. Reading its agents, sending to them and waiting on
	// them neither asks another engine nor opens one.
	if conv, err := f.r.Agents.Conversation(t.Context(), there); err != nil {
		t.Fatal(err)
	} else if err := f.st.SaveConversation(t.Context(), there, conv); err != nil {
		t.Fatal(err)
	}
	_, info, _ := f.h.HeldSession("there")
	syscall.Kill(-info.PID, syscall.SIGKILL)
	eventually(t, "the loss seen", func() bool { a, _ := f.st.Agent(t.Context(), there); return a.State == "LOST" })
	// With nothing queued, too: the ticks will replace its builder.
	eventually(t, "the page to say so", func() bool { return f.detail("there").EngineUnavailable == engineLost })
	var got struct {
		Live     struct{ Error string }
		Messages []AgentMessage
	}
	call(t, f.srv, "GET", "/v1/agents/"+there, nil, 200, &got)
	if !strings.Contains(got.Live.Error, "session has ended") || len(got.Messages) == 0 {
		t.Errorf("a lost agent reads %+v", got)
	}
	if code := postAs(t, f.srv, "/v1/agents/"+there+"/pause", nil); code < 400 {
		t.Errorf("pausing a lost agent: %d", code)
	}
	if _, err := f.r.Agents.Wait(t.Context(), there); !errors.As(err, new(GraphQLErrors)) {
		t.Errorf("waiting on a lost agent: %v; want a final error", err)
	}

	// Its next step doesn't open another either, however often it is asked.
	for range 3 {
		call(t, f.srv, "POST", "/v1/workstreams/there/tick", nil, 202, nil)
		if why := f.unavailable("there"); why != engineLost {
			t.Errorf("unavailable: %q", why)
		}
	}
	if n := f.opened(); n != 1 {
		t.Fatalf("%d engines opened without the owner", n)
	}
	if code := postAs(t, f.srv, "/v1/workstreams/there/engine", map[string]string{"X-Fab-Client": "chief"}); code != 403 {
		t.Errorf("a chief opening one: %d", code)
	}
	call(t, f.srv, "POST", "/v1/workstreams/there/engine", map[string]any{}, 202, nil)
	eventually(t, "the ticks stepped", func() bool { p, _ := f.st.PendingEvents(t.Context(), "there"); return len(p) == 0 })
	if d := f.detail("there"); f.opened() != 2 || d.EngineUnavailable != "" || d.Workstream.Error != "" || d.Session != "held" {
		t.Errorf("after opening another: %d opened, %+v", f.opened(), d.Workstream)
	}
	for _, ws := range []string{"here", "there"} {
		if code := postAs(t, f.srv, "/v1/workstreams/"+ws+"/engine", nil); code != 409 {
			t.Errorf("opening an engine for %s, which needs none: %d", ws, code)
		}
	}
	if n := about(f.local, "C1") + about(f.local, "C2") + f.local.callsTo("there", ""); n != 0 {
		t.Errorf("%d queries about the Cloud workstream went to the local engine", n)
	}
	raw, _ := os.ReadFile(f.log)
	want := "--x-release=v1.0.1 version\n--x-release=v1.0.1 session --engine=cloud --load-workspace-modules --prompt-queue\n"
	if string(raw) != want+want {
		t.Errorf("the CLI %s was called:\n%s", exe, raw)
	}
}

// However an engine fails to open, no agent starts anywhere, and only the
// owner has it tried again.
func TestCloudEngineDoesNotOpen(t *testing.T) {
	for name, c := range map[string]struct {
		env    map[string]string
		engine string
		opened int
		why    string
	}{
		"no such CLI":  {env: map[string]string{"FAB_TEST_CLI_VERSION": "v1.0.0"}, opened: 0, why: "the CLI is v1.0.0"},
		"no engine":    {env: map[string]string{"FAB_TEST_CLOUD_FAIL": "1"}, opened: 1, why: "quota exceeded"},
		"other engine": {engine: "v1.0.2", opened: 1, why: "the Cloud engine is v1.0.2"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCloudFixture(t, spawns("C"))
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			if c.engine != "" {
				f.cloud.version = c.engine
			}
			f.startWS("there", "cloud")
			if why := f.unavailable("there"); !strings.Contains(why, c.why) {
				t.Errorf("unavailable: %q; want %q", why, c.why)
			}
			time.Sleep(200 * time.Millisecond) // many retry delays
			if n := f.opened(); n != c.opened {
				t.Errorf("%d tries to open one; want %d", n, c.opened)
			}
			if n := f.cloud.callsTo("there", "step(") + f.local.callsTo("there", ""); n != 0 || f.h.Held("there") {
				t.Errorf("%d steps or local queries, held: %v", n, f.h.Held("there"))
			}
			// It still waits for the owner after a restart.
			f.stop()
			f.start()
			if why := f.unavailable("there"); !strings.Contains(why, c.why) || f.opened() != c.opened {
				t.Errorf("after a restart: %q, %d tries", why, f.opened())
			}

			f.stop() // the fake's version isn't to change under a query
			t.Setenv("FAB_TEST_CLI_VERSION", "v1.0.1")
			t.Setenv("FAB_TEST_CLOUD_FAIL", "")
			f.cloud.version = "v1.0.1"
			f.start()
			f.unavailable("there")
			call(t, f.srv, "POST", "/v1/workstreams/there/engine", map[string]any{}, 202, nil)
			if h := f.agent("there", 1); h != "C1" || f.opened() != c.opened+1 {
				t.Errorf("agent %s after %d tries", h, f.opened())
			}
		})
	}
}

// Finished work gives its engine back. Reading it, or a housekeeping step,
// opens none; later work opens another, of the version it started with.
func TestCloudEngineReleased(t *testing.T) {
	cloud := spawns("C")
	cloud["created"] = func(s map[string]any) StepResult {
		s["workstream"].(map[string]any)["phase"] = "failed" // with nothing to ask: idle
		return StepResult{Transitions: []Transition{{From: "intake", To: "failed"}}}
	}
	steer := cloud["steer"]
	cloud["steer"] = func(s map[string]any) StepResult {
		s["workstream"].(map[string]any)["phase"] = "build"
		res := steer(s)
		res.Transitions = []Transition{{From: "failed", To: "build"}}
		return res
	}
	f := newCloudFixture(t, cloud)
	f.startWS("there", "cloud")
	eventually(t, "released", func() bool {
		d := f.detail("there")
		return len(d.Sessions) == 1 && d.Sessions[0].EndedAt != nil && d.Session == "released"
	})
	if d := f.detail("there"); d.EngineUnavailable != "" || d.Workstream.Error != "" {
		t.Errorf("released: %q, %+v", d.EngineUnavailable, d.Workstream)
	}
	ctx := t.Context()
	if _, err := f.h.Session(WithHousekeeping(ctx), "there"); err != nil {
		t.Fatal(err)
	}
	if _, info, held := f.h.HeldSession("there"); !held || !info.Housekeeping || info.Engine != nil || f.opened() != 1 {
		t.Fatalf("housekeeping: %+v, held %v, %d engines opened; want the local one", info, held, f.opened())
	}
	// Its own work doesn't run in that session.
	f.configure("v1.0.2")
	call(t, f.srv, "POST", "/v1/workstreams/there/steer", map[string]any{"text": "go"}, 202, nil)
	if h := f.agent("there", 1); h != "C1" || f.opened() != 2 {
		t.Errorf("agent %s, %d engines opened", h, f.opened())
	}
	if _, info, _ := f.h.HeldSession("there"); info.Engine == nil || info.Engine.Pin != "v1.0.1" {
		t.Errorf("reopened as %+v; want the version it started with", info.Engine)
	}
	if n := f.local.callsTo("there", "step("); n != 0 {
		t.Errorf("%d steps ran locally", n)
	}
	// Nor does a direct request for one.
	f.h.Release("there")
	if err := f.st.allowEngine(ctx, "there"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.Session(WithHousekeeping(ctx), "there"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.Session(ctx, "there"); err != nil {
		t.Fatal(err)
	}
	if _, info, _ := f.h.HeldSession("there"); info.Engine == nil {
		t.Errorf("work got the housekeeping session: %+v", info)
	}
}

// What picks the local engine or CLI doesn't reach the Cloud CLI, which is
// told to leave the local engine alone.
func TestCloudSessionEnv(t *testing.T) {
	f := newCloudFixture(t, spawns("C"))
	dump := filepath.Join(t.TempDir(), "env")
	t.Setenv("FAB_TEST_ENV_DUMP", dump)
	for _, k := range append(slices.Clone(engineSelectors), "DAGGER_SESSION_PORT", "TRACEPARENT", "OTEL_TRACES_EXPORTER") {
		t.Setenv(k, "dev-engine")
	}
	t.Setenv("DAGGER_CLOUD_TOKEN", "kept")
	f.startWS("there", "cloud")
	f.agent("there", 1)
	raw, err := os.ReadFile(dump + ".session")
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Split(string(raw), "\n")
	if strings.Contains(string(raw), "dev-engine") {
		t.Errorf("a local selector reached the Cloud CLI: %v", env)
	}
	if !slices.Contains(env, "DAGGER_LEAVE_OLD_ENGINE=1") || !slices.Contains(env, "DAGGER_CLOUD_TOKEN=kept") {
		t.Errorf("env %v", env)
	}
}

func TestCloudEngineConfig(t *testing.T) {
	sha := strings.Repeat("0123456789", 4)
	for in, want := range map[string]string{
		`version = "v1.0.1"`:                            "",
		`version = "` + sha + `"`:                       "",
		"version = \"v1.0.1\"\ncli = \"/opt/x/dagger\"": "",
		`version = "main"`:                              "not a stable release",
		`version = "1.0.1"`:                             "not a stable release",
		`version = "v1.0.2-rc.1"`:                       "not a stable release",
		`version = "0123abcd"`:                          "not a stable release",
		`version = "v1.0.1 --engine=x"`:                 "not a stable release",
		`cli = "dagger"`:                                "not a stable release",
		"version = \"v1.0.1\"\ncli = \"./dagger\"":      "absolute path",
		"version = \"v1.0.1\"\ncli = \"--help\"":        "absolute path",
		"version = \"v1.0.1\"\ncommand = \"x\"":         "unknown setting",
	} {
		_, err := parseFabConfig([]byte("[cloud_engine]\n" + in))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v; want %q", in, err, want)
		}
	}
	if cfg, err := parseFabConfig([]byte(DefaultFabTOML)); err != nil || cfg.CloudEngine.Version != "" {
		t.Errorf("by default: %+v, %v", cfg.CloudEngine, err)
	}
	for _, c := range []struct {
		version, pin string
		want         bool
	}{
		{"v1.0.1", "v1.0.1", true},
		{"v1.0.1+01234567", "v1.0.1", true},
		{"v1.0.1+01234567.dirty", "v1.0.1", false},
		{"v1.0.2", "v1.0.1", false},
		{"v1.0.2+01234567", sha, true},
		{"v1.0.2+01234567.dirty", sha, false},
		{"v1.0.2+unknown", sha, false},
		{"v1.0.2", sha, false},
	} {
		if got := matchesPin(c.version, c.pin); got != c.want {
			t.Errorf("%s is %s: %v", c.version, c.pin, got)
		}
	}
}

func TestStartOnCloud(t *testing.T) {
	f := newCloudFixture(t, spawns("C"))
	var settings struct{ CloudEngine map[string]string }
	call(t, f.srv, "GET", "/v1/settings", nil, 200, &settings)
	if settings.CloudEngine["version"] != "v1.0.1" {
		t.Errorf("settings: %v", settings.CloudEngine)
	}
	call(t, f.srv, "POST", "/v1/workstreams", map[string]any{"title": "x", "engine": "tcp://elsewhere"}, 400, nil)
	chief := withActor(t.Context(), chiefActor{reason: "it would be faster"})
	if _, err := f.r.Create(chief, Workstream{ID: "a/b", Title: "x", Engine: "cloud"}); !errors.As(err, new(errNotAllowed)) {
		t.Errorf("on a chief's own decision: %v", err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "fab.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	call(t, f.srv, "POST", "/v1/workstreams", map[string]any{"title": "x", "engine": "cloud"}, 400, nil)
	settings.CloudEngine = nil
	call(t, f.srv, "GET", "/v1/settings", nil, 200, &settings)
	if !strings.Contains(settings.CloudEngine["error"], "[cloud_engine]") {
		t.Errorf("settings: %v", settings.CloudEngine)
	}
	if all, _ := f.st.Workstreams(t.Context()); len(all) != 0 || f.opened() != 0 {
		t.Errorf("%d workstreams and %d engines after refusals", len(all), f.opened())
	}
}

// Two engines can give out one handle. The second workstream to name it is
// refused, not given the first one's agent.
func TestForeignAgentRefused(t *testing.T) {
	st := openTestStore(t)
	ctx := t.Context()
	step := func(ws string, res StepResult) error {
		w, ev, err := st.CreateWorkstream(ctx, Workstream{ID: ws, Title: ws})
		if err != nil {
			t.Fatal(err)
		}
		state := InitialState(w)
		if len(res.Waits) == 0 {
			state["agents"] = []map[string]string{{"handle": "A1", "role": "builder"}}
		}
		res.State, _ = json.Marshal(state)
		return st.ApplyStep(ctx, ev, nil, res, nil)
	}
	if err := step("first", StepResult{}); err != nil {
		t.Fatal(err)
	}
	for ws, res := range map[string]StepResult{"listed": {}, "waited": {Waits: []Wait{{Agent: "A1"}}}} {
		if err := step(ws, res); !errors.Is(err, errForeignAgent) {
			t.Errorf("%s: %v", ws, err)
		}
	}
	if a, err := st.Agent(ctx, "A1"); err != nil || a.WS != "first" || a.Waiting {
		t.Errorf("A1 is %+v, %v", a, err)
	}
}

// A port outlives its session: the next one on it, for any workstream, gets a
// tunnel of its own.
func TestFabTunnelPerSession(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, _, _ := r.BasicAuth()
		fmt.Fprintf(w, `{"data":{"host":{"service":{"id":%q}}}}`, "service of "+token)
	}))
	defer srv.Close()
	f := &EngineFactory{FabPort: 7070}
	for _, token := range []string{"a", "b", "a"} {
		id, err := f.fab(t.Context(), &Client{BaseURL: srv.URL, Token: token})
		if err != nil || id != "service of "+token {
			t.Errorf("session %s got %q, %v", token, id, err)
		}
	}
}
