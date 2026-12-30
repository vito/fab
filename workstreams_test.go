package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	// Unlinked leaf match returns just that workstream (the UI omits self from the rollup).
	if got := names(idsOf("?scope=" + url.QueryEscape("fab/ui/other"))); !slices.Equal(got, []string{"fab/ui/other"}) {
		t.Fatalf("unlinked leaf scoped workstreams: %v", got)
	}
	// Leaf with outgoing blockedBy includes its linked blocker with ScopeLinks.
	sdkScoped := idsOf("?scope=" + url.QueryEscape("dagger/agent-context/sdk"))
	if got := names(sdkScoped); !slices.Equal(got, []string{"dagger/agent-context/engine", "dagger/agent-context/sdk"}) {
		t.Fatalf("linked leaf scoped workstreams: %v", got)
	}
	for _, w := range sdkScoped {
		if w.ID == "dagger/agent-context/engine" {
			want := []ScopeLink{{Kind: "blockedBy", Direction: "outgoing", Source: "dagger/agent-context/sdk", Target: "dagger/agent-context/engine"}}
			if !slices.Equal(w.ScopeLinks, want) {
				t.Errorf("engine scopeLinks = %+v, want %+v", w.ScopeLinks, want)
			}
		}
		if w.ID == "dagger/agent-context/sdk" && len(w.ScopeLinks) != 0 {
			t.Errorf("in-scope sdk should not have scopeLinks: %+v", w.ScopeLinks)
		}
	}
	// BlockedOn and Repo are preserved on the scoped response, and in-scope
	// workstreams reachable by both path and blockedBy are never duplicated
	// or tagged as cross-scope links.
	for _, w := range scoped {
		if len(w.ScopeLinks) != 0 {
			t.Errorf("in-scope %s should not have scopeLinks: %+v", w.ID, w.ScopeLinks)
		}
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

func TestListWorkstreamsCrossScope(t *testing.T) {
	srv, _ := apiServer(t)

	// Scenario 1: shared initiative namespace (dagger/trace-dsl) with two
	// child workstreams plus an external workstream pointing context at it,
	// and a 2-hop transitive workstream that must NOT be pulled in.
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "Trace DSL engine", "path": "dagger/trace-dsl/engine", "repo": "dagger/dagger",
	}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "Trace DSL cloud", "path": "dagger/trace-dsl/cloud", "repo": "dagger/dagger-cloud",
		"blockedBy": []string{"dagger/trace-dsl/engine"},
	}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "Trace DSL syntax", "path": "dang/trace-dsl", "repo": "vito/dang",
		"context": []string{"dagger/trace-dsl"},
	}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "Transitive docs", "path": "docs/trace-dsl", "repo": "dagger/dagger.io",
		"context": []string{"dang/trace-dsl"},
	}, 201, nil)

	// Scenario 2: direct peer pair (dagger/engine/rescue blockedBy dang/rescue,
	// dang/rescue context dagger/engine/rescue).
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "Dang rescue syntax", "path": "dang/rescue", "repo": "vito/dang",
	}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "Engine rescue runtime", "path": "dagger/engine/rescue", "repo": "dagger/dagger",
		"blockedBy": []string{"dang/rescue"},
	}, 201, nil)
	// Add mutual context back-link on dang/rescue's TASK note? Workstream TASKs
	// are owned by fab, so put context on a child QUESTION or create dang/rescue
	// with context pointing to the pre-existing TASK; test the direct peer pair
	// by pre-creating the TASK notes first.
	call(t, srv, "POST", "/v1/notes", map[string]any{
		"id": "dagger/engine/peer-a", "kind": "TASK", "text": "Peer A",
	}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "Peer B", "path": "dang/peer-b", "repo": "vito/dang",
		"context": []string{"dagger/engine/peer-a"},
	}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "Peer A", "path": "dagger/engine/peer-a", "repo": "dagger/dagger",
		"blockedBy": []string{"dang/peer-b"},
	}, 201, nil)

	// Leaf workstream with no descendants and no links.
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"title": "Isolated leaf", "path": "fab/isolated", "repo": "vito/fab",
	}, 201, nil)

	byID := func(scope string) map[string]WorkstreamSummary {
		var list struct{ Workstreams []WorkstreamSummary }
		call(t, srv, "GET", "/v1/workstreams?scope="+url.QueryEscape(scope), nil, 200, &list)
		out := make(map[string]WorkstreamSummary, len(list.Workstreams))
		for _, w := range list.Workstreams {
			if _, dup := out[w.ID]; dup {
				t.Fatalf("scope %q returned duplicate workstream %q", scope, w.ID)
			}
			out[w.ID] = w
		}
		return out
	}
	keys := func(m map[string]WorkstreamSummary) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}

	// 1a. Shared initiative namespace: children + incoming context workstream, no 2-hop docs/trace-dsl.
	traceScope := byID("dagger/trace-dsl")
	if got := keys(traceScope); !slices.Equal(got, []string{"dagger/trace-dsl/cloud", "dagger/trace-dsl/engine", "dang/trace-dsl"}) {
		t.Fatalf("dagger/trace-dsl = %v", got)
	}
	if len(traceScope["dagger/trace-dsl/engine"].ScopeLinks) != 0 || len(traceScope["dagger/trace-dsl/cloud"].ScopeLinks) != 0 {
		t.Errorf("in-scope children should have no scopeLinks: %+v", traceScope)
	}
	wantTraceLink := []ScopeLink{{Kind: "context", Direction: "incoming", Source: "dang/trace-dsl", Target: "dagger/trace-dsl"}}
	if !slices.Equal(traceScope["dang/trace-dsl"].ScopeLinks, wantTraceLink) {
		t.Errorf("dang/trace-dsl scopeLinks = %+v, want %+v", traceScope["dang/trace-dsl"].ScopeLinks, wantTraceLink)
	}

	// 1b. Focusing dang/trace-dsl resolves outgoing context namespace to both dagger/trace-dsl/* workstreams
	// plus incoming context from docs/trace-dsl.
	dangTrace := byID("dang/trace-dsl")
	if got := keys(dangTrace); !slices.Equal(got, []string{"dagger/trace-dsl/cloud", "dagger/trace-dsl/engine", "dang/trace-dsl", "docs/trace-dsl"}) {
		t.Fatalf("dang/trace-dsl = %v", got)
	}
	if len(dangTrace["dang/trace-dsl"].ScopeLinks) != 0 {
		t.Errorf("in-scope dang/trace-dsl should have no scopeLinks")
	}
	for _, child := range []string{"dagger/trace-dsl/engine", "dagger/trace-dsl/cloud"} {
		want := []ScopeLink{{Kind: "context", Direction: "outgoing", Source: "dang/trace-dsl", Target: "dagger/trace-dsl"}}
		if !slices.Equal(dangTrace[child].ScopeLinks, want) {
			t.Errorf("%s scopeLinks = %+v, want %+v", child, dangTrace[child].ScopeLinks, want)
		}
	}

	// 2a. Direct peer pair: focusing dagger/engine/peer-a shows dang/peer-b once with both edges.
	peerA := byID("dagger/engine/peer-a")
	if got := keys(peerA); !slices.Equal(got, []string{"dagger/engine/peer-a", "dang/peer-b"}) {
		t.Fatalf("dagger/engine/peer-a = %v", got)
	}
	wantPeerALinks := []ScopeLink{
		{Kind: "blockedBy", Direction: "outgoing", Source: "dagger/engine/peer-a", Target: "dang/peer-b"},
		{Kind: "context", Direction: "incoming", Source: "dang/peer-b", Target: "dagger/engine/peer-a"},
	}
	if !slices.Equal(peerA["dang/peer-b"].ScopeLinks, wantPeerALinks) {
		t.Errorf("peerA -> peerB scopeLinks = %+v, want %+v", peerA["dang/peer-b"].ScopeLinks, wantPeerALinks)
	}

	// 2b. Direct peer pair: focusing dang/peer-b shows dagger/engine/peer-a once with both edges.
	peerB := byID("dang/peer-b")
	if got := keys(peerB); !slices.Equal(got, []string{"dagger/engine/peer-a", "dang/peer-b"}) {
		t.Fatalf("dang/peer-b = %v", got)
	}
	wantPeerBLinks := []ScopeLink{
		{Kind: "blockedBy", Direction: "incoming", Source: "dagger/engine/peer-a", Target: "dang/peer-b"},
		{Kind: "context", Direction: "outgoing", Source: "dang/peer-b", Target: "dagger/engine/peer-a"},
	}
	if !slices.Equal(peerB["dagger/engine/peer-a"].ScopeLinks, wantPeerBLinks) {
		t.Errorf("peerB -> peerA scopeLinks = %+v, want %+v", peerB["dagger/engine/peer-a"].ScopeLinks, wantPeerBLinks)
	}

	// 3. Asymmetric blockedBy: focusing dang/rescue shows dagger/engine/rescue via incoming blockedBy.
	dangRescue := byID("dang/rescue")
	if got := keys(dangRescue); !slices.Equal(got, []string{"dagger/engine/rescue", "dang/rescue"}) {
		t.Fatalf("dang/rescue = %v", got)
	}
	wantRescueLink := []ScopeLink{{Kind: "blockedBy", Direction: "incoming", Source: "dagger/engine/rescue", Target: "dang/rescue"}}
	if !slices.Equal(dangRescue["dagger/engine/rescue"].ScopeLinks, wantRescueLink) {
		t.Errorf("dang/rescue -> dagger/engine/rescue scopeLinks = %+v, want %+v", dangRescue["dagger/engine/rescue"].ScopeLinks, wantRescueLink)
	}

	// 4. Isolated leaf returns only itself with no scopeLinks.
	isolated := byID("fab/isolated")
	if got := keys(isolated); !slices.Equal(got, []string{"fab/isolated"}) {
		t.Fatalf("fab/isolated = %v", got)
	}
	if len(isolated["fab/isolated"].ScopeLinks) != 0 {
		t.Errorf("fab/isolated scopeLinks = %+v", isolated["fab/isolated"].ScopeLinks)
	}
}

