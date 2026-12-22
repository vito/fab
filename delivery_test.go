package fab

import (
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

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
	input := deliveryInput{Token: ev.writer, Nonce: rand.Text(), Attempt: "2:1", Receipt: &writeReceipt{Key: rand.Text(), Kind: "open", Actor: "operator", Target: json.RawMessage(`{"branch":"topic"}`)}}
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
	confirmed := *input.Receipt
	confirmed.Observed = json.RawMessage(`{"number":7}`)
	newer.Receipt = &confirmed
	post("submit", newer, 409)
	newer.Nonce = rand.Text()
	post("submit", newer, 200)
	post("submit", input, 200)
	if snapshot := post("inventory", input, 200); !strings.Contains(snapshot, "number") || strings.Count(snapshot, "2:1") != 2 {
		t.Fatal("missing observed PR")
	}
	if d, err := st.delivery(ctx, ws, State(build), true); err != nil || len(d.Receipts) != 1 || d.ReceiptSeq == 0 {
		t.Fatalf("journal: %+v %v", d, err)
	}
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

	// Submission is explicit, final and scoped to this builder and assignment.
	handoff := deliveryInput{Token: revision.Token, Attempt: "3:2", Nonce: rand.Text(), Handoff: " "}
	post("submit", handoff, 400)
	handoff.Handoff = "Rechecked the original range; no change needed."
	post("submit", handoff, 200)
	post("submit", handoff, 200)
	input.Token, input.Attempt = revision.Token, "3:2"
	post("submit", input, 409)
	for _, state := range []string{steer, strings.Replace(steer, `"new"`, `"other"`, 1), strings.Replace(steer, `"build":3`, `"build":3,"assignment":1`, 1)} {
		d, err := st.delivery(ctx, ws, State(state), true)
		if err != nil || (d.Handoff == handoff.Handoff) != (state == steer) {
			t.Fatalf("wrong handoff for %s: %+v %v", state, d, err)
		}
	}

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
		if err != nil || !d.Submitted || (len(d.Receipts) == 1) != private || len(d.Answers) != 1 || (d.HTML == "<html>private") != private {
			t.Fatalf("snapshot: %+v %v", d, err)
		}
	}
	var count int
	if err := st.db.QueryRow(`SELECT count(*) FROM feed WHERE type LIKE 'delivery.%'`).Scan(&count); err != nil || count != 6 {
		t.Fatal(count, err)
	}
	// A pre-cutover close was queued while #7 was a draft. A later Retry
	// sees the actual ready PR, never an instruction to close it.
	exec(`INSERT INTO submissions(ws,handle,attempt,nonce,slot,payload) VALUES(?,?,?,?,?,?)`, ws, "B", "2:1", rand.Text(), "op:2:old", `{"op":"close","pr":"#7","reason":"old decision"}`)
	retry := State(`{"workstream":{"phase":"build"},"round":{"build":2,"gate":1,"assignment":1},"prs":[{"number":7,"state":"OPEN","draft":false}]}`)
	body, err := st.deliveryEvent(ctx, &ev, retry, json.RawMessage(`{"kind":"tick"}`))
	if err != nil || strings.Contains(string(body), "old decision") || strings.Contains(string(body), `"ops"`) {
		t.Fatal("inherited a queued mutation on Retry", err)
	}
	// A confirmed push survives restart alongside older PR observations.
	// It must not show up as a second PR readback in workstream detail.
	exec(`UPDATE workstreams SET state=?`, build)
	push := deliveryInput{Token: answer.Token, Attempt: "2:1", Nonce: rand.Text(), Receipt: &writeReceipt{
		Key: rand.Text(), Kind: "push", Actor: "operator", SHA: "new",
		Target: json.RawMessage(`{"number":7,"branch":"topic","head":"old"}`),
		Push:   json.RawMessage(`{"ref":"refs/heads/topic","previousSha":"old","sha":"new","disposition":"FAST_FORWARD"}`),
	}}
	post("submit", push, 200)
	st.Close()
	open()
	post("submit", push, 200)
	d, err = st.delivery(ctx, ws, State(build), true)
	if err != nil || len(d.Receipts) != 2 || !strings.Contains(string(d.Receipts[1]), string(push.Receipt.Push)) {
		t.Fatalf("push after restart: %s %v", d.Receipts, err)
	}
	if detail, err := st.delivery(ctx, ws, State(build), false); err != nil || len(detail.PRs) != 1 {
		t.Fatalf("expected only the original PR observation: %s %v", detail.PRs, err)
	}
	exec(`DROP TABLE submissions`)
	if _, err := st.deliveryEvent(ctx, &ev, State(build), ev.Body); err == nil {
		t.Fatal("failed read became missing plan")
	}
}

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }
