package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"
)

// Steps, ordinary releases and direct agent operations share access.
// Upgrades and model changes need exclusive use without waiting. A
// later event is durable as usual; its step uses the replacement session.
func (r *Runner) sessionLock(ws string) *sync.RWMutex {
	v, _ := r.sessionUse.LoadOrStore(ws, new(sync.RWMutex))
	return v.(*sync.RWMutex)
}

var errUpgrading = errors.New("session change in progress")

type upgradeTarget struct {
	client *Client
	info   HolderInfo
	agents []AgentRow
}

// Bind the click to the holder shown, including when there is no Cloud
// trace. Never send the client or the holder's session token to the UI.
func generation(info HolderInfo) string {
	return fmt.Sprintf("%d:%d", info.PID, info.Started.UnixNano())
}

func (r *Runner) upgradeTarget(ctx context.Context, ws, expected string) (*upgradeTarget, error) {
	w, raw, err := r.Store.Workstream(ctx, ws)
	if err != nil {
		return nil, err
	}
	hs, ok := r.Sessions.(heldSessioner)
	if !ok {
		return nil, errors.New("no engine session")
	}
	c, info, held := hs.HeldSession(ws)
	if !held || c == nil || info.Name != ws || info.Housekeeping || idlePhase(w.Phase, State(raw)) {
		return nil, errors.New("no long-lived session to upgrade")
	}
	if expected != "" && expected != generation(info) {
		return nil, errors.New("the session changed; check again")
	}
	if len(w.WaitingOn) > 0 || w.Phase == "build" {
		return nil, errors.New("build in progress or paused; finish and push first")
	}
	t, err := r.idleTarget(ctx, ws, c, info, nil)
	if err != nil {
		return nil, err
	}
	var builders []string
	for _, a := range t.agents {
		if a.Role == "builder" {
			builders = append(builders, a.Handle)
		}
	}
	if err := r.checkPushed(ctx, w, raw, c, builders); err != nil {
		return nil, err
	}
	return t, nil
}

func (r *Runner) idleTarget(ctx context.Context, ws string, c *Client, info HolderInfo, finishRoster []StateAgent) (*upgradeTarget, error) {
	if err := r.upgradeQuiet(ctx, ws, c, info); err != nil {
		return nil, err
	}
	agents, err := r.Store.Agents(ctx, ws)
	if err != nil {
		return nil, err
	}
	ended, err := r.endedTraces(ctx, ws, info)
	if err != nil {
		return nil, err
	}
	t := &upgradeTarget{client: c, info: info}
	for _, a := range agents {
		if a.Waiting {
			return nil, fmt.Errorf("waiting for %s %s to settle", a.Role, a.Handle)
		}
		if a.State == "RELEASED" || ended[a.TraceID] {
			continue
		}
		t.agents = append(t.agents, a)
	}
	return t, t.checkIdle(ctx, finishRoster)
}

// Ordinary release leaves STOPPED and LOST rows in the ledger. Only
// a unique trace of an ended workstream session proves a handle is
// historical. Housekeeping shares a trace; the holder outranks the
// ledger even if its generation was mistakenly marked ended.
func (r *Runner) endedTraces(ctx context.Context, ws string, info HolderInfo) (map[string]bool, error) {
	sessions, err := r.Store.WSSessions(ctx, ws)
	if err != nil {
		return nil, err
	}
	ended := make(map[string]bool)
	for _, s := range sessions {
		_, seen := ended[s.TraceID]
		current := s.TraceID == info.TraceID || (s.PID == info.PID && s.StartedAt.Equal(info.Started))
		ended[s.TraceID] = !seen && s.TraceID != "" && !s.Housekeeping && s.EndedAt != nil && !current
	}
	return ended, nil
}

