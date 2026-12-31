package fab

import (
	"net/http/httptest"
	"testing"
)

// It comes from the session the builder works in, only while it does. A page
// asking for it opens no session, and changes nothing if it can't be read.
func TestBuilderChanges(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	srv := httptest.NewServer(Handler(r.Store, r))
	defer srv.Close()
	_, ev, err := r.Store.CreateWorkstream(ctx, Workstream{ID: "atlas/export", Title: "Export", Repo: "vito/fab"})
	if err != nil {
		t.Fatal(err)
	}
	build := StepResult{
		State: State(`{"schema":1,"workstream":{"id":"atlas/export","phase":"build"},"agents":[{"role":"builder","handle":"old"},{"role":"builder","handle":"B"}]}`),
		Waits: []Wait{{Agent: "B"}},
	}
	if err := r.Store.ApplyStep(ctx, ev, []byte(`{}`), build, nil); err != nil {
		t.Fatal(err)
	}
	read := func(status int) (string, *diffstat) {
		t.Helper()
		var out struct {
			Builder  string
			Diffstat *diffstat
		}
		call(t, srv, "GET", wsURL("atlas/export")+"/diffstat", nil, status, &out)
		return out.Builder, out.Diffstat
	}
	if _, d := read(200); d != nil || e.Held("atlas/export") {
		t.Fatalf("opened a session to read %+v", d)
	}
	if _, err := e.Session(ctx, "atlas/export"); err != nil {
		t.Fatal(err)
	}
	if h, d := read(200); h != "B" || d == nil || *d != (diffstat{6, 412, 3}) {
		t.Fatalf("%s: %+v", h, d)
	}
	e.mu.Lock()
	e.noChanges = true // a session held from before the factory had it
	e.mu.Unlock()
	read(502)
	if got := phaseOf(t, r, "atlas/export"); got != "build" {
		t.Error(got)
	}

	tick, err := r.Store.AppendEvent(ctx, "atlas/export", map[string]any{"kind": "tick"})
	if err != nil {
		t.Fatal(err)
	}
	gate := StepResult{State: State(`{"schema":1,"workstream":{"id":"atlas/export","phase":"gate"},"agents":[{"role":"builder","handle":"B"}]}`)}
	if err := r.Store.ApplyStep(ctx, tick, []byte(`{}`), gate, nil); err != nil {
		t.Fatal(err)
	}
	if _, d := read(200); d != nil {
		t.Fatalf("after Build: %+v", d)
	}
}
