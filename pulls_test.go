package fab

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePulls answers every pull request with state (or err), counting reads.
type fakePulls struct {
	mu    sync.Mutex
	state string
	err   error
	reads int
}

func (f *fakePulls) PullState(context.Context, string, int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.state, f.err
}

func (f *fakePulls) set(state string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state, f.err = state, err
}

func (f *fakePulls) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// Merge polls of a workstream whose session was released read its pull
// requests with gh first: while they are open, no tick is stepped and no
// session opens (each used to be a fresh session, and a Cloud trace of its
// own); once one is merged, or gh fails, the factory is ticked as before.
func TestMergePollsOpenNoSession(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{MergeAfter: time.Hour})
	r, ctx := newTestRunner(t, e)
	pulls := &fakePulls{state: "OPEN"}
	r.Pulls = pulls
	r.DeliverTickInterval = 20 * time.Millisecond
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	r.Answer(ctx, w.ID+":Q-1", "B")
	eventually(t, "delivered and released", func() bool {
		return phaseOf(t, r, w.ID) == "deliver" && e.count(&e.released, w.ID) == 1 && !e.Held(w.ID)
	})
	opened, ticks := e.count(&e.opened, w.ID), e.stepsIn(w.ID, "tick")
	eventually(t, "several merge polls", func() bool { return pulls.count() >= 5 })
	if n := e.count(&e.opened, w.ID); n != opened {
		t.Errorf("merge polls of open pull requests opened the session %d times", n-opened)
	}
	if n := e.stepsIn(w.ID, "tick"); n != ticks {
		t.Errorf("merge polls of open pull requests stepped %d ticks", n-ticks)
	}

	// gh can't tell: the factory is ticked (in a session opened for it,
	// released again after).
	pulls.set("", errors.New("gh: not logged in"))
	eventually(t, "a tick when gh fails", func() bool { return e.stepsIn(w.ID, "tick") > ticks })
	pulls.set("OPEN", nil)
	eventually(t, "released again", func() bool { return !e.Held(w.ID) })

	// A failed read the factory counted: the next good poll must reach
	// it, to reset the count.
	now, raw, _ := r.Store.Workstream(ctx, w.ID)
	if !r.mergePollUnchanged(ctx, now) {
		t.Fatalf("an open pull request's poll reached the factory: %s", raw)
	}
	r.Store.db.Exec(`UPDATE workstreams SET state = json_set(state, '$.pollErrors', 1) WHERE id = ?`, w.ID)
	if r.mergePollUnchanged(ctx, now) {
		t.Error("a poll after a failed read was skipped: the factory's count would never reset")
	}
	r.Store.db.Exec(`UPDATE workstreams SET state = json_set(state, '$.pollErrors', 0) WHERE id = ?`, w.ID)

	// Merged: ticked, so the factory sees it.
	ticks = e.stepsIn(w.ID, "tick")
	pulls.set("MERGED", nil)
	eventually(t, "a tick for the merge", func() bool { return e.stepsIn(w.ID, "tick") > ticks })
}

func TestMergePollOwnedOnlyAndPendingOps(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{MergeAfter: time.Hour})
	r, ctx := newTestRunner(t, e)
	pulls := &fakePulls{state: "OPEN"}
	r.Pulls = pulls
	w, err := r.Create(ctx, Workstream{Title: "mix", Repo: "dagger/dagger"})
	if err != nil {
		t.Fatal(err)
	}
	// Seed deliver state with 1 external PR (#15509) and 1 owned PR (#20).
	const mixed = `{"schema":1,"workstream":{"id":"mix","phase":"deliver","repo":"dagger/dagger","base":"main"},"prs":[
		{"id":"pr:dagger/dagger#15509","repo":"dagger/dagger","headRepo":"vito/dagger","branch":"fix-ext","base":"main","number":15509,"state":"OPEN","draft":false,"ownership":"external","descriptionPolicy":"preserve","createdBranch":false},
		{"id":"pr:dagger/dagger#20","repo":"dagger/dagger","headRepo":"dagger/dagger","branch":"fab/mix/prereq","base":"main","number":20,"state":"OPEN","draft":true,"ownership":"owned","descriptionPolicy":"managed","createdBranch":true}
	],"pendingOps":[]}`
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET phase='deliver', state=? WHERE id=?`, mixed, w.ID); err != nil {
		t.Fatal(err)
	}
	cur, _, _ := r.Store.Workstream(ctx, w.ID)
	if !r.mergePollUnchanged(ctx, cur) {
		t.Fatal("expected unchanged poll with open owned PR")
	}
	if got := pulls.count(); got != 1 {
		t.Fatalf("expected exactly 1 poll (owned #20 only, skipping external #15509), got %d", got)
	}
	// With pendingOps non-empty, mergePollUnchanged must return false so the factory runs.
	withPending := strings.Replace(mixed, `"pendingOps":[]`, `"pendingOps":[{"op":"update","branch":"fix-ext"}]`, 1)
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=? WHERE id=?`, withPending, w.ID); err != nil {
		t.Fatal(err)
	}
	if r.mergePollUnchanged(ctx, cur) {
		t.Fatal("pendingOps must force factory tick instead of skipping poll")
	}
	// With ONLY external PRs (no owned PRs), mergePollUnchanged returns false.
	extOnly := `{"schema":1,"workstream":{"id":"mix","phase":"deliver","repo":"dagger/dagger","base":"main"},"prs":[
		{"id":"pr:dagger/dagger#15509","repo":"dagger/dagger","headRepo":"vito/dagger","branch":"fix-ext","base":"main","number":15509,"state":"OPEN","draft":false,"ownership":"external","descriptionPolicy":"preserve","createdBranch":false}
	]}`
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=? WHERE id=?`, extOnly, w.ID); err != nil {
		t.Fatal(err)
	}
	if r.mergePollUnchanged(ctx, cur) {
		t.Fatal("external-only deliver must not be treated as idle owned-PR merge poll")
	}
}

// A tick of a workstream that needs no session (a merge poll, without gh)
// opens a housekeeping session, released after its step; a steer opens the
// workstream's own session, ending a housekeeping one it finds held.
func TestHousekeepingSessions(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{MergeAfter: time.Hour})
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	r.Answer(ctx, w.ID+":Q-1", "B")
	eventually(t, "delivered and released", func() bool {
		return phaseOf(t, r, w.ID) == "deliver" && e.count(&e.released, w.ID) == 1 && !e.Held(w.ID)
	})
	if n := e.count(&e.openedHK, w.ID); n != 0 {
		t.Fatalf("%d housekeeping sessions before any poll", n)
	}
	r.Tick(ctx, w.ID)
	eventually(t, "a housekeeping session, released after its poll", func() bool {
		return e.count(&e.openedHK, w.ID) == 1 && e.count(&e.released, w.ID) == 2 && !e.Held(w.ID)
	})

	// One left held (a preflight's, say) is no place for a steer.
	e.Session(WithHousekeeping(ctx), w.ID)
	opened := e.count(&e.opened, w.ID)
	r.Steer(ctx, w.ID, "one more thing")
	eventually(t, "the steer in a session of its own", func() bool {
		return e.stepsIn(w.ID, "steer") == 1 && e.count(&e.opened, w.ID) > opened
	})
	if n := e.count(&e.openedHK, w.ID); n != 2 {
		t.Errorf("%d housekeeping sessions; want 2", n)
	}
}
