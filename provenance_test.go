package fab

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// provenanceRunner is a test runner linking to Cloud org "acme".
func provenanceRunner(t *testing.T, e *fakeGQL) (*Runner, context.Context) {
	r, ctx := newTestRunner(t, e)
	cfg := filepath.Join(t.TempDir(), "fab.toml")
	os.WriteFile(cfg, []byte("[cloud]\norg = \"acme\"\n"), 0o644)
	r.Cloud = &CloudConfig{Path: cfg}
	r.ControlTrace = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
	return r, ctx
}

// stepProvenances are the provenance arguments ws's steps got, in order.
func (e *fakeGQL) stepProvenances(t *testing.T, ws string) []map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []map[string]any
	for _, c := range e.calls {
		if c.Session != ws || !strings.Contains(c.Query, "step(") {
			continue
		}
		raw, ok := c.Vars["provenance"].(string)
		if !ok {
			out = append(out, nil)
			continue
		}
		var p map[string]any
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatalf("provenance %q: %v", raw, err)
		}
		out = append(out, p)
	}
	return out
}

// Every workstream session's trace is kept (sessions are released and
// reopened), agents live in the trace of the session that spawned them,
// feed entries say where they happened, and each step gets the provenance
// as the agreed JSON.
func TestOwnerActionSession(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := provenanceRunner(t, e)
	sessions := &ControlSessions{Control: e.client("server"), Sessions: e}
	r.Sessions = sessions
	r.Factory = &EngineFactory{Sessions: sessions}
	r.Agents = &EngineAgents{Sessions: sessions, Store: r.Store}
	w, err := r.Create(ctx, Workstream{ID: "control", Title: "Control", Repo: "o/r"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Drain(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	agents, err := r.Store.Agents(ctx, w.ID)
	if err != nil || len(agents) == 0 || !e.Held(w.ID) {
		t.Fatal(agents, err)
	}
	a := agents[0]
	for _, trace := range []string{a.TraceID, r.ControlTrace} {
		if _, err := r.Send(ctx, a.Handle, "message", false); err != nil {
			t.Fatal(err)
		}
		if _, err := r.PauseAgent(ctx, a.Handle); err != nil {
			t.Fatal(err)
		}
		entries, _ := r.Store.Feed(ctx, w.ID, 0, 1000)
		for _, typ := range []string{"agent.sent", "agent.paused"} {
			got := ""
			for _, entry := range entries {
				if entry.Type == typ {
					got = entry.TraceID
				}
			}
			if got != trace || trace == "" {
				t.Fatalf("%s in %q not %q", typ, got, trace)
			}
		}
		e.Release(w.ID)
	}
	for _, session := range []string{"control", "server"} {
		if e.callsTo(session, "pause(") != 1 {
			t.Errorf("wrong pause route: %s", session)
		}
	}
}

func TestAgentRouteLookupFailure(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := provenanceRunner(t, e)
	w, err := r.Create(ctx, Workstream{Title: "Probe", Repo: "o/r"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Drain(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	rows, err := r.Store.Agents(ctx, w.ID)
	if err != nil || len(rows) == 0 {
		t.Fatal(rows, err)
	}
	h := rows[0].Handle
	// Fail only the routing read, not the runner's own agent checks.
	bad := openTestStore(t)
	if _, err := bad.db.Exec(`DROP TABLE agents`); err != nil {
		t.Fatal(err)
	}
	a := &EngineAgents{Store: bad, Sessions: &ControlSessions{Sessions: e, Control: e.client("server")}}
	r.Agents = a
	check := func(err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "no such table") {
			t.Errorf("expected retryable ledger error, got %v", err)
		}
	}
	_, err = a.State(ctx, h)
	check(err)
	_, err = a.Wait(ctx, h)
	check(err)
	_, err = r.PauseAgent(ctx, h)
	check(err)
	_, err = r.Send(ctx, h, "test", false)
	check(err)
	if n := e.callsTo("server", "agent("); n != 0 {
		t.Fatalf("sent %d queries to control after failed lookup", n)
	}
	a.Store = r.Store
	if _, err := a.State(ctx, h); err != nil || e.callsTo("server", "agent(") != 0 {
		t.Fatal("holder lookup did not recover", err)
	}
	_, _ = a.State(ctx, "unregistered")
	if e.callsTo("server", "agent(") != 1 {
		t.Fatal("unknown handle did not fall back to control")
	}
}

func TestProvenance(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{MergeAfter: time.Hour})
	r, ctx := provenanceRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	r.Answer(ctx, w.ID+":Q-1", "B")
	eventually(t, "delivered and released", func() bool {
		return phaseOf(t, r, w.ID) == "deliver" && e.count(&e.released, w.ID) == 1 && !e.Held(w.ID)
	})
	first := fakeTraceID(w.ID, -1)
	sessions, _ := r.Store.WSSessions(ctx, w.ID)
	if len(sessions) != 1 || sessions[0].TraceID != first || sessions[0].EndedAt == nil {
		t.Fatalf("sessions %+v; want one, %s, ended", sessions, first)
	}
	agents, _ := r.Store.Agents(ctx, w.ID)
	for _, a := range agents {
		if a.TraceID != first {
			t.Errorf("agent %s in trace %q; want %s", a.Handle, a.TraceID, first)
		}
	}

	// A steer reopens the session: a second trace, kept beside the first.
	r.Steer(ctx, w.ID, "more")
	eventually(t, "delivered again", func() bool {
		return e.stepsIn(w.ID, "steer") == 1 && phaseOf(t, r, w.ID) == "deliver" && !e.Held(w.ID)
	})
	sessions, _ = r.Store.WSSessions(ctx, w.ID)
	if len(sessions) != 2 || sessions[1].TraceID == first || sessions[1].TraceID == "" {
		t.Fatalf("sessions %+v; want a second trace", sessions)
	}
	second := sessions[1].TraceID

	// A message you send goes from fab's own session.
	builder := ""
	agents, _ = r.Store.Agents(ctx, w.ID)
	for _, a := range agents {
		if a.Role == "builder" && a.TraceID == second {
			builder = a.Handle
		}
	}
	if builder == "" {
		t.Fatalf("no builder in the second trace: %+v", agents)
	}
	if _, err := r.Send(ctx, builder, "hi", false); err != nil {
		t.Fatal(err)
	}

	feed, _ := r.Store.Feed(ctx, w.ID, 0, 1000)
	where := map[string]map[string]bool{}
	for _, f := range feed {
		if where[f.Type] == nil {
			where[f.Type] = map[string]bool{}
		}
		where[f.Type][f.TraceID] = true
	}
	for typ, want := range map[string][]string{
		"agent.added":  {first, second},
		"report.added": {first, second},
		"transition":   {first, second},
		"agent.state":  {first, second},
		"agent.sent":   {first, second, r.ControlTrace}, // the factory's sends, and yours
	} {
		for _, tr := range want {
			if !where[typ][tr] {
				t.Errorf("no %s entry in trace %s: %v", typ, tr, where[typ])
			}
		}
	}

	// The last step's provenance: both traces, every agent, Cloud links,
	// and never a link to fab.
	provs := e.stepProvenances(t, w.ID)
	if len(provs) == 0 || provs[len(provs)-1] == nil {
		t.Fatalf("steps got no provenance: %v", provs)
	}
	p := provs[len(provs)-1]
	if fab, ok := p["fabUrl"]; !ok || fab != nil {
		t.Errorf("fabUrl %v (present: %v); want null", fab, ok)
	}
	if c, _ := p["cloud"].(map[string]any); c["org"] != "acme" || c["url"] != DefaultCloudURL {
		t.Errorf("cloud %v", p["cloud"])
	}
	traces, _ := p["traces"].([]any)
	if len(traces) != 2 {
		t.Fatalf("traces %v; want 2", traces)
	}
	for i, tr := range []string{first, second} {
		got := traces[i].(map[string]any)
		if got["traceId"] != tr || got["url"] != "https://dagger.cloud/acme/traces/"+tr || got["title"] != "fab: "+w.ID || got["startedAt"] == nil {
			t.Errorf("trace %d: %v", i, got)
		}
	}
	pa, _ := p["agents"].([]any)
	if len(pa) != len(agents) {
		t.Errorf("provenance agents %v; want %d", pa, len(agents))
	}
	for _, a := range pa {
		a := a.(map[string]any)
		if a["handle"] == "" || a["role"] == "" || a["url"] != "https://dagger.cloud/acme/traces/"+a["traceId"].(string) {
			t.Errorf("agent %v", a)
		}
		if _, ok := a["spanId"]; ok {
			t.Errorf("agent %v has a span the engine never gave", a)
		}
	}

	// The API serves it: the workstream with its sessions and the Cloud
	// org, and the provenance the next step gets.
	srv := httptest.NewServer(Handler(r.Store, r))
	defer srv.Close()
	var got struct {
		Cloud    *CloudLinks
		Sessions []WSSession
		FabTrace string
		Log      []FeedEntry
	}
	getJSON(t, srv.URL+"/v1/workstreams/"+w.ID, &got)
	if got.Cloud == nil || got.Cloud.Org != "acme" || len(got.Sessions) != 2 || got.FabTrace != r.ControlTrace {
		t.Errorf("workstream provenance: %+v", got)
	}
	var prov Provenance
	getJSON(t, srv.URL+"/v1/workstreams/"+w.ID+"/provenance", &prov)
	if len(prov.Traces) != 2 || len(prov.Agents) != len(agents) || prov.FabURL != nil {
		t.Errorf("GET provenance: %+v", prov)
	}
}

func getJSON(t *testing.T, url string, dest any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %s", url, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(dest); err != nil {
		t.Fatal(err)
	}
}

// Without a Cloud org the engine can't name a session's trace
// (cloud.traceUrl fails): fab finds it in the engine's archives, by the
// title the holder gave it.
func TestSessionTraceFromArchives(t *testing.T) {
	st := openTestStore(t)
	ctx := t.Context()
	w, ev, _ := st.CreateWorkstream(ctx, Workstream{Title: "x"})
	t0 := time.Now().UTC().Add(-3 * time.Hour)
	// Two sessions of x, neither named by its holder; a step in the second
	// spawned B2.
	st.NoteSession(ctx, w.ID, HolderInfo{PID: 1, Started: t0})
	st.NoteSession(ctx, w.ID, HolderInfo{PID: 2, Started: t0.Add(time.Hour)})
	state, _ := json.Marshal(map[string]any{"schema": 1, "workstream": map[string]any{"id": w.ID, "phase": "intake"},
		"agents": []map[string]string{{"handle": "B2", "role": "builder"}}})
	if err := st.ApplyStep(ctx, ev, nil, StepResult{State: state}, nil); err != nil {
		t.Fatal(err)
	}
	ended := t0.Add(2 * time.Hour)
	archives := []Manifest{
		{TraceID: "older0older0older0older0older0ol", Title: "fab: " + w.ID, StartedAt: t0.Add(-2 * time.Hour), ClosedAt: &ended}, // before fab recorded sessions
		{TraceID: "second0second0second0second0sec", Title: "fab: " + w.ID, StartedAt: t0.Add(55 * time.Minute), ClosedAt: &ended},
		{TraceID: "other0other0other0other0other0ot", Title: "fab: y", StartedAt: t0.Add(58 * time.Minute)},
		{TraceID: "later0later0later0later0later0la", Title: "fab: " + w.ID, StartedAt: t0.Add(3 * time.Hour)},
	}
	st.Sync(ctx, archives, "", time.Now())
	// The second session is still held, so it isn't named yet; the first's
	// archive isn't listed, and an older one isn't its.
	if n, err := st.FillSessionTraces(ctx); err != nil || n != 0 {
		t.Fatalf("named %d sessions: %v", n, err)
	}
	st.EndSessions(ctx, w.ID)
	archives = append(archives, Manifest{TraceID: "first0first0first0first0first0fi", Title: "fab: " + w.ID, StartedAt: t0.Add(-5 * time.Minute), ClosedAt: &ended})
	if _, err := st.Sync(ctx, archives, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, err := st.FillSessionTraces(ctx); err != nil || n != 2 {
		t.Fatalf("named %d sessions: %v", n, err)
	}
	sessions, _ := st.WSSessions(ctx, w.ID)
	if len(sessions) != 2 || sessions[0].TraceID != "first0first0first0first0first0fi" || sessions[1].TraceID != "second0second0second0second0sec" {
		t.Errorf("sessions %+v", sessions)
	}
	if a, _ := st.Agent(ctx, "B2"); a.TraceID != "second0second0second0second0sec" {
		t.Errorf("B2 in trace %q", a.TraceID)
	}
	feed, _ := st.Feed(ctx, w.ID, 0, 100)
	for _, f := range feed {
		if f.Type == "agent.added" && f.TraceID != "second0second0second0second0sec" {
			t.Errorf("agent.added in trace %q", f.TraceID)
		}
		if f.Type == "workstream.created" && f.TraceID != "" {
			t.Errorf("workstream.created in trace %q", f.TraceID)
		}
	}
}

// A session that ended with no fab to release it (--stop-holders, a dead
// holder) is recorded as ended once fab sees it isn't held; one recorded
// while fab looked is left be.
func TestEndGoneSessions(t *testing.T) {
	st := openTestStore(t)
	ctx := t.Context()
	t0 := time.Now().UTC()
	st.NoteSession(ctx, "a", HolderInfo{PID: 1, Started: t0})
	st.NoteSession(ctx, "b", HolderInfo{PID: 2, Started: t0})
	err := st.EndSessionsExcept(ctx, func() []string {
		// Recorded meanwhile, so held before.
		st.NoteSession(ctx, "c", HolderInfo{PID: 3, Started: t0})
		return []string{"a"}
	})
	if err != nil {
		t.Fatal(err)
	}
	all, _ := st.WSSessions(ctx, "")
	for _, s := range all {
		if (s.EndedAt != nil) != (s.WS == "b") {
			t.Errorf("session of %s ended: %v", s.WS, s.EndedAt)
		}
	}
}

// A held session may run a factory from before step(provenance:): the
// step is taken without it, and it isn't offered again in that session.
func TestProvenanceOldFactory(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{MergeAfter: time.Hour})
	e.oldFactory = true
	r, ctx := provenanceRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	if e.stepsIn(w.ID, "created") != 2 {
		t.Errorf("created stepped %d times; want 2 (refused with provenance, then without)", e.stepsIn(w.ID, "created"))
	}
	with := 0
	for _, p := range e.stepProvenances(t, w.ID) {
		if p != nil {
			with++
		}
	}
	if with != 1 {
		t.Errorf("%d steps offered provenance; want 1", with)
	}
}

// A step's agents list (the gate's sub-agents, say) is recorded: named
// with their gate round, in the session's trace, and in the provenance.
func TestStepResultAgents(t *testing.T) {
	e := newFakeGQL(t, scriptFactory{
		"created": func(s map[string]any) StepResult {
			s["round"] = map[string]int{"build": 0, "gate": 2}
			return StepResult{Agents: []StepAgent{
				{Handle: "F1", Name: "finder-general", Role: "gate"},
				{Handle: "E1", Name: "r2/editor", Role: "gate"},
				{Handle: "X1", Name: "helper", Role: "weird"},
			}}
		},
	})
	r, ctx := provenanceRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x"})
	eventually(t, "the agents recorded", func() bool { a, _ := r.Store.Agents(ctx, w.ID); return len(a) == 3 })
	trace := fakeTraceID(w.ID, -1)
	want := map[string]string{"F1": "r2/finder-general", "E1": "r2/editor", "X1": "helper"}
	agents, _ := r.Store.Agents(ctx, w.ID)
	for _, a := range agents {
		if a.Name != want[a.Handle] || a.TraceID != trace || a.Waiting {
			t.Errorf("agent %+v; want %q in %s, not waited on", a, want[a.Handle], trace)
		}
	}
	p, err := r.Provenance(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{}
	for _, a := range p.Agents {
		roles[a.Handle] = a.Role + " " + a.Name
	}
	if roles["F1"] != "gate r2/finder-general" || roles["X1"] != "other helper" {
		t.Errorf("provenance agents %v", roles)
	}
}
