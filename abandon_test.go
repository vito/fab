package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	urlpkg "net/url"
	"slices"
	"strings"
	"testing"
)

const abandonWS = "sample/export"

// Deliver through the demo API and wait for all draft receipts.
func demoDrafts(t *testing.T, repo string, stack bool) (*httptest.Server, *Runner, demoState) {
	t.Helper()
	srv, r := apiServer(t)
	ctx := t.Context()
	title := "Export"
	if stack {
		title = "Export stack"
	}
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"title": title, "path": abandonWS, "repo": repo, "brief": title}, 201, nil)
	eventually(t, "gate", func() bool { qs, _ := r.Store.Questions(ctx, abandonWS, true); return len(qs) == 1 })
	if _, err := r.Answer(ctx, abandonWS+":Q-1", "B"); err != nil {
		t.Fatal(err)
	}
	var state demoState
	eventually(t, "drafts", func() bool {
		_, raw, _ := r.Store.Workstream(ctx, abandonWS)
		state = demoState{}
		return json.Unmarshal(raw, &state) == nil && len(state.PRs) > 0 && state.PRs[0]["state"] == "OPEN" && !r.SessionHeld(ctx, abandonWS)
	})
	return srv, r, state
}

// Neither the inferred branch namespace nor other PRs on a delivery
// branch confer ownership.
func deliveredDrafts(t *testing.T, stack bool) (*httptest.Server, *Runner, *fakeGitHub) {
	t.Helper()
	srv, r, state := demoDrafts(t, "sample/shop", stack)
	gh := &fakeGitHub{pulls: map[string]ForgePull{}}
	for _, pr := range state.PRs {
		n := int(pr["number"].(float64))
		gh.pulls[fmt.Sprintf("sample/shop#%d", n)] = ForgePull{Number: n, Branch: pr["branch"].(string), State: "OPEN", Draft: true}
	}
	gh.pulls["sample/shop#401"] = ForgePull{Number: 401, Branch: state.PRs[0]["branch"].(string), State: "OPEN", Draft: true}
	r.Forges = []Forge{gh}
	return srv, r, gh
}

type partialGitHub struct {
	*fakeGitHub
	fail int
}

func (g partialGitHub) ClosePull(ctx context.Context, repo string, n int) error {
	if n == g.fail {
		return errors.New("permission denied")
	}
	return g.fakeGitHub.ClosePull(ctx, repo, n)
}

