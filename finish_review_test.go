package fab

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// An existing ledger, including the original one-option question. Also
// usable as a disposable UI fixture with the installed factory.
func seedParkedReview(t *testing.T, st *Store, id string, count int, draft bool) Question {
	t.Helper()
	return seedGateQuestion(t, st, id, count, draft, "gate-incomplete")
}

func seedGateQuestion(t *testing.T, st *Store, id string, count int, draft bool, kind string) Question {
	t.Helper()
	ctx := t.Context()
	w, ev, err := st.CreateWorkstream(ctx, Workstream{ID: id, Title: "Restack the export changes", Repo: "sample/atlas", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	var pulls []trackedPull
	var heads, checks strings.Builder
	base := "main"
	for i := 1; i <= count; i++ {
		num := 100 + i
		branch := fmt.Sprintf("export-%d", i)
		ownership := "external"
		if draft {
			ownership = "owned"
		}
		p := trackedPull{ID: branch, Branch: branch, Base: base, Repo: w.Repo, HeadRepo: w.Repo, Number: &num, Head: fmt.Sprintf("%040x", num), PinnedHead: fmt.Sprintf("%040x", i), State: "OPEN", Draft: draft, Ownership: ownership, URL: fmt.Sprintf("https://github.com/sample/atlas/pull/%d", num)}
		pulls = append(pulls, p)
		base = branch
		fmt.Fprintf(&heads, "#%d: %s → %s\n", num, p.PinnedHead, p.Head)
		fmt.Fprintf(&checks, "#%d: unit passed\n", num)
	}
	for key, text := range map[string]string{"heads": heads.String(), "checks": checks.String() + "Integration failed: missing fixture <orders>"} {
		if _, err := st.PutNote(ctx, NoteInput{ID: id + "/" + key, Kind: "RESULT", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	q := QuestionSpec{ID: "Q-1", Kind: "gate-incomplete", Text: "Gate round 1 reached no verdict. Retry review before publication.\nKnown IMPORTANT findings: 1.\n- #1 export.go:42 — Empty exports overwrite existing files", Options: []string{"Rerun the gate"}, Recommended: "Rerun the gate"}
	state := InitialState(w)
	state["workstream"].(map[string]any)["phase"] = "gate"
	state["agents"] = []StateAgent{{Handle: "builder-" + id, Role: "builder"}}
	state["prs"] = pulls
	tip := pulls[count-1]
	const reply = "Stack rebuilt. One check still failing."
	receipt, _ := json.Marshal(map[string]any{"kind": "push", "actor": "owner", "key": "tip", "sha": tip.Head, "target": tip, "observed": tip})
	var seq int64
	if err := st.db.QueryRow(`INSERT INTO submissions(ws,handle,attempt,nonce,slot,payload)
		VALUES(?1,?2,'1:0','fixture','receipt:tip',?3) RETURNING seq`, id, "builder-"+id, string(receipt)).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO submissions(ws,handle,attempt,nonce,slot,payload)
		VALUES(?1,?2,'1:0','submitted','handoff',json_quote(?3))`, id, "builder-"+id, reply); err != nil {
		t.Fatal(err)
	}
	state["receiptSeq"] = seq
	state["lastBuild"] = map[string]any{"round": 1, "head": tip.Head, "reply": reply}
	state["round"] = map[string]int{"build": 1, "gate": 1}
	state["incomplete"] = json.RawMessage(`[{"round":1,"head":"` + pulls[count-1].Head + `","verdict":"INCOMPLETE","report":"Partial review: one finder stopped","review":{"run":"partial","complete":false,"answered":1,"missing":["second"],"findings":[{"number":1,"path":"export.go","line":42,"section":"IMPORTANT","severity":"IMPORTANT","claim":"Empty exports overwrite existing files","worth":"data loss","fix":"check first","fixKind":"change","evidence":"write()","reproduction":"Export twice","anchored":true,"causedByChange":true,"finders":["first"],"sources":[1]}]}}]`)
	if kind == "gate-cap" {
		q = QuestionSpec{ID: "Q-1", Kind: kind, Text: "Gate round 3: BLOCK. IMPORTANT: Empty exports overwrite existing files", Options: []string{"Keep fixing", "Mark ready anyway", "Leave as draft", "Abandon"}, Recommended: "Keep fixing", Design: true}
		block := demoGate{Round: 3, Head: tip.Head, Verdict: "BLOCK", Report: q.Text,
			Review: json.RawMessage(`{"complete":true,"findings":[{"number":1,"path":"export.go","line":42,"section":"IMPORTANT","claim":"Empty exports overwrite existing files"}]}`)}
		state["round"] = map[string]int{"build": 3, "gate": 3, "kickbacks": 2}
		state["lastGate"] = block
		state["gates"] = []demoGate{block}
		delete(state, "incomplete")
	}
	state["questions"] = []QuestionSpec{q}
	state["asked"] = 1
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	res := StepResult{State: raw, Questions: []QuestionSpec{q}, Transitions: []Transition{{From: "intake", To: "build"}, {From: "build", To: "gate"}}}
	step, _ := json.Marshal(res)
	if err := st.ApplyStep(ctx, ev, step, res, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetAgentState(ctx, "builder-"+id, "RELEASED", ""); err != nil {
		t.Fatal(err)
	}
	qs, err := st.Questions(ctx, id, true)
	if err != nil || len(qs) != 1 {
		t.Fatal(qs, err)
	}
	return qs[0]
}

func TestFinishAfterBuilderReplacement(t *testing.T) {
	const ws = "atlas/replaced"
	const current = "builder-" + ws
	e := newFakeGQL(t, DemoFactory{})
	r, ctx := newTestRunner(t, e)
	q := seedParkedReview(t, r.Store, ws, 1, true)
	if _, err := e.Session(ctx, ws); err != nil {
		t.Fatal(err)
	}
	// Retry replaced the stopped builder in state, not in the ledger.
	if _, err := r.Store.db.Exec(`INSERT INTO agents(handle,ws,role,state,created_at,updated_at)
		VALUES('original',?,'builder','STOPPED',?2,?2)`, ws, now()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Store.db.Exec(`UPDATE agents SET state='IDLE' WHERE handle=?`, current); err != nil {
		t.Fatal(err)
	}
	finish := func() error { return r.finishReview(ctx, ws, q.Key, q.Instance) }
	for _, h := range []string{"original", current} {
		e.agents["original"], e.agents[current] = "STOPPED", "IDLE"
		e.agents[h] = "RUNNING" // a new send can restart even the old handle
		if err := finish(); err == nil || !strings.Contains(err.Error(), h+" is not idle (RUNNING)") {
			t.Fatalf("live %s not checked: %v", h, err)
		}
	}
	e.agents[current] = "STOPPED"
	if err := finish(); err == nil || !strings.Contains(err.Error(), current+" is not idle (STOPPED)") {
		t.Fatalf("only replaced builders may be stopped: %v", err)
	}
	e.agents[current] = "IDLE"
	if _, err := r.upgradeTarget(ctx, ws, ""); err == nil || !strings.Contains(err.Error(), "original is not idle (STOPPED)") {
		t.Fatalf("Upgrade must still require IDLE: %v", err)
	}
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	if phaseOf(t, r, ws) != "done" {
		t.Fatal("stopped predecessor blocked completion")
	}
}

func TestFinishReviewGuards(t *testing.T) {
	const ws = "atlas/retry"
	ctx := t.Context()
	st := openTestStore(t)
	q := seedParkedReview(t, st, ws, 1, true)
	r := &Runner{Store: st, Factory: DemoFactory{}}
	for header, value := range map[string]string{"X-Fab-Client": "chief", "X-Fab-Persistent": "1"} {
		body := fmt.Sprintf(`{"expected":%d}`, q.Instance)
		req := httptest.NewRequest("POST", "/v1/questions/"+url.PathEscape(q.ID)+"/finish-without-review", strings.NewReader(body))
		req.Host = "localhost"
		req.Header.Set(header, value)
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		Handler(st, r).ServeHTTP(resp, req)
		if resp.Code != 403 {
			t.Fatalf("accepted %s: %d", header, resp.Code)
		}
	}
	if _, err := st.db.Exec(`INSERT INTO submissions(ws,handle,attempt,nonce,slot,payload) VALUES(?, 'builder', '1:0', 'start', 'receipt:first', '{}')`, ws); err != nil {
		t.Fatal(err)
	}
	if err := r.finishReview(ctx, ws, q.Key, q.Instance); err == nil {
		t.Fatal("unaccounted write was ignored")
	}
	if _, err := r.Answer(ctx, q.ID, "Rerun the gate"); err != nil {
		t.Fatal(err)
	}
	if err := r.finishReview(ctx, ws, q.Key, q.Instance); err == nil {
		t.Fatal("overtook the retry")
	}
	pending, err := st.PendingEvents(ctx, ws)
	if err != nil || len(pending) != 1 || pending[0].Kind != "answered" {
		t.Fatal(pending, err)
	}
}

func TestFinishReviewAnnotatedAnswer(t *testing.T) {
	for _, kind := range []string{"gate-incomplete", "gate-cap"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			st := openTestStore(t)
			q := seedGateQuestion(t, st, "atlas/answer", 1, true, kind)
			srv := httptest.NewServer(Handler(st, &Runner{Store: st}))
			defer srv.Close()
			path := "/v1/questions/" + url.PathEscape(q.ID) + "/answer"
			for _, answer := range []string{finishChoice + "\n\nReview separately", "\n FINISH without review \r\nLater"} {
				call(t, srv, "POST", path, map[string]string{"answer": answer}, 400, nil)
			}
			if pending, err := st.PendingEvents(ctx, q.WS); err != nil || len(pending) != 0 {
				t.Fatal(pending, err)
			}
			// The phrase in guidance isn't the selected action.
			choice := "Rerun the gate"
			if kind == "gate-cap" {
				choice = "Keep fixing"
			}
			call(t, srv, "POST", path, map[string]string{"answer": choice + "\n" + finishChoice}, 200, nil)
		})
	}
}

func TestFinishReviewPriorBlock(t *testing.T) {
	const ws = "atlas/blocked"
	ctx := t.Context()
	st := openTestStore(t)
	q := seedParkedReview(t, st, ws, 1, true)
	const block = `{"round":1,"head":"abc1234","verdict":"BLOCK","review":{"complete":true,"findings":[{"number":1,"path":"orders.go","line":12,"section":"IMPORTANT","claim":"Drops the last order"}]}}`
	if _, err := st.db.Exec(`UPDATE workstreams SET state=json_set(state,'$.lastGate',json(?1),'$.gates',json_array(json(?1)),'$.round.gate',2,'$.incomplete[0].round',2) WHERE id=?2`, block, ws); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Store: st, Factory: DemoFactory{}}
	srv := httptest.NewServer(Handler(st, r))
	defer srv.Close()
	var inbox struct{ Needs []Need }
	call(t, srv, "GET", "/v1/needs", nil, 200, &inbox)
	if err := r.finishReview(ctx, ws, q.Key, q.Instance); err != nil {
		t.Fatal(err)
	}
	report, err := st.finalReport(ctx, ws, "")
	if err != nil || report == nil {
		t.Fatal(report, err)
	}
	for _, text := range []string{inbox.Needs[0].Question.FinishReview, report.Result.Text} {
		for _, want := range []string{"Round 2 incomplete", "Round 1: BLOCK", "unresolved", "orders.go:12"} {
			if !strings.Contains(text, want) {
				t.Fatalf("missing %q: %s", want, text)
			}
		}
	}
}

func TestFinishReviewStaleResults(t *testing.T) {
	for _, boundary := range []string{"kick-back", "steer"} {
		t.Run(boundary, func(t *testing.T) {
			ctx := t.Context()
			st := openTestStore(t)
			const ws = "atlas/recheck"
			q := seedParkedReview(t, st, ws, 1, true)
			old, _, err := st.Note(ctx, ws+"/checks")
			if err != nil {
				t.Fatal(err)
			}
			if boundary == "kick-back" {
				err = st.AddFeed(ctx, ws, "transition", Transition{From: "gate", To: "build"})
			} else {
				err = st.AddFeed(ctx, ws, "step", map[string]string{"kind": "steer"})
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.PutNote(ctx, NoteInput{ID: ws + "/heads", Kind: "RESULT", Text: "Rechecked"}); err != nil {
				t.Fatal(err)
			}
			r := &Runner{Store: st, Factory: DemoFactory{}}
			if err := r.finishReview(ctx, ws, q.Key, q.Instance); err != nil {
				t.Fatal(err)
			}
			rep, err := st.finalReport(ctx, ws, "")
			if err != nil || rep == nil || !slices.Contains(rep.Result.Evidence, old.Citation) {
				t.Fatal(rep, err)
			}
			srv := httptest.NewServer(Handler(st, r))
			defer srv.Close()
			resp, err := http.Get(srv.URL + rep.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if !strings.Contains(string(body), old.ID+" · "+old.Citation+" · Stale") || strings.Count(string(body), "Stale") != 1 || !strings.Contains(string(body), "Rechecked") {
				t.Fatalf("expected only earlier checks marked stale: %s", body)
			}
		})
	}
}

func TestFinishWithoutReview(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		draft bool
	}{{"stack", 11, false}, {"draft", 1, true}, {"ready", 1, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "fab.db")
			open := func() *Store {
				st, err := OpenStore(path)
				if err != nil {
					t.Fatal(err)
				}
				return st
			}
			const ws = "atlas/restack"
			st := open()
			q := seedParkedReview(t, st, ws, tc.count, tc.draft)
			st.Close()
			st = open()
			r := &Runner{Store: st, Factory: DemoFactory{}}
			srv := httptest.NewServer(Handler(st, r))
			base := "/v1/questions/" + url.PathEscape(q.ID)
			post := func(expected int64, status int) {
				call(t, srv, "POST", base+"/finish-without-review", map[string]int64{"expected": expected}, status, nil)
			}
			post(0, 400)
			post(q.Instance+1, 409)
			call(t, srv, "POST", base+"/answer", map[string]string{"answer": finishChoice}, 400, nil)
			post(q.Instance, 200)
			post(q.Instance, 409)
			srv.Close()
			st.Close()
			st = open()
			defer st.Close()
			r = &Runner{Store: st, Factory: DemoFactory{}}
			srv = httptest.NewServer(Handler(st, r))
			defer srv.Close()
			post(q.Instance, 409)
			if pending, err := st.PendingEvents(ctx, ws); err != nil || len(pending) != 0 {
				t.Fatal(pending, err)
			}
			if _, err := r.Tick(ctx, ws); err != nil {
				t.Fatal(err)
			}
			if err := r.Drain(ctx, ws); err != nil {
				t.Fatal(err)
			}
			var d wsDetail
			call(t, srv, "GET", "/v1/workstreams/atlas%2Frestack", nil, 200, &d)
			if d.Workstream.Phase != "done" || len(d.Agents) != 1 || len(d.Questions) != 1 || d.Questions[0].Answer == nil || *d.Questions[0].Answer != finishChoice || len(d.Reports) != 1 || d.Reports[0].Previous {
				t.Fatal(d)
			}
			var saved int
			if err := st.db.QueryRow(`SELECT count(*) FROM submissions WHERE ws=?1 AND (
				(slot='receipt:tip' AND seq=json_extract(?2,'$.receiptSeq')) OR
				(slot='handoff' AND json_extract(payload,'$')=json_extract(?2,'$.lastBuild.reply')))`, ws, string(d.State)).Scan(&saved); err != nil || saved != 2 {
				t.Fatal("lost receipt or handoff", saved, err)
			}
			var f finishRecord
			if err := json.Unmarshal(d.State, &f); err != nil || f.Publication != finishChoice || len(f.Incomplete) != 1 || f.LastGate != nil || len(f.PRs) != tc.count || f.PRs[0].Draft != tc.draft || f.PRs[0].State != "OPEN" {
				t.Fatal(f, err)
			}
			task, _, err := st.Note(ctx, ws)
			if err != nil || task.Status != "DONE" || len(task.Evidence) != tc.count+2 || !slices.Contains(task.Evidence, d.Reports[0].Result.Citation) {
				t.Fatal(task, err)
			}
			resp, err := http.Get(srv.URL + d.Reports[0].URL)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			for _, want := range []string{finishReason, "no verdict", "Stack rebuilt", "Empty exports overwrite", "unit passed", "failed: missing fixture &lt;orders&gt;", f.PRs[tc.count-1].Head} {
				if !strings.Contains(string(body), want) {
					t.Fatalf("missing %q in report: %s", want, body)
				}
			}
			if _, err := r.Steer(ctx, ws, "Another change"); err != nil {
				t.Fatal(err)
			}
			if err := r.Drain(ctx, ws); err != nil {
				t.Fatal(err)
			}
			post(q.Instance, 409)
			task, _, err = st.Note(ctx, ws)
			if err != nil || task.Status != "OPEN" || phaseOf(t, r, ws) != "build" {
				t.Fatal(task, err)
			}
		})
	}
}
