package fab

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// testWeb stands in for a built UI (web/dist is built by fab-dev's
// webAssets, never committed): tests serve it unless the real one is
// there.
var testWeb = fstest.MapFS{
	"index.html": {Data: []byte(`<!doctype html><html><head><meta name="fab-cursor" content=""><link rel="stylesheet" href="/static/app.css"><script src="/static/boot.js"></script></head><body><script src="/static/app.js"></script></body></html>`)},
	"app.js":     {Data: []byte("// app")},
	"app.css":    {Data: []byte("/* app */")},
	"boot.js":    {Data: []byte("// boot")},
	"themes.js":  {Data: []byte("window.FAB_THEMES=[];")},
}

func init() {
	if _, err := fs.Stat(webDist, "index.html"); err != nil {
		webDist = testWeb
	}
}

// Every page is the one Elm application, which routes in the browser.
func TestUIPages(t *testing.T) {
	srv, _ := apiServer(t)
	index, err := fs.ReadFile(webDist, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/", "/conversations", "/conversations/chat-23", "/ws/anything", "/ws/fab/notes/dogfood", "/notes", "/notes?scope=fab", "/scopes", "/scopes?scope=fab", "/sessions", "/usage?ws=fab%2Fnotes", "/memory?label=repo:vito/fab", "/how-it-works", "/findings?scope=fab&q=tabs&all=1"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(b) != strings.Replace(string(index), `content=""`, `content="0"`, 1) {
			t.Errorf("GET %s: %s, want index.html", p, resp.Status)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("GET %s: Content-Type %q", p, ct)
		}
	}
	for _, p := range []string{"/static/app.js", "/static/app.css", "/static/boot.js", "/static/themes.js"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("GET %s: %s", p, resp.Status)
		}
	}
	resp, err := http.Get(srv.URL + "/static/nope.js")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("GET /static/nope.js: %s, want 404", resp.Status)
	}
}

// A fab built without its web assets says how to build them, and still
// serves its API.
func TestUIUnbuilt(t *testing.T) {
	mux := http.NewServeMux()
	webHandlers(mux, fstest.MapFS{".gitkeep": {}}, nil)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/ws/fab/x")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(b), "fab-dev web-assets") {
		t.Errorf("unbuilt UI: %s %q", resp.Status, b)
	}
}

// The embedded UI is web/dist, kept in git only as its placeholder.
func TestUIEmbedsDist(t *testing.T) {
	if _, err := fs.Stat(webFS, "web/dist/.gitkeep"); err != nil {
		t.Errorf("web/dist/.gitkeep: %v", err)
	}
}
