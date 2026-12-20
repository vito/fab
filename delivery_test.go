package fab

import (
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestStackContinuation(t *testing.T) {
	var cur deliveryState
	if err := json.Unmarshal([]byte(`{"plan":{"layers":[{"branch":"1-a"},{"branch":"2-b"}]},"prs":[
		{"branch":"1-a","number":1,"state":"MERGED"},{"branch":"2-b","number":2,"state":"OPEN"}]}`), &cur); err != nil {
		t.Fatal(err)
	}
	upper := []proposedLayer{{Layer: 2, Branch: "2-b"}}
	upperAt1 := []proposedLayer{{Layer: 1, Branch: "2-b"}}
	grown := []proposedLayer{{Layer: 1, Branch: "2-b"}, {Layer: 2, Branch: "feature/c"}}
	grownFull := []proposedLayer{{Layer: 1, Branch: "1-a"}, {Layer: 2, Branch: "2-b"}, {Layer: 3, Branch: "feature/c"}}
	reusedAppend := []proposedLayer{{Layer: 1, Branch: "2-b"}, {Layer: 2, Branch: "1-a"}}
	fresh := []proposedLayer{{Layer: 1, Branch: "1-new"}}
	if !cur.acceptsPlan(upper) || !cur.acceptsPlan(upperAt1) || cur.acceptsPlan(fresh) {
		t.Fatal("must continue the surviving stack")
	}
	if !cur.acceptsPlan(grown) || !cur.acceptsPlan(grownFull) {
		t.Fatal("partially merged stack must allow appending new layers on top of surviving PRs")
	}
	if cur.acceptsPlan(reusedAppend) {
		t.Fatal("must refuse reusing an already-merged branch name for an appended layer")
	}
	overflow := []proposedLayer{
		{Layer: 1, Branch: "2-b"}, {Layer: 2, Branch: "c"}, {Layer: 3, Branch: "d"}, {Layer: 4, Branch: "e"},
		{Layer: 5, Branch: "f"}, {Layer: 6, Branch: "g"}, {Layer: 7, Branch: "h"}, {Layer: 8, Branch: "i"},
	}
	if cur.acceptsPlan(overflow) {
		t.Fatal("must refuse growing a partially merged stack past 8 total layers")
	}
	cur.PRs[1].State = "MERGED"
	if cur.acceptsPlan(upper) || !cur.acceptsPlan(fresh) {
		t.Fatal("no survivors: start at 1")
	}
	cur.Plan.Layers = cur.Plan.Layers[:1]
	reused := []proposedLayer{{Layer: 1, Branch: "1-a"}, {Layer: 2, Branch: "2-new"}}
	if cur.acceptsPlan(reused) || !cur.acceptsPlan(reused[:1]) {
		t.Fatal("a merged single PR cannot become the retired base of a new stack")
	}
}

func TestDeliveryBranchValidation(t *testing.T) {
	for _, ok := range []string{"fab/ws/fix", "fab/ws/1-fix", "feature/my-branch", "fix_1.2"} {
		if !validPlanBranch(ok, "main") {
			t.Errorf("expected %q to be valid", ok)
		}
	}
	for _, bad := range []string{"", "main", "bad..branch", "-dash", "/leading", "trailing/", "foo.lock", "a//b", "a/.b", "a b"} {
		if validPlanBranch(bad, "main") {
			t.Errorf("expected %q to be invalid", bad)
		}
	}
	if validPlanBranch("develop", "develop") {
		t.Error("must refuse delivering on custom base branch")
	}
}

func TestDeliveryJournal(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "fab.db")
	var st *Store
	open := func() {
		var err error
		st, err = OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	open()
	defer func() { st.Close() }()
	const ws = "test/build"
	_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: ws, Title: "build"})
	if err != nil {
		t.Fatal(err)
	}
	const build = `{"workstream":{"id":"test/build","phase":"build"},"agents":[{"role":"builder","handle":"B"}],"round":{"build":2,"gate":1,"repairGate":1},"lastGate":{"round":1,"verdict":"BLOCK","review":{"findings":[{"number":1}]}}}`
	if err = st.StepStarted(ctx, ev.Seq); err != nil {
		t.Fatal(err)
	}
	if _, err = st.deliveryEvent(ctx, &ev, State(build), ev.Body); err != nil {
		t.Fatal(err)
	}
	input := deliveryInput{Token: ev.writer, Nonce: rand.Text(), Attempt: "2:1", Layers: []proposedLayer{{1, "fab/test/build/1-one", "first", "description"}}}
	post := func(op string, in deliveryInput, status int) string {
		t.Helper()
		body, _ := json.Marshal(in)
		req := httptest.NewRequest("POST", "/v1/workstreams/test%2Fbuild/delivery/"+op, strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Host = "localhost"
		w := httptest.NewRecorder()
		Handler(st, &Runner{Store: st}).ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("want %d got %d: %s", status, w.Code, w.Body)
		}
		return w.Body.String()
	}
	post("attempt", input, 503)
	if err = st.ApplyStep(ctx, ev, []byte(`{}`), StepResult{State: State(build)}, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(post("attempt", input, 200), "2:1") {
		t.Fatal("wrong attempt")
	}
	post("submit", input, 200)
	st.Close()
	open() // lost response
	post("submit", input, 200)
	newer := input
	newer.Layers = []proposedLayer{{1, "fab/test/build/1-one", "revision", "new body"}}
	post("submit", newer, 409)
	newer.Nonce = rand.Text()
	post("submit", newer, 200)
	post("submit", input, 200)
	// A merge invalidated this proposal at settlement. Neither Retry nor
	// replacement should see it, even after a transport replay. A new
	// submission (including one with the same text) supersedes the rejection.
	rejected := State(`{"rejectedPlan":"` + newer.Nonce + `"}`)
	post("submit", newer, 200)
	if d, err := st.delivery(ctx, ws, rejected, true); err != nil || d.Plan != nil {
		t.Fatalf("rejected proposal returned: %s, %v", d.Plan, err)
	}
	newer.Nonce = rand.Text()
	post("submit", newer, 200)
	if d, err := st.delivery(ctx, ws, rejected, true); err != nil || !strings.Contains(string(d.Plan), newer.Nonce) {
		t.Fatalf("missing replacement: %s, %v", d.Plan, err)
	}
	newer.Nonce = rand.Text()
	newer.Layers[0].Title = ""
	post("submit", newer, 400)
	answer := deliveryInput{Token: input.Token, Attempt: "2:1", Nonce: rand.Text(), Answer: &disposition{Round: 1, Finding: 2, Status: "FIXED", Commit: "abc1234"}}
	post("submit", answer, 409)
	answer.Answer.Finding = 1
	post("submit", answer, 200)
	post("submit", answer, 200)
	report := deliveryInput{Token: input.Token, Attempt: "2:1", Nonce: rand.Text(), HTML: "<html>private"}
	post("submit", report, 409)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := st.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE workstreams SET state=?`, strings.Replace(build, `"B"`, `"new"`, 1))
	input.Nonce = rand.Text()
	post("submit", input, 409)

	// The replacement inherits the repair, not the old builder's grant.
	revision := deliveryInput{Token: rand.Text(), Attempt: "2:1", Nonce: rand.Text(), Answer: &disposition{Round: 1, Finding: 1, Status: "DECLINED", Note: "not applicable"}}
	exec(`INSERT INTO delivery_grants VALUES(?,?,?,?)`, ws, "new", "builder", revision.Token)
	post("submit", revision, 200)
	stale := answer
	stale.Nonce = rand.Text()
	post("submit", stale, 409)

	// A steer instead of a retry leaves the previous BLOCK in lastGate,
	// but cannot overwrite its accepted disposition.
	unassigned := strings.NewReplacer(`"B"`, `"new"`, `"build":2`, `"build":3`, `"repairGate":1`, `"repairGate":null`).Replace(build)
	exec(`UPDATE workstreams SET state=?`, unassigned)
	stale.Token, stale.Attempt = revision.Token, "3:1"
	post("submit", stale, 409)

	// A steer after a synced PASS can pin its own attempt, but not answer
	// the findings from that PASS.
	const steer = `{"workstream":{"phase":"build"},"agents":[{"role":"builder","handle":"new"}],"round":{"build":3,"gate":2,"kickbacks":0},"synced":2,"lastGate":{"round":2,"verdict":"PASS","review":{"findings":[{"number":1}]}}}`
	exec(`UPDATE workstreams SET state=?`, steer)
	if !strings.Contains(post("attempt", deliveryInput{Token: revision.Token}, 200), "3:2") {
		t.Fatal("wrong steer attempt")
	}
	fresh := deliveryInput{Token: revision.Token, Attempt: "3:2", Nonce: rand.Text(), Answer: &disposition{Round: 2, Finding: 1, Status: "FIXED", Commit: "0012345"}}
	post("submit", fresh, 409)

	// Exact transport replays still succeed after replacement and a new
	// build, without promoting the superseded answer or emitting activity.
	post("submit", answer, 200)
	post("submit", revision, 200)
	revision.Answer.Note = "changed"
	post("submit", revision, 409)
	d, err := st.delivery(ctx, ws, State(steer), false)
	if err != nil || len(d.Answers) != 1 || !strings.Contains(string(d.Answers[0]), "not applicable") {
		t.Fatalf("historical answer changed: %s %v", d.Answers, err)
	}

	const reporting = `{"workstream":{"phase":"deliver"},"round":{"build":2,"gate":1},"report":{"handle":"R","round":1,"status":"writing"}}`
	exec(`UPDATE workstreams SET state=?`, reporting)
	report.Token = rand.Text()
	exec(`INSERT INTO delivery_grants VALUES(?,?,?,?)`, ws, "R", "report", report.Token)
	post("submit", report, 200)
	post("submit", report, 200)
	report.HTML = "<html><script>"
	post("submit", report, 400)
	for _, private := range []bool{true, false} {
		d, err := st.delivery(ctx, ws, State(reporting), private)
		if err != nil || !d.Submitted || !strings.Contains(string(d.Plan), "revision") || len(d.Answers) != 1 || (d.HTML == "<html>private") != private {
			t.Fatalf("snapshot: %+v %v", d, err)
		}
	}
	var count int
	if err := st.db.QueryRow(`SELECT count(*) FROM feed WHERE type LIKE 'delivery.%'`).Scan(&count); err != nil || count != 6 {
		t.Fatal(count, err)
	}
	exec(`DROP TABLE submissions`)
	if _, err := st.deliveryEvent(ctx, &ev, State(build), ev.Body); err == nil {
		t.Fatal("failed read became missing plan")
	}
}

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }

func TestDeliveryPatchOps(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const ws = "dagger/fix"
	_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: ws, Title: "Fix receiver", Repo: "dagger/dagger", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	const build1 = `{"workstream":{"id":"dagger/fix","phase":"build","repo":"dagger/dagger","base":"main"},"agents":[{"role":"builder","handle":"B"}],"round":{"build":1,"gate":0},"prs":[{"id":"pr:dagger/dagger#15509","repo":"dagger/dagger","headRepo":"vito/dagger","branch":"fix-inline-module-receiver","base":"main","number":15509,"url":"https://github.com/dagger/dagger/pull/15509","state":"OPEN","draft":false,"head":"aaa1111","pinnedHead":"aaa1111","ownership":"external","descriptionPolicy":"preserve","createdBranch":false}]}`
	ev.writer = rand.Text()
	if err := st.ApplyStep(ctx, ev, []byte(`{}`), StepResult{State: State(build1)}, nil); err != nil {
		t.Fatal(err)
	}
	post := func(op string, in deliveryInput, status int) string {
		t.Helper()
		body, _ := json.Marshal(in)
		req := httptest.NewRequest("POST", "/v1/workstreams/dagger%2Ffix/delivery/"+op, strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Host = "localhost"
		w := httptest.NewRecorder()
		Handler(st, &Runner{Store: st}).ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("op=%s want %d got %d: %s", op, status, w.Code, w.Body)
		}
		return w.Body.String()
	}

	// Open a prerequisite PR, revise it, withdraw another, update external PR
	// by URL / #N / branch, and verify replay + validation rules.
	open1 := deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "open", Branch: "fab/dagger/fix/prereq", Base: strPtr("main"), Title: strPtr("prereq: helper"), Body: strPtr("Helper.\n![shot](tmp/a.png)"),
	}}
	post("submit", open1, 200)
	// Exact transport replay succeeds without duplicating.
	post("submit", open1, 200)
	// Different payload with same nonce is rejected (409).
	badReplay := open1
	badReplay.Op = &deliveryOp{Op: "open", Branch: "fab/dagger/fix/prereq", Base: strPtr("main"), Title: strPtr("different"), Body: strPtr("x")}
	post("submit", badReplay, 409)

	// Open then withdraw a second draft.
	post("submit", deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "open", Branch: "fab/dagger/fix/temp", Base: strPtr("main"), Title: strPtr("temp"), Body: strPtr("tmp"),
	}}, 200)
	post("submit", deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "withdraw", Branch: "fab/dagger/fix/temp",
	}}, 200)
	// Withdrawing again or withdrawing an already-open PR fails (400).
	post("submit", deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "withdraw", Branch: "fab/dagger/fix/temp",
	}}, 400)
	post("submit", deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "withdraw", Branch: "fix-inline-module-receiver",
	}}, 400)

	// Update external PR with staging branch + base retarget + rebase.
	post("submit", deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "update", PR: "https://github.com/dagger/dagger/pull/15509", From: strPtr("fab/dagger/fix/stage-1"), Base: strPtr("fab/dagger/fix/prereq"), Rebase: boolPtr(true),
	}}, 200)
	// Empty update (no patch fields) is refused (400); self-retarget refused; unknown PR refused.
	post("submit", deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "update", PR: "#15509",
	}}, 400)
	post("submit", deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "update", PR: "#15509", Base: strPtr("fix-inline-module-receiver"),
	}}, 400)
	post("submit", deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "update", PR: "#99999", Title: strPtr("nope"),
	}}, 400)
	// Closing an unsubmitted draft is refused (points to withdrawPlannedPr); closing #15509 without reason is refused.
	post("submit", deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "close", PR: "fab/dagger/fix/prereq", Reason: "changed mind",
	}}, 400)
	post("submit", deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "close", PR: "#15509", Reason: "   ",
	}}, 400)
	// Explicit close on #15509 succeeds.
	close1 := deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "close", PR: "#15509", Reason: "Superseded.",
	}}
	post("submit", close1, 200)

	// Delivery snapshot for build round 1 returns all 5 ops in order, with
	// per-PR image nonce set only on open1.
	snap, err := st.delivery(ctx, ws, State(build1), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Ops) != 5 {
		t.Fatalf("got %d ops: %+v", len(snap.Ops), snap.Ops)
	}
	if snap.Ops[0].Images != open1.Nonce || snap.Ops[3].Images != "" {
		t.Fatalf("per-PR image scoping broken: open1=%q update=%q", snap.Ops[0].Images, snap.Ops[3].Images)
	}

	// A retry advances assignment without invalidating accepted closes. A
	// steer at the same assignment fences them out, even on later retries.
	checkRetry := func(state string, wantClose string) {
		t.Helper()
		snap, err := st.delivery(ctx, ws, State(state), true)
		if err != nil {
			t.Fatal(err)
		}
		if wantClose == "" && len(snap.Ops) == 4 {
			return
		}
		if len(snap.Ops) != 5 || snap.Ops[4].Op != "close" || snap.Ops[4].Reason != wantClose {
			t.Fatalf("retry: want close %q, got %+v", wantClose, snap.Ops)
		}
	}
	checkRetry(strings.Replace(build1, `"gate":0`, `"gate":0,"assignment":1,"closeFloor":0`, 1), "Superseded.")
	build1Steered := strings.Replace(build1, `"gate":0`, `"gate":0,"assignment":1,"closeFloor":1`, 1)
	retryAfterSteer := strings.Replace(build1Steered, `"assignment":1`, `"assignment":2`, 1)
	checkRetry(retryAfterSteer, "")
	checkRetry(strings.Replace(build1Steered, `,"closeFloor":1`, "", 1), "") // older factory
	if _, err := st.db.Exec(`UPDATE workstreams SET state=? WHERE id=?`, build1Steered, ws); err != nil {
		t.Fatal(err)
	}
	snapSteered, err := st.delivery(ctx, ws, State(build1Steered), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapSteered.Ops) != 4 {
		t.Fatalf("mid-build steer should drop prior-attempt close op, got %d ops: %+v", len(snapSteered.Ops), snapSteered.Ops)
	}
	for _, op := range snapSteered.Ops {
		if op.Op == "close" {
			t.Fatalf("mid-build steer leaked prior-attempt close op: %+v", op)
		}
	}
	// Exact transport replay of the pre-steer close stays idempotent without
	// reviving it in the new assignment.
	post("submit", close1, 200)
	snapSteeredReplay, err := st.delivery(ctx, ws, State(build1Steered), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapSteeredReplay.Ops) != 4 {
		t.Fatalf("replayed prior close leaked into steered assignment: %+v", snapSteeredReplay.Ops)
	}
	// A fresh close submitted under the new attempt ("1:0:1") IS included.
	post("submit", deliveryInput{Token: ev.writer, Attempt: "1:0:1", Nonce: rand.Text(), Op: &deliveryOp{
		Op: "close", PR: "#15509", Reason: "Confirmed close.",
	}}, 200)
	snapNewClose, err := st.delivery(ctx, ws, State(build1Steered), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapNewClose.Ops) != 5 || snapNewClose.Ops[4].Op != "close" || snapNewClose.Ops[4].Reason != "Confirmed close." {
		t.Fatalf("current-attempt close op missing after steer: %+v", snapNewClose.Ops)
	}

	checkRetry(retryAfterSteer, "Confirmed close.")
	checkRetry(strings.Replace(retryAfterSteer, `"closeFloor":1`, `"closeFloor":2`, 1), "")

	// Build round 2 sees zero stale ops from round 1, while round 1 transport
	// replays still succeed idempotently!
	build2 := strings.Replace(build1, `"build":1`, `"build":2`, 1)
	if _, err := st.db.Exec(`UPDATE workstreams SET state=? WHERE id=?`, build2, ws); err != nil {
		t.Fatal(err)
	}
	snap2, err := st.delivery(ctx, ws, State(build2), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap2.Ops) != 0 {
		t.Fatalf("round 2 leaked round 1 ops: %+v", snap2.Ops)
	}
	post("submit", open1, 200) // transport replay from round 1 still accepted without duplicating
}
