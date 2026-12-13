package fab

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func wsURL(id string) string { return "/v1/workstreams/" + url.PathEscape(id) }

// A workstream IS the TASK note at its path: created with it, kept by
// fab, DONE with its pull requests once it is done. Its id is the path,
// through the API (one escaped segment), its pages, reports and files.
func TestWorkstreamPaths(t *testing.T) {
	srv, r := apiServer(t)
	ctx := t.Context()

	// A bad path, a path like a branch of its parent's, a path a question has.
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "x", "path": "Fab/X"}, 400, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "x", "path": "fab/notes/1-core"}, 400, nil)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "fab/asked", "kind": "QUESTION", "text": "?"}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "x", "path": "fab/asked"}, 409, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "x", "path": "fab/y", "blockedBy": []string{"nope/none"}}, 400, nil)

	var created struct{ Workstream Workstream }
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "Dogfood notes", "brief": "Use them on fab itself.",
		"repo": "vito/fab", "path": "fab/notes/dogfood", "blockedBy": []string{"fab/asked"}}, 201, &created)
	id := created.Workstream.ID
	if id != "fab/notes/dogfood" {
		t.Fatalf("id %q", id)
	}
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "again", "path": id}, 409, nil)

	var got struct{ Note NoteView }
	call(t, srv, "GET", noteURL(id), nil, 200, &got)
	if n := got.Note; n.Kind != "TASK" || n.By != "USER" || n.Text != "Dogfood notes\n\nUse them on fab itself." ||
		!slices.Contains(n.Labels, "repo:vito/fab") || !n.Workstream || !n.Blocked || !slices.Equal(n.BlockedOn, []string{"fab/asked"}) {
		t.Errorf("its TASK note: %+v", n)
	}
	// fab keeps it: agents write inside it.
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": id, "kind": "TASK", "text": "mine"}, 400, nil)

	// The board says it's blocked, and by what; the page is at its path.
	var list struct{ Workstreams []WorkstreamSummary }
	call(t, srv, "GET", "/v1/workstreams", nil, 200, &list)
	if len(list.Workstreams) != 1 || !list.Workstreams[0].Blocked || !slices.Equal(list.Workstreams[0].BlockedOn, []string{"fab/asked"}) {
		t.Errorf("board: %+v", list.Workstreams)
	}
	resp, err := http.Get(srv.URL + "/ws/" + id)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET /ws/%s: %v %v", id, err, resp.Status)
	}
	resp.Body.Close()

	// Through the demo factory to done: the TASK is DONE with the PR.
	var d wsDetail
	eventually(t, "a question", func() bool {
		call(t, srv, "GET", wsURL(id), nil, 200, &d)
		return len(d.Questions) == 1
	})
	if !strings.Contains(string(d.State), `"branch":"fab/fab/notes/dogfood/1-change"`) {
		t.Errorf("branch: %s", d.State)
	}
	call(t, srv, "POST", "/v1/questions/"+url.PathEscape(d.Questions[0].ID)+"/answer", map[string]string{"answer": "B"}, 200, nil)
	merge(t, r, id)
	n, _, err := r.Store.Note(ctx, id)
	if err != nil || n.Status != "DONE" || len(n.Evidence) != 1 || !strings.HasPrefix(n.Evidence[0], "https://github.com/vito/fab/pull/") {
		t.Errorf("TASK once done: %+v %v", n, err)
	}
	// The final report, at /r/<path>/, kept under the path's file name.
	if _, err := os.Stat(filepath.Join(r.ReportsDir, "fab~notes~dogfood", "report.html")); err != nil {
		t.Error(err)
	}
	resp, err = http.Get(srv.URL + "/r/fab/notes/dogfood/report.html")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("report: %v %v", err, resp.Status)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Dogfood notes") {
		t.Errorf("report: %.200s", body)
	}
	call(t, srv, "GET", "/r/fab/notes/../dogfood/report.html", nil, 404, nil)

	// A TASK split off earlier becomes a workstream's when one starts there.
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "fab/notes/later", "kind": "TASK", "text": "Later, maybe"}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "Later, now", "path": "fab/notes/later"}, 201, nil)
	n, hist, _ := r.Store.Note(ctx, "fab/notes/later")
	if n.Text != "Later, now" || n.By != "USER" || len(hist) != 2 {
		t.Errorf("adopted TASK: %+v (%d revisions)", n, len(hist))
	}
	// Without a path, a slug of the title, as before: suffixed when it is
	// taken, or names a scope with notes in it.
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "2 fixes"}, 201, &created)
	if created.Workstream.ID != "ws-2-fixes" {
		t.Errorf("slug id %q", created.Workstream.ID)
	}
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "dagger/engine/api", "kind": "QUESTION", "text": "?", "blocking": true}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "Dagger"}, 201, &created)
	if created.Workstream.ID != "dagger-2" {
		t.Errorf("a slug naming a scope with notes: %q", created.Workstream.ID)
	}
	// A suggested path (the composer's, not typed) is suffixed if taken.
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "Dogfood notes", "path": id, "unique": true}, 201, &created)
	if created.Workstream.ID != id+"-2" {
		t.Errorf("a suggested path, taken: %q", created.Workstream.ID)
	}
}

