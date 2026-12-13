package fab

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func noteURL(id string) string { return "/v1/notes/" + url.PathEscape(id) }

func TestNotesAPI(t *testing.T) {
	srv, r := apiServer(t)
	ctx := t.Context()

	// A workstream with a live builder, for the answer relay.
	var created struct{ Workstream Workstream }
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"title": "Agent dir", "repo": "vito/dagger"}, 201, &created)
	ws := created.Workstream.ID
	eventually(t, "a builder", func() bool { a, _ := r.Store.Agents(ctx, ws); return len(a) > 0 })

	// Rules: DONE needs evidence; options are for questions.
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "x/done", "kind": "DECISION", "text": "t", "status": "DONE"}, 400, nil)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "x/opts", "kind": "TASK", "text": "t", "options": []string{"a"}}, 400, nil)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "x/kind", "kind": "NOTE", "text": "t"}, 400, nil)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "x/rec", "kind": "QUESTION", "text": "t", "options": []string{"a"}, "recommended": "b"}, 400, nil)

	var put struct {
		Note    Note
		Receipt string
	}
	q := map[string]any{
		"id": ws + "/parked", "kind": "QUESTION", "text": "Should parked agents appear in the directory?",
		"options": []string{"Yes, as PARKED", "Live agents only"}, "recommended": "Yes, as PARKED",
		"labels": []string{"ws:" + ws, "branch:fab/" + ws + "/1-x"},
	}
	call(t, srv, "POST", "/v1/notes", q, 201, &put)
	if !put.Note.Design || put.Note.By != "AGENT" || put.Note.Status != "OPEN" || put.Note.Rev != 1 {
		t.Errorf("an unflagged question by default: %+v", put.Note)
	}
	if !strings.Contains(put.Receipt, "QUESTION OPEN, the owner's to answer") {
		t.Errorf("receipt %q", put.Receipt)
	}
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": ws + "/engine-only", "kind": "DECISION", "by": "USER", "text": "Engine only; Cloud is its own thing", "labels": []string{"ws:" + ws}}, 201, nil)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": ws + "/key-by-handle", "kind": "DECISION", "by": "USER", "status": "DONE", "evidence": []string{"a81f0c2"}, "text": "Entries are keyed by handle", "labels": []string{"ws:" + ws}}, 201, nil)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": ws + "/expiry", "kind": "DECISION", "text": "An entry disappears when its archive expires", "labels": []string{"ws:" + ws}}, 201, nil)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "other/thing", "kind": "TASK", "text": "unrelated"}, 201, nil)

	var open struct{ Notes []Note }
	call(t, srv, "GET", "/v1/notes?open=1", nil, 200, &open)
	if len(open.Notes) != 1 || open.Notes[0].ID != ws+"/parked" {
		t.Fatalf("open questions %+v", open.Notes)
	}
	var labeled struct{ Notes []Note }
	call(t, srv, "GET", "/v1/notes?label=ws:"+ws, nil, 200, &labeled)
	// ws:<id> is the workstream's scope: its TASK note and the four in it.
	if len(labeled.Notes) != 5 || labeled.Notes[0].ID != ws || labeled.Notes[0].Kind != "TASK" {
		t.Errorf("%d notes in ws:%s, want its TASK and 4: %+v", len(labeled.Notes), ws, labeled.Notes)
	}

	// The brief, in order.
	resp, err := http.Get(srv.URL + "/v1/brief?label=ws:" + ws)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	brief := string(raw)
	order := []string{"BRIEF · " + ws, "NEEDS YOUR ANSWER", "? parked", "A Yes, as PARKED · B Live agents only · rec A",
		"OWNER DECISIONS", "○ engine-only", "○ key-by-handle", "a81f0c2", "AGENT'S READING", "~ expiry", "HANDLES"}
	at := 0
	for _, want := range order {
		i := strings.Index(brief[at:], want)
		if i < 0 {
			t.Fatalf("brief lacks %q after offset %d:\n%s", want, at, brief)
		}
		at += i
	}
	if strings.Contains(brief, "unrelated") {
		t.Errorf("brief for ws:%s includes another scope:\n%s", ws, brief)
	}

	call(t, srv, "POST", noteURL("nope/nothing")+"/answer", map[string]string{"answer": "x"}, 404, nil)
	// Only the owner's answer closes an open question.
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": ws + "/parked", "kind": "DECISION", "by": "USER", "text": "yes", "labels": []string{"ws:" + ws}}, 400, nil)

	// A notes module from before scopes, in a session held since, names
	// notes by topic with a ws: label: they land in the workstream's scope.
	var legacy struct{ Note Note }
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "directory/keyed", "kind": "DECISION", "text": "Keyed by handle", "labels": []string{"ws:" + ws}}, 201, &legacy)
	if legacy.Note.ID != ws+"/directory/keyed" {
		t.Errorf("a legacy note went to %s", legacy.Note.ID)
	}
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "directory/keyed", "kind": "DECISION", "status": "DROPPED", "text": "Keyed by handle", "labels": []string{"ws:" + ws}}, 201, &legacy)
	if legacy.Note.ID != ws+"/directory/keyed" || legacy.Note.Rev != 2 {
		t.Errorf("its revision went to %s (rev %d)", legacy.Note.ID, legacy.Note.Rev)
	}

	// A revision keeps the labels before it: marking a note DONE without
	// its pr: label leaves it in that scope.
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": ws + "/expiry", "kind": "DECISION", "text": "An entry disappears when its archive expires", "labels": []string{"pr:dagger#1"}}, 201, nil)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": ws + "/expiry", "kind": "DECISION", "status": "DONE", "evidence": []string{"b22e1f0"}, "text": "An entry disappears when its archive expires", "labels": []string{" ", "branch:fab/" + ws + "/1-x"}}, 201, &put)
	if want := []string{"ws:" + ws, "pr:dagger#1", "branch:fab/" + ws + "/1-x"}; !slices.Equal(put.Note.Labels, want) || put.Note.Rev != 3 {
		t.Errorf("revision 3 labels %v, want %v", put.Note.Labels, want)
	}
	call(t, srv, "GET", "/v1/notes?label=pr:dagger%231", nil, 200, &labeled)
	if len(labeled.Notes) != 1 || labeled.Notes[0].Status != "DONE" {
		t.Errorf("pr: scope after the DONE revision: %+v", labeled.Notes)
	}

	// Answer: a DECISION by USER under the same id, steered into the
	// workstream so the factory delivers it.
	var ans struct {
		Note      Note
		Steered   []string
		Unblocked []string
		Ready     []string
		SentTo    []string
	}
	call(t, srv, "POST", noteURL(ws+"/parked")+"/answer", map[string]string{"answer": "Yes, as PARKED"}, 200, &ans)
	if ans.Note.Kind != "DECISION" || ans.Note.By != "USER" || ans.Note.Status != "OPEN" || ans.Note.Rev != 2 || ans.Note.Text != "Yes, as PARKED" {
		t.Errorf("answer %+v", ans.Note)
	}
	if !slices.Equal(ans.Steered, []string{ws}) || len(ans.SentTo) != 0 {
		t.Errorf("steered %q, sent to %v; want a steer into %s", ans.Steered, ans.SentTo, ws)
	}
	var detail wsDetail
	eventually(t, "the steer stepped", func() bool {
		call(t, srv, "GET", "/v1/workstreams/"+ws, nil, 200, &detail)
		for _, e := range detail.Log {
			if e.Type == "note" && strings.Contains(string(e.Data), "The owner answered note "+ws+"/parked") {
				return true
			}
		}
		return false
	})
	call(t, srv, "POST", noteURL(ws+"/parked")+"/answer", map[string]string{"answer": "again"}, 409, nil)

	// A note outside any workstream goes straight to the agent it names.
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "solo", "kind": "TASK", "text": "Solo work", "labels": []string{"pr:solo#1"}}, 201, nil)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "solo/q", "kind": "QUESTION", "text": "ok?", "agent": "H-solo"}, 201, nil)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "solo/q", "kind": "QUESTION", "text": "still ok?", "keepAgent": true}, 201, nil)
	call(t, srv, "POST", noteURL("solo/q")+"/answer", map[string]string{"answer": "yes"}, 200, &ans)
	if len(ans.Steered) != 0 || len(ans.SentTo) != 1 || ans.SentTo[0] != "H-solo" {
		t.Errorf("solo answer went to %q %v", ans.Steered, ans.SentTo)
	}

	// Without keepAgent the API still allows replacing and clearing it.
	for _, handle := range []string{"H-first", "H-next", ""} {
		var edit struct{ Note Note }
		call(t, srv, "POST", "/v1/notes", map[string]any{"id": "solo/edit", "kind": "QUESTION", "text": "edit?", "agent": handle}, 201, &edit)
		if edit.Note.Agent != handle {
			t.Fatalf("revision has agent %q, want %q", edit.Note.Agent, handle)
		}
	}
	var cleared struct{ SentTo []string }
	call(t, srv, "POST", noteURL("solo/edit")+"/answer", map[string]string{"answer": "yes"}, 200, &cleared)
	if len(cleared.SentTo) > 0 {
		t.Fatalf("answer after clearing sent to %v", cleared.SentTo)
	}

	// An answer goes to everything blocked on it: the workstream it is
	// in, and a workstream elsewhere whose TASK is blockedBy it, each as
	// a steer; a plain TASK just unblocks.
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": ws + "/shared", "kind": "QUESTION", "text": "Share the cache?", "blocking": true}, 201, nil)
	call(t, srv, "POST", "/v1/workstreams", map[string]any{"title": "Consumer", "path": "dep/consumer", "blockedBy": []string{ws + "/shared"}}, 201, nil)
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "dep/plain", "kind": "TASK", "text": "Plain work\n\nIn the plain repo.", "blockedBy": []string{ws + "/shared"}, "labels": []string{"repo:vito/plain"}}, 201, nil)
	// Another plain TASK it holds up, which waits on more than the answer.
	call(t, srv, "POST", "/v1/notes", map[string]any{"id": "dep/both", "kind": "TASK", "text": "Both", "blockedBy": []string{ws + "/shared", "other/thing"}}, 201, nil)
	var needs struct{ Needs []Need }
	call(t, srv, "GET", "/v1/needs", nil, 200, &needs)
	if len(needs.Needs) == 0 || needs.Needs[0].ID != ws+"/shared" || !slices.Equal(needs.Needs[0].Blocks, []string{ws, "dep/both", "dep/consumer", "dep/plain"}) {
		t.Errorf("needs, by leverage: %+v", needs.Needs)
	}
	var ready struct{ Ready []ReadyTask }
	readyIDs := func(path string) []string {
		call(t, srv, "GET", path, nil, 200, &ready)
		ids := []string{}
		for _, r := range ready.Ready {
			ids = append(ids, r.ID)
		}
		return ids
	}
	// other/thing is ready (and holds up dep/both); the workstreams' TASKs
	// never are.
	if got := readyIDs("/v1/ready"); !slices.Equal(got, []string{"other/thing"}) {
		t.Errorf("ready before the answer: %v", got)
	}
	seq, _ := r.Store.LastFeedSeq(ctx)
	// An option with a written note after it (as a card sends a clicked
	// option and what was typed) is routed whole.
	call(t, srv, "POST", noteURL(ws+"/shared")+"/answer", map[string]string{"answer": "yes\n\nonly the build cache"}, 200, &ans)
	if !slices.Equal(ans.Steered, []string{ws, "dep/consumer"}) || !slices.Equal(ans.Unblocked, []string{"dep/both", "dep/plain"}) {
		t.Errorf("routed to %v, unblocked %v", ans.Steered, ans.Unblocked)
	}
	if ans.Note.Text != "yes\n\nonly the build cache" {
		t.Errorf("the decision says %q", ans.Note.Text)
	}
	if !slices.Equal(ans.Ready, []string{"dep/plain"}) {
		t.Errorf("ready to start after the answer: %v (dep/both still waits on other/thing)", ans.Ready)
	}
	if got := readyIDs("/v1/ready"); !slices.Equal(got, []string{"other/thing", "dep/plain"}) {
		t.Errorf("ready after the answer: %v", got)
	}
	if p := ready.Ready[1]; p.Title != "Plain work" || p.Brief != "In the plain repo." || !slices.Equal(p.Repos, []string{"vito/plain"}) || len(p.Unblocks) != 0 {
		t.Errorf("dep/plain, ready: %+v", p)
	}
	if o := ready.Ready[0]; !slices.Equal(o.Unblocks, []string{"dep/both"}) || o.Leverage != WeightTask {
		t.Errorf("other/thing, ready: %+v", o)
	}
	if got := readyIDs("/v1/ready?scope=dep"); !slices.Equal(got, []string{"other/thing", "dep/plain"}) {
		t.Errorf("ready in dep (its own, and other/thing, which dep/both waits on): %v", got)
	}
	if got := readyIDs("/v1/ready?scope=" + url.QueryEscape(ws)); len(got) != 0 {
		t.Errorf("ready in %s: %v", ws, got)
	}
	feed, _ := r.Store.Feed(ctx, "", seq, 100)
	announced := []string{}
	for _, e := range feed {
		if e.Type == "note.ready" {
			announced = append(announced, string(e.Data))
		}
	}
	if len(announced) != 1 || !strings.Contains(announced[0], `"id":"dep/plain"`) || !strings.Contains(announced[0], `"by":"`+ws+`/shared"`) {
		t.Errorf("note.ready entries: %v", announced)
	}
	eventually(t, "the consumer's steer stepped", func() bool {
		call(t, srv, "GET", "/v1/workstreams/dep%2Fconsumer", nil, 200, &detail)
		for _, e := range detail.Log {
			if e.Type == "note" && strings.Contains(string(e.Data), "which this workstream (dep/consumer) waits on") && strings.Contains(string(e.Data), "only the build cache") {
				return true
			}
		}
		return false
	})

	// A non-ws scope lists no unrelated sessions or handles.
	resp, err = http.Get(srv.URL + "/v1/brief?label=branch:none")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(raw), "RECENT SESSIONS") || strings.Contains(string(raw), "HANDLES") {
		t.Errorf("branch: brief lists sessions or handles:\n%s", raw)
	}

	var got struct {
		Note    Note
		History []Note
	}
	call(t, srv, "GET", noteURL(ws+"/parked"), nil, 200, &got)
	if len(got.History) != 2 || got.History[0].Kind != "QUESTION" || got.History[1].Kind != "DECISION" {
		t.Errorf("history %+v", got.History)
	}
	call(t, srv, "GET", "/v1/notes?open=1", nil, 200, &open)
	if len(open.Notes) != 0 {
		t.Errorf("still open: %+v", open.Notes)
	}
}

