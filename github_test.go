package fab

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGh is a gh whose login is the files in its directory: "token", and
// "refused" for one GitHub no longer takes.
func fakeGh(t *testing.T) (gh GitHub, dir string) {
	t.Helper()
	dir = t.TempDir()
	path := filepath.Join(dir, "gh")
	script := `#!/bin/sh
case "$*" in
"auth token --hostname github.com") cat "` + dir + `/token" 2>/dev/null || { echo "no oauth token" >&2; exit 1; } ;;
"api --hostname github.com user --jq .login") if [ -e "` + dir + `/refused" ]; then echo "gh: Bad credentials (HTTP 401)" >&2; exit 1; fi; echo alice ;;
*) echo "unexpected: $*" >&2; exit 2 ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return GitHub{Command: []string{path}}, dir
}

func touch(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGitHubSettings(t *testing.T) {
	gh, dir := fakeGh(t)
	srv, r := apiServer(t)
	want := func(login, says string) {
		t.Helper()
		var got struct{ Login, Error string }
		call(t, srv, "GET", "/v1/settings/github", nil, 200, &got)
		if got.Login != login || !strings.Contains(got.Error, says) || (says == "") != (got.Error == "") || strings.Contains(got.Error, "ghp_") {
			t.Errorf("got %+v, want %q and %q", got, login, says)
		}
	}
	r.Forges = []Forge{Tangled{}}
	want("", "without gh")
	r.Forges = append(r.Forges, GitHub{Command: []string{filepath.Join(dir, "missing")}})
	want("", "no such file")
	r.Forges[1] = gh
	want("", "")
	touch(t, filepath.Join(dir, "token"), "ghp_made-up")
	want("alice", "")
	touch(t, filepath.Join(dir, "refused"), "")
	want("", "Bad credentials")
}

// The factory is told where gh's token is wherever it needs one, once gh is
// logged in, and never for work on another forge.
func TestFactoryGetsGitHubLogin(t *testing.T) {
	gh, dir := fakeGh(t)
	e := newFakeGQL(t, DemoFactory{})
	f := &EngineFactory{Sessions: e, FabPort: 7070, GitHub: &gh}
	ctx := t.Context()
	// asked are the queries for a repository's work, and a chief's.
	asked := func(repo string) map[string]fakeCall {
		t.Helper()
		state, _ := json.Marshal(InitialState(Workstream{ID: "x", Title: "x", Repo: repo, Base: "main", Phase: "intake"}))
		if _, err := f.Step(ctx, "x", state, json.RawMessage(`{"kind":"created"}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Preflight(ctx, "x", state); err != nil {
			t.Fatal(err)
		}
		if d, err := f.BuilderChanges(ctx, "x", state, "B"); err != nil || d == nil {
			t.Fatal(d, err)
		}
		// The fake has no chief: only what it is asked matters here.
		EngineChief{Factory: f}.open(ctx, thread{{threadSummary: threadSummary{ID: "c"}, Number: 1, Input: "hello"}}, false)
		e.mu.Lock()
		defer e.mu.Unlock()
		out := map[string]fakeCall{}
		for _, c := range e.calls {
			for _, field := range []string{"step(", "preflight(", "builderChanges(", "chief("} {
				if strings.Contains(c.Query, field) {
					out[field] = c
				}
			}
		}
		if len(out) != 4 {
			t.Fatalf("asked %v", out)
		}
		return out
	}
	const tangled = "https://tangled.org/team.test/core"
	for _, repo := range []string{"o/r", tangled} {
		for field, c := range asked(repo) {
			if strings.Contains(c.Query, "githubToken") {
				t.Errorf("signed out, %s of %s: %s", field, repo, c.Query)
			}
		}
	}
	touch(t, filepath.Join(dir, "token"), "ghp_made-up")
	address := "SecretID:cmd://" + filepath.Join(dir, "gh") + " auth token --hostname github.com"
	for _, repo := range []string{"o/r", tangled} {
		for field, c := range asked(repo) {
			got, passed := c.Vars["githubToken"]
			if want := repo == "o/r" || field == "chief("; passed != want || passed && (got != address || !strings.Contains(c.Query, "githubToken: $githubToken")) {
				t.Errorf("%s of %s: %s with %v", field, repo, c.Query, c.Vars)
			}
		}
	}
	if raw, _ := json.Marshal(e.calls); strings.Contains(string(raw), "ghp_") {
		t.Error("the engine was sent the token itself")
	}
	if got := strings.Join(GitHub{}.argv("auth", "token"), " "); got != "gh auth token" {
		t.Error(got)
	}
}
