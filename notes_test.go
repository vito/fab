package fab

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func noteURL(id string) string { return "/v1/notes/" + url.PathEscape(id) }

func TestBuilderNoteWrites(t *testing.T) {
	for _, path := range []string{"/v1/notes", "/v1/notes/", "/v1/note-uploads/"} {
		t.Run(path, func(t *testing.T) {
			ctx := t.Context()
			s := openTestStore(t)
			h := Handler(s, &Runner{Store: s})
			const ws = "atlas/export"
			for _, id := range []string{ws, "other/work"} {
				if _, _, err := s.CreateWorkstream(ctx, Workstream{ID: id, Title: id}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.db.Exec(`INSERT INTO delivery_grants VALUES (?, 'B', 'builder', 'build'), (?, 'R', 'report', 'report')`, ws, ws); err != nil {
				t.Fatal(err)
			}
			post := func(token, id, kind, by string, want int, message string) {
				t.Helper()
				// A supplied scope must not override the grant, even via legacy ws: routing.
				body := fmt.Sprintf(`{"id":%q,"kind":%q,"by":%q,"text":"test","labels":["ws:other/work"]}`, id, kind, by)
				url, content := path, "application/json"
				if strings.HasSuffix(path, "/") {
					url += strings.ReplaceAll(id, "/", "-")
				}
				if path == "/v1/note-uploads/" {
					content = "application/octet-stream"
					body = `{"note":` + body + `,"files":[{"name":"test","size":1}]}` + "\nx"
				}
				req := httptest.NewRequest("POST", url, strings.NewReader(body))
				req.Header.Set("Content-Type", content)
				if token != "" {
					req.Header.Set("X-Fab-Writer", token)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if w.Code != want || !strings.Contains(w.Body.String(), message) {
					t.Errorf("%s: %s %s by %s: want %d %q, got %d %.120s", token, id, kind, by, want, message, w.Code, w.Body)
				}
			}
			for _, kind := range []string{"DECISION", "TASK", "QUESTION", "RESULT"} {
				post("build", ws+"/user-"+strings.ToLower(kind), kind, "USER", 400, "by: AGENT")
			}
			post("build", ws+"/lower", "task", "user", 400, "by: AGENT")
			for _, id := range []string{ws, "atlas", "atlas/plan", "atlas/export-v2/format", "other/work/format"} {
				post("build", id, "decision", "AGENT", 400, ws+"/")
			}
			post("build", "other/work", "TASK", "AGENT", 400, "workstream's TASK")
			post("build", ws+"/ui/format", "DECISION", "AGENT", 201, ws+"/ui/format")
			post("build", "another/fix", "TASK", "AGENT", 201, "another/fix")
			post("build", ws+"/ask", "QUESTION", "AGENT", 201, ws+"/ask")
			post("build", ws+"/data", "RESULT", "AGENT", 201, ws+"/data")
			// Even an exact retry must carry a valid builder grant if supplied.
			for _, token := range []string{"unknown", "report"} {
				post(token, ws+"/ask", "QUESTION", "AGENT", 400, "writer")
			}
			post("", "other/work/choice", "DECISION", "USER", 201, "other/work/choice")
			post("build", "other/work/choice", "DECISION", "USER", 400, "by: AGENT")
			for id, by := range map[string]string{ws + "/ui/format": "AGENT", "another/fix": "AGENT", "other/work/choice": "USER"} {
				n, history, err := s.Note(ctx, id)
				if err != nil || len(history) != 1 || n.By != by {
					t.Errorf("%s: want one revision by %s, got %+v: %v", id, by, n, err)
				}
			}
		})
	}
}

func TestNoteRevisionLinks(t *testing.T) {
	srv, r, sessions := apiServerWith(t)
	ctx := t.Context()
	ws, err := r.Create(ctx, Workstream{Title: "Atlas", Repo: "o/r"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "source session held", func() bool {
		qs, _ := r.Store.Questions(ctx, ws.ID, true)
		return len(qs) == 1 && sessions.Held(ws.ID)
	})
	type response struct {
		Note             NoteView
		History          []Note
		Pinned           bool
		Image            int
		RevisionCitation string
	}
	get := func(id, query string) response {
		t.Helper()
		var out response
		call(t, srv, "GET", noteURL(id)+query, nil, 200, &out)
		return out
	}
	task := NoteInput{ID: ws.ID + "/export", Kind: "TASK", Text: "Export orders"}
	views := NoteInput{ID: task.ID + "/check", Kind: "RESULT", Text: "Draft"}
	choice := NoteInput{ID: task.ID + "/choice", Kind: "QUESTION", Text: "Which view?"}
	putNotes(t, r, task, views, views, choice)
	if _, _, err := r.Store.AnswerNote(ctx, choice.ID, "The second"); err != nil {
		t.Fatal(err)
	}
	if got := get(choice.ID, "?rev=2"); got.Note.AnsweredQuestion != choice.Text {
		t.Fatal(got)
	}
	views.Text = "Export menu"
	views.Uploads = []ImageUpload{screenshot(t, 3), screenshot(t, 6)}
	views.Uploads[1].Caption = "Download menu"
	putNotes(t, r, views)
	third := get(views.ID, "").Note
	if third.Rev != 3 || third.Citation == "" {
		t.Fatal(third)
	}
	selected := third.Citation + ":image:2"
	// An independent decision and a TASK, each with mixed evidence.
	decision := NoteInput{ID: "docs/selection", Kind: "DECISION", By: "USER", Text: "Use " + views.ID,
		Evidence: []string{views.ID, "see " + selected, selected, "org/repo#7"}}
	putNotes(t, r, decision, decision)
	answer := get(decision.ID, "").Note.Citation
	task.Status, task.Evidence = "DONE", []string{answer, selected}
	putNotes(t, r, task)
	views.Text, views.Uploads = "Replaced", []ImageUpload{screenshot(t, 8)}
	putNotes(t, r, views)
	// Moves require the enclosing workstream to be done and released.
	if _, err := r.Answer(ctx, ws.ID+":Q-1", "B"); err != nil {
		t.Fatal(err)
	}
	merge(t, r, ws.ID)
	eventually(t, "source session released", func() bool {
		r.mu.Lock()
		busy := r.stepping[ws.ID]
		r.mu.Unlock()
		return !busy && !sessions.Held(ws.ID)
	})
	opened := sessions.count(&sessions.opened, ws.ID)
	for _, from := range []string{task.ID, "archive/run"} {
		to := "archive/run"
		if from == to {
			to = "moved"
		}
		if err := r.MoveScope(ctx, from, to); err != nil {
			t.Fatal(err)
		}
		call(t, srv, "GET", noteURL(from+"/check")+"?rev=3", nil, 404, nil)
		current := get(to+"/check", "")
		if current.Note.Rev != 4 || current.Pinned || current.History[2].Citation != third.Citation || len(current.Note.Images) != 1 {
			t.Fatal(current)
		}
		if got := get(to, "").Note; !slices.Equal(got.Evidence, task.Evidence) || len(got.Links) != 2 || got.Links[1].ID != current.Note.ID || got.Links[1].Kind != third.Kind || got.Links[0].Kind != decision.Kind {
			t.Fatal(got)
		}
		for _, d := range []Note{get(answer, "").Note.Note, get(decision.ID, "").History[0]} {
			if d.Text != decision.Text || !slices.Equal(d.Evidence, decision.Evidence) || len(d.Links) != 1 || d.Links[0].ID != current.Note.ID || d.Links[0].Image != 2 ||
				!maps.Equal(d.EvidenceURLs, map[string]string{"org/repo#7": "https://github.com/org/repo/pull/7"}) {
				t.Fatal(d)
			}
		}
		for _, pinned := range []response{get(selected, ""), get(current.Note.ID, "?rev=3")} {
			if !pinned.Pinned || pinned.Note.ID != current.Note.ID || pinned.Note.Rev != 3 || pinned.Note.Text != third.Text || !slices.Equal(pinned.Note.Images, third.Images) || len(pinned.History) != 0 {
				t.Fatal(pinned)
			}
		}
		if got := get(selected, ""); got.Image != 2 || got.Note.Citation != selected || got.RevisionCitation != third.Citation || got.Note.Images[1].Caption != "Download menu" {
			t.Fatal(got)
		}
	}
	if sessions.Held(ws.ID) || sessions.count(&sessions.opened, ws.ID) != opened {
		t.Fatal("reading evidence reopened the source session")
	}
	views.ID = "moved/check"
	for _, q := range []string{"?rev=", "?rev=-1", "?rev=0", "?rev=3&rev=4", "?rev=3;image=2", "?rev=%ZZ", "?rev=3&rev=%ZZ"} {
		call(t, srv, "GET", noteURL(views.ID)+q, nil, 400, nil)
	}
	call(t, srv, "GET", noteURL(views.ID)+"?rev=5", nil, 404, nil)
	call(t, srv, "GET", noteURL(selected)+"?rev=4", nil, 400, nil)
	for _, bad := range []string{third.Citation + ":image:3", "note:999999@1"} {
		call(t, srv, "GET", noteURL(bad), nil, 404, nil)
		call(t, srv, "POST", "/v1/notes", NoteInput{ID: "bad", Kind: "TASK", Text: "test", Evidence: []string{bad}}, 400, nil)
	}
	preview, err := r.PreviewDelete(ctx, "note", views.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The decision cites the image in both revisions; the moved TASK
	// cites it directly as well. Neither the prose nor the bare path counts.
	if preview.Counts.References != 3 || len(preview.Citations) != 3 {
		t.Fatal(preview)
	}
	for i, c := range preview.Citations {
		if c.Target != views.ID || c.TargetRev != 3 || c.Image != 2 || c.Ref != selected || (i < 2 && (c.ID != decision.ID || c.Rev != i+1)) {
			t.Fatal(c)
		}
	}
	scope, err := r.PreviewDelete(ctx, "scope", "moved")
	if err != nil || scope.Counts.References != 2 || !slices.Equal(scope.Citations, preview.Citations[:2]) {
		t.Fatal(scope, err)
	}
	putNotes(t, r, NoteInput{ID: "outside", Kind: "DECISION", Text: "Compare both", Evidence: []string{third.Citation, third.Citation + ":image:1"}})
	var changed *ErrDeleteChanged
	if err := r.Store.applyDelete(ctx, preview, DeleteResult{}); !errors.As(err, &changed) {
		t.Fatal("a citation arriving during deletion must prevent removal", err)
	}
	if _, err := r.Delete(ctx, "note", views.ID, DeleteOptions{Token: preview.Token}); !errors.As(err, &changed) || len(changed.Preview.Citations) != 5 {
		t.Fatal("new citations must invalidate confirmation", err)
	}
	if _, err := r.Delete(ctx, "note", views.ID, DeleteOptions{Token: changed.Preview.Token}); err != nil {
		t.Fatal(err)
	}
	if d := get(decision.ID, "").Note; d.Rev != 2 || !slices.Equal(d.Evidence, decision.Evidence) {
		t.Fatal("deletion rewrote evidence", d)
	}
	views.Uploads = []ImageUpload{screenshot(t, 2), screenshot(t, 3)}
	putNotes(t, r, views, views, views)
	call(t, srv, "GET", noteURL(selected), nil, 404, nil)
	if d := get(answer, "").Note; len(d.Links) != 1 || d.Links[0].ID != "" {
		t.Fatal(d)
	}
}

func TestTaskResults(t *testing.T) {
	srv, r := apiServer(t)
	ctx := t.Context()
	const task = "atlas/eval"
	putNotes(t, r,
		NoteInput{ID: task, Kind: "TASK", Text: "Compare models"},
		NoteInput{ID: task + "/metric", Kind: "DECISION", Text: "Use accuracy", By: "USER"},
		NoteInput{ID: task + "/dataset", Kind: "QUESTION", Text: "Which dataset?"},
		NoteInput{ID: "atlas/publish", Kind: "TASK", Text: "Publish", BlockedBy: []string{task}})
	checkWork := func() {
		t.Helper()
		x, err := r.Store.NoteIndex(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if ready := x.ReadyTasks(""); len(ready) != 1 || ready[0].ID != task || ready[0].Rev != 1 || !x.Blocked("atlas/publish") || !x.Notes[task+"/dataset"].NeedsAnswer() || len(x.WS) != 0 {
			t.Fatalf("work changed: %+v, ready: %+v", x, ready)
		}
	}
	checkWork()
	a := NoteInput{ID: task + "/model-a", Kind: "RESULT", Text: "**80%**", Evidence: []string{"run:1"}, Uploads: []ImageUpload{screenshot(t, 2)}}
	b := NoteInput{ID: task + "/model-b", Kind: "RESULT", Text: "**90%**", By: "USER", Evidence: []string{"run:2"}}
	for _, in := range []NoteInput{a, b} {
		call(t, srv, "POST", "/v1/notes", in, 201, nil)
	}
	a.Text, a.Evidence, a.Uploads = "**82%**", []string{"run:3"}, nil
	call(t, srv, "POST", "/v1/notes", a, 201, nil)
	var list struct{ Notes []NoteView }
	call(t, srv, "GET", "/v1/notes?scope="+task+"&kind=RESULT", nil, 200, &list)
	if ns := list.Notes; len(ns) != 2 || ns[0].ID != a.ID || ns[0].Rev != 2 || ns[1].ID != b.ID || ns[1].Rev != 1 || ns[1].By != b.By || ns[1].Text != b.Text || !slices.Equal(ns[1].Evidence, b.Evidence) {
		t.Fatal(list)
	}
	var got struct {
		Note    NoteView
		History []Note
	}
	call(t, srv, "GET", noteURL(a.ID), nil, 200, &got)
	if h, n := got.History, got.Note; len(h) != 2 || h[0].Text != "**80%**" || !slices.Equal(h[0].Evidence, []string{"run:1"}) || n.Text != a.Text || n.By != "AGENT" || !slices.Equal(n.Evidence, a.Evidence) || len(n.Images) != 1 || !slices.Equal(h[0].Images, n.Images) {
		t.Fatal(got)
	}
	for _, q := range []BriefQuery{{Scope: task}, {Scope: task, Decisions: true}, {Scope: task + "/next"}} {
		brief, err := r.Store.Brief(ctx, q)
		if err != nil || !strings.Contains(brief, "Use accuracy") {
			t.Fatal(q, brief, err)
		}
		alias, err := r.Store.Brief(ctx, BriefQuery{Label: "ws:" + q.Scope, Decisions: q.Decisions})
		if err != nil || alias != brief {
			t.Fatalf("%+v: scope and ws: label differ: %v\n%s\n%s", q, err, brief, alias)
		}
		for _, want := range []string{"RESULTS", "model-a", "82%", "run:3", "1 image(s)", "model-b", "90%"} {
			if strings.Contains(brief, want) != (q.Scope == task && !q.Decisions) {
				t.Fatal(q, want, brief)
			}
		}
	}
	for _, bad := range []NoteInput{
		{ID: task, Kind: "RESULT"}, {ID: task + "/dataset", Kind: "RESULT"},
		{ID: "stray", Kind: "RESULT"}, {ID: a.ID, Kind: "TASK"},
		{ID: a.ID, Kind: "RESULT", Status: "DONE", Evidence: a.Evidence},
		{ID: a.ID, Kind: "RESULT", BlockedBy: []string{task}},
	} {
		bad.Text = "invalid"
		call(t, srv, "POST", "/v1/notes", bad, 400, nil)
	}
	checkWork()
	done := NoteInput{ID: task, Kind: "TASK", Text: "Compare models", Status: "DONE"}
	if _, err := r.Store.PutNote(ctx, done); err == nil || !strings.Contains(err.Error(), "RESULT path") {
		t.Fatalf("missing evidence guidance: %v", err)
	}
	done.Evidence = []string{a.ID, b.ID}
	putNotes(t, r, done)
	if x, err := r.Store.NoteIndex(ctx); err != nil || !x.Ready("atlas/publish") {
		t.Fatal(x, err)
	}
}

func TestResultTaskAncestor(t *testing.T) {
	_, r := apiServer(t)
	ctx := t.Context()
	const task = "atlas/eval"
	const id = task + "/scores/model-a"
	putNotes(t, r, NoteInput{ID: task, Kind: "TASK", Text: "Compare models"})
	preview, err := r.PreviewDelete(ctx, "note", task)
	if err != nil {
		t.Fatal(err)
	}
	putNotes(t, r, NoteInput{ID: id, Kind: "RESULT", Text: "80%"})
	if _, err := r.PreviewDelete(ctx, "note", task); err == nil || !strings.Contains(err.Error(), id) {
		t.Fatalf("deleting the only TASK: %v", err)
	}
	if err := r.Store.applyDelete(ctx, preview, DeleteResult{}); err == nil || !strings.Contains(err.Error(), id) {
		t.Fatalf("stale deletion: %v", err)
	}
	if _, err := r.Store.PutNote(ctx, NoteInput{ID: task, Kind: "DECISION", Text: "Use A"}); err == nil || !strings.Contains(err.Error(), id) {
		t.Fatalf("changing the only TASK: %v", err)
	}
	for _, from := range []string{id, task + "/scores"} {
		if err := r.MoveScope(ctx, from, "archive/scores"); !errors.Is(err, errMoveConflict) || !strings.Contains(err.Error(), id) {
			t.Fatalf("moving %s without a TASK: %v", from, err)
		}
	}
	if err := r.MoveScope(ctx, task, "archive/eval"); err != nil {
		t.Fatalf("moving the TASK with its result: %v", err)
	}
	if n, _, err := r.Store.Note(ctx, "archive/eval/scores/model-a"); err != nil || n.Kind != "RESULT" || n.Rev != 1 {
		t.Fatalf("moved result: %+v, %v", n, err)
	}

	// Unlike open questions, even dropped results can change TASKs.
	putNotes(t, r,
		NoteInput{ID: "archive/eval/scores/model-a", Kind: "RESULT", Text: "80%", Status: "DROPPED"},
		NoteInput{ID: "bench", Kind: "TASK", Text: "Benchmark"},
		NoteInput{ID: "bench/run", Kind: "TASK", Text: "Run"})
	if err := r.MoveScope(ctx, "archive/eval/scores", "bench/run/scores"); err != nil {
		t.Fatal(err)
	}
	putNotes(t, r, NoteInput{ID: "bench/run", Kind: "DECISION", Text: "Use A"})
	if _, err := r.PreviewDelete(ctx, "note", "bench"); err == nil {
		t.Fatal("dropped result would lose its last TASK")
	}
	both, err := r.PreviewDelete(ctx, "scope", "bench")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Delete(ctx, "scope", "bench", DeleteOptions{Token: both.Token}); err != nil {
		t.Fatalf("deleting TASK with results: %v", err)
	}
}

func TestNoteRequestReplay(t *testing.T) {
	srv, r := apiServer(t)
	in := NoteInput{ID: "one", Kind: "TASK", Text: "original"}
	const path = "/v1/notes/request-one"
	call(t, srv, "POST", path, in, 201, nil)
	call(t, srv, "POST", "/v1/notes/request-two", in, 201, nil) // intentional revision
	changed := in
	changed.Text = "later"
	call(t, srv, "POST", "/v1/notes", changed, 201, nil)
	call(t, srv, "POST", path, changed, 400, nil)
	var replay struct{ Note Note }
	call(t, srv, "POST", path, in, 201, &replay)
	current, history, err := r.Store.Note(t.Context(), in.ID)
	if err != nil || len(history) != 3 || current.Text != changed.Text || replay.Note.Rev != 1 || replay.Note.Text != in.Text {
		t.Fatalf("replay %+v, history %+v: %v", replay, history, err)
	}
	// A retry racing a deletion must not recreate the note.
	if _, err := r.Store.db.Exec(`DELETE FROM notes WHERE id = 'one'; DELETE FROM note_revisions WHERE id = 'one'`); err != nil {
		t.Fatal(err)
	}
	call(t, srv, "POST", path, in, 400, nil)
}

func TestAnsweredQuestionContext(t *testing.T) {
	srv, r := apiServer(t)
	ctx := t.Context()
	const id = "atlas/export/cancelled"
	put := func(n NoteInput) {
		t.Helper()
		if _, err := r.Store.PutNote(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	check := func(question, text string, rev int) {
		t.Helper()
		var list struct{ Notes []NoteView }
		call(t, srv, "GET", "/v1/notes?kind=DECISION&scope=atlas/export", nil, 200, &list)
		var detail struct{ Note NoteView }
		call(t, srv, "GET", noteURL(id), nil, 200, &detail)
		if len(list.Notes) != 1 {
			t.Fatalf("list: %+v", list)
		}
		var tree struct{ Scopes []ScopeNode }
		call(t, srv, "GET", "/v1/scopes", nil, 200, &tree)
		var matched bool
		for _, node := range tree.Scopes {
			if node.Path == id {
				matched = node.Answered == (question != "") && node.Title == firstLine(text)
			}
		}
		if !matched {
			t.Fatalf("wrong scope title or answer context at rev %d: %+v", rev, tree)
		}
		for _, v := range []NoteView{list.Notes[0], detail.Note} {
			if v.AnsweredQuestion != question || v.Text != text || v.Rev != rev {
				t.Fatalf("want %q → %q at rev %d, got %+v", question, text, rev, v)
			}
		}
	}
	put(NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Export"})
	put(NoteInput{ID: id, Kind: "DECISION", By: "USER", Text: "Standalone"})
	check("", "Standalone", 1)
	put(NoteInput{ID: id, Kind: "QUESTION", Text: "Cancelled?"})
	put(NoteInput{ID: id, Kind: "QUESTION", Text: "Include cancelled orders?"})
	if _, _, err := r.Store.AnswerNote(ctx, id, "Yes\nEven partials."); err != nil {
		t.Fatal(err)
	}
	check("Include cancelled orders?", "Yes\nEven partials.", 4)
	put(NoteInput{ID: id, Kind: "DECISION", By: "USER", Text: "Only partials"})
	check("", "Only partials", 5)
	put(NoteInput{ID: id, Kind: "QUESTION", Status: "DROPPED", Text: "Still needed?"})
	put(NoteInput{ID: id, Kind: "DECISION", By: "USER", Text: "Unrelated"})
	check("", "Unrelated", 7)
}

func TestAnswerCompletedWork(t *testing.T) {
	ctx := t.Context()
	f := newWatchFixture(t, nil)
	const ws = "atlas/study"
	put := func(n NoteInput) Note {
		t.Helper()
		saved, err := f.r.Store.PutNote(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	ask := func(id, agent string) Note {
		return put(NoteInput{ID: id, Kind: "QUESTION", Text: "Which format?", Agent: agent})
	}
	// A legacy label, not a path, associates this question with the study.
	put(NoteInput{ID: "other", Kind: "TASK", Text: "Other"})
	legacy := put(NoteInput{ID: "other/q", Kind: "QUESTION", Text: "Which?", Labels: []string{"ws:" + ws}, Agent: "solo"})
	f.start(ws)
	first := ask(ws+"/format", "old-builder")
	f.do(ws, played{To: []string{"done"}, Set: map[string]any{"agents": []any{map[string]string{"role": "builder", "handle": "old-builder"}}}})
	task := f.note(ws)
	_, before, _ := f.r.Store.Workstream(ctx, ws)
	if task.Status != "DONE" {
		t.Fatal(task)
	}
	if _, err := f.r.Store.Agent(ctx, "old-builder"); err != nil {
		t.Fatal(err)
	}
	// A new child task isn't a workstream. Its question is still inside the
	// study. Only the dependent workstream should hear the answer.
	put(NoteInput{ID: ws + "/next", Kind: "TASK", Text: "Next"})
	child := ask(ws+"/next/format", "")
	put(NoteInput{ID: "docs", Kind: "TASK", Text: "Document", BlockedBy: []string{child.ID}})
	if _, err := f.r.Create(ctx, Workstream{ID: "client", Title: "Client", Repo: "sample/atlas", Brief: "Use it", BlockedBy: []string{child.ID}}); err != nil {
		t.Fatal(err)
	}
	f.settled("client")
	outside := ask("docs/check", "old-builder")
	for _, q := range []Note{first, child, outside, legacy} {
		path := noteURL(q.ID) + "/answer"
		body := map[string]any{"answer": "CSV", "expected": questionVersion{q.Rev + 1, q.CreatedAt}, "reopen": true}
		call(t, f.srv, "POST", path, body, 409, nil)
		delete(body, "reopen")
		body["expected"] = questionVersion{q.Rev, q.CreatedAt}
		var got NoteRelay
		call(t, f.srv, "POST", path, body, 200, &got)
		call(t, f.srv, "POST", path, body, 409, nil)
		if d := f.note(q.ID); d.Kind != "DECISION" || d.By != "USER" || d.Rev != 2 || d.Text != "CSV" {
			t.Fatal(d)
		}
		var steers, ready []string
		if q.ID == child.ID {
			steers, ready = []string{"client"}, []string{"docs"}
		}
		if !slices.Equal(got.Steered, steers) || !slices.Equal(got.Ready, ready) || !slices.Equal(got.Unblocked, ready) || len(got.SentTo) != 0 {
			t.Fatalf("%s: %+v", q.ID, got)
		}
	}
	f.settled("client")
	if told := f.told("client"); len(told) != 1 || !strings.Contains(told[0], child.ID) {
		t.Fatal(told)
	}
	if sent := f.feed("", "agent.sent"); len(sent) != 0 {
		t.Fatal("direct send", sent)
	}
	if ready := f.feed("", "note.ready"); len(ready) != 1 || !strings.Contains(ready[0], child.ID) {
		t.Fatal("missing ready announcement", ready)
	}
	_, after, _ := f.r.Store.Workstream(ctx, ws)
	if string(after) != string(before) || f.note(ws).Rev != task.Rev {
		t.Fatal("changed finished work", string(after))
	}
	if n, err := f.r.Store.count(ctx, `SELECT count(*) FROM events WHERE ws=? AND kind='steer'`, ws); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

type relayMailbox struct {
	Agents
	sent []string
	hold func()
}

func (m *relayMailbox) Send(_ context.Context, handle, text string) (MessageReceipt, error) {
	if m.hold != nil {
		m.hold()
	}
	m.sent = append(m.sent, handle)
	return MessageReceipt{Ref: "1"}, nil
}

// An outside question addresses the builder directly, not via a steer.
// Only committing the step, not running it, must exclude that send.
func TestAnswerDirectRelay(t *testing.T) {
	for _, order := range []string{"pending prompt", "finish first", "send first"} {
		t.Run(order, func(t *testing.T) {
			ctx := t.Context()
			st := openTestStore(t)
			mail := &relayMailbox{}
			r := &Runner{Store: st, Agents: mail, Prompts: DemoPrompts{}}
			const ws = "ship"
			_, created, err := st.CreateWorkstream(ctx, Workstream{ID: ws, Title: "Ship"})
			if err != nil {
				t.Fatal(err)
			}
			deliver := State(`{"schema":1,"workstream":{"id":"ship","phase":"deliver"},"agents":[{"role":"builder","handle":"B1"}]}`)
			if err := st.ApplyStep(ctx, created, nil, StepResult{State: deliver}, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := st.PutNote(ctx, NoteInput{ID: "other", Kind: "TASK", Text: "Other"}); err != nil {
				t.Fatal(err)
			}
			q, err := st.PutNote(ctx, NoteInput{ID: "other/format", Kind: "QUESTION", Text: "Which?", Agent: "B1"})
			if err != nil {
				t.Fatal(err)
			}
			tick, err := st.AppendEvent(ctx, ws, map[string]any{"kind": "tick"})
			if err != nil {
				t.Fatal(err)
			}
			finish := StepResult{State: State(`{"schema":1,"workstream":{"id":"ship","phase":"done"}}`), Transitions: []Transition{{From: "deliver", To: "done"}}}
			running, approved := make(chan struct{}), make(chan struct{})
			r.Factory = scriptFactory{"tick": func(map[string]any) StepResult {
				close(running)
				if order == "pending prompt" {
					select {
					case <-approved:
					case <-ctx.Done():
					}
				}
				return finish
			}}
			wait := func(what string, ch <-chan struct{}) {
				t.Helper()
				select {
				case <-ch:
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for", what)
				}
			}
			var relay NoteRelay
			var stepErr, answerErr error
			stepped, answered := make(chan struct{}), make(chan struct{})
			step := func() { stepErr = r.step(ctx, tick); close(stepped) }
			answer := func() { _, relay, answerErr = r.AnswerNote(ctx, q.ID, "CSV"); close(answered) }
			want := []string{"B1"}
			switch order {
			case "pending prompt":
				go step()
				wait("Deliver", running)
				p := pushApproval("origin", "")
				p.ID = "approval"
				if _, err := st.AddPrompt(ctx, ws, p); err != nil {
					t.Fatal(err)
				}
				go answer()
				wait("direct answer during Deliver", answered)
				var approval PromptRecord
				go func() {
					approval, err = r.AnswerPrompt(ctx, ws, p.ID, PromptAnswer{Approval: ptr("once")})
					close(approved)
				}()
				wait("approval", approved)
				if err != nil || approval.Resolution != "answered" || approval.Answer != "once" {
					t.Fatal(approval, err)
				}
				wait("Deliver completion", stepped)
			case "finish first":
				// Pause the commit before ApplyStep. The answer can save its
				// decision, but must recheck the phase once the commit lands.
				use := r.sessionLock(ws)
				use.RLock()
				defer use.RUnlock()
				use.commit.Lock()
				go answer()
				eventually(t, "decision", func() bool {
					n, _, err := st.Note(ctx, q.ID)
					return err == nil && n.Kind == "DECISION"
				})
				stepErr = st.ApplyStep(ctx, tick, nil, finish, nil)
				use.commit.Unlock()
				wait("answer after completion", answered)
				want = nil
			case "send first":
				sending, release := make(chan struct{}), make(chan struct{})
				mail.hold = func() {
					close(sending)
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
				go answer()
				wait("send", sending)
				go step()
				wait("Deliver during send", running)
				select {
				case <-stepped:
					t.Fatalf("finished during send: %v", stepErr)
				case <-time.After(50 * time.Millisecond):
				}
				close(release)
				wait("answer", answered)
				wait("completion after send", stepped)
			}
			if stepErr != nil || answerErr != nil || phaseOf(t, r, ws) != "done" {
				t.Fatalf("step: %v, answer: %v, phase: %s", stepErr, answerErr, phaseOf(t, r, ws))
			}
			if !slices.Equal(mail.sent, want) || !slices.Equal(relay.SentTo, want) || len(relay.Steered) != 0 {
				t.Fatalf("sent %v, relay %+v, want %v", mail.sent, relay, want)
			}
			if n, _, err := st.Note(ctx, q.ID); err != nil || n.Kind != "DECISION" || n.Text != "CSV" {
				t.Fatal(n, err)
			}
		})
	}
}

func TestAnswerQueuedBehindCompletion(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	r := &Runner{Store: st, Factory: playedFactory{}}
	const ws = "study"
	if _, _, err := st.CreateWorkstream(ctx, Workstream{ID: ws, Title: "Study"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Drain(ctx, ws); err != nil {
		t.Fatal(err)
	}
	q, err := st.PutNote(ctx, NoteInput{ID: ws + "/format", Kind: "QUESTION", Text: "Which?"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendEvent(ctx, ws, map[string]any{"kind": "played", "text": `{"to":["done"]}`}); err != nil {
		t.Fatal(err)
	}
	_, relay, err := r.AnswerNote(ctx, q.ID, "CSV")
	if err != nil || !slices.Equal(relay.Steered, []string{ws}) {
		t.Fatal(relay, err)
	}
	// A worker (even after restart) must consume the pending answer without
	// opening a session or applying a steer to the newly finished work.
	evs, err := st.PendingEvents(ctx, ws)
	if err != nil || len(evs) != 2 {
		t.Fatal(evs, err)
	}
	if err := r.step(ctx, evs[0]); err != nil {
		t.Fatal(err)
	}
	// Another relay that read the same index but hasn't enqueued yet
	// must not even record an event after completion.
	if _, err := st.AppendEvent(ctx, ws, map[string]any{"kind": "steer", "ifUnfinished": true}); !errors.Is(err, errAnswerFinished) {
		t.Fatal("queued after completion", err)
	}
	r = &Runner{Store: st} // no factory: even Machine would fail
	if err := r.Drain(ctx, ws); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(st, r))
	defer srv.Close()
	var detail struct {
		wsDetail
		Steers []any
	}
	call(t, srv, "GET", wsURL(ws), nil, 200, &detail)
	if detail.Workstream.Phase != "done" || detail.ResultsSince != "" || len(detail.Steers) != 0 || detail.Workstream.Error != "" {
		t.Fatalf("applied a late answer: %+v", detail.Workstream)
	}
	r.Factory = playedFactory{}
	if _, err := r.Steer(ctx, ws, "Do more"); err != nil {
		t.Fatal(err)
	}
	if err := r.Drain(ctx, ws); err != nil || phaseOf(t, r, ws) != "build" {
		t.Fatal("explicit steer did not reopen", err)
	}
}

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
	order := []string{"BRIEF · " + ws, "OPEN QUESTIONS", "? parked", "A Yes, as PARKED · B Live agents only · rec A",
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
	call(t, srv, "POST", "/v1/notes", map[string]string{"id": "solo", "kind": "TASK", "text": "Solo work"}, 201, nil)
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
	if got := readyIDs("/v1/ready"); !slices.Equal(got, []string{"other/thing", "solo"}) {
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
	if got := readyIDs("/v1/ready"); !slices.Equal(got, []string{"other/thing", "solo", "dep/plain"}) {
		t.Errorf("ready after the answer: %v", got)
	}
	if p := ready.Ready[2]; p.Title != "Plain work" || p.Brief != "In the plain repo." || !slices.Equal(p.Repos, []string{"vito/plain"}) || len(p.Unblocks) != 0 {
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

func TestAnswerExpectedQuestion(t *testing.T) {
	srv, r := apiServer(t)
	putNotes(t, r, NoteInput{ID: "atlas", Kind: "TASK", Text: "Atlas"})
	ask := func(text string) questionVersion {
		n, err := r.Store.PutNote(t.Context(), NoteInput{ID: "atlas/q", Kind: "QUESTION", Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return questionVersion{n.Rev, n.CreatedAt}
	}
	answer := func(expected questionVersion, status int) {
		call(t, srv, "POST", "/v1/notes/atlas%2Fq/answer", map[string]any{"answer": "Yes", "expected": expected}, status, nil)
	}
	old := ask("Include dates?")
	current := ask("Include times?")
	answer(old, 409)
	answer(questionVersion{current.Rev, current.CreatedAt.Add(-1)}, 409)
	answer(current, 200)
}

func TestQuestionOwnership(t *testing.T) {
	srv, r := apiServer(t)
	ctx := t.Context()
	s := r.Store
	const task = "atlas/export"
	const folder = task + "/files"
	const id = folder + "/format"
	putNotes(t, r, NoteInput{ID: task, Kind: "DECISION", Text: "Support CSV"})
	for _, blocking := range []bool{true, false} {
		q := NoteInput{ID: id, Kind: "QUESTION", Text: "Which format?", Blocking: &blocking}
		_, err := s.PutNote(ctx, q)
		if err == nil || !strings.Contains(err.Error(), "create the TASK first") || !strings.Contains(err.Error(), "existing TASK") {
			t.Fatalf("missing guidance: %v", err)
		}
		call(t, srv, "POST", "/v1/notes", q, 400, nil)
	}
	putNotes(t, r, NoteInput{ID: "atlas", Kind: "TASK", Text: "Atlas"}, NoteInput{ID: task, Kind: "TASK", Text: "Export"})
	preview, err := r.PreviewDelete(ctx, "note", task)
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.PutNote(ctx, NoteInput{ID: id, Kind: "QUESTION", Text: "Which format?"})
	if err != nil || q.Rev != 1 {
		t.Fatalf("first question: %+v %v", q, err)
	}
	// Not blocking, but still owned. No implicit reassignment, including
	// a new workstream inserting a closer TASK or a stale delete preview.
	if _, err := r.PreviewDelete(ctx, "note", task); err == nil || !strings.Contains(err.Error(), id) {
		t.Errorf("preview: %v", err)
	}
	if err := s.applyDelete(ctx, preview, DeleteResult{}); err == nil || !strings.Contains(err.Error(), id) {
		t.Errorf("stale deletion: %v", err)
	}
	for _, in := range []NoteInput{{ID: task, Kind: "DECISION", Text: "CSV"}, {ID: folder, Kind: "TASK", Text: "Files"}} {
		if _, err := s.PutNote(ctx, in); err == nil || !strings.Contains(err.Error(), id) {
			t.Errorf("ownership changed: %+v %v", in, err)
		}
	}
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"title": "Files", "path": folder}, 400, nil)
	yes := true
	putNotes(t, r, NoteInput{ID: id, Kind: "QUESTION", Text: "Which format?", Blocking: &yes})
	x, err := s.NoteIndex(ctx)
	if err != nil || !slices.Equal(x.Blocks(id), []string{task}) || len(x.WS) != 0 {
		t.Fatalf("nearest task: %+v %v", x, err)
	}
	if _, err := r.PreviewDelete(ctx, "scope", task); err != nil {
		t.Fatalf("deleting both: %v", err)
	}
	if _, _, err := s.AnswerNote(ctx, id, "CSV"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.PreviewDelete(ctx, "note", task); err != nil {
		t.Fatalf("after answer: %v", err)
	}
}

func TestHistoricalQuestionWithoutTask(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	// Simulate the stored rows from before questions required a TASK.
	const id = "old/format"
	for _, query := range []string{
		`INSERT INTO notes(id,rev,kind,text,by,status,labels,created_at,updated_at)
		 VALUES ('old/format',1,'QUESTION','Format?','AGENT','OPEN','["repo:a/b"]',?1,?1)`,
		`INSERT INTO note_revisions(id,rev,record,at) VALUES ('old/format',1,
		 '{"id":"old/format","rev":1,"kind":"QUESTION","text":"Format?","status":"OPEN","labels":["repo:a/b"]}',?1)`,
	} {
		if _, err := s.db.ExecContext(ctx, query, now()); err != nil {
			t.Fatal(err)
		}
	}
	if q, _, err := s.Note(ctx, id); err != nil || !q.NeedsAnswer() {
		t.Fatalf("historical question: %+v %v", q, err)
	}
	if _, _, err := s.AnswerNote(ctx, id, "CSV"); err != nil {
		t.Fatal(err)
	}
	n, history, err := s.Note(ctx, id)
	if err != nil || len(history) != 2 || history[0].Text != "Format?" || n.Kind != "DECISION" || !slices.Equal(n.Labels, []string{"repo:a/b"}) {
		t.Fatalf("answer: %+v %v", history, err)
	}
	if _, err := s.PutNote(ctx, NoteInput{ID: id, Kind: "QUESTION", Text: "Again?"}); err == nil {
		t.Fatal("created a new orphan by revising a decision")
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

func TestBriefReadNoteHint(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	put := func(id, text string) {
		t.Helper()
		if _, err := s.PutNote(ctx, NoteInput{ID: id, Kind: "DECISION", By: "USER", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	brief := func(decisions bool) string {
		t.Helper()
		b, err := s.Brief(ctx, BriefQuery{Scope: "atlas/export/csv", Decisions: decisions})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	put("atlas/export/units", "Use metric units.")
	if b := brief(false); strings.Contains(b, "readNote") {
		t.Fatalf("unexpected hint for a short note:\n%s", b)
	}
	put("atlas/export/format", strings.Repeat("x", 160)+"hidden tail")
	for _, decisions := range []bool{false, true} {
		b := brief(decisions)
		if strings.Contains(b, "hidden tail") || !strings.Contains(b, `Full note: readNote(id: "/atlas/export/format")`) {
			t.Errorf("decisions=%t: want the clipped constraint's absolute id:\n%s", decisions, b)
		}
	}
	// Overflow the whole brief without clipping individual notes.
	put("atlas/export/format", "Use CSV.")
	for i := range 40 {
		put(fmt.Sprintf("atlas/export/csv/rule-%d", i), strings.Repeat("x", 155))
	}
	b := brief(false)
	if len(b) > maxBriefChars || !strings.Contains(b, "brief truncated") || !strings.Contains(b, `readNote(id: "/atlas/export/csv/rule-`) || strings.Contains(b, "GET /v1/") {
		t.Errorf("expected an absolute example within budget, not an HTTP request:\n%s", b)
	}
}

func TestBriefPrefersAnswersToEvidence(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	put := func(in NoteInput) {
		t.Helper()
		if _, err := s.PutNote(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	// Inherited decisions fit together, but their citations alone would
	// push both the local answer and the answer from elsewhere off the end.
	evidence := "check:" + strings.Repeat("x", 130)
	for i := range 22 {
		put(NoteInput{ID: fmt.Sprintf("atlas/rule-%d", i), Kind: "DECISION", By: "USER", Status: "DONE",
			Text: strings.Repeat("a", 140), Evidence: []string{evidence}})
	}
	put(NoteInput{ID: "billing", Kind: "TASK", Text: "Billing"})
	put(NoteInput{ID: "billing/currency", Kind: "QUESTION", Text: "Currency?"})
	put(NoteInput{ID: "atlas/export", Kind: "TASK", Text: "Export orders", BlockedBy: []string{"billing/currency"}})
	yes := true
	put(NoteInput{ID: "atlas/export/format", Kind: "QUESTION", Text: "Format?", Blocking: &yes})
	for id, answer := range map[string]string{"atlas/export/format": "Use CSV", "billing/currency": "Use USD"} {
		if _, _, err := s.AnswerNote(ctx, id, answer); err != nil {
			t.Fatal(err)
		}
	}
	for _, decisions := range []bool{false, true} {
		b, err := s.Brief(ctx, BriefQuery{Scope: "atlas/export", Decisions: decisions})
		if err != nil {
			t.Fatal(err)
		}
		if len(b) > maxBriefChars || strings.Count(b, "! /atlas/rule-") != 22 ||
			!strings.Contains(b, "format  Use CSV · you") || !strings.Contains(b, "/billing/currency  Use USD · you") {
			t.Errorf("decisions=%t: expected all decisions within budget:\n%s", decisions, b)
		}
	}
	if n, _, err := s.Note(ctx, "atlas/rule-21"); err != nil || !slices.Equal(n.Evidence, []string{evidence}) {
		t.Fatalf("stored evidence: %v, %v", n.Evidence, err)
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

func TestContextAndOneHopFolding(t *testing.T) {
	ctx := t.Context()
	srv, r, _ := apiServerWith(t)
	s := r.Store
	put := func(in NoteInput) Note {
		t.Helper()
		n, err := s.PutNote(ctx, in)
		if err != nil {
			t.Fatalf("put %s: %v", in.ID, err)
		}
		return n
	}

	// Standing constraints in each product's home scope (must never bleed across).
	put(NoteInput{ID: "dang/soundness", Kind: "DECISION", By: "USER", Text: "Dang type soundness invariant"})
	put(NoteInput{ID: "dagger/root-rule", Kind: "DECISION", By: "USER", Text: "Dagger root standing rule"})
	put(NoteInput{ID: "dagger/engine/rule", Kind: "DECISION", By: "USER", Text: "Dagger engine standing rule"})

	// 1. Dagger -> Dang informed upstream without deadlock:
	//    dang/rescue has context: ["dagger/engine/rescue"]
	//    dagger/engine/rescue has blockedBy: ["dang/rescue"]
	put(NoteInput{ID: "dang/rescue", Kind: "TASK", Text: "Dang rescue syntax", Labels: []string{"repo:vito/dang"}})
	put(NoteInput{ID: "dagger/engine/rescue", Kind: "TASK", Text: "Warn on untyped rescue", BlockedBy: []string{"dang/rescue"}, Labels: []string{"repo:dagger/dagger"}})
	put(NoteInput{ID: "dang/rescue", Kind: "TASK", Text: "Dang rescue syntax", Context: []string{"dagger/engine/rescue"}})
	put(NoteInput{ID: "dang/rescue/api-contract", Kind: "DECISION", By: "USER", Text: "Rescue binds error variable with explicit type"})
	put(NoteInput{ID: "dagger/engine/rescue/warning-scope", Kind: "DECISION", By: "AGENT", Text: "Warn only on user modules, not stdlib"})
	put(NoteInput{ID: "dagger/engine/rescue/dropped-dec", Kind: "DECISION", By: "USER", Status: "DROPPED", Text: "Obsolete warning rule"})
	put(NoteInput{ID: "dagger/engine/rescue/sub/deep-dec", Kind: "DECISION", By: "USER", Text: "Grandchild decision must not fold"})

	x, err := s.NoteIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if x.Blocked("dang/rescue") || !x.Ready("dang/rescue") {
		t.Fatalf("dang/rescue should be READY, not blocked: blockers=%v", x.Blockers("dang/rescue"))
	}
	if !x.Blocked("dagger/engine/rescue") || x.Ready("dagger/engine/rescue") {
		t.Fatalf("dagger/engine/rescue should be BLOCKED on dang/rescue")
	}
	if x.Leverage("dagger/engine/rescue") != 0 || x.Leverage("dang/rescue") != WeightTask {
		t.Fatalf("unexpected leverage: engine=%d dang=%d", x.Leverage("dagger/engine/rescue"), x.Leverage("dang/rescue"))
	}

	dangBrief, err := s.Brief(ctx, BriefQuery{Scope: "dang/rescue"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"CONTEXT",
		"↗ /dagger/engine/rescue  Warn on untyped rescue · TASK OPEN",
		"! /dang/soundness",
		"~ /dagger/engine/rescue/warning-scope  Warn only on user modules, not stdlib",
	} {
		if !strings.Contains(dangBrief, want) {
			t.Errorf("dang/rescue brief missing %q:\n%s", want, dangBrief)
		}
	}
	for _, nope := range []string{"Dagger root standing rule", "Dagger engine standing rule", "Obsolete warning rule", "Grandchild decision"} {
		if strings.Contains(dangBrief, nope) {
			t.Errorf("dang/rescue brief leaked %q:\n%s", nope, dangBrief)
		}
	}

	dangDecisions, err := s.Brief(ctx, BriefQuery{Scope: "dang/rescue", Decisions: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"! /dang/soundness", "~ /dagger/engine/rescue/warning-scope"} {
		if !strings.Contains(dangDecisions, want) {
			t.Errorf("dang/rescue fold=decisions missing %q:\n%s", want, dangDecisions)
		}
	}
	for _, nope := range []string{"CONTEXT", "Warn on untyped rescue", "Dagger root standing rule", "Dagger engine standing rule", "Obsolete warning rule", "Grandchild decision"} {
		if strings.Contains(dangDecisions, nope) {
			t.Errorf("dang/rescue fold=decisions leaked %q:\n%s", nope, dangDecisions)
		}
	}

	engineBrief, err := s.Brief(ctx, BriefQuery{Scope: "dagger/engine/rescue"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"WAITING ON",
		"⧗ /dang/rescue",
		"! /dagger/engine/rule",
		"○ /dang/rescue/api-contract  Rescue binds error variable with explicit type · you",
	} {
		if !strings.Contains(engineBrief, want) {
			t.Errorf("dagger/engine/rescue brief missing %q:\n%s", want, engineBrief)
		}
	}
	if strings.Contains(engineBrief, "Dang type soundness invariant") {
		t.Errorf("dagger/engine/rescue brief leaked dang/soundness:\n%s", engineBrief)
	}

	engineDecisions, err := s.Brief(ctx, BriefQuery{Scope: "dagger/engine/rescue", Decisions: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(engineDecisions, "○ /dang/rescue/api-contract") || strings.Contains(engineDecisions, "Dang type soundness invariant") {
		t.Errorf("dagger/engine/rescue fold=decisions unexpected:\n%s", engineDecisions)
	}

	// Once dang/rescue is DONE, dagger/engine/rescue becomes READY and STILL inherits dang/rescue/api-contract.
	put(NoteInput{ID: "dang/rescue", Kind: "TASK", Text: "Dang rescue syntax", Status: "DONE", Evidence: []string{"vito/dang#1"}})
	x, err = s.NoteIndex(ctx)
	if err != nil || !x.Ready("dagger/engine/rescue") {
		t.Fatalf("dagger/engine/rescue should be ready once dang/rescue is DONE: %v", err)
	}
	if d, err := s.Brief(ctx, BriefQuery{Scope: "dagger/engine/rescue", Decisions: true}); err != nil || !strings.Contains(d, "○ /dang/rescue/api-contract") {
		t.Errorf("resolved blockedBy lost child decision (%v):\n%s", err, d)
	}

	// 2. Symmetric parallel context + strict one-hop cap (no transitive hop to third/peer).
	put(NoteInput{ID: "third/peer", Kind: "TASK", Text: "Third peer"})
	put(NoteInput{ID: "third/peer/secret", Kind: "DECISION", By: "USER", Text: "Two-hop decision must not bleed"})
	put(NoteInput{ID: "dang/typed", Kind: "TASK", Text: "Dang typed errors"})
	put(NoteInput{ID: "dagger/engine/typed", Kind: "TASK", Text: "Engine typed errors", Context: []string{"dang/typed", "third/peer"}})
	put(NoteInput{ID: "dang/typed", Kind: "TASK", Text: "Dang typed errors", Context: []string{"dagger/engine/typed"}})
	put(NoteInput{ID: "dang/typed/ast", Kind: "DECISION", By: "USER", Text: "TypedError AST node"})
	put(NoteInput{ID: "dagger/engine/typed/wire", Kind: "DECISION", By: "USER", Text: "GraphQL error extension key"})

	x, err = s.NoteIndex(ctx)
	if err != nil || !x.Ready("dang/typed") || !x.Ready("dagger/engine/typed") || x.Blocked("dang/typed") || x.Blocked("dagger/engine/typed") {
		t.Fatalf("symmetric context should keep both READY: %v", err)
	}
	if b, err := s.Brief(ctx, BriefQuery{Scope: "dang/typed"}); err != nil ||
		!strings.Contains(b, "○ /dagger/engine/typed/wire") ||
		!strings.Contains(b, "↗ /dagger/engine/typed") ||
		strings.Contains(b, "Two-hop decision") ||
		strings.Contains(b, "Dagger engine standing rule") {
		t.Errorf("dang/typed brief unexpected (%v):\n%s", err, b)
	}
	if b, err := s.Brief(ctx, BriefQuery{Scope: "dagger/engine/typed"}); err != nil ||
		!strings.Contains(b, "○ /dang/typed/ast") ||
		!strings.Contains(b, "○ /third/peer/secret") ||
		strings.Contains(b, "Dang type soundness") {
		t.Errorf("dagger/engine/typed brief unexpected (%v):\n%s", err, b)
	}

	// 3. Namespace target (no umbrella TASK) + direct DECISION target + direct RESULT target.
	put(NoteInput{ID: "dagger/trace-dsl/grammar", Kind: "DECISION", By: "USER", Text: "Shared trace DSL grammar"})
	put(NoteInput{ID: "dagger/trace-dsl/nested/deep", Kind: "DECISION", By: "USER", Text: "Nested under namespace must not fold"})
	put(NoteInput{ID: "other/standalone-dec", Kind: "DECISION", By: "USER", Text: "Standalone cross-tree choice"})
	put(NoteInput{ID: "other/bench-task", Kind: "TASK", Text: "Benchmark"})
	put(NoteInput{ID: "other/bench-task/numbers", Kind: "RESULT", Text: "p99 12ms", Evidence: []string{"run:7"}})
	put(NoteInput{ID: "dang/trace-dsl", Kind: "TASK", Text: "Implement trace DSL", Context: []string{
		"dagger/trace-dsl", "other/standalone-dec", "other/bench-task/numbers",
	}})

	dslBrief, err := s.Brief(ctx, BriefQuery{Scope: "dang/trace-dsl"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"○ /dagger/trace-dsl/grammar  Shared trace DSL grammar · you",
		"○ /other/standalone-dec  Standalone cross-tree choice · you",
		"RESULTS",
		"· /other/bench-task/numbers  p99 12ms · agent",
	} {
		if !strings.Contains(dslBrief, want) {
			t.Errorf("namespace/result brief missing %q:\n%s", want, dslBrief)
		}
	}
	for _, nope := range []string{"Nested under namespace", "Dagger root standing rule"} {
		if strings.Contains(dslBrief, nope) {
			t.Errorf("namespace brief leaked %q:\n%s", nope, dslBrief)
		}
	}

	dslDec, err := s.Brief(ctx, BriefQuery{Scope: "dang/trace-dsl", Decisions: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"○ /dagger/trace-dsl/grammar", "○ /other/standalone-dec"} {
		if !strings.Contains(dslDec, want) {
			t.Errorf("fold=decisions missing %q:\n%s", want, dslDec)
		}
	}
	if strings.Contains(dslDec, "RESULTS") || strings.Contains(dslDec, "p99 12ms") {
		t.Errorf("fold=decisions must not include RESULT:\n%s", dslDec)
	}

	// 4. Deduplication: decision reachable via BOTH namespace context and direct context (and sibling blockedBy) appears once.
	put(NoteInput{ID: "dup/work", Kind: "TASK", Text: "Dedup work", Context: []string{"dagger/trace-dsl", "dagger/trace-dsl/grammar"}})
	put(NoteInput{ID: "dup/work/sub", Kind: "TASK", Text: "Sub", BlockedBy: []string{"dagger/trace-dsl/grammar"}})
	for _, decisions := range []bool{false, true} {
		b, err := s.Brief(ctx, BriefQuery{Scope: "dup/work", Decisions: decisions})
		if err != nil {
			t.Fatal(err)
		}
		if c := strings.Count(b, "/dagger/trace-dsl/grammar"); c != 1 {
			t.Errorf("decisions=%v: expected 1 occurrence of /dagger/trace-dsl/grammar, got %d:\n%s", decisions, c, b)
		}
	}

	// 5. Workstream creation via POST /v1/workstreams preserves adopted TASK context when omitted, clears with [].
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path": "dang/trace-dsl", "title": "Implement trace DSL", "repo": "vito/dang",
	}, 201, nil)
	adopted, _, err := s.Note(ctx, "dang/trace-dsl")
	if err != nil || !slices.Equal(adopted.Context, []string{"dagger/trace-dsl", "other/standalone-dec", "other/bench-task/numbers"}) {
		t.Fatalf("adopted workstream lost context: %+v %v", adopted.Context, err)
	}
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path": "dang/typed", "title": "Dang typed errors", "repo": "vito/dang", "context": []string{},
	}, 201, nil)
	cleared, _, err := s.Note(ctx, "dang/typed")
	if err != nil || len(cleared.Context) != 0 {
		t.Fatalf("workstream context=[] should clear: %+v %v", cleared.Context, err)
	}
	call(t, srv, "POST", "/v1/workstreams", map[string]any{
		"path": "dang/bad-ctx", "title": "Bad", "repo": "vito/dang", "context": []string{"dang"},
	}, 400, nil)
}

func TestContextGuardrails(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	put := func(in NoteInput) (Note, error) { return s.PutNote(ctx, in) }
	mustPut := func(in NoteInput) Note {
		t.Helper()
		n, err := put(in)
		if err != nil {
			t.Fatalf("put %s: %v", in.ID, err)
		}
		return n
	}

	mustPut(NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "Task A"})
	mustPut(NoteInput{ID: "dagger/engine/a/child", Kind: "TASK", Text: "Child"})
	mustPut(NoteInput{ID: "dagger/engine/b", Kind: "TASK", Text: "Task B"})
	mustPut(NoteInput{ID: "dang/other", Kind: "TASK", Text: "Other"})

	// Refuse self, ancestor, descendant, blockedBy duplicate, knowledge kinds, missing target, wildcard.
	cases := []struct {
		name string
		in   NoteInput
		want string
	}{
		{"self", NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "A", Context: []string{"dagger/engine/a"}}, "itself"},
		{"ancestor-parent", NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "A", Context: []string{"dagger/engine"}}, "ancestor"},
		{"ancestor-root", NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "A", Context: []string{"dagger"}}, "ancestor"},
		{"descendant", NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "A", Context: []string{"dagger/engine/a/child"}}, "inside"},
		{"blockedBy-dup", NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "A", BlockedBy: []string{"dang/other"}, Context: []string{"dang/other"}}, "already in blockedBy"},
		{"decision-context", NoteInput{ID: "dagger/engine/d", Kind: "DECISION", Text: "D", Context: []string{"dang/other"}}, "cannot have context"},
		{"result-context", NoteInput{ID: "dagger/engine/a/r", Kind: "RESULT", Text: "R", Context: []string{"dang/other"}}, "cannot have context"},
		{"missing", NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "A", Context: []string{"nope/missing"}}, "no such note or scope"},
		{"wildcard", NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "A", Context: []string{"*"}}, "no such note or scope"},
	}
	for _, tc := range cases {
		_, err := put(tc.in)
		if err == nil || !errors.As(err, new(ErrInvalidNote)) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want ErrInvalidNote containing %q", tc.name, err, tc.want)
		}
	}

	// Unrelated sibling TASK in the same parent scope IS allowed.
	n := mustPut(NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "Task A", Context: []string{"/dagger/engine/b/", "dagger/engine/b"}})
	if !slices.Equal(n.Context, []string{"dagger/engine/b"}) {
		t.Fatalf("cleaned/deduped context = %v", n.Context)
	}
	if !strings.Contains(n.Receipt(), "context dagger/engine/b") {
		t.Errorf("receipt missing context: %q", n.Receipt())
	}

	// Revising text without context preserves it.
	n = mustPut(NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "Task A v2"})
	if !slices.Equal(n.Context, []string{"dagger/engine/b"}) {
		t.Fatalf("revision lost context: %v", n.Context)
	}

	// Revising blockedBy to duplicate inherited context is refused; revising context to duplicate inherited blockedBy is refused.
	if _, err := put(NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "A", BlockedBy: []string{"dagger/engine/b"}}); err == nil || !strings.Contains(err.Error(), "already in blockedBy") {
		t.Errorf("blockedBy duplicating inherited context: %v", err)
	}
	mustPut(NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "A", Context: []string{}, BlockedBy: []string{"dang/other"}})
	if _, err := put(NoteInput{ID: "dagger/engine/a", Kind: "TASK", Text: "A", Context: []string{"dang/other"}}); err == nil || !strings.Contains(err.Error(), "already in blockedBy") {
		t.Errorf("context duplicating inherited blockedBy: %v", err)
	}

	// QUESTION may have context, and answering it produces a DECISION with empty context.
	mustPut(NoteInput{ID: "dagger/engine/a/q", Kind: "QUESTION", Text: "Q?", Context: []string{"dagger/engine/b"}})
	_, d, err := s.AnswerNote(ctx, "dagger/engine/a/q", "Yes")
	if err != nil || len(d.Context) != 0 {
		t.Fatalf("answered decision context = %v, err = %v", d.Context, err)
	}
}

func TestLegacyDBContextMigration(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	// Create a legacy notes table without the context column.
	const legacyNotes = `
CREATE TABLE notes (
	id          TEXT PRIMARY KEY,
	rev         INTEGER NOT NULL,
	kind        TEXT NOT NULL,
	text        TEXT NOT NULL,
	by          TEXT NOT NULL,
	status      TEXT NOT NULL,
	evidence    TEXT NOT NULL DEFAULT '[]',
	options     TEXT NOT NULL DEFAULT '[]',
	recommended TEXT NOT NULL DEFAULT '',
	design      INTEGER NOT NULL DEFAULT 0,
	labels      TEXT NOT NULL DEFAULT '[]',
	agent       TEXT NOT NULL DEFAULT '',
	created_at  TEXT NOT NULL,
	updated_at  TEXT NOT NULL,
	blocking    INTEGER NOT NULL DEFAULT 0,
	blocked_by  TEXT NOT NULL DEFAULT '[]',
	images      TEXT NOT NULL DEFAULT 'null',
	files       TEXT NOT NULL DEFAULT 'null'
);
CREATE TABLE note_revisions (
	seq    INTEGER PRIMARY KEY AUTOINCREMENT,
	id     TEXT NOT NULL,
	rev    INTEGER NOT NULL,
	record TEXT NOT NULL,
	at     TEXT NOT NULL
);`
	if _, err := db.ExecContext(ctx, legacyNotes); err != nil {
		t.Fatal(err)
	}
	ts := now()
	if _, err := db.ExecContext(ctx, `INSERT INTO notes(id,rev,kind,text,by,status,created_at,updated_at) VALUES ('legacy/task',1,'TASK','Legacy work','USER','OPEN',?1,?1)`, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO note_revisions(id,rev,record,at) VALUES ('legacy/task',1,'{"id":"legacy/task","rev":1,"kind":"TASK","text":"Legacy work","by":"USER","status":"OPEN","evidence":[],"options":[],"labels":[],"blockedBy":[]}',?1)`, ts); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening via OpenStore runs additive migrations cleanly.
	s, err := OpenStore(path)
	if err != nil {
		t.Fatalf("OpenStore legacy db: %v", err)
	}
	defer s.Close()

	n, hist, err := s.Note(ctx, "legacy/task")
	if err != nil || n.Context == nil || len(n.Context) != 0 || len(hist) != 1 || hist[0].Context == nil {
		t.Fatalf("migrated legacy note: %+v hist=%+v err=%v", n, hist, err)
	}
	if _, err := s.PutNote(ctx, NoteInput{ID: "peer/dec", Kind: "DECISION", By: "USER", Text: "Peer contract"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutNote(ctx, NoteInput{ID: "legacy/task", Kind: "TASK", Text: "Legacy work", Context: []string{"peer"}}); err != nil {
		t.Fatal(err)
	}
	if b, err := s.Brief(ctx, BriefQuery{Scope: "legacy/task", Decisions: true}); err != nil || !strings.Contains(b, "/peer/dec  Peer contract") {
		t.Fatalf("brief after migration (%v):\n%s", err, b)
	}
}
