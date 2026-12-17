package fab

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise real submissions and the step transaction independently of an
// engine session. Only the factory's observations and decisions are canned.
func TestFinalReportPublication(t *testing.T) {
	ctx := t.Context()
	const ws = "atlas/export"
	path := filepath.Join(t.TempDir(), "fab.db")
	r := &Runner{ReportsDir: t.TempDir()}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var st *Store
	open := func() {
		var err error
		st, err = OpenStore(path)
		must(err)
		r.Store = st
	}
	open()
	defer func() { st.Close() }()
	_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: ws, Title: "Export orders"})
	must(err)
	_, err = st.PutNote(ctx, NoteInput{ID: ws + "/final-report", Kind: "RESULT", Text: "Another deliverable"})
	must(err)
	request := func(method, url, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		Handler(st, r).ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s: got %d want %d: %.200s", url, w.Code, status, w.Body.String())
		}
		return w
	}
	submit := func(in deliveryInput, status int) {
		t.Helper()
		body, err := json.Marshal(in)
		must(err)
		request("POST", "/v1/workstreams/atlas%2Fexport/delivery/submit", string(body), status)
	}
	queue := func(kind, handle string) {
		var err error
		ev, err = st.AppendEvent(ctx, ws, map[string]any{"kind": kind, "handle": handle})
		must(err)
	}
	step := func(round int, phase, status, handle, nonce string) error {
		state := State(fmt.Sprintf(`{"workstream":{"id":"atlas/export","phase":%q},"round":{"build":%d,"gate":%d},"report":{"round":%d,"handle":%q,"status":%q}}`, phase, round, round, round, handle, status))
		res := StepResult{State: state}
		if handle != "" {
			res.Agents = []StepAgent{{Handle: handle, Role: "report"}}
		}
		if nonce != "" {
			res.Reports = []ReportSpec{{Name: finalName, Submission: nonce}}
		}
		raw, _ := json.Marshal(res)
		return st.ApplyStep(ctx, ev, raw, res, nil)
	}
	start := func(round int, h string) deliveryInput {
		ev.writer = rand.Text()
		must(step(round, "deliver", "writing", h, ""))
		return deliveryInput{Token: ev.writer, Nonce: rand.Text(), Attempt: fmt.Sprintf("%d:%d", round, round), HTML: "<!doctype html><p>" + h + " ✓</p>", Description: "**Export** verified by " + h, Evidence: []string{"check " + h}}
	}
	first := start(1, "R1")
	draft := first
	draft.Nonce, draft.Description, draft.HTML = rand.Text(), "draft", "<html>draft"
	submit(draft, 200)
	submit(first, 200)
	submit(draft, 200)
	draft.Description = "changed"
	submit(draft, 409)
	// A merge doesn't wait for the reporter. The accepted submission
	// survives the phase change and a process restart.
	queue("tick", "")
	must(step(1, "done", "writing", "R1", ""))
	task, _, err := st.Note(ctx, ws)
	must(err)
	if task.Status != "DONE" {
		t.Fatal(task)
	}
	queue("agent-settled", "R1")
	must(st.StepStarted(ctx, ev.Seq))
	must(st.Close())
	open()
	_, state, err := st.Workstream(ctx, ws)
	must(err)
	snap, err := st.delivery(ctx, ws, State(state), true)
	must(err)
	if snap.Submission != first.Nonce || snap.HTML != "" {
		t.Fatal(snap)
	}
	if step(1, "done", "done", "", draft.Nonce) == nil {
		t.Fatal("published stale selection")
	}
	// Roll back after blob publication and retry the same settlement.
	_, err = st.db.Exec(`CREATE TRIGGER fail_report BEFORE INSERT ON final_reports BEGIN SELECT raise(ABORT,'fail publication'); END`)
	must(err)
	if err := step(1, "done", "done", "", first.Nonce); err == nil || !strings.Contains(err.Error(), "fail publication") {
		t.Fatal(err)
	}
	request("GET", reportURL(ws, finalName), "", 404)
	_, err = st.db.Exec(`DROP TRIGGER fail_report`)
	must(err)
	must(step(1, "done", "done", "", first.Nonce))
	must(st.Close())
	open()
	submit(first, 200)
	check := func(in deliveryInput, rev int, previous bool) Note {
		t.Helper()
		list, err := st.Reports(ctx, ws)
		must(err)
		if len(list) != 1 || !list[0].Final || list[0].Previous != previous || list[0].Result == nil {
			t.Fatalf("reports %+v", list)
		}
		rep := list[0]
		n, hist, err := st.Note(ctx, rep.Result.ID)
		must(err)
		if n.ID != ws+"/final-report-2" || n.Kind != "RESULT" || n.Text != in.Description || n.Evidence[0] != in.Evidence[0] || len(hist) != rev || n.Citation != rep.Result.Citation || n.Files[0].SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(in.HTML))) {
			t.Fatalf("note %+v", n)
		}
		view := request("GET", rep.URL, "", 200)
		file := request("GET", "/v1/note-files/"+n.Citation+"/1", "", 200)
		if view.Body.String() != in.HTML || file.Body.String() != in.HTML || !strings.HasPrefix(file.Header().Get("Content-Disposition"), "attachment") || !strings.Contains(view.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Fatal("wrong bytes or headers")
		}
		return n
	}
	n := check(first, 1, false)
	if _, err := st.PutNote(ctx, NoteInput{ID: n.ID, Kind: "RESULT", Text: "overwrite"}); err == nil {
		t.Fatal("allowed independent revision")
	}
	if err := r.MoveScope(ctx, n.ID, ws+"/moved"); err == nil || !strings.Contains(err.Error(), "final report") {
		t.Fatalf("independent move: %v", err)
	}
	if _, err := r.planDelete(ctx, deleteKindNote, n.ID, false); err == nil || !strings.Contains(err.Error(), "final report") {
		t.Fatalf("independent deletion: %v", err)
	}
	other, _, err := st.Note(ctx, ws+"/final-report")
	must(err)
	request("GET", reportURL(ws, finalName)+"?revision="+other.Citation, "", 404)
	after, _, err := st.Note(ctx, ws)
	must(err)
	if after.Rev != task.Rev {
		t.Fatal("publication rewrote TASK")
	}
	queue("steer", "")
	must(step(2, "build", "", "", ""))
	check(first, 1, true)
	queue("tick", "")
	late := start(2, "R2")
	queue("agent-settled", "R2")
	must(step(2, "deliver", "failed", "", ""))
	check(first, 1, true)
	queue("tick", "")
	latest := start(3, "R3")
	submit(latest, 200)
	submit(late, 409)
	queue("agent-settled", "R3")
	if step(3, "deliver", "done", "", first.Nonce) == nil {
		t.Fatal("published another reporter's submission")
	}
	must(step(3, "deliver", "done", "", latest.Nonce))
	submit(first, 200)
	submit(late, 409)
	check(latest, 2, false)
	if request("GET", reportURL(ws, finalName)+"?revision="+n.Citation, "", 200).Body.String() != first.HTML {
		t.Fatal("lost history")
	}
	after, _, err = st.Note(ctx, ws)
	must(err)
	if after.Status != "OPEN" {
		t.Fatal("publication completed TASK")
	}
}