func TestQuestionOwnership(t *testing.T) {
	srv, r := apiServer(t)
	ctx := t.Context()
	putNotes(t, r,
		NoteInput{ID: "atlas/rule", Kind: "DECISION", Text: "UTC"},
		NoteInput{ID: "shared", Kind: "TASK", Text: "Unrelated dependency"},
		NoteInput{ID: "orders/api", Kind: "TASK", Text: "List orders"})
	// Neither a namespace, a decision nor an explicit dependency is an owner.
	// Include attempts to change an existing note into a root question.
	before, _ := r.Store.LastFeedSeq(ctx)
	for _, id := range []string{"q", "atlas/q", "atlas/rule/q", "orders/apis/q", "atlas/rule", "orders/api"} {
		for _, blocking := range []bool{false, true} {
			var refusal struct{ Error string }
			call(t, srv, "POST", "/v1/notes", NoteInput{ID: id, Kind: "QUESTION", Text: "What?", Blocking: &blocking, BlockedBy: []string{"shared"}}, 400, &refusal)
			if !strings.Contains(refusal.Error, "create the TASK first") || !strings.Contains(refusal.Error, "beneath an existing TASK") {
				t.Errorf("%s (blocking=%v): %s", id, blocking, refusal.Error)
			}
		}
	}
	if after, _ := r.Store.LastFeedSeq(ctx); after != before {
		t.Fatal("rejected questions wrote feed events")
	}
	yes := true
	const id = "atlas/export/ui/format"
	putNotes(t, r,
		NoteInput{ID: "atlas", Kind: "TASK", Text: "Atlas"},
		NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Export orders"},
		NoteInput{ID: id, Kind: "QUESTION", Text: "Which format?", Blocking: &yes, BlockedBy: []string{"orders/api"}},
		NoteInput{ID: "atlas/export/ui/hint", Kind: "QUESTION", Text: "Hint?"})
	x, err := r.Store.NoteIndex(ctx)
	if err != nil || !slices.Equal(x.Blockers("atlas/export"), []string{id}) || x.Blocked("atlas") || !x.Blocked(id) {
		t.Fatalf("nearest TASK and cross-scope dependency: %v, %+v", err, x)
	}
	if _, err := r.Store.PutNote(ctx, NoteInput{ID: "atlas/export", Kind: "DECISION", Text: "CSV"}); err == nil {
		t.Fatal("changing kind silently handed questions to atlas")
	}
}

