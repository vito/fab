package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
)

// testForgeRefs names things as no GitHub does: repositories keep their
// host, sit at any depth and aren't owner/name.
type testForgeRefs struct{}

func (testForgeRefs) Name() string { return "Test forge" }

func (testForgeRefs) Needs() string { return "test" }

func (testForgeRefs) Repo(ref string) (string, bool) {
	repo := trimRepo(ref)
	path, ok := strings.CutPrefix(repo, "forge.test/")
	return repo, ok && strings.HasPrefix(path, "~") && strings.Contains(path, "/")
}

func (f testForgeRefs) Pull(ref string) (string, int, bool) {
	repo, n, ok := cutPullNumber(strings.Replace(ref, "/changes/", "#", 1))
	if !ok {
		return "", 0, false
	}
	repo, ok = f.Repo(repo)
	return repo, n, ok
}

func (testForgeRefs) PullURL(repo string, number int) string {
	return fmt.Sprintf("https://%s/changes/%d", repo, number)
}

func (testForgeRefs) PushRemotes(repo string) []string { return []string{"ssh://git@" + repo} }

func (testForgeRefs) Deletes(string) error { return nil }

const testRepo = "forge.test/~team/deep/repo"

// withForge has fab know f too, for t.
func withForge(t *testing.T, f ForgeRefs) {
	old := forges
	forges = append(old[:len(old):len(old)], f)
	t.Cleanup(func() { forges = old })
}

func TestForgeNames(t *testing.T) {
	withForge(t, testForgeRefs{})
	for in, want := range map[string]string{
		"vito/fab":                              "vito/fab",
		"github.com/vito/fab":                   "vito/fab",
		"http://github.com/vito/fab/":           "vito/fab",
		"https://github.com/vito/fab.git/":      "vito/fab",
		"":                                      "",
		"https://" + testRepo:                   testRepo,
		"https://" + testRepo + ".git":          testRepo,
		"https://tangled.org/tangled.org/core":  "tangled.org/tangled.org/core",
		"tangled.org/alice.test/lib.git":        "tangled.org/alice.test/lib",
		"https://codeberg.org/tangled/core":     "codeberg.org/tangled/core",
		"https://github.com.evil.test/vito/fab": "github.com.evil.test/vito/fab",
	} {
		if got := repoName(in); got != want {
			t.Errorf("repoName(%q) = %q, want %q", in, got, want)
		}
		if again := repoName(repoName(in)); again != want {
			t.Errorf("repoName(%q) isn't stable: %q", in, again)
		}
	}
	for in, want := range map[string]string{
		"vito/fab#7":                          "https://github.com/vito/fab/pull/7",
		"pr:vito/fab#7":                       "https://github.com/vito/fab/pull/7",
		testRepo + "#7":                       "https://forge.test/~team/deep/repo/changes/7",
		"https://github.com/vito/fab/pull/7/": "https://github.com/vito/fab/pull/7",
		"https://forge.test/~team/deep/repo/changes/7":  "https://forge.test/~team/deep/repo/changes/7",
		"https://tangled.org/tangled.org/core/pulls/7/": "https://tangled.org/tangled.org/core/pulls/7",
		"pr:tangled.org/tangled.org/core#7":             "https://tangled.org/tangled.org/core/pulls/7",
	} {
		repo, n, ok := parsePRSelectorNumber(in)
		if !ok {
			t.Errorf("%q isn't a pull request", in)
		} else if got := forgeOf(repo).PullURL(repo, n); got != want {
			t.Errorf("%q links to %s, want %s", in, got, want)
		}
	}
	if repo, n, ok := parsePRSelectorNumber("#7"); repo != "" || n != 7 || !ok {
		t.Errorf("#7 = %q, %d, %v", repo, n, ok)
	}
	for _, in := range []string{"", "vito/fab", "vito/fab#0", "a/b/c#1", "tangled.org/core#1",
		"https://tangled.org/tangled.org/core/issues/1", "https://tangled.org/did:plc:abc/pulls/1", "https://codeberg.org/tangled/core/pulls/1",
		"https://github.com.evil.test/vito/fab/pull/1"} {
		if repo, n, ok := parsePRSelectorNumber(in); ok {
			t.Errorf("%q = %s#%d", in, repo, n)
		}
	}
}

// The UI builds no link of its own: whichever forge has it says where a
// pull request is.
func TestForgeLinks(t *testing.T) {
	withForge(t, testForgeRefs{})
	urls := evidenceURLs([]string{"vito/fab#7", testRepo + "#8", "https://github.com/vito/fab/pull/9", "tangled.org/core#1", "tangled.org/a.test/b#2", "#10", "note:3@1", "go test #11"})
	if want := map[string]string{"vito/fab#7": "https://github.com/vito/fab/pull/7", "tangled.org/a.test/b#2": "https://tangled.org/a.test/b/pulls/2", testRepo + "#8": "https://" + testRepo + "/changes/8"}; !maps.Equal(urls, want) {
		t.Errorf("evidence links to %v, want %v", urls, want)
	}
	for url, want := range map[string]string{
		"https://github.com/vito/fab/pull/7":    "vito/fab#7",
		"https://" + testRepo + "/changes/8":    testRepo + "#8",
		"https://elsewhere.test/a/b/requests/9": "https://elsewhere.test/a/b/requests/9",
	} {
		// As one from before outcomes were named is stored.
		var p outcomePull
		if err := json.Unmarshal([]byte(`{"url":"`+url+`","state":"OPEN","draft":true,"owned":true}`), &p); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(watchOutcome{PRs: []outcomePull{p}})
		var got struct {
			PRs []struct {
				URL, Name string
				Draft     bool
			}
		}
		if err == nil {
			err = json.Unmarshal(raw, &got)
		}
		if err != nil || len(got.PRs) != 1 || got.PRs[0].Name != want || got.PRs[0].URL != url || !got.PRs[0].Draft {
			t.Errorf("%s: %s, %v", url, raw, err)
		}
	}
}

