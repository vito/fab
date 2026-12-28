package fab

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// PullPoller reads a pull request's state on GitHub without an engine
// session: "OPEN", "MERGED" or "CLOSED".
type PullPoller interface {
	PullState(ctx context.Context, repo string, number int) (string, error)
}

// GHPulls reads pull requests with the host's `gh` (logged in, as the
// README asks), so a merge poll of a workstream whose session was released
// opens no session: housekeeping stays out of the engine.
type GHPulls struct {
	// Command is gh's argv prefix, default ["gh"].
	Command []string
}

func (g GHPulls) PullState(ctx context.Context, repo string, number int) (string, error) {
	argv := g.Command
	if len(argv) == 0 {
		argv = []string{"gh"}
	}
	args := append(argv[1:len(argv):len(argv)], "pr", "view", fmt.Sprint(number), "--repo", repo, "--json", "state")
	cmd := exec.CommandContext(ctx, argv[0], args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = 5 * time.Second // don't wait on a child that kept its pipes
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("gh pr view %d --repo %s: %w: %s", number, repo, err, strings.TrimSpace(stderr.String()))
	}
	var pr struct{ State string }
	if err := json.Unmarshal(out, &pr); err != nil || pr.State == "" {
		return "", fmt.Errorf("gh pr view %d --repo %s: unexpected output %q", number, repo, truncate(string(out), 200))
	}
	return strings.ToUpper(pr.State), nil
}

// trackedPull is a pull request in the factory's state.prs.
type trackedPull struct {
	ID                string `json:"id,omitempty"`
	Repo              string `json:"repo"`
	HeadRepo          string `json:"headRepo,omitempty"`
	Branch            string `json:"branch"`
	Base              string `json:"base,omitempty"`
	Title             string `json:"title,omitempty"`
	Body              string `json:"body,omitempty"`
	Number            *int   `json:"number"`
	URL               string `json:"url"`
	State             string `json:"state"`
	Draft             bool   `json:"draft"`
	Head              string `json:"head,omitempty"`
	PinnedHead        string `json:"pinnedHead,omitempty"`
	Ownership         string `json:"ownership,omitempty"`
	DescriptionPolicy string `json:"descriptionPolicy,omitempty"`
	CreatedBranch     *bool  `json:"createdBranch,omitempty"`
	Assigned          *bool  `json:"assigned,omitempty"`
	Retired           bool   `json:"retired,omitempty"`
	LastReviewedHead  string `json:"lastReviewedHead,omitempty"`
	LastSyncedHead    string `json:"lastSyncedHead,omitempty"`
	LastSyncedRound   *int   `json:"lastSyncedRound,omitempty"`
	Images            string `json:"images,omitempty"`
}

// isOwned reports whether fab owns this pull request. Legacy schema-1 records
// without an explicit ownership field fall back to the fab/<ws>/<N>-<slug> prefix.
func (t trackedPull) isOwned(ws string) bool {
	if t.Ownership != "" {
		return t.Ownership == "owned"
	}
	return deliveryLayer(ws, t.Branch)
}

// isCreatedBranch reports whether fab created this pull request's branch.
// Legacy schema-1 records without createdBranch fall back to ownership / prefix.
func (t trackedPull) isCreatedBranch(ws string) bool {
	if t.CreatedBranch != nil {
		return *t.CreatedBranch
	}
	if t.Ownership != "" {
		return t.Ownership == "owned"
	}
	return deliveryLayer(ws, t.Branch)
}

// neighbor is a pull request another workstream records, as the factory's
// Neighbor: enough to recognise the PR a branch belongs to and who may edit
// it. GitHub has the rest.
type neighbor struct {
	WS     string          `json:"ws"`
	Phase  string          `json:"phase"`
	Stages json.RawMessage `json:"stages,omitempty"`
	PR     neighborPull    `json:"pr"`
}

type neighborPull struct {
	Repo        string `json:"repo"`
	HeadRepo    string `json:"headRepo"`
	Branch      string `json:"branch"`
	Number      int    `json:"number"`
	URL         string `json:"url"`
	CreatedHere bool   `json:"createdHere"`
	Assigned    *bool  `json:"assigned"`
	Retired     bool   `json:"retired"`
}