func TestAbandonStack(t *testing.T) {
	srv, r, gh := deliveredDrafts(t, true)
	const ws = abandonWS
	url := wsURL(ws) + "/abandon"
	// Another owner's PR in the same repo, and a PR from a nested workstream.
	for i, b := range []string{"someone/feature", "fab/" + ws + "/other/1-feature"} {
		n := 500 + i
		gh.pulls[fmt.Sprintf("sample/shop#%d", n)] = ForgePull{Number: n, Branch: b, State: "OPEN", Draft: true}
		if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=json_insert(state,'$.prs[#]',json_object('number',?,'branch',?,'repo','sample/shop','draft',json('true'),'state','OPEN')) WHERE id=?`, n, b, ws); err != nil {
			t.Fatal(err)
		}
	}
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	if len(p.Pulls) < 2 || len(p.Pulls) != len(gh.pulls)-3 {
		t.Fatalf("expected only the stack: %+v", p)
	}
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, DeleteBranches: true}, 409, nil)
	call(t, srv, "POST", url, DeleteOptions{CloseDraftPRs: true}, 409, nil)
	if len(gh.calls) != 0 {
		t.Fatal(gh.calls)
	}
	r.Forges = []Forge{partialGitHub{gh, p.Pulls[1].Number}}
	var problem struct{ Error string }
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 409, &problem)
	if phaseOf(t, r, ws) != "deliver" || len(gh.calls) != 1 || !strings.Contains(problem.Error, "permission denied") || !strings.Contains(problem.Error, "closed #") {
		t.Fatal(problem, gh.calls)
	}
	r.Forges = []Forge{gh}
	call(t, srv, "GET", url, nil, 200, &p)
	if p.Pulls[0].Closable {
		t.Fatal(p)
	}
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 200, nil)
	for i, pr := range p.Pulls {
		if gh.calls[i] != fmt.Sprintf("close sample/shop#%d", pr.Number) {
			t.Fatal(gh.calls)
		}
	}
	if len(gh.calls) != len(p.Pulls) || phaseOf(t, r, ws) != "abandoned" {
		t.Fatal(gh.calls)
	}
}

// The options of these questions authorize something: repeating a write, or
// taking on someone else's change. Nothing but the exact option does.
func TestAbandonDispatchLost(t *testing.T) { testExactChoice(t, "dispatch-lost", "Retry") }
func TestExactChoiceChanged(t *testing.T)  { testExactChoice(t, "changed", "Review the current change") }

func testExactChoice(t *testing.T, kind, accept string) {
	srv, r, gh := deliveredDrafts(t, true)
	// Add the question to a demo stack with real draft receipts.
	res, err := r.Store.db.Exec(`INSERT INTO questions (ws, key, kind, text, options, recommended, design, asked_at)
		VALUES (?, 'lost', ?, 'Unknown', json_array(?, 'Abandon'), '', 1, ?)`, abandonWS, kind, accept, now())
	if err != nil {
		t.Fatal(err)
	}
	instance, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	stale := instance - 1
	url := wsURL(abandonWS) + "/abandon"
	answer := "/v1/questions/" + urlpkg.PathEscape(questionID(abandonWS, "lost")) + "/answer"
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	confirm := abandonOptions{DeleteOptions: DeleteOptions{Token: p.Token, CloseDraftPRs: true}, Question: "lost", Expected: &instance}
	for _, bad := range []string{"No, have the builder revert it", accept + "\nplease", strings.ToLower(accept), "A", "B", "Abandon now"} {
		call(t, srv, "POST", answer, map[string]any{"answer": bad, "expected": instance}, 400, nil)
		confirm.Answer = bad
		call(t, srv, "POST", url, confirm, 409, nil)
	}
	call(t, srv, "POST", answer, map[string]any{"answer": accept, "expected": stale}, 409, nil)
	confirm.Answer = "Abandon\nStopping work"
	call(t, srv, "POST", answer, map[string]any{"answer": confirm.Answer, "expected": instance}, 409, nil)
	confirm.Expected = &stale
	call(t, srv, "POST", url, confirm, 409, nil)
	if len(gh.calls) != 0 {
		t.Fatal(gh.calls)
	}
	confirm.Expected = &instance
	call(t, srv, "POST", url, confirm, 200, nil)
	var recorded string
	if err := r.Store.db.QueryRow(`SELECT answer FROM questions WHERE n=?`, instance).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != confirm.Answer || len(gh.calls) != len(p.Pulls) || len(p.Pulls) < 2 || phaseOf(t, r, abandonWS) != "abandoned" {
		t.Fatal(recorded, gh.calls)
	}
}

func TestAbandonKeepDrafts(t *testing.T) {
	for _, stack := range []bool{false, true} {
		t.Run(fmt.Sprintf("stack=%t", stack), func(t *testing.T) {
			srv, _, gh := deliveredDrafts(t, stack)
			url := wsURL(abandonWS) + "/abandon"
			var p abandonPreview
			call(t, srv, "GET", url, nil, 200, &p)
			call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: false}, 200, nil)
			var detail struct{ State demoState }
			call(t, srv, "GET", wsURL(abandonWS), nil, 200, &detail)
			if detail.State.Workstream.Phase != "abandoned" || len(gh.calls) != 0 || len(detail.State.PRs) != len(gh.pulls)-1 {
				t.Fatal(detail.State, gh.calls)
			}
			for _, pr := range detail.State.PRs {
				if pr["state"] != "OPEN" || pr["draft"] != true {
					t.Fatal(pr)
				}
			}
		})
	}
}

// The owned draft becomes ready after POST validates the preview token.
type lateReady struct{ *fakeGitHub }

func (g lateReady) Pulls(ctx context.Context, repo, branch string) ([]ForgePull, error) {
	prs, err := g.fakeGitHub.Pulls(ctx, repo, branch)
	for k, pr := range g.pulls {
		pr.Draft = false
		g.pulls[k] = pr
	}
	return prs, err
}

func TestAbandonKeepDraftLateReady(t *testing.T) {
	srv, r, gh := deliveredDrafts(t, false)
	url := wsURL(abandonWS) + "/abandon"
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	r.Forges = []Forge{lateReady{gh}}
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: false}, 409, nil)
	if len(gh.calls) != 0 || phaseOf(t, r, abandonWS) != "deliver" {
		t.Fatal(gh.calls)
	}
}

func TestAbandonChanged(t *testing.T) {
	for _, change := range []string{"closed", "ready", "fork", "unavailable"} {
		t.Run(change, func(t *testing.T) {
			srv, r, gh := deliveredDrafts(t, false)
			url := wsURL(abandonWS) + "/abandon"
			var p abandonPreview
			call(t, srv, "GET", url, nil, 200, &p)
			k := fmt.Sprintf("sample/shop#%d", p.Pulls[0].Number)
			pr := gh.pulls[k]
			switch change {
			case "closed":
				pr.State = "CLOSED"
			case "ready":
				pr.Draft = false
			case "fork":
				pr.Fork = true
			case "unavailable":
				gh.failPulls = true
			}
			gh.pulls[k] = pr
			call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: false}, 409, nil)
			call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 409, nil)
			if change == "ready" || change == "closed" {
				call(t, srv, "GET", url, nil, 200, &p)
				if p.Pulls[0].Closable {
					t.Fatal(p)
				}
				want := 409
				if change == "closed" {
					want = 200
				} else {
					call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: false}, 409, nil)
				}
				call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, want, nil)
			}
			if len(gh.calls) != 0 || change != "closed" && phaseOf(t, r, abandonWS) != "deliver" {
				t.Fatal(gh.calls)
			}
		})
	}
}

func TestAbandonLostReplacement(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			srv, r, gh := deliveredDrafts(t, false)
			url := wsURL(abandonWS) + "/abandon"
			var p abandonPreview
			call(t, srv, "GET", url, nil, 200, &p)
			old := p.Pulls[0]
			key := fmt.Sprintf("sample/shop#%d", old.Number)
			closed := gh.pulls[key]
			closed.State = "CLOSED"
			gh.pulls[key] = closed
			// Open a new PR succeeded, but its view failed. Only the old
			// number is recorded. A branch match must never authorize a close.
			replacement := gh.pulls["sample/shop#401"]
			delete(gh.pulls, "sample/shop#401")
			if _, err := r.Store.db.Exec(`UPDATE workstreams SET phase='failed',state=json_set(state,
				'$.workstream.phase','failed','$.prs[0].state','CLOSED','$.failure',json_object('phase','deliver','error','view failed')) WHERE id=?`, abandonWS); err != nil {
				t.Fatal(err)
			}
			if !legacy {
				if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=json_set(state,'$.unresolvedOpens',json_array(?)) WHERE id=?`, old.Branch, abandonWS); err != nil {
					t.Fatal(err)
				}
			}
			call(t, srv, "GET", url, nil, 200, &p)
			gh.pulls["sample/shop#401"] = replacement
			call(t, srv, "GET", url, nil, 409, nil)
			call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 409, nil)
			if len(gh.calls) != 0 || phaseOf(t, r, abandonWS) != "failed" {
				t.Fatal(gh.calls)
			}
		})
	}
}

