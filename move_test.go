package fab

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestMoveLegacyScope(t *testing.T) {
	const old = "improve-the-fab-ui"
	const dest = "fab/ui/" + old
	const pr = "https://github.com/vito/fab/pull/3"
	const branch = "fab/" + old + "/1-ui"
	ctx := WithTrace(context.Background(), "trace1", "span")
	db := filepath.Join(t.TempDir(), "fab.db")
	r := &Runner{ReportsDir: t.TempDir(), AttachmentsDir: t.TempDir()}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	open := func() *httptest.Server {
		st, err := OpenStore(db)
		must(err)
		r.Store = st
		srv := httptest.NewServer(Handler(st, r))
		t.Cleanup(func() { srv.Close(); st.Close() })
		return srv
	}
	srv := open()
	st := r.Store
	w, ev, err := st.CreateWorkstream(ctx, Workstream{ID: old, Title: "Improve the UI", Repo: "vito/fab"})
	must(err)
	state := State(`{"schema":1,"workstream":{"id":"` + old + `","phase":"done"},"prs":[{"number":3,"branch":"` + branch + `","url":"` + pr + `","state":"MERGED"}],"agents":[{"handle":"builder"}]}`)
	reports, err := r.writeReports(w, []ReportSpec{{Name: "report.html", HTML: "original report"}})
	must(err)
	must(st.ApplyStep(ctx, ev, state, StepResult{State: state}, reports))
	_, err = r.PutAttachment(ctx, old, "after.png", []byte("\x89PNG\r\n\x1a\n"))
	must(err)
	_, err = st.SetAgentState(ctx, "builder", "RELEASED", "")
	must(err)
	for i, trace := range []string{"trace1", "trace2", "trace3"} {
		must(st.NoteSession(ctx, old, HolderInfo{TraceID: trace, PID: i + 1, Started: at(i)}))
		must(st.EndSessions(ctx, old))
	}
	sessions, err := st.WSSessions(ctx, old)
	must(err)
	if len(sessions) != 3 {
		t.Fatal(sessions)
	}
	for i := range sessions {
		sessions[i].WS = dest
	}
	put := func(n NoteInput) {
		_, err := r.Store.PutNote(ctx, n)
		must(err)
	}
	put(NoteInput{ID: "fab/ui/elm", Kind: "TASK", Text: "Elm"})
	put(NoteInput{ID: "fab/ui/pause-stop", Kind: "TASK", Text: "Controls"})
	put(NoteInput{ID: old + "/a/task", Kind: "TASK", Text: "First", Labels: []string{"ws:" + old, "branch:" + branch}, BlockedBy: []string{"fab/ui/elm"}})
	put(NoteInput{ID: old + "/a/task", Kind: "TASK", Text: "Second"})
	put(NoteInput{ID: old + "/b", Kind: "TASK", Text: "Inside", BlockedBy: []string{old + "/a/task"}})
	put(NoteInput{ID: old + "-other", Kind: "TASK", Text: "Outside", BlockedBy: []string{old, old + "/a/task", "fab/ui/elm"}})
	before, history, err := st.Note(ctx, old)
	must(err)
	log, err := st.RecentFeed(ctx, old, 200)
	must(err)
	call(t, srv, "POST", "/v1/scopes/"+old+"/move", map[string]string{"to": dest}, 200, nil)
	verify := func() {
		t.Helper()
		call(t, srv, "GET", "/v1/workstreams/"+old, nil, 404, nil)
		call(t, srv, "GET", reports[0].URL, nil, 404, nil)
		var d struct {
			wsDetail
			Sessions []WSSession `json:"sessions"`
		}
		call(t, srv, "GET", "/v1/workstreams/"+url.PathEscape(dest), nil, 200, &d)
		if d.Workstream.ID != dest || d.Workstream.Phase != "done" || !d.Workstream.CreatedAt.Equal(w.CreatedAt) || !reflect.DeepEqual(sessions, d.Sessions) {
			t.Fatalf("workstream %+v, sessions %+v", d.Workstream, d.Sessions)
		}
		fields, err := State(d.State).fields()
		must(err)
		var body struct{ PRs []trackedPull }
		must(json.Unmarshal(d.State, &body))
		if fields.Workstream.ID != dest || len(body.PRs) != 1 || body.PRs[0].Branch != branch || body.PRs[0].URL != pr {
			t.Fatalf("state: %s", d.State)
		}
		if len(d.Agents) != 1 || d.Agents[0].WS != dest || d.Agents[0].TraceID != "trace1" || len(d.Log) != len(log) {
			t.Fatalf("agents %+v log %+v", d.Agents, d.Log)
		}
		for i, e := range d.Log {
			if e.Seq != log[i].Seq || e.WS != dest || e.TraceID != log[i].TraceID || e.SpanID != log[i].SpanID {
				t.Fatalf("feed %+v", e)
			}
		}
		if len(d.Reports) != 1 || d.Reports[0].URL != reportURL(dest, "report.html") {
			t.Fatal(d.Reports)
		}
		resp, err := http.Get(srv.URL + d.Reports[0].URL)
		must(err)
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		must(err)
		if string(data) != "original report" || resp.Header.Get("Content-Security-Policy") == "" {
			t.Fatalf("report %s", data)
		}
		f, _, err := r.OpenAttachment(dest, "after.png")
		must(err)
		must(f.Close())
		var result string
		must(r.Store.db.QueryRow(`SELECT s.result FROM events e JOIN steps s ON s.event_seq = e.seq AND s.ws = e.ws
			WHERE e.seq = ? AND e.ws = ? AND e.kind = 'created'`, ev.Seq, dest).Scan(&result))
		if result != string(state) {
			t.Fatal("historical step was rewritten")
		}
		x, err := r.Store.NoteIndex(ctx)
		must(err)
		for _, s := range x.Scopes() {
			if InScope(s.Path, old) {
				t.Fatalf("stale scope: %s", s.Path)
			}
		}
		n, revs, err := r.Store.Note(ctx, dest)
		must(err)
		if n.Status != "DONE" || n.Rev != before.Rev || n.UpdatedAt != before.UpdatedAt || len(revs) != len(history) || !slices.Equal(n.Evidence, []string{pr}) {
			t.Fatal(n, revs)
		}
		_, revs, err = r.Store.Note(ctx, dest+"/a/task")
		must(err)
		if len(revs) != 2 || revs[0].Text != "First" || revs[1].Text != "Second" || revs[0].ID != dest+"/a/task" || revs[0].WS() != dest || !slices.Contains(revs[0].Labels, "branch:"+branch) {
			t.Fatal(revs)
		}
		_, revs, err = r.Store.Note(ctx, old+"-other")
		must(err)
		if !slices.Equal(revs[0].BlockedBy, []string{dest, dest + "/a/task", "fab/ui/elm"}) || !x.Blocked(dest+"/a/task") || !slices.Equal(x.Blocks(dest+"/a/task"), []string{dest + "/b", old + "-other"}) {
			t.Fatal(revs, x.blocks)
		}
	}
	verify()
	srv.Close()
	must(st.Close())
	srv = open()
	verify()
	if _, _, err := r.Store.CreateWorkstream(ctx, Workstream{ID: old, Title: "Reuse"}); !errors.Is(err, ErrExists) {
		t.Fatalf("reused files: %v", err)
	}
	must(r.MoveScope(ctx, "fab/ui", "ui")) // a namespace, not itself a note
	must(r.MoveScope(ctx, "ui", "fab/ui"))
	verify()
}

