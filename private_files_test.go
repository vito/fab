package fab

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestRevisionFiles(t *testing.T) {
	s := openTestStore(t)
	ctx := t.Context()
	h := Handler(s, &Runner{Store: s})
	upload := func(key string, data []byte, want int) Note {
		t.Helper()
		req := httptest.NewRequest("POST", "/v1/note-uploads/"+key, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/octet-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: %d: %s", key, w.Code, w.Body)
		}
		var saved struct{ Note Note }
		if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
			t.Fatal(err)
		}
		return saved.Note
	}
	chunks := func(want int) {
		t.Helper()
		var count int
		if err := s.db.QueryRow(`SELECT count(*) FROM private_file_chunks`).Scan(&count); err != nil || count != want {
			t.Fatalf("chunks = %d, want %d: %v", count, want, err)
		}
	}
	manifest := func(id, name string, size int, data []byte) []byte {
		return fmt.Appendf(nil, `{"note":{"id":%q,"kind":"TASK","text":"Output"},"files":[{"size":%d,"name":%q,"caption":"first"}]}`+"\n%s", id, size, name, data)
	}
	for _, bad := range [][]byte{
		manifest("a", "../name", 0, nil), manifest("a", "a\rb", 0, nil),
		manifest("a", "a", 1, nil), manifest("a", "a", maxFileSize+1, nil),
		manifest("a", "a", 0, []byte("extra")), manifest("INVALID", "a", 0, nil),
		[]byte(`{"note":{"id":"a","kind":"RESULT","text":"no task"},"files":[{"name":"bad","size":1}]}` + "\nx"),
	} {
		upload("same", bad, 400)
	}
	chunks(0)
	data := bytes.Repeat([]byte("\x00\xff"), chunkSize+1)
	name := `résumé "one".bin`
	body := manifest("a", name, len(data), data)
	// Storage failure after two chunks must not spend the nonce or publish anything.
	if _, err := s.db.Exec(`CREATE TRIGGER fail_chunk BEFORE INSERT ON private_file_chunks WHEN new.part=2 BEGIN SELECT raise(ABORT,'full'); END`); err != nil {
		t.Fatal(err)
	}
	upload("same", body, 500)
	chunks(0)
	if _, err := s.db.Exec(`DROP TRIGGER fail_chunk`); err != nil {
		t.Fatal(err)
	}
	first := upload("same", body, 201)
	if first.Rev != 1 || len(first.Files) != 1 || first.Files[0].SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) || first.Files[0].Caption != "first" {
		t.Fatal(first)
	}
	chunks(3)
	upload("other", manifest("b", "same.bin", len(data), data), 201)
	chunks(3)
	preserved, err := s.PutNote(ctx, NoteInput{ID: "a", Kind: "TASK", Text: "edit"})
	if err != nil || !slices.Equal(first.Files, preserved.Files) {
		t.Fatal(preserved, err)
	}
	img := screenshot(t, 3)
	mixed := fmt.Appendf(nil, `{"note":{"id":"a","kind":"TASK","text":"replace"},"files":[{"name":%q,"size":0},{"name":"index.html","size":6}],"previews":[{"type":"image/png","size":%d,"caption":"shot"}]}`+"\n<html>%s", name, len(img.Data), img.Data)
	v3 := upload("new", mixed, 201)
	if len(v3.Images) != 1 || v3.Images[0].Caption != "shot" || len(v3.Files) != 2 || !strings.HasPrefix(v3.Files[1].Type, "text/html") {
		t.Fatal(v3)
	}
	chunks(5)
	cleared := upload("clear", []byte(`{"note":{"id":"a","kind":"TASK","text":"clear"},"files":[]}`+"\n"), 201)
	if len(cleared.Files) != 0 || !slices.Equal(cleared.Images, v3.Images) {
		t.Fatal(cleared)
	}
	if got := upload("same", body, 201); got.Rev != 1 {
		t.Fatal(got)
	}
	upload("same", manifest("a", "changed", len(data), data), 400)
	changed := bytes.Clone(body)
	changed[len(changed)-1]++
	upload("same", changed, 400)
	head, hist, err := s.Note(ctx, "a")
	if err != nil || head.Rev != 4 || len(hist) != 4 {
		t.Fatal(head, err)
	}
	get := func(path string, status int, filename string, want []byte) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/note-files/"+path, nil))
		if w.Code != status {
			t.Fatal(path, w.Code)
		}
		if status == 200 {
			disp, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
			if err != nil || disp != "attachment" || params["filename"] != filename || !bytes.Equal(w.Body.Bytes(), want) || w.Header().Get("Content-Type") != "application/octet-stream" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatal(path, w.Header(), w.Body.Len(), err)
			}
		}
	}
	pin := hist[0].Citation + "/1"
	get(pin, http.StatusOK, name, data)
	get(hist[2].Citation+"/1", 200, name, nil)
	get(hist[2].Citation+"/2", 200, "index.html", []byte("<html>"))
	get(hist[3].Citation+"/1", 404, "", nil)
	get(hist[0].Citation+"/0", 400, "", nil)
	get(hist[0].Citation+"/2", 404, "", nil)
	get(strings.Replace(pin, "@1", "@3", 1), 404, "", nil)
	for _, id := range []string{"a", "b"} {
		if _, err := s.db.Exec(`DELETE FROM notes WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`DELETE FROM note_revisions WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
		if id == "a" {
			chunks(3)
			b, _, err := s.Note(ctx, "b")
			if err != nil {
				t.Fatal(err)
			}
			get(b.Citation+"/1", 200, "same.bin", data)
		}
	}
	chunks(0)
	upload("same", body, 400)
	upload("reused", manifest("a", name, 0, nil), 201)
	get(pin, 404, "", nil)
}
