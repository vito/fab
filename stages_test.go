package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCheckStages(t *testing.T) {
	for in, want := range map[string]string{
		"":                   "build gate deliver",
		"deliver gate build": "build gate deliver",
		"build gate":         "build gate",
		"build":              "build",
		"gate":               "gate",
	} {
		if got, err := checkStages(strings.Fields(in)); err != nil || strings.Join(got, " ") != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"deliver", "build deliver", "gate deliver", "build ship"} {
		if got, err := checkStages(strings.Fields(in)); err == nil {
			t.Errorf("%q accepted as %v", in, got)
		}
	}
}

// demoRunner drives the demo factory without an engine. Its builder works
// until settle is called.
func demoRunner(t *testing.T) (r *Runner, srv *httptest.Server, settle func()) {
	t.Helper()
	r, ctx := newTestRunner(t, newFakeGQL(t, DemoFactory{}))
	agents := &DemoAgents{Settle: time.Hour, Clock: &DemoClock{}}
	r.Factory, r.Agents, r.Sessions = DemoFactory{Agents: agents}, agents, NoSessions{}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv = httptest.NewServer(Handler(r.Store, r))
	t.Cleanup(srv.Close)
	return r, srv, func() {
		agents.mu.Lock()
		agents.Settle = 0 // the reviewer, too
		agents.mu.Unlock()
		rows, _ := r.Store.WaitingAgents(ctx)
		for _, a := range rows {
			agents.Clock.Settle(a.Handle)
		}
	}
}

// The main case: all stages at Start, then Gate and Deliver turned off
// while the builder works. Nothing disturbs it, and its submission ends
// the workstream.
func TestStagesChangedMidBuild(t *testing.T) {
	r, srv, settle := demoRunner(t)
	ctx := t.Context()
	const ws = "atlas/restack"
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"path": ws, "title": "Restack", "brief": "a stack", "repo": "sample/atlas"}, 201, nil)
	count := func(kind string) (n int) {
		feed, err := r.Store.Feed(ctx, ws, 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range feed {
			if e.Type == kind {
				n++
			}
		}
		return n
	}
	eventually(t, "the builder starts", func() bool { return phaseOf(t, r, ws) == "build" })
	attempt, _ := r.Store.currentAttempt(ctx, ws)
	stages := func(want ...string) {
		t.Helper()
		call(t, srv, "POST", wsURL(ws)+"/stages", map[string]any{"stages": want}, 202, nil)
		eventually(t, "the saved stages", func() bool {
			w, _, err := r.Store.Workstream(ctx, ws)
			return err == nil && slices.Equal(w.Stages, want)
		})
	}
	stages("build")
	stages("build", "gate", "deliver")
	stages("build")
	agents, _ := r.Store.Agents(ctx, ws)
	now, _ := r.Store.currentAttempt(ctx, ws)
	if len(agents) != 1 || !agents[0].Waiting || count("agent.sent") != 1 || now != attempt || phaseOf(t, r, ws) != "build" {
		t.Fatalf("disturbed the builder: %+v, %d sends, attempt %s then %s", agents, count("agent.sent"), attempt, now)
	}
	settle()
	eventually(t, "done with its report", func() bool {
		reps, _ := r.Store.Reports(ctx, ws)
		return phaseOf(t, r, ws) == "done" && len(reps) == 1 && reps[0].Final && !reps[0].Previous
	})
	if agents, _ = r.Store.Agents(ctx, ws); len(agents) != 1 {
		t.Errorf("spawned after the only stage: %+v", agents)
	}
	if n, _, _ := r.Store.Note(ctx, ws); n.Status != "DONE" || len(n.Evidence) != 2 {
		t.Errorf("TASK %s with %v: its dependents wait on it", n.Status, n.Evidence)
	}
	_, raw, _ := r.Store.Workstream(ctx, ws)
	if !strings.Contains(string(raw), `"publication":"Not reviewed"`) || strings.Contains(string(raw), `"draft":false`) {
		t.Errorf("state %s", raw)
	}
	// Late: no step moves it, and Done keeps its stages.
	moves := count("transition")
	r.Tick(ctx, ws)
	call(t, srv, "POST", wsURL(ws)+"/stages", map[string]any{"stages": []string{"build", "gate", "deliver"}}, 202, nil)
	eventually(t, "the late events", func() bool { evs, _ := r.Store.PendingEvents(ctx, ws); return len(evs) == 0 })
	if w, _, _ := r.Store.Workstream(ctx, ws); w.Phase != "done" || count("transition") != moves || !slices.Equal(w.Stages, []string{"build"}) {
		t.Errorf("reopened Done: %+v", w)
	}
}