func TestHistoricalOrphan(t *testing.T) {
	srv, r := apiServer(t)
	ctx := t.Context()
	const id = "legacy/format"
	putNotes(t, r,
		NoteInput{ID: "legacy", Kind: "TASK", Text: "Old export"},
		NoteInput{ID: id, Kind: "QUESTION", Text: "CSV?", Labels: []string{"repo:example/old"}},
		NoteInput{ID: "docs/export", Kind: "TASK", Text: "Document it", BlockedBy: []string{id}})
	// Simulate an old ledger predating the ownership check.
	if _, err := r.Store.db.ExecContext(ctx, `DELETE FROM notes WHERE id = 'legacy'`); err != nil {
		t.Fatal(err)
	}
	var detail struct {
		Note    Note
		History []Note
	}
	call(t, srv, "GET", noteURL(id), nil, 200, &detail)
	if !detail.Note.NeedsAnswer() {
		t.Fatal("legacy question disappeared")
	}
	var answer struct{ Ready []string }
	call(t, srv, "POST", noteURL(id)+"/answer", map[string]string{"answer": "CSV"}, 200, &answer)
	call(t, srv, "GET", noteURL(id), nil, 200, &detail)
	if !slices.Equal(answer.Ready, []string{"docs/export"}) || len(detail.History) != 2 || detail.History[0].Kind != "QUESTION" ||
		detail.Note.Kind != "DECISION" || !slices.Equal(detail.Note.Labels, []string{"repo:example/old"}) {
		t.Fatalf("answer: %+v; detail: %+v", answer, detail)
	}
	call(t, srv, "POST", "/v1/notes", NoteInput{ID: id, Kind: "QUESTION", Text: "Again?"}, 400, nil)
}

