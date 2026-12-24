package fab

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/catwalk/v3/pkg/embedded"
)

// Tests run on the demo's fixed catalogue: add what a test needs there.
func init() { UseDemoModels() }

// The one test of catwalk's own catalogue asserts only what any release of
// it should satisfy.
func TestCatwalkModels(t *testing.T) {
	groups := map[string]int{}
	for _, m := range catalogue(embedded.GetAll()) {
		groups[m.Group]++
		if m.Model == "" || m.Name == "" || m.GroupName == "" {
			t.Errorf("incomplete entry %+v", m)
		}
		// What the workstream records must route where it is listed:
		// by Dagger's inference from the name, or explicitly.
		inferred := strings.HasPrefix(m.Model, "claude-") && m.Group == "anthropic" ||
			strings.HasPrefix(m.Model, "gemini-") && m.Group == "google" ||
			strings.HasPrefix(m.Model, "gpt-") && !strings.Contains(m.Model, "codex") && m.Group == "openai"
		if inferred && m.Provider != "" || !inferred && m.Provider != m.Group {
			t.Errorf("%s/%s records provider %q", m.Group, m.Model, m.Provider)
		}
		if m.Group == "openai" && strings.Contains(m.Model, "codex") {
			t.Errorf("Codex model offered with API key: %+v", m)
		}
		if m.Group == "openai-codex" && (!strings.Contains(m.Model, "codex") || m.GroupName != "OpenAI Codex") {
			t.Errorf("unexpected subscription entry: %+v", m)
		}
	}
	// Not openai-codex: catwalk may list no Codex-only models.
	for _, g := range []string{"anthropic", "openai", "google", "openrouter", "github-copilot"} {
		if groups[g] == 0 {
			t.Errorf("no %s models in the catalogue: %v", g, groups)
		}
	}
}

func TestModels(t *testing.T) {
	models := Models()
	groups := map[string]bool{}
	for _, m := range models {
		groups[m.Group] = true
	}
	if len(groups) != 6 {
		t.Errorf("groups %v", groups)
	}
	for _, route := range []struct{ model, provider string }{
		{"gpt-5.3-codex", "openai-codex"},
		{"gpt-5.3-codex", "github-copilot"},
		{"openai/gpt-5.3-codex", "openrouter"},
		{"gpt-4.1", ""},
	} {
		if !slices.ContainsFunc(models, func(m CatalogModel) bool {
			return m.Model == route.model && m.Provider == route.provider
		}) {
			t.Errorf("missing route %+v", route)
		}
	}
	// Copilot's Claude models would route to Anthropic by name.
	i := slices.IndexFunc(models, func(m CatalogModel) bool {
		return m.Group == "github-copilot" && strings.HasPrefix(m.Model, "claude-")
	})
	if i < 0 || models[i].Provider != "github-copilot" {
		t.Errorf("copilot's claude models: %+v", models[max(i, 0)])
	}
}

func TestCodexEfforts(t *testing.T) {
	models := Models()
	for _, tc := range []struct {
		id     string
		levels []string
	}{
		{"gpt-5.3-codex", []string{"none", "low", "medium", "high", "xhigh"}},
	} {
		i := slices.IndexFunc(models, func(m CatalogModel) bool {
			return m.Model == tc.id && m.Provider == "openai-codex"
		})
		if i < 0 || !slices.Equal(models[i].Efforts, tc.levels) {
			t.Errorf("want %s on openai-codex with levels %v", tc.id, tc.levels)
		}
		for _, provider := range []string{"openai-codex", ""} {
			for _, level := range []string{"", "none", "minimal", "low", "medium", "high", "xhigh", "max"} {
				want := level == "" || slices.Contains(tc.levels, level)
				for _, id := range []string{tc.id, "openai-codex/" + tc.id} {
					choice := modelChoice{Model: id, Provider: provider, Effort: level}
					if err := choice.validate(); (err == nil) != want {
						t.Errorf("%+v: want valid=%t, got %v", choice, want, err)
					}
					if choice.Model != id {
						t.Errorf("validation rewrote %q to %q", id, choice.Model)
					}
				}
			}
		}
	}
	copilot := modelChoice{Model: "gpt-5.3-codex", Provider: "github-copilot", Effort: "xhigh"}
	if copilot.validate() == nil {
		t.Error("subscription efforts leaked into Copilot")
	}
}