type fakeResolverGitHub struct {
	fakeGitHub
	details map[string]PullDetails
}

func (f *fakeResolverGitHub) PullDetails(_ context.Context, repo string, number int) (PullDetails, error) {
	key := fmt.Sprintf("%s#%d", repoName(repo), number)
	d, ok := f.details[key]
	if !ok {
		return PullDetails{}, fmt.Errorf("not found: %s", key)
	}
	return d, nil
}

func TestExistingPRPinsLiveForkHead(t *testing.T) {
	// The PR resource still says old; only the exact ref in the fork is live.
	gh := GitHub{Command: []string{"sh", "-c", `
		case "$*" in
		  'pr view 7 --repo upstream/project --json '*)
		    echo '{"number":7,"baseRefName":"main","headRefName":"fix/topic","headRefOid":"old","headRepository":{"nameWithOwner":"fork/project"},"state":"OPEN","isDraft":true}' ;;
		  'api repos/fork/project/git/ref/heads/fix/topic --jq .object.sha') echo live ;;
		  *) echo "unexpected: $*" >&2; exit 1 ;;
		esac`, "gh"}}
	for _, stages := range [][]string{nil, {"build"}, {"gate"}} {
		w := Workstream{PRs: []string{"upstream/project#7"}, Adopt: stages == nil, Stages: stages}
		r := Runner{Forges: []Forge{gh}}
		if err := r.resolveSeedPRs(t.Context(), &w); err != nil {
			t.Fatal(err)
		}
		p := w.seedPulls[0]
		baseline := "live"
		if slices.Equal(stages, []string{"gate"}) {
			baseline = "" // nothing narrows the review to what a build changes
		}
		if p.Head != "live" || p.PinnedHead != "live" || p.LastSyncedHead != "live" || p.LastReviewedHead != baseline {
			t.Fatalf("stages=%v: wrong assignment baseline: %+v", stages, p)
		}
	}
	gh.Command[2] = strings.Replace(gh.Command[2], "echo live", "echo missing >&2; exit 1", 1)
	if _, err := gh.PullDetails(t.Context(), "upstream/project", 7); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing ref fell back to cached head or lost stderr: %v", err)
	}
}