func TestBriefBudget(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	put := func(in NoteInput) {
		t.Helper()
		if _, err := s.PutNote(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	// Text alone fits; including every citation would crowd out the answer.
	prefix := strings.Repeat("x", 159)
	for i := range 25 {
		put(NoteInput{ID: fmt.Sprintf("atlas/rule-%d", i), Kind: "DECISION", By: "USER", Status: "DONE",
			Text: strings.Repeat("a", 130), Evidence: []string{prefix + "é"}})
	}
	const id = "orders/api/format"
	put(NoteInput{ID: "orders/api", Kind: "TASK", Text: "List orders"})
	put(NoteInput{ID: id, Kind: "QUESTION", Text: "Which format?"})
	put(NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Export orders", BlockedBy: []string{id}})
	if _, _, err := s.AnswerNote(ctx, id, "CSV"); err != nil {
		t.Fatal(err)
	}
	for _, decisions := range []bool{false, true} {
		b, err := s.Brief(ctx, BriefQuery{Scope: "atlas/export", Decisions: decisions})
		if err != nil || len(b) > maxBriefChars || !strings.Contains(b, "/orders/api/format  CSV · you") ||
			!utf8.ValidString(b) || !strings.Contains(b, prefix+"…") || strings.Count(b, "! /atlas/rule-") != 25 {
			t.Fatalf("decisions=%t, %v: %s", decisions, err, b)
		}
	}
}

func TestBriefClosedQuestion(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	yes := true
	const id = "orders/api/format"
	for _, in := range []NoteInput{
		{ID: "orders/api", Kind: "TASK", Text: "List orders"},
		{ID: id, Kind: "QUESTION", Text: "Which format?", Blocking: &yes},
		{ID: "atlas/export", Kind: "TASK", Text: "Export orders", BlockedBy: []string{id}},
		{ID: id, Kind: "QUESTION", Text: "Which format?", Status: "DONE", Evidence: []string{"check:csv"}},
	} {
		if _, err := s.PutNote(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	for _, scope := range []string{"orders/api", "atlas/export"} {
		b, err := s.Brief(ctx, BriefQuery{Scope: scope})
		if err != nil || !strings.Contains(b, "CLOSED QUESTIONS") || !strings.Contains(b, "Which format? · check:csv") || strings.Contains(b, "BLOCKED") {
			t.Errorf("%s: %v\n%s", scope, err, b)
		}
		if b, err := s.Brief(ctx, BriefQuery{Scope: scope, Decisions: true}); err != nil || b != "" {
			t.Errorf("not a decision: %v\n%s", err, b)
		}
	}
}

func TestDecisionHistoryIsKnowledge(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	put := func(in NoteInput) {
		t.Helper()
		if _, err := s.PutNote(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	const id = "atlas/export/format"
	yes := true
	put(NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Export orders"})
	put(NoteInput{ID: id, Kind: "QUESTION", Text: "Which format?", Blocking: &yes, Labels: []string{"repo:sample/atlas"}})
	put(NoteInput{ID: "docs/help", Kind: "TASK", Text: "Document export", BlockedBy: []string{id}})
	x, err := s.NoteIndex(ctx)
	if err != nil || !x.Blocked("atlas/export") || !x.Blocked("docs/help") {
		t.Fatalf("missing blockers: %v, %v", x, err)
	}
	if _, _, err := s.AnswerNote(ctx, id, "CSV"); err != nil {
		t.Fatal(err)
	}
	// An old writer later attached evidence by marking the answer DONE.
	put(NoteInput{ID: id, Kind: "DECISION", By: "USER", Text: "CSV", Status: "DONE", Evidence: []string{"abc123"}})
	put(NoteInput{ID: "atlas/locale", Kind: "DECISION", By: "USER", Text: "UTC", Evidence: []string{"check:utc"}})
	put(NoteInput{ID: "atlas/import", Kind: "TASK", Text: "Import", Status: "DONE", Evidence: []string{"pr:42"}})
	x, err = s.NoteIndex(ctx)
	if err != nil || !x.Ready("atlas/export") || !x.Ready("docs/help") || len(x.ReadyTasks("")) != 2 || len(x.WS) != 0 ||
		!slices.Equal(x.Notes["docs/help"].BlockedBy, []string{id}) {
		t.Fatalf("only tasks ready, no starts: %v, %v", x, err)
	}
	for _, scope := range []string{"atlas/export", "atlas/export/ui", "docs/help"} {
		b, err := s.Brief(ctx, BriefQuery{Scope: scope, Decisions: true})
		if err != nil || !strings.Contains(b, "CSV · you · abc123") || strings.Contains(b, "TASKS") ||
			strings.Contains(b, "UTC · you · check:utc") != (scope != "docs/help") {
			t.Errorf("%s: %v\n%s", scope, err, b)
		}
	}
	b, err := s.Brief(ctx, BriefQuery{Scope: "atlas"})
	if err != nil || !strings.Contains(b, "COMPLETED TASKS\n✓ import  Import · pr:42") || strings.Contains(b, "✓ export/format") {
		t.Errorf("task evidence: %v\n%s", err, b)
	}
	n, hist, err := s.Note(ctx, id)
	if err != nil || len(hist) != 3 || !hist[0].Blocking || !hist[0].NeedsAnswer() || hist[1].Kind != "DECISION" || hist[1].By != "USER" ||
		n.Status != "DONE" || !slices.Equal(n.Labels, []string{"repo:sample/atlas"}) || !slices.Equal(hist[2].Evidence, []string{"abc123"}) {
		t.Fatalf("history: %+v, %v", hist, err)
	}
}

func TestNoteBranchLabels(t *testing.T) {
	st := openTestStore(t)
	ctx := t.Context()
	put := func(id, status string, labels ...string) (Note, error) {
		in := NoteInput{ID: id, Kind: "TASK", Text: "t", Status: status, Labels: labels}
		if status == "DONE" {
			in.Evidence = []string{"c0ffee"}
		}
		return st.PutNote(ctx, in)
	}
	brief := func(label string) string {
		b, err := st.Brief(ctx, BriefQuery{Label: label})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	// A revision on a later branch of the stack moves the note to it,
	// keeping its other labels.
	if _, err := put("w/a", "", "branch:fab/w/1-x", "pr:r#1"); err != nil {
		t.Fatal(err)
	}
	n, err := put("w/a", "DONE", "branch:fab/w/2-y")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"pr:r#1", "branch:fab/w/2-y"}; !slices.Equal(n.Labels, want) {
		t.Errorf("labels %v, want %v", n.Labels, want)
	}
	if b := brief("branch:fab/w/1-x"); strings.Contains(b, "✓ a") {
		t.Errorf("the branch the note left still lists it:\n%s", b)
	}
	if b := brief("branch:fab/w/2-y"); !strings.Contains(b, "✓ a") {
		t.Errorf("the branch the note moved to lacks it:\n%s", b)
	}

	// A revision naming no branch keeps the one it had.
	if n, err = put("w/a", "DONE", "pr:r#2"); err != nil || !slices.Equal(n.Labels, []string{"pr:r#1", "branch:fab/w/2-y", "pr:r#2"}) {
		t.Errorf("a revision without branch: %v %v", n.Labels, err)
	}

	// One post names one branch at most, and a branch: label must name one.
	if _, err := put("w/b", "", "branch:fab/w/2-y", "branch:fab/w/1-x"); err == nil || !strings.Contains(err.Error(), "two branches") {
		t.Errorf("two branches in one post: %v, want refused", err)
	}
	for _, l := range []string{"branch:", " branch: "} {
		if _, err := put("w/a", "", l); !errors.As(err, new(ErrInvalidNote)) {
			t.Errorf("label %q: %v, want refused", l, err)
		}
	}
}