func TestAnswerAndSteerCommitTogether(t *testing.T) {
	ctx := t.Context()
	r := &Runner{Store: openTestStore(t)}
	if _, err := r.Create(ctx, Workstream{ID: "w", Title: "test"}); err != nil {
		t.Fatal(err)
	}
	blocking := true
	putNotes(t, r, NoteInput{ID: "w/q", Kind: "QUESTION", Text: "Which?", Blocking: &blocking})
	if _, err := r.Store.db.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON events WHEN NEW.kind = 'steer'
		BEGIN SELECT RAISE(ABORT, 'queue unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.AnswerNote(ctx, "w/q", "one"); err == nil || !strings.Contains(err.Error(), "queue unavailable") {
		t.Fatalf("expected enqueue failure: %v", err)
	}
	if q, _, err := r.Store.Note(ctx, "w/q"); err != nil || !q.NeedsAnswer() {
		t.Fatalf("answer not rolled back: %+v %v", q, err)
	}
	if _, err := r.Store.db.Exec(`DROP TRIGGER refuse`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.AnswerNote(ctx, "w/q", "two"); err != nil {
		t.Fatal(err)
	}
	evs, err := r.Store.PendingEvents(ctx, "w")
	if err != nil || len(evs) != 2 || !strings.Contains(string(evs[1].Body), `"answeredNote":"w/q"`) {
		t.Fatalf("pending after retry: %+v %v", evs, err)
	}
}

func TestDeliveryHoldProjection(t *testing.T) {
	ctx := t.Context()
	r, d, h := waitingDemo(t, "w/q")
	if _, ok, err := r.Store.AgentSettled(ctx, h, "IDLE", ""); err != nil || !ok {
		t.Fatalf("settle: %v %v", ok, err)
	}
	drainDemo(t, r)
	srv := httptest.NewServer(Handler(r.Store, r))
	defer srv.Close()
	r.Factory = rejectedAfterSend{DemoFactory{Agents: d}, "execution"}
	if _, _, err := r.AnswerNote(ctx, "w/q", "green"); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		drainDemo(t, r)
		var list struct{ Workstreams []WorkstreamSummary }
		call(t, srv, "GET", "/v1/workstreams", nil, 200, &list)
		var detail wsDetail
		call(t, srv, "GET", wsURL("w"), nil, 200, &detail)
		for _, w := range []Workstream{list.Workstreams[0].Workstream, detail.Workstream} {
			if !w.DeliveryHeld || len(w.WaitingOn) != 0 || !strings.Contains(w.Error, "Steer to recover") {
				t.Fatalf("missing recovery guidance: %+v", w)
			}
		}
	}
	check()
	if _, err := r.Steer(ctx, "w", "continue"); err != nil {
		t.Fatal(err)
	}
	check() // the recovery itself was refused
	if err := r.Store.SetWorkstreamError(ctx, "w", "tunnel unavailable"); err != nil {
		t.Fatal(err)
	}
	check() // a setup error doesn't hide the hold either
}