func (r *Runner) upgradeQuiet(ctx context.Context, ws string, c *Client, info HolderInfo) error {
	r.mu.Lock()
	busy := r.stepping[ws] || r.deleting[ws]
	r.mu.Unlock()
	if busy {
		return errors.New("step or deletion in progress")
	}
	if ps, err := r.Store.Prompts(ctx, PromptQuery{WS: ws, Pending: true}); err != nil {
		return err
	} else if len(ps) != 0 {
		return errors.New("pending engine prompt")
	}
	// The queue follower may not have seen the latest prompt yet.
	ps, err := c.Prompts(ctx)
	if err != nil && (info.PromptQueue == PromptQueueQueued || !(errors.Is(err, ErrNoPromptQueue) || errors.Is(err, ErrPromptQueueRefused))) {
		return fmt.Errorf("cannot check the prompt queue: %w", err)
	}
	if len(ps) > 0 {
		return errors.New("pending engine prompt")
	}
	if pending, err := r.Store.PendingEvents(ctx, ws); err != nil {
		return err
	} else if len(pending) > 0 {
		return fmt.Errorf("pending %s event", pending[0].Kind)
	}
	return nil
}

func (t *upgradeTarget) checkIdle(ctx context.Context, finishRoster []StateAgent) error {
	// Only IDLE guarantees both a completed turn and an empty mailbox.
	// In particular FAILED can have queued messages and STOPPED can restart.
	for _, a := range t.agents {
		var data struct{ Agent struct{ State string } }
		if err := t.client.Query(ctx, `query($h: String!) { agent(handle: $h) { state } }`, map[string]any{"h": a.Handle}, &data); err != nil {
			return fmt.Errorf("cannot check %s %s: %w", a.Role, a.Handle, err)
		}
		// Check live even for temporary reviewers and replaced agents: a
		// new send restarts them. Only Finish supplies a current roster;
		// Upgrade still needs an idle workspace for every builder.
		if data.Agent.State == "STOPPED" {
			replaced := len(finishRoster) > 0 && !slices.ContainsFunc(finishRoster, func(active StateAgent) bool {
				return active.Handle == a.Handle
			})
			if a.Role == "gate" || replaced {
				continue
			}
		}
		if data.Agent.State != "IDLE" {
			return fmt.Errorf("%s %s is not idle (%s); finish any pending messages first", a.Role, a.Handle, data.Agent.State)
		}
	}
	return nil
}

// Upgrade still verifies saved heads from pre-cutover sessions.
func latestPull(prs []trackedPull, branch string) *trackedPull {
	for i := len(prs) - 1; i >= 0; i-- {
		p := &prs[i]
		if p.Branch == branch && p.Number != nil && *p.Number > 0 {
			return p
		}
	}
	return nil
}

type planHeads struct {
	Layers []struct{ Branch, Head string }
}

func (plan planHeads) mergedPrefix(prs []trackedPull) int {
	n := 0
	for n < len(plan.Layers)-1 {
		p := latestPull(prs, plan.Layers[n].Branch)
		if p == nil || p.State != "MERGED" {
			break
		}
		n++
	}
	return n
}

