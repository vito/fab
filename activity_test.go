package fab

import (
	"net/http/httptest"
	"testing"
)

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