// Through the runner and fake GraphQL: the demo factory can only learn
// which questions block the builder from the step event.
func TestWaitingOnBuilderQuestion(t *testing.T) {
	srv, r := apiServer(t)
	const ws = "app/sidebar"
	const id = ws + "/design"
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": id, "kind": "QUESTION", "blocking": true, "text": "Which side?"}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"path": ws, "title": "Sidebar"}, 201, nil)
	eventually(t, "builder waiting on the note", func() bool {
		w, _, _ := r.Store.Workstream(t.Context(), ws)
		return slices.Equal(w.WaitingOn, []string{id})
	})
	var list struct{ Workstreams []WorkstreamSummary }
	call(t, srv, "GET", "/v1/workstreams", nil, 200, &list)
	if w := list.Workstreams[0]; w.Phase != "build" || !slices.Equal(w.WaitingOn, []string{id}) || w.OpenQuestions != 0 {
		t.Fatalf("board: %+v", w)
	}
	var d wsDetail
	call(t, srv, "GET", wsURL(ws), nil, 200, &d)
	if d.Session != "held" || !slices.Equal(d.Workstream.WaitingOn, []string{id}) || len(d.Questions) != 0 || len(d.Agents) != 1 || d.Agents[0].Waiting {
		t.Fatalf("waiting: %+v", d)
	}
	builder := d.Agents[0].Handle
	var needs struct{ Needs []Need }
	call(t, srv, "GET", "/v1/needs", nil, 200, &needs)
	if len(needs.Needs) != 1 || needs.Needs[0].ID != id || needs.Needs[0].Leverage != WeightIdleWorkstream || !slices.Equal(needs.Needs[0].Idle, []string{ws}) {
		t.Fatalf("needs: %+v", needs)
	}
	call(t, srv, "POST", noteURL(id)+"/answer", map[string]string{"answer": "Left"}, 200, nil)
	eventually(t, "resumed through gate", func() bool {
		d = wsDetail{}
		call(t, srv, "GET", wsURL(ws), nil, 200, &d)
		return d.Workstream.Phase == "gate" && len(d.Questions) == 1
	})
	if len(d.Workstream.WaitingOn) != 0 || !slices.ContainsFunc(d.Log, func(e FeedEntry) bool {
		msg := string(e.Data)
		return e.Type == "agent.sent" && strings.Contains(msg, builder) && strings.Contains(msg, "Which side?") && strings.Contains(msg, "Answer: Left")
	}) {
		t.Fatalf("after answer: %+v", d)
	}
}

