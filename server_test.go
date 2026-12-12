package fab

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T) *httptest.Server {
	t.Helper()
	st := openTestStore(t)
	t0 := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	active := manifest(3, "Fix the Flaky test")
	active.State = "active"
	ms := []Manifest{manifest(1, "Remove icon"), manifest(2, "Run check list"), active}
	ctx := context.Background()
	if _, err := st.Sync(ctx, ms, "", t0); err != nil {
		t.Fatal(err)
	}
	// "Remove icon" leaves the engine.
	if _, err := st.Sync(ctx, ms[1:], "", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(st, nil))
	t.Cleanup(srv.Close)
	return srv
}

func getSessions(t *testing.T, srv *httptest.Server, query string) []Session {
	t.Helper()
	resp, err := http.Get(srv.URL + "/v1/sessions" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/sessions%s: %s", query, resp.Status)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
	var body struct {
		Sessions []Session `json:"sessions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body.Sessions
}

func titles(ss []Session) []string {
	out := []string{}
	for _, s := range ss {
		out = append(out, s.Title)
	}
	return out
}

func TestSessionsHandler(t *testing.T) {
	srv := testServer(t)
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", []string{"Fix the Flaky test", "Run check list", "Remove icon"}},
		{"?state=active", []string{"Fix the Flaky test"}},
		{"?state=closed", []string{"Run check list", "Remove icon"}},
		{"?q=flaky", []string{"Fix the Flaky test"}},
		{"?q=i", []string{"Fix the Flaky test", "Run check list", "Remove icon"}},
		{"?q=check&state=closed", []string{"Run check list"}},
		{"?q=check&state=active", []string{}},
		{"?q=%25", []string{}},
	} {
		got := titles(getSessions(t, srv, tc.query))
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("GET /v1/sessions%s = %q, want %q", tc.query, got, tc.want)
		}
	}
}

func TestSessionsHandlerGone(t *testing.T) {
	srv := testServer(t)
	for _, s := range getSessions(t, srv, "") {
		gone := s.GoneAt != nil
		if gone != (s.Title == "Remove icon") {
			t.Errorf("%q gone = %v", s.Title, gone)
		}
		if s.ExpiresAt == nil || s.StartedAt.IsZero() || s.FirstSeen.IsZero() {
			t.Errorf("%q missing times: %+v", s.Title, s)
		}
	}
}

func TestIndexPage(t *testing.T) {
	srv := testServer(t)
	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("GET /: %s %s", resp.Status, resp.Header.Get("Content-Type"))
	}

	resp, err = http.Get(srv.URL + "/nope")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /nope: %s", resp.Status)
	}
}
