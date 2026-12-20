package fab

import "testing"

// Known grants for the real delivery tools, no live agents or transcripts.
func TestSeedDelivery(t *testing.T) {
	st, err := OpenStore("/tmp/fab.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, id := range []string{"shots", "typo", "sample", "orders", "partial"} {
		_, ev, err := st.CreateWorkstream(t.Context(), Workstream{ID: id, Title: id, Repo: "vito/fab"})
		if err != nil {
			t.Fatal(err)
		}
		state := `{"workstream":{"phase":"build","id":"` + id + `"},"round":{"build":2,"gate":1,"repairGate":1},"agents":[{"handle":"B-` + id + `","role":"builder"}],"gates":[{"round":1,"verdict":"BLOCK","review":{"findings":[{"number":1,"claim":"Missing default"}]}}],"lastGate":{"round":1,"verdict":"BLOCK","review":{"findings":[{"number":1}]}}}`
		if id == "orders" {
			state = `{"workstream":{"phase":"build","id":"orders"},"round":{"build":1},"agents":[{"handle":"B-orders","role":"builder"}]}`
			if _, err := st.PutNote(t.Context(), NoteInput{ID: "orders/coverage", Kind: "RESULT", Text: "No refunds in the export"}); err != nil {
				t.Fatal(err)
			}
		}
		if id == "partial" {
			state = state[:len(state)-1] + `,"prs":[{"repo":"dagger/dagger","headRepo":"vito/dagger","number":7,"branch":"fix-inline-module-receiver","base":"main","head":"LEASE_PIN","state":"OPEN","draft":false,"assigned":true}]}`
		}
		if id == "shots" {
			_, err := st.db.Exec(`INSERT INTO submissions(ws,handle,attempt,nonce,slot,payload) VALUES('shots','B-shots','2:1','seed','receipt:seed','{"key":"seed","kind":"push","actor":"owner","sha":"h1","target":{"repo":"vito/fab","branch":"fab/shots/demo"},"observed":{"repo":"vito/fab","headRepo":"vito/fab","branch":"fab/shots/demo","head":"h1"}}')`)
			if err != nil {
				t.Fatal(err)
			}
		}
		if id == "sample" {
			state = `{"workstream":{"phase":"done","id":"sample"},"round":{"build":2,"gate":1},"agents":[{"handle":"R","role":"report"}],"report":{"round":1,"status":"writing","handle":"R"}}`
		}
		ev.writer = "test-" + id
		if err := st.ApplyStep(t.Context(), ev, []byte(`{}`), StepResult{State: State(state)}, nil); err != nil {
			t.Fatal(err)
		}
	}
}
