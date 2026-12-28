package fab

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The factory asks which pull requests other workstreams record on one
// branch. Nothing of theirs is in the event of a step.
func TestDeliverNeighbors(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	add := func(id, repo, phase, state string) {
		t.Helper()
		if _, _, err := st.CreateWorkstream(ctx, Workstream{ID: id, Title: id, Repo: repo}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.Exec(`UPDATE workstreams SET phase=?, state=? WHERE id=?`, phase, state, id); err != nil {
			t.Fatal(err)
		}
	}
	const odd = "fab/a&b=c+d%20#e;f"
	add("lower", "github.com/Vito/Dang", "deliver", `{"workstream":{"repo":"github.com/Vito/Dang","stages":["build","gate","deliver"]},"receiptSeq":0,"prs":[
		{"repo":"vito/dang","branch":"one","number":402,"createdHere":true,"body":"private prose","title":"One"},
		{"repo":"vito/dang","headRepo":"fork/dang","branch":"one","number":7,"assigned":true},
		{"repo":"vito/dang","branch":"not-open-yet","number":null,"createdHere":true},
		{"repo":"vito/dang","branch":"gone","number":8,"createdHere":true}]}`)
	add("review", "vito/dang", "done", `{"workstream":{"repo":"vito/dang","phase":"done","stages":["gate"]},"prs":[{"branch":"`+odd+`","number":9,"assigned":true}]}`)
	add("elsewhere", "vito/fab", "deliver", `{"workstream":{"repo":"vito/fab"},"prs":[{"repo":"vito/fab","branch":"one","number":1,"createdHere":true}]}`)
	add("fresh", "vito/dang", "intake", `{"workstream":{"repo":"vito/dang"}}`)
	add("a/top", "vito/dang", "deliver", `{"workstream":{"repo":"vito/dang","phase":"deliver"},"prs":[{"repo":"vito/dang","branch":"one","number":403,"createdHere":true}]}`)
	// Written by a build that hasn't settled, so not in its state: one just
	// opened, one closed, one never confirmed.
	receipts := []struct{ slot, payload string }{
		{"receipt:open", `{"key":"open","kind":"open","target":{},"observed":null}`},
		{"receipt:open", `{"key":"open","kind":"open","target":{},"observed":{"repo":"vito/dang","headRepo":"vito/dang","branch":"new","number":10,"createdHere":true}}`},
		{"receipt:close", `{"key":"close","kind":"close","target":{},"observed":{"repo":"vito/dang","headRepo":"vito/dang","branch":"gone","number":8,"retired":true}}`},
		{"receipt:lost", `{"key":"lost","kind":"open","target":{"branch":"lost"},"observed":null}`},
	}
	for i, r := range receipts {
		if _, err := st.db.Exec(`INSERT INTO submissions(ws,handle,attempt,nonce,slot,payload) VALUES('lower','B','1:0',?,?,?)`, i, r.slot, r.payload); err != nil {
			t.Fatal(err)
		}
	}
	seen := &eventFactory{}
	run := &Runner{Store: st, Factory: seen, Sessions: NoSessions{}}
	h := Handler(st, run)
	get := func(ws, query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/workstreams/"+url.PathEscape(ws)+"/neighbors"+query, nil))
		return w
	}
	type found struct {
		WS, Phase string
		Stages    []string
		PR        struct {
			Repo, HeadRepo, Branch string
			Number                 int
			CreatedHere, Retired   bool
			Assigned               *bool
		}
	}
	// The PRs on branch by number, which must be exactly these.
	on := func(branch string, numbers ...int) map[int]found {
		t.Helper()
		w := get("a/top", "?branch="+url.QueryEscape(branch))
		body := w.Body.String()
		var list []found
		if err := json.Unmarshal([]byte(body), &list); w.Code != http.StatusOK || err != nil || list == nil {
			t.Fatalf("%s: %d %s", branch, w.Code, body)
		}
		got := map[int]found{}
		for _, n := range list {
			got[n.PR.Number] = n
			if n.PR.Branch != branch || n.PR.Repo != "vito/dang" && n.PR.Repo != "Vito/Dang" {
				t.Errorf("%s: %+v", branch, n)
			}
		}
		if len(list) != len(numbers) || strings.Contains(body, "private prose") {
			t.Fatalf("%s: expected %v in %s", branch, numbers, body)
		}
		for _, number := range numbers {
			if _, ok := got[number]; !ok {
				t.Fatalf("%s: no #%d in %s", branch, number, body)
			}
		}
		return got
	}

	// Neither this workstream's own nor another repository's.
	one := on("one", 402, 7)
	if n := one[402]; n.WS != "lower" || n.Phase != "deliver" || len(n.Stages) != 3 || !n.PR.CreatedHere || n.PR.HeadRepo != "vito/dang" || n.PR.Assigned != nil {
		t.Errorf("#402: %+v", n)
	}
	if n := one[7]; n.PR.HeadRepo != "fork/dang" || n.PR.Assigned == nil || !*n.PR.Assigned {
		t.Errorf("#7 is a fork's: %+v", n)
	}
	if n := on("gone", 8)[8]; !n.PR.Retired || !n.PR.CreatedHere {
		t.Errorf("#8 was closed: %+v", n)
	}
	if n := on(odd, 9)[9]; n.Phase != "done" || len(n.Stages) != 1 || n.PR.HeadRepo != "vito/dang" {
		t.Errorf("#9 is only reviewed: %+v", n)
	}
	if n := on("new", 10)[10]; n.Phase != "deliver" || len(n.Stages) != 3 || !n.PR.CreatedHere {
		t.Errorf("#10 was just opened: %+v", n)
	}
	on("lost")
	on("main")
	on("not-open-yet")
	// The step that took the receipts in may since have settled the PR.
	if _, err := st.db.Exec(`UPDATE workstreams SET state=json_set(state,'$.receiptSeq',(SELECT max(seq) FROM submissions)) WHERE id='lower'`); err != nil {
		t.Fatal(err)
	}
	on("new")
	if n := on("gone", 8)[8]; n.PR.Retired {
		t.Errorf("#8 as the state has it: %+v", n)
	}

	if w := get("a/top", ""); w.Code != http.StatusBadRequest {
		t.Errorf("no branch: %d %s", w.Code, w.Body)
	}
	if w := get("nobody", "?branch=one"); w.Code != http.StatusNotFound {
		t.Errorf("unknown workstream: %d %s", w.Code, w.Body)
	}

	ev, err := st.AppendEvent(ctx, "a/top", map[string]any{"kind": "tick"})
	if err != nil {
		t.Fatal(err)
	}
	if err := run.step(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if body := string(seen.event); body == "" || strings.Contains(body, "neighbors") {
		t.Errorf("step event: %s", body)
	}
}

// eventFactory keeps the event of the last step and changes nothing.
type eventFactory struct {
	DemoFactory
	event json.RawMessage
}

func (f *eventFactory) Step(_ context.Context, _ string, state State, event json.RawMessage) (json.RawMessage, error) {
	f.event = event
	return json.Marshal(StepResult{State: state})
}

func TestAbandonUnlinked(t *testing.T) {
	q := Question{Kind: "unlinked", Options: []string{"Check again", "Deliver without a stack", "Abandon"}}
	for answer, want := range map[string]bool{"C": true, "Abandon": true, "A": false, "B": false, "Deliver without a stack": false} {
		if abandons(q, answer) != want {
			t.Errorf("abandons(%q) = %v", answer, !want)
		}
	}
}
