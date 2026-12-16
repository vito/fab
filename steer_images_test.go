package fab

import (
	"bytes"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// The fake session's machine, like an older held factory, doesn't
// advertise image steers. Once released, the next session can take one.
func TestSteerImagesFromReleasedSession(t *testing.T) {
	agents := &DemoAgents{}
	e := newFakeGQL(t, DemoFactory{Agents: agents, MergeAfter: time.Hour})
	r, ctx := newTestRunner(t, e)
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w, err := r.Create(ctx, Workstream{Title: "Views", Repo: "o/r"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "gate question", func() bool { qs, _ := r.Store.Questions(ctx, w.ID, true); return len(qs) == 1 })
	id, err := r.Store.accept(ctx, "", "review", "", false, screenshot(t, 2))
	if err != nil {
		t.Fatal(err)
	}
	thread, err := r.Store.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	refs := thread.replay()[0].Images
	if _, err := r.steer(ctx, w.ID, "compare", id, 1, refs); err == nil || !strings.Contains(err.Error(), "upgrade") {
		t.Fatal("expected refusal for a held legacy factory", err)
	}
	if _, err := r.Answer(ctx, w.ID+":Q-1", "B"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "released after delivery", func() bool { return phaseOf(t, r, w.ID) == "deliver" && !e.Held(w.ID) })
	if _, err := r.steer(ctx, w.ID, "compare", id, 1, refs); err != nil {
		t.Fatal(err)
	}
	eventually(t, "replacement builder received one image steer", func() bool {
		all, _ := r.Store.Agents(ctx, w.ID)
		for _, a := range all {
			if a.Role == "builder" {
				conv, _ := agents.Conversation(ctx, a.Handle)
				last := conv.Messages[len(conv.Messages)-1]
				if last.Text == "compare" && slices.Equal(last.Images, refs) {
					return e.count(&e.opened, w.ID) == 2 && e.stepsIn(w.ID, "steer") == 1
				}
			}
		}
		return false
	})
}

func TestConversationSteerImages(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	agents := &DemoAgents{Settle: time.Hour}
	r := &Runner{Store: s, Factory: DemoFactory{Agents: agents}, Sessions: NoSessions{}}
	srv := httptest.NewServer(Handler(s, r))
	defer srv.Close()
	const ws = "views"
	if _, err := r.Create(ctx, Workstream{ID: ws, Title: "Views", Repo: "vito/fab"}); err != nil {
		t.Fatal(err)
	}
	drain := func() {
		t.Helper()
		if err := r.Drain(ctx, ws); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	_, state, err := s.Workstream(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	h := State(state).Agents()[0].Handle
	if st, _ := agents.State(ctx, h); st != "RUNNING" {
		t.Fatal(st)
	}
	before, _ := agents.Conversation(ctx, h)
	upload := func(images ...ImageUpload) (string, []ImageRef) {
		t.Helper()
		id, err := s.accept(ctx, "", "review", "", false, images...)
		if err != nil {
			t.Fatal(err)
		}
		thread, err := s.thread(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return id, thread.replay()[0].Images
	}
	shots := []ImageUpload{screenshot(t, 2), screenshot(t, 3), screenshot(t, 4), screenshot(t, 5)}
	id, refs := upload(shots...)
	_, unrelated := upload(screenshot(t, 6))
	slices.Reverse(refs)
	for i, caption := range []string{"Collapsed trace", "Expanded trace", "Outer debug view", "Inner debug view"} {
		refs[i].Caption = caption
	}
	const text = "Compare in this order"
	post := func(source string, turn int, images []ImageRef, status int) {
		t.Helper()
		call(t, srv, "POST", "/v1/workstreams/views/steer/images", map[string]any{
			"text": text, "conversation": source, "turn": turn, "images": images,
		}, status, nil)
	}
	post("", 1, refs, 400)
	post(id, 2, refs, 409)
	post(id, 1, nil, 400)
	post(id, 1, slices.Repeat(refs, 5), 400)
	for _, invalid := range []ImageRef{unrelated[0], {ID: "missing"}, {ID: refs[0].ID, Type: "image/jpeg"}, {ID: refs[1].ID, Caption: strings.Repeat("x", 513)}} {
		post(id, 1, []ImageRef{refs[0], invalid}, 400)
	}
	if events, err := s.PendingEvents(ctx, ws); err != nil || len(events) != 0 {
		t.Fatal("invalid steer enqueued", events, err)
	}
	in := slices.Clone(refs)
	for i := range in {
		in[i].Type = "" // the server, not the chief, supplies the MIME type
	}
	post(id, 1, in, 202)
	// Delete before the factory can step. The event alone must pin the bytes.
	if _, err := s.db.Exec(`DELETE FROM conversation_turns WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	drain()
	after, _ := agents.Conversation(ctx, h)
	if len(after.Messages) != len(before.Messages)+1 {
		t.Fatal("expected a single new message", after.Messages)
	}
	last := after.Messages[len(before.Messages)]
	if last.Text != text || !slices.Equal(last.Images, refs) {
		t.Fatal(last)
	}
	w, state, err := s.Workstream(ctx, ws)
	if err != nil || !slices.Equal(w.Images, refs) || bytes.Contains(state, []byte("iVBOR")) {
		t.Fatal(w, err)
	}
	for i, ref := range w.Images {
		rec := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/images/"+ref.ID, nil))
		if !bytes.Equal(rec.Body.Bytes(), shots[len(shots)-1-i].Data) {
			t.Fatal("missing or wrong image", ref)
		}
	}
	if n, history, err := s.Note(ctx, ws); err != nil || len(history) != 1 || len(n.Images) != 0 {
		t.Fatal("steer changed the TASK", n, err)
	}
	if _, err := r.Steer(ctx, ws, "text only"); err != nil {
		t.Fatal(err)
	}
	drain()
	after, _ = agents.Conversation(ctx, h)
	if got := after.Messages[len(after.Messages)-1]; got.Text != "text only" || len(got.Images) != 0 {
		t.Fatal(got)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM conversation_proposals`).Scan(&count); err != nil || count != 0 {
		t.Fatal("unexpected proposal", count, err)
	}
}