// Saved in the same instant as the builder's submission: whichever event
// is first, the workstream ends in Done with no reviewer left behind.
func TestStagesRaceSubmission(t *testing.T) {
	for _, first := range []string{"settle", "stages"} {
		t.Run(first, func(t *testing.T) {
			r, _ := newTestRunner(t, newFakeGQL(t, DemoFactory{}))
			r.Factory, r.Sessions = DemoFactory{}, NoSessions{}
			ctx := t.Context()
			w, err := r.Create(ctx, Workstream{Title: "Race", Repo: "sample/atlas"})
			if err == nil {
				err = r.Drain(ctx, w.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			attempt, _ := r.Store.currentAttempt(ctx, w.ID)
			settle := func() {
				if _, ok, err := r.Store.agentSettled(ctx, "DEMO-"+w.ID+"-builder-1", "IDLE", "", attempt); !ok || err != nil {
					t.Fatal(ok, err)
				}
			}
			stages := func() {
				if _, err := r.ChangeStages(ctx, w.ID, []string{"build"}); err != nil {
					t.Fatal(err)
				}
			}
			if first == "settle" {
				settle()
				stages()
			} else {
				stages()
				settle()
			}
			if err := r.Drain(ctx, w.ID); err != nil {
				t.Fatal(err)
			}
			agents, _ := r.Store.WaitingAgents(ctx)
			if p := phaseOf(t, r, w.ID); p != "done" || len(agents) != 0 {
				t.Errorf("phase %s, waiting on %+v", p, agents)
			}
		})
	}
}

// A question saved before stages existed offers only a rerun. Turning Gate
// off closes it, unanswered, and nothing asks again.
func TestStagesCloseGateQuestion(t *testing.T) {
	r, srv, settle := demoRunner(t)
	ctx := t.Context()
	w, err := r.Create(ctx, Workstream{ID: "atlas/parked", Title: "Parked", Repo: "sample/atlas"})
	if err != nil {
		t.Fatal(err)
	}
	settle()
	eventually(t, "the incomplete review", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	call(t, srv, "POST", wsURL(w.ID)+"/stages", map[string]any{"stages": []string{"build"}}, 202, nil)
	eventually(t, "done", func() bool { return phaseOf(t, r, w.ID) == "done" })
	qs, _ := r.Store.Questions(ctx, w.ID, false)
	if len(qs) != 1 || qs[0].ClosedAt == nil || qs[0].Answer != nil {
		t.Errorf("questions %+v", qs)
	}
	var needs struct{ Needs []Need }
	call(t, srv, "GET", "/v1/needs?scope="+w.ID, nil, 200, &needs)
	if len(needs.Needs) != 0 {
		t.Errorf("still needs you: %+v", needs.Needs)
	}
}

func TestStagesAPI(t *testing.T) {
	_, srv, _ := demoRunner(t)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"path": "atlas/x", "title": "X", "repo": "sample/atlas", "stages": []string{"build", "deliver"}}, 400, nil)
	var out struct{ Workstream Workstream }
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"path": "atlas/x", "title": "X", "repo": "sample/atlas", "stages": []string{"gate", "build"}}, 201, &out)
	if !slices.Equal(out.Workstream.Stages, []string{"build", "gate"}) {
		t.Errorf("stages %v", out.Workstream.Stages)
	}
	for _, bad := range [][]string{nil, {"deliver"}, {"gate", "deliver"}, {"nope"}} {
		call(t, srv, "POST", wsURL("atlas/x")+"/stages", map[string]any{"stages": bad}, 400, nil)
	}
	call(t, srv, "POST", wsURL("atlas/none")+"/stages", map[string]any{"stages": []string{"build"}}, 404, nil)
}