func TestDeleteAfterMoves(t *testing.T) {
	r, ctx := newTestRunner(t, newFakeGQL(t, DemoFactory{}))
	r.SessionsDir = t.TempDir()
	r.Rules = &PromptRules{Path: filepath.Join(t.TempDir(), "fab.toml")}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	g := &fakeGitHub{branches: map[string]bool{}}
	r.GitHub = g
	must(r.Rules.WriteDefault())
	putNotes(t, r, NoteInput{ID: "probe-restart", Kind: "TASK", Text: "Before adoption"})
	probe := filepath.Join(r.SessionsDir, "probe-restart.log")
	must(os.WriteFile(probe, []byte("unrelated"), 0600))
	must(r.MoveScope(ctx, "probe-restart", "legacy"))
	_, ev, err := r.Store.CreateWorkstream(ctx, Workstream{ID: "legacy", Title: "Legacy", Repo: "vito/fab"})
	must(err)
	state := State(`{"workstream":{"id":"legacy","phase":"done"}}`)
	must(r.Store.ApplyStep(ctx, ev, state, StepResult{State: state}, nil))
	paths := []string{"legacy", "middle", "project/ui"}
	for i, path := range paths {
		if i > 0 {
			must(r.MoveScope(ctx, paths[i-1], path))
		}
		must(os.WriteFile(filepath.Join(r.SessionsDir, wsFile(path)+".log"), []byte(path), 0600))
		branch := "fab/" + path + "/1-spare"
		g.branches["vito/fab:"+branch] = true
		must(r.Rules.Append(PromptRule{Name: path, Type: "approval", Kind: "git-push", Subject: Patterns{"repo @ refs/heads/" + branch}, Answer: "session"}, "test"))
	}
	_, raw, err := r.Store.Workstream(ctx, "project/ui")
	must(err)
	var s demoState
	must(json.Unmarshal(raw, &s))
	if s.Workstream.BranchScope != "legacy" {
		t.Fatalf("lost namespace: %s", raw)
	}
	p, err := r.PreviewDelete(ctx, "workstream", "project/ui")
	must(err)
	if len(p.Rules) != 1 || p.Rules[0].Name != "legacy" || p.Counts.Files != 3 {
		t.Fatal(p.Rules, p.Workstreams)
	}
	res, err := r.Delete(ctx, "workstream", "project/ui", DeleteOptions{Token: p.Token, DeleteBranches: true})
	must(err)
	if len(res.Errors) > 0 || !slices.Equal(g.calls, []string{"delete fab/legacy/1-spare"}) {
		t.Fatal(res.Errors, g.calls)
	}
	files, err := os.ReadDir(r.SessionsDir)
	must(err)
	rules, err := r.Rules.Rules()
	must(err)
	if len(files) != 1 || files[0].Name() != filepath.Base(probe) || len(rules) != 3 || slices.ContainsFunc(rules, func(rule PromptRule) bool { return rule.Name == "legacy" }) {
		t.Fatal(files, rules)
	}
}

