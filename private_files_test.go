package fab

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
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
	blobs := func(want int) {
		t.Helper()
		entries, err := os.ReadDir(s.blobs.dir)
		if err != nil || len(entries) != want {
			t.Fatalf("blobs = %v, want %d: %v", entries, want, err)
		}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil || info.Mode().Perm() != 0600 || len(e.Name()) != 64 {
				t.Fatal(e, info, err)
			}
		}
	}
	manifest := func(id, name string, size int, data []byte) []byte {
		return fmt.Appendf(nil, `{"note":{"id":%q,"kind":"TASK","text":"Output"},"files":[{"size":%d,"name":%q,"caption":"first"}]}`+"\n%s", id, size, name, data)
	}
	for _, bad := range [][]byte{
		[]byte(`{"note":{"id":"a","kind":"TASK","text":"missing"},"files":[{"name":"a"}]}` + "\n"),
		[]byte(`{"note":{"id":"a","kind":"TASK","text":"null"},"files":[{"name":"a","size":null}]}` + "\n"),
		manifest("a", "../name", 0, nil), manifest("a", "a\rb", 0, nil),
		manifest("a", "a", 1, nil), manifest("a", "a", maxFileSize+1, nil),
		manifest("a", "a", 0, []byte("extra")), manifest("INVALID", "a", 0, nil),
		[]byte(`{"note":{"id":"a","kind":"RESULT","text":"no task"},"files":[{"name":"bad","size":1}]}` + "\nx"),
	} {
		upload("same", bad, 400)
	}
	blobs(0)
	data := bytes.Repeat([]byte("\x00\xff"), 1<<20+1)
	name := `résumé "one".bin`
	body := manifest("a", name, len(data), data)
	// A failed directory sync after rename leaves only an orphan.
	dir := s.blobs.dir
	s.blobs.dir = filepath.Join(dir, "gone")
	upload("same", body, 500)
	upload("same", body, 500)
	s.blobs.dir = dir
	blobs(1)
	if _, err := s.db.Exec(`CREATE TRIGGER fail_note BEFORE INSERT ON note_requests BEGIN SELECT raise(ABORT,"full"); END`); err != nil {
		t.Fatal(err)
	}
	upload("same", body, 500)
	blobs(1)
	if _, err := s.db.Exec(`DROP TRIGGER fail_note`); err != nil {
		t.Fatal(err)
	}
	first := upload("same", body, 201)
	if first.Rev != 1 || len(first.Files) != 1 || first.Files[0].SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) || first.Files[0].Caption != "first" {
		t.Fatal(first)
	}
	blobs(1)
	upload("other", manifest("b", "report%20result.csv", len(data), data), 201)
	blobs(1)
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
	blobs(3)
	cleared := upload("clear", []byte(`{"note":{"id":"a","kind":"TASK","text":"clear"},"files":[]}`+"\n"), 201)
	if len(cleared.Files) != 0 || !slices.Equal(cleared.Images, v3.Images) {
		t.Fatal(cleared)
	}
	preview, err := (&Runner{Store: s}).PreviewDelete(ctx, "note", "a")
	if err != nil || preview.Counts.PrivateRefs != 4 || preview.Counts.Files != 0 {
		t.Fatal(preview.Counts, err)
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
	if err := s.PruneNoteFiles(); err != nil {
		t.Fatal(err)
	}
	blobs(3)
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
		if err := s.PruneNoteFiles(); err != nil {
			t.Fatal(err)
		}
		if id == "a" {
			blobs(1)
			b, _, err := s.Note(ctx, "b")
			if err != nil {
				t.Fatal(err)
			}
			get(b.Citation+"/1", 200, "report%20result.csv", data)
		}
	}
	blobs(0)
	upload("same", body, 400)
	upload("reused", manifest("a", name, 0, nil), 201)
	get(pin, 404, "", nil)
}

func TestFinalBlobWriteFailure(t *testing.T) {
	// The file limit and signal disposition are process-wide.
	if os.Getenv("FAB_TEST_FSIZE") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestFinalBlobWriteFailure$")
		cmd.Env = append(os.Environ(), "FAB_TEST_FSIZE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	s := openTestStore(t)
	ctx := t.Context()
	f, err := os.CreateTemp(t.TempDir(), "spool")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data := strings.Repeat("x", 2<<20)
	body := `{"note":{"id":"limit","kind":"TASK","text":"output"},"files":[{"name":"large","size":2097152}]}` + "\n" + data
	in, err := readFileBatch(strings.NewReader(body), f)
	if err != nil {
		t.Fatal(err)
	}
	in.nonce = "limit"
	// Fail on the last 1 MiB buffer, after the whole input was read.
	signal.Ignore(syscall.SIGXFSZ)
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	limit := old
	limit.Cur = 1 << 20
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	_, writeErr := s.PutNote(ctx, in)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(writeErr, syscall.EFBIG) {
		t.Fatalf("expected file size limit error, got %v", writeErr)
	}
	if _, _, err := s.Note(ctx, "limit"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(s.blobs.dir); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	n, err := s.PutNote(ctx, in)
	if err != nil || n.Rev != 1 || len(n.Files) != 1 {
		t.Fatal(n, err)
	}
	if got, err := os.ReadFile(filepath.Join(s.blobs.dir, n.Files[0].SHA256)); err != nil || string(got) != data {
		t.Fatal(len(got), err)
	}
}

func TestBlobFailureAndRestart(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "fab.db")
	open := func() *Store {
		t.Helper()
		s, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	ctx := t.Context()
	body := `{"note":{"id":"test","kind":"TASK","text":"two"},"files":[{"name":"a","size":1},{"name":"b","size":1}]}` + "\nab"
	put := func() (Note, error) {
		t.Helper()
		f, err := os.CreateTemp(t.TempDir(), "spool")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		in, err := readFileBatch(strings.NewReader(body), f)
		if err != nil {
			t.Fatal(err)
		}
		in.nonce = "batch"
		return s.PutNote(ctx, in)
	}
	first := filepath.Join(home, "blobs", fmt.Sprintf("%x", sha256.Sum256([]byte("a"))))
	second := filepath.Join(home, "blobs", fmt.Sprintf("%x", sha256.Sum256([]byte("b"))))
	// A corrupt orphan at the second key must not turn into a reference.
	if err := os.WriteFile(second, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := put(); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(first); err != nil || string(data) != "a" {
		t.Fatal(data, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash before another rename, too.
	if err := os.WriteFile(first+".123abc.tmp", []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	s = open()
	if _, _, err := s.Note(ctx, "test"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.PruneNoteFiles(); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(s.blobs.dir); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	if n, err := put(); err != nil || n.Rev != 1 {
		t.Fatal(n, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Simulate an incomplete restore. A matching receipt alone isn't
	// enough: replay must make the original download usable again.
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	s = open()
	defer s.Close()
	if err := s.PruneNoteFiles(); err != nil {
		t.Fatal(err)
	}
	if n, err := put(); err != nil || n.Rev != 1 || len(n.Files) != 2 {
		t.Fatal(n, err)
	}
	n, hist, err := s.Note(ctx, "test")
	if err != nil || len(hist) != 1 {
		t.Fatal(hist, err)
	}
	w := httptest.NewRecorder()
	Handler(s, &Runner{Store: s}).ServeHTTP(w, httptest.NewRequest("GET", "/v1/note-files/"+n.Citation+"/2", nil))
	if w.Code != 200 || w.Body.String() != "b" {
		t.Fatal(w.Code, w.Body)
	}
}