// The replacement only becomes visible after a different layer closes.
type delayedReplacement struct {
	*fakeGitHub
	replacement ForgePull
}

func (g delayedReplacement) ClosePull(ctx context.Context, repo string, n int) error {
	if err := g.fakeGitHub.ClosePull(ctx, repo, n); err != nil {
		return err
	}
	g.pulls[repo+"#401"] = g.replacement
	return nil
}

func TestAbandonLegacyLateMerge(t *testing.T) {
	srv, r, gh := deliveredDrafts(t, true)
	url := wsURL(abandonWS) + "/abandon"
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	// A held factory saw the merge and opened #401 during a steer, but
	// failed reading it. Its last saved receipt still says OPEN.
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET phase='failed',state=json_set(state,
		'$.workstream.phase','failed','$.failure',json_object('phase','deliver','error','view failed')) WHERE id=?`, abandonWS); err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("sample/shop#%d", p.Pulls[0].Number)
	old := gh.pulls[key]
	old.State = "MERGED"
	gh.pulls[key] = old
	replacement := gh.pulls["sample/shop#401"]
	delete(gh.pulls, "sample/shop#401")
	call(t, srv, "GET", url, nil, 200, &p)
	gh.pulls["sample/shop#401"] = replacement
	var problem struct{ Error string }
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 409, &problem)
	if !strings.Contains(problem.Error, "#401") || phaseOf(t, r, abandonWS) != "failed" || len(gh.calls) != 0 {
		t.Fatal(problem, gh.calls)
	}
	call(t, srv, "GET", url, nil, 409, nil)

	// The post-close recheck must not use the pre-close listing. The
	// other layers stay closed and a fresh preview can finish retirement
	// once the unknown draft is resolved outside the workstream.
	delete(gh.pulls, "sample/shop#401")
	r.Forges = []Forge{delayedReplacement{gh, replacement}}
	before := gh.reads
	call(t, srv, "GET", url, nil, 200, &p)
	if gh.reads-before != len(p.Pulls) {
		t.Fatal("expected one listing per layer, including the stale receipt")
	}
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 409, &problem)
	if !strings.Contains(problem.Error, "closed #") || !strings.Contains(problem.Error, "#401") || phaseOf(t, r, abandonWS) != "failed" {
		t.Fatal(problem, gh.calls)
	}
	replacement.State = "CLOSED"
	gh.pulls["sample/shop#401"] = replacement
	call(t, srv, "GET", url, nil, 200, &p)
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token}, 200, nil)
	if len(gh.calls) != len(p.Pulls)-1 || slices.Contains(gh.calls, "close sample/shop#401") || phaseOf(t, r, abandonWS) != "abandoned" {
		t.Fatal(gh.calls)
	}
}

func TestAbandonAfterLegacyFailure(t *testing.T) {
	for _, next := range []string{"tick", "steer and park"} {
		t.Run(next, func(t *testing.T) {
			srv, r, gh := deliveredDrafts(t, false)
			ctx := t.Context()
			url := wsURL(abandonWS) + "/abandon"
			var p abandonPreview
			call(t, srv, "GET", url, nil, 200, &p)
			key := fmt.Sprintf("sample/shop#%d", p.Pulls[0].Number)
			old := gh.pulls[key]
			old.State = "MERGED"
			gh.pulls[key] = old
			// Model the last delivery step of an old holder. The next
			// factory may know unresolvedOpens but can't recover its value.
			if _, err := r.Store.db.Exec(`UPDATE steps SET result=json_set(result,
				'$.state.workstream.phase','failed','$.state.failure',json_object('phase','deliver','error','view failed'))
				WHERE seq=(SELECT max(seq) FROM steps WHERE ws=?)`, abandonWS); err != nil {
				t.Fatal(err)
			}
			if _, err := r.Store.db.Exec(`UPDATE workstreams SET phase='failed',state=(SELECT json_extract(result,'$.state') FROM steps WHERE ws=? ORDER BY seq DESC LIMIT 1) WHERE id=?`, abandonWS, abandonWS); err != nil {
				t.Fatal(err)
			}
			if next == "tick" {
				if _, err := r.Tick(ctx, abandonWS); err != nil {
					t.Fatal(err)
				}
				eventually(t, "tick", func() bool { es, _ := r.Store.PendingEvents(ctx, abandonWS); return len(es) == 0 })
				if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=json_set(state,'$.unresolvedOpens',json_array()) WHERE id=?`, abandonWS); err != nil {
					t.Fatal(err)
				}
			} else {
				call(t, srv, "POST", "/v1/notes", map[string]any{"id": abandonWS + "/which", "kind": "QUESTION", "blocking": true, "text": "Which?"}, 201, nil)
				if _, err := r.Steer(ctx, abandonWS, "Revisit"); err != nil {
					t.Fatal(err)
				}
				eventually(t, "parked", func() bool {
					w, _, _ := r.Store.Workstream(ctx, abandonWS)
					return w.Phase == "build" && len(w.WaitingOn) > 0
				})
			}
			var problem struct{ Error string }
			call(t, srv, "GET", url, nil, 409, &problem)
			if !strings.Contains(problem.Error, "#401") || len(gh.calls) != 0 {
				t.Fatal(problem, gh.calls)
			}
			delete(gh.pulls, "sample/shop#401")
			call(t, srv, "GET", url, nil, 200, &p)
			call(t, srv, "POST", url, DeleteOptions{Token: p.Token}, 200, nil)
		})
	}
}

