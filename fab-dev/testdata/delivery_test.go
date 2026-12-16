package fab

import "testing"

// Known grants for the real delivery tools, no live agents or transcripts.
func TestSeedDelivery(t *testing.T) {
	st, err := OpenStore("/tmp/fab.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, id := range []string{"shots", "typo", "sample", "investigate", "walkthrough", "reopened"} {
		_, ev, err := st.CreateWorkstream(t.Context(), Workstream{ID: id, Title: id, Repo: "vito/fab"})
		if err != nil {
			t.Fatal(err)
		}
		state := `{"workstream":{"phase":"build","id":"` + id + `"},"noPR":null,"round":{"build":2,"gate":1,"repairGate":1},"agents":[{"handle":"B-` + id + `","role":"builder"}],"gates":[{"round":1,"verdict":"BLOCK","review":{"findings":[{"number":1,"claim":"Missing default"}]}}],"lastGate":{"round":1,"verdict":"BLOCK","review":{"findings":[{"number":1}]}}}`
		if id == "sample" {
			state = `{"workstream":{"phase":"done","id":"sample"},"round":{"build":2,"gate":1},"agents":[{"handle":"R","role":"report"}],"report":{"round":1,"status":"writing","handle":"R"}}`
		}
		if id == "investigate" {
			state = `{"workstream":{"phase":"build","id":"investigate"},"round":{"build":1},"agents":[{"handle":"B-investigate","role":"builder"}]}`
		}
		var reports []Report
		if id == "walkthrough" {
			state = `{"workstream":{"phase":"done","id":"walkthrough"},"round":{"build":1},"noPR":{"summary":"The owner chose the compact layout. No implementation was requested.","evidence":["/walkthrough/screens r1 · Two mobile layouts","/walkthrough/choice r2 · Compact selected"]},"prs":[],"report":{"round":0,"status":"done"}}`
			reports = []Report{{WS: id, Name: "report.html", URL: reportURL(id, "report.html"), At: ev.At}}
		}
		if id == "reopened" {
			state = `{"workstream":{"phase":"gate","id":"reopened"},"round":{"build":2},"noPR":null,"report":null}`
			reports = []Report{{WS: id, Name: "report.html", version: "previous.html"}}
		}
		ev.writer = "test-" + id
		if err := st.ApplyStep(t.Context(), ev, []byte(`{}`), StepResult{State: State(state)}, reports); err != nil {
			t.Fatal(err)
		}
	}
}
