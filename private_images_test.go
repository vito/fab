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
