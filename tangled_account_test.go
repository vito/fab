package fab

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// roundTrip is a network of one function. nil goes on to the demo's.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	if resp, err := f(req); resp != nil || err != nil {
		return resp, err
	}
	return demoAtproto{}.RoundTrip(req)
}

func says(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func passwordOf(t *testing.T, a *TangledAccount) string {
	t.Helper()
	_, address, err := a.connection()
	if address == "" || err != nil {
		return ""
	}
	raw, err := os.ReadFile(strings.TrimPrefix(address, "file://"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTangledAccount(t *testing.T) {
	var asked []string
	var sent string
	home := t.TempDir()
	a := &TangledAccount{Dir: filepath.Join(home, "tangled"), Login: AtprotoLogin{LookupTXT: demoAtproto{}.lookup, HTTP: roundTrip(func(req *http.Request) (*http.Response, error) {
		asked = append(asked, req.Method+" "+req.URL.String())
		if strings.HasSuffix(req.URL.Path, "deleteSession") {
			sent = req.Header.Get("Authorization")
		}
		return nil, nil
	})}}
	if handle, err := a.Handle(); handle != "" || err != nil {
		t.Fatalf("connected to %q, %v", handle, err)
	}
	// It logs in at the account's own server, and out again.
	if err := a.Connect(t.Context(), " @Alice.Example \n", " first \n"); err != nil {
		t.Fatal(err)
	}
	if want := []string{
		"GET https://plc.directory/" + demoPeople["alice.example"],
		"POST https://pds.alice.example/xrpc/com.atproto.server.createSession",
		"POST https://pds.alice.example/xrpc/com.atproto.server.deleteSession",
	}; !slices.Equal(asked, want) || sent != "Bearer demo" {
		t.Errorf("asked %q, logged out with %q", asked, sent)
	}
	handle, address, err := a.connection()
	if handle != "alice.example" || address != "file://"+home+"/tangled/alice.example.password" || err != nil || passwordOf(t, a) != "first" {
		t.Errorf("%q at %q, %v", handle, address, err)
	}
	modes := func() {
		t.Helper()
		filepath.WalkDir(a.Dir, func(path string, d os.DirEntry, err error) error {
			info, statErr := os.Stat(path)
			want := os.FileMode(0o600)
			if d.IsDir() {
				want = 0o700
			}
			if err != nil || statErr != nil || info.Mode().Perm() != want {
				t.Errorf("%s: %v %v", path, info, errors.Join(err, statErr))
			}
			return nil
		})
	}
	modes()

	// None of these changes what is saved.
	for _, bad := range []struct{ handle, password, why string }{
		{"alice.example", "wrong", "alice.example's account server refused this app password."},
		{"nobody.example", "x", "There is no account called nobody.example. Check the handle."},
		{"offline.example", "x", "Can't reach offline.example's account server: "},
		{"alice", "x", `"alice" isn't a handle.`},
		{"alice.example/../x", "x", "isn't a handle."},
		{"bob.example", " ", "Enter both"},
		{" @ ", "x", "Enter both"},
	} {
		err := a.Connect(t.Context(), bad.handle, bad.password)
		if err == nil || !strings.Contains(err.Error(), bad.why) {
			t.Errorf("%s: %v", bad.handle, err)
		}
	}
	if handle, _ := a.Handle(); handle != "alice.example" || passwordOf(t, a) != "first" {
		t.Errorf("now %q with %q", handle, passwordOf(t, a))
	}

	// A new password goes where the old one was, and an account's where it
	// can't be taken for another's.
	if err := a.Connect(t.Context(), "alice.example", "second"); err != nil {
		t.Fatal(err)
	}
	if _, now, _ := a.connection(); now != address || passwordOf(t, a) != "second" {
		t.Errorf("%q at %q", passwordOf(t, a), now)
	}
	if err := a.Connect(t.Context(), "bob.example", "bobs"); err != nil {
		t.Fatal(err)
	}
	if handle, now, _ := a.connection(); handle != "bob.example" || now == address || passwordOf(t, a) != "bobs" {
		t.Errorf("%s: %q at %q", handle, passwordOf(t, a), now)
	}
	modes()
	if files, _ := os.ReadDir(a.Dir); len(files) != 2 {
		t.Errorf("kept %v", files)
	}
	for range 2 {
		if err := a.Remove(); err != nil {
			t.Fatal(err)
		}
	}
	if handle, address, err := a.connection(); handle != "" || address != "" || err != nil {
		t.Errorf("still %q at %q, %v", handle, address, err)
	}
	if files, _ := os.ReadDir(a.Dir); len(files) != 0 {
		t.Errorf("kept %v", files)
	}
}

// The password goes only where the account itself says, whoever answers.
func TestTangledLoginGoesHome(t *testing.T) {
	did := demoPeople["alice.example"]
	record := func(id, name, server string) *http.Response {
		raw, _ := json.Marshal(map[string]any{"id": id, "alsoKnownAs": []string{name}, "service": []any{
			map[string]any{"id": "#other", "serviceEndpoint": map[string]string{"x": "y"}},
			map[string]any{"id": did + "#atproto_pds", "serviceEndpoint": server},
		}})
		return says(200, string(raw))
	}
	for name, tc := range map[string]struct {
		plc *http.Response
		why string
	}{
		"another's name":    {record(did, "at://mallory.example", "https://pds.example"), "no account called alice.example"},
		"another's record":  {record("did:plc:mallory", "at://alice.example", "https://pds.example"), "no account called alice.example"},
		"plain HTTP":        {record(did, "at://alice.example", "http://pds.example"), "isn't an HTTPS address"},
		"with a login":      {record(did, "at://alice.example", "https://a:b@pds.example"), "isn't an HTTPS address"},
		"with a path":       {record(did, "at://alice.example", "https://pds.example/x?y="), "isn't an HTTPS address"},
		"no server":         {says(200, `{"id":"`+did+`","alsoKnownAs":["at://alice.example"]}`), "has no account server"},
		"no record":         {says(404, ``), "no account called alice.example"},
		"directory trouble": {says(503, ``), "Can't reach the public record of alice.example: it answered 503"},
	} {
		login := AtprotoLogin{LookupTXT: demoAtproto{}.lookup, HTTP: roundTrip(func(req *http.Request) (*http.Response, error) {
			if req.Method != "GET" {
				t.Errorf("%s: sent to %s", name, req.URL)
			}
			return tc.plc, nil
		})}
		if err := login.check(t.Context(), "alice.example", "secret"); err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Nor does it follow the server elsewhere, or repeat what that says.
	for status, why := range map[int]string{307: "it answered 307", 429: "it answered 429", 400: "refused this app password"} {
		login := AtprotoLogin{LookupTXT: demoAtproto{}.lookup, HTTP: roundTrip(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host == "elsewhere.example" {
				t.Errorf("followed to %s", req.URL)
			}
			if req.Method == "GET" {
				return nil, nil
			}
			resp := says(status, `{"message":"secret"}`)
			resp.Header.Set("Location", "https://elsewhere.example/")
			return resp, nil
		})}
		if err := login.check(t.Context(), "alice.example", "secret"); err == nil || !strings.Contains(err.Error(), why) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%d: %v", status, err)
		}
	}

	// No DNS is not the same as no such name. did:web has its own record.
	offline := AtprotoLogin{HTTP: roundTrip(func(req *http.Request) (*http.Response, error) { return nil, errors.New("network is unreachable") }),
		LookupTXT: func(context.Context, string) ([]string, error) {
			return nil, &net.DNSError{Err: "server misbehaving", IsTemporary: true}
		}}
	if err := offline.check(t.Context(), "alice.example", "secret"); err == nil || !strings.Contains(err.Error(), "Can't reach DNS to look up alice.example") {
		t.Error(err)
	}
	web := AtprotoLogin{HTTP: roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == "https://alice.example/.well-known/did.json" {
			return says(200, `{"id":"did:web:alice.example","alsoKnownAs":["at://Alice.example"],"service":[{"id":"#atproto_pds","serviceEndpoint":"https://pds.alice.example/"}]}`), nil
		}
		return nil, nil
	}), LookupTXT: func(context.Context, string) ([]string, error) {
		return []string{"v=other", "did=did:web:alice.example"}, nil
	}}
	if err := web.check(t.Context(), "alice.example", "secret"); err != nil {
		t.Error(err)
	}
}

func TestTangledSettings(t *testing.T) {
	r, _ := newTestRunner(t, newFakeGQL(t, DemoFactory{}))
	st := r.Store
	a, err := DemoAccount(filepath.Join(t.TempDir(), "tangled"))
	if err != nil {
		t.Fatal(err)
	}
	r.Tangled = a
	srv := httptest.NewServer(Handler(st, r))
	t.Cleanup(srv.Close)
	ask := func(method, body string, header ...string) (int, string) {
		t.Helper()
		path := "/v1/settings/tangled"
		if method == "GET" {
			path = "/v1/settings"
		}
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, h := range header {
			req.Header.Set(h, "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(raw), "hunter") {
			t.Errorf("%s says the password: %s", method, raw)
		}
		return resp.StatusCode, string(raw)
	}
	want := func(method, body string, status int, says string) {
		t.Helper()
		if got, raw := ask(method, body); got != status || !strings.Contains(raw, says) {
			t.Errorf("%s %s: %d %s", method, body, got, raw)
		}
	}
	want("GET", "", 200, `"tangled":{"handle":"alice.example","connected":true}`)
	want("POST", `{"handle":"bob.example"}`, 400, "Enter both")
	want("POST", `{"handle":"bob.example","password":"wrong"}`, 400, "refused this app password")
	want("POST", `{"handle":"offline.example","password":"hunter2"}`, 502, "Can't reach")
	want("GET", "", 200, `"handle":"alice.example"`)
	want("POST", `{"handle":"@Bob.example","password":"hunter2"}`, 200, `{"tangled":{"handle":"bob.example","connected":true}}`)
	for _, header := range []string{"X-Fab-Persistent", "X-Fab-Client", "X-Fab-Writer"} {
		for _, method := range []string{"POST", "DELETE"} {
			if status, raw := ask(method, `{"handle":"alice.example","password":"x"}`, header); status != 403 {
				t.Errorf("%s with %s: %d %s", method, header, status, raw)
			}
		}
	}
	if passwordOf(t, a) != "hunter2" {
		t.Error("not saved")
	}
	want("DELETE", "{}", 200, `{"tangled":{"handle":"","connected":false}}`)
	want("GET", "", 200, `"tangled":{"handle":"","connected":false}`)
	if feed, err := st.Feed(t.Context(), "", 0, 100); err != nil || len(feed) != 0 {
		t.Errorf("in the feed: %v, %v", feed, err)
	}
}

// Work on Tangled gets the account as it is at each step, in an open session
// too. Anything else is stepped as it always was.
func TestStepPassesTangledAccount(t *testing.T) {
	e := newFakeGQL(t, DemoFactory{})
	a := &TangledAccount{Dir: filepath.Join(t.TempDir(), "tangled"), Login: AtprotoLogin{HTTP: demoAtproto{}, LookupTXT: demoAtproto{}.lookup}}
	f := &EngineFactory{Sessions: e, FabPort: 7070, Tangled: a}
	step := func(repo string) fakeCall {
		t.Helper()
		state, _ := json.Marshal(InitialState(Workstream{ID: "x", Title: "x", Repo: repo, Base: "main", Phase: "intake"}))
		if _, err := f.Step(t.Context(), "x", state, json.RawMessage(`{"kind":"created"}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Preflight(t.Context(), "x", state); err != nil {
			t.Fatal(err)
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		preflight := e.calls[len(e.calls)-1]
		var step fakeCall
		for _, c := range e.calls {
			if strings.Contains(c.Query, "step(") {
				step = c
			}
		}
		if strings.Contains(preflight.Query, "tangled") != strings.Contains(step.Query, "tangled") {
			t.Errorf("preflight asks %s", preflight.Query)
		}
		return step
	}
	const plain = `query($state: String!, $event: String!, $fab: ID!) { factory(fab: $fab) { step(state: $state, event: $event) } }`
	if got := step("https://tangled.org/team.test/core"); got.Query != plain {
		t.Errorf("no account: %s", got.Query)
	}
	if err := a.Connect(t.Context(), "alice.example", "hunter2"); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"o/r", "https://github.com/o/r", "https://git.example/o/r"} {
		if got := step(repo); got.Query != plain {
			t.Errorf("%s: %s", repo, got.Query)
		}
	}
	got := step("https://tangled.org/team.test/core")
	if !strings.Contains(got.Query, "factory(fab: $fab, tangledHandle: $tangledHandle, tangledPassword: $tangledPassword)") ||
		got.Vars["tangledHandle"] != "alice.example" || got.Vars["tangledPassword"] != "SecretID:file://"+a.password("alice.example") {
		t.Errorf("%s with %v", got.Query, got.Vars)
	}
	if raw, _ := json.Marshal(e.calls); strings.Contains(string(raw), "hunter2") {
		t.Error("the engine was sent the password itself")
	}
	if err := a.Remove(); err != nil {
		t.Fatal(err)
	}
	if got := step("tangled.org/team.test/core"); got.Query != plain {
		t.Errorf("removed: %s", got.Query)
	}
}
