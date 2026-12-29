package fab

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Synthetic workstreams shared by chief and browser checks. No model calls.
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
	 {"round":3,"head":"bee8110","verdict":"PASS","report":"Latest review report","review":{"complete":true,"run":"final","reviewers":[{"handle":"gate3a"},{"handle":"gate3b"}],"verifiedSources":[1],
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
	seedAttempts(t, st, "atlas/export", 5, "")
	// The retry saw the R5 nit again. It cannot replace the verdict or
	// hide that completed finding among partial-only observations.
	seedAttempts(t, st, "atlas/retry", 6, `,{"round":6,"verdict":"INCOMPLETE","head":"cd72000","review":{"missing":["editor"],"findings":[
	 {"number":1,"identities":["5:1"],"severity":"IMPORTANT","claim":"Labels may be inconsistent"}]}}`)
}

// A builder and round 1's two finders in one trace, with no spans, then a
// second session that reports them again and whose round 2 named no agents.
// Beside the ledger, the state and provenance the factory writes a pull
// request's footer from, so the browser can compare its links with the UI's.
func TestSeedAgentLinks(t *testing.T) {
	st, err := OpenStore("/tmp/fab.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	const id = "atlas/links"
	_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: id, Title: "Export links", Repo: "sample/atlas"})
	if err != nil {
		t.Fatal(err)
	}
	state := `{"workstream":{"phase":"done","id":"atlas/links","title":"Export links","repo":"sample/atlas","base":"main"},"round":{"build":2,"gate":2},
	 "prs":[{"repo":"sample/atlas","branch":"links","base":"main","title":"Export links","number":43,"url":"https://github.com/sample/atlas/pull/43","state":"MERGED"}],
	 "gates":[
	 {"round":1,"head":"ad483c1","verdict":"BLOCK","review":{"run":"one","complete":true,"answered":2,"findings":[],"reviewers":[
	 {"name":"general","handle":"GENERALQQCNGSTGIWZVZLPHYD6","failed":false},{"name":"behavior","handle":"BEHAVIORQCNGSTGIWZVZLPHYD6","failed":false}]}},
	 {"round":2,"head":"62c640c","verdict":"PASS","report":"PASS"}]}`
	result := StepResult{State: State(state), Agents: []StepAgent{
		{Handle: "BUILDERQQCNGSTGIWZVZLPHYD6", Role: "builder"},
		{Handle: "GENERALQQCNGSTGIWZVZLPHYD6", Role: "gate", Name: "r1/general"},
		{Handle: "BEHAVIORQCNGSTGIWZVZLPHYD6", Role: "gate", Name: "r1/behavior"},
	}}
	t0 := time.Now().Add(-time.Hour)
	for i, trace := range []string{"4bf92f3577b34da6a3ce929d0e0e4701", "4bf92f3577b34da6a3ce929d0e0e4702"} {
		if i > 0 {
			if ev, err = st.AppendEvent(ctx, id, map[string]any{"kind": "tick"}); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.NoteSession(ctx, id, HolderInfo{PID: i + 1, TraceID: trace, Started: t0.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if err := st.ApplyStep(WithTrace(ctx, trace, ""), ev, []byte(`{}`), result, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.EndSessions(ctx, id); err != nil {
		t.Fatal(err)
	}
	for _, agent := range result.Agents {
		if _, err := st.SetAgentState(ctx, agent.Handle, "IDLE", ""); err != nil {
			t.Fatal(err)
		}
	}
	cloud := filepath.Join(t.TempDir(), "fab.toml")
	if err := os.WriteFile(cloud, []byte("[cloud]\norg = \"an org\"\nurl = \"https://cloud.example/base/\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Store: st, Cloud: &CloudConfig{Path: cloud}}
	provenance := r.provenanceJSON(ctx, id)
	for path, data := range map[string][]byte{"/tmp/state.json": []byte(state), "/tmp/provenance.json": provenance} {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func seedAttempts(t *testing.T, st *Store, id string, round int, retry string) {
	t.Helper()
	ctx := t.Context()
	_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: id, Title: "Export charts", Repo: "sample/atlas", Brief: "Download charts as SVG."})
	if err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{
	 "workstream":{"phase":"done","id":%q},"round":{"build":3,"gate":%d},
	 "incomplete":[
	 {"round":1,"verdict":"INCOMPLETE","head":"afa8101","report":"Export checks stopped early","review":{"missing":["behavior"],"findings":[
	 {"number":1,"severity":"IMPORTANT","claim":"Legend disappears on wide charts","path":"legend.go","line":18,"evidence":"width > 900","reproduction":"Export a panoramic chart."},
	 {"number":2,"severity":"CONCERN","claim":"Axis is clipped"},
	 {"number":3,"severity":"CONCERN","claim":"Zero shown as missing"},
	 {"number":4,"severity":"CONCERN","claim":"Dark palette is ignored"},
	 {"number":5,"severity":"CONCERN","claim":"Grid lines disappear"},
	 {"number":6,"severity":"CONCERN","claim":"Series overlap"},
	 {"number":7,"severity":"CONCERN","claim":"Caption is clipped"}]}},
	 {"round":3,"verdict":"INCOMPLETE","head":"aca9012","review":{"missing":["editor"],"findings":[
	 {"number":1,"severity":"IMPORTANT","claim":"Plot is blank"},
	 {"number":2,"severity":"CONCERN","claim":"Wrong locale"},
	 {"number":3,"severity":"CONCERN","claim":"Incorrect units"}]}}%s],
	 "gates":[
	 {"round":2,"verdict":"BLOCK","head":"afa8101","review":{"complete":true,"findings":[
	 {"number":1,"severity":"IMPORTANT","claim":"Axis is clipped"},
	 {"number":2,"severity":"CONCERN","claim":"Zero shown as missing"},
	 {"number":3,"severity":"CONCERN","claim":"Dark palette is ignored"},
	 {"number":4,"severity":"CONCERN","claim":"Grid lines disappear"},
	 {"number":5,"severity":"CONCERN","claim":"Series overlap"},
	 {"number":6,"severity":"CONCERN","claim":"Caption is clipped"}]}},
	 {"round":4,"verdict":"BLOCK","head":"aca9012","review":{"complete":true,"verification":[
	 {"round":2,"finding":1,"status":"RESOLVED_OR_ANSWERED"},
	 {"round":2,"finding":2,"status":"RESOLVED_OR_ANSWERED"},
	 {"round":2,"finding":3,"status":"RESOLVED_OR_ANSWERED"},
	 {"round":2,"finding":4,"status":"RESOLVED_OR_ANSWERED"},
	 {"round":2,"finding":5,"status":"RESOLVED_OR_ANSWERED"},
	 {"round":2,"finding":6,"status":"RESOLVED_OR_ANSWERED"}],"findings":[
	 {"number":1,"severity":"IMPORTANT","claim":"Plot is blank"},
	 {"number":2,"severity":"CONCERN","claim":"Wrong locale"},
	 {"number":3,"severity":"CONCERN","claim":"Incorrect units"}]}},
	 {"round":5,"verdict":"PASS","head":"aef8710","review":{"complete":true,"verification":[
	 {"round":4,"finding":1,"status":"RESOLVED_OR_ANSWERED"},
	 {"round":4,"finding":2,"status":"RESOLVED_OR_ANSWERED"},
	 {"round":4,"finding":3,"status":"RESOLVED_OR_ANSWERED"}],"findings":[
	 {"number":1,"severity":"NIT","claim":"Use sentence case for the export label"}]}}],
	 "answers":[{"round":4,"finding":1,"status":"FIXED","commit":"aef8710"},{"round":4,"finding":2,"status":"FIXED","commit":"aef8710"},{"round":4,"finding":3,"status":"FIXED","commit":"aef8710"}]
	}`, id, round, retry)
	if err := st.ApplyStep(ctx, ev, []byte(`{}`), StepResult{State: State(state)}, nil); err != nil {
		t.Fatal(err)
	}
}
