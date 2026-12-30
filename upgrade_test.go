package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const upgradeWS = "dagger/cloud/conversation-span-anchors"
const upgradeBranch = "fab/" + upgradeWS + "/1-anchors"

type pushedBranch struct {
	Forge  // answers everything else
	head   string
	branch string
}

func (p *pushedBranch) BranchHead(_ context.Context, repo, branch string) (string, error) {
	want := p.branch
	if want == "" {
		want = upgradeBranch
	}
	if repo != "dagger/cloud" || branch != want {
		return "", fmt.Errorf("unexpected lookup: %s %s", repo, branch)
	}
	return p.head, nil
}

// Seed a private ledger, never the actual workstream. Only the factory can
// resume this gate, and only in response to a subsequent owner answer.
func failedGate(t *testing.T, r *Runner, builder, head string) {
	t.Helper()
	seedUpgradeFailure(t, r, builder, head, `{"phase":"gate","error":"fixture"}`)
}

func seedUpgradeFailure(t *testing.T, r *Runner, builder, head, failure string) {
	t.Helper()
	seedUpgradePlan(t, r, builder, head, failure, "", "")
}

const upperBranch = "fab/" + upgradeWS + "/2-docs"

func seedUpgradePlan(t *testing.T, r *Runner, builder, head, failure, lowerState, lowerHead string) {
	t.Helper()
	ctx := t.Context()
	_, ev, err := r.Store.CreateWorkstream(ctx, Workstream{ID: upgradeWS, Repo: "dagger/cloud", Base: "main", Title: "Anchors", Brief: "link spans"})
	if err != nil {
		t.Fatal(err)
	}
	res := upgradePlanResult(builder, head, failure, lowerState, lowerHead)
	raw, _ := json.Marshal(res)
	if err := r.Store.ApplyStep(WithTrace(ctx, r.noteSession(ctx, upgradeWS), ""), ev, raw, res, nil); err != nil {
		t.Fatal(err)
	}
	r.Forges = []Forge{&pushedBranch{Forge: unusedForge{}, head: head}}
}

func upgradePlanResult(builder, head, failure, lowerState, lowerHead string) StepResult {
	q := QuestionSpec{ID: "Q-2", Kind: "failed", Text: "step failed", Options: []string{"Retry", "Abandon"}, Recommended: "Retry"}
	prs, lower, tip, layer := `[]`, "", upgradeBranch, 1
	if lowerState != "" {
		// Build recorded the upper push. The last PR poll predates it.
		prs = fmt.Sprintf(`[{"repo":"dagger/cloud","number":11,"branch":%q,"state":%q,"head":"merged"},
			{"repo":"dagger/cloud","number":12,"branch":%q,"state":"OPEN","base":"main","head":"previous"}]`, upgradeBranch, lowerState, upperBranch)
		lower = fmt.Sprintf(`{"layer":1,"branch":%q,"title":"Lower","head":%q},`, upgradeBranch, lowerHead)
		tip, layer = upperBranch, 2
	}
	state := fmt.Sprintf(`{"schema":1,"workstream":{"id":%q,"title":"Anchors","brief":"link spans","repo":"dagger/cloud","base":"main","phase":"failed"},
		"agents":[{"role":"builder","handle":%q,"unit":"U1"}],"round":{"build":1,"gate":1},"prs":%s,
		"plan":{"layers":[%s{"layer":%d,"branch":%q,"head":%q,"title":"Anchors","body":"![example](tmp/example.png)"}],"byBuilder":true,"images":"keep"},
		"lastBuild":{"round":1,"head":%q,"reply":"pushed"},"failure":%s,
		"questions":[{"id":"Q-2","kind":"failed","text":"step failed","options":["Retry","Abandon"],"recommended":"Retry"}]}`, upgradeWS, builder, prs, lower, layer, tip, head, head, failure)
	return StepResult{State: State(state), Questions: []QuestionSpec{q}}
}

