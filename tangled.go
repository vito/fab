package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// tangledRefs is how Tangled names repositories and pull requests:
// tangled.org/<handle>/<name>, where the handle is a domain name.
type tangledRefs struct{}

var tangledRepo = regexp.MustCompile(`^tangled\.org/[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+/[A-Za-z0-9_.-]+$`)

func (tangledRefs) Name() string { return "Tangled" }

func (tangledRefs) Needs() string { return "adapter for it" }

func (tangledRefs) Repo(ref string) (string, bool) {
	repo := trimRepo(ref)
	return repo, tangledRepo.MatchString(repo)
}

func (t tangledRefs) Pull(ref string) (string, int, bool) {
	if at := strings.LastIndex(ref, "/pulls/"); at >= 0 && strings.HasPrefix(ref, "http") {
		ref = ref[:at] + "#" + strings.TrimSuffix(ref[at+len("/pulls/"):], "/")
	}
	repo, n, ok := cutPullNumber(ref)
	if !ok {
		return "", 0, false
	}
	repo, ok = t.Repo(repo)
	return repo, n, ok
}

func (tangledRefs) PullURL(repo string, number int) string {
	return fmt.Sprintf("https://%s/pulls/%d", repo, number)
}

// PushRemotes are none: a push goes to the server that has the repository,
// which its name doesn't say. fab's own don't ask for approval.
func (tangledRefs) PushRemotes(string) []string { return nil }

// Deletes is what the owner has to do himself: it needs his password, which
// only the engine is given (forge/tangled.dang).
func (tangledRefs) Deletes(repo string) error {
	return fmt.Errorf("fab reads Tangled without logging in: delete it at https://%s/branches", repo)
}

// Tangled is tangled.org's public repositories, read without logging in.
type Tangled struct {
	tangledRefs
	// API and Knot are the servers to ask, for tests. By default
	// api.tangled.org, and the one each repository is on.
	API, Knot string
	// DID is the one saved for a repository, or "": its owner's handle can
	// change, and then its name finds nothing, or another's.
	DID func(ctx context.Context, repo string) string
}

// TangledDID is what the factory saved for a repository on Tangled.
func (s *Store) TangledDID(ctx context.Context, repo string) string {
	rows, err := s.db.QueryContext(ctx, `SELECT repo,json_extract(state,'$.repoId') FROM workstreams
 WHERE repo LIKE '%tangled.org/%' AND json_extract(state,'$.repoId')<>'' ORDER BY updated_at DESC`)
	if err != nil {
		return ""
	}
	defer rows.Close()
	for rows.Next() {
		var name, did string
		if rows.Scan(&name, &did) == nil && strings.EqualFold(repoName(name), repo) {
			return did
		}
	}
	return ""
}

// tangledID is what a repository's name stands for.
type tangledID struct {
	DID, Owner, Name, Knot string
}

type tangledPatch struct {
	Ticket string
	Head   struct{ OID string }
	Source struct{ Branch, Repo string }
}

var errTangledNotFound = errors.New("not found")

