package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"
)

const fakeToken = "s3cret"

// fakeEngine serves the archive listing like a Dagger session does: sorted
// by trace ID, at most limit per page, continued with after=<next>.
type fakeEngine struct {
	mu       sync.Mutex
	archives map[string]Manifest
	requests int
}

func newFakeEngine(t *testing.T) (*fakeEngine, *Client) {
	t.Helper()
	fe := &fakeEngine{archives: map[string]Manifest{}}
	srv := httptest.NewServer(fe)
	t.Cleanup(srv.Close)
	return fe, &Client{BaseURL: srv.URL, Token: fakeToken}
}

func (fe *fakeEngine) set(ms ...Manifest) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.archives = map[string]Manifest{}
	for _, m := range ms {
		fe.archives[m.TraceID] = m
	}
}

func (fe *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fe.mu.Lock()
	defer fe.mu.Unlock()
	fe.requests++
	if user, pass, ok := r.BasicAuth(); !ok || user != fakeToken || pass != "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.URL.Path != "/v1/telemetry/archives" {
		http.NotFound(w, r)
		return
	}
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit <= 0 || limit > 100 {
		limit = 100
	}
	after := r.URL.Query().Get("after")
	var ids []string
	for id := range fe.archives {
		if id > after {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	page := struct {
		Archives []Manifest `json:"archives"`
		Next     string     `json:"next"`
	}{Archives: []Manifest{}}
	for _, id := range ids {
		if len(page.Archives) == limit {
			page.Next = page.Archives[limit-1].TraceID
			break
		}
		page.Archives = append(page.Archives, fe.archives[id])
	}
	json.NewEncoder(w).Encode(page)
}

func manifest(i int, title string) Manifest {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Minute)
	expires := start.Add(7 * 24 * time.Hour)
	return Manifest{
		TraceID:   fmt.Sprintf("%032x", i),
		Title:     title,
		State:     "closed",
		StartedAt: start,
		ExpiresAt: &expires,
		SizeBytes: int64(i) * 1000,
	}
}

func TestArchivesPaging(t *testing.T) {
	fe, client := newFakeEngine(t)
	var ms []Manifest
	for i := range 250 {
		ms = append(ms, manifest(i, fmt.Sprintf("session %d", i)))
	}
	fe.set(ms...)

	got, err := client.Archives(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 250 {
		t.Fatalf("got %d archives, want 250", len(got))
	}
	seen := map[string]bool{}
	for _, m := range got {
		if seen[m.TraceID] {
			t.Fatalf("archive %s listed twice", m.TraceID)
		}
		seen[m.TraceID] = true
	}
	if fe.requests != 3 {
		t.Errorf("made %d requests, want 3 pages", fe.requests)
	}
}

func TestArchivesExactPage(t *testing.T) {
	fe, client := newFakeEngine(t)
	var ms []Manifest
	for i := range 100 {
		ms = append(ms, manifest(i, ""))
	}
	fe.set(ms...)
	got, err := client.Archives(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 100 {
		t.Fatalf("got %d archives, want 100", len(got))
	}
}

func TestArchivesEmpty(t *testing.T) {
	_, client := newFakeEngine(t)
	got, err := client.Archives(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("got %d archives, want none", len(got))
	}
}

func TestArchivesUnauthorized(t *testing.T) {
	_, client := newFakeEngine(t)
	client.Token = "wrong"
	if _, err := client.Archives(context.Background()); err == nil {
		t.Fatal("expected an error for a bad token")
	}
}

func TestClientFromEnv(t *testing.T) {
	t.Setenv("DAGGER_SESSION_PORT", "")
	t.Setenv("DAGGER_SESSION_TOKEN", "")
	if _, err := ClientFromEnv(); err == nil {
		t.Fatal("expected an error without a session")
	}
	t.Setenv("DAGGER_SESSION_PORT", "1234")
	t.Setenv("DAGGER_SESSION_TOKEN", "tok")
	t.Setenv("TRACEPARENT", "00-02ad76fcbfa50ceb8affe1146e7edc82-b282680ddb29c6af-01")
	c, err := ClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.BaseURL != "http://127.0.0.1:1234" || c.Token != "tok" || c.Self != "02ad76fcbfa50ceb8affe1146e7edc82" {
		t.Fatalf("got %+v", c)
	}
}