func TestCreateWorkstreamFromExistingPRs(t *testing.T) {
	srv, r := apiServer(t)
	gh := &fakeResolverGitHub{
		details: map[string]PullDetails{
			"dagger/dagger#15509": {
				Repo: "dagger/dagger", HeadRepo: "vito/dagger", Number: 15509,
				URL: "https://github.com/dagger/dagger/pull/15509", Branch: "fix-inline-module-receiver",
				Base: "main", Head: "1111111111111111111111111111111111111111", State: "OPEN", Draft: false, Title: "Fix inline module receiver",
			},
			"dagger/dagger#15510": {
				Repo: "dagger/dagger", HeadRepo: "vito/dagger", Number: 15510,
				URL: "https://github.com/dagger/dagger/pull/15510", Branch: "fix-inline-module-tests",
				Base: "fix-inline-module-receiver", Head: "2222222222222222222222222222222222222222", State: "OPEN", Draft: true, Title: "Add receiver tests",
			},
			"dagger/dagger#15511": {
				Repo: "dagger/dagger", HeadRepo: "vito/dagger", Number: 15511,
				URL: "https://github.com/dagger/dagger/pull/15511", Branch: "independent-fix",
				Base: "main", Head: "7777777777777777777777777777777777777777", State: "OPEN", Draft: true, Title: "Independent fix off main",
			},
			"dagger/dagger#15512": {
				Repo: "dagger/dagger", HeadRepo: "vito/dagger", Number: 15512,
				URL: "https://github.com/dagger/dagger/pull/15512", Branch: "fix-inline-module-docs",
				Base: "fix-inline-module-receiver", Head: "8888888888888888888888888888888888888888", State: "OPEN", Draft: true, Title: "Branching docs PR",
			},
			"dagger/dagger#15513": {
				Repo: "dagger/dagger", HeadRepo: "other/dagger", Number: 15513,
				URL: "https://github.com/dagger/dagger/pull/15513", Branch: "fix-inline-module-receiver",
				Base: "main", Head: "9999999999999999999999999999999999999999", State: "OPEN", Draft: true, Title: "Same branch name from another fork",
			},
			"dagger/dagger#99": {
				Repo: "dagger/dagger", HeadRepo: "dagger/dagger", Number: 99,
				Branch: "closed-branch", Base: "main", Head: "3333333333333333333333333333333333333333", State: "MERGED",
			},
			"vito/fab#42": {
				Repo: "vito/fab", HeadRepo: "vito/fab", Number: 42,
				Branch: "other-repo", Base: "main", Head: "4444444444444444444444444444444444444444", State: "OPEN",
			},
			"dagger/dagger#201": {
				Repo: "dagger/dagger", HeadRepo: "dagger/dagger", Number: 201,
				Branch: "cyc-a", Base: "cyc-b", Head: "5555555555555555555555555555555555555555", State: "OPEN",
			},
			"dagger/dagger#202": {
				Repo: "dagger/dagger", HeadRepo: "dagger/dagger", Number: 202,
				Branch: "cyc-b", Base: "cyc-a", Head: "6666666666666666666666666666666666666666", State: "OPEN",
			},
		},
	}
	r.Forges = []Forge{gh}

	// 1. Cross-fork PR stack passed in reverse order with repo & base omitted:
	// infers repo="dagger/dagger", base="main", orders bottom-up, external+preserve by default.
	var created struct{ Workstream Workstream }
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path":  "dagger/receiver-fix",
		"title": "Fix receiver tests",
		"brief": "Add missing test coverage.",
		"prs":   []string{"dagger/dagger#15510", "https://github.com/dagger/dagger/pull/15509"},
	}, 201, &created)
	if created.Workstream.Repo != "dagger/dagger" || created.Workstream.Base != "main" {
		t.Fatalf("inferred repo/base = %q/%q, want dagger/dagger/main", created.Workstream.Repo, created.Workstream.Base)
	}
	_, rawState, err := r.Store.Workstream(t.Context(), "dagger/receiver-fix")
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		PRs []trackedPull `json:"prs"`
	}
	if err := json.Unmarshal(rawState, &st); err != nil {
		t.Fatal(err)
	}
	if len(st.PRs) != 2 || *st.PRs[0].Number != 15509 || *st.PRs[1].Number != 15510 {
		t.Fatalf("expected topological order [#15509, #15510], got %+v", st.PRs)
	}
	p0 := st.PRs[0]
	if p0.HeadRepo != "vito/dagger" || p0.Ownership != "external" || p0.DescriptionPolicy != "preserve" ||
		p0.CreatedBranch == nil || *p0.CreatedBranch || p0.PinnedHead != "1111111111111111111111111111111111111111" {
		t.Fatalf("unexpected seeded PR #15509: %+v", p0)
	}

	// 2. adopt=true seeds ownership="owned" while keeping descriptionPolicy="preserve" and createdBranch=false.
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path":  "dagger/receiver-adopt",
		"title": "Adopt receiver PR",
		"prs":   []string{"https://github.com/dagger/dagger/pull/15509"},
		"adopt": true,
	}, 201, &created)
	_, rawAdopted, _ := r.Store.Workstream(t.Context(), "dagger/receiver-adopt")
	var stAdopted struct {
		PRs []trackedPull `json:"prs"`
	}
	json.Unmarshal(rawAdopted, &stAdopted)
	if len(stAdopted.PRs) != 1 || stAdopted.PRs[0].Ownership != "owned" || stAdopted.PRs[0].DescriptionPolicy != "preserve" || *stAdopted.PRs[0].CreatedBranch {
		t.Fatalf("unexpected adopted PR: %+v", stAdopted.PRs)
	}

	// 3. Rejections: closed/merged PR, cross-base-repo PRs, mismatched repo, cycle, duplicate,
	// parallel multi-root PRs, branching fan-out, and duplicate branch names across forks.
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path": "dagger/closed", "title": "Merged", "prs": []string{"dagger/dagger#99"},
	}, 400, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path": "dagger/multi", "title": "Multi-repo", "prs": []string{"dagger/dagger#15509", "vito/fab#42"},
	}, 400, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path": "dagger/mismatch", "title": "Mismatch", "repo": "vito/fab", "prs": []string{"dagger/dagger#15509"},
	}, 400, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path": "dagger/cycle", "title": "Cycle", "prs": []string{"dagger/dagger#201", "dagger/dagger#202"},
	}, 400, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path": "dagger/dup", "title": "Dup", "prs": []string{"dagger/dagger#15509", "https://github.com/dagger/dagger/pull/15509"},
	}, 400, nil)
	var parallelErr struct{ Error string }
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path": "dagger/parallel", "title": "Parallel", "prs": []string{"dagger/dagger#15509", "dagger/dagger#15511"},
	}, 400, &parallelErr)
	if !strings.Contains(parallelErr.Error, "independent roots") || !strings.Contains(parallelErr.Error, "one PR or one linear stack") {
		t.Fatalf("expected parallel multi-root error, got %q", parallelErr.Error)
	}
	var branchErr struct{ Error string }
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path": "dagger/branching", "title": "Branching", "prs": []string{"dagger/dagger#15509", "dagger/dagger#15510", "dagger/dagger#15512"},
	}, 400, &branchErr)
	if !strings.Contains(branchErr.Error, "branch off") || !strings.Contains(branchErr.Error, "one PR or one linear stack") {
		t.Fatalf("expected branching fan-out error, got %q", branchErr.Error)
	}
	var sameBranchErr struct{ Error string }
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path": "dagger/same-branch", "title": "Same branch", "prs": []string{"dagger/dagger#15509", "dagger/dagger#15513"},
	}, 400, &sameBranchErr)
	if !strings.Contains(sameBranchErr.Error, "share branch") {
		t.Fatalf("expected shared branch error, got %q", sameBranchErr.Error)
	}

	// 4. POST /v1/workstreams/{ws}/adopt queues an adopt event cleanly.
	var adoptedEv struct{ Event Event }
	call(t, srv, "POST", wsURL("dagger/receiver-fix")+"/adopt", map[string]any{"pr": "#15509"}, 202, &adoptedEv)
	if adoptedEv.Event.Kind != "adopt" {
		t.Fatalf("expected adopt event, got %+v", adoptedEv.Event)
	}
}

