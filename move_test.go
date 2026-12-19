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
	"strings"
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
	must(os.Mkdir(filepath.Join(r.ReportsDir, old), 0700))
	must(os.WriteFile(filepath.Join(r.ReportsDir, old, finalName), []byte("original report"), 0600))
	reports := []Report{{WS: w.ID, Name: finalName, URL: reportURL(old, finalName)}}
	must(st.ApplyStep(ctx, ev, state, StepResult{State: state}, reports))
	_, err = r.PutAttachment(ctx, old, "after.png", []byte("\x89PNG\r\n\x1a\n"))
	must(err)
	// Done can precede release of the reporter and other agents.
	call(t, srv, "POST", "/v1/scopes/"+old+"/move", map[string]string{"to": dest}, 409, nil)
	_, err = st.db.Exec(`INSERT INTO reviews(ws,nonce,run,grants,journal) VALUES (?, 'n', 'gate1', '{}', '{"sealed":true}')`, old)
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
		var journalWS string
		must(r.Store.db.QueryRow(`SELECT ws FROM reviews WHERE run = 'gate1'`).Scan(&journalWS))
		if journalWS != dest {
			t.Fatalf("review journal belongs to %s", journalWS)
		}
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
	if _, err := st.PutNote(ctx, NoteInput{ID: "acb/n/optional", Kind: "QUESTION", Text: "Optional?"}); err != nil {
		t.Fatal(err)
	}
	refuse("acb/n/optional", "orphan", 409)
	refuse("acb/n/optional", "taken/child/q", 409)
	refuse("acb", "elsewhere", 409)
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

func TestMoveRewritesContext(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	r := &Runner{Store: st}
	put := func(in NoteInput) {
		t.Helper()
		if _, err := st.PutNote(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	// A note target and a namespace target (no umbrella note at dagger/trace-dsl).
	put(NoteInput{ID: "dagger/engine/rescue", Kind: "TASK", Text: "Rescue warning"})
	put(NoteInput{ID: "dagger/engine/rescue/rule", Kind: "DECISION", By: "USER", Text: "Warn on user modules"})
	put(NoteInput{ID: "dagger/trace-dsl/grammar", Kind: "DECISION", By: "USER", Text: "Shared grammar"})
	put(NoteInput{ID: "dagger/trace-dsl-other/keep", Kind: "DECISION", By: "USER", Text: "Unrelated sibling namespace"})
	put(NoteInput{ID: "dang/work", Kind: "TASK", Text: "Dang work", Context: []string{
		"dagger/engine/rescue", "dagger/trace-dsl", "dagger/trace-dsl-other",
	}})

	// Move exact note scope.
	if err := r.MoveScope(ctx, "dagger/engine/rescue", "dagger/core/rescue"); err != nil {
		t.Fatal(err)
	}
	// Move namespace scope.
	if err := r.MoveScope(ctx, "dagger/trace-dsl", "dagger/dsl"); err != nil {
		t.Fatal(err)
	}
	n, revs, err := st.Note(ctx, "dang/work")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"dagger/core/rescue", "dagger/dsl", "dagger/trace-dsl-other"}
	if !slices.Equal(n.Context, want) || len(revs) != 1 || !slices.Equal(revs[0].Context, want) {
		t.Fatalf("after move: note.Context=%v revs[0].Context=%v, want %v", n.Context, revs[0].Context, want)
	}
	// Moving a parent namespace rewrites child prefixes too.
	if err := r.MoveScope(ctx, "dagger", "dg"); err != nil {
		t.Fatal(err)
	}
	n, _, err = st.Note(ctx, "dang/work")
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"dg/core/rescue", "dg/dsl", "dg/trace-dsl-other"}
	if !slices.Equal(n.Context, want) {
		t.Fatalf("after parent move: note.Context=%v, want %v", n.Context, want)
	}
	b, err := st.Brief(ctx, BriefQuery{Scope: "dang/work", Decisions: true})
	if err != nil || !strings.Contains(b, "/dg/core/rescue/rule") || !strings.Contains(b, "/dg/dsl/grammar") {
		t.Fatalf("brief after moves (%v):\n%s", err, b)
	}
}

func TestMoveContextGuardrailsAndNamespaces(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	r := &Runner{Store: st}
	put := func(in NoteInput) {
		t.Helper()
		if _, err := st.PutNote(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	convID, err := st.accept(ctx, "", "Move context checks", "", false)
	if err != nil {
		t.Fatal(err)
	}

	put(NoteInput{ID: "dagger/trace-dsl/grammar", Kind: "DECISION", By: "USER", Text: "Grammar"})
	put(NoteInput{ID: "dang/work", Kind: "TASK", Text: "Dang work", Context: []string{"dagger/trace-dsl"}})

	// Moving the sole note out of a referenced namespace is refused (both direct move and proposeNoteMove).
	if err := r.MoveScope(ctx, "dagger/trace-dsl/grammar", "dagger/dsl/grammar"); !errors.Is(err, errMoveConflict) || !strings.Contains(err.Error(), "empties context namespace dagger/trace-dsl") {
		t.Fatalf("moving sole note out of referenced namespace: got %v", err)
	}
	if _, err := r.changeProposal(ctx, convID, "propose", proposalRequest{
		Turn: 1, Operation: "move", To: "dagger/dsl/grammar", Reason: "Relocate",
		Note: NoteInput{ID: "dagger/trace-dsl/grammar"},
	}); !errors.Is(err, errMoveConflict) {
		t.Fatalf("proposeNoteMove emptying context namespace: got %v", err)
	}

	// Moving a note INSIDE its own context target (ancestor violation) is refused.
	if err := r.MoveScope(ctx, "dang/work", "dagger/trace-dsl/work"); !errors.Is(err, errMoveConflict) || !strings.Contains(err.Error(), "ancestor") {
		t.Fatalf("moving note inside its context target: got %v", err)
	}
	if _, err := r.changeProposal(ctx, convID, "propose", proposalRequest{
		Turn: 1, Operation: "move", To: "dagger/trace-dsl/work", Reason: "Nest",
		Note: NoteInput{ID: "dang/work"},
	}); !errors.Is(err, errMoveConflict) {
		t.Fatalf("proposeNoteMove violating ancestor guardrail: got %v", err)
	}

	// Moving a context target INSIDE its referencing note (descendant violation) is refused.
	if err := r.MoveScope(ctx, "dagger/trace-dsl", "dang/work/dsl"); !errors.Is(err, errMoveConflict) || !strings.Contains(err.Error(), "inside") {
		t.Fatalf("moving context target inside referrer: got %v", err)
	}

	// Once a second note keeps dagger/trace-dsl non-empty, moving grammar out succeeds.
	put(NoteInput{ID: "dagger/trace-dsl/extra", Kind: "DECISION", By: "USER", Text: "Extra"})
	if err := r.MoveScope(ctx, "dagger/trace-dsl/grammar", "dagger/dsl/grammar"); err != nil {
		t.Fatalf("moving one of two notes in referenced namespace should succeed: %v", err)
	}
	// And dang/work remains revisable without errors.
	if _, err := st.PutNote(ctx, NoteInput{ID: "dang/work", Kind: "TASK", Text: "Dang work v2"}); err != nil {
		t.Fatalf("revising dang/work after move: %v", err)
	}
}
