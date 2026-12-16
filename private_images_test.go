package fab

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func screenshot(t *testing.T, width int) ImageUpload {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, width, 2))); err != nil {
		t.Fatal(err)
	}
	return ImageUpload{Data: b.Bytes(), Type: "image/png", Caption: "chat"}
}

func TestPrivateTaskImages(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	u := screenshot(t, 2)
	id, err := s.accept(ctx, "", "this layout", "", false, u, screenshot(t, 3))
	if err != nil {
		t.Fatal(err)
	}
	thread, err := s.thread(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	refs := thread.replay()[0].Images
	if !slices.Equal(thread.detail().Messages[0].Images, refs) || len(refs) != 2 {
		t.Fatal(refs)
	}
	refs[0].Caption = "Reviewed layout"
	req := proposalRequest{Turn: 1, Note: NoteInput{ID: "layout", Kind: "TASK", Text: "Layout", Images: refs}}
	for _, action := range []string{"propose", "edit", "accept"} {
		if action == "edit" {
			req.Note.Images = refs[:1]
		}
		if action == "accept" {
			req.Note.Images = nil
		}
		p, err := (&Runner{Store: s}).changeProposal(ctx, id, action, req)
		if err != nil {
			t.Fatal(err)
		}
		req.Version = p.Version
	}
	// Erase both conversation roots before adoption. The accepted copy
	// must not depend on the source, even while no session exists.
	for _, stmt := range []string{"DELETE FROM conversation_proposals", "DELETE FROM conversation_turns"} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.CreateWorkstream(ctx, Workstream{ID: "layout", Title: "Layout", Repo: "vito/fab"}); err != nil {
		t.Fatal(err)
	}
	w, state, err := s.Workstream(ctx, "layout")
	if err != nil || !slices.Equal(w.Images, refs[:1]) || !bytes.Contains(state, []byte(refs[0].ID)) {
		t.Fatal(w, err)
	}
	for i, ref := range refs {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/v1/images/"+ref.ID, nil)
		Handler(s, &Runner{Store: s}).ServeHTTP(rec, req)
		if i == 0 && (!bytes.Equal(rec.Body.Bytes(), u.Data) || rec.Header().Get("X-Content-Type-Options") != "nosniff") || i == 1 && rec.Code != 404 {
			t.Fatal(i, rec.Code)
		}
	}
}

func TestDirectNoteImageSources(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	srv := httptest.NewServer(Handler(s, &Runner{Store: s}))
	defer srv.Close()
	upload := func(width int) (string, ImageRef) {
		t.Helper()
		id, err := s.accept(ctx, "", "review", "", false, screenshot(t, width))
		if err != nil {
			t.Fatal(err)
		}
		thread, err := s.thread(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return id, thread.replay()[0].Images[0]
	}
	first, trace := upload(2)
	second, tooltip := upload(3)
	_, unrelated := upload(4)
	trace.Caption, tooltip.Caption = "Full trace", "Waiting tooltip"
	post := func(source string, turn int, text string, refs []ImageRef, status int) {
		t.Helper()
		in := NoteInput{ID: "views", Kind: "TASK", Text: text, Conversation: source, Turn: turn, Images: refs}
		call(t, srv, "POST", "/v1/notes", in, status, nil)
	}
	post(first, 1, "bad create", []ImageRef{trace, unrelated}, 400)
	post(first, 1, "initial", []ImageRef{trace}, 201)
	// The current revision alone authorizes the first image now.
	if _, err := s.db.Exec(`DELETE FROM conversation_turns WHERE id=?`, first); err != nil {
		t.Fatal(err)
	}
	both := []ImageRef{trace, tooltip}
	post("", 0, "unbound", both, 400)
	post(second, 2, "wrong turn", both, 409)
	post(second, 1, "too many", slices.Repeat(both, 9), 400)
	for _, bad := range []ImageRef{unrelated, {ID: "missing"}, {ID: tooltip.ID, Type: "image/jpeg"}, {ID: tooltip.ID, Caption: strings.Repeat("x", 513)}} {
		post(second, 1, "bad revision", []ImageRef{tooltip, bad}, 400)
	}
	post(second, 1, "expanded", both, 201)
	post(second, 1, "text only", nil, 201)
	post(second, 1, "clear", []ImageRef{}, 201)
	post(second, 1, "history is not the current note", both, 400)
	current, history, err := s.Note(ctx, "views")
	if err != nil || current.Rev != 4 || current.Text != "clear" || len(current.Images) != 0 || len(history) != 4 {
		t.Fatal(current, history, err)
	}
	for i, want := range [][]ImageRef{{trace}, both, both, nil} {
		if !slices.Equal(history[i].Images, want) {
			t.Fatalf("rev %d: got %v, want %v", i+1, history[i].Images, want)
		}
	}
}

func TestPrivateQuestionRevisions(t *testing.T) {
	ctx, s := t.Context(), openTestStore(t)
	yes := true
	if _, err := s.PutNote(ctx, NoteInput{ID: "ui", Kind: "TASK", Text: "UI"}); err != nil {
		t.Fatal(err)
	}
	in := NoteInput{ID: "ui/preview", Kind: "QUESTION", Text: "Choose", Blocking: &yes}
	for i := 1; i <= 16; i++ {
		in.Uploads = append(in.Uploads, screenshot(t, i))
	}
	for _, bad := range []ImageUpload{{Type: "image/png", Data: []byte("<html>")}, {Type: "image/png", Data: make([]byte, MaxAttachmentSize+1)}} {
		broken := in
		broken.Uploads = append(slices.Clone(in.Uploads[:15]), bad)
		if _, err := s.PutNote(ctx, broken); err == nil {
			t.Fatal("accepted bad upload")
		}
		if _, _, err := s.Note(ctx, in.ID); err == nil {
			t.Fatal("partial question")
		}
	}
	first, err := s.PutNote(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	in.Uploads = []ImageUpload{screenshot(t, 5)}
	in.Uploads[0].Caption = "second"
	second, err := s.PutNote(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if second.Images[0].ID != first.Images[4].ID {
		t.Fatal("stored same pixels twice")
	}
	if _, _, err = s.AnswerNote(ctx, in.ID, "Yes"); err != nil {
		t.Fatal(err)
	}
	n, h, err := s.Note(ctx, in.ID)
	if err != nil || len(h) != 3 || !slices.Equal(h[0].Images, first.Images) || !slices.Equal(h[1].Images, second.Images) || !slices.Equal(n.Images, second.Images) {
		t.Fatal(h, err)
	}
	body, _ := json.Marshal(h)
	if strings.Contains(string(body), "iVBOR") {
		t.Fatal("bytes in note")
	}
	r := Runner{Store: s}
	if err := r.MoveScope(ctx, "ui", "review"); err != nil {
		t.Fatal(err)
	}
	moved, history, err := s.Note(ctx, "review/preview")
	if err != nil || !slices.Equal(moved.Images, second.Images) || !slices.Equal(history[0].Images, first.Images) {
		t.Fatal("lost images during move", err)
	}
	preview, err := r.PreviewDelete(ctx, "note", moved.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Delete(ctx, "note", moved.ID, DeleteOptions{Token: preview.Token}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM private_images`).Scan(&count); err != nil || count != 0 {
		t.Fatal("orphaned images after deleting history", count, err)
	}
}