func TestGateOnlyWorkstream(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{Reporter: true})
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(r.Store, r))
	t.Cleanup(srv.Close)
	gh := &fakeResolverGitHub{
		details: map[string]PullDetails{
			"dagger/dagger#15509": {
				Repo: "dagger/dagger", HeadRepo: "vito/dagger", Number: 15509,
				URL: "https://github.com/dagger/dagger/pull/15509", Branch: "fix-inline-module-receiver",
				Base: "main", Head: "1111111111111111111111111111111111111111", State: "OPEN", Draft: false, Title: "Fix inline module receiver",
			},
			"dagger/dagger#15510": {
				Repo: "dagger/dagger", HeadRepo: "vito/dagger", Number: 15510,
				URL: "https://github.com/dagger/dagger/pull/15510", Branch: "fix-inline-module-tests",
				Base: "fix-inline-module-receiver", Head: "2222222222222222222222222222222222222222", State: "OPEN", Draft: true, Title: "Add receiver tests",
			},
		},
	}
	r.Forges = []Forge{gh}

	// 1. Without a build there must be something to review.
	var missingErr struct{ Error string }
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path":   "dagger/no-prs",
		"title":  "Review without PRs",
		"repo":   "dagger/dagger",
		"stages": []string{"gate"},
	}, 400, &missingErr)
	if !strings.Contains(missingErr.Error, "existing pull request") {
		t.Fatalf("expected a missing PR error, got %q", missingErr.Error)
	}

	// 2. Gate only with a 2-PR stack enters gate directly without spawning a
	// builder, produces report.html, and finishes in done with zero GitHub writes.
	var created struct{ Workstream Workstream }
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path":   "dagger/review-stack",
		"title":  "Review receiver PR stack",
		"brief":  "Check correctness and edge cases.",
		"prs":    []string{"dagger/dagger#15510", "https://github.com/dagger/dagger/pull/15509"},
		"stages": []string{"gate"},
	}, 201, &created)
	if created.Workstream.Repo != "dagger/dagger" || created.Workstream.Base != "main" {
		t.Fatalf("inferred repo/base = %q/%q, want dagger/dagger/main", created.Workstream.Repo, created.Workstream.Base)
	}

	eventually(t, "a Gate-only workstream finishes in done with a report", func() bool {
		w, _, err := r.Store.Workstream(t.Context(), "dagger/review-stack")
		if err != nil || w.Phase != "done" {
			return false
		}
		reps, err := r.Store.Reports(t.Context(), "dagger/review-stack")
		return err == nil && len(reps) == 1 && reps[0].Name == "report.html"
	})

	// Verify no builder was spawned and the TASK is DONE with both PR URLs.
	agents, err := r.Store.Agents(t.Context(), "dagger/review-stack")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range agents {
		if a.Role == "builder" {
			t.Fatalf("Gate only unexpectedly spawned a builder: %+v", a)
		}
	}
	_, rawState, err := r.Store.Workstream(t.Context(), "dagger/review-stack")
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Workstream struct{ Stages []string }
		PRs        []trackedPull `json:"prs"`
	}
	if err := json.Unmarshal(rawState, &st); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Workstream.Stages, []string{"gate"}) {
		t.Fatalf("stages before the steer: %v", st.Workstream.Stages)
	}
	if len(st.PRs) != 2 || st.PRs[0].LastReviewedHead != "" {
		t.Fatalf("unexpected seeded PRs: %+v", st.PRs)
	}
	task, _, err := r.Store.Note(t.Context(), "dagger/review-stack")
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "DONE" || len(task.Evidence) != 2 {
		t.Fatalf("expected DONE task with 2 PR URLs, got status=%s evidence=%v", task.Status, task.Evidence)
	}

	// 3. A later steer turns Build on, spawns a builder and reopens the
	// TASK, but leaves Deliver off.
	call(t, srv, "POST", wsURL("dagger/review-stack")+"/steer", map[string]any{
		"text": "Implement fixes for the review findings.",
	}, 202, nil)
	eventually(t, "the steer starts a builder", func() bool {
		as, err := r.Store.Agents(t.Context(), "dagger/review-stack")
		if err != nil {
			return false
		}
		for _, a := range as {
			if a.Role == "builder" {
				return true
			}
		}
		return false
	})
	_, afterRaw, err := r.Store.Workstream(t.Context(), "dagger/review-stack")
	if err != nil {
		t.Fatal(err)
	}
	var afterSt struct {
		Workstream struct{ Stages []string }
	}
	if err := json.Unmarshal(afterRaw, &afterSt); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(afterSt.Workstream.Stages, []string{"build", "gate"}) {
		t.Fatalf("stages after the steer: %v", afterSt.Workstream.Stages)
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
