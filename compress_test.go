package fab

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// fetchRaw returns a response as sent: Go's own transport asks for gzip and
// undoes it unless told not to.
func fetchRaw(t *testing.T, method, url string, header ...string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := (&http.Transport{DisableCompression: true, DisableKeepAlives: true}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	b, err = io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// What a gzipped response unpacks to, its status included, is what a client
// that doesn't accept gzip gets.
func TestCompressText(t *testing.T) {
	srv, _ := apiServer(t)
	for path, status := range map[string]int{
		"/": 200, "/static/app.js": 200, "/static/app.css": 200, "/static/nope.js": 404,
		"/v1/models": 200, "/v1/brief": 200, "/v1/workstreams/nope": 404, "/v1/events?since=x": 400,
	} {
		plain, want := fetchRaw(t, "GET", srv.URL+path)
		zipped, b := fetchRaw(t, "GET", srv.URL+path, "Accept-Encoding", "br, gzip")
		if plain.StatusCode != status || zipped.StatusCode != status {
			t.Errorf("%s: %s, gzipped %s, want %d", path, plain.Status, zipped.Status, status)
		}
		if plain.Header.Get("Content-Encoding") != "" || zipped.Header.Get("Content-Encoding") != "gzip" {
			t.Errorf("%s: encodings %q, %q", path, plain.Header.Get("Content-Encoding"), zipped.Header.Get("Content-Encoding"))
			continue
		}
		if got := gunzip(t, b); !bytes.Equal(got, want) {
			t.Errorf("%s: gzipped %q, want %q", path, got, want)
		}
		for _, resp := range []*http.Response{plain, zipped} {
			if resp.Header.Get("Vary") != "Accept-Encoding" {
				t.Errorf("%s: Vary %q", path, resp.Header.Get("Vary"))
			}
		}
		if resp, b := fetchRaw(t, "GET", srv.URL+path, "Accept-Encoding", "gzip;q=0, identity"); resp.Header.Get("Content-Encoding") != "" || !bytes.Equal(b, want) {
			t.Errorf("%s: gzip refused, got %q %q", path, resp.Header.Get("Content-Encoding"), b)
		}
	}
}

func TestCompressPassesThrough(t *testing.T) {
	const body = "already compressed, or not text"
	srv := httptest.NewServer(compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", r.URL.Query().Get("type"))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		io.WriteString(w, body)
	})))
	defer srv.Close()
	for _, typ := range []string{"image/png", "font/woff2", "application/octet-stream", "text/event-stream; charset=utf-8"} {
		resp, b := fetchRaw(t, "GET", srv.URL+"?type="+url.QueryEscape(typ), "Accept-Encoding", "gzip")
		if resp.Header.Get("Content-Encoding") != "" || resp.ContentLength != int64(len(body)) || string(b) != body {
			t.Errorf("%s: %v %q", typ, resp.Header, b)
		}
	}
}

// An aborted response must not read as a complete one.
func TestCompressAbort(t *testing.T) {
	srv := httptest.NewServer(compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "half")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})))
	defer srv.Close()
	resp, err := http.Get(srv.URL) // gunzips
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, err := io.ReadAll(resp.Body); string(b) != "half" || err == nil {
		t.Errorf("read %q, %v; want half and an error", b, err)
	}
}

func TestStaticRevalidates(t *testing.T) {
	web := fstest.MapFS{
		"app.js":      {Data: []byte(strings.Repeat("old();", 1000))},
		"inter.woff2": {Data: []byte("a font")},
	}
	mux := http.NewServeMux()
	webHandlers(mux, web, nil)
	srv := httptest.NewServer(compress(mux))
	defer srv.Close()
	for _, accept := range []string{"gzip", "identity"} {
		for _, name := range []string{"app.js", "inter.woff2"} {
			asset := srv.URL + "/static/" + name
			first, _ := fetchRaw(t, "GET", asset, "Accept-Encoding", accept)
			tag := first.Header.Get("ETag")
			if first.StatusCode != 200 || tag == "" || first.Header.Get("Cache-Control") != "no-cache" {
				t.Fatalf("%s: %s %v", name, first.Status, first.Header)
			}
			again, b := fetchRaw(t, "GET", asset, "Accept-Encoding", accept, "If-None-Match", tag)
			if again.StatusCode != 304 || len(b) != 0 || again.Header.Get("ETag") != tag || again.Header.Get("Content-Encoding") != "" {
				t.Errorf("%s unchanged: %s %v %q", name, again.Status, again.Header, b)
			}
			was := web[name]
			web[name] = &fstest.MapFile{Data: []byte("new();")}
			changed, b := fetchRaw(t, "GET", asset, "Accept-Encoding", accept, "If-None-Match", tag)
			if changed.Header.Get("Content-Encoding") == "gzip" {
				b = gunzip(t, b)
			}
			if changed.StatusCode != 200 || string(b) != "new();" || changed.Header.Get("ETag") == tag {
				t.Errorf("%s changed: %s %v %q", name, changed.Status, changed.Header, b)
			}
			web[name] = was
		}
	}
	// A range is of the plain bytes, whatever the client accepts.
	part, b := fetchRaw(t, "GET", srv.URL+"/static/app.js", "Accept-Encoding", "gzip", "Range", "bytes=6-11")
	if part.StatusCode != 206 || part.Header.Get("Content-Range") != "bytes 6-11/6000" || part.Header.Get("Content-Encoding") != "" || string(b) != "old();" {
		t.Errorf("range: %s %v %q", part.Status, part.Header, b)
	}
}

// The feed reaches a browser, which always accepts gzip, as it is written.
func TestFeedNotCompressed(t *testing.T) {
	st := openTestStore(t)
	srv := httptest.NewServer(Handler(st, &Runner{Store: st}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/v1/events", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "retry: 2000\n" || resp.Header.Get("Content-Encoding") != "" {
		t.Errorf("feed: %q %v %v", line, err, resp.Header)
	}
}

// slowReader is a connection whose write deadline has passed.
type slowReader struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *slowReader) SetWriteDeadline(at time.Time) error {
	w.deadlines = append(w.deadlines, at)
	return nil
}

func (w *slowReader) FlushError() error { return os.ErrDeadlineExceeded }

// The live reply sets its deadline on the connection, and ends once a flush
// says the reader missed it.
func TestLiveReplySlowReader(t *testing.T) {
	display := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, displayFrame{})
	}))
	defer display.Close()
	at, err := url.Parse(display.URL)
	if err != nil {
		t.Fatal(err)
	}
	x := turn{threadSummary: threadSummary{ID: "a", State: "running"}, Number: 1, Handle: "chief"}
	info := HolderInfo{Name: x.session(), DisplayKey: "key"}
	info.DisplayPort, _ = strconv.Atoi(at.Port())
	worker := &chiefWorker{done: make(chan struct{})}
	worker.publishCursor(0, x)
	r := &Runner{Sessions: displaySession{info: info}}
	r.chiefs.Store(x.ID, worker)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "GET", chats+"/a/live", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	w := &slowReader{ResponseRecorder: httptest.NewRecorder()}
	Handler(nil, r).ServeHTTP(w, req)
	if ctx.Err() != nil {
		t.Fatal("the stream outlived its reader")
	}
	if len(w.deadlines) != 2 || w.deadlines[0].IsZero() || !w.deadlines[1].IsZero() {
		t.Errorf("deadlines %v, want one set, then cleared", w.deadlines)
	}
	if b := w.Body.String(); !strings.HasPrefix(b, "data: {") || w.Header().Get("Content-Encoding") != "" {
		t.Errorf("frame %q %v", b, w.Header())
	}
}
