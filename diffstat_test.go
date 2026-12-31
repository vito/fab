package fab

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// It comes from the session the builder works in, only while it does. A page
// asking for it opens no session, and changes nothing if it can't be read.
func TestBuilderChanges(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	srv := httptest.NewServer(Handler(r.Store, r))
	defer srv.Close()
	const ws, older = "atlas/export", "atlas/older"
	for _, id := range []string{ws, older} {
		_, ev, err := r.Store.CreateWorkstream(ctx, Workstream{ID: id, Title: "Export", Repo: "vito/fab"})
		if err != nil {
			t.Fatal(err)
		}
		build := StepResult{
			State: State(`{"schema":1,"workstream":{"id":"` + id + `","phase":"build"},"agents":[{"role":"builder","handle":"old ` + id + `"},{"role":"builder","handle":"B ` + id + `"}]}`),
			Waits: []Wait{{Agent: "B " + id}},
		}
		if err := r.Store.ApplyStep(ctx, ev, []byte(`{}`), build, nil); err != nil {
			t.Fatal(err)
		}
	}
	read := func(id string, status int) (string, *diffstat) {
		t.Helper()
		var out struct {
			Builder  string
			Diffstat *diffstat
		}
		call(t, srv, "GET", wsURL(id)+"/diffstat", nil, status, &out)
		return out.Builder, out.Diffstat
	}
	if _, d := read(ws, 200); d != nil || e.Held(ws) {
		t.Fatalf("opened a session to read %+v", d)
	}
	for _, id := range []string{ws, older} {
		if _, err := e.Session(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if h, d := read(ws, 200); h != "B "+ws || d == nil || *d != (diffstat{6, 412, 3}) {
		t.Fatalf("%s: %+v", h, d)
	}
	e.mu.Lock()
	e.noChanges = true // a session held from before the factory had it
	e.mu.Unlock()
	if h, d := read(older, 200); h != "B "+older || d != nil {
		t.Errorf("%s: %+v", h, d)
	}
	if got := phaseOf(t, r, older); got != "build" {
		t.Error(got)
	}

	tick, err := r.Store.AppendEvent(ctx, ws, map[string]any{"kind": "tick"})
	if err != nil {
		t.Fatal(err)
	}
	gate := StepResult{State: State(`{"schema":1,"workstream":{"id":"atlas/export","phase":"gate"},"agents":[{"role":"builder","handle":"B atlas/export"}]}`)}
	if err := r.Store.ApplyStep(ctx, tick, []byte(`{}`), gate, nil); err != nil {
		t.Fatal(err)
	}
	if _, d := read(ws, 200); d != nil {
		t.Fatalf("after Build: %+v", d)
	}
}

// A builder on a Dagger Cloud engine is asked about there. Once that session
// is gone, a local one held for housekeeping can't answer for it: at best it
// has no such agent.
func TestCloudBuilderChanges(t *testing.T) {
	f := newCloudFixture(t, spawns("C"))
	f.startWS("there", "cloud")
	builder := f.agent("there", 1)
	read := func() *diffstat {
		t.Helper()
		d, err := f.r.Factory.(changesReader).BuilderChanges(t.Context(), "there", State(`{}`), builder)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := read(); d == nil || *d != (diffstat{6, 412, 3}) || f.cloud.callsTo("there", "builderChanges(") != 1 {
		t.Errorf("from its own engine: %+v", d)
	}
	f.h.Release("there")
	if _, err := f.h.Session(WithHousekeeping(t.Context()), "there"); err != nil {
		t.Fatal(err)
	}
	if d := read(); d != nil || f.local.callsTo("there", "builderChanges(") != 0 {
		t.Errorf("from the local engine: %+v", d)
	}
}

// Pages that ask for the same builder's within a while share one read, even
// if the one that started it closes. The clock is synctest's.
func TestDiffstatShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s diffstatReads
		var reads atomic.Int32
		finish := make(chan struct{})
		slow := func(ctx context.Context) (*diffstat, error) {
			n := reads.Add(1)
			select {
			case <-finish:
				return &diffstat{Files: int(n)}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		b := diffstatKey{"atlas/export", "B"}

		first, closeTab := context.WithCancel(t.Context())
		closed := make(chan error, 1)
		go func() {
			_, err := s.get(first, b, slow)
			closed <- err
		}()
		synctest.Wait()
		var pages sync.WaitGroup
		for range 5 {
			pages.Go(func() {
				if d, err := s.get(t.Context(), b, slow); err != nil || d == nil || d.Files != 1 {
					t.Errorf("a page that shared the read got %+v, %v", d, err)
				}
			})
		}
		synctest.Wait()
		closeTab()
		if err := <-closed; !errors.Is(err, context.Canceled) {
			t.Errorf("the closed page got %v", err)
		}
		synctest.Wait()
		close(finish)
		pages.Wait()

		time.Sleep(diffstatReuse - time.Second)
		if d, err := s.get(t.Context(), b, slow); err != nil || d.Files != 1 {
			t.Errorf("soon after: %+v, %v", d, err)
		}
		if n := reads.Load(); n != 1 {
			t.Errorf("%d reads for one builder", n)
		}
		if d, err := s.get(t.Context(), diffstatKey{"atlas/export", "C"}, slow); err != nil || d.Files != 2 {
			t.Errorf("another builder: %+v, %v", d, err)
		}
		time.Sleep(2 * time.Second)
		if d, err := s.get(t.Context(), b, slow); err != nil || d.Files != 3 {
			t.Errorf("later: %+v, %v", d, err)
		}
		// Nobody asks about these again.
		time.Sleep(diffstatReuse + time.Second)
		if len(s.reads) != 0 {
			t.Errorf("kept %d results", len(s.reads))
		}

		// A read that hangs ends, and its failure is shared too.
		hangs := func(ctx context.Context) (*diffstat, error) {
			reads.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		start, before := time.Now(), reads.Load()
		for range 2 {
			if _, err := s.get(t.Context(), b, hangs); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("a read that hangs: %v", err)
			}
		}
		if d := time.Since(start); d != diffstatLimit || reads.Load() != before+1 {
			t.Errorf("%d reads took %s", reads.Load()-before, d)
		}
		time.Sleep(diffstatReuse + time.Second)
	})
}