func TestAbandonDemoRepoWhitespace(t *testing.T) {
	const repo = "sample/shop "
	srv, r, state := demoDrafts(t, repo, true)
	// Simulate the owner returning both ready PRs to draft.
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=json_set(state,'$.prs[0].draft',json('true'),'$.prs[1].draft',json('true')) WHERE id=?`, abandonWS); err != nil {
		t.Fatal(err)
	}
	gh := &DemoGitHub{Store: r.Store}
	r.Forges = []Forge{gh}
	url := wsURL(abandonWS) + "/abandon"
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	if len(p.Pulls) != 2 {
		t.Fatal(p)
	}
	for i, pr := range p.Pulls {
		if !pr.Closable || state.PRs[i]["repo"] != "sample/shop" || pr.URL != fmt.Sprintf("https://github.com/sample/shop/pull/%d", pr.Number) {
			t.Fatal(pr, state.PRs[i])
		}
	}
	// A saved demo receipt from before normalization must also resolve.
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=json_set(state,'$.prs[0].repo',?) WHERE id=?`, repo, abandonWS); err != nil {
		t.Fatal(err)
	}
	call(t, srv, "GET", url, nil, 200, &p)
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 200, nil)
	for _, pr := range p.Pulls {
		pulls, err := gh.Pulls(t.Context(), "sample/shop", pr.Branch)
		if err != nil || len(pulls) != 1 || pulls[0].State != "CLOSED" {
			t.Fatal(pulls, err)
		}
	}
}

func TestAbandonRepoWhitespace(t *testing.T) {
	srv, r, gh := deliveredDrafts(t, false)
	url := wsURL(abandonWS) + "/abandon"
	for _, receipt := range []string{"sample/shop", " sample/shop.git "} {
		if _, err := r.Store.db.Exec(`UPDATE workstreams SET repo=' https://github.com/sample/shop.git/ ',state=json_set(state,'$.prs[0].repo',?) WHERE id=?`, receipt, abandonWS); err != nil {
			t.Fatal(err)
		}
		var p abandonPreview
		call(t, srv, "GET", url, nil, 200, &p)
		if len(p.Pulls) != 1 || p.Pulls[0].Repo != "sample/shop" || !p.Pulls[0].Closable {
			t.Fatal(p)
		}
	}
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 200, nil)
	if !slices.Equal(gh.calls, []string{fmt.Sprintf("close sample/shop#%d", p.Pulls[0].Number)}) {
		t.Fatal(gh.calls)
	}
}