func TestCheckModel(t *testing.T) {
	for _, ok := range [][2]string{{"", ""}, {"claude-opus-4-6", ""}, {"anthropic/claude-opus-4.6", "openrouter"}, {"recording/W10=", ""}, {"llama3", "local"}} {
		if err := CheckModel(ok[0], ok[1]); err != nil {
			t.Errorf("CheckModel(%q, %q): %v", ok[0], ok[1], err)
		}
	}
	for _, bad := range [][2]string{{"", "openrouter"}, {"gpt-5", "opneai"}} {
		if err := CheckModel(bad[0], bad[1]); err == nil {
			t.Errorf("CheckModel(%q, %q) passed", bad[0], bad[1])
		}
	}
}

func TestChangeModel(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	failedGate(t, r, "builder", strings.Repeat("a", 40))
	srv := httptest.NewServer(Handler(r.Store, r))
	defer srv.Close()
	path := "/v1/workstreams/" + url.PathEscape(upgradeWS)
	var saved modelSettings
	save := func(build modelChoice, status int) {
		t.Helper()
		choice := saved
		choice.Build = build
		call(t, srv, "POST", path+"/model", map[string]modelSettings{"expected": saved, "choice": choice}, status, nil)
		if status == 200 {
			saved = choice
		}
	}
	check := func() {
		t.Helper()
		var d wsDetail
		call(t, srv, "GET", path, nil, 200, &d)
		w := d.Workstream
		var state struct {
			Workstream struct{ Models modelSettings }
		}
		if err := json.Unmarshal(d.State, &state); err != nil || state.Workstream.Models != saved || w.Models != saved || w.ModelUncertain {
			t.Fatalf("want %+v: row %+v, state %s: %v", saved, w, d.State, err)
		}
		if w.Phase != "failed" || len(d.Questions) != 1 || !strings.Contains(string(d.State), `"images":"keep"`) {
			t.Fatalf("changed existing work: %+v", d)
		}
		if events, err := r.Store.PendingEvents(ctx, upgradeWS); err != nil || len(events) > 0 {
			t.Fatal(events, err)
		}
	}
	for _, invalid := range []modelChoice{{Provider: "openai"}, {Model: "gpt-5", Provider: "bad"}, {Model: "gpt-4.1", Effort: "high"}} {
		save(invalid, 400)
	}
	check()
	// A stale RUNNING row in a released session doesn't require opening one.
	explicit := modelChoice{Model: "gpt-5", Provider: "openai", Effort: "high"}
	save(explicit, 200)
	check()
	if e.Held(upgradeWS) {
		t.Fatal("Save opened a session")
	}
	call(t, srv, "POST", path+"/model", map[string]modelSettings{"expected": {}, "choice": {}}, 409, nil)
	// A partial body would reset what it leaves out.
	call(t, srv, "POST", path+"/model", map[string]any{"expected": saved, "choice": map[string]any{"gate": explicit}}, 400, nil)
	if _, err := e.Session(ctx, upgradeWS); err != nil {
		t.Fatal(err)
	}
	// Check live even when the ledger says STOPPED.
	if _, err := r.Store.SetAgentState(ctx, "builder", "STOPPED", ""); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"PAUSED", "RUNNING", "WAITING_INPUT"} {
		e.agents["builder"] = state
		save(modelChoice{}, 409)
	}
	// Meanwhile the other stages' agents are quiet: only theirs can change.
	gate, both := saved, saved
	gate.Gate = modelChoice{Model: "claude-opus-4-6"}
	both.Gate, both.Build = modelChoice{Model: "gpt-5"}, modelChoice{}
	call(t, srv, "POST", path+"/model", map[string]modelSettings{"expected": saved, "choice": both}, 409, nil)
	call(t, srv, "POST", path+"/model", map[string]modelSettings{"expected": saved, "choice": gate}, 200, nil)
	saved = gate
	check()
	e.agents["builder"] = "STOPPED"
	check() // becoming quiet didn't apply a rejected choice
	save(modelChoice{Model: "gpt-5"}, 200)
	check()
	e.lose("builder")
	save(modelChoice{}, 200)
	check()
	if e.callsTo(upgradeWS, "snapshot") != 0 || e.callsTo(upgradeWS, "reseed") != 0 {
		t.Fatal("attempted a change on a busy, stopped or gone agent")
	}
	for _, sql := range []string{
		`UPDATE workstreams SET state=json_set(state,'$.gateWork',json('{}'))`,
		`UPDATE workstreams SET state=json_remove(state,'$.gateWork'), phase='abandoned'`,
	} {
		if _, err := r.Store.db.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
		gate := saved
		gate.Gate = modelChoice{}
		call(t, srv, "POST", path+"/model", map[string]modelSettings{"expected": saved, "choice": gate}, 409, nil)
	}
}

