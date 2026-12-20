package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

type previewFakeGitHub struct {
	mu       sync.Mutex
	pulls    map[string]PullDetails
	branches map[string]string
	closed   map[string]bool
}

func (g *previewFakeGitHub) Branches(context.Context, string, string) ([]string, error) {
	return []string{}, nil
}

func (g *previewFakeGitHub) Pulls(_ context.Context, repo, branch string) ([]GitHubPull, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := []GitHubPull{}
	for _, p := range g.pulls {
		if strings.EqualFold(deliveryRepo(p.Repo), deliveryRepo(repo)) && p.Branch == branch {
			st := p.State
			if g.closed[fmt.Sprintf("%s#%d", deliveryRepo(p.Repo), p.Number)] {
				st = "CLOSED"
			}
			out = append(out, GitHubPull{
				Number:   p.Number,
				URL:      p.URL,
				State:    st,
				Draft:    p.Draft,
				Branch:   p.Branch,
				Fork:     !strings.EqualFold(deliveryRepo(p.HeadRepo), deliveryRepo(p.Repo)),
				HeadRepo: p.HeadRepo,
			})
		}
	}
	return out, nil
}

func (g *previewFakeGitHub) ClosePull(_ context.Context, repo string, number int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed == nil {
		g.closed = map[string]bool{}
	}
	g.closed[fmt.Sprintf("%s#%d", deliveryRepo(repo), number)] = true
	return nil
}

func (g *previewFakeGitHub) DeleteBranch(context.Context, string, string) error { return nil }

func (g *previewFakeGitHub) PullDetails(_ context.Context, repo string, number int) (PullDetails, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := fmt.Sprintf("%s#%d", strings.ToLower(deliveryRepo(repo)), number)
	p, ok := g.pulls[key]
	if !ok {
		return PullDetails{}, fmt.Errorf("pull request %s#%d not found", repo, number)
	}
	if g.closed[fmt.Sprintf("%s#%d", deliveryRepo(repo), number)] {
		p.State = "CLOSED"
	}
	return p, nil
}

func (g *previewFakeGitHub) BranchHead(_ context.Context, repo, branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := strings.ToLower(deliveryRepo(repo)) + ":" + branch
	sha, ok := g.branches[key]
	if !ok {
		return "", fmt.Errorf("branch %s not found in %s", branch, repo)
	}
	return sha, nil
}

func startDemoDeliveryPreview(t *testing.T, ws, brief string) (*httptest.Server, *Runner) {
	t.Helper()
	srv, r := apiServer(t)
	r.GitHub = &DemoGitHub{Store: r.Store}
	ctx := t.Context()
	call(t, srv, "POST", "/v1/workstreams", map[string]string{
		"title": "Delivery preview test",
		"path":  ws,
		"repo":  "vito/fab",
		"brief": brief,
	}, 201, nil)
	eventually(t, "delivery-preview question", func() bool {
		qs, _ := r.Store.Questions(ctx, ws, true)
		return len(qs) == 1 && qs[0].Kind == "delivery-preview"
	})
	return srv, r
}