func TestAbandonUnresolvedReads(t *testing.T) {
	srv, r, gh := deliveredDrafts(t, false)
	url := wsURL(abandonWS) + "/abandon"
	// The failed create left both a placeholder and an unresolved marker.
	clear(gh.pulls)
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET phase='failed',state=json_set(json_remove(state,'$.prs[0].number'),
		'$.workstream.phase','failed','$.unresolvedOpens',json_array(json_extract(state,'$.prs[0].branch'))) WHERE id=?`, abandonWS); err != nil {
		t.Fatal(err)
	}
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	if gh.reads != 1 {
		t.Errorf("preview read the branch %d times, want once", gh.reads)
	}
	before := gh.reads
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token}, 200, nil)
	if n := gh.reads - before; n != 2 {
		t.Errorf("confirmation read the branch %d times, want once before and once after cleanup", n)
	}
}

func TestAbandonUnresolvedLayer(t *testing.T) {
	srv, r, gh := deliveredDrafts(t, true)
	url := wsURL(abandonWS) + "/abandon"
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	delete(gh.pulls, "sample/shop#401")
	delete(gh.pulls, fmt.Sprintf("sample/shop#%d", p.Pulls[1].Number))
	// Old failed delivery: first draft opened but neither receipt persisted.
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET phase='failed', state=json_remove(json_set(state,'$.workstream.phase','failed'),'$.prs[0].number','$.prs[1].number') WHERE id=?`, abandonWS); err != nil {
		t.Fatal(err)
	}
	call(t, srv, "GET", url, nil, 409, nil)
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 409, nil)
	if phaseOf(t, r, abandonWS) != "failed" || len(gh.calls) != 0 {
		t.Fatal(gh.calls)
	}
	// With the receipt we can retire it, even on a nested delivery slug.
	first := p.Pulls[0]
	first.Branch += "/refactor"
	gh.pulls[fmt.Sprintf("sample/shop#%d", first.Number)] = ForgePull{Number: first.Number, Branch: first.Branch, State: "OPEN", Draft: true}
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=json_set(state,'$.prs[0].number',?,'$.prs[0].branch',?) WHERE id=?`, first.Number, first.Branch, abandonWS); err != nil {
		t.Fatal(err)
	}
	call(t, srv, "GET", url, nil, 200, &p)
	if len(p.Pulls) != 1 || p.Pulls[0].Branch != first.Branch {
		t.Fatal(p)
	}
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 200, nil)
	if !slices.Equal(gh.calls, []string{fmt.Sprintf("close sample/shop#%d", first.Number)}) {
		t.Fatal(gh.calls)
	}
}

func TestAbandonExplicitOwnership(t *testing.T) {
	srv, r, gh := deliveredDrafts(t, false)
	const ws = abandonWS
	url := wsURL(ws) + "/abandon"
	clear(gh.pulls)
	// Mix:
	// - #601: owned + createdBranch=true on an arbitrary (non-fab/<ws>/<N>-) branch -> INCLUDED
	// - #602: ownership=external even on a fab/<ws>/1-... branch -> EXCLUDED
	// - #603: ownership=owned but createdBranch=false even on a fab/<ws>/2-... branch -> EXCLUDED
	// - #604: legacy schema-1 record (no ownership/createdBranch) on fab/<ws>/3-legacy -> INCLUDED
	gh.pulls["sample/shop#601"] = ForgePull{Number: 601, Branch: "feature/custom-owned", State: "OPEN", Draft: true}
	gh.pulls["sample/shop#602"] = ForgePull{Number: 602, Branch: "fab/" + ws + "/1-ext", State: "OPEN", Draft: true}
	gh.pulls["sample/shop#603"] = ForgePull{Number: 603, Branch: "fab/" + ws + "/2-shared", State: "OPEN", Draft: true}
	gh.pulls["sample/shop#604"] = ForgePull{Number: 604, Branch: "fab/" + ws + "/3-legacy", State: "OPEN", Draft: true}
	prsJSON := fmt.Sprintf(`[
		{"id":"pr:sample/shop#601","repo":"sample/shop","headRepo":"sample/shop","branch":"feature/custom-owned","number":601,"state":"OPEN","draft":true,"ownership":"owned","descriptionPolicy":"managed","createdBranch":true},
		{"id":"pr:sample/shop#602","repo":"sample/shop","headRepo":"sample/shop","branch":"fab/%s/1-ext","number":602,"state":"OPEN","draft":true,"ownership":"external","descriptionPolicy":"preserve","createdBranch":false},
		{"id":"pr:sample/shop#603","repo":"sample/shop","headRepo":"sample/shop","branch":"fab/%s/2-shared","number":603,"state":"OPEN","draft":true,"ownership":"owned","descriptionPolicy":"managed","createdBranch":false},
		{"repo":"sample/shop","branch":"fab/%s/3-legacy","number":604,"state":"OPEN","draft":true}
	]`, ws, ws, ws)
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET state=json_set(state,'$.prs',json(?)) WHERE id=?`, prsJSON, ws); err != nil {
		t.Fatal(err)
	}
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	var nums []int
	for _, pr := range p.Pulls {
		nums = append(nums, pr.Number)
	}
	if !slices.Equal(nums, []int{601, 604}) {
		t.Fatalf("abandon preview pulls = %v (full: %+v), want [601, 604]", nums, p.Pulls)
	}
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 200, nil)
	if !slices.Equal(gh.calls, []string{"close sample/shop#601", "close sample/shop#604"}) {
		t.Fatalf("abandon closed %v, want only #601 and #604", gh.calls)
	}
}