func TestMoveMigratedActivity(t *testing.T) {
	r, ctx := newTestRunner(t, newFakeGQL(t, DemoFactory{}))
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// Before scopes, a topic and its owner were independent. Both old
	// names are valid destinations for unrelated notes after migration.
	for _, id := range []string{"to/q", "to/other"} {
		putNotes(t, r, NoteInput{ID: id, Kind: "QUESTION", Text: id, Labels: []string{"ws:legacy"}})
	}
	for _, ws := range []string{"legacy", "to"} {
		_, err := r.Store.db.Exec(`INSERT INTO workstreams (id,title,phase,state,created_at,updated_at) VALUES (?,?,'done','{}',?,?)`, ws, ws, now(), now())
		must(err)
	}
	_, err := r.Store.db.Exec(`PRAGMA user_version = 0`)
	must(err)
	must(migrateScopes(ctx, r.Store.db))
	putNotes(t, r, NoteInput{ID: "legacy/to/q", Kind: "QUESTION", Text: "Revised?"},
		NoteInput{ID: "unrelated", Kind: "TASK", Text: "Unrelated"})
	must(r.MoveScope(ctx, "unrelated", "to/other"))
	check := func(owner, id string, want int) {
		t.Helper()
		n, err := r.Store.count(ctx, `SELECT count(*) FROM feed WHERE ws = ? AND type IN ('note.recorded','note.answered') AND json_extract(data,'$.id') = ?`, owner, id)
		must(err)
		if n != want {
			t.Fatalf("%s in %s: got %d entries, want %d", id, owner, n, want)
		}
	}
	check("to", "to/other", 1)
	check("legacy", "legacy/to/other", 1)
	must(r.MoveScope(ctx, "legacy/to/q", "to/dest"))
	_, _, err = r.Store.AnswerNote(ctx, "to/dest", "Yes")
	must(err)
	check("to", "to/dest", 3)
	p, err := r.PreviewDelete(ctx, "workstream", "legacy")
	must(err)
	_, err = r.Delete(ctx, "workstream", "legacy", DeleteOptions{Token: p.Token})
	must(err)
	check("to", "to/dest", 4) // deletion also records removal of the ws:legacy label
	check("to", "to/other", 1)
}

