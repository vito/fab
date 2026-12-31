package fab

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// Drafts fab keeps itself, for a forge without any.

const heldDraft = `{"repo":"` + testRepo + `","headRepo":"forge.test/~tester/repo","branch":"fab/atlas/deep/topic","base":"trunk","head":"h1","title":"Go deep","body":"Prose","draft":true,"state":"OPEN","inHouse":true,"draftKey":"KEY","createdHere":true,"createdBranch":true,"ownership":"owned"}`

func postDelivery(t *testing.T, srv *httptest.Server, op string, in deliveryInput, status int) string {
	t.Helper()
	body, _ := json.Marshal(in)
	res, err := http.Post(srv.URL+wsURL("atlas/deep")+"/delivery/"+op, "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var said any
	json.NewDecoder(res.Body).Decode(&said)
	raw, _ := json.Marshal(said)
	if res.StatusCode != status {
		t.Fatalf("%s: want %d, got %d: %s", op, status, res.StatusCode, raw)
	}
	return string(raw)
}

// seedDeep is a workstream on the test forge in this state, with its writer.
func seedDeep(t *testing.T, r *Runner, state string) (Event, string) {
	t.Helper()
	ctx := t.Context()
	_, ev, err := r.Store.CreateWorkstream(ctx, Workstream{ID: "atlas/deep", Title: "Deep", Repo: testRepo})
	if err != nil {
		t.Fatal(err)
	}
	ev.writer = rand.Text()
	if err := r.Store.ApplyStep(ctx, ev, []byte(`{}`), StepResult{State: State(state)}, nil); err != nil {
		t.Fatal(err)
	}
	return ev, ev.writer
}

func TestHeldDraft(t *testing.T) {
	withForge(t, testForgeRefs{})
	srv, r := apiServer(t)
	ctx := t.Context()
	const build = `{"schema":1,"workstream":{"id":"atlas/deep","phase":"build","repo":"` + testRepo + `"},"agents":[{"role":"builder","handle":"B"}],"round":{"build":1}}`
	_, token := seedDeep(t, r, build)
	receipt := func(kind, target, observed string) deliveryInput {
		w := &writeReceipt{Key: rand.Text(), Kind: kind, Actor: "tester", SHA: "h2", Target: json.RawMessage(target)}
		if observed != "" {
			w.Observed = json.RawMessage(observed)
		}
		return deliveryInput{Token: token, Attempt: "1:0", Nonce: rand.Text(), Receipt: w}
	}
	postDelivery(t, srv, "submit", receipt("draft", `{"branch":"fab/atlas/deep/topic"}`, heldDraft), 200)
	postDelivery(t, srv, "submit", receipt("queue", `{"branch":"b"}`, heldDraft), 400)

	// The page shows it before the step that records it.
	type detail struct {
		Delivery  struct{ PRs []trackedPull }
		DraftDiff *struct {
			Head     string
			HasPatch bool
			Patch    string
			Files    []struct {
				Path           string
				Added, Removed int
			}
		}
	}
	var before detail
	call(t, srv, "GET", wsURL("atlas/deep"), nil, 200, &before)
	if len(before.Delivery.PRs) != 1 || !before.Delivery.PRs[0].held() || before.DraftDiff != nil {
		t.Fatalf("%+v", before)
	}
	call(t, srv, "GET", wsURL("atlas/deep")+"/diff", nil, 404, nil)

	diff := deliveryInput{Token: token, Diff: &draftDiff{Head: "h1", Files: json.RawMessage(`[{"path":"deep.go","kind":"MODIFIED","added":4,"removed":2}]`), Patch: "--- a/deep.go"}}
	postDelivery(t, srv, "diff", diff, 200)
	diff.Token = "someone else's"
	postDelivery(t, srv, "diff", diff, 409)
	var after, full detail
	call(t, srv, "GET", wsURL("atlas/deep"), nil, 200, &after)
	call(t, srv, "GET", wsURL("atlas/deep")+"/diff", nil, 200, &full.DraftDiff)
	if d := after.DraftDiff; d == nil || d.Head != "h1" || !d.HasPatch || d.Patch != "" || len(d.Files) != 1 || d.Files[0].Added != 4 {
		t.Errorf("%+v", d)
	}
	if full.DraftDiff.Patch != "--- a/deep.go" {
		t.Errorf("%+v", full.DraftDiff)
	}

	// Once in the state, an old push must not bring back an old draft. The
	// push of a branch without one still says that it can be opened.
	postDelivery(t, srv, "submit", receipt("push", heldDraft, ""), 200)
	postDelivery(t, srv, "submit", receipt("push", `{"branch":"fab/atlas/deep/other"}`, ""), 200)
	_, last, err := readReceipts(ctx, r.Store.db, "atlas/deep", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	replayed, _, err := readReceipts(ctx, r.Store.db, "atlas/deep", last, true)
	if err != nil || len(replayed) != 1 || !strings.Contains(string(replayed[0]), "deep/other") {
		t.Errorf("%s, %v", replayed, err)
	}
}

// A Deliver step journals the pull request it opens. Its grant is good for
// nothing else, and for no longer.
func TestDeliverStepGrant(t *testing.T) {
	withForge(t, testForgeRefs{})
	srv, r := apiServer(t)
	ctx := t.Context()
	state := State(`{"schema":1,"workstream":{"id":"atlas/deep","phase":"deliver","repo":"` + testRepo + `"},"round":{"build":1,"gate":1},"prs":[` + heldDraft + `]}`)
	seedDeep(t, r, string(state))
	ev, err := r.Store.AppendEvent(ctx, "atlas/deep", map[string]any{"kind": "tick"})
	if err != nil {
		t.Fatal(err)
	}
	start := func(state State) deliveryInput {
		t.Helper()
		if err := r.Store.StepStarted(ctx, ev.Seq); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Store.deliveryEvent(ctx, &ev, state, ev.Body); err != nil {
			t.Fatal(err)
		}
		return deliveryInput{Token: ev.writer, Attempt: "1:1", Nonce: rand.Text(), Receipt: &writeReceipt{Key: "K", Kind: "open", Actor: "tester", Target: json.RawMessage(heldDraft)}}
	}
	open := start(state)
	open.Receipt.Key = rand.Text()
	postDelivery(t, srv, "submit", open, 200)
	push := open
	push.Nonce, push.Receipt = rand.Text(), &writeReceipt{Key: rand.Text(), Kind: "push", Actor: "tester", Target: json.RawMessage(heldDraft)}
	postDelivery(t, srv, "submit", push, 503)
	postDelivery(t, srv, "inventory", deliveryInput{Token: open.Token}, 503)

	// Fab stopped before it recorded the step: the next attempt is told.
	body, err := r.Store.deliveryEvent(ctx, &ev, state, ev.Body)
	if err != nil || !strings.Contains(string(body), open.Receipt.Key) {
		t.Fatalf("%s, %v", body, err)
	}
	// The reporter this step starts has the same token, and can be done
	// before the step is. It waits for its own grant; 409 would end it.
	report := deliveryInput{Token: ev.writer, Attempt: "1:1", Nonce: rand.Text(), HTML: "<html>Report"}
	postDelivery(t, srv, "attempt", deliveryInput{Token: ev.writer}, 503)
	postDelivery(t, srv, "submit", report, 503)
	reporting := State(strings.Replace(string(state), `"prs"`, `"report":{"handle":"R","round":1,"status":"writing"},"prs"`, 1))
	if err := r.Store.ApplyStep(ctx, ev, []byte(`{}`), StepResult{State: reporting, Agents: []StepAgent{{Handle: "R", Role: "report"}}}, nil); err != nil {
		t.Fatal(err)
	}
	postDelivery(t, srv, "attempt", deliveryInput{Token: ev.writer}, 200)
	postDelivery(t, srv, "submit", report, 200)
	open.Nonce, open.Token = rand.Text(), ev.writer
	postDelivery(t, srv, "submit", open, 409)
	var left int
	if err := r.Store.db.QueryRow(`SELECT count(*) FROM delivery_grants WHERE handle=?`, stepGrant).Scan(&left); err != nil || left != 0 {
		t.Error("the grant outlived its step", left, err)
	}
}

// A session holding a draft can be upgraded once the fork has its commit.
func TestUpgradeWithHeldDraft(t *testing.T) {
	withForge(t, testForgeRefs{})
	e := newFakeGQL(t, DemoFactory{})
	e.builderHead = "h1"
	e.agents["builder"] = "IDLE"
	r, ctx := newTestRunner(t, e)
	c, err := e.Session(ctx, "atlas/deep")
	if err != nil {
		t.Fatal(err)
	}
	fork := &forkForge{head: "h1"}
	r.Forges = []Forge{fork}
	w := Workstream{ID: "atlas/deep", Repo: testRepo}
	raw := []byte(`{"prs":[` + heldDraft + `],"lastBuild":{"head":"h1"}}`)
	if err := r.checkPushed(ctx, w, raw, c, []string{"builder"}); err != nil {
		t.Error(err)
	}
	fork.head = "h2"
	if err := r.checkPushed(ctx, w, raw, c, []string{"builder"}); err == nil || !strings.Contains(err.Error(), "no longer points") {
		t.Errorf("a draft whose branch moved: %v", err)
	}
}

// forkForge answers only for a held draft's branch, on its fork.
type forkForge struct {
	testForgeHost
	head string
}

func (f *forkForge) BranchHead(_ context.Context, repo, branch string) (string, error) {
	if repo != "forge.test/~tester/repo" || branch != "fab/atlas/deep/topic" {
		return "", fmt.Errorf("unexpected lookup: %s %s", repo, branch)
	}
	return f.head, nil
}

// quietForge has no pull request on any branch, and fails on anything else.
type quietForge struct{ testForgeHost }

func (quietForge) Pulls(context.Context, string, string) ([]ForgePull, error) { return nil, nil }

// A draft left in fab waits like one left on its forge, asks that forge
// nothing, and goes without a trace there.
func TestHeldDraftLeftInFab(t *testing.T) {
	withForge(t, testForgeRefs{})
	r, ctx := newTestRunner(t, newFakeGQL(t, DemoFactory{MergeAfter: time.Hour}))
	r.Forges = []Forge{quietForge{}}
	state := State(`{"schema":1,"workstream":{"id":"atlas/deep","phase":"deliver","repo":"` + testRepo + `","base":"trunk"},"round":{"build":1,"gate":3},"synced":3,"publication":"Leave as draft","unresolvedOpens":[],"lastGate":{"round":3,"verdict":"BLOCK"},"prs":[` + heldDraft + `]}`)
	seedDeep(t, r, string(state))
	if !awaitsMerge("deliver", state) {
		t.Error("it holds its session for nothing")
	}
	if !r.mergePollUnchanged(ctx, "atlas/deep") {
		t.Error("polled a pull request that isn't there")
	}
	srv := httptest.NewServer(Handler(r.Store, r))
	defer srv.Close()
	items, err := r.Store.stops(ctx, r.Store.db, "atlas/deep")
	if err != nil || !slices.ContainsFunc(items, func(i wakeItem) bool { return i.label() == "its draft stays in fab" }) {
		t.Errorf("%+v, %v", items, err)
	}
	var p abandonPreview
	path := "/v1/workstreams/" + url.PathEscape("atlas/deep") + "/abandon"
	call(t, srv, "GET", path, nil, 200, &p)
	if len(p.Pulls) != 0 {
		t.Fatalf("%+v", p.Pulls)
	}
	call(t, srv, "POST", path, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 200, nil)
	if got := phaseOf(t, r, "atlas/deep"); got != "abandoned" {
		t.Error(got)
	}
}