func TestLegacyReportReplacement(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	r := &Runner{Store: st, ReportsDir: t.TempDir()}
	srv := httptest.NewServer(Handler(st, r))
	defer srv.Close()
	const ws, api = "atlas/export", "/v1/workstreams/atlas%2Fexport"
	const original = "<!doctype html><p>Verified round one</p>"
	viewer := reportURL(ws, finalName)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: ws, Title: "Export orders"})
	must(err)
	apply := func(res StepResult, disk ...Report) {
		t.Helper()
		raw, err := json.Marshal(res)
		must(err)
		must(st.ApplyStep(ctx, ev, raw, res, disk))
	}
	queue := func(kind string) {
		t.Helper()
		ev, err = st.AppendEvent(ctx, ws, map[string]any{"kind": kind, "text": "Check again", "handle": "R2"})
		must(err)
	}
	var d struct {
		Reports []Report
		Log     []FeedEntry
	}
	activity := func() []Report {
		t.Helper()
		call(t, srv, "GET", api, nil, 200, &d)
		var links []Report
		for _, e := range d.Log {
			if e.Type == "report.added" {
				var rep Report
				must(json.Unmarshal(e.Data, &rep))
				links = append(links, rep)
			}
		}
		return links // newest first
	}
	dir := filepath.Join(r.ReportsDir, wsFile(ws))
	must(os.MkdirAll(dir, 0700))
	must(os.WriteFile(filepath.Join(dir, finalName), []byte(original), 0600))
	apply(StepResult{State: State(`{"workstream":{"phase":"done"},"round":{"build":1,"gate":1}}`)}, Report{WS: ws, Name: finalName, URL: viewer})
	before := activity()
	if len(before) != 1 || len(d.Reports) != 1 || !d.Reports[0].Final || d.Reports[0].Previous {
		t.Fatalf("original delivery: %+v", d.Reports)
	}

	// Steer clears report progress. Neither a new PASS nor waiting for the
	// owner to reopen a PR is a publication for that delivery.
	const deliver = `{"workstream":{"phase":"deliver"},"round":{"build":2,"gate":2}}`
	for _, step := range []struct {
		kind, state string
		questions   []QuestionSpec
	}{
		{"steer", `{"workstream":{"phase":"build"},"round":{"build":2,"gate":1}}`, nil},
		{"tick", `{"workstream":{"phase":"gate"},"round":{"build":2,"gate":1}}`, nil},
		{"tick", deliver, nil},
		{"tick", deliver, []QuestionSpec{{ID: "closed", Kind: "pr-closed", Text: "Reopen?"}}},
	} {
		queue(step.kind)
		apply(StepResult{State: State(step.state), Questions: step.questions})
		reports, err := st.Reports(ctx, ws)
		must(err)
		if len(reports) != 1 || !reports[0].Final || !reports[0].Previous {
			t.Errorf("after %+v: %+v", step, reports)
		}
	}

	queue("answered")
	ev.writer = rand.Text()
	apply(StepResult{
		State:  State(`{"workstream":{"phase":"deliver"},"round":{"build":2,"gate":2},"report":{"round":2,"status":"writing","handle":"R2"}}`),
		Agents: []StepAgent{{Handle: "R2", Role: "report"}},
	})
	in := deliveryInput{Token: ev.writer, Nonce: rand.Text(), Attempt: "2:2", HTML: "<!doctype html><p>Verified round two</p>", Description: "Round two", Evidence: []string{"check R2"}}
	call(t, srv, "POST", api+"/delivery/submit", in, 200, nil)
	queue("agent-settled")
	apply(StepResult{
		State:   State(`{"workstream":{"phase":"deliver"},"round":{"build":2,"gate":2},"report":{"round":2,"status":"done"}}`),
		Reports: []ReportSpec{{Name: finalName, Submission: in.Nonce}},
	})
	after := activity()
	if len(after) != 2 || len(d.Reports) != 2 || d.Reports[1].Result == nil {
		t.Fatalf("missing publications: %+v, %+v", after, d.Reports)
	}
	old, current := d.Reports[0], d.Reports[1]
	if old.Final || !old.Previous || old.URL != viewer+"?legacy=1" || after[1].URL != old.URL || before[0].URL != old.URL {
		t.Errorf("disk report: %+v, activity %s -> %s", old, before[0].URL, after[1].URL)
	}
	ref := current.Result.Citation
	if !current.Final || current.Previous || current.URL != viewer || !after[0].Final || after[0].URL != viewer+"?revision="+ref {
		t.Errorf("managed report: %+v, activity %+v", current, after[0])
	}
	check := func(url, want string) {
		t.Helper()
		resp, err := srv.Client().Get(srv.URL + url)
		must(err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		must(err)
		if resp.StatusCode != 200 || string(body) != want {
			t.Errorf("%s: got %d %q, want %q", url, resp.StatusCode, body, want)
		}
	}
	check(after[1].URL, original)
	check(after[0].URL, in.HTML)
	check(current.URL, in.HTML)
	check("/v1/note-files/"+ref+"/1", in.HTML)
}
