package fab

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func wsURL(id string) string { return "/v1/workstreams/" + url.PathEscape(id) }

func TestWorkstreamEvents(t *testing.T) {
	srv, r := apiServer(t)
	const id = "fab/history"
	path := wsURL(id) + "/events"
	call(t, srv, "GET", path, nil, 404, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "History", "path": id}, 201, nil)
	call(t, srv, "GET", path+"?since=-1", nil, 400, nil)
	for i := range 251 {
		if err := r.Store.AddFeed(t.Context(), id, "event", map[string]any{"kind": "test", "index": i}); err != nil {
			t.Fatal(err)
		}
	}
	var cursor int64
	var count int
	for {
		var page struct {
			Events []FeedEntry
			More   bool
		}
		call(t, srv, "GET", path+"?kind=test&since="+strconv.FormatInt(cursor, 10), nil, 200, &page)
		if len(page.Events) == 0 || len(page.Events) > 50 {
			t.Fatalf("page length: %d", len(page.Events))
		}
		for _, e := range page.Events {
			if e.WS != id || e.Seq <= cursor || e.Type != "event" {
				t.Fatalf("unexpected entry after %d: %+v", cursor, e)
			}
			cursor = e.Seq
			count++
		}
		if !page.More {
			break
		}
	}
	if count != 251 {
		t.Fatalf("got %d test events", count)
	}
}

// A workstream IS the TASK note at its path: created with it, kept by
// fab, DONE with its pull requests once it is done. Its id is the path,
// through the API (one escaped segment), its pages, reports and files.
func TestWorkstreamPaths(t *testing.T) {
	srv, r := apiServer(t)
	ctx := t.Context()

	// A bad path, a path like a branch of its parent's, a path a question has.
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "x", "path": "Fab/X"}, 400, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "x", "path": "fab/notes/1-core"}, 400, nil)
	call(t, srv, "POST", "/v1/notes", map[string]string{"id": "fab", "kind": "TASK", "text": "Build fab"}, 201, nil)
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
	// The standalone viewer no longer needs a second copy.
	if _, err := os.Stat(filepath.Join(r.ReportsDir, "fab~notes~dogfood", "report.html")); !os.IsNotExist(err) {
		t.Errorf("unexpected report file: %v", err)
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
	call(t, srv, "POST", "/v1/notes", map[string]string{"id": "dagger/engine", "kind": "TASK", "text": "Build engine"}, 201, nil)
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

// Through the runner and fake GraphQL: the demo factory can only learn
// which questions block the builder from the step event.
func TestWaitingOnBuilderQuestion(t *testing.T) {
	srv, r := apiServer(t)
	const ws = "app/sidebar"
	const id = ws + "/design"
	call(t, srv, "POST", "/v1/notes", map[string]string{"id": ws, "kind": "TASK", "text": "Sidebar"}, 201, nil)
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
	var needs struct{ Needs, OtherQuestions []Need }
	call(t, srv, "GET", "/v1/needs", nil, 200, &needs)
	ids := []string{}
	for _, nd := range needs.Needs {
		if nd.Kind == "note" {
			ids = append(ids, nd.ID)
		}
	}
	// shape holds up triage-box and the follow-up (and fab/notes through
	// it); repo-discovery holds up fab/intake and the dogfood workstream.
	if other := needs.OtherQuestions; len(other) != 2 || other[0].ID != "fab/notes/follow-up" || other[1].ID != "fab/notes/dogfood/naming" {
		t.Errorf("other open questions, by leverage: %v", other)
	}
	if !slices.Equal(ids, []string{"fab/intake/triage-box/shape", "fab/intake/repo-discovery"}) {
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
	call(t, srv, "GET", "/v1/decided?scope=fab", nil, http.StatusNotFound, nil)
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

func TestListWorkstreamsScope(t *testing.T) {
	srv, _ := apiServer(t)

	// Multi-repo umbrella scope with blockedBy dependency, plus a sibling
	// prefix-colliding scope and an unrelated root.
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "Engine context", "path": "dagger/agent-context/engine", "repo": "dagger/dagger",
	}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "SDK context", "path": "dagger/agent-context/sdk", "repo": "dagger/dagger-go-sdk",
		"blockedBy": []string{"dagger/agent-context/engine"},
	}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "Sibling prefix", "path": "dagger/agent-context-v2/other", "repo": "dagger/dagger",
	}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "Unrelated", "path": "fab/ui/other", "repo": "vito/fab",
	}, 201, nil)

	idsOf := func(query string) []WorkstreamSummary {
		var list struct{ Workstreams []WorkstreamSummary }
		call(t, srv, "GET", "/v1/workstreams"+query, nil, 200, &list)
		return list.Workstreams
	}
	names := func(wss []WorkstreamSummary) []string {
		out := make([]string, len(wss))
		for i, w := range wss {
			out[i] = w.ID
		}
		slices.Sort(out)
		return out
	}

	if got := names(idsOf("")); len(got) != 4 {
		t.Fatalf("all workstreams: %v", got)
	}
	scoped := idsOf("?scope=" + url.QueryEscape("dagger/agent-context"))
	if got := names(scoped); !slices.Equal(got, []string{"dagger/agent-context/engine", "dagger/agent-context/sdk"}) {
		t.Fatalf("scoped workstreams: %v", got)
	}
	// Leading/trailing slashes are trimmed, matching /v1/needs and /v1/ready.
	if got := names(idsOf("?scope=" + url.QueryEscape("/dagger/agent-context/"))); !slices.Equal(got, []string{"dagger/agent-context/engine", "dagger/agent-context/sdk"}) {
		t.Fatalf("trimmed scoped workstreams: %v", got)
	}
	// Exact leaf match returns just that workstream (the UI filters for strict descendants).
	if got := names(idsOf("?scope=" + url.QueryEscape("dagger/agent-context/sdk"))); !slices.Equal(got, []string{"dagger/agent-context/sdk"}) {
		t.Fatalf("leaf scoped workstreams: %v", got)
	}
	// BlockedOn and Repo are preserved on the scoped response.
	for _, w := range scoped {
		if w.ID == "dagger/agent-context/sdk" {
			if w.Repo != "dagger/dagger-go-sdk" || !w.Blocked || !slices.Equal(w.BlockedOn, []string{"dagger/agent-context/engine"}) {
				t.Errorf("sdk summary: %+v", w)
			}
		}
	}
	// Unknown scope returns empty list.
	if got := idsOf("?scope=nope/empty"); got == nil || len(got) != 0 {
		t.Fatalf("empty scope: %#v", got)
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
		{ID: "agent-dir/parked", Kind: "DECISION", Text: "Include parked agents", Labels: []string{"ws:agent-dir"}},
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