// A stage change carries the running review's journal, and never marks its
// step started: a restart must not end the builder's session over it.
func TestStagesStepIsPure(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	r := &Runner{Store: st, Factory: &EngineFactory{}, Sessions: &dispatchSession{token: "one"}}
	if _, _, err := st.CreateWorkstream(ctx, Workstream{ID: "probe", Title: "Probe"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO reviews(ws,nonce,run,grants,journal) VALUES('probe','n','live','{"editor":"private"}','{"labels":["general"],"entries":[{"actor":"general","kind":"finding"}]}')`); err != nil {
		t.Fatal(err)
	}
	ev, err := r.ChangeStages(ctx, "probe", []string{"build"})
	if err != nil {
		t.Fatal(err)
	}
	_, body, err := r.startStep(ctx, &ev, State(`{"workstream":{"phase":"gate"},"gateWork":{"run":"live"}}`), ev.Body)
	if err != nil || !strings.Contains(string(body), `"actor":"general"`) || strings.Contains(string(body), "private") {
		t.Fatalf("event %s: %v", body, err)
	}
	var marked int
	if err := st.db.QueryRow(`SELECT (SELECT count(*) FROM events WHERE seq=?1 AND step_started_at IS NOT NULL) + (SELECT count(*) FROM dispatches WHERE seq=?1)`, ev.Seq).Scan(&marked); err != nil || marked != 0 {
		t.Fatalf("marked as an effect: %d %v", marked, err)
	}
	stored, _ := st.PendingEvents(ctx, "probe")
	if last := stored[len(stored)-1]; strings.Contains(string(last.Body), "general") {
		t.Errorf("the journal reached the public event: %s", last.Body)
	}
}

type oldMachine struct {
	DemoFactory
	version int
}

func (f oldMachine) Machine(ctx context.Context, ws string) (Machine, error) {
	m, err := f.DemoFactory.Machine(ctx, ws)
	m.StateVersion = f.version
	return m, err
}

// A held session's factory from before stages would drop them from the
// state it returns. Its step waits, with the ledger as it was.
func TestOldFactoryNeverSteps(t *testing.T) {
	e := newFakeGQL(t, oldMachine{})
	r, ctx := newTestRunner(t, e)
	w, err := r.Create(ctx, Workstream{Title: "Held", Repo: "sample/atlas", Stages: []string{"build"}})
	if err != nil {
		t.Fatal(err)
	}
	_, before, _ := r.Store.Workstream(ctx, w.ID)
	if err := r.Drain(ctx, w.ID); err == nil || !strings.Contains(err.Error(), "predates the saved state") {
		t.Fatalf("stepped: %v", err)
	}
	_, after, _ := r.Store.Workstream(ctx, w.ID)
	if pending, _ := r.Store.PendingEvents(ctx, w.ID); len(pending) != 1 || string(after) != string(before) || e.callsTo(w.ID, "step(") != 0 {
		t.Errorf("pending %d, state %s", len(pending), after)
	}
}

func TestStateNeeds(t *testing.T) {
	withForge(t, testForgeRefs{})
	on := func(repo, rest string) string {
		return `{"schema":1,"workstream":{"id":"a","phase":"build","repo":"` + repo + `"}` + rest + `}`
	}
	for state, want := range map[string]int{
		on("vito/fab", ""): 2,
		on("https://github.com/vito/fab", `,"prs":[],"lastGate":null`): 2,
		// As this factory leaves them on GitHub.
		on("vito/fab", `,"repoId":"","prs":[{"number":1,"inHouse":false,"draftKey":"","shown":null}],"gates":[{"snapshot":[{"draftKey":""}]}]`): 2,

		on("vito/fab", `,"ownerFork":"","prs":[]`): 2,

		on("vito/fab", `,"repoId":"did:plc:x"`):                            4,
		on("vito/fab", `,"ownerFork":"me/fab"`):                            6,
		on("vito/fab", `,"prs":[{"number":1},{"inHouse":true}]`):           6,
		on("vito/fab", `,"prs":[{"draftKey":"K"}]`):                        6,
		on("vito/fab", `,"prs":[{"shown":"h1"}]`):                          4,
		on("vito/fab", `,"lastGate":{"snapshot":[{"draftKey":"K"}]}`):      6,
		on("vito/fab", `,"gates":[{},{"snapshot":[{},{"draftKey":"K"}]}]`): 6,
		on("vito/fab", `,"prs":[{"ownerNote":"Hi"}]`):                      4,
		on("vito/fab", `,"prs":[{"written":"xxh3:1"}]`):                    4,
		on("vito/fab", `,"prs":[{"ownerEdited":true}]`):                    4,
		on("vito/fab", `,"prs":[{"openAt":"h1"}]`):                         4,
		on("vito/fab", `,"prs":[{"openAt":"h1","ownerAsked":false}]`):      4,
		on("vito/fab", `,"prs":[{"openAt":"h1","ownerAsked":true}]`):       5,
		on(testRepo, `,"prs":[{"draftKey":"K","ownerAsked":true}]`):        5,
		on(testRepo, ""):                        4,
		on("tangled.org/alice.test/lib", ""):    4,
		on("https://codeberg.org/vito/fab", ""): 4,
		on("", ""):                              4,
		`{}`:                                    4,
		`null`:                                  4,
		``:                                      6,
		`{"workstream":{"repo":"vito/fab"}`:     6,
		`{"workstream":{"repo":["vito/fab"]}}`:  6,
		`{"workstream":"vito/fab","prs":["K"]}`: 6,
	} {
		if got := stateNeeds(State(state)); got != want {
			t.Errorf("%s needs %d, want %d", state, got, want)
		}
	}
}

// A session's factory steps every state it would keep whole, and no other.
func TestOldFactorySteps(t *testing.T) {
	withForge(t, testForgeRefs{})
	for _, c := range []struct {
		version int
		repo    string
		repoID  string
		steps   bool
	}{
		{0, "sample/atlas", "", false},
		{1, "sample/atlas", "", false},
		{2, "sample/atlas", "", true},
		{3, "sample/atlas", "", true},
		{4, "sample/atlas", "", true},
		{2, "sample/atlas", "did:plc:x", false},
		{3, "sample/atlas", "did:plc:x", false},
		{4, "sample/atlas", "did:plc:x", true},
		{2, testRepo, "", false},
		{3, testRepo, "", false},
		{4, testRepo, "", true},
	} {
		t.Run(fmt.Sprintf("%d on %s %s", c.version, c.repo, c.repoID), func(t *testing.T) {
			e := newFakeGQL(t, oldMachine{version: c.version})
			r, ctx := newTestRunner(t, e)
			w, err := r.Create(ctx, Workstream{Title: "Held", Repo: c.repo, Stages: []string{"build"}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=json_set(state,'$.repoId',?)`, c.repoID); err != nil {
				t.Fatal(err)
			}
			_, before, _ := r.Store.Workstream(ctx, w.ID)
			if err := r.Drain(ctx, w.ID); c.steps != (err == nil) || !c.steps && !strings.Contains(err.Error(), "predates the saved state") {
				t.Fatal(err)
			}
			_, after, _ := r.Store.Workstream(ctx, w.ID)
			pending, _ := r.Store.PendingEvents(ctx, w.ID)
			if waits := len(pending) == 1 && string(after) == string(before) && e.callsTo(w.ID, "step(") == 0; waits == c.steps {
				t.Errorf("pending %d, state %s", len(pending), after)
			}
		})
	}
}

