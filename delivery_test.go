package fab

import (
	"crypto/rand"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrivateDelivery(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	path := filepath.Join(t.TempDir(), "fab.db")
	open := func() *Store {
		st, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		r.Store = st
		return st
	}
	st := open()
	defer func() { st.Close() }()
	const ws = "test/design"
	w, ev, err := st.CreateWorkstream(ctx, Workstream{ID: ws, Title: "Design walkthrough"})
	if err != nil {
		t.Fatal(err)
	}
	build := `{"workstream":{"id":"test/design","phase":"build"},"agents":[{"role":"builder","handle":"B"}],"round":{"build":1},"prs":[{"branch":"fab/test/design/1-design"}]}`
	ev.writer = rand.Text()
	if err := st.ApplyStep(ctx, ev, []byte(`{}`), StepResult{State: State(build)}, nil); err != nil {
		t.Fatal(err)
	}
	post := func(in deliveryInput, want int) {
		t.Helper()
		body, _ := json.Marshal(in)
		req := httptest.NewRequest("POST", "/v1/workstreams/test%2Fdesign/delivery/submit", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Host = "localhost"
		out := httptest.NewRecorder()
		Handler(st, r).ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("want %d, got %d: %s", want, out.Code, out.Body)
		}
	}
	result := deliveryInput{Token: ev.writer, Attempt: "1:0", Nonce: rand.Text(), HTML: "<html>Private walkthrough</html>", NoPR: &privateResult{"Selected B", []string{"/test/design/screens r1"}}}
	bad := result
	bad.NoPR = &privateResult{"Selected B", []string{" "}}
	post(bad, 400)
	bad.HTML, bad.NoPR = "<html><script>", result.NoPR
	post(bad, 400)
	plan := result
	plan.Layers = []proposedLayer{{1, "fab/test/design/1-design", "design", ""}}
	post(plan, 400)
	plan.HTML, plan.NoPR, plan.Nonce = "", nil, rand.Text()
	for _, extra := range []string{`"waitingOn":["question"]`, `"round":{"repairGate":1,"build":1}`, `"prs":[{"number":12}]`, `"plan":{"byBuilder":true}`} {
		if _, err := st.db.Exec(`UPDATE workstreams SET state=?`, strings.TrimSuffix(build, "}")+","+extra+"}"); err != nil {
			t.Fatal(err)
		}
		post(result, 409)
	}
	if _, err := st.db.Exec(`UPDATE workstreams SET state=?`, build); err != nil {
		t.Fatal(err)
	}
	blocking := true
	q, err := st.PutNote(ctx, NoteInput{ID: ws + "/choice", Kind: "QUESTION", Text: "Which design?", Blocking: &blocking, Options: []string{"A", "B"}, Recommended: "B"})
	if err != nil {
		t.Fatal(err)
	}
	post(result, 409)
	if _, _, err := st.AnswerNote(ctx, q.ID, "B and stop"); err != nil {
		t.Fatal(err)
	}
	dep, err := st.PutNote(ctx, NoteInput{ID: "test/docs", Kind: "TASK", Text: "Write docs", BlockedBy: []string{ws}})
	if err != nil {
		t.Fatal(err)
	}
	// The first private callback now carries the assignment rather than
	// pinning the latest one. Replay across a same-builder steer.
	steer, err := st.AppendEvent(ctx, ws, map[string]any{"kind": "steer", "text": "Choose B instead"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.StepStarted(ctx, steer.Seq); err != nil {
		t.Fatal(err)
	}
	post(result, 503)
	build = strings.Replace(build, `"build":1`, `"build":1,"revision":1`, 1)
	if err := st.ApplyStep(ctx, steer, []byte(`{}`), StepResult{State: State(build)}, nil); err != nil {
		t.Fatal(err)
	}
	post(result, 409)
	post(plan, 409)
	result.Attempt, plan.Attempt = "1:0:1", "1:0:1"
	post(result, 200)
	st.Close() // Submission committed, response lost, runner restarted.
	st = open()
	post(plan, 409)
	post(result, 200)
	for _, state := range []string{strings.Replace(build, `"revision":1`, `"revision":2`, 1), strings.Replace(build, `"B"`, `"replacement"`, 1)} {
		d, err := st.delivery(ctx, ws, State(state), true)
		if err != nil || d.NoPR != nil || d.HTML != "" {
			t.Fatalf("stale submission: %+v %v", d, err)
		}
	}
	settle, err := st.AppendEvent(ctx, ws, map[string]any{"kind": "agent-settled", "handle": "B"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := st.deliveryEvent(ctx, &settle, State(build), settle.Body)
	var input struct{ Delivery deliverySnapshot }
	if err != nil || json.Unmarshal(body, &input) != nil || input.Delivery.NoPR == nil || input.Delivery.HTML != result.HTML {
		t.Fatalf("missing private submission: %s %v", body, err)
	}
	state, _ := json.Marshal(map[string]any{"workstream": map[string]string{"phase": "done", "id": ws}, "noPR": input.Delivery.NoPR})
	res := StepResult{State: State(state), Reports: []ReportSpec{{Name: "report.html", HTML: input.Delivery.HTML}}}
	w.Phase = "build"
	reports, err := r.writeReports(w, res.Reports)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyStep(ctx, settle, []byte(`{}`), res, reports); err != nil {
		t.Fatal(err)
	}
	r.releaseIfIdle(ctx, ws)
	post(result, 200)
	x, err := st.NoteIndex(ctx)
	if err != nil || !x.Ready(dep.ID) || x.Notes[ws].Status != "DONE" || !strings.Contains(strings.Join(x.Notes[ws].Evidence, " "), result.NoPR.Evidence[0]) {
		t.Fatalf("task not completed with evidence: %+v %v", x, err)
	}
	if len(e.released) != 1 || e.released[0] != ws {
		t.Fatal("not released", e.released)
	}
	checkReport := func(previous bool) {
		t.Helper()
		saved, err := st.Reports(ctx, ws)
		if err != nil || len(saved) != 1 || saved[0].Previous != previous {
			t.Fatal(saved, err)
		}
		req := httptest.NewRequest("GET", saved[0].URL, nil)
		req.Host = "localhost"
		out := httptest.NewRecorder()
		Handler(st, r).ServeHTTP(out, req)
		if out.Code != 200 || out.Body.String() != result.HTML {
			t.Fatalf("served %d %s", out.Code, out.Body)
		}
	}
	checkReport(false)
	// A steer reopens the build. A racing question prevents committing
	// the replacement; even after restart the issued URL serves the old one.
	reopen, err := st.AppendEvent(ctx, ws, map[string]any{"kind": "steer", "text": "Reconsider"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyStep(ctx, reopen, []byte(`{}`), StepResult{State: State(build)}, nil); err != nil {
		t.Fatal(err)
	}
	checkReport(true)
	tick, err := st.AppendEvent(ctx, ws, map[string]any{"kind": "tick"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutNote(ctx, NoteInput{ID: ws + "/again", Kind: "QUESTION", Text: "Sure?", Blocking: &blocking, Options: []string{"Yes", "No"}, Recommended: "Yes"}); err != nil {
		t.Fatal(err)
	}
	res.Reports[0].HTML = "<html>Unaccepted revision</html>"
	staged, err := r.writeReports(w, res.Reports)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyStep(ctx, tick, []byte(`{}`), res, staged); err == nil || !strings.Contains(err.Error(), "still blocked") {
		t.Fatalf("expected late blocker, got %v", err)
	}
	st.Close()
	st = open()
	checkReport(true)
}

func TestPrivateTickBeforeTerminalSettle(t *testing.T) {
	ctx := t.Context()
	for _, terminal := range []string{"STOPPED", "FAILED"} {
		st := openTestStore(t)
		const ws = "test/replay"
		_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: ws, Title: "Investigation"})
		if err != nil {
			t.Fatal(err)
		}
		build := State(`{"workstream":{"id":"test/replay","phase":"build"},"agents":[{"role":"builder","handle":"B"}],"round":{"build":1}}`)
		if err := st.ApplyStep(ctx, ev, []byte(`{}`), StepResult{State: build, Waits: []Wait{{Agent: "B"}}}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.Exec(`INSERT INTO submissions(ws,handle,attempt,nonce,slot,payload) VALUES(?, 'B','1:0','n','noPR',?)`, ws, `{"noPR":{"summary":"result","evidence":["trace"]},"html":"<html>result"}`); err != nil {
			t.Fatal(err)
		}
		tick, err := st.AppendEvent(ctx, ws, map[string]any{"kind": "tick"})
		if err != nil {
			t.Fatal(err)
		}
		if _, waited, err := st.AgentSettled(ctx, "B", terminal, ""); err != nil || !waited {
			t.Fatal(waited, err)
		}
		body, err := st.deliveryEvent(ctx, &tick, build, tick.Body)
		var got struct {
			State    string
			Delivery deliverySnapshot
		}
		if err != nil || json.Unmarshal(body, &got) != nil || got.State != terminal || got.Delivery.NoPR == nil {
			t.Fatalf("tick missed %s: %s %v", terminal, body, err)
		}
		if err := st.ApplyStep(ctx, tick, []byte(`{}`), StepResult{State: withPhase(t, build, "done")}, nil); err == nil || !strings.Contains(err.Error(), terminal) {
			t.Fatalf("expected commit fence for %s, got %v", terminal, err)
		}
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
	if err := st.db.QueryRow(`SELECT count(*) FROM feed WHERE type LIKE 'delivery.%'`).Scan(&count); err != nil || count != 5 {
		t.Fatal(count, err)
	}
	exec(`DROP TABLE submissions`)
	if _, err := st.deliveryEvent(ctx, &ev, State(build), ev.Body); err == nil {
		t.Fatal("failed read became missing plan")
	}
}
