package fab

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Deliver sees what other workstreams record in its repository, and only
// there: never in the stored event.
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
	add("lower", "github.com/Vito/Dang", "deliver", `{"workstream":{"repo":"github.com/Vito/Dang","stages":["build","gate","deliver"]},"receiptSeq":0,"prs":[
		{"repo":"vito/dang","branch":"one","number":402,"createdHere":true,"body":"private prose","title":"One"},
		{"repo":"vito/dang","headRepo":"fork/dang","branch":"two","number":7,"assigned":true},
		{"repo":"vito/dang","branch":"gone","number":8,"createdHere":true}]}`)
	add("review", "vito/dang", "done", `{"workstream":{"repo":"vito/dang","phase":"done","stages":["gate"]},"prs":[{"branch":"three","number":9,"assigned":true}]}`)
	add("elsewhere", "vito/fab", "deliver", `{"workstream":{"repo":"vito/fab"},"prs":[{"repo":"vito/fab","branch":"one","number":1,"createdHere":true}]}`)
	add("top", "vito/dang", "deliver", `{"workstream":{"repo":"vito/dang","phase":"deliver"},"prs":[{"repo":"vito/dang","branch":"four","number":403,"createdHere":true}]}`)
	// Opened and closed by a build that hasn't settled, so not in its state.
	for slot, payload := range map[string]string{
		"receipt:open":  `{"key":"open","kind":"open","target":{},"observed":{"repo":"vito/dang","headRepo":"vito/dang","branch":"new","number":10,"createdHere":true}}`,
		"receipt:close": `{"key":"close","kind":"close","target":{},"observed":{"repo":"vito/dang","headRepo":"vito/dang","branch":"gone","number":8,"retired":true}}`,
		"receipt:lost":  `{"key":"lost","kind":"open","target":{"branch":"lost"},"observed":null}`,
	} {
		if _, err := st.db.Exec(`INSERT INTO submissions(ws,handle,attempt,nonce,slot,payload) VALUES('lower','B','1:0',?1,?1,?2)`, slot, payload); err != nil {
			t.Fatal(err)
		}
	}
	seen := &eventFactory{}
	r := &Runner{Store: st, Factory: seen, Sessions: NoSessions{}}
	tick := func(ws string) string {
		t.Helper()
		ev, err := st.AppendEvent(ctx, ws, map[string]any{"kind": "tick"})
		if err != nil {
			t.Fatal(err)
		}
		if err := r.step(ctx, ev); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(ev.Body), "neighbors") {
			t.Fatal("neighbors in the stored event")
		}
		return string(seen.event)
	}
	body := tick("top")
	var event struct {
		Neighbors []struct {
			WS, Phase string
			Stages    []string
			PR        struct {
				Repo, HeadRepo, Branch string
				Number                 int
				CreatedHere, Retired   bool
				Assigned               *bool
			}
		}
	}
	if err := json.Unmarshal([]byte(body), &event); err != nil {
		t.Fatal(err)
	}
	got := map[int]int{}
	for i, n := range event.Neighbors {
		got[n.PR.Number] = i
	}
	if len(got) != 5 || len(event.Neighbors) != 5 || strings.Contains(body, "private prose") {
		t.Fatalf("expected the repository's five other PRs: %s", body)
	}
	at := func(number int) int {
		i, ok := got[number]
		if !ok {
			t.Fatalf("no #%d in %s", number, body)
		}
		return i
	}
	if n := event.Neighbors[at(402)]; n.WS != "lower" || n.Phase != "deliver" || !n.PR.CreatedHere || n.PR.HeadRepo != "vito/dang" || n.PR.Assigned != nil {
		t.Errorf("#402: %+v", n)
	}
	if n := event.Neighbors[at(7)]; n.PR.HeadRepo != "fork/dang" || n.PR.Assigned == nil || !*n.PR.Assigned {
		t.Errorf("#7 is a fork's: %+v", n)
	}
	if n := event.Neighbors[at(8)]; !n.PR.Retired || !n.PR.CreatedHere {
		t.Errorf("#8 was closed: %+v", n)
	}
	if n := event.Neighbors[at(9)]; n.Phase != "done" || len(n.Stages) != 1 || n.PR.Repo != "vito/dang" || n.PR.HeadRepo != "vito/dang" {
		t.Errorf("#9 is only reviewed: %+v", n)
	}
	if n := event.Neighbors[at(10)]; n.PR.Branch != "new" || !n.PR.CreatedHere {
		t.Errorf("#10 was just opened: %+v", n)
	}
	// Only Deliver needs them.
	if body := tick("review"); strings.Contains(body, "neighbors") {
		t.Errorf("neighbors outside Deliver: %s", body)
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