func TestDeliveryPreviewAndConfirm(t *testing.T) {
	const ws = "fab/delivery/preview-mixed"
	srv, r := startDemoDeliveryPreview(t, ws, "Exercise delivery preview for mixed stack and close.")
	ctx := t.Context()

	// Preview appears in Needs You ranked like other active workstream questions.
	var needsResp struct {
		Needs []Need `json:"needs"`
	}
	call(t, srv, "GET", "/v1/needs", nil, 200, &needsResp)
	found := false
	for _, nd := range needsResp.Needs {
		if nd.Kind == "question" && nd.WS == ws && nd.Question != nil && nd.Question.Kind == "delivery-preview" {
			found = true
			if nd.Leverage <= 0 || !slices.Contains(nd.Blocks, ws) {
				t.Fatalf("expected active workstream leverage on delivery-preview need, got %+v", nd)
			}
		}
	}
	if !found {
		t.Fatalf("delivery-preview question missing from /v1/needs: %+v", needsResp.Needs)
	}

	// GET /delivery-preview returns structured ops + digest token.
	var preview DeliveryPreview
	call(t, srv, "GET", wsURL(ws)+"/delivery-preview", nil, 200, &preview)
	if preview.Token == "" || preview.Blocked || len(preview.Ops) != 3 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	if !hasDeliveryPreviewAction(preview.Ops[0], "create") || preview.Ops[0].RequiresApproval {
		t.Fatalf("op 0 should be auto-tier create, got %+v", preview.Ops[0])
	}
	extOp := preview.Ops[1]
	for _, want := range []string{"force-with-lease", "retarget", "edit metadata"} {
		if !hasDeliveryPreviewAction(extOp, want) {
			t.Fatalf("op 1 missing action %q: %+v", want, extOp.Actions)
		}
	}
	if !extOp.RequiresApproval || !extOp.BaseChanged || !extOp.TitleChanged || !extOp.BodyChanged || extOp.OldBody == "" || extOp.NewBody == "" {
		t.Fatalf("op 1 metadata/retarget diff missing: %+v", extOp)
	}
	closeOp := preview.Ops[2]
	if !hasDeliveryPreviewAction(closeOp, "close") || !closeOp.RequiresApproval || closeOp.Reason == "" {
		t.Fatalf("op 2 should be approval-required close with reason: %+v", closeOp)
	}

	// Raw /v1/questions/{id}/answer must not bypass Delivery Preview or Abandon preview.
	qURL := "/v1/questions/" + strings.ReplaceAll(preview.Question.ID, "/", "%2F") + "/answer"
	call(t, srv, "POST", qURL, map[string]any{"answer": "Deliver"}, http.StatusConflict, nil)
	call(t, srv, "POST", qURL, map[string]any{"answer": "Abandon"}, http.StatusConflict, nil)

	// Missing or bad token is rejected with 409 + fresh preview.
	var conflict struct {
		Error   string           `json:"error"`
		Preview *DeliveryPreview `json:"preview"`
	}
	call(t, srv, "POST", wsURL(ws)+"/delivery-preview", map[string]any{"action": "deliver", "token": "wrong-token"}, http.StatusConflict, &conflict)
	if conflict.Preview == nil || conflict.Preview.Token != preview.Token {
		t.Fatalf("expected 409 with fresh preview, got %+v", conflict)
	}

	// Confirming with the exact token executes ops and leaves owned draft open in deliver.
	call(t, srv, "POST", wsURL(ws)+"/delivery-preview", map[string]any{
		"action":   "deliver",
		"token":    preview.Token,
		"expected": preview.Question.Instance,
	}, http.StatusOK, nil)

	eventually(t, "ops delivered", func() bool {
		w, raw, err := r.Store.Workstream(ctx, ws)
		if err != nil || w.Phase != "deliver" {
			return false
		}
		var st demoState
		return json.Unmarshal(raw, &st) == nil && len(st.Questions) == 0 && len(st.PendingOps) == 0 && len(st.PRs) == 3
	})
	// No preview remains after delivery completes.
	call(t, srv, "GET", wsURL(ws)+"/delivery-preview", nil, http.StatusConflict, nil)
}

func TestDeliveryPreviewExternalOnlyCompletesDone(t *testing.T) {
	const ws = "fab/delivery/preview-ext"
	srv, r := startDemoDeliveryPreview(t, ws, "Exercise external-only delivery preview.")
	ctx := t.Context()

	var preview DeliveryPreview
	call(t, srv, "GET", wsURL(ws)+"/delivery-preview", nil, 200, &preview)
	if len(preview.Ops) != 1 || !hasDeliveryPreviewAction(preview.Ops[0], "force-with-lease") || !preview.Ops[0].RequiresApproval {
		t.Fatalf("unexpected external-only preview: %+v", preview)
	}

	call(t, srv, "POST", wsURL(ws)+"/delivery-preview", map[string]any{
		"action": "deliver",
		"token":  preview.Token,
	}, http.StatusOK, nil)

	eventually(t, "external-only done", func() bool {
		w, _, err := r.Store.Workstream(ctx, ws)
		return err == nil && w.Phase == "done"
	})
}