func TestAbandonUnresolvedArbitraryBranchAfterSteer(t *testing.T) {
	srv, r, gh := deliveredDrafts(t, false)
	const ws = abandonWS
	url := wsURL(ws) + "/abandon"
	clear(gh.pulls)
	// A failed open on an arbitrary branch left it in unresolvedOpens, and a
	// subsequent steer replaced state.prs with a different branch.
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET phase='failed', state=json_set(state,
		'$.workstream.phase','failed',
		'$.prs',json('[{"id":"new:feature/new-attempt","repo":"sample/shop","headRepo":"sample/shop","branch":"feature/new-attempt","ownership":"owned","descriptionPolicy":"managed","createdBranch":true}]'),
		'$.unresolvedOpens',json('["feature/old-attempt"]')) WHERE id=?`, ws); err != nil {
		t.Fatal(err)
	}
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token}, 200, nil)
	if phaseOf(t, r, ws) != "abandoned" {
		t.Fatalf("expected abandoned, got %s", phaseOf(t, r, ws))
	}
}

func TestAbandonCrossForkExternalPRNeverOfferedToClose(t *testing.T) {
	srv, r, gh := deliveredDrafts(t, false)
	const ws = abandonWS
	url := wsURL(ws) + "/abandon"
	clear(gh.pulls)
	gh.pulls["dagger/dagger#15509"] = ForgePull{Number: 15509, Branch: "fix-inline-module-receiver", State: "OPEN", Draft: false, Fork: true}
	prsJSON := `[{"id":"pr:dagger/dagger#15509","repo":"dagger/dagger","headRepo":"vito/dagger","branch":"fix-inline-module-receiver","base":"main","number":15509,"url":"https://github.com/dagger/dagger/pull/15509","state":"OPEN","draft":false,"head":"aaa1111","pinnedHead":"aaa1111","ownership":"external","descriptionPolicy":"preserve","createdBranch":false}]`
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET repo='dagger/dagger', state=json_set(state,'$.workstream.repo','dagger/dagger','$.prs',json(?)) WHERE id=?`, prsJSON, ws); err != nil {
		t.Fatal(err)
	}
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	if len(p.Pulls) != 0 {
		t.Fatalf("abandon preview must never offer to close external cross-fork PR, got %+v", p.Pulls)
	}
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 200, nil)
	if len(gh.calls) != 0 {
		t.Fatalf("abandon must make zero GitHub close calls for external PR, got %v", gh.calls)
	}
	if phaseOf(t, r, ws) != "abandoned" {
		t.Fatalf("expected abandoned, got %s", phaseOf(t, r, ws))
	}
}

func TestAbandonCrossForkOwnedPR(t *testing.T) {
	srv, r, gh := deliveredDrafts(t, false)
	const ws = abandonWS
	url := wsURL(ws) + "/abandon"
	clear(gh.pulls)
	gh.pulls["dagger/dagger#15600"] = ForgePull{Number: 15600, Branch: "fab/" + ws + "/prereq", State: "OPEN", Draft: true, Fork: true, HeadRepo: "vito/dagger"}
	gh.pulls["dagger/dagger#15509"] = ForgePull{Number: 15509, Branch: "fix-inline-module-receiver", State: "OPEN", Draft: false, Fork: true, HeadRepo: "vito/dagger"}
	prsJSON := fmt.Sprintf(`[
		{"id":"pr:dagger/dagger#15600","repo":"dagger/dagger","headRepo":"vito/dagger","branch":"fab/%s/prereq","base":"main","number":15600,"url":"https://github.com/dagger/dagger/pull/15600","state":"OPEN","draft":true,"ownership":"owned","descriptionPolicy":"managed","createdBranch":true},
		{"id":"pr:dagger/dagger#15509","repo":"dagger/dagger","headRepo":"vito/dagger","branch":"fix-inline-module-receiver","base":"fab/%s/prereq","number":15509,"url":"https://github.com/dagger/dagger/pull/15509","state":"OPEN","draft":false,"ownership":"external","descriptionPolicy":"preserve","createdBranch":false}
	]`, ws, ws)
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET repo='dagger/dagger', state=json_set(state,'$.workstream.repo','dagger/dagger','$.prs',json(?)) WHERE id=?`, prsJSON, ws); err != nil {
		t.Fatal(err)
	}
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	if len(p.Pulls) != 1 || p.Pulls[0].Number != 15600 || p.Pulls[0].HeadRepo != "vito/dagger" {
		t.Fatalf("abandon preview pulls = %+v, want only owned fork PR #15600", p.Pulls)
	}
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 200, nil)
	if !slices.Equal(gh.calls, []string{"close dagger/dagger#15600"}) {
		t.Fatalf("abandon closed %v, want only dagger/dagger#15600", gh.calls)
	}
	if phaseOf(t, r, ws) != "abandoned" {
		t.Fatalf("expected abandoned, got %s", phaseOf(t, r, ws))
	}
}

func TestAbandonUnresolvedCrossForkDraftRefused(t *testing.T) {
	srv, r, gh := deliveredDrafts(t, false)
	const ws = abandonWS
	url := wsURL(ws) + "/abandon"
	clear(gh.pulls)
	// An unresolved fork open whose placeholder was dropped after a steer:
	// Abandon must check fork headRepo too and refuse when an unaccounted-for
	// open PR exists on that branch in the fork.
	gh.pulls["dagger/dagger#15605"] = ForgePull{Number: 15605, Branch: "fab/" + ws + "/lost-open", State: "OPEN", Draft: true, Fork: true, HeadRepo: "vito/dagger"}
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET repo='dagger/dagger', phase='failed', state=json_set(state,
		'$.workstream.repo','dagger/dagger',
		'$.workstream.phase','failed',
		'$.prs',json('[{"id":"pr:dagger/dagger#15509","repo":"dagger/dagger","headRepo":"vito/dagger","branch":"fix-ext","number":15509,"state":"OPEN","draft":false,"ownership":"external","descriptionPolicy":"preserve","createdBranch":false}]'),
		'$.unresolvedOpens',json(?)) WHERE id=?`, fmt.Sprintf(`["fab/%s/lost-open"]`, ws), ws); err != nil {
		t.Fatal(err)
	}
	call(t, srv, "GET", url, nil, 409, nil)
}

