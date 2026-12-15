package fab

import "testing"

// One merged workstream shared by chief and browser checks. No model calls.
func TestSeedFindings(t *testing.T) {
	st, err := OpenStore("/tmp/fab.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	const id = "atlas/conversations/streaming"
	_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: id, Title: "Stream replies across tabs", Repo: "sample/atlas", Brief: "Keep conversations in sync across browser tabs."})
	if err != nil {
		t.Fatal(err)
	}
	state := `{
	 "workstream":{"phase":"done","id":"atlas/conversations/streaming"},"round":{"build":3,"gate":3},
	 "prs":[{"repo":"sample/atlas","branch":"stream","base":"main","title":"Stream replies across tabs","number":42,"url":"https://github.com/sample/atlas/pull/42","state":"MERGED"}],
	 "gates":[
	 {"round":1,"head":"ad483c1","verdict":"BLOCK","report":"Original review report","review":{"complete":true,"findings":[
	 {"number":1,"claim":"Pause can leave other tabs stuck","severity":"IMPORTANT","finders":["behavior","general"],"path":"stream.go","line":86,"evidence":"case <-done:","reproduction":"Open five tabs, pause in the first, resume in the last. Replies stop updating.","worth":"Other tabs miss the latest messages."},
	 {"number":2,"claim":"A reconnect drops the draft","severity":"IMPORTANT","path":"Draft.elm","line":42,"evidence":"draft = Nothing"},
	 {"number":3,"claim":"The cursor flickers after a reconnect","severity":"NIT","path":"Cursor.elm","line":16}]}},
	 {"round":2,"head":"62c640c","verdict":"BLOCK","report":"Second review report","review":{"complete":true,"verification":[
	 {"round":1,"finding":1,"status":"RESTATED","restatedAs":[1]},
	 {"round":1,"finding":2,"status":"RESOLVED_OR_ANSWERED","answer":{"status":"FIXED","commit":"62c640c"}},
	 {"round":1,"finding":3,"status":"RESTATED","restatedAs":[2]}],"findings":[
	 {"number":1,"claim":"Resume does not wake background tabs","severity":"IMPORTANT","identities":["1:1"],"path":"stream.go","line":88,"finders":["behavior"]},
	 {"number":2,"claim":"The cursor flickers after a reconnect","severity":"NIT","identities":["1:3"],"path":"Cursor.elm","line":16}]}},
	 {"round":3,"head":"bee8110","verdict":"PASS","report":"Latest review report","review":{"complete":true,"run":"final","verifiedSources":[1],
	 "rulings":[{"lead":0,"findings":[1],"why":"Drafts are intentionally local to each tab."}],"verification":[
	 {"round":2,"finding":1,"identities":["1:1"],"status":"RESTATED","restatedAs":[2],"answer":{"status":"FIXED","commit":"bee8110"}},
	 {"round":2,"finding":2,"identities":["1:3"],"status":"RESTATED","restatedAs":[1]}],"findings":[
	 {"number":1,"claim":"The cursor flickers after a reconnect","severity":"NIT","identities":["1:3"],"path":"Cursor.elm","line":16},
	 {"number":2,"claim":"Inactive tabs can still miss the first reply after resume","severity":"CONCERN","identities":["1:1"],"path":"stream.go","line":96,"finders":["behavior"],"worth":"Switching back now catches up."},
	 {"number":3,"claim":"Expired threads can lose unsent drafts on reload","severity":"IMPORTANT","section":"ADVISORY","path":"Draft.elm","line":31,"finders":["general"]},
	 {"number":4,"claim":"Offline status flashes on initial load","severity":"NIT","path":"Status.elm","line":57}]}}],
	 "answers":[{"round":1,"finding":2,"status":"FIXED","commit":"62c640c"},{"round":2,"finding":1,"status":"FIXED","commit":"bee8110"},
	 {"round":3,"finding":1,"status":"DEFERRED","note":"Follow up in /atlas/cursor"},{"round":3,"finding":3,"status":"DECLINED","note":"Expiry is outside this change."},{"round":3,"finding":4,"status":"FIXED","commit":"332504a"}]
	}`
	result := StepResult{
		State: State(state),
		Agents: []StepAgent{
			{Handle: "builder", Role: "builder"},
			{Handle: "gate1", Role: "gate", Name: "r1/editor"},
			{Handle: "gate2", Role: "gate", Name: "r2/editor"},
			{Handle: "gate3a", Role: "gate", Name: "r3/behavior"},
			{Handle: "gate3b", Role: "gate", Name: "r3/general"},
			{Handle: "gate3c", Role: "gate", Name: "r3/editor"},
		},
		Transitions: []Transition{
			{From: "build", To: "gate", Reason: "Check the revised reconnect logic"},
			{From: "gate", To: "deliver", Reason: "Round 3 passed"},
			{From: "deliver", To: "done", Reason: "Pull request merged"},
		},
	}
	if err := st.ApplyStep(ctx, ev, []byte(`{}`), result, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO reviews VALUES(?, 'gate3c','final','','{"entries":[{"actor":"general","finding":{"severity":"CONCERN","claim":"A second tab does not show a local draft"}}]}')`, id); err != nil {
		t.Fatal(err)
	}
	for _, agent := range result.Agents {
		if _, err := st.SetAgentState(ctx, agent.Handle, "IDLE", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.PutNote(ctx, NoteInput{Kind: "DECISION", ID: id + "/drafts", Text: "Keep unsent drafts local to each tab."}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutNote(ctx, NoteInput{Kind: "TASK", ID: "atlas/cursor", Text: "Keep the cursor steady"}); err != nil {
		t.Fatal(err)
	}
}
