package fab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os/exec"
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

func (t trackedPull) isAssignedOrCreated(ws string) bool {
	if t.isCreatedBranch(ws) {
		return true
	}
	if t.Assigned != nil {
		return *t.Assigned
	}
	return true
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

// mergePollUnchanged reports whether a merge-poll tick of ws (in deliver,
// its session released) would only find what the state already says: every
// pull request it tracks still open on GitHub, as read by r.Pulls. Then the
// tick is skipped, and no session opens for it. Anything else (a merge, a
// close, a pull request not opened yet, gh failing) ticks as before: the
// factory decides what follows.
func (r *Runner) mergePollUnchanged(ctx context.Context, w Workstream) bool {
	if r.Pulls == nil || w.Phase != "deliver" {
		return false
	}
	if hs, ok := r.Sessions.(heldSessions); !ok || hs.Held(w.ID) {
		return false // a held session's tick costs nothing new
	}
	_, raw, err := r.Store.Workstream(ctx, w.ID)
	if err != nil || !idlePhase(w.Phase, State(raw)) {
		return false
	}
	var st struct {
		Workstream struct{ Repo string } `json:"workstream"`
		PRs        []trackedPull         `json:"prs"`
		PendingOps []json.RawMessage     `json:"pendingOps"`
		// PollErrors counts the factory's failed reads in a row; only its
		// next good read resets it, so that one must reach the factory.
		PollErrors int `json:"pollErrors"`
	}
	if json.Unmarshal(raw, &st) != nil || len(st.PRs) == 0 || len(st.PendingOps) > 0 || st.PollErrors > 0 {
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