// The demo's scopes: seeded once, with derived BLOCKED and needs ranked by
// leverage.
func TestDemoScopes(t *testing.T) {
	srv, r := apiServer(t)
	ctx := t.Context()
	for range 2 {
		if err := SeedDemoScopes(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	// One builder waits on a note and the other workstream on the gate.
	eventually(t, "both workstreams waiting on the owner", func() bool {
		qs, _ := r.Store.Questions(ctx, "", true)
		x, _ := r.Store.NoteIndex(ctx)
		return len(qs) == 1 && qs[0].WS == "fab/notes/dogfood" && x.Idle["fab/intake/triage-box"] && x.Idle["fab/notes/dogfood"]
	})
	var needs struct{ Needs []Need }
	call(t, srv, "GET", "/v1/needs", nil, 200, &needs)
	ids := []string{}
	for _, nd := range needs.Needs {
		if nd.Kind == "note" {
			ids = append(ids, nd.ID)
		}
	}
	// shape holds up triage-box and the follow-up (and fab/notes through
	// it); repo-discovery holds up fab/intake and the dogfood workstream.
	if !slices.Equal(ids, []string{"fab/intake/triage-box/shape", "fab/intake/repo-discovery", "fab/notes/follow-up", "fab/notes/dogfood/naming"}) {
		t.Errorf("notes in needs, by leverage: %v", ids)
	}
	x, err := r.Store.NoteIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"fab/intake", "fab/intake/triage-box", "fab/notes/dogfood", "fab/ui/prompt-history", "fab/notes"} {
		if !x.Blocked(id) {
			t.Errorf("%s is not blocked: %v", id, x.Blockers(id))
		}
	}
	if x.Blocked("fab") || x.Blocked("dagger/engine/prompt-queue") {
		t.Error("blocked where nothing holds it up")
	}
	var scopes struct{ Scopes []ScopeNode }
	call(t, srv, "GET", "/v1/scopes", nil, 200, &scopes)
	if len(scopes.Scopes) < 15 || scopes.Scopes[0].Path != "dagger" {
		t.Errorf("scopes: %+v", scopes.Scopes)
	}
	// Ready: agent-events first (fab/ui/live-agents waits on it), then
	// oldest first; one-box readied by the seeded answer, announced. Not
	// the prompt queue (it has a pull request), nor the umbrellas fab and
	// dagger (open work under them).
	var ready struct{ Ready []ReadyTask }
	call(t, srv, "GET", "/v1/ready", nil, 200, &ready)
	got := []string{}
	for _, r := range ready.Ready {
		got = append(got, r.ID)
	}
	if want := []string{"dagger/engine/agent-events", "fab/ui/pause-stop", "fab/tools/browser", "fab/intake/one-box"}; !slices.Equal(got, want) {
		t.Errorf("ready: %v, want %v", got, want)
	}
	feed, _ := r.Store.Feed(ctx, "", 0, 1000)
	if !slices.ContainsFunc(feed, func(e FeedEntry) bool {
		return e.Type == "note.ready" && strings.Contains(string(e.Data), `"id":"fab/intake/one-box"`)
	}) {
		t.Error("no note.ready entry for fab/intake/one-box")
	}
}

// A held session of a workstream at a path keeps its json and log under
// the path's file name, beside those of ids from before paths.
func TestHolderInfoAtPath(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"fab/notes/dogfood", "legacy-id"} {
		if err := writeHolderInfo(dir, HolderInfo{Name: name, PID: 42}); err != nil {
			t.Fatal(err)
		}
		info, err := ReadHolderInfo(dir, name)
		if err != nil || info.Name != name {
			t.Errorf("%s: %+v %v", name, info, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "fab~notes~dogfood.json")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "legacy-id.json")); err != nil {
		t.Error(err)
	}
}

// A real holder (the test binary as `fab hold`) holds a workstream's
// session at a path, and a later fab reattaches to it by that path.
func TestHolderHoldsPath(t *testing.T) {
	e := newFakeGQL(t, spawnsB1())
	dir := t.TempDir()
	ctx := t.Context()
	const ws = "fab/notes/dogfood"
	if _, err := testHolder(t, e, dir).Session(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "fab~notes~dogfood.json")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "fab~notes~dogfood.log")); err != nil {
		t.Error(err)
	}
	h := testHolder(t, e, dir)
	names, err := h.Reattach(ctx)
	if err != nil || !slices.Equal(names, []string{ws}) {
		t.Fatalf("reattached %v, %v", names, err)
	}
	h.Release(ws)
	if _, err := os.Stat(filepath.Join(dir, "fab~notes~dogfood.json")); !os.IsNotExist(err) {
		t.Errorf("released, its json: %v", err)
	}
	if _, err := ParseHoldArgs([]string{"--state-dir", dir, "fab/../x"}); err == nil {
		t.Error("hold took a name with ..")
	}
}

