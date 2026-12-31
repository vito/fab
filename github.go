package fab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// githubRefs is how GitHub names repositories and pull requests.
type githubRefs struct{}

var (
	githubPullURL = regexp.MustCompile(`^https?://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]*)/?$`)
	githubRepo    = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

func (githubRefs) Name() string { return "GitHub" }

// Repo is "owner/name". A ref without a host is GitHub's, even one that
// can't be a repository there: fab stored them before it knew of others.
func (githubRefs) Repo(ref string) (string, bool) {
	repo, hosted := strings.CutPrefix(trimRepo(ref), "github.com/")
	if hosted {
		owner, name, _ := strings.Cut(repo, "/")
		return repo, owner != "" && name != "" && !strings.Contains(name, "/")
	}
	return repo, !namesHost(ref)
}

func (g githubRefs) Pull(ref string) (string, int, bool) {
	if m := githubPullURL.FindStringSubmatch(ref); m != nil {
		n, err := strconv.Atoi(m[2])
		return m[1], n, err == nil
	}
	repo, n, ok := cutPullNumber(ref)
	return repo, n, ok && githubRepo.MatchString(repo) && !namesHost(repo)
}

func (githubRefs) PullURL(repo string, number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
}

func (githubRefs) PushRemotes(repo string) []string {
	return []string{
		"https://github.com/" + repo,
		"https://github.com/" + repo + ".git",
		"git@github.com:" + repo,
		"git@github.com:" + repo + ".git",
	}
}

// GitHub is what a deletion may do on GitHub, with the owner's opt-in: list
// a workstream's fab/<path>/... branches and their pull requests, close its
// open drafts, and delete its branches. fab never does any of it by default
// (see Runner.Delete).
type GitHub interface {
	// Branches are the branches of repo ("owner/name") whose names start
	// with prefix.
	Branches(ctx context.Context, repo, prefix string) ([]string, error)
	// Pulls are the pull requests from branch, in any state.
	Pulls(ctx context.Context, repo, branch string) ([]GitHubPull, error)
	ClosePull(ctx context.Context, repo string, number int) error
	DeleteBranch(ctx context.Context, repo, branch string) error
}

// GitHubPull is a pull request as GitHub has it now.
type GitHubPull struct {
	Number   int    `json:"number"`
	URL      string `json:"url"`
	State    string `json:"state"` // OPEN, CLOSED or MERGED
	Draft    bool   `json:"isDraft"`
	Branch   string `json:"headRefName"`
	Fork     bool   `json:"isCrossRepository"`
	HeadRepo string `json:"headRepo,omitempty"`
}

// PullDetails is the full PR metadata resolved at workstream intake .
type PullDetails struct {
	Repo     string `json:"repo"`     // base PR repository ("owner/name")
	HeadRepo string `json:"headRepo"` // push repository ("owner/name"), fork or same as Repo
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

// PullResolver resolves a single pull request's metadata from GitHub.
// Optional on Runner.GitHub (implemented by GHPulls and DemoGitHub).
type PullResolver interface {
	PullDetails(ctx context.Context, repo string, number int) (PullDetails, error)
}

// BranchHeadReader resolves a single branch's live commit SHA from GitHub.
// Optional on Runner.GitHub (implemented by GHPulls and DemoGitHub).
type BranchHeadReader interface {
	BranchHead(ctx context.Context, repo, branch string) (string, error)
}

// gh runs the host's gh, with what gh said on stderr in its error.
func (g GHPulls) gh(ctx context.Context, args ...string) ([]byte, error) {
	argv := g.Command
	if len(argv) == 0 {
		argv = []string{"gh"}
	}
	cmd := exec.CommandContext(ctx, argv[0], append(argv[1:len(argv):len(argv)], args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (g GHPulls) Branches(ctx context.Context, repo, prefix string) ([]string, error) {
	out, err := g.gh(ctx, "api", "--paginate", "repos/"+repo+"/git/matching-refs/heads/"+prefix)
	if err != nil {
		return nil, err
	}
	// --paginate concatenates the pages' arrays.
	var refs []struct{ Ref string }
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var page []struct{ Ref string }
		if err := dec.Decode(&page); err != nil {
			return nil, fmt.Errorf("gh api matching-refs: unexpected output %q", truncate(string(out), 200))
		}
		refs = append(refs, page...)
	}
	names := []string{}
	for _, r := range refs {
		if b, ok := strings.CutPrefix(r.Ref, "refs/heads/"); ok {
			names = append(names, b)
		}
	}
	slices.Sort(names)
	return names, nil
}

func (g GHPulls) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	out, err := g.gh(ctx, "api", "repos/"+repo+"/git/ref/heads/"+branch, "--jq", ".object.sha")
	return strings.TrimSpace(string(out)), err
}

// MergedHead proves a push even after GitHub has removed the branch.
// A cached OPEN head is not evidence of which commit actually merged.
func (g GHPulls) MergedHead(ctx context.Context, repo string, number int, branch string) (string, error) {
	out, err := g.gh(ctx, "pr", "view", fmt.Sprint(number), "--repo", repo, "--json", "state,headRefName,headRefOid")
	if err != nil {
		return "", err
	}
	var pr struct{ State, HeadRefName, HeadRefOid string }
	if err := json.Unmarshal(out, &pr); err != nil {
		return "", err
	}
	if pr.State != "MERGED" || pr.HeadRefName != branch {
		return "", nil
	}
	return pr.HeadRefOid, nil
}

func (g GHPulls) Pulls(ctx context.Context, repo, branch string) ([]GitHubPull, error) {
	out, err := g.gh(ctx, "pr", "list", "--repo", repo, "--head", branch, "--state", "all",
		"--json", "number,url,state,isDraft,headRefName,isCrossRepository,headRepository,headRepositoryOwner", "--limit", "100")
	if err != nil {
		return nil, err
	}
	var raw []struct {
		GitHubPull
		HeadRepository *struct {
			Name          string `json:"name"`
			NameWithOwner string `json:"nameWithOwner"`
		} `json:"headRepository"`
		HeadRepositoryOwner *struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("gh pr list --head %s: unexpected output %q", branch, truncate(string(out), 200))
	}
	prs := make([]GitHubPull, len(raw))
	for i, r := range raw {
		p := r.GitHubPull
		p.State = strings.ToUpper(p.State)
		if r.HeadRepository != nil {
			if r.HeadRepository.NameWithOwner != "" {
				p.HeadRepo = repoName(r.HeadRepository.NameWithOwner)
			} else if r.HeadRepository.Name != "" && r.HeadRepositoryOwner != nil && r.HeadRepositoryOwner.Login != "" {
				p.HeadRepo = r.HeadRepositoryOwner.Login + "/" + r.HeadRepository.Name
			}
		}
		prs[i] = p
	}
	return prs, nil
}

func (g GHPulls) ClosePull(ctx context.Context, repo string, number int) error {
	_, err := g.gh(ctx, "pr", "close", fmt.Sprint(number), "--repo", repo)
	return err
}

func (g GHPulls) DeleteBranch(ctx context.Context, repo, branch string) error {
	_, err := g.gh(ctx, "api", "-X", "DELETE", "repos/"+repo+"/git/refs/heads/"+branch)
	return err
}

func (g GHPulls) PullDetails(ctx context.Context, repo string, number int) (PullDetails, error) {
	out, err := g.gh(ctx, "pr", "view", fmt.Sprint(number), "--repo", repo,
		"--json", "number,url,state,isDraft,title,body,baseRefName,headRefName,headRefOid,headRepository,headRepositoryOwner")
	if err != nil {
		return PullDetails{}, err
	}
	var pr struct {
		Number         int    `json:"number"`
		URL            string `json:"url"`
		State          string `json:"state"`
		IsDraft        bool   `json:"isDraft"`
		Title          string `json:"title"`
		Body           string `json:"body"`
		BaseRefName    string `json:"baseRefName"`
		HeadRefName    string `json:"headRefName"`
		HeadRefOid     string `json:"headRefOid"`
		HeadRepository *struct {
			Name          string `json:"name"`
			NameWithOwner string `json:"nameWithOwner"`
		} `json:"headRepository"`
		HeadRepositoryOwner *struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
	}
	if err := json.Unmarshal(out, &pr); err != nil || pr.Number == 0 {
		return PullDetails{}, fmt.Errorf("gh pr view %d --repo %s: unexpected output %q", number, repo, truncate(string(out), 200))
	}
	headRepo := ""
	if pr.HeadRepository != nil {
		if pr.HeadRepository.NameWithOwner != "" {
			headRepo = repoName(pr.HeadRepository.NameWithOwner)
		} else if pr.HeadRepository.Name != "" && pr.HeadRepositoryOwner != nil && pr.HeadRepositoryOwner.Login != "" {
			headRepo = pr.HeadRepositoryOwner.Login + "/" + pr.HeadRepository.Name
		}
	}
	if headRepo == "" {
		return PullDetails{}, fmt.Errorf("PR %s#%d: head repository is unavailable (deleted fork?)", repo, number)
	}
	// Pin the same ref that the builder, or a Gate without one, will check
	// out. The PR's cached head can lag even before the first assignment.
	head := pr.HeadRefOid
	if strings.EqualFold(pr.State, "OPEN") {
		head, err = g.BranchHead(ctx, headRepo, pr.HeadRefName)
		if err != nil {
			return PullDetails{}, err
		}
	}
	return PullDetails{
		Repo:     repoName(repo),
		HeadRepo: headRepo,
		Number:   pr.Number,
		URL:      pr.URL,
		Branch:   pr.HeadRefName,
		Base:     pr.BaseRefName,
		Head:     head,
		State:    strings.ToUpper(pr.State),
		Draft:    pr.IsDraft,
		Title:    pr.Title,
		Body:     pr.Body,
	}, nil
}

// DemoGitHub is GitHub for the demo: the branches and pull requests the
// demo factory's states name, as if pushed and opened, less those a
// deletion closed or deleted.
type DemoGitHub struct {
	Store *Store

	mu      sync.Mutex
	closed  map[string]bool // repo#number
	deleted map[string]bool // repo:branch
}

// demoPRs are every pull request the workstreams' states name.
func (d *DemoGitHub) demoPRs(ctx context.Context) ([]trackedPull, error) {
	states, err := d.Store.States(ctx)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(states))
	for k := range states {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var out []trackedPull
	for _, k := range keys {
		st := states[k]
		var f struct {
			Workstream struct{ Repo string } `json:"workstream"`
			PRs        []trackedPull         `json:"prs"`
		}
		json.Unmarshal(st, &f)
		for _, p := range f.PRs {
			if p.Repo == "" {
				p.Repo = f.Workstream.Repo
			}
			p.Repo = deliveryRepo(p.Repo)
			out = append(out, p)
		}
	}
	return out, nil
}

func (d *DemoGitHub) Branches(ctx context.Context, repo, prefix string) ([]string, error) {
	repo = deliveryRepo(repo)
	prs, err := d.demoPRs(ctx)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []string{}
	for _, p := range prs {
		if p.Repo == repo && strings.HasPrefix(p.Branch, prefix) && !d.deleted[repo+":"+p.Branch] && !slices.Contains(out, p.Branch) {
			out = append(out, p.Branch)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (d *DemoGitHub) Pulls(ctx context.Context, repo, branch string) ([]GitHubPull, error) {
	// Match real `gh pr list --head`: "<owner>:<branch>" syntax is not supported.
	if strings.Contains(branch, ":") {
		return []GitHubPull{}, nil
	}
	repo = deliveryRepo(repo)
	prs, err := d.demoPRs(ctx)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []GitHubPull{}
	for _, p := range prs {
		if p.Repo != repo || p.Branch != branch || p.Number == nil {
			continue
		}
		hr := deliveryRepo(p.HeadRepo)
		if hr == "" {
			hr = repo
		}
		pr := GitHubPull{
			Number:   *p.Number,
			URL:      p.URL,
			State:    strings.ToUpper(p.State),
			Draft:    p.Draft,
			Branch:   p.Branch,
			Fork:     !strings.EqualFold(hr, repo),
			HeadRepo: hr,
		}
		if d.closed[fmt.Sprintf("%s#%d", repo, pr.Number)] {
			pr.State = "CLOSED"
		}
		out = append(out, pr)
	}
	return out, nil
}

func (d *DemoGitHub) ClosePull(_ context.Context, repo string, number int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed == nil {
		d.closed = map[string]bool{}
	}
	d.closed[fmt.Sprintf("%s#%d", deliveryRepo(repo), number)] = true
	return nil
}

func (d *DemoGitHub) DeleteBranch(_ context.Context, repo, branch string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.deleted == nil {
		d.deleted = map[string]bool{}
	}
	d.deleted[deliveryRepo(repo)+":"+branch] = true
	return nil
}

func (d *DemoGitHub) PullDetails(ctx context.Context, repo string, number int) (PullDetails, error) {
	repo = deliveryRepo(repo)
	prs, err := d.demoPRs(ctx)
	if err != nil {
		return PullDetails{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := len(prs) - 1; i >= 0; i-- {
		p := prs[i]
		if p.Repo != repo || p.Number == nil || *p.Number != number {
			continue
		}
		st := strings.ToUpper(p.State)
		if d.closed[fmt.Sprintf("%s#%d", repo, number)] {
			st = "CLOSED"
		}
		hr := deliveryRepo(p.HeadRepo)
		if hr == "" {
			hr = repo
		}
		base := p.Base
		if base == "" {
			base = "main"
		}
		head := p.Head
		if head == "" {
			head = "d000000000000000000000000000000000000001"
		}
		return PullDetails{
			Repo:     repo,
			HeadRepo: hr,
			Number:   number,
			URL:      p.URL,
			Branch:   p.Branch,
			Base:     base,
			Head:     head,
			State:    st,
			Draft:    p.Draft,
			Title:    p.Title,
			Body:     p.Body,
		}, nil
	}
	return PullDetails{}, fmt.Errorf("pull request %s#%d not found", repo, number)
}

func (d *DemoGitHub) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	repo = deliveryRepo(repo)
	d.mu.Lock()
	deleted := d.deleted[repo+":"+branch]
	d.mu.Unlock()
	if deleted {
		return "", fmt.Errorf("branch %s not found in %s", branch, repo)
	}
	states, err := d.Store.States(ctx)
	if err != nil {
		return "", err
	}
	keys := make([]string, 0, len(states))
	for k := range states {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		st := states[k]
		var f struct {
			Workstream struct{ Repo string } `json:"workstream"`
			PRs        []trackedPull         `json:"prs"`
		}
		if json.Unmarshal(st, &f) != nil {
			continue
		}
		wsRepo := deliveryRepo(f.Workstream.Repo)
		for _, p := range f.PRs {
			hr := deliveryRepo(p.HeadRepo)
			if hr == "" {
				hr = deliveryRepo(p.Repo)
			}
			if hr == "" {
				hr = wsRepo
			}
			if strings.EqualFold(hr, repo) && p.Branch == branch && p.Head != "" {
				return p.Head, nil
			}
		}
	}
	return "", fmt.Errorf("branch %s not found in %s", branch, repo)
}