type oldHeldFactory struct{ Factory }

func (f oldHeldFactory) Machine(ctx context.Context, ws string) (Machine, error) {
	if ws == abandonWS {
		return Machine{}, nil // old machine lacks the abandonment edge
	}
	return f.Factory.Machine(ctx, ws)
}

func parkedDraft(t *testing.T) (*httptest.Server, *Runner, *fakeGitHub) {
	t.Helper()
	srv, r, gh := deliveredDrafts(t, false)
	ctx := t.Context()
	const ws = abandonWS
	const id = ws + "/which"
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": id, "kind": "QUESTION", "blocking": true, "text": "Which format?"}, 201, nil)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": ws + "/data", "kind": "RESULT", "text": "Prior investigation"}, 201, nil)
	if _, err := r.Steer(ctx, ws, "Revisit format"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "parked", func() bool {
		w, _, _ := r.Store.Workstream(ctx, ws)
		return w.Phase == "build" && slices.Equal(w.WaitingOn, []string{id})
	})
	return srv, r, gh
}

func TestAbandonReleasedBuilder(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	e.builderHead = strings.Repeat("a", 40)
	e.agents["builder"] = "IDLE"
	r, ctx := newTestRunner(t, e)
	if _, err := e.Session(ctx, upgradeWS); err != nil {
		t.Fatal(err)
	}
	failedGate(t, r, "builder", e.builderHead)
	_, info, _ := e.HeldSession(upgradeWS)
	if _, err := r.upgradeSession(ctx, upgradeWS, generation(info)); err != nil {
		t.Fatal(err)
	}
	e.lose("builder")
	w, state, _ := r.Store.Workstream(ctx, upgradeWS)
	p, err := r.planAbandon(ctx, w, State(state))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.abandon(ctx, upgradeWS, abandonOptions{DeleteOptions: DeleteOptions{Token: p.Token}}); err != nil {
		t.Fatal(err)
	}
}

func TestAbandonParkedAfterSessionLoss(t *testing.T) {
	srv, r, gh := parkedDraft(t)
	ctx := t.Context()
	e := r.Sessions.(*fakeGQL)
	_, old, held := e.HeldSession(abandonWS)
	if !held || old.Housekeeping {
		t.Fatal(old)
	}
	_, raw, _ := r.Store.Workstream(ctx, abandonWS)
	for _, a := range State(raw).Agents() {
		if a.Role == "builder" {
			e.lose(a.Handle)
		}
	}
	e.Release(abandonWS)
	if err := r.Store.EndSessions(ctx, abandonWS); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Tick(ctx, abandonWS); err != nil {
		t.Fatal(err)
	}
	eventually(t, "replacement holder", func() bool { return e.Held(abandonWS) })
	url := wsURL(abandonWS) + "/abandon"
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	for _, trace := range []string{"unknown", old.TraceID} {
		if _, err := r.Store.db.Exec(`UPDATE agents SET state='LOST',trace_id=? WHERE ws=? AND role='builder'`, trace, abandonWS); err != nil {
			t.Fatal(err)
		}
		want := 409
		if trace == old.TraceID {
			want = 200
		}
		call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, want, nil)
	}
	if len(gh.calls) != 1 || phaseOf(t, r, abandonWS) != "abandoned" {
		t.Fatal(gh.calls)
	}
}

func TestAbandonStoppedBuilder(t *testing.T) {
	srv, r, gh := parkedDraft(t)
	url := wsURL(abandonWS) + "/abandon"
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	_, raw, _ := r.Store.Workstream(t.Context(), abandonWS)
	for _, a := range State(raw).Agents() {
		if a.Role == "builder" {
			if _, err := r.StopAgent(t.Context(), a.Handle); err != nil {
				t.Fatal(err)
			}
		}
	}
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 200, nil)
	if len(gh.calls) != 1 || phaseOf(t, r, abandonWS) != "abandoned" {
		t.Fatal(gh.calls)
	}
}

func TestAbandonBusyBuilder(t *testing.T) {
	srv, r, gh := parkedDraft(t)
	url := wsURL(abandonWS) + "/abandon"
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	e := r.Sessions.(*fakeGQL)
	e.mu.Lock()
	e.afterSend = "RUNNING"
	e.mu.Unlock()
	_, raw, _ := r.Store.Workstream(t.Context(), abandonWS)
	for _, a := range State(raw).Agents() {
		if a.Role == "builder" {
			if _, err := r.Send(t.Context(), a.Handle, "save the work first", false); err != nil {
				t.Fatal(err)
			}
		}
	}
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 409, nil)
	if len(gh.calls) != 0 || !r.SessionHeld(t.Context(), abandonWS) {
		t.Fatal(gh.calls)
	}
}