func TestChangeModelDoesNotWaitForStep(t *testing.T) {
	e := newFakeGQL(t, scriptFactory{})
	r, ctx := newTestRunner(t, e)
	w, _, err := r.Store.CreateWorkstream(ctx, Workstream{Title: "Changing"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Steer(ctx, w.ID, "go"); err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	e.holdSteer = hold
	defer close(hold)
	stepped := make(chan error, 1)
	go func() { stepped <- r.Drain(ctx, w.ID) }()
	eventually(t, "step in flight", func() bool { e.mu.Lock(); defer e.mu.Unlock(); return e.held })
	saved := make(chan error, 1)
	go func() {
		saved <- r.changeModels(ctx, w.ID, modelSettings{}, modelSettings{Build: modelChoice{Effort: "high"}})
	}()
	select {
	case err = <-saved:
	case <-time.After(2 * time.Second):
		t.Fatal("Save waited for the factory")
	}
	hold <- struct{}{}
	if err == nil || !strings.Contains(err.Error(), "step") {
		t.Fatalf("expected busy step, got %v", err)
	}
	if err := <-stepped; err != nil {
		t.Fatal(err)
	}
	if after, _, err := r.Store.Workstream(ctx, w.ID); err != nil || after.Models != (modelSettings{}) {
		t.Fatalf("after step: %+v, %v", after, err)
	}
}

func TestModelSaveFailureAfterReseed(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	if _, err := e.Session(ctx, upgradeWS); err != nil {
		t.Fatal(err)
	}
	failedGate(t, r, "builder", strings.Repeat("a", 40))
	if _, err := r.Store.db.ExecContext(ctx, `CREATE TRIGGER fail_save BEFORE UPDATE OF state ON workstreams
		BEGIN SELECT RAISE(ABORT,'write failed'); END`); err != nil {
		t.Fatal(err)
	}
	// Race a direct control against Save after the engine has accepted it.
	e.onReseed = func() {
		if _, err := r.StopAgent(ctx, "builder"); !errors.Is(err, errUpgrading) {
			t.Errorf("concurrent stop: %v", err)
		}
	}
	if err := r.changeModels(ctx, upgradeWS, modelSettings{}, modelSettings{Build: modelChoice{Effort: "high"}}); !errors.Is(err, errModelUncertain) {
		t.Fatalf("failed save: %v", err)
	}
	w, _, err := r.Store.Workstream(ctx, upgradeWS)
	if err != nil || !w.ModelUncertain || w.Models != (modelSettings{}) {
		t.Fatal(w, err)
	}
	if _, err := r.Send(ctx, "builder", "hello", false); !errors.Is(err, errModelUncertain) {
		t.Fatalf("send after failed save: %v", err)
	}
	if _, err := r.Tick(ctx, upgradeWS); err != nil || !errors.Is(r.Drain(ctx, upgradeWS), errModelUncertain) {
		t.Fatalf("step not fenced: %v", err)
	}
	if _, err := r.Store.db.ExecContext(ctx, `DROP TRIGGER fail_save`); err != nil {
		t.Fatal(err)
	}
	// An explicit confirmation of the original choice must also reseed.
	if err := r.changeModels(ctx, upgradeWS, modelSettings{}, modelSettings{}); err != nil {
		t.Fatal(err)
	}
	if e.callsTo(upgradeWS, "reseed") != 2 || r.canMessage(ctx, upgradeWS) != nil {
		t.Fatal("not repaired")
	}
}

func TestAPIWorkstreamModel(t *testing.T) {
	srv, _ := apiServer(t)

	var cat struct{ Models []CatalogModel }
	call(t, srv, "GET", "/v1/models", nil, 200, &cat)
	if len(cat.Models) != len(Models()) {
		t.Fatalf("GET /v1/models: %d models, want %d", len(cat.Models), len(Models()))
	}

	start := func(title string, models any, status int) (w Workstream) {
		t.Helper()
		var out struct{ Workstream Workstream }
		call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": title, "repo": "vito/fab", "models": models}, status, &out)
		return out.Workstream
	}
	for _, bad := range []modelChoice{{Provider: "openrouter"}, {Model: "gpt-5", Provider: "nope"}, {Model: "gpt-4.1", Effort: "high"}} {
		start("Bad", map[string]any{"report": bad}, 400)
		call(t, srv, "POST", "/v1/settings/models", modelSettings{Gate: bad}, 400, nil)
	}
	call(t, srv, "POST", "/v1/settings/models", map[string]any{"gate": modelChoice{}}, 400, nil)

	// Nothing chosen anywhere: the engine's default.
	plain := start("Plain", nil, 201)
	if plain.Models != (modelSettings{}) {
		t.Fatalf("plain: %+v", plain.Models)
	}

	defaults := modelSettings{
		Build: modelChoice{Model: "claude-opus-4-6", Effort: "high"},
		Gate:  modelChoice{Model: "anthropic/claude-opus-4.6", Provider: "openrouter", Effort: "low"},
	}
	call(t, srv, "POST", "/v1/settings/models", defaults, 200, nil)
	var got struct{ Models modelSettings }
	call(t, srv, "GET", "/v1/settings", nil, 200, &got)
	if got.Models != defaults {
		t.Fatalf("settings %+v", got.Models)
	}
	// An override replaces a whole choice: no effort left over from the
	// default, and {} is the engine's own.
	mixed := start("Mixed", map[string]any{"build": map[string]string{}, "gate": map[string]string{"model": " gpt-5 "}}, 201)
	if want := (modelSettings{Gate: modelChoice{Model: "gpt-5"}}); mixed.Models != want {
		t.Errorf("overridden: %+v, want %+v", mixed.Models, want)
	}
	inherits := start("Inherits", nil, 201)

	// Fixed at Start: a later default reaches only later workstreams.
	call(t, srv, "POST", "/v1/settings/models", modelSettings{}, 200, nil)
	var list struct{ Workstreams []WorkstreamSummary }
	call(t, srv, "GET", "/v1/workstreams", nil, 200, &list)
	for id, want := range map[string]modelSettings{plain.ID: {}, mixed.ID: mixed.Models, inherits.ID: defaults, start("Later", nil, 201).ID: {}} {
		var d wsDetail
		call(t, srv, "GET", wsURL(id), nil, 200, &d)
		var st struct {
			Workstream struct{ Models modelSettings }
		}
		if err := json.Unmarshal(d.State, &st); err != nil || d.Workstream.Models != want || st.Workstream.Models != want {
			t.Errorf("%s: %+v, state %+v, want %+v: %v", id, d.Workstream.Models, st.Workstream.Models, want, err)
		}
		if i := slices.IndexFunc(list.Workstreams, func(w WorkstreamSummary) bool { return w.ID == id }); i >= 0 && list.Workstreams[i].Models != want {
			t.Errorf("listed %+v", list.Workstreams[i].Models)
		}
	}
}

// A database from before each stage had a model.
func TestMigrateModels(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`ALTER TABLE workstreams ADD COLUMN model TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE workstreams ADD COLUMN provider TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE workstreams ADD COLUMN effort TEXT NOT NULL DEFAULT ''`,
		`INSERT INTO workstreams(id,title,phase,state,created_at,updated_at,model,provider,effort) VALUES
			('one','','build','{"workstream":{"id":"one","model":"vendor/x","provider":"openrouter","effort":"high","brief":"a & b"},"round":{"build":2}}','','','vendor/x','openrouter','high'),
			('none','','done','{"workstream":{"id":"none","model":"","provider":""}}','','','','','')`,
	} {
		if _, err := st.db.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	one := modelChoice{Model: "vendor/x", Provider: "openrouter", Effort: "high"}
	var before string
	for range 2 {
		st, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		w, raw, err := st.Workstream(t.Context(), "one")
		var kept struct {
			Workstream struct{ Brief, Model, Provider, Effort string }
			Round      struct{ Build int }
		}
		if err := errors.Join(err, json.Unmarshal(raw, &kept)); err != nil || w.Models != (modelSettings{one, one, one}) {
			t.Errorf("%+v %s: %v", w.Models, raw, err)
		}
		if old := kept.Workstream; old.Brief != "a & b" || old.Model+old.Provider+old.Effort != "" || kept.Round.Build != 2 {
			t.Errorf("state %s", raw)
		}
		if w, _, _ := st.Workstream(t.Context(), "none"); w.Models != (modelSettings{}) {
			t.Errorf("none: %+v", w.Models)
		}
		var after string
		var left int
		if err := st.db.QueryRow(`SELECT (SELECT group_concat(state) FROM workstreams), (SELECT count(*) FROM pragma_table_info('workstreams') WHERE name IN ('model','provider','effort'))`).Scan(&after, &left); err != nil {
			t.Fatal(err)
		}
		if left != 0 || before != "" && after != before {
			t.Errorf("%d old columns; %s then %s", left, before, after)
		}
		before = after
		st.Close()
	}
}
