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
// Neighbor: enough to recognise the PR under a stack's bottom layer and who
// may edit it. GitHub has the rest.
type neighbor struct {
	WS     string          `json:"ws"`
	Phase  string          `json:"phase"`
	Stages []string        `json:"stages,omitempty"`
	PR     json.RawMessage `json:"pr"`
}

// neighbors lists the pull requests in repo that workstreams other than ws
// record, including those a build confirmed since its last step.
func (s *Store) neighbors(ctx context.Context, ws, repo string) ([]neighbor, error) {
	type pull struct {
		Repo        string `json:"repo"`
		HeadRepo    string `json:"headRepo"`
		Branch      string `json:"branch"`
		Number      *int   `json:"number"`
		URL         string `json:"url"`
		CreatedHere bool   `json:"createdHere"`
		Assigned    *bool  `json:"assigned"`
		Retired     bool   `json:"retired"`
	}
	type saved struct {
		id, phase  string
		Workstream struct {
			Repo   string
			Stages []string
		}
		PRs        []pull
		ReceiptSeq int64
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,phase,state FROM workstreams WHERE id<>? ORDER BY id`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []saved
	for rows.Next() {
		var w saved
		var raw []byte
		if err := rows.Scan(&w.id, &w.phase, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, fmt.Errorf("%s: %w", w.id, err)
		}
		if strings.EqualFold(deliveryRepo(w.Workstream.Repo), deliveryRepo(repo)) {
			all = append(all, w)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	out := []neighbor{}
	for _, w := range all {
		receipts, _, err := readReceipts(ctx, s.db, w.id, w.ReceiptSeq, false)
		if err != nil {
			return nil, err
		}
		for _, raw := range receipts {
			var r struct{ Observed pull }
			if err := json.Unmarshal(raw, &r); err != nil {
				return nil, fmt.Errorf("%s: %w", w.id, err)
			}
			if r.Observed.Number == nil {
				continue
			}
			i := slices.IndexFunc(w.PRs, func(p pull) bool { return p.Number != nil && *p.Number == *r.Observed.Number })
			if i < 0 {
				w.PRs = append(w.PRs, r.Observed)
			} else if r.Observed.Retired {
				w.PRs[i].Retired = true
			}
		}
		for _, p := range w.PRs {
			if p.Number == nil {
				continue
			}
			p.Repo = cmp.Or(deliveryRepo(p.Repo), deliveryRepo(w.Workstream.Repo))
			p.HeadRepo = cmp.Or(deliveryRepo(p.HeadRepo), p.Repo)
			pr, err := json.Marshal(p)
			if err != nil {
				return nil, err
			}
			out = append(out, neighbor{WS: w.id, Phase: w.phase, Stages: w.Workstream.Stages, PR: pr})
		}
	}
	return out, nil
}

// mergePollUnchanged reports whether a merge-poll tick of ws (in deliver,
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