func TestAbandonQuestionChain(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprintf("shared=%t", shared), func(t *testing.T) {
			srv, r, _ := parkedDraft(t)
			url := wsURL(abandonWS) + "/abandon"
			const first, second = abandonWS + "/which", abandonWS + "/more"
			call(t, srv, "POST", "/v1/notes", map[string]any{"id": second, "kind": "QUESTION", "text": "What else?", "blockedBy": []string{first}}, 201, nil)
			if shared {
				call(t, srv, "POST", "/v1/notes", map[string]any{"id": "sample/other", "kind": "TASK", "text": "Other", "blockedBy": []string{second}}, 201, nil)
			}
			var p abandonPreview
			call(t, srv, "GET", url, nil, 200, &p)
			if shared && len(p.Shared) != 2 || !shared && !slices.Equal(p.Questions, []string{second, first}) {
				t.Fatal(p)
			}
			call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 200, nil)
			x, err := r.Store.NoteIndex(t.Context())
			if err != nil || x.Notes[first].NeedsAnswer() != shared || x.Notes[second].NeedsAnswer() != shared {
				t.Fatal("unexpected question status", err)
			}
		})
	}
}

func TestAbandonSharedQuestion(t *testing.T) {
	srv, r, gh := parkedDraft(t)
	url := wsURL(abandonWS) + "/abandon"
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "sample/other", "kind": "TASK", "text": "Other", "blockedBy": p.Questions}, 201, nil)
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 409, nil)
	call(t, srv, "GET", url, nil, 200, &p)
	if len(gh.calls) != 0 || len(p.Questions) != 0 || len(p.Shared) != 1 {
		t.Fatal(p, gh.calls)
	}
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 200, nil)
	x, err := r.Store.NoteIndex(t.Context())
	if err != nil || !x.Blocked("sample/other") || !x.Notes[abandonWS+"/which"].NeedsAnswer() {
		t.Fatal("lost shared decision", err)
	}
	var relay NoteRelay
	call(t, srv, "POST", noteURL(abandonWS+"/which")+"/answer", map[string]any{"answer": "CSV", "reopen": true}, 200, &relay)
	if len(relay.Steered)+len(relay.SentTo) != 0 || !slices.Equal(relay.Ready, []string{"sample/other"}) || phaseOf(t, r, abandonWS) != "abandoned" {
		t.Fatal(relay)
	}
}

func TestAbandonParkedAfterSteer(t *testing.T) {
	srv, r, gh := parkedDraft(t)
	ctx := t.Context()
	const ws = abandonWS
	const id = ws + "/which"
	url := wsURL(ws) + "/abandon"
	var p abandonPreview
	call(t, srv, "GET", url, nil, 200, &p)
	if !slices.Equal(p.Questions, []string{id}) || len(p.Pulls) != 1 || !p.Pulls[0].Closable {
		t.Fatal(p)
	}
	before, _ := r.Store.count(ctx, `SELECT count(*) FROM events WHERE ws=? AND kind='steer'`, ws)
	r.Factory = oldHeldFactory{r.Factory}
	call(t, srv, "POST", url, DeleteOptions{Token: p.Token, CloseDraftPRs: true}, 200, nil)
	eventually(t, "released", func() bool { return !r.SessionHeld(ctx, ws) })
	w, _, _ := r.Store.Workstream(ctx, ws)
	if w.Phase != "abandoned" || len(w.WaitingOn) != 0 || len(gh.calls) != 1 {
		t.Fatal(w, gh.calls)
	}
	for _, n := range []string{id, ws} {
		note, _, err := r.Store.Note(ctx, n)
		if err != nil || note.Status != "DROPPED" || note.Rev != 2 {
			t.Fatal(note, err)
		}
	}
	if n, _, _ := r.Store.Note(ctx, ws+"/data"); n.Text != "Prior investigation" {
		t.Fatal(n)
	}
	var needs struct{ Needs []Need }
	call(t, srv, "GET", "/v1/needs", nil, 200, &needs)
	if len(needs.Needs) > 0 {
		t.Fatal(needs)
	}
	if _, err := r.Steer(ctx, ws, "Restart"); !errors.Is(err, errAbandoned) {
		t.Fatal(err)
	}
	if _, err := r.Tick(ctx, ws); !errors.Is(err, errAbandoned) {
		t.Fatal(err)
	}
	agents, _ := r.Store.Agents(ctx, ws)
	for _, a := range agents {
		if a.Role == "builder" {
			call(t, srv, "POST", "/v1/agents/"+urlpkg.PathEscape(a.Handle)+"/send", map[string]string{"text": "restart"}, 409, nil)
			call(t, srv, "POST", "/v1/agents/"+urlpkg.PathEscape(a.Handle)+"/resume", nil, 409, nil)
		}
	}
	after, _ := r.Store.count(ctx, `SELECT count(*) FROM events WHERE ws=? AND kind='steer'`, ws)
	if before != after {
		t.Fatal("steer after abandon")
	}
}
