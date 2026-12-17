package fab

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestQuestionActivity(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	srv := httptest.NewServer(Handler(st, nil))
	defer srv.Close()
	read := func(count int) []activityEntry {
		t.Helper()
		var entries []activityEntry
		call(t, srv, "GET", "/v1/activity", nil, 200, &entries)
		if len(entries) != count {
			t.Fatalf("want %d activities, got %+v", count, entries)
		}
		return entries
	}
	w, ev, err := st.CreateWorkstream(ctx, Workstream{ID: "atlas/export", Title: "CSV export"})
	if err != nil {
		t.Fatal(err)
	}
	q := NoteInput{ID: w.ID + "/columns/format", Kind: "QUESTION", Text: "Which format?", Labels: []string{"branch:fab/atlas/export/1-csv"}}
	put := func() {
		t.Helper()
		if _, err := st.PutNote(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	put()
	read(0)
	blocking := true
	q.Blocking = &blocking
	put()
	first := read(1)[0]
	if first.Question != "builder" || first.Title != w.Title || first.ID != q.ID {
		t.Fatal(first)
	}
	q.Blocking, q.Text = nil, "CSV or TSV?"
	put()
	if edited := read(1)[0]; edited != first {
		t.Fatalf("edit moved arrival: %+v -> %+v", first, edited)
	}
	if _, _, err := st.AnswerNote(ctx, q.ID, "CSV"); err != nil {
		t.Fatal(err)
	}
	read(0)
	q.Blocking = &blocking
	put()
	if reopened := read(1)[0]; reopened.Key == first.Key || reopened.At <= first.At || reopened.Question != "builder" {
		t.Fatalf("want a new builder arrival after answer: %+v", reopened)
	}
	// A chief can reopen the path without supplying a branch. Its stored
	// labels still include the original one, but the ask isn't the builder's.
	if _, _, err := st.AnswerNote(ctx, q.ID, "CSV"); err != nil {
		t.Fatal(err)
	}
	q.Labels, q.KeepAgent = []string{}, true
	put()
	chief := read(1)[0]
	if chief.Question != "note" {
		t.Fatalf("inherited builder attribution: %+v", chief)
	}
	q.KeepAgent, q.Labels = false, []string{"branch:fab/atlas/export/2-tsv"}
	put()
	if edited := read(1)[0]; edited != chief {
		t.Fatalf("edit changed attribution: %+v", edited)
	}
	q.Status = "DROPPED"
	put()
	read(0)

	// Use the actual ledger writer: no transition is needed for an ask.
	step := func(questions ...QuestionSpec) {
		t.Helper()
		state, _ := json.Marshal(map[string]any{"workstream": map[string]string{"phase": "gate"}, "questions": questions})
		res := StepResult{State: State(state), Questions: questions}
		raw, _ := json.Marshal(res)
		if err := st.ApplyStep(ctx, ev, raw, res, nil); err != nil {
			t.Fatal(err)
		}
	}
	step(QuestionSpec{ID: "Q-1", Kind: "gate-cap"})
	gate := read(1)[0]
	if gate.Question != "gate-cap" || gate.ID != w.ID+":Q-1" || gate.Title != w.Title {
		t.Fatal(gate)
	}
	_, ev, err = st.AnswerQuestion(ctx, gate.ID, "Try again")
	if err != nil {
		t.Fatal(err)
	}
	read(0)
	step(QuestionSpec{ID: "Q-2", Kind: "gate-incomplete"})
	if err := st.AddFeed(ctx, w.ID, "transition", Transition{From: "build", To: "gate"}); err != nil {
		t.Fatal(err)
	}
	entries := read(2)
	if entries[0].To != "gate" || entries[1].Question != "factory" || entries[1].ID != w.ID+":Q-2" || entries[1].Key == gate.Key {
		t.Fatal(entries)
	}
	ev, err = st.AppendEvent(ctx, w.ID, map[string]any{"kind": "tick"})
	if err != nil {
		t.Fatal(err)
	}
	step() // closed without an answer
	if remaining := read(1)[0]; remaining != entries[0] {
		t.Fatal(remaining)
	}
}

func TestActivityEnclosingTask(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	srv := httptest.NewServer(Handler(st, nil))
	defer srv.Close()
	w, _, err := st.CreateWorkstream(ctx, Workstream{ID: "atlas/export", Title: "CSV export"})
	if err != nil {
		t.Fatal(err)
	}
	blocking := true
	branch := []string{"branch:fab/atlas/export/1-csv"}
	for _, n := range []NoteInput{
		{ID: w.ID + "/future", Kind: "TASK", Text: "Next project\nNot part of CSV export"},
		{ID: w.ID + "/future/api/shape", Kind: "QUESTION", Text: "Shape?", Blocking: &blocking, Labels: branch},
		{ID: w.ID + "/format", Kind: "QUESTION", Text: "Format?", Blocking: &blocking, Labels: branch, By: "USER"},
		{ID: w.ID + "/name", Kind: "QUESTION", Text: "Name?", Blocking: &blocking},
	} {
		if _, err := st.PutNote(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	var entries []activityEntry
	call(t, srv, "GET", "/v1/activity", nil, 200, &entries)
	if len(entries) != 3 {
		t.Fatal(entries)
	}
	for _, e := range entries {
		want := w.Title
		if e.ID == w.ID+"/future/api/shape" {
			want = "Next project"
		}
		if e.Question != "note" || e.Title != want {
			t.Errorf("want neutral question on %s, got %+v", want, e)
		}
	}
}

func TestRecentActivity(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	srv := httptest.NewServer(Handler(st, nil))
	defer srv.Close()
	read := func() []activityEntry {
		t.Helper()
		var entries []activityEntry
		call(t, srv, "GET", "/v1/activity", nil, 200, &entries)
		return entries
	}
	w, _, err := st.CreateWorkstream(ctx, Workstream{ID: "atlas/export", Title: "Export"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(kind, from, to string) {
		t.Helper()
		if err := st.AddFeed(ctx, w.ID, kind, Transition{From: from, To: to}); err != nil {
			t.Fatal(err)
		}
	}
	turnState := func(id, state string, demo bool) string {
		t.Helper()
		id, err := st.accept(ctx, id, "Compare layouts", "", demo)
		if err != nil {
			t.Fatal(err)
		}
		h, err := st.thread(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		x := h.latest()
		x.State = state
		if err := st.checkpoint(ctx, x); err != nil {
			t.Fatal(err)
		}
		return id
	}
	turnState("", "idle", true)
	turnState("", "paused", false)
	add("transition", "build", "build")
	add("agent.state", "running", "idle")
	if entries := read(); len(entries) != 0 {
		t.Fatal(entries)
	}
	id := turnState("", "idle", false)
	add("transition", "build", "gate")
	turnState(id, "failed", false)
	turnState(id, "interrupted", false)
	turnState(id, "waiting", false)
	if err := st.renameThread(ctx, id, "Layouts"); err != nil {
		t.Fatal(err)
	}
	// Proposal activity isn't another turn completion.
	if _, err := st.db.Exec(`UPDATE conversation_turns SET updated_at=? WHERE id=? AND turn=1`, now(), id); err != nil {
		t.Fatal(err)
	}
	entries := read()
	if len(entries) != 4 || entries[0].State != "interrupted" || entries[1].State != "failed" || entries[2].ID != w.ID ||
		entries[2].From != "build" || entries[2].To != "gate" || entries[3].State != "idle" || entries[3].ID != id || entries[3].Title != "Layouts" {
		t.Fatal(entries)
	}
	// A retry with a live holder reuses the turn number. Even if both
	// completions fall between polls, the new reply must get its own key.
	retryID := turnState("", "failed", false)
	failed := read()[0]
	h, err := st.thread(ctx, retryID)
	if err != nil {
		t.Fatal(err)
	}
	x := h.latest()
	if failed.State != "failed" || failed.At != x.LastFailedAt {
		t.Fatal(failed)
	}
	if err := st.retryTurn(ctx, x, true); err != nil {
		t.Fatal(err)
	}
	if entries := read(); len(entries) != 4 {
		t.Fatal(entries)
	}
	x.State = "idle"
	if err := st.checkpoint(ctx, x); err != nil {
		t.Fatal(err)
	}
	if reply := read()[0]; reply.ID != retryID || reply.State != "idle" || reply.Key == failed.Key {
		t.Fatal(reply)
	}
	for range activityLimit {
		add("transition", "gate", "build")
	}
	entries = read()
	if len(entries) != activityLimit || entries[activityLimit-1].To != "build" || entries[0].Key == entries[1].Key {
		t.Fatal(entries)
	}
}
