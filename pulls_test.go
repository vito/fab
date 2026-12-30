package fab

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakePulls answers every pull request with state (or err), counting reads.
type fakePulls struct {
	unusedForge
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
	r.Forges = []Forge{pulls}
	r.DeliverTickInterval = 20 * time.Millisecond
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	r.Answer(ctx, w.ID+":Q-1", "B")
	// The first poll follows any tick the ticker queued before delivery.
	eventually(t, "a merge poll", func() bool { return pulls.count() >= 1 })
	waitReleased(t, r, w.ID, "deliver")
	opened, ticks, polls := e.count(&e.opened, w.ID), e.stepsIn(w.ID, "tick"), pulls.count()
	eventually(t, "several merge polls", func() bool { return pulls.count() >= polls+5 })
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
	polls = pulls.count()
	pulls.set("OPEN", nil)
	eventually(t, "a good poll after it", func() bool { return pulls.count() >= polls+2 })
	waitReleased(t, r, w.ID, "deliver")

	// Merged: ticked, so the factory sees it.
	ticks = e.stepsIn(w.ID, "tick")
	pulls.set("MERGED", nil)
	eventually(t, "a tick for the merge", func() bool { return e.stepsIn(w.ID, "tick") > ticks })
}

// slowTranscripts holds the release of a session, which reads its agents'
// conversations first, until ready.
type slowTranscripts struct {
	Agents
	ready func() bool
}

func (a slowTranscripts) Conversation(ctx context.Context, h string) (Conversation, error) {
	for !a.ready() && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	return a.Agents.Conversation(ctx, h)
}

// Merge polls that land while a delivered workstream's session is still
// being released queue no tick: it would open another session once this
// one is gone.
func TestMergePollDuringRelease(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{MergeAfter: time.Hour})
	r, ctx := newTestRunner(t, e)
	pulls := &fakePulls{state: "OPEN"}
	r.Forges = []Forge{pulls}
	r.DeliverTickInterval = 5 * time.Millisecond
	// Once delivered, wait for several polls, or for a tick one queued.
	r.Agents = slowTranscripts{r.Agents, func() bool {
		w, _, err := r.Store.Workstream(ctx, "x")
		evs, _ := r.Store.PendingEvents(ctx, "x")
		return err != nil || w.Phase != "deliver" || len(evs) > 0 || pulls.count() >= 3
	}}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, _ := r.Create(ctx, Workstream{Title: "x", Repo: "o/r"})
	eventually(t, "a question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	r.Answer(ctx, w.ID+":Q-1", "B")
	waitReleased(t, r, w.ID, "deliver")
	polls := pulls.count()
	eventually(t, "polls after the release", func() bool { return pulls.count() >= polls+3 })
	if n := e.count(&e.opened, w.ID); n != 1 {
		t.Errorf("opened its session %d times; want once", n)
	}
	if n := e.count(&e.openedHK, w.ID); n != 0 {
		t.Errorf("merge polls opened %d housekeeping sessions", n)
	}
}

func TestMergePollOwnedOnly(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{MergeAfter: time.Hour})
	r, ctx := newTestRunner(t, e)
	pulls := &fakePulls{state: "OPEN"}
	r.Forges = []Forge{pulls}
	w, err := r.Create(ctx, Workstream{Title: "mix", Repo: "dagger/dagger"})
	if err != nil {
		t.Fatal(err)
	}
	// Seed deliver state with 1 external PR (#15509) and 1 owned PR (#20).
	const mixed = `{"schema":1,"workstream":{"id":"mix","phase":"deliver","repo":"dagger/dagger","base":"main"},"prs":[
		{"id":"pr:dagger/dagger#15509","repo":"dagger/dagger","headRepo":"vito/dagger","branch":"fix-ext","base":"main","number":15509,"state":"OPEN","draft":false,"ownership":"external","descriptionPolicy":"preserve","createdBranch":false},
		{"id":"pr:dagger/dagger#20","repo":"dagger/dagger","headRepo":"dagger/dagger","branch":"fab/mix/prereq","base":"main","number":20,"state":"OPEN","draft":true,"ownership":"owned","descriptionPolicy":"managed","createdBranch":true}
	]}`
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET phase='deliver', state=? WHERE id=?`, mixed, w.ID); err != nil {
		t.Fatal(err)
	}
	if !r.mergePollUnchanged(ctx, w.ID) {
		t.Fatal("expected unchanged poll with open owned PR")
	}
	if got := pulls.count(); got != 1 {
		t.Fatalf("expected exactly 1 poll (owned #20 only, skipping external #15509), got %d", got)
	}
	// A failed read the factory counted: the next good poll must reach
	// it, to reset the count.
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET state = json_set(state, '$.pollErrors', 1) WHERE id = ?`, w.ID); err != nil {
		t.Fatal(err)
	}
	if r.mergePollUnchanged(ctx, w.ID) {
		t.Error("a poll after a failed read was skipped: the factory's count would never reset")
	}
	// With ONLY external PRs (no owned PRs), mergePollUnchanged returns false.
	extOnly := `{"schema":1,"workstream":{"id":"mix","phase":"deliver","repo":"dagger/dagger","base":"main"},"prs":[
		{"id":"pr:dagger/dagger#15509","repo":"dagger/dagger","headRepo":"vito/dagger","branch":"fix-ext","base":"main","number":15509,"state":"OPEN","draft":false,"ownership":"external","descriptionPolicy":"preserve","createdBranch":false}
	]}`
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=? WHERE id=?`, extOnly, w.ID); err != nil {
		t.Fatal(err)
	}
	if r.mergePollUnchanged(ctx, w.ID) {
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
	waitReleased(t, r, w.ID, "deliver")
	if n := e.count(&e.openedHK, w.ID); n != 0 {
		t.Fatalf("%d housekeeping sessions before any poll", n)
	}
	r.Tick(ctx, w.ID)
	waitReleased(t, r, w.ID, "deliver")
	if hk, n := e.count(&e.openedHK, w.ID), e.count(&e.released, w.ID); hk != 1 || n != 2 || e.Held(w.ID) {
		t.Fatalf("%d housekeeping sessions, %d releases, held: %v; want one, released after its poll", hk, n, e.Held(w.ID))
	}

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