// A host fab has no adapter for is refused before anything is recorded: it
// must never become a GitHub repository of the same name.
func TestUnknownHostRefusedAtIntake(t *testing.T) {
	srv, r := apiServer(t)
	r.Forges = []Forge{&fakeResolverGitHub{}}
	for _, body := range []map[string]any{
		{"repo": "https://codeberg.org/tangled/core"},
		{"repo": "https://tangled.org/did:plc:abc"},
		{"repo": "tangled.org/core"},
		{"repo": "git@tangled.org:core"},
		{"repo": "https://github.com/vito/fab/tree/main"},
		{"repo": "tangled.org/core", "prs": []string{"#1"}},
		{"prs": []string{"https://codeberg.org/tangled/core/pulls/1"}},
		{"prs": []string{"tangled.org/core#1"}},
	} {
		body["path"], body["title"] = "atlas/elsewhere", "Elsewhere"
		var refused struct{ Error string }
		call(t, srv, "POST", "/v1/workstreams", body, 400, &refused)
		if !strings.Contains(refused.Error, "GitHub") || strings.Contains(refused.Error, "https://github.com/tangled") {
			t.Errorf("%v: %q", body, refused.Error)
		}
	}
	if wss, err := r.Store.Workstreams(t.Context()); err != nil || len(wss) != 0 {
		t.Fatalf("recorded %v, %v", wss, err)
	}
	// An accepted TASK starts through the ledger alone.
	var bad ErrInvalidWorkstream
	if _, _, err := r.Store.CreateWorkstream(t.Context(), Workstream{Title: "x", Repo: "https://tangled.org/core"}); !errors.As(err, &bad) {
		t.Errorf("the ledger took it: %v", err)
	}
}

// A push to Tangled goes to a server that the repository's name doesn't say, so
// no default rule covers one.
func TestDefaultRuleNamesGitHubRemotes(t *testing.T) {
	const subjects = `subject = [
  "https://github.com/{repo} @ refs/heads/fab/{ws}/*",
  "https://github.com/{repo}.git @ refs/heads/fab/{ws}/*",
  "git@github.com:{repo} @ refs/heads/fab/{ws}/*",
  "git@github.com:{repo}.git @ refs/heads/fab/{ws}/*",
]
module = "committer"`
	if !strings.Contains(DefaultFabTOML, subjects) {
		t.Errorf("the default rule changed:\n%s", DefaultFabTOML)
	}
}

// Seeding from pull requests on another forge keeps its names and links.
func TestCreateOnAnotherForge(t *testing.T) {
	withForge(t, testForgeRefs{})
	_, r := apiServer(t)
	r.Forges = []Forge{testForgeHost{}}
	w, err := r.Create(context.WithoutCancel(t.Context()), Workstream{ID: "atlas/deep", Title: "Deep", PRs: []string{"https://" + testRepo + "/changes/7"}})
	if err != nil {
		t.Fatal(err)
	}
	_, raw, err := r.Store.Workstream(t.Context(), w.ID)
	if err != nil {
		t.Fatal(err)
	}
	var st struct{ PRs []trackedPull }
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if w.Repo != testRepo || len(st.PRs) != 1 || st.PRs[0].ID != "pr:"+testRepo+"#7" || st.PRs[0].URL != "https://"+testRepo+"/changes/7" {
		t.Errorf("repo %q, pulls %+v", w.Repo, st.PRs)
	}
	task, _, err := r.Store.Note(t.Context(), w.ID)
	if err != nil || startRepo(task) != testRepo {
		t.Errorf("TASK labels %v can't start it again: %v", task.Labels, err)
	}
}

type testForgeHost struct {
	testForgeRefs
	unused
}

func (testForgeHost) PullDetails(_ context.Context, repo string, number int) (PullDetails, error) {
	return PullDetails{Repo: repo, Number: number, Branch: "topic", Base: "trunk", Head: "h1", State: "OPEN"}, nil
}

// unusedForge is a GitHub that nothing should ask anything of, for fakes
// that answer only some of a Forge's questions.
type unusedForge struct {
	githubRefs
	unused
}

type unused struct{}

var errUnused = errors.New("unexpected call to the forge")

func (unused) Branches(context.Context, string, string) ([]string, error) { return nil, errUnused }
func (unused) BranchHead(context.Context, string, string) (string, error) { return "", errUnused }
func (unused) DeleteBranch(context.Context, string, string) error         { return errUnused }
func (unused) Pulls(context.Context, string, string) ([]ForgePull, error) { return nil, errUnused }
func (unused) PullState(context.Context, string, int) (string, error)     { return "", errUnused }
func (unused) ClosePull(context.Context, string, int) error               { return errUnused }
func (unused) PullDetails(context.Context, string, int) (PullDetails, error) {
	return PullDetails{}, errUnused
}
func (unused) MergedHead(context.Context, string, int, string) (string, error) {
	return "", errUnused
}