func TestUpgradeAfterReleaseAndSteer(t *testing.T) {
	head := strings.Repeat("a", 40)
	e := newFakeGQL(t, scriptFactory{
		"created": func(s map[string]any) StepResult {
			s["workstream"].(map[string]any)["phase"] = "deliver"
			s["prs"] = []map[string]any{{"number": 11, "state": "OPEN"}}
			return StepResult{
				Transitions: []Transition{{From: "intake", To: "build"}, {From: "build", To: "gate"}, {From: "gate", To: "deliver"}},
				Agents:      []StepAgent{{Role: "gate", Handle: "editor"}, {Role: "gate", Handle: "finder"}},
			}
		},
		"steer": func(map[string]any) StepResult {
			res := upgradePlanResult("builder", head, `{"phase":"build"}`, "MERGED", "")
			res.Transitions = []Transition{{From: "deliver", To: "build"}, {From: "build", To: "failed"}}
			res.Agents = []StepAgent{{Role: "gate", Handle: "recent"}}
			return res
		},
	})
	r, ctx := newTestRunner(t, e)
	if _, _, err := r.Store.CreateWorkstream(ctx, Workstream{ID: upgradeWS, Repo: "dagger/cloud", Base: "main", Title: "Anchors"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Drain(ctx, upgradeWS); err != nil {
		t.Fatal(err)
	}
	_, first, _ := e.HeldSession(upgradeWS)
	for h, state := range map[string]string{"editor": "STOPPED", "finder": "LOST"} {
		if _, err := r.Store.SetAgentState(ctx, h, state, ""); err != nil {
			t.Fatal(err)
		}
		if err := r.Store.SaveConversation(ctx, h, Conversation{LastReply: h}); err != nil {
			t.Fatal(err)
		}
		e.lose(h)
	}
	history, err := r.Store.Agents(ctx, upgradeWS)
	if err != nil || len(history) != 2 {
		t.Fatalf("reviewers: %+v, %v", history, err)
	}
	r.releaseIfIdle(ctx, upgradeWS)
	if e.Held(upgradeWS) {
		t.Fatal("delivery did not release its session")
	}
	if _, err := r.Steer(ctx, upgradeWS, "update the upper layer"); err != nil {
		t.Fatal(err)
	}
	if err := r.Drain(ctx, upgradeWS); err != nil {
		t.Fatal(err)
	}
	_, current, held := e.HeldSession(upgradeWS)
	w, before, err := r.Store.Workstream(ctx, upgradeWS)
	if err != nil || w.Phase != "failed" || !held || current.TraceID == first.TraceID {
		t.Fatalf("expected failed build in new holder: %s, %v", before, err)
	}
	// Only the upper ref still exists. A current gate agent is stopped too.
	r.Forges = []Forge{&pushedBranch{Forge: unusedForge{}, head: head, branch: upperBranch}}
	e.builderHead = head
	e.agents["builder"] = "IDLE"
	e.agents["recent"] = "STOPPED"
	if _, err := r.Store.SetAgentState(ctx, "recent", "STOPPED", ""); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(r.Store, r))
	defer srv.Close()
	path := "/v1/workstreams/" + url.PathEscape(upgradeWS) + "/upgrade"
	var preview map[string]string
	call(t, srv, "GET", path, nil, 200, &preview)
	refuse := func(why string) {
		t.Helper()
		var body map[string]string
		call(t, srv, "POST", path, preview, 409, &body)
		if !strings.Contains(body["error"], why) || e.count(&e.released, upgradeWS) != 1 {
			t.Fatalf("expected refusal (%s) without release: %v", why, body)
		}
	}
	e.agents["recent"] = "RUNNING"
	refuse("recent is not idle (RUNNING)")
	e.agents["recent"] = "STOPPED"
	e.builderHead = "unpushed"
	refuse("local changes")
	e.builderHead = head

	var result map[string]string
	call(t, srv, "POST", path, preview, 200, &result)
	_, next, held := e.HeldSession(upgradeWS)
	if !held || next.TraceID == current.TraceID || result["traceId"] != next.TraceID {
		t.Fatal("expected a fresh holder")
	}
	for _, old := range history {
		a, err := r.Store.Agent(ctx, old.Handle)
		if err != nil || a != old || a.TraceID != first.TraceID {
			t.Fatalf("reviewer changed: %+v → %+v, %v", old, a, err)
		}
		conv, _, err := r.Store.StoredConversation(ctx, old.Handle)
		if err != nil || conv == nil || conv.LastReply != old.Handle {
			t.Fatalf("reviewer transcript: %+v, %v", conv, err)
		}
	}
	for _, h := range []string{"builder", "recent"} {
		a, err := r.Store.Agent(ctx, h)
		if err != nil || a.State != "RELEASED" || a.TraceID != current.TraceID {
			t.Fatalf("current agent: %+v, %v", a, err)
		}
		conv, _, err := r.Store.StoredConversation(ctx, h)
		if err != nil || conv == nil || len(conv.Messages) == 0 {
			t.Fatalf("current transcript: %+v, %v", conv, err)
		}
	}
	w, after, err := r.Store.Workstream(ctx, upgradeWS)
	if err != nil || w.Phase != "failed" || string(before) != string(after) {
		t.Fatalf("changed failure: %s, %v", after, err)
	}
	qs, err := r.Store.Questions(ctx, upgradeWS, true)
	if err != nil || len(qs) != 1 || qs[0].Key != "Q-2" {
		t.Fatalf("open questions: %+v, %v", qs, err)
	}
	pending, err := r.Store.PendingEvents(ctx, upgradeWS)
	if err != nil || len(pending) != 0 || e.callsTo(upgradeWS, "step(") != 2 {
		t.Fatalf("unexpected retry: %+v, %v", pending, err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.calls {
		if c.Vars["h"] == "editor" || c.Vars["h"] == "finder" {
			t.Fatalf("queried historical handle: %+v", c)
		}
	}
}

func TestUpgradeRequiresProofOfEndedSession(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	if _, err := e.Session(ctx, upgradeWS); err != nil {
		t.Fatal(err)
	}
	_, current, _ := e.HeldSession(upgradeWS)
	old := HolderInfo{Name: upgradeWS, PID: current.PID - 1, TraceID: "old"}
	if err := r.Store.NoteSession(ctx, upgradeWS, old); err != nil {
		t.Fatal(err)
	}
	failedGate(t, r, "builder", strings.Repeat("a", 40))
	e.lose("builder")
	// Even a stale end marker must not override the live holder.
	if err := r.Store.EndSessions(ctx, upgradeWS); err != nil {
		t.Fatal(err)
	}
	refuse := func(trace string, waiting bool, reason string) {
		t.Helper()
		if _, err := r.Store.db.ExecContext(ctx, `UPDATE agents SET state = 'LOST', trace_id = ?, waiting = ? WHERE handle = 'builder'`, trace, waiting); err != nil {
			t.Fatal(err)
		}
		_, err := r.upgradeSession(ctx, upgradeWS, generation(current))
		if err == nil || !strings.Contains(err.Error(), reason) || !e.Held(upgradeWS) {
			t.Fatalf("trace %q: wanted refusal (%s), got %v", trace, reason, err)
		}
	}
	refuse(old.TraceID, true, "waiting for builder")
	refuse("", false, "no live agent")
	refuse("unknown", false, "no live agent")
	refuse(current.TraceID, false, "no live agent")
	// No Cloud link: PID and start time still identify this generation.
	info := current
	info.TraceID = ""
	e.infos[upgradeWS] = info
	refuse(current.TraceID, false, "no live agent")
}

func TestUpgradePartialStack(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	e.builderHead = strings.Repeat("a", 40)
	e.agents["builder"] = "IDLE"
	r, ctx := newTestRunner(t, e)
	c, err := e.Session(ctx, upgradeWS)
	if err != nil {
		t.Fatal(err)
	}
	seedUpgradePlan(t, r, "builder", e.builderHead, `{"phase":"build"}`, "MERGED", "")
	w, raw, _ := r.Store.Workstream(ctx, upgradeWS)
	remote := &pushedBranch{Forge: unusedForge{}, head: e.builderHead, branch: upperBranch}
	r.Forges = []Forge{remote}
	check := func(raw []byte, want string) {
		t.Helper()
		err := r.checkPushed(ctx, w, raw, c, []string{"builder"})
		if (want == "" && err != nil) || (want != "" && (err == nil || !strings.Contains(err.Error(), want))) {
			t.Fatalf("checkPushed: want %q, got %v", want, err)
		}
	}
	check(raw, "")
	e.dirty = true
	check(raw, "local changes")
	e.dirty = false
	remote.head = ""
	// The last merge can also precede the next poll. Only accept a
	// deleted tip at the recorded push, confirmed on the numbered PR.
	proof := func(status, branch, head string) {
		remote.Forge = GitHub{Command: []string{"sh", "-c", `
			test "$*" = "pr view 12 --repo dagger/cloud --json state,headRefName,headRefOid" || exit 1
			echo '` + fmt.Sprintf(`{"state":%q,"headRefName":%q,"headRefOid":%q}`, status, branch, head) + `'`, "gh"}}
	}
	proof("OPEN", upperBranch, e.builderHead)
	check(raw, "no longer points")
	proof("MERGED", upgradeBranch, e.builderHead)
	check(raw, "no longer points")
	proof("MERGED", upperBranch, "previous")
	check(raw, "no longer points")
	proof("MERGED", upperBranch, e.builderHead)
	check(raw, "")
	check([]byte(strings.Replace(string(raw), "OPEN", "CLOSED", 1)), "")
	e.dirty = true
	check(raw, "local changes")
	e.dirty = false
	remote.head = e.builderHead
	stale := []byte(strings.Replace(string(raw), "MERGED", "OPEN", 1))
	poll := &fakePulls{state: "CLOSED"}
	remote.Forge = poll
	check(stale, "no pushed head")
	closed := []byte(strings.Replace(string(stale), "OPEN", "CLOSED", 1))
	check(closed, "no pushed head")
	poll.set("MERGED", nil)
	check(closed, "")
	check(stale, "")

	// The merge may instead follow Build, leaving a saved lower SHA.
	saved := []byte(strings.Replace(string(stale), `"head":""`, `"head":"old"`, 1))
	check(saved, "")
	remote.head = "moved"
	check(saved, "no longer points")
	remote.head = e.builderHead
	e.builderHead = "unpushed"
	check(saved, "local changes")
	e.builderHead = remote.head
	poll.set("OPEN", nil)
	check(saved, "cannot verify "+upgradeBranch)
	poll.set("", fmt.Errorf("offline"))
	check(saved, "cannot verify PR #11")
}

func TestUpgradeRefusesUndeliveredMessages(t *testing.T) {
	for name, field := range map[string]string{
		"pending":  `"pending":"Resume the build."`,
		"steer":    `"steers":[{"text":"Use the first image."}]`,
		"guidance": `"guidance":["Keep the title."]`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newFakeGQL(t, DemoFactory{})
			e.builderHead = strings.Repeat("a", 40)
			e.agents["builder"] = "IDLE"
			r, ctx := newTestRunner(t, e)
			if _, err := e.Session(ctx, upgradeWS); err != nil {
				t.Fatal(err)
			}
			seedUpgradeFailure(t, r, "builder", e.builderHead, `{"phase":"build","error":"lookup failed",`+field+`}`)
			_, info, _ := e.HeldSession(upgradeWS)
			_, err := r.upgradeSession(ctx, upgradeWS, generation(info))
			if err == nil || !strings.Contains(err.Error(), "messages pending for the builder") || e.count(&e.released, upgradeWS) != 0 {
				t.Fatalf("wanted refusal without releasing the session, got %v", err)
			}
		})
	}
}

func TestUpgradeRefusesPendingAndRunningStep(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	e.builderHead = strings.Repeat("a", 40)
	e.holdSteer = make(chan struct{})
	r, ctx := newTestRunner(t, e)
	if _, err := e.Session(ctx, upgradeWS); err != nil {
		t.Fatal(err)
	}
	failedGate(t, r, "builder", e.builderHead)
	_, info, _ := e.HeldSession(upgradeWS)
	refuse := func(reason string) {
		t.Helper()
		_, err := r.upgradeSession(ctx, upgradeWS, generation(info))
		if err == nil || !strings.Contains(err.Error(), reason) || e.count(&e.released, upgradeWS) != 0 {
			t.Fatalf("wanted refusal (%s), got %v", reason, err)
		}
	}
	if _, err := r.Steer(ctx, upgradeWS, "another change"); err != nil {
		t.Fatal(err)
	}
	refuse("pending steer")
	done := make(chan error, 1)
	go func() { done <- r.Drain(ctx, upgradeWS) }()
	defer func() {
		close(e.holdSteer)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	eventually(t, "step in flight", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.held
	})
	refuse("busy")
}

type beforeResults struct{ DemoFactory }

func (beforeResults) Machine(context.Context, string) (Machine, error) {
	return Machine{Phases: Phases, Next: map[string][]string{"build": {"gate", "failed"}}}, nil
}

func TestMachineAfterAdoptedHolderLoss(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	old := newFakeGQL(t, beforeResults{})
	original := testHolder(t, old, dir)
	if _, err := original.Session(ctx, upgradeWS); err != nil {
		t.Fatal(err)
	}
	fresh := newFakeGQL(t, DemoFactory{})
	h := testHolder(t, fresh, dir)
	if adopted, err := h.Reattach(ctx); err != nil || len(adopted) != 1 {
		t.Fatalf("adopted %v: %v", adopted, err)
	}
	f := &EngineFactory{Sessions: h}
	check := func(results bool) {
		t.Helper()
		m, err := f.Machine(ctx, upgradeWS)
		if err != nil || m.Allows("build", "done") != results {
			t.Fatalf("want direct finish %t; got %+v, %v", results, m, err)
		}
	}
	check(false)
	original.Release(upgradeWS) // no Upgrade session or server restart
	check(true)
	check(true)
	if fresh.callsTo(upgradeWS, "{ machine }") != 1 {
		t.Fatal("expected one machine lookup in the replacement")
	}
}

func TestUpgradeSession(t *testing.T) {
	ctx := t.Context()
	old := newFakeGQL(t, DemoFactory{})
	old.builderHead = strings.Repeat("a", 40)
	old.agents["builder"] = "IDLE"
	old.promptQueues = true
	h := testHolder(t, old, t.TempDir())
	h.Command = append(h.Command, PromptQueueFlag)
	f := &EngineFactory{Sessions: h}
	r := &Runner{Factory: f, Sessions: h, Store: openTestStore(t)}
	if _, err := f.Machine(ctx, upgradeWS); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Session(ctx, "other"); err != nil {
		t.Fatal(err)
	}
	_, other, _ := h.HeldSession("other")
	failedGate(t, r, "builder", old.builderHead)
	_, before, _ := r.Store.Workstream(ctx, upgradeWS)
	_, first, _ := h.HeldSession(upgradeWS)
	srv := httptest.NewServer(Handler(r.Store, r))
	defer srv.Close()
	path := "/v1/workstreams/" + url.PathEscape(upgradeWS) + "/upgrade"
	var preview map[string]string
	call(t, srv, "GET", path, nil, 200, &preview)
	refuse := func(why string) {
		t.Helper()
		var body map[string]string
		call(t, srv, "POST", path, preview, 409, &body)
		_, info, held := h.HeldSession(upgradeWS)
		if !held || info.PID != first.PID || !strings.Contains(body["error"], why) {
			t.Fatalf("wanted refusal (%s) with same holder: %v, pid %d", why, body, info.PID)
		}
	}
	for _, state := range []string{"RUNNING", "PAUSED", "WAITING_INPUT", "FAILED"} {
		old.agents["builder"] = state
		refuse(state)
	}
	old.agents["builder"] = "IDLE"
	old.dirty = true
	refuse("local changes")
	old.dirty = false
	old.builderHead = strings.Repeat("b", 40)
	refuse("pushed head")
	old.builderHead = strings.Repeat("a", 40)
	pushed := r.Forges[0].(*pushedBranch)
	pushed.head = "moved"
	refuse("no longer points")
	pushed.head = old.builderHead
	old.noMessages = true
	refuse("transcript")
	old.noMessages = false
	use := r.sessionLock(upgradeWS)
	use.RLock()
	refuse("busy")
	use.RUnlock()
	p := old.ask(upgradeWS, Prompt{Type: "boolean", Boolean: &PromptBoolean{}})
	refuse("engine prompt")
	old.cancelPrompt(upgradeWS, p)

	// Change the deployed command to a different GraphQL endpoint. The
	// replacement must read its machine there even with a hot cache.
	fresh := newFakeGQL(t, DemoFactory{})
	fresh.cloudN = 10
	h.Command[2] = fresh.srv.URL
	var got map[string]string
	call(t, srv, "POST", path, preview, 200, &got)
	call(t, srv, "POST", path, preview, 409, nil) // stale double click
	_, next, held := h.HeldSession(upgradeWS)
	_, untouched, _ := h.HeldSession("other")
	if !held || first.PID == next.PID || other.PID != untouched.PID || fresh.callsTo(upgradeWS, "{ machine }") != 1 || fresh.callsTo(upgradeWS, "step(") != 0 {
		t.Fatal("did not replace exactly one holder and load only its machine")
	}
	sessions, _ := r.Store.WSSessions(ctx, upgradeWS)
	if len(sessions) != 2 || sessions[0].EndedAt == nil || sessions[1].EndedAt != nil || sessions[0].TraceID == sessions[1].TraceID || sessions[1].TraceID != got["traceId"] {
		t.Fatalf("trace history: %+v", sessions)
	}
	a, _ := r.Store.Agent(ctx, "builder")
	conv, _, err := r.Store.StoredConversation(ctx, "builder")
	if a.State != "RELEASED" || a.TraceID != first.TraceID || err != nil || conv == nil || len(conv.Messages) == 0 {
		t.Fatalf("agent: %+v, transcript: %v %v", a, conv, err)
	}
	_, after, _ := r.Store.Workstream(ctx, upgradeWS)
	pending, _ := r.Store.PendingEvents(ctx, upgradeWS)
	qs, _ := r.Store.Questions(ctx, upgradeWS, true)
	if string(before) != string(after) || len(pending) != 0 || len(qs) != 1 || qs[0].Key != "Q-2" {
		t.Fatalf("changed state, events or questions: %s %v %v", after, pending, qs)
	}
	// If opening fails, report the release and leave the question open.
	h.Command = []string{"/no/such/session-command"}
	_, err = r.upgradeSession(ctx, upgradeWS, generation(next))
	if err == nil || !strings.Contains(err.Error(), "old session released") || h.Held(upgradeWS) {
		t.Fatalf("replacement failure: %v", err)
	}
}
