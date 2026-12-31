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

// The upgrade-session probe runs this in a disposable checkout. The original
// factory has a deliberately different machine and a model-free idle agent.
func TestUpgradeFactory(t *testing.T) {
	if os.Getenv("FAB_TEST_UPGRADE") != "1" {
		t.Skip("run `dagger check fab-dev/probes/test --fab-dev-probe=upgrade-session`")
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
	git("-C", "/old", "push", "/remote", "HEAD:refs/heads/"+upperBranch)
	t.Setenv("FAB_TEST_CHILD", "1")
	t.Run("failed gate", func(t *testing.T) { exerciseUpgrade(t, head, "", "") })
	git("--git-dir=/remote", "branch", "-D", upgradeBranch)
	t.Run("failed build after merge", func(t *testing.T) { exerciseUpgrade(t, head, "MERGED", "") })
	t.Run("merge after failed gate", func(t *testing.T) { exerciseUpgrade(t, head, "OPEN", git("-C", "/old", "rev-parse", "HEAD^")) })
}

func exerciseUpgrade(t *testing.T, head, lowerState, lowerHead string) {
	ctx := t.Context()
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
	branch := upgradeBranch
	failure := `{"phase":"gate","error":"fixture"}`
	if lowerState != "" {
		branch = upperBranch
		if lowerState == "MERGED" {
			failure = `{"phase":"build","error":"without pushing to lower"}`
		}
	}
	seedUpgradePlan(t, r, d.Factory.Idle, head, failure, lowerState, lowerHead)
	// Use the production ref check against the sandbox's local remote.
	r.Forges = []Forge{GitHub{Command: []string{"sh", "-c", `
		case "$*" in
		  'pr view 11 --repo dagger/cloud --json state') echo '{"state":"MERGED"}' ;;
		  "api repos/dagger/cloud/git/ref/heads/` + branch + ` "*) git --git-dir=/remote rev-parse ` + branch + ` ;;
		  *) echo "unexpected: $*" >&2; exit 1 ;;
		esac`, "gh"}}}
	h.Dir = "/fab"
	_, before, _ := r.Store.Workstream(ctx, upgradeWS)
	if _, err := r.upgradeSession(ctx, upgradeWS, generation(first)); err != nil {
		t.Fatal(err)
	}
	_, after, _ := r.Store.Workstream(ctx, upgradeWS)
	qs, _ := r.Store.Questions(ctx, upgradeWS, true)
	fresh, next, held := h.HeldSession(upgradeWS)
	if !held || next.PID == first.PID || string(before) != string(after) || len(qs) != 1 || qs[0].Key != "Q-2" {
		t.Fatal("expected a new session and unchanged failure")
	}
	if lowerState == "MERGED" {
		// Exercise the replacement factory with the actual saved state.
		// Simulate the new builder rather than spawning a model on GitHub.
		step := func(state, event, observed string) StepResult {
			t.Helper()
			var data struct{ Factory struct{ Step string } }
			const q = `query($s:String!, $e:String!, $o:String!) { factory { step(state:$s,event:$e,observed:$o) } }`
			if err := fresh.Query(ctx, q, map[string]any{"s": state, "e": event, "o": observed}, &data); err != nil {
				t.Fatal(err)
			}
			var res StepResult
			if err := json.Unmarshal([]byte(data.Factory.Step), &res); err != nil {
				t.Fatal(err)
			}
			return res
		}
		// A historical branch alone grants no authority. Explicit adoption
		// of the surviving PR must work even when it was already owned.
		adopted := step(string(after), `{"kind":"adopt","pr":"#12"}`, `{}`)
		if !strings.Contains(string(adopted.State), `"assigned":true`) || strings.Contains(string(adopted.State), `"createdHere":true`) {
			t.Fatal("adoption must assign without inventing creation")
		}
		for _, event := range []string{`{"kind":"answered","question":"Q-2","answer":"Retry"}`, `{"kind":"steer","text":"The owner answered the delivery note"}`} {
			build := step(string(adopted.State), event, `{"spawned":"new"}`)
			if len(build.State.QuestionIDs()) > 0 || len(build.Waits) != 1 {
				t.Fatalf("recovery: %s", build.State)
			}
			pr := `{"repo":"dagger/cloud","headRepo":"dagger/cloud","branch":"` + upperBranch + `","number":12,"state":"OPEN","base":"main","baseOid":"b","head":"` + head + `"}`
			receipt := `{"kind":"push","key":"fixture","actor":"owner","target":` + strings.Replace(pr, head, "previous", 1) + `,"observed":` + pr + `,"sha":"` + head + `"}`
			settle := func() StepResult {
				event, err := r.Store.deliveryEvent(ctx, &Event{WS: upgradeWS}, build.State, json.RawMessage(`{"kind":"agent-settled","handle":"new"}`))
				if err != nil {
					t.Fatal(err)
				}
				return step(string(build.State), string(event), `{"builderState":"IDLE"}`)
			}
			var cur deliveryState
			if err := json.Unmarshal(build.State, &cur); err != nil {
				t.Fatal(err)
			}
			submit := func(slot, payload string) {
				if _, err := r.Store.db.Exec(`INSERT INTO submissions(ws,handle,attempt,nonce,slot,payload) VALUES(?,'new',?,?,?,?)`, upgradeWS, cur.attempt(), slot+cur.attempt(), slot, payload); err != nil {
					t.Fatal(err)
				}
			}
			submit("receipt:fixture", receipt)
			if idle := settle(); !strings.Contains(string(idle.State), "Missing handoff") {
				t.Fatalf("a push alone submitted the replacement's work: %s", idle.State)
			}
			submit("handoff", `"Verified the remaining layer"`)
			gate := settle()
			if !strings.Contains(string(gate.State), `"phase":"gate"`) || !strings.Contains(string(gate.State), `"number":12`) || strings.Contains(string(gate.State), `"plan":`) {
				t.Fatalf("settled: %s", gate.State)
			}
		}
		t.Logf("holders %d → %d; failed Build recovered on %s with lower ref deleted", first.PID, next.PID, head)
		return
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
		PRs   []trackedPull
		Round struct{ Build int }
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	evs, _ = r.Store.PendingEvents(ctx, upgradeWS)
	expected := 0
	if lowerState == "OPEN" {
		expected = 2
	}
	if w.Phase != "gate" || len(s.PRs) != expected || strings.Contains(string(raw), `"plan":`) || s.Round.Build != 1 || len(evs) != 1 || evs[0].Kind != "tick" || r.waitsOn(ctx, upgradeWS) {
		t.Fatalf("Retry: %+v %s, pending: %+v", w, raw, evs)
	}
	t.Logf("holders %d → %d; separate Retry resumed gate on %s (build 1)", first.PID, next.PID, head)
}