func (t Tangled) get(ctx context.Context, server, method string, query url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	fail := func(err error) error { return fmt.Errorf("Tangled: %s: %w", method, err) }
	req, err := http.NewRequestWithContext(ctx, "GET", server+"/xrpc/"+method+"?"+query.Encode(), nil)
	if err != nil {
		return fail(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fail(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var said struct{ Error, Message string }
		json.NewDecoder(resp.Body).Decode(&said)
		if resp.StatusCode == http.StatusNotFound || said.Error == "RecordNotFound" {
			return fail(fmt.Errorf("%w: %s", errTangledNotFound, said.Message))
		}
		return fail(fmt.Errorf("%s: %s", resp.Status, said.Message))
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fail(err)
	}
	return nil
}

func (t Tangled) api(ctx context.Context, method string, query url.Values, out any) error {
	server := t.API
	if server == "" {
		server = "https://api.tangled.org"
	}
	return t.get(ctx, server, method, query, out)
}

// identity is an account by its handle or its DID.
func (t Tangled) identity(ctx context.Context, who string) (did, handle string, err error) {
	var doc struct{ DID, Handle string }
	err = t.api(ctx, "blue.microcosm.identity.resolveMiniDoc", url.Values{"identifier": {who}}, &doc)
	return doc.DID, doc.Handle, err
}

type tangledView struct {
	URI, Knot string
	Value     struct {
		Declaration struct{ Name, Owner string }
	}
}

func (v tangledView) id() (tangledID, error) {
	did, _, _ := strings.Cut(strings.TrimPrefix(v.URI, "at://"), "/")
	d := v.Value.Declaration
	if !strings.HasPrefix(did, "did:") || v.Knot == "" || strings.ContainsAny(v.Knot, "/@?#") {
		return tangledID{}, fmt.Errorf("Tangled: unexpected repository %+v", v)
	}
	return tangledID{DID: did, Owner: d.Owner, Name: d.Name, Knot: v.Knot}, nil
}

func (t Tangled) resolve(ctx context.Context, repo string) (tangledID, error) {
	parts := strings.Split(repo, "/")
	if len(parts) != 3 {
		return tangledID{}, fmt.Errorf("%s is not a repository on Tangled", repo)
	}
	if t.DID != nil {
		if did := t.DID(ctx, repo); did != "" {
			return t.byDID(ctx, did)
		}
	}
	owner, _, err := t.identity(ctx, parts[1])
	if err != nil {
		return tangledID{}, err
	}
	var v tangledView
	if err := t.api(ctx, "org.tangled.temp.repo.getRepoByName", url.Values{"owner": {owner}, "name": {parts[2]}}, &v); err != nil {
		return tangledID{}, err
	}
	return v.id()
}

func (t Tangled) byDID(ctx context.Context, did string) (tangledID, error) {
	var v tangledView
	if err := t.api(ctx, "org.tangled.repo.getRepoByRepoDid", url.Values{"repoDid": {did}}, &v); err != nil {
		return tangledID{}, err
	}
	return v.id()
}

// named is a repository's name, from its DID.
func (t Tangled) named(ctx context.Context, did string) (string, error) {
	id, err := t.byDID(ctx, did)
	if err != nil {
		return "", err
	}
	_, handle, err := t.identity(ctx, id.Owner)
	return "tangled.org/" + handle + "/" + id.Name, err
}

func (t Tangled) branches(ctx context.Context, repo string) (map[string]string, error) {
	id, err := t.resolve(ctx, repo)
	if err != nil {
		return nil, err
	}
	heads := map[string]string{}
	query := url.Values{"repo": {id.DID}, "limit": {"100"}}
	for {
		var page struct {
			Branches []struct{ Name, OID string }
			Cursor   string
		}
		if err := t.api(ctx, "org.tangled.temp.git.listBranches", query, &page); err != nil {
			return nil, err
		}
		for _, b := range page.Branches {
			heads[b.Name] = b.OID
		}
		if page.Cursor == "" || len(page.Branches) == 0 {
			return heads, nil
		}
		query.Set("cursor", page.Cursor)
	}
}

func (t Tangled) Branches(ctx context.Context, repo, prefix string) ([]string, error) {
	heads, err := t.branches(ctx, repo)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for name := range heads {
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

func (t Tangled) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	heads, err := t.branches(ctx, repo)
	if err != nil {
		return "", err
	}
	if heads[branch] == "" {
		return "", fmt.Errorf("Tangled: %s has no branch %s", repo, branch)
	}
	return heads[branch], nil
}

type tangledPull struct {
	State, TargetBranch string
	Title, Body         struct{ Text string }
}

// pull is a pull request with the version it shows, which is nil if it has
// none yet. The API's word is as good as the site's.
func (t Tangled) pull(ctx context.Context, repo tangledID, number int) (tangledPull, *tangledPatch, error) {
	uri := fmt.Sprintf("at://%s/org.tangled.track.ticket/%d", repo.DID, number)
	var p tangledPull
	if err := t.api(ctx, "org.tangled.track.getTicketView", url.Values{"uri": {uri}}, &p); err != nil {
		return p, nil, err
	}
	// "completed" is what an accepted issue is too.
	state := map[string]string{"open": "OPEN", "closed": "CLOSED", "completed": "MERGED"}[p.State]
	if p.TargetBranch == "" || state == "" {
		return p, nil, fmt.Errorf("Tangled: %d is not a pull request (%q)", number, p.State)
	}
	p.State = state
	var versions struct {
		Items []struct{ Value tangledPatch }
	}
	if err := t.api(ctx, "org.tangled.temp.review.listPatches", url.Values{"ticket": {uri}, "order": {"desc"}, "limit": {"1"}}, &versions); err != nil {
		return p, nil, err
	}
	if len(versions.Items) == 0 {
		return p, nil, nil
	}
	return p, &versions.Items[0].Value, nil
}

func (t Tangled) shown(ctx context.Context, repo string, number int) (tangledPull, tangledPatch, error) {
	id, err := t.resolve(ctx, repo)
	if err != nil {
		return tangledPull{}, tangledPatch{}, err
	}
	p, shows, err := t.pull(ctx, id, number)
	if err != nil {
		return p, tangledPatch{}, err
	}
	if shows == nil {
		return p, tangledPatch{}, fmt.Errorf("Tangled: %s#%d has no version", repo, number)
	}
	return p, *shows, nil
}

func (t Tangled) PullState(ctx context.Context, repo string, number int) (string, error) {
	p, _, err := t.shown(ctx, repo, number)
	return p.State, err
}

func (t Tangled) MergedHead(ctx context.Context, repo string, number int, branch string) (string, error) {
	p, shows, err := t.shown(ctx, repo, number)
	if err != nil || p.State != "MERGED" || shows.Source.Branch != branch {
		return "", err
	}
	return shows.Head.OID, nil
}

// Pulls asks the repository's own server, a page of versions at a time:
// nothing lists the pull requests from a branch.
func (t Tangled) Pulls(ctx context.Context, repo, branch string) ([]ForgePull, error) {
	id, err := t.resolve(ctx, repo)
	if err != nil {
		return nil, err
	}
	server := t.Knot
	if server == "" {
		server = "https://" + id.Knot
	}
	numbers := []int{}
	query := url.Values{"repo": {id.DID}, "collection": {"org.tangled.review.patch"}, "limit": {"100"}}
	for {
		var page struct {
			Records []struct{ Value tangledPatch }
			Cursor  string
		}
		if err := t.get(ctx, server, "com.atproto.repo.listRecords", query, &page); err != nil {
			return nil, err
		}
		for _, r := range page.Records {
			n, err := strconv.Atoi(r.Value.Ticket)
			if err == nil && r.Value.Source.Branch == branch && !slices.Contains(numbers, n) {
				numbers = append(numbers, n)
			}
		}
		if page.Cursor == "" || len(page.Records) == 0 {
			break
		}
		query.Set("cursor", page.Cursor)
	}
	slices.Sort(numbers)
	pulls := []ForgePull{}
	for _, n := range numbers {
		p, shows, err := t.pull(ctx, id, n)
		if err != nil {
			return nil, err
		}
		if shows == nil {
			continue
		}
		from := repo
		if shows.Source.Repo != "" && shows.Source.Repo != id.DID {
			if from, err = t.named(ctx, shows.Source.Repo); err != nil {
				return nil, err
			}
		}
		pulls = append(pulls, ForgePull{Number: n, URL: t.PullURL(repo, n), State: p.State, Branch: shows.Source.Branch, Fork: from != repo, HeadRepo: from})
	}
	return pulls, nil
}

func (t Tangled) PullDetails(ctx context.Context, repo string, number int) (PullDetails, error) {
	id, err := t.resolve(ctx, repo)
	if err != nil {
		return PullDetails{}, err
	}
	p, shows, err := t.shown(ctx, repo, number)
	if err != nil {
		return PullDetails{}, err
	}
	if shows.Source.Branch == "" {
		return PullDetails{}, fmt.Errorf("Tangled: %s#%d comes from no branch that fab could push to", repo, number)
	}
	from := repo
	if shows.Source.Repo != "" && shows.Source.Repo != id.DID {
		if from, err = t.named(ctx, shows.Source.Repo); err != nil {
			return PullDetails{}, err
		}
	}
	head := shows.Head.OID
	if p.State == "OPEN" {
		if head, err = t.BranchHead(ctx, from, shows.Source.Branch); err != nil {
			return PullDetails{}, err
		}
	}
	return PullDetails{
		Repo: repo, HeadRepo: from, Number: number, URL: t.PullURL(repo, number),
		Branch: shows.Source.Branch, Base: p.TargetBranch, Head: head,
		State: p.State, Title: p.Title.Text, Body: p.Body.Text,
	}, nil
}

func (t Tangled) ClosePull(_ context.Context, repo string, number int) error {
	return fmt.Errorf("fab reads Tangled without logging in: close it at %s", t.PullURL(repo, number))
}

func (t Tangled) DeleteBranch(_ context.Context, repo, _ string) error { return t.Deletes(repo) }