func TestMoveNoteHistory(t *testing.T) {
	r, ctx := newTestRunner(t, newFakeGQL(t, DemoFactory{}))
	for _, id := range []string{"from", "to"} {
		_, ev, err := r.Store.CreateWorkstream(ctx, Workstream{ID: id, Title: id})
		if err != nil {
			t.Fatal(err)
		}
		state := State(`{"workstream":{"id":"` + id + `","phase":"done"}}`)
		if err := r.Store.ApplyStep(ctx, ev, state, StepResult{State: state}, nil); err != nil {
			t.Fatal(err)
		}
	}
	putNotes(t, r, NoteInput{ID: "from/sub/q", Kind: "QUESTION", Text: "Which?"},
		NoteInput{ID: "from/sub/gone", Kind: "TASK", Text: "Gone"},
		NoteInput{ID: "outside", Kind: "TASK", Text: "Wait", BlockedBy: []string{"from/sub/q", "from/sub/gone"}})
	remove := func(kind, id string) {
		p, err := r.PreviewDelete(ctx, kind, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Delete(ctx, kind, id, DeleteOptions{Token: p.Token}); err != nil {
			t.Fatal(err)
		}
	}
	remove("note", "from/sub/gone")
	putNotes(t, r, NoteInput{ID: "from/sub/gone", Kind: "TASK", Text: "Replacement"},
		NoteInput{ID: "later", Kind: "TASK", Text: "Wait on replacement", BlockedBy: []string{"from/sub/gone"}})
	if err := r.MoveScope(ctx, "from/sub", "to/sub"); err != nil {
		t.Fatal(err)
	}
	remove("workstream", "from")
	_, revs, err := r.Store.Note(ctx, "outside")
	if err != nil || len(revs) != 2 || !slices.Equal(revs[0].BlockedBy, []string{"to/sub/q", "from/sub/gone"}) {
		t.Fatal(revs, err)
	}
	later, _, err := r.Store.Note(ctx, "later")
	if err != nil || !slices.Equal(later.BlockedBy, []string{"to/sub/gone"}) {
		t.Fatal(later, err)
	}
	var previous string
	if err := r.Store.db.QueryRow(`SELECT json_extract(data,'$.blockedBy[1]') FROM feed WHERE type='note.recorded' AND json_extract(data,'$.id')='outside' ORDER BY seq LIMIT 1`).Scan(&previous); err != nil || previous != "from/sub/gone" {
		t.Fatal(previous, err)
	}
	if _, _, err := r.Store.AnswerNote(ctx, "to/sub/q", "This."); err != nil {
		t.Fatal(err)
	}
	n, err := r.Store.count(ctx, `SELECT count(*) FROM feed WHERE ws = 'to' AND type IN ('note.recorded','note.answered') AND json_extract(data,'$.id') = 'to/sub/q'`)
	if err != nil || n != 2 {
		t.Fatalf("retained %d feed entries: %v", n, err)
	}
}

type preflightProbe struct {
	DemoFactory
	check func()
}

func (p preflightProbe) Preflight(context.Context, string, State) (json.RawMessage, error) {
	p.check()
	return json.RawMessage(`{}`), nil
}

func TestMoveExcludesPreflight(t *testing.T) {
	r, ctx := newTestRunner(t, newFakeGQL(t, DemoFactory{}))
	_, ev, err := r.Store.CreateWorkstream(ctx, Workstream{ID: "finished", Title: "Done"})
	if err != nil {
		t.Fatal(err)
	}
	state := State(`{"workstream":{"id":"finished","phase":"done"}}`)
	if err := r.Store.ApplyStep(ctx, ev, state, StepResult{State: state}, nil); err != nil {
		t.Fatal(err)
	}
	r.Factory = preflightProbe{check: func() {
		if r.deleteMu.TryLock() {
			r.deleteMu.Unlock()
			t.Error("move could acquire lock while preflight opens the session")
		}
	}}
	srv := httptest.NewServer(Handler(r.Store, r))
	defer srv.Close()
	call(t, srv, "GET", "/v1/workstreams/finished/preflight", nil, 200, nil)
	if err := r.MoveScope(ctx, "finished", "moved"); err != nil {
		t.Fatal(err)
	}
	call(t, srv, "GET", "/v1/workstreams/finished/preflight", nil, 404, nil)
}

func TestMovedReservations(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := &Runner{Store: st}
	if err := SeedDemoScopes(ctx, r); err != nil {
		t.Fatal(err)
	}
	for _, ws := range []string{"fab/notes/dogfood", "fab/intake/triage-box"} {
		p, err := r.PreviewDelete(ctx, "workstream", ws)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Delete(ctx, "workstream", ws, DeleteOptions{Token: p.Token}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.MoveScope(ctx, "fab", "moved"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	r.Store, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Store.Close()
	if err := SeedDemoScopes(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := r.MoveScope(ctx, "moved/ui", "frontend"); err != nil {
		t.Fatal(err)
	}
	p, err := r.PreviewDelete(ctx, "scope", "moved")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Delete(ctx, "scope", "moved", DeleteOptions{Token: p.Token}); err != nil {
		t.Fatal(err)
	}
	r.Store.Close()
	r.Store, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Store.Close()
	if err := SeedDemoScopes(ctx, r); err != nil {
		t.Fatal(err)
	}
	putNotes(t, r, NoteInput{ID: "design/d", Kind: "DECISION", By: "USER", Text: "Decision"},
		NoteInput{ID: "design/d-impl", Kind: "TASK", Text: "Other work"})
	if err := r.MoveScope(ctx, "design/d-impl", "elsewhere"); err != nil {
		t.Fatal(err)
	}
	x, err := r.Store.NoteIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := x.DecidedTasks("design", nil)
	if len(d) != 1 || d[0].Path != "design/d-impl-2" || x.Notes["fab"].ID != "" || x.Notes["frontend/prompt-history"].ID == "" {
		t.Fatal(d)
	}
	if _, err := r.Create(ctx, Workstream{ID: d[0].Path, Title: "Implement"}); err != nil {
		t.Fatal(err)
	}
}

func TestMoveRefusals(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "fab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r := &Runner{Store: st}
	srv := httptest.NewServer(Handler(st, r))
	defer srv.Close()
	ctx := context.Background()
	for _, id := range []string{"a_b/n", "acb/n", "taken/child"} {
		if _, err := st.PutNote(ctx, NoteInput{ID: id, Kind: "TASK", Text: id}); err != nil {
			t.Fatal(err)
		}
	}
	w, ev, err := st.CreateWorkstream(ctx, Workstream{ID: "a_b/ws", Title: "Active"})
	if err != nil {
		t.Fatal(err)
	}
	refuse := func(from, to string, status int) {
		t.Helper()
		snapshot := func() string {
			var all string
			for _, table := range []string{"notes", "note_revisions", "workstreams", "events", "steps", "feed", "former_paths", "ws_sessions"} {
				rows, err := st.db.Query(`SELECT * FROM ` + table + ` ORDER BY rowid`)
				if err != nil {
					t.Fatal(err)
				}
				columns, _ := rows.Columns()
				for rows.Next() {
					row := make([]any, len(columns))
					for i := range row {
						row[i] = new(any)
					}
					if err := rows.Scan(row...); err != nil {
						t.Fatal(err)
					}
					b, _ := json.Marshal(row)
					all += table + string(b)
				}
				rows.Close()
			}
			return all
		}
		before := snapshot()
		call(t, srv, "POST", "/v1/scopes/"+url.PathEscape(from)+"/move", map[string]string{"to": to}, status, nil)
		if before != snapshot() {
			t.Fatalf("%s -> %s changed data", from, to)
		}
	}
	refuse("a_b", "moved", 409)
	state := State(`{"workstream":{"id":"a_b/ws","phase":"done"}}`)
	if err := st.ApplyStep(ctx, ev, state, StepResult{State: state}, nil); err != nil {
		t.Fatal(err)
	}
	refuse("a_b", "taken", 409)
	refuse("a_b", "taken/child", 409)
	refuse("a_b", "a_b", 409)
	refuse("a_b", "a_b/deeper", 409)
	refuse("a_b", "1-branch", 409)
	refuse("a_b", "", 400)
	refuse("a_b", "bad/../path", 400)
	refuse("missing", "free", 404)
	blocking := true
	if _, err := st.PutNote(ctx, NoteInput{ID: "acb/n/question", Kind: "QUESTION", Text: "Blocking?", Blocking: &blocking}); err != nil {
		t.Fatal(err)
	}
	refuse("acb/n/question", "taken/child/q", 409)
	if err := st.NoteSession(ctx, w.ID, HolderInfo{PID: 1, Started: at(0)}); err != nil {
		t.Fatal(err)
	}
	refuse("a_b", "moved", 409)
	if err := st.EndSessions(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`CREATE TRIGGER fail BEFORE UPDATE ON steps BEGIN SELECT RAISE(ABORT,'fail mid-move'); END`); err != nil {
		t.Fatal(err)
	}
	refuse("a_b", "moved", 500)
	if _, err := st.db.Exec(`DROP TRIGGER fail`); err != nil {
		t.Fatal(err)
	}
	if err := r.MoveScope(ctx, "a_b", "moved"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Note(ctx, "acb/n"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendEvent(ctx, "moved/ws", map[string]any{"kind": "steer"}); err != nil {
		t.Fatal(err)
	}
	refuse("moved", "next", 409)
}
