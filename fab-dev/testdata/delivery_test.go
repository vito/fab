package fab

import "testing"

// Known grants for the real delivery tools, no live agents or transcripts.
func TestSeedDelivery(t *testing.T) {
	st, err := OpenStore("/tmp/fab.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, id := range []string{"shots", "typo", "sample"} {
		_, ev, err := st.CreateWorkstream(t.Context(), Workstream{ID: id, Title: id, Repo: "vito/fab"})
		if err != nil {
			t.Fatal(err)
		}
		state := `{"workstream":{"phase":"build","id":"` + id + `"},"round":{"build":2,"gate":1,"repairGate":1},"agents":[{"handle":"B-` + id + `","role":"builder"}],"gates":[{"round":1,"verdict":"BLOCK","review":{"findings":[{"number":1,"claim":"Missing default"}]}}],"lastGate":{"round":1,"verdict":"BLOCK","review":{"findings":[{"number":1}]}}}`
		if id == "sample" {
			state = `{"workstream":{"phase":"done","id":"sample"},"round":{"build":2,"gate":1},"agents":[{"handle":"R","role":"report"}],"report":{"round":1,"status":"writing","handle":"R"}}`
		}
		ev.writer = "test-" + id
		if err := st.ApplyStep(t.Context(), ev, []byte(`{}`), StepResult{State: State(state)}, nil); err != nil {
			t.Fatal(err)
		}
	}
}