func TestDeliveryPreviewStaleRemoteHeadAndMetadata(t *testing.T) {
	const ws = "fab/delivery/preview-stale"
	srv, r := startDemoDeliveryPreview(t, ws, "Exercise external-only delivery preview.")

	const (
		oldSHA    = "a1b2c3d4e5f60000000000000000000000000001"
		movedSHA  = "9999999999990000000000000000000000000099"
		stagedSHA = "d1e2f3a4b5c60000000000000000000000000001"
	)
	gh := &previewFakeGitHub{
		pulls: map[string]PullDetails{
			"vito/fab#15509": {
				Repo:     "vito/fab",
				HeadRepo: "vito/fork-fab",
				Number:   15509,
				URL:      "https://github.com/vito/fab/pull/15509",
				Branch:   "fix-inline-receiver",
				Base:     "main",
				Head:     oldSHA,
				State:    "OPEN",
				Draft:    false,
				Title:    "Fix inline module receiver",
				Body:     "Original body.",
			},
		},
		branches: map[string]string{
			"vito/fork-fab:fab/" + ws + "/stage-1": stagedSHA,
		},
	}
	r.GitHub = gh

	var p1 DeliveryPreview
	call(t, srv, "GET", wsURL(ws)+"/delivery-preview", nil, 200, &p1)
	if p1.Blocked {
		t.Fatalf("expected unblocked preview initially, got %+v", p1)
	}

	// 1. Remote title changes on GitHub -> token changes -> 409 Conflict with refreshed preview.
	gh.mu.Lock()
	pr := gh.pulls["vito/fab#15509"]
	pr.Title = "Renamed on GitHub"
	gh.pulls["vito/fab#15509"] = pr
	gh.mu.Unlock()

	var conflictMeta struct {
		Error   string           `json:"error"`
		Preview *DeliveryPreview `json:"preview"`
	}
	call(t, srv, "POST", wsURL(ws)+"/delivery-preview", map[string]any{"token": p1.Token}, http.StatusConflict, &conflictMeta)
	if conflictMeta.Preview == nil || conflictMeta.Preview.Token == p1.Token || conflictMeta.Preview.Blocked {
		t.Fatalf("expected refreshed unblocked preview on title edit, got %+v", conflictMeta)
	}

	// 2. Remote target head moves -> headDrifted + blocked -> 409 even with the new token.
	gh.mu.Lock()
	pr = gh.pulls["vito/fab#15509"]
	pr.Head = movedSHA
	gh.pulls["vito/fab#15509"] = pr
	gh.mu.Unlock()

	var conflictHead struct {
		Error   string           `json:"error"`
		Preview *DeliveryPreview `json:"preview"`
	}
	call(t, srv, "POST", wsURL(ws)+"/delivery-preview", map[string]any{"token": conflictMeta.Preview.Token}, http.StatusConflict, &conflictHead)
	if conflictHead.Preview == nil || !conflictHead.Preview.Blocked || !conflictHead.Preview.Ops[0].HeadDrifted {
		t.Fatalf("expected blocked headDrifted preview, got %+v", conflictHead)
	}
	// Confirming with the drifted preview's token is STILL refused because it is blocked.
	call(t, srv, "POST", wsURL(ws)+"/delivery-preview", map[string]any{"token": conflictHead.Preview.Token}, http.StatusConflict, nil)
}

func TestDeliveryPreviewSteerReturnsToBuildAndInvalidatesToken(t *testing.T) {
	const ws = "fab/delivery/preview-steer"
	srv, r := startDemoDeliveryPreview(t, ws, "Exercise delivery preview for steer.")
	ctx := t.Context()

	var p1 DeliveryPreview
	call(t, srv, "GET", wsURL(ws)+"/delivery-preview", nil, 200, &p1)

	// Empty steer text is rejected with 400.
	call(t, srv, "POST", wsURL(ws)+"/delivery-preview", map[string]any{"action": "steer", "text": "   "}, http.StatusBadRequest, nil)

	// Valid steer returns cleanly to build and closes the old preview question.
	call(t, srv, "POST", wsURL(ws)+"/delivery-preview", map[string]any{"action": "steer", "text": "Keep legacy PR open instead of closing it."}, http.StatusAccepted, nil)

	// Wait until the new round reaches delivery-preview again (with a new question instance & token).
	eventually(t, "rebuilt delivery preview", func() bool {
		qs, _ := r.Store.Questions(ctx, ws, true)
		return len(qs) == 1 && qs[0].Kind == "delivery-preview" && qs[0].Instance != p1.Question.Instance
	})

	// Old token from before the steer must be rejected with 409!
	var stale struct {
		Error   string           `json:"error"`
		Preview *DeliveryPreview `json:"preview"`
	}
	call(t, srv, "POST", wsURL(ws)+"/delivery-preview", map[string]any{"token": p1.Token}, http.StatusConflict, &stale)
	if stale.Preview == nil || stale.Preview.Token == p1.Token {
		t.Fatalf("expected fresh token after steer, got %+v", stale)
	}
}

func TestDeliveryPreviewAbandonDelegatesToAbandonPreview(t *testing.T) {
	const ws = "fab/delivery/preview-abandon"
	srv, r := startDemoDeliveryPreview(t, ws, "Exercise external-only delivery preview.")
	ctx := t.Context()

	var dp DeliveryPreview
	call(t, srv, "GET", wsURL(ws)+"/delivery-preview", nil, 200, &dp)

	var ap abandonPreview
	call(t, srv, "GET", wsURL(ws)+"/abandon", nil, 200, &ap)
	call(t, srv, "POST", wsURL(ws)+"/abandon", map[string]any{
		"token":    ap.Token,
		"question": dp.Question.Key,
		"answer":   "Abandon",
		"expected": dp.Question.Instance,
	}, 200, nil)

	w, _, err := r.Store.Workstream(ctx, ws)
	if err != nil || w.Phase != "abandoned" {
		t.Fatalf("expected abandoned after Abandon preview confirm, got phase=%q err=%v", w.Phase, err)
	}
}

