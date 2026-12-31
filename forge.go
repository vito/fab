package fab

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// ForgeRefs is how a forge (where repositories and their pull requests
// live) names things. It is pure: nothing here reaches the forge.
//
// Everything that depends on which forge a repository is on belongs to its
// adapter (GitHub's is github.go). What a push, close or delete may do is
// decided outside adapters, once for all of them.
type ForgeRefs interface {
	// Name is what the owner calls it: "GitHub".
	Name() string
	// Needs is what the host reads it with: "gh".
	Needs() string
	// Repo is ref, any way of writing one of the forge's repositories, as
	// fab stores it. ok is false for a repository that isn't there.
	Repo(ref string) (repo string, ok bool)
	// Pull reads a pull request's web URL, or <repo>#<number>.
	Pull(ref string) (repo string, number int, ok bool)
	// PullURL is a pull request's web page.
	PullURL(repo string, number int) string
	// PushRemotes are the Git URLs a push to repo may name. repo can be a
	// placeholder, for the patterns in fab.toml.
	PushRemotes(repo string) []string
	// Deletes is why fab serve can't close a pull request to repo or delete
	// a branch of it, telling the owner how to; nil if it can.
	Deletes(repo string) error
}

// Forge is a forge as fab serve reaches it: from the host, as the owner is
// logged in there, so that housekeeping (merge polls, previews, cleaning
// up) opens no engine session. What agents and the factory do with one goes
// through forge/ instead.
//
// Repositories are named as Repo gives them. Only a deletion or an abandon
// the owner confirmed closes or deletes anything (see Runner.Delete).
type Forge interface {
	ForgeRefs
	// Branches are the branches of repo whose names start with prefix.
	Branches(ctx context.Context, repo, prefix string) ([]string, error)
	// BranchHead is a branch's commit now; an error if there is none.
	BranchHead(ctx context.Context, repo, branch string) (string, error)
	DeleteBranch(ctx context.Context, repo, branch string) error
	// Pulls are the pull requests to repo from a branch of that name, in it
	// or in a fork, in any state.
	Pulls(ctx context.Context, repo, branch string) ([]ForgePull, error)
	PullDetails(ctx context.Context, repo string, number int) (PullDetails, error)
	// PullState is OPEN, CLOSED or MERGED.
	PullState(ctx context.Context, repo string, number int) (string, error)
	// MergedHead is the commit that merged from branch, which proves a push
	// even after the forge has removed the branch; "" if none did. The head
	// last seen while it was open is no such evidence.
	MergedHead(ctx context.Context, repo string, number int, branch string) (string, error)
	ClosePull(ctx context.Context, repo string, number int) error
}

// hostLogin is a Forge that the owner logs in to on this host. There is
// nothing for him to enter in Settings, which only says who he is there.
type hostLogin interface {
	// Login is his name there, "" if he isn't logged in.
	Login(ctx context.Context) (string, error)
}

// ForgePull is a pull request as its forge has it now.
type ForgePull struct {
	Number   int
	URL      string
	State    string // OPEN, CLOSED or MERGED
	Draft    bool   // never, on a forge without drafts
	Branch   string
	Fork     bool
	HeadRepo string
}

// PullDetails is the full PR metadata resolved at workstream intake.
type PullDetails struct {
	Repo     string `json:"repo"`     // base PR repository
	HeadRepo string `json:"headRepo"` // push repository, fork or same as Repo
	Number   int    `json:"number"`
	URL      string `json:"url"`
	Branch   string `json:"branch"`
	Base     string `json:"base"`
	Head     string `json:"head"`  // live branch tip at intake for an open PR
	State    string `json:"state"` // OPEN, CLOSED or MERGED
	Draft    bool   `json:"draft"`
	Title    string `json:"title"`
	Body     string `json:"body,omitempty"`
}

// forges are the ones fab knows. A repository that names no host is on
// GitHub: every one stored as owner/name is.
var forges = []ForgeRefs{githubRefs{}, tangledRefs{}}

func forgeOf(repo string) ForgeRefs {
	for _, f := range forges {
		if _, ok := f.Repo(repo); ok {
			return f
		}
	}
	return nil
}

// repoName is repo as fab stores it ("owner/name" on GitHub), which is
// what {repo} stands for in fab.toml. One on no forge fab knows keeps its
// host: it never turns into another forge's.
func repoName(repo string) string {
	if f := forgeOf(repo); f != nil {
		name, _ := f.Repo(repo)
		return name
	}
	return trimRepo(repo)
}

// trimRepo is ref without what a URL adds to a repository's name.
func trimRepo(ref string) string {
	ref = strings.TrimPrefix(strings.TrimPrefix(ref, "https://"), "http://")
	return strings.TrimSuffix(strings.TrimSuffix(ref, "/"), ".git")
}

// namesHost reports whether ref says where its repository is.
func namesHost(ref string) bool {
	first, _, _ := strings.Cut(ref, "/")
	return strings.ContainsAny(first, ".:@")
}

// checkRepo refuses a repository on a host fab has no adapter for. Without
// a host there is nothing to refuse yet: Git says what is wrong with it.
func checkRepo(repo string) error {
	repo = strings.TrimSpace(repo)
	if !namesHost(repo) || forgeOf(repo) != nil {
		return nil
	}
	return ErrInvalidWorkstream{fmt.Sprintf("%s is not a repository on %s, the only place fab can work: give its URL there, or owner/name", repo, forgeNames())}
}

// forge is repo's, as this fab can reach it.
func (r *Runner) forge(repo string) (Forge, error) {
	for _, f := range r.Forges {
		if _, ok := f.Repo(repo); ok {
			return f, nil
		}
	}
	if f := forgeOf(repo); f != nil {
		return nil, fmt.Errorf("fab can't read %s (no %s)", f.Name(), f.Needs())
	}
	return nil, fmt.Errorf("fab can't read %s: it is not on %s", repo, forgeNames())
}

func forgeNames() string {
	var names []string
	for _, f := range forges {
		names = append(names, f.Name())
	}
	return strings.Join(names, " or ")
}

// parsePRSelectorNumber reads a pull request's URL, id (pr:<repo>#N) or
// <repo>#N; or #N, whose repo is empty.
func parsePRSelectorNumber(sel string) (repo string, num int, ok bool) {
	sel = strings.TrimPrefix(strings.TrimSpace(sel), "pr:")
	if repo, num, ok := cutPullNumber(sel); ok && repo == "" {
		return "", num, true
	}
	for _, f := range forges {
		if repo, num, ok := f.Pull(sel); ok {
			return repo, num, true
		}
	}
	return "", 0, false
}

var pullNumberRE = regexp.MustCompile(`^(.*)#([1-9][0-9]*)$`)

// cutPullNumber splits <repo>#N, whatever the repo is.
func cutPullNumber(ref string) (repo string, num int, ok bool) {
	m := pullNumberRE.FindStringSubmatch(ref)
	if m == nil {
		return "", 0, false
	}
	n, err := strconv.Atoi(m[2])
	return m[1], n, err == nil
}