// The factory records the remote heads it observed, not the workspace it
// left behind. Even an idle builder can have later local edits or commits.
func (r *Runner) checkPushed(ctx context.Context, w Workstream, raw []byte, c *Client, builders []string) error {
	var state struct {
		Plan      planHeads
		PRs       []trackedPull
		LastBuild struct{ Head string }
		Failure   struct {
			Pending  string
			Steers   []struct{}
			Guidance []string
		}
		PendingSteers []string
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	f := state.Failure
	if len(state.PendingSteers) > 0 || f.Pending != "" || len(f.Steers) > 0 || len(f.Guidance) > 0 {
		return errors.New("messages pending for the builder")
	}
	if len(state.Plan.Layers) == 0 {
		for _, p := range state.PRs {
			if p.Number != nil && !p.Retired {
				state.Plan.Layers = append(state.Plan.Layers, struct{ Branch, Head string }{p.Branch, p.Head})
			}
		}
	}
	layers := state.Plan.Layers
	if len(layers) == 0 && (len(builders) > 0 || state.LastBuild.Head != "") {
		return errors.New("no pushed plan to resume from")
	}
	// A lower PR can merge before Build (empty head) or after it
	// (saved SHA). Refresh only a contiguous prefix, never the tip.
	// This is local proof for Upgrade; the factory refreshes on Retry.
	if r.Pulls != nil {
		for i := state.Plan.mergedPrefix(state.PRs); i < len(layers)-1; i++ {
			latest := latestPull(state.PRs, layers[i].Branch)
			if latest != nil && latest.State == "MERGED" {
				continue
			}
			if latest == nil || (latest.State != "OPEN" && latest.State != "CLOSED") {
				break
			}
			status, err := r.Pulls.PullState(ctx, repoName(w.Repo), *latest.Number)
			if err != nil {
				return fmt.Errorf("cannot verify PR #%d: %w", *latest.Number, err)
			}
			if status != "MERGED" {
				break
			}
			latest.State = status
		}
	}
	active := layers[state.Plan.mergedPrefix(state.PRs):]
	for _, layer := range active {
		if !planBranch.MatchString(layer.Branch) || layer.Head == "" {
			return fmt.Errorf("no pushed head for %s", layer.Branch)
		}
		gh, ok := r.GitHub.(BranchHeadReader)
		if !ok {
			return errors.New("cannot verify pushed heads without gh")
		}
		repo := repoName(w.Repo)
		if p := latestPull(state.PRs, layer.Branch); p != nil && p.HeadRepo != "" {
			repo = repoName(p.HeadRepo)
		}
		head, err := gh.BranchHead(ctx, repo, layer.Branch)
		// After the final merge, the deleted tip still needs proof of
		// the exact push. Never substitute a cached PR head or relax the
		// workspace check below. A moved ref still fails as before.
		if (err != nil || head == "") && len(active) == 1 && len(layers) > 1 {
			pr := latestPull(state.PRs, layer.Branch)
			reader, ok := r.Pulls.(interface {
				MergedHead(context.Context, string, int, string) (string, error)
			})
			if ok && pr != nil && (pr.State == "OPEN" || pr.State == "CLOSED" || pr.State == "MERGED") {
				merged, lookupErr := reader.MergedHead(ctx, repoName(w.Repo), *pr.Number, layer.Branch)
				if lookupErr != nil {
					return fmt.Errorf("cannot verify PR #%d: %w", *pr.Number, lookupErr)
				}
				if merged == layer.Head {
					continue
				}
			}
		}
		if err != nil {
			return fmt.Errorf("cannot verify %s: %w", layer.Branch, err)
		}
		if head != layer.Head {
			return fmt.Errorf("%s no longer points to %s", layer.Branch, layer.Head)
		}
	}
	for _, h := range builders {
		var d struct {
			Agent struct {
				Snapshot struct {
					Workspace struct {
						Git struct {
							Head        struct{ Commit string }
							Uncommitted struct{ IsEmpty bool }
						}
					}
				}
			}
		}
		const q = `query($h: String!) { agent(handle: $h) { snapshot { workspace { git {
			head { commit } uncommitted { isEmpty }
		} } } } }`
		if err := c.Query(ctx, q, map[string]any{"h": h}, &d); err != nil {
			return fmt.Errorf("cannot verify builder workspace: %w", err)
		}
		git := d.Agent.Snapshot.Workspace.Git
		if !git.Uncommitted.IsEmpty || git.Head.Commit != layers[len(layers)-1].Head {
			return errors.New("builder has local changes or is not at the pushed head")
		}
	}
	return nil
}

func (s *server) previewUpgrade(w http.ResponseWriter, req *http.Request) {
	ctx, cancel := context.WithTimeout(req.Context(), 30*time.Second)
	defer cancel()
	ws := req.PathValue("ws")
	use := s.r.sessionLock(ws)
	if !use.TryRLock() {
		httpError(w, http.StatusConflict, errUpgrading)
		return
	}
	defer use.RUnlock()
	t, err := s.r.upgradeTarget(ctx, ws, "")
	if err != nil {
		httpError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"generation": generation(t.info)})
}

