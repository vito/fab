package fab

import (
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
}

// forges are the ones fab knows. A repository that names no host is on
// GitHub: every one stored as owner/name is.
var forges = []ForgeRefs{githubRefs{}}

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
