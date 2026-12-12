package fab

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"
)

// A builder's screenshot, carried by fab: uploaded by path, read back as
// it was, replaced by a later upload; anything but a plain relative path
// to an image of its kind, or too big, is refused.
func TestAttachments(t *testing.T) {
	srv, r, _ := apiServerWith(t)
	r.AttachmentsDir = t.TempDir()
	var created struct{ Workstream Workstream }
	call(t, srv, "POST", "/v1/workstreams", map[string]string{"title": "Shots", "repo": "vito/fab"}, 201, &created)
	ws := created.Workstream.ID

	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 100)...)
	put := func(p string, data []byte, want int) {
		t.Helper()
		call(t, srv, "POST", "/v1/workstreams/"+ws+"/attachments", map[string]string{"path": p, "data": base64.StdEncoding.EncodeToString(data)}, want, nil)
	}
	var a Attachment
	call(t, srv, "POST", "/v1/workstreams/"+ws+"/attachments", map[string]string{"path": "tmp/browser/R1/after.png", "data": base64.StdEncoding.EncodeToString(png)}, 201, &a)
	if a.Path != "tmp/browser/R1/after.png" || a.Type != "image/png" || a.Size != len(png) || len(a.SHA256) != 64 {
		t.Fatalf("attachment %+v", a)
	}
	get := func(p string) (int, string, []byte) {
		resp, err := http.Get(srv.URL + "/v1/workstreams/" + ws + "/attachments?path=" + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Type"), b
	}
	if code, typ, b := get("tmp/browser/R1/after.png"); code != 200 || typ != "image/png" || !bytes.Equal(b, png) {
		t.Fatalf("GET: %d %s %d bytes", code, typ, len(b))
	}
	// A later round's screenshot replaces it.
	png2 := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{2}, 50)...)
	put("tmp/browser/R1/after.png", png2, 201)
	if _, _, b := get("tmp/browser/R1/after.png"); !bytes.Equal(b, png2) {
		t.Errorf("not replaced")
	}

	put("../fab.db.png", png, 400)
	put("/etc/x.png", png, 400)
	put("a/./b.png", png, 400)
	put(".hidden.png", png, 400)
	put("notes.txt", []byte("hello"), 400)
	// Not a PNG; a PNG named .jpg; too big.
	put("fake.png", []byte("<html><script>x</script></html>"), 400)
	put("shot.jpg", png, 400)
	put("big.png", append(png, make([]byte, MaxAttachmentSize)...), 400)
	call(t, srv, "POST", "/v1/workstreams/nope/attachments", map[string]string{"path": "a.png", "data": base64.StdEncoding.EncodeToString(png)}, 404, nil)
	if code, _, _ := get("missing.png"); code != 404 {
		t.Errorf("GET missing: %d", code)
	}
	if code, _, _ := get("..%2Ffab.db"); code != 400 {
		t.Errorf("GET traversal: %d", code)
	}
	// Writes are JSON, as every write to fab.
	resp, _ := http.Post(srv.URL+"/v1/workstreams/"+ws+"/attachments", "image/png", strings.NewReader(string(png)))
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("raw upload: %s", resp.Status)
	}
	resp.Body.Close()
}