func (s *server) upgrade(w http.ResponseWriter, req *http.Request) {
	var in struct{ Generation string }
	if !readBody(w, req, &in) {
		return
	}
	if in.Generation == "" {
		httpError(w, http.StatusBadRequest, errors.New("check the held session first"))
		return
	}
	trace, err := s.r.upgradeSession(req.Context(), req.PathValue("ws"), in.Generation)
	if err != nil {
		httpError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"traceId": trace})
}

func (r *Runner) upgradeSession(ctx context.Context, ws, expected string) (string, error) {
	if !r.deleteMu.TryRLock() {
		return "", errors.New("move or deletion in progress")
	}
	defer r.deleteMu.RUnlock()
	use := r.sessionLock(ws)
	if !use.TryLock() {
		return "", errors.New("session busy with a step, control or another request")
	}
	defer use.Unlock()
	check, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	t, err := r.upgradeTarget(check, ws, expected)
	if err != nil {
		return "", err
	}
	for _, a := range t.agents {
		conv, err := ReadConversation(check, t.client, a.Handle)
		if err == nil {
			err = r.Store.SaveConversation(check, a.Handle, conv)
		}
		if err != nil {
			return "", fmt.Errorf("cannot keep transcript for %s: %w", a.Handle, err)
		}
	}
	// Saving a long conversation can take time. Check again at release.
	if err := t.checkIdle(check, nil); err != nil {
		return "", err
	}
	if err := r.upgradeQuiet(check, ws, t.client, t.info); err != nil {
		return "", err
	}
	_, current, held := r.Sessions.(heldSessioner).HeldSession(ws)
	if !held || generation(current) != expected {
		return "", errors.New("the held session changed")
	}
	if err := r.Store.NoteSession(check, ws, current); err != nil {
		return "", err
	}

	// From here on finish even if the page goes away. No factory event:
	// leave state, questions and waits alone. The normal steer / kick-back
	// path replaces a gone builder on the branch when one is needed.
	ctx = context.WithoutCancel(ctx)
	trace, err := r.replaceSession(ctx, ws, t)
	if err != nil {
		err = fmt.Errorf("old session released; upgrade failed: %w", err)
		r.Store.AddFeed(ctx, ws, "session.upgrade-failed", map[string]string{"error": err.Error()})
	} else {
		r.Store.AddFeed(WithTrace(ctx, trace, ""), ws, "session.upgraded", map[string]string{"previous": current.TraceID})
	}
	r.publish()
	return trace, err
}

func (r *Runner) replaceSession(ctx context.Context, ws string, t *upgradeTarget) (string, error) {
	r.release(ctx, ws)
	if f, ok := r.Factory.(*EngineFactory); ok {
		f.forgetSession(ws, t.client)
	}
	for _, a := range t.agents {
		if _, err := r.Store.SetAgentState(ctx, a.Handle, "RELEASED", a.Error); err != nil {
			return "", err
		}
	}
	r.sessionUsed(ws)
	if _, err := r.Sessions.Session(ctx, ws); err != nil {
		return "", err
	}
	_, next, held := r.Sessions.(heldSessioner).HeldSession(ws)
	if !held || next.Housekeeping || generation(next) == generation(t.info) {
		return "", errors.New("no fresh workstream session")
	}
	if next.CloudURL != "" {
		r.Cloud.Learn(next.CloudURL)
	}
	if err := r.Store.NoteSession(ctx, ws, next); err != nil {
		r.release(ctx, ws)
		return "", fmt.Errorf("recording new session: %w", err)
	}
	trace := next.TraceID
	probe, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if _, err := r.Factory.Machine(probe, ws); err != nil {
		r.release(ctx, ws)
		return "", fmt.Errorf("loading the new factory: %w", err)
	}
	return trace, nil
}