func TestMigrateStages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	const key = `{\"build\":0,\"assignment\":0,\"private\":true,\"baseline\":0,\"since\":\"\",\"stack\":[{\"branch\":\"a<b\"}]}`
	olds := map[string]string{
		"ordinary": `{"workstream":{"id":"ordinary","phase":"build","brief":"a & b"},"round":{"build":3,"gate":2,"repairGate":2},
			"gates":[{"round":1,"verdict":"BLOCK"},{"round":2,"verdict":"BLOCK"}],"lastGate":{"round":2,"verdict":"BLOCK","reviewOnly":false},"incomplete":[]}`,
		"reviewed": `{"workstream":{"id":"reviewed","phase":"done","reviewOnly":true},"round":{"build":0,"gate":1},
			"gates":[{"round":1,"verdict":"BLOCK","reviewOnly":true}],"lastGate":{"round":1,"verdict":"BLOCK","reviewOnly":true},"report":{"status":"done","round":1}}`,
		"steered": `{"workstream":{"id":"steered","phase":"gate","reviewOnly":false},"round":{"build":2,"gate":2},
			"gates":[{"round":1,"verdict":"BLOCK","reviewOnly":true},{"round":2,"verdict":"PASS","reviewOnly":false}],"lastGate":{"round":2,"verdict":"PASS","reviewOnly":false}}`,
		"unmarked": `{"workstream":{"id":"unmarked","phase":"done","reviewOnly":true},"round":{"build":0,"gate":1},
			"gates":[{"round":1,"verdict":"PASS"}],"lastGate":{"round":1,"verdict":"PASS"}}`,
		"parked": `{"workstream":{"id":"parked","phase":"gate","reviewOnly":true},"round":{"build":0,"gate":1},"lastGate":null,
			"questions":[{"id":"Q-1","kind":"gate-incomplete","options":["Rerun the gate","Finish without a verdict"]}],
			"incomplete":[{"round":1,"verdict":"INCOMPLETE","reviewOnly":true}],"retryReview":{"run":"cut","key":"` + key + `"}}`,
		"capped": `{"workstream":{"id":"capped","phase":"gate"},"round":{"build":3,"gate":3},"questions":[{"id":"Q-1","kind":"gate-cap"}],
			"gates":[{"round":3,"verdict":"BLOCK"}],"lastGate":{"round":3,"verdict":"BLOCK"}}`,
	}
	for id, state := range olds {
		if _, err := st.db.Exec(`INSERT INTO workstreams(id,title,phase,state,created_at,updated_at) VALUES(?1,?1,json_extract(?2,'$.workstream.phase'),?2,?3,?3)`, id, state, now()); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	read := func() map[string]string {
		st, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		out := map[string]string{}
		for id := range olds {
			w, raw, err := st.Workstream(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "reviewOnly") || strings.Contains(string(raw), "private") {
				t.Errorf("%s kept the old format: %s", id, raw)
			}
			var s struct {
				Workstream struct{ Brief string }
				Gates      []struct{ Build, Round int }
				Incomplete []struct{ Build, Round int }
				LastGate   *struct{ Build int }
			}
			if err := json.Unmarshal(raw, &s); err != nil {
				t.Fatal(err)
			}
			last := "-"
			if s.LastGate != nil {
				last = fmt.Sprint(s.LastGate.Build)
			}
			out[id] = fmt.Sprintf("%s %v %v %s", strings.Join(w.Stages, ","), s.Gates, s.Incomplete, last)
			if id == "ordinary" && s.Workstream.Brief != "a & b" {
				t.Errorf("rewrote the brief: %q", s.Workstream.Brief)
			}
			if id == "parked" {
				var kept struct{ RetryReview struct{ Run, Key string } }
				json.Unmarshal(raw, &kept)
				if want := `{"build":0,"assignment":0,"baseline":0,"since":"","stack":[{"branch":"a<b"}]}`; kept.RetryReview.Run != "cut" || kept.RetryReview.Key != want {
					t.Errorf("a rerun would lose its findings: %+v", kept)
				}
				if len(State(raw).QuestionIDs()) != 1 {
					t.Error("lost the open question")
				}
			}
		}
		return out
	}
	first := read()
	want := map[string]string{
		"ordinary": "build,gate,deliver [{1 1} {2 2}] [] 2",
		"reviewed": "gate [{0 1}] [] 0",
		"steered":  "build,gate,deliver [{0 1} {1 2}] [] 1",
		"unmarked": "gate [{0 1}] [] 0",
		"parked":   "gate [] [{0 1}] -",
		"capped":   "build,gate,deliver [{3 3}] [] 3",
	}
	if !maps.Equal(first, want) {
		t.Errorf("migrated\n%v\nwant\n%v", first, want)
	}
	bytes := func() string {
		st, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		var all string
		if err := st.db.QueryRow(`SELECT group_concat(id || state || updated_at) FROM (SELECT * FROM workstreams ORDER BY id)`).Scan(&all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	if a, b := bytes(), bytes(); a != b {
		t.Error("a second migration changed something")
	}
}
