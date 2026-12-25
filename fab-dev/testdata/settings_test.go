package fab

import (
	"fmt"
	"testing"
)

// Workstreams whose agents are gone, so their settings can change, or whose
// phase no demo agent has to reach. No model calls.
func TestSeedSettings(t *testing.T) {
	st, err := OpenStore("/tmp/fab.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	models := modelSettings{
		Build: modelChoice{Model: "gpt-5", Provider: "openai", Effort: "high"},
		Gate:  modelChoice{Model: "claude-opus-4-6", Effort: "low"},
	}
	for id, phase := range map[string]string{
		"atlas/quiet": "deliver", "atlas/unconfirmed": "deliver", "atlas/finished": "done", "atlas/retired": "abandoned",
	} {
		_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: id, Title: "Export charts", Repo: "sample/atlas", Brief: "Download charts as SVG."})
		if err != nil {
			t.Fatal(err)
		}
		state := fmt.Sprintf(`{"workstream":{"phase":%q,"id":%q,"stages":["build","gate","deliver"]},"round":{"build":1,"gate":1}}`, phase, id)
		if err := st.ApplyStep(ctx, ev, []byte(`{}`), StepResult{State: State(state)}, nil); err != nil {
			t.Fatal(err)
		}
		if err := st.saveModels(ctx, id, models); err != nil {
			t.Fatal(err)
		}
	}
	// As an interrupted save leaves it.
	if _, err := st.db.Exec(`UPDATE workstreams SET model_uncertain=1 WHERE id='atlas/unconfirmed'`); err != nil {
		t.Fatal(err)
	}
}