// neighbors lists the pull requests from branch that workstreams of ws's
// repository, other than ws, record: including those a build confirmed since
// its last step, and from forks, as the factory tells them apart.
func (s *Store) neighbors(ctx context.Context, ws, branch string) ([]neighbor, error) {
	w, _, err := s.Workstream(ctx, ws)
	if err != nil {
		return nil, err
	}
	repo := deliveryRepo(w.Repo)
	rows, err := s.db.QueryContext(ctx, `SELECT id,repo FROM workstreams WHERE id<>?`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id, other string
		if err := rows.Scan(&id, &other); err != nil {
			return nil, err
		}
		if strings.EqualFold(deliveryRepo(other), repo) {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	in, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	read := func(query string) ([]neighbor, error) {
		rows, err := s.db.QueryContext(ctx, query, string(in), branch)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []neighbor
		for rows.Next() {
			var n neighbor
			var stages, pr []byte
			if err := rows.Scan(&n.WS, &n.Phase, &stages, &pr); err != nil {
				return nil, err
			}
			if err := json.Unmarshal(pr, &n.PR); err != nil {
				return nil, fmt.Errorf("%s: %w", n.WS, err)
			}
			n.Stages = stages
			n.PR.Repo = cmp.Or(deliveryRepo(n.PR.Repo), repo)
			n.PR.HeadRepo = cmp.Or(deliveryRepo(n.PR.HeadRepo), n.PR.Repo)
			out = append(out, n)
		}
		return out, rows.Err()
	}
	// Receipts first: a step that settles one meanwhile puts it in the state.
	recent, err := read(`SELECT w.id,w.phase,json_extract(w.state,'$.workstream.stages'),json_extract(s.payload,'$.observed')
 FROM submissions s JOIN workstreams w ON w.id=s.ws
 WHERE s.ws IN (SELECT value FROM json_each(?1)) AND s.slot LIKE 'receipt:%'
 AND s.seq>coalesce(json_extract(w.state,'$.receiptSeq'),0)
 AND NOT EXISTS (SELECT 1 FROM submissions n WHERE n.ws=s.ws AND n.slot=s.slot AND n.seq>s.seq)
 AND json_extract(s.payload,'$.observed.branch')=?2 AND json_extract(s.payload,'$.observed.number') IS NOT NULL
 ORDER BY s.seq`)
	if err != nil {
		return nil, err
	}
	out, err := read(`SELECT w.id,w.phase,json_extract(w.state,'$.workstream.stages'),p.value
 FROM workstreams w, json_each(w.state,'$.prs') p
 WHERE w.id IN (SELECT value FROM json_each(?1))
 AND json_extract(p.value,'$.branch')=?2 AND json_extract(p.value,'$.number') IS NOT NULL
 ORDER BY w.id,p.key`)
	if err != nil {
		return nil, err
	}
	for _, r := range recent {
		i := slices.IndexFunc(out, func(n neighbor) bool { return n.WS == r.WS && n.PR.Number == r.PR.Number })
		if i < 0 {
			out = append(out, r)
		} else if r.PR.Retired {
			out[i].PR.Retired = true
		}
	}
	return out, nil
}// mergePollUnchanged reports whether a merge-poll tick of ws (in deliver,
// needing no session) would only find what the state already says: every
// pull request it tracks still open on GitHub, as read by r.Pulls. Then the
// tick is skipped, and no session opens for it. Anything else (a merge, a
// close, a pull request not opened yet, gh failing) ticks as before: the
// factory decides what follows.
//
// Whether the session is still held doesn't matter: its worker may be
// releasing it right now, and a tick queued meanwhile would open another.
func (r *Runner) mergePollUnchanged(ctx context.Context, ws string) bool {
	if r.Pulls == nil {
		return false
	}
	if _, ok := r.Sessions.(heldSessions); !ok {
		return false
	}
	// Read it again: the ticker's list can predate its delivery.
	w, raw, err := r.Store.Workstream(ctx, ws)
	if err != nil || w.Phase != "deliver" || !idlePhase(w.Phase, State(raw)) || r.waitsOn(ctx, ws) {
		return false
	}
	var st struct {
		Workstream struct{ Repo string } `json:"workstream"`
		PRs        []trackedPull         `json:"prs"`
		// PollErrors counts the factory's failed reads in a row; only its
		// next good read resets it, so that one must reach the factory.
		PollErrors int `json:"pollErrors"`
	}
	if json.Unmarshal(raw, &st) != nil || len(st.PRs) == 0 || st.PollErrors > 0 {
		return false
	}
	polled := 0
	for _, p := range st.PRs {
		if p.Retired || p.Ownership == "external" {
			continue // poll owned PRs only
		}
		if p.Number == nil {
			return false
		}
		if !strings.EqualFold(p.State, "OPEN") {
			continue // merged earlier: settled
		}
		polled++
		repo := p.Repo
		if repo == "" {
			repo = st.Workstream.Repo
		}
		// Bounded: the ticker waits on this, and ticks every workstream.
		pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		got, err := r.Pulls.PullState(pctx, repoName(repo), *p.Number)
		cancel()
		if err != nil {
			r.pullErr(w.ID, err)
			return false
		}
		if got != "OPEN" {
			return false
		}
	}
	if polled == 0 {
		return false
	}
	r.mu.Lock()
	delete(r.pullErrs, w.ID)
	r.mu.Unlock()
	return true
}

// pullErr logs a failed merge poll, once per distinct error per workstream.
func (r *Runner) pullErr(ws string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pullErrs == nil {
		r.pullErrs = map[string]string{}
	}
	if r.pullErrs[ws] == err.Error() {
		return
	}
	r.pullErrs[ws] = err.Error()
	log.Printf("%s: merge poll: %v (ticking the factory instead)", ws, err)
}