func TestLegacyBlockingAnswer(t *testing.T) {
	ctx := t.Context()
	r, d, h := waitingDemo(t, "w/old")
	// Migration cannot create the TASK over a decision, and a question
	// created before path validation may still be revised.
	if _, err := r.Store.db.Exec(`UPDATE notes SET kind='DECISION' WHERE id='w';
		UPDATE notes SET id='w/Old' WHERE id='w/old'; PRAGMA user_version = 0`); err != nil {
		t.Fatal(err)
	}
	if err := migrateScopes(ctx, r.Store.db); err != nil {
		t.Fatal(err)
	}
	blocking := true
	putNotes(t, r, NoteInput{ID: "w/Old", Kind: "QUESTION", Text: "Legacy?", Blocking: &blocking, Labels: []string{"ws:w"}})
	if _, ok, err := r.Store.AgentSettled(ctx, h, "IDLE", ""); err != nil || !ok {
		t.Fatalf("settle: %v %v", ok, err)
	}
	if w := drainDemo(t, r); !slices.Equal(w.WaitingOn, []string{"w/Old"}) {
		t.Fatalf("legacy wait: %+v", w)
	}
	if _, relay, err := r.AnswerNote(ctx, "w/Old", "yes"); err != nil || !slices.Equal(relay.Steered, []string{"w"}) {
		t.Fatalf("legacy relay: %+v %v", relay, err)
	}
	drainDemo(t, r)
	if len(d.sent[h]) != 2 || !strings.Contains(d.sent[h][1], "Legacy?") {
		t.Fatalf("missing answer: %v", d.sent)
	}
}

// fab.db from before scopes: each workstream keeps its id (its branches,
// PRs and sessions as they were) and gets its TASK note; ws:-labeled notes
// outside its scope move in.
func TestMigrateScopes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fab.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// The notes first: with no workstream yet, they stay where they're put.
	for _, in := range []NoteInput{
		{ID: "agent-dir/parked", Kind: "QUESTION", Text: "Parked?", Labels: []string{"ws:agent-dir"}},
		{ID: "directory/keyed", Kind: "DECISION", Text: "Keyed by handle", Labels: []string{"ws:agent-dir"}},
		{ID: "other/thing", Kind: "TASK", Text: "Unrelated"},
	} {
		if _, err := st.PutNote(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO workstreams (id, title, brief, repo, base, phase, state, created_at, updated_at)
			VALUES ('agent-dir', 'Agent dir', 'List agents', 'vito/dagger', 'main', 'build', '{}', '2026-01-01T00:00:00.000000000Z', '2026-01-01T00:00:00.000000000Z')`,
		`INSERT INTO workstreams (id, title, brief, repo, base, phase, state, created_at, updated_at)
			VALUES ('typo', 'Fix a typo', '', 'vito/fab', 'main', 'done',
			'{"prs":[{"url":"https://github.com/vito/fab/pull/3","state":"MERGED"}]}', '2026-01-02T00:00:00.000000000Z', '2026-01-02T00:00:00.000000000Z')`,
		`PRAGMA user_version = 0`,
	} {
		if _, err := st.db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	for range 2 { // and again: once only
		st, err = OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		notes, _ := st.Notes(ctx, NoteQuery{})
		ids := []string{}
		for _, n := range notes {
			ids = append(ids, n.ID)
		}
		slices.Sort(ids)
		if want := []string{"agent-dir", "agent-dir/directory/keyed", "agent-dir/parked", "other/thing", "typo"}; !slices.Equal(ids, want) {
			t.Fatalf("notes %v, want %v", ids, want)
		}
		task, _, _ := st.Note(ctx, "agent-dir")
		if task.Kind != "TASK" || task.Status != "OPEN" || task.Text != "Agent dir\n\nList agents" || !slices.Contains(task.Labels, "repo:vito/dagger") {
			t.Errorf("agent-dir's TASK: %+v", task)
		}
		done, _, _ := st.Note(ctx, "typo")
		if done.Status != "DONE" || !slices.Equal(done.Evidence, []string{"https://github.com/vito/fab/pull/3"}) {
			t.Errorf("typo's TASK: %+v", done)
		}
		moved, hist, err := st.Note(ctx, "agent-dir/directory/keyed")
		if err != nil || !slices.Contains(moved.Labels, "was:directory/keyed") || len(hist) != 1 || hist[0].ID != "agent-dir/directory/keyed" {
			t.Errorf("moved: %+v %+v %v", moved, hist, err)
		}
		st.Close()
	}
}