func TestDeliveryPreviewNonStagedUpdateDriftAndDisplay(t *testing.T) {
	const (
		ws       = "fab/delivery/preview-meta-only"
		reviewed = "a1b2c3d4e5f60000000000000000000000000001"
		moved    = "9999999999990000000000000000000000000099"
	)
	srv, r := startDemoDeliveryPreview(t, ws, "Exercise external-only delivery preview.")

	// Rewrite state.pendingOps to a non-staged (from == "") title-only edit on #15509.
	_, raw, err := r.Store.Workstream(t.Context(), ws)
	if err != nil {
		t.Fatal(err)
	}
	var st demoState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	num := 15509
	newTitle := "Revised external PR title"
	st.PendingOps = []pendingOpRecord{{
		Op:           "update",
		ID:           "pr:vito/fab#15509",
		Branch:       "fix-inline-receiver",
		Repo:         "vito/fab",
		HeadRepo:     "vito/fork-fab",
		Number:       &num,
		From:         "",
		FromHead:     reviewed,
		ExpectedHead: "bbbbbbbbbbbb0000000000000000000000000000", // pin before the direct push
		Title:        &newTitle,
		Pushed:       true,
		Cleaned:      true,
	}}
	patched, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Store.db.Exec(`UPDATE workstreams SET state = ? WHERE id = ?`, string(patched), ws); err != nil {
		t.Fatal(err)
	}

	gh := &previewFakeGitHub{
		pulls: map[string]PullDetails{
			"vito/fab#15509": {
				Repo:     "vito/fab",
				HeadRepo: "vito/fork-fab",
				Number:   15509,
				URL:      "https://github.com/vito/fab/pull/15509",
				Branch:   "fix-inline-receiver",
				Base:     "main",
				Head:     reviewed,
				State:    "OPEN",
				Draft:    false,
				Title:    "Fix inline module receiver",
				Body:     "Original body.",
			},
		},
		branches: map[string]string{
			"vito/fork-fab:fix-inline-receiver": reviewed,
		},
	}
	r.GitHub = gh

	// 1. Healthy metadata-only update: actions=["edit metadata"] (no fast-forward), NewSHA="", unblocked.
	var okPreview DeliveryPreview
	call(t, srv, "GET", wsURL(ws)+"/delivery-preview", nil, 200, &okPreview)
	if okPreview.Blocked || len(okPreview.Ops) != 1 {
		t.Fatalf("expected unblocked single-op preview, got %+v", okPreview)
	}
	op := okPreview.Ops[0]
	if !slices.Equal(op.Actions, []string{"edit metadata"}) || op.NewSHA != "" || op.OldSHA != reviewed {
		t.Fatalf("expected edit-metadata-only with empty NewSHA, got actions=%v old=%q new=%q", op.Actions, op.OldSHA, op.NewSHA)
	}

	// 2. BranchHead lookup error alone blocks confirmation with 409.
	gh.mu.Lock()
	delete(gh.branches, "vito/fork-fab:fix-inline-receiver")
	gh.mu.Unlock()

	var missingBranch struct {
		Error   string           `json:"error"`
		Preview *DeliveryPreview `json:"preview"`
	}
	call(t, srv, "POST", wsURL(ws)+"/delivery-preview", map[string]any{"token": okPreview.Token}, http.StatusConflict, &missingBranch)
	if missingBranch.Preview == nil || !missingBranch.Preview.Blocked || !missingBranch.Preview.Ops[0].Stale {
		t.Fatalf("expected blocked preview when BranchHead errors on non-staged op, got %+v", missingBranch)
	}

	// 3. Moved live PR head with missing branch ref marks HeadDrifted + Stale, keeps actions=["edit metadata"], and refuses 409.
	gh.mu.Lock()
	pr := gh.pulls["vito/fab#15509"]
	pr.Head = moved
	gh.pulls["vito/fab#15509"] = pr
	gh.mu.Unlock()

	var drifted DeliveryPreview
	call(t, srv, "GET", wsURL(ws)+"/delivery-preview", nil, 200, &drifted)
	if !drifted.Blocked || !drifted.Ops[0].HeadDrifted || !drifted.Ops[0].Stale || !slices.Equal(drifted.Ops[0].Actions, []string{"edit metadata"}) {
		t.Fatalf("expected blocked drifted edit-metadata op without bogus fast-forward, got %+v", drifted.Ops[0])
	}
	op = drifted.Ops[0]
	if op.ExpectedSHA != reviewed || op.OldSHA != moved || !strings.Contains(strings.Join(op.Warnings, "\n"), shortSHA(reviewed)+" to "+shortSHA(moved)) {
		t.Fatalf("drift pill and warning should compare reviewed head with live head: %+v", op)
	}
	call(t, srv, "POST", wsURL(ws)+"/delivery-preview", map[string]any{"token": drifted.Token}, http.StatusConflict, nil)
}
