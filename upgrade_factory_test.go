package fab

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fab-dev/upgrade-session runs this in a disposable checkout. The original
// factory has a deliberately different machine and a model-free idle agent.
func TestUpgradeFactory(t *testing.T) {
	if os.Getenv("FAB_TEST_UPGRADE") != "1" {
		t.Skip("run fab-dev/upgrade-session")
	}
	ctx := t.Context()
	git := func(args ...string) string {
		out, err := exec.CommandContext(ctx, "git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("clone", "-q", ".", "/old")
	const path = "/old/factory/main.dang"
	file, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(string(file), "JSON.encode(Machine(phases: phases, transitions: edges))", `"{\"failed\":[]}"`, 1)
	old = strings.Replace(old, "type Factory {", `type Factory {
  idle(ws: Workspace = null): String! @cache(policy: FunctionCachePolicy.NEVER) {
    Dagger.llm(model: "recording/W10=").withWorkspace(ws!).spawn(name: "idle").handle
  }`, 1)
	if err := os.WriteFile(path, []byte(old), 0644); err != nil {
		t.Fatal(err)
	}
	git("-C", "/old", "-c", "user.email=test@example.org", "-c", "user.name=test", "commit", "-qam", "old factory")
	git("init", "--bare", "-q", "/remote")
	git("-C", "/old", "push", "/remote", "HEAD:refs/heads/"+upgradeBranch)
	head := git("--git-dir=/remote", "rev-parse", upgradeBranch)
	t.Setenv("FAB_TEST_CHILD", "1")
	h := &Holder{StateDir: t.TempDir(), Dir: "/old", StartTimeout: 90 * time.Second}
	defer h.Close()
	defer func() {
		if t.Failed() {
			log, _ := os.ReadFile(filepath.Join(h.StateDir, wsFile(upgradeWS)+".log"))
			t.Log(string(log[max(0, len(log)-2000):]))
		}
	}()
	f := &EngineFactory{Sessions: h}
	r := &Runner{Store: openTestStore(t), Sessions: h, Factory: f}
	m, err := f.Machine(ctx, upgradeWS)
	if err != nil || m.Allows("failed", "gate") {
		t.Fatalf("old machine %v %v", m, err)
	}
	c, first, _ := h.HeldSession(upgradeWS)
	var d struct{ Factory struct{ Idle string } }
	if err := c.Query(ctx, `{ factory { idle } }`, nil, &d); err != nil {
		t.Fatal(err)
	}
	failedGate(t, r, d.Factory.Idle, head)
	// Use the production ref check against the sandbox's local remote.
	r.GitHub = GHPulls{Command: []string{"sh", "-c", `test "$2" = "repos/dagger/cloud/git/ref/heads/` + upgradeBranch + `" && git --git-dir=/remote rev-parse ` + upgradeBranch, "gh"}}
	h.Dir = "/fab"
	_, before, _ := r.Store.Workstream(ctx, upgradeWS)
	if _, err := r.upgradeSession(ctx, upgradeWS, generation(first)); err != nil {
		t.Fatal(err)
	}
	_, after, _ := r.Store.Workstream(ctx, upgradeWS)
	qs, _ := r.Store.Questions(ctx, upgradeWS, true)
	_, next, held := h.HeldSession(upgradeWS)
	if !held || next.PID == first.PID || string(before) != string(after) || len(qs) != 1 || qs[0].Key != "Q-2" {
		t.Fatal("expected a new session and unchanged failed gate")
	}
	if _, err := r.Answer(ctx, qs[0].ID, "Retry"); err != nil {
		t.Fatal(err)
	}
	evs, _ := r.Store.PendingEvents(ctx, upgradeWS)
	if len(evs) != 1 || evs[0].Kind != "answered" {
		t.Fatalf("events: %+v", evs)
	}
	if err := r.step(ctx, evs[0]); err != nil {
		t.Fatal(err)
	}
	// Stop at the gate tick: no real review or GitHub requests.
	w, raw, _ := r.Store.Workstream(ctx, upgradeWS)
	var s struct {
		Plan  struct{ Layers []struct{ Head string } }
		Round struct{ Build int }
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	evs, _ = r.Store.PendingEvents(ctx, upgradeWS)
	if w.Phase != "gate" || len(s.Plan.Layers) != 1 || s.Plan.Layers[0].Head != head || s.Round.Build != 1 || len(evs) != 1 || evs[0].Kind != "tick" || r.waitsOn(ctx, upgradeWS) {
		t.Fatalf("Retry: %+v %s, pending: %+v", w, raw, evs)
	}
	t.Logf("holders %d → %d; separate Retry resumed gate on %s (build 1)", first.PID, next.PID, head)
}
