package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
)

// Broker tells subscribers that the ledger changed. Subscribers re-read the
// feed from their cursor, so a missed wakeup loses nothing.
type Broker struct {
	mu sync.Mutex
	ch chan struct{}
}

// Changed returns a channel closed at the next Publish.
func (b *Broker) Changed() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ch == nil {
		b.ch = make(chan struct{})
	}
	return b.ch
}

// Publish wakes every subscriber.
func (b *Broker) Publish() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ch != nil {
		close(b.ch)
	}
	b.ch = make(chan struct{})
}

// Runner is the loop: for each event, call step in the workstream's session,
// validate the result against the machine, persist it, and wait on the
// agents it names, turning their settling into agent-settled events. It
// stores state but makes no decisions.
type Runner struct {
	Store      *Store
	Factory    Factory
	Agents     Agents
	Chief      chiefRuntime
	chiefStart sync.Mutex // publish worker with accepted turn
	chiefs     sync.Map   // conversation id -> current worker
	Sessions   Sessions   // released when a workstream ends, if set
	ReportsDir string
	// AttachmentsDir keeps the images builders' pull request plans
	// reference (attachments.go); empty: fab keeps none.
	AttachmentsDir string
	// SessionsDir is where holders keep each session's <ws>.json and
	// <ws>.log (Holder.StateDir): a workstream's deletion removes them.
	SessionsDir string
	Broker      *Broker
	// Demo is the demo's clock, which its tests control (democlock.go).
	Demo *DemoClock

	// RetryDelay is the first wait after a step fails to run (engine or
	// session trouble), doubling up to a minute. Default 2s.
	RetryDelay time.Duration
	// PollInterval is how often live agents' states are refreshed for the
	// board. Default 5s; negative disables polling.
	PollInterval time.Duration
	// TickInterval, if positive, ticks idle active workstreams that often.
	TickInterval time.Duration
	// DeliverTickInterval, if positive, ticks idle workstreams in deliver
	// that often instead: they wait on the owner merging a pull request.
	DeliverTickInterval time.Duration
	// Forges are the ones this fab can reach from its host. They resolve
	// the pull requests a workstream starts from. They read those it waits
	// on a merge of (its session released) before its tick: while they are
	// all still open, the tick is skipped, so merge polls open no session.
	// And they read (and, with the owner's opt-in, close and delete) a
	// deleted workstream's pull requests and branches.
	Forges []Forge
	// Tangled is the account Settings connects; nil keeps none.
	Tangled *TangledAccount
	// Cloud says where links to Dagger Cloud go (see CloudConfig).
	Cloud *CloudConfig
	// ControlTrace is the trace of fab's own (control) session: what fab
	// does from there, such as a message to an agent, is linked to it.
	ControlTrace string
	// Prompts answers queued prompts (see prompts.go); default: in the
	// workstream's held session.
	Prompts PromptAnswerer
	// Rules are fab.toml's auto-answer rules (rules.go), if any.
	Rules *PromptRules
	// PromptSyncInterval is how often the held sessions are checked for
	// prompt queues to follow. Default 2s; negative disables following.
	PromptSyncInterval time.Duration
	prompts            promptState
	wakes              chan struct{} // see wakeLoop

	ctx context.Context
	// stepCtx outlives ctx until Stop, so a step in flight when fab shuts
	// down can finish rather than leave half its effects (a spawned agent,
	// say) unrecorded.
	stepCtx     context.Context
	cancelSteps context.CancelFunc
	stepping    map[string]bool // workstreams with a step in flight (under mu)
	// stepCancel cancels a workstream's step in flight (under mu), and
	// deleting marks workstreams being deleted, which no step starts for.
	stepCancel map[string]context.CancelFunc
	deleting   map[string]bool
	deleteMu   sync.RWMutex // moves and deletions exclude each other and answer relays
	controls   sync.Map     // handle -> in-flight owner control; don't race Resume with Stop
	sessionUse sync.Map     // workstream -> *sessionLocks

	notifyMu  sync.Mutex
	notifying map[string]*notifyAgent // by handle (notify.go)

	mu       sync.Mutex
	kicks    map[string]chan struct{}
	watching map[string]*watcher
	released map[string]bool   // released sessions nothing has reopened
	pullErrs map[string]string // the last merge-poll error logged, by workstream
}

// Start runs the loop until ctx is done: workers for workstreams with
// pending events, watchers for agents a step is waiting on, and the state
// poller.
func (r *Runner) Start(ctx context.Context) error {
	r.ctx = ctx
	r.stepCtx, r.cancelSteps = context.WithCancel(context.WithoutCancel(ctx))
	if r.Broker == nil {
		r.Broker = &Broker{}
	}
	// Sessions an earlier fab left held (see Holder.Reattach), before any
	// step can use one: an unknown workstream's is an orphan, and one
	// whose step was interrupted may hold agents that step spawned but
	// never recorded, so it ends (as every session did on restart before
	// holders) and the step runs again in a new one. The rest carry on.
	var held []string
	if hn, ok := r.Sessions.(heldNamer); ok {
		interrupted, err := r.Store.InterruptedSteps(ctx)
		if err != nil {
			return err
		}
		for _, name := range hn.HeldNames() {
			if name == "control" || strings.HasPrefix(name, chiefPrefix) {
				continue
			}
			if _, _, err := r.Store.Workstream(ctx, name); errors.Is(err, ErrNotFound) {
				log.Printf("%s: session held for no known workstream: releasing it", name)
				r.Sessions.Release(name)
				continue
			}
			if slices.Contains(interrupted, name) {
				log.Printf("%s: a step was interrupted mid-way: ending its session, which may hold agents it never recorded", name)
				r.noteSession(ctx, name)
				r.release(ctx, name)
				continue
			}
			r.noteSession(ctx, name) // adopted from an earlier fab
			held = append(held, name)
		}
		// The rest ended while no fab watched (--stop-holders, a holder
		// that died).
		r.endGoneSessions(ctx)
	}
	pending, err := r.Store.WorkstreamsWithPending(ctx)
	if err != nil {
		return err
	}
	waiting, err := r.Store.WaitingAgents(ctx)
	if err != nil {
		return err
	}
	// Restore watches before pending steers can replace their assignments.
	for _, a := range waiting {
		attempt, err := r.Store.currentAttempt(ctx, a.WS)
		if err != nil {
			return err
		}
		r.watch(a.WS, a.Handle, attempt)
	}
	for _, ws := range pending {
		r.Kick(ws)
	}
	// A held session's worker releases it if its workstream needs no
	// session, as it would have before the restart.
	for _, ws := range held {
		r.Kick(ws)
	}
	if r.PollInterval >= 0 {
		go r.poll()
	}
	if r.TickInterval > 0 || r.DeliverTickInterval > 0 {
		go r.ticker()
	}
	if ps, ok := r.Sessions.(heldSessionLister); ok && r.PromptSyncInterval >= 0 {
		go r.followPromptQueues(ps)
	}
	if r.Rules != nil && r.PromptSyncInterval >= 0 {
		go r.watchRules()
	}
	r.wakes = make(chan struct{}, 1)
	if err := r.recoverChiefs(ctx); err != nil {
		return err
	}
	// After recovery, or a turn cut short could look like an idle one.
	go r.wakeLoop()
	return nil
}

// Stop is for after Start's ctx is done: no step starts then, and Stop
// waits up to grace for the steps in flight to finish, then cancels those
// still running and returns their workstreams. Their events stay pending,
// stepped again on the next Start, but what they did before the cancel (a
// spawn, say) went unrecorded. Sessions are left as they are.
func (r *Runner) Stop(grace time.Duration) (cancelled []string) {
	if r.cancelSteps == nil {
		return nil
	}
	busy := func() []string {
		r.mu.Lock()
		defer r.mu.Unlock()
		var wss []string
		for ws := range r.stepping {
			wss = append(wss, ws)
		}
		slices.Sort(wss)
		return wss
	}
	deadline := time.Now().Add(grace)
	for len(busy()) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancelled = busy()
	if len(cancelled) > 0 {
		log.Printf("stop: cancelling steps still running after %s: %s", grace, strings.Join(cancelled, ", "))
	}
	r.cancelSteps()
	// Let them return, so nothing steps once Stop has.
	for deadline := time.Now().Add(time.Second); len(busy()) > 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	return cancelled
}

func (r *Runner) publish() {
	if r.Broker != nil {
		r.Broker.Publish()
	}
}

// Kick has ws's worker process its pending events.
func (r *Runner) Kick(ws string) {
	r.publish()
	if r.ctx == nil {
		return // not started (tests drive Drain directly)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.kicks == nil {
		r.kicks = map[string]chan struct{}{}
	}
	k, ok := r.kicks[ws]
	if !ok {
		k = make(chan struct{}, 1)
		r.kicks[ws] = k
		go r.worker(ws, k)
	}
	select {
	case k <- struct{}{}:
	default:
	}
}

func (r *Runner) worker(ws string, kick <-chan struct{}) {
	delay := r.RetryDelay
	if delay == 0 {
		delay = 2 * time.Second
	}
	backoff := delay
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-kick:
		}
		for {
			err := r.drain(r.stepCtx, r.ctx, ws)
			if err == nil {
				// Only here, between steps on ws's own worker: a release
				// from anywhere else could end a session a step is using.
				r.releaseIfIdle(r.ctx, ws)
			}
			if err == nil || r.ctx.Err() != nil || r.isDeleting(ws) {
				backoff = delay
				break
			}
			log.Printf("%s: step: %v (retrying in %s)", ws, err, backoff)
			r.Store.SetWorkstreamError(r.ctx, ws, err.Error())
			r.publish()
			select {
			case <-r.ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, time.Minute)
		}
	}
}

// Drain steps through ws's pending events in order. It returns an error only
// when a step could not run (and should be retried); steps that fail or are
// refused are recorded and consume their event.
func (r *Runner) Drain(ctx context.Context, ws string) error {
	return r.drain(ctx, ctx, ws)
}

// drain is Drain, stepping under ctx but starting no step once stop is done.
func (r *Runner) drain(ctx, stop context.Context, ws string) error {
	for {
		evs, err := r.Store.PendingEvents(ctx, ws)
		if err != nil {
			return err
		}
		if len(evs) == 0 {
			return nil
		}
		for _, ev := range evs {
			if err := stop.Err(); err != nil {
				return err
			}
			if r.isDeleting(ws) {
				return nil // its events go with it
			}
			if err := r.step(ctx, ev); err != nil {
				if r.isDeleting(ws) {
					return nil // cancelled for its deletion
				}
				return err
			}
		}
	}
}

func (r *Runner) step(ctx context.Context, ev Event) error {
	use := r.sessionLock(ev.WS)
	use.RLock()
	defer use.RUnlock()
	r.mu.Lock()
	if r.deleting[ev.WS] {
		r.mu.Unlock()
		return fmt.Errorf("%s is being deleted", ev.WS)
	}
	if r.stepping == nil {
		r.stepping = map[string]bool{}
		r.stepCancel = map[string]context.CancelFunc{}
	}
	r.stepping[ev.WS] = true
	// Its deletion cancels it.
	ctx, cancel := context.WithCancel(ctx)
	r.stepCancel[ev.WS] = cancel
	r.mu.Unlock()
	defer func() {
		cancel()
		r.mu.Lock()
		delete(r.stepping, ev.WS)
		delete(r.stepCancel, ev.WS)
		r.mu.Unlock()
	}()
	w, cur, err := r.Store.Workstream(ctx, ev.WS)
	if err != nil {
		return err
	}
	// An earlier event can finish the work after the answer was queued.
	// Check before even asking for the machine: that can open a session.
	if ev.Kind == "steer" && w.finished() {
		var steer struct{ IfUnfinished bool }
		if err := json.Unmarshal(ev.Body, &steer); err != nil {
			return err
		}
		if steer.IfUnfinished {
			return r.Store.skipAnswerSteer(ctx, ev)
		}
	}
	r.sessionUsed(ev.WS)
	if w.ModelUncertain {
		return errModelUncertain
	}
	if r.housekeepingStep(ctx, ev, w, State(cur)) {
		ctx = WithHousekeeping(ctx)
	} else if r.heldForHousekeeping(ev.WS) && !r.waitsOn(ctx, ev.WS) {
		// Work for the workstream's own session (a steer, an answer): not
		// in a housekeeping session, which lives in fab's trace.
		log.Printf("%s: %s event: ending its housekeeping session for a session of its own", ev.WS, ev.Kind)
		r.release(ctx, ev.WS)
	}
	if ev.Kind == "tick" {
		if err := r.Store.requeueSettlements(ctx, ev.WS); err != nil {
			return err
		}
	}
	m, err := r.Factory.Machine(ctx, ev.WS)
	if err != nil {
		if sessionClosed(err) {
			r.retireClosed(ctx, ev.WS)
		}
		return fmt.Errorf("machine: %w", err)
	}
	// Old holders can still execute their queued mutations. Fence them before
	// dispatch; keep their ledger and workspace available for safe release.
	if _, live := r.Factory.(*EngineFactory); live && !m.DraftFirst {
		return errors.New("pre-draft-first session: preserve local work and release the old holder before retrying")
	}
	if _, live := r.Factory.(*EngineFactory); live && m.StateVersion < stateNeeds(State(cur)) {
		return errors.New("this session's factory predates the saved state and would drop part of it: preserve local work and release the old holder (docs/operations.md)")
	}
	if _, ok := r.Sessions.(heldSessioner); ok {
		// Open it now (the step would), so its trace is in the provenance
		// the step gets.
		if _, err := r.Sessions.Session(ctx, ev.WS); err != nil {
			return err
		}
		r.noteSession(ctx, ev.WS)
	}
	if prov := r.provenanceJSON(ctx, ev.WS); prov != nil {
		ctx = WithProvenance(ctx, prov)
	}
	// A snapshot at step time, not when the event was queued. Older
	// factories ignore extra fields in the event JSON.
	body := ev.Body
	cfg, _, _ := r.Rules.read()
	var waitingOn []string
	if w.Phase == "build" && (ev.Kind == "agent-settled" || ev.Kind == "tick" || ev.Kind == "steer") {
		x, err := r.Store.NoteIndex(ctx)
		if err != nil {
			return err
		}
		waitingOn = x.BlockingQuestions(ev.WS)
	}
	var automatic []automaticRepo
	if w.Phase == "deliver" {
		if automatic, err = automaticRepos(ctx, r.Store.db); err != nil {
			return err
		}
	}
	if len(waitingOn) > 0 || len(automatic) > 0 || cfg.Environments != (stageEnvironments{}) {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(body, &fields); err != nil {
			return err
		}
		if len(waitingOn) > 0 {
			fields["waitingOn"], _ = json.Marshal(waitingOn)
		}
		if len(automatic) > 0 {
			fields["automatic"], _ = json.Marshal(automatic)
		}
		fields["environments"], _ = json.Marshal(cfg.Environments)
		body, err = json.Marshal(fields)
		if err != nil {
			return err
		}
	}
	stepCtx, body, err := r.startStep(ctx, &ev, State(cur), body)
	var raw json.RawMessage
	if err == nil {
		raw, err = r.Factory.Step(stepCtx, ev.WS, State(cur), body)
	}
	if errors.Is(err, errDispatchLost) {
		// An irretrievable result, not a lost waiter. Commit a failure
		// question for this event instead of redispatching its effects.
		raw, err = r.uncertainStep(ctx, ev, State(cur))
		if err != nil {
			// The session that lost the result can't take the question
			// either, if it is closed: ask in the next one.
			if sessionClosed(err) {
				r.retireClosed(ctx, ev.WS)
			}
			return err // keep the dispatch pinned until the question commits
		}
	}
	// What the step did happened in the session it ran in.
	if trace := r.noteSession(ctx, ev.WS); trace != "" {
		ctx = WithTrace(ctx, trace, "")
	}
	if err != nil {
		var gqlErr GraphQLErrors
		if errors.As(err, &gqlErr) {
			if sessionClosed(err) && r.retireClosed(ctx, ev.WS) {
				// This attempt never ran. Keep what a new session can take: a
				// pure fold, a pinned dispatch, which becomes a question
				// there, or an event no earlier attempt started (that one may
				// have had effects). A steer or an answer must not be lost:
				// a parked build gets no tick. Only a builder's settlement
				// is left to the tick that replaces the builder.
				if stepCtx.Value(dispatchKey{}) != nil || pureStep(ev.Kind, State(cur)) {
					return err
				}
				if !ev.started && (ev.Kind != "agent-settled" || w.Phase != "build") {
					return errors.Join(err, r.Store.stepNeverRan(ctx, ev.Seq))
				}
			}
			// The module ran and failed: retrying the same input won't help.
			return r.refuse(ctx, ev, nil, stepFailed+err.Error())
		}
		return err
	}
	var res StepResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return r.refuse(ctx, ev, raw, "step returned invalid JSON: "+err.Error())
	}
	if err := Validate(State(cur), res, m); err != nil {
		return r.refuse(ctx, ev, raw, "refused: "+err.Error())
	}
	var next deliveryState
	if len(res.Waits) > 0 {
		if err := json.Unmarshal(res.State, &next); err != nil {
			return r.refuse(ctx, ev, raw, "invalid wait assignment: "+err.Error())
		}
	}
	if w.Phase == "build" && res.State.Phase() == "done" {
		// Serialize publication with a Stop in flight. Its receipt must
		// be visible to the transaction even if the holder disappeared.
		for _, a := range State(cur).Agents() {
			if a.Role == "builder" {
				if _, busy := r.controls.LoadOrStore(a.Handle, true); busy {
					return errAgentBusy
				}
				defer r.controls.Delete(a.Handle)
			}
		}
	}
	use.commit.Lock()
	err = r.Store.ApplyStep(ctx, ev, raw, res, nil)
	use.commit.Unlock()
	if errors.Is(err, errForeignAgent) {
		return r.refuse(ctx, ev, raw, "refused: "+err.Error())
	} else if err != nil {
		return err
	}
	r.publish()
	// waits is the whole set: stop watching what left it.
	keep := map[string]bool{}
	for _, wt := range res.Waits {
		keep[wt.Agent] = true
	}
	r.unwatch(ev.WS, keep)
	for h := range keep {
		if phase := res.State.Phase(); phase == "gate" {
			if a, err := r.Store.Agent(ctx, h); err == nil && !a.Waiting {
				continue // settlement already queued while stepping a peer
			}
		}
		r.watch(ev.WS, h, next.attempt())
	}
	phase := res.State.Phase()
	log.Printf("%s: %s → %s (event %d %s)", ev.WS, w.Phase, phase, ev.Seq, ev.Kind)
	return nil
}

// releaseIfIdle releases ws's session if nothing needs it. It runs only on
// ws's worker, after its pending events are stepped (Kick it from
// elsewhere). It releases when the workstream needs no session (idlePhase)
// and no agent is waited on; a tick that reopened it to poll a merge is
// followed by another release. A failed workstream asking to retry
// keeps its session, so the retry finds its builder with its context. The
// next event (a steer, say) opens a fresh session, and the factory
// respawns a builder on the branch head when it needs one.
func (r *Runner) releaseIfIdle(ctx context.Context, ws string) {
	use := r.sessionLock(ws)
	use.RLock()
	defer use.RUnlock()
	if r.Sessions == nil {
		return
	}
	r.mu.Lock()
	already, deleting := r.released[ws], r.deleting[ws]
	r.mu.Unlock()
	if already || deleting {
		return // nothing has opened it since, or its deletion releases it
	}
	w, state, err := r.Store.Workstream(ctx, ws)
	if err != nil {
		return
	}
	// A housekeeping session ends with its step, whatever the phase (a
	// question it asked waits for an answer in a session of its own).
	if !idlePhase(w.Phase, State(state)) && !r.heldForHousekeeping(ws) {
		return
	}
	agents, err := r.Store.Agents(ctx, ws)
	if err != nil {
		return
	}
	for _, a := range agents {
		if a.Waiting {
			return
		}
	}
	// The agents end with the session: keep their conversations first.
	for _, a := range agents {
		if a.State == "STOPPED" || a.State == "LOST" || a.State == "RELEASED" {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if conv, err := r.Agents.Conversation(cctx, a.Handle); err == nil {
			r.Store.SaveConversation(ctx, a.Handle, conv)
		}
		cancel()
		r.Store.SetAgentState(ctx, a.Handle, "RELEASED", a.Error) // keep why a FAILED one failed
	}
	log.Printf("%s: %s, nothing to wait on: releasing its session", ws, w.Phase)
	r.mu.Lock()
	if r.released == nil {
		r.released = map[string]bool{}
	}
	r.released[ws] = false // releasing
	r.mu.Unlock()
	r.release(ctx, ws)
	r.mu.Lock()
	if _, unused := r.released[ws]; unused {
		r.released[ws] = true // else sessionUsed: it may be open again
	}
	r.mu.Unlock()
	r.publish()
}

// idlePhase reports whether a workstream needs no session: it is done;
// abandoned (or legacy failed with no question open); or
// delivered, waiting on the owner to merge its open pull requests, with no
// question open (merge polls read GitHub and need no builder, and a steer
// respawns one on the branch head).
func idlePhase(phase string, s State) bool {
	if len(s.QuestionIDs()) > 0 && phase != "done" {
		return false
	}
	switch phase {
	case "done":
		return !reportDue(s) // its reporter is still to start
	case "failed", "abandoned":
		return true
	case "deliver":
		var f struct {
			PRs    []trackedPull `json:"prs"`
			Synced int
			Round  struct{ Gate int }
		}
		json.Unmarshal(s, &f)
		if f.Synced < f.Round.Gate {
			return false
		}
		open := 0
		for _, p := range f.PRs {
			if p.Retired || p.Ownership == "external" {
				continue
			}
			switch {
			// A draft left in fab after a final BLOCK waits as one left on
			// its forge does.
			case (p.Number != nil || p.held()) && strings.EqualFold(p.State, "OPEN"):
				open++
			case p.Number != nil && strings.EqualFold(p.State, "MERGED"):
			// Closed with no question open: superseded by a new plan, or
			// settled (its question answered); either way nothing to wait on.
			case p.Number != nil && strings.EqualFold(p.State, "CLOSED"):
			default:
				return false // not opened yet
			}
		}
		return open > 0
	}
	return false
}

// housekeepingStep reports whether ev's step is housekeeping (see
// WithHousekeeping): a tick of a workstream that needs no session (idle,
// nothing waited on) and holds none but, perhaps, a housekeeping one.
func (r *Runner) housekeepingStep(ctx context.Context, ev Event, w Workstream, cur State) bool {
	if ev.Kind != "tick" {
		return false
	}
	hs, ok := r.Sessions.(heldSessions)
	if !ok || hs.Held(ev.WS) && !r.heldForHousekeeping(ev.WS) {
		return false
	}
	return idlePhase(w.Phase, cur) && !r.waitsOn(ctx, ev.WS)
}

// heldForHousekeeping reports whether ws holds a housekeeping session.
func (r *Runner) heldForHousekeeping(ws string) bool {
	hk, ok := r.Sessions.(housekeeper)
	return ok && hk.Housekeeping(ws)
}

// waitsOn reports whether a step of ws waits on an agent (or the ledger
// can't say).
func (r *Runner) waitsOn(ctx context.Context, ws string) bool {
	agents, err := r.Store.Agents(ctx, ws)
	if err != nil {
		return true
	}
	for _, a := range agents {
		if a.Waiting {
			return true
		}
	}
	return false
}

// heldSessions is Sessions that can say whether a session is held.
type heldSessions interface {
	Held(name string) bool
}

// heldNamer is Sessions that can list the sessions it holds.
type heldNamer interface {
	HeldNames() []string
}

// heldSessioner is Sessions that can give a session it holds without
// opening one.
type heldSessioner interface {
	HeldSession(name string) (*Client, HolderInfo, bool)
}

// heldSessionLister is Sessions that can list the sessions it holds, with
// their clients, whose prompt queues the runner follows.
type heldSessionLister interface {
	HeldSessions() []HeldRef
}

// SessionHeld reports whether ws's engine session is held: as its Sessions
// say, or else (no engine, as in the demo) whether the runner would keep
// one for it.
func (r *Runner) SessionHeld(ctx context.Context, ws string) bool {
	if hs, ok := r.Sessions.(heldSessions); ok {
		return hs.Held(ws)
	}
	w, state, err := r.Store.Workstream(ctx, ws)
	if err != nil {
		return false
	}
	if !idlePhase(w.Phase, State(state)) {
		return true
	}
	agents, _ := r.Store.Agents(ctx, ws)
	for _, a := range agents {
		if a.Waiting {
			return true
		}
	}
	return false
}

// sessionUsed notes that ws's session may be open again (a step or a
// preflight asked for it), so the worker's next releaseIfIdle looks again.
func (r *Runner) sessionUsed(ws string) {
	r.mu.Lock()
	delete(r.released, ws)
	r.mu.Unlock()
}

func (r *Runner) refuse(ctx context.Context, ev Event, raw []byte, reason string) error {
	log.Printf("%s: event %d (%s): %s", ev.WS, ev.Seq, ev.Kind, reason)
	if err := r.Store.FailStep(ctx, ev, raw, reason); err != nil {
		return err
	}
	r.publish()
	return nil
}

type watcher struct {
	attempt string
	ws      string
	cancel  context.CancelFunc
}

// watch waits via the agent's own held session when available, otherwise
// control, and records settlement as an agent-settled event.
func (r *Runner) watch(ws, handle, attempt string) {
	if r.ctx == nil {
		return
	}
	r.mu.Lock()
	if r.watching == nil {
		r.watching = map[string]*watcher{}
	}
	if old := r.watching[handle]; old != nil {
		if old.attempt == attempt {
			r.mu.Unlock()
			return
		}
		old.cancel()
	}
	ctx, cancel := context.WithCancel(r.ctx)
	me := &watcher{ws: ws, cancel: cancel, attempt: attempt}
	r.watching[handle] = me
	r.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			r.mu.Lock()
			if r.watching[handle] == me {
				delete(r.watching, handle)
			}
			r.mu.Unlock()
		}()
		backoff := time.Second
		for {
			state, err := r.Agents.Wait(ctx, handle)
			if ctx.Err() != nil {
				return // unwatched, or shutting down
			}
			errMsg := ""
			if err != nil {
				var gqlErr GraphQLErrors
				if !errors.As(err, &gqlErr) {
					log.Printf("wait %s: %v (retrying in %s)", handle, err, backoff)
					select {
					case <-ctx.Done():
						return
					case <-time.After(backoff):
					}
					backoff = min(backoff*2, time.Minute)
					continue
				}
				// The engine answered: the agent is gone (its session
				// ended) or can't be waited on.
				state, errMsg = "LOST", err.Error()
			}
			// A FAILED agent's error is what the owner needs to see.
			if err == nil && state == "FAILED" {
				errMsg = r.agentError(handle)
			}
			// Keep what it said: its session may be released later.
			if err == nil {
				cctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
				if conv, cerr := r.Agents.Conversation(cctx, handle); cerr == nil {
					r.Store.SaveConversation(r.ctx, handle, conv)
				}
				cancel()
			}
			// Done watching before the step this settle triggers, which may
			// wait on the agent again.
			r.mu.Lock()
			if r.watching[handle] == me {
				delete(r.watching, handle)
			}
			r.mu.Unlock()
			ev, waited, err := r.Store.agentSettled(r.ctx, handle, state, errMsg, attempt)
			if err != nil {
				log.Printf("wait %s: record settle: %v", handle, err)
				return
			}
			if waited {
				r.Kick(ev.WS)
			} else {
				r.publish()
			}
			return
		}
	}()
}

// agentError is why a FAILED agent failed, best effort.
func (r *Runner) agentError(handle string) string {
	ae, ok := r.Agents.(agentErrors)
	if !ok {
		return ""
	}
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	msg, err := ae.Error(ctx, handle)
	if err != nil {
		log.Printf("error of %s: %v", handle, err)
	}
	return msg
}

// unwatch stops watching ws's agents that are not in keep.
func (r *Runner) unwatch(ws string, keep map[string]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for h, w := range r.watching {
		if w.ws == ws && !keep[h] {
			w.cancel()
			delete(r.watching, h)
		}
	}
}

// tickEvery is how often an idle workstream in phase gets a tick: deliver
// waits on the owner's merge, so it is checked more often.
func (r *Runner) tickEvery(phase string) time.Duration {
	if phase == "deliver" && r.DeliverTickInterval > 0 {
		return r.DeliverTickInterval
	}
	return r.TickInterval
}

// ticker steps a tick into every active workstream that is idle (no
// pending events, no open question) every tickEvery(phase), so the factory
// can re-check its phase: respawn a builder whose session is gone, or see
// whether a delivered pull request merged.
func (r *Runner) ticker() {
	base := r.TickInterval
	if d := r.DeliverTickInterval; d > 0 && (base <= 0 || d < base) {
		base = d
	}
	t := time.NewTicker(base)
	defer t.Stop()
	last := map[string]time.Time{}
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-t.C:
		}
		wss, err := r.Store.Workstreams(r.ctx)
		if err != nil {
			continue
		}
		pending, _ := r.Store.WorkstreamsWithPending(r.ctx)
		open, _ := r.Store.Questions(r.ctx, "", true)
		busy := map[string]bool{}
		for _, ws := range pending {
			busy[ws] = true
		}
		for _, q := range open {
			busy[q.WS] = true
		}
		now := time.Now()
		for _, w := range wss {
			if w.Phase == "done" || w.Phase == "failed" || w.Phase == "abandoned" || len(w.WaitingOn) > 0 || busy[w.ID] {
				continue
			}
			every := r.tickEvery(w.Phase)
			// A little slack, so a tick due on this beat isn't put off to
			// the next one by scheduling jitter.
			if every <= 0 || now.Sub(last[w.ID]) < every-base/10 {
				continue
			}
			last[w.ID] = now
			if r.mergePollUnchanged(r.ctx, w.ID) {
				if r.SessionHeld(r.ctx, w.ID) {
					r.Kick(w.ID) // its worker releases it, if it isn't already
				}
				continue // still open: no step, no session
			}
			r.Tick(r.ctx, w.ID)
		}
	}
}

// poll refreshes the observed state of agents that may still be live.
func (r *Runner) poll() {
	interval := r.PollInterval
	if interval == 0 {
		interval = 5 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-t.C:
		}
		// Sessions whose holders died since.
		r.endGoneSessions(r.ctx)
		agents, err := r.Store.Agents(r.ctx, "")
		if err != nil {
			continue
		}
		changed := false
		for _, a := range agents {
			if a.State == "STOPPED" || a.State == "LOST" || a.State == "RELEASED" {
				continue
			}
			attempt, err := r.Store.currentAttempt(r.ctx, a.WS)
			if err != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
			state, err := r.Agents.State(ctx, a.Handle)
			cancel()
			errMsg := ""
			if err != nil {
				var gqlErr GraphQLErrors
				if !errors.As(err, &gqlErr) {
					continue // engine trouble; try again next tick
				}
				state, errMsg = "LOST", err.Error()
			}
			if err == nil && state == "FAILED" {
				if a.State == "FAILED" && a.Error != "" {
					errMsg = a.Error
				} else {
					errMsg = r.agentError(a.Handle)
				}
			}
			if c, _ := r.Store.setAgentState(r.ctx, a.Handle, state, errMsg, attempt); c {
				changed = true
			}
		}
		if changed {
			r.publish()
		}
		r.deliverNotifications()
	}
}

// parseSeedPullRef parses a pull request's URL or "owner/repo#N", as its
// forge writes them (or "#N" when defaultRepo is given).
func parseSeedPullRef(raw, defaultRepo string) (string, int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", 0, ErrInvalidWorkstream{"empty pull request reference"}
	}
	repo, num, ok := parsePRSelectorNumber(s)
	if !ok {
		return "", 0, ErrInvalidWorkstream{fmt.Sprintf("invalid pull request reference %q (expected a PR URL on %s, or owner/repo#N)", raw, forgeNames())}
	}
	if repo == "" {
		repo = repoName(defaultRepo)
		if repo == "" {
			return "", 0, ErrInvalidWorkstream{fmt.Sprintf("pull request reference %q needs a repository (use owner/repo#N or full PR URL)", raw)}
		}
	}
	return repoName(repo), num, nil
}

// topoOrderPullDetails validates that resolved PRs form a single linear chain
// (distinct branches, acyclic, exactly 1 root, and no branching fan-out) and
// orders them bottom-up (base before dependent).
func topoOrderPullDetails(prs []PullDetails) ([]PullDetails, []string, error) {
	branches := map[string]bool{}
	for _, p := range prs {
		if branches[p.Branch] {
			return nil, nil, ErrInvalidWorkstream{fmt.Sprintf("multiple pull requests share branch %q: a workstream delivers one PR or one linear stack", p.Branch)}
		}
		branches[p.Branch] = true
	}
	remaining := slices.Clone(prs)
	var ordered []PullDetails
	for len(remaining) > 0 {
		remBranches := map[string]bool{}
		for _, p := range remaining {
			remBranches[p.Branch] = true
		}
		idx := -1
		for i, p := range remaining {
			if !remBranches[p.Base] {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil, nil, ErrInvalidWorkstream{"pull requests form a base branch cycle"}
		}
		ordered = append(ordered, remaining[idx])
		remaining = append(remaining[:idx], remaining[idx+1:]...)
	}
	var roots []PullDetails
	var rootBases []string
	childrenOf := map[string][]string{}
	for _, p := range ordered {
		if !branches[p.Base] {
			roots = append(roots, p)
			if !slices.Contains(rootBases, p.Base) {
				rootBases = append(rootBases, p.Base)
			}
		} else {
			childrenOf[p.Base] = append(childrenOf[p.Base], p.Branch)
		}
	}
	if len(roots) > 1 {
		var names []string
		for _, p := range roots {
			names = append(names, fmt.Sprintf("#%d (%s -> %s)", p.Number, p.Branch, p.Base))
		}
		return nil, nil, ErrInvalidWorkstream{fmt.Sprintf("pull requests have %d independent roots (%s): a workstream delivers one PR or one linear stack; stack them or use separate workstreams", len(roots), strings.Join(names, ", "))}
	}
	for _, p := range ordered {
		if kids := childrenOf[p.Branch]; len(kids) > 1 {
			return nil, nil, ErrInvalidWorkstream{fmt.Sprintf("pull requests branch off %s (%s): a workstream delivers one PR or one linear stack; stack them linearly or use separate workstreams", p.Branch, strings.Join(kids, ", "))}
		}
	}
	return ordered, rootBases, nil
}

// resolveSeedPRs resolves w.PRs on their forge, verifies all PRs are open and
// belong to one base repository (forks allowed), infers w.Repo / w.Base when
// omitted, and seeds w.seedPulls in topological order.
func (r *Runner) resolveSeedPRs(ctx context.Context, w *Workstream) error {
	if len(w.PRs) == 0 || len(w.seedPulls) > 0 {
		return nil
	}
	if err := checkRepo(w.Repo); err != nil {
		return err
	}
	baseRepo := repoName(w.Repo)
	type ref struct {
		repo string
		num  int
	}
	var refs []ref
	seen := map[string]bool{}
	for _, raw := range w.PRs {
		rp, num, err := parseSeedPullRef(raw, baseRepo)
		if err != nil {
			return err
		}
		if baseRepo == "" {
			baseRepo = rp
		} else if !strings.EqualFold(rp, baseRepo) {
			return ErrInvalidWorkstream{fmt.Sprintf("pull request %s#%d targets %s, not %s: one workstream targets one base repository", rp, num, rp, baseRepo)}
		}
		key := fmt.Sprintf("%s#%d", strings.ToLower(rp), num)
		if seen[key] {
			return ErrInvalidWorkstream{fmt.Sprintf("duplicate pull request %s#%d", rp, num)}
		}
		seen[key] = true
		refs = append(refs, ref{repo: rp, num: num})
	}
	forge, err := r.forge(baseRepo)
	if err != nil {
		return ErrInvalidWorkstream{"cannot resolve pull requests: " + err.Error()}
	}
	resolved := make([]PullDetails, 0, len(refs))
	for _, rf := range refs {
		gctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		d, err := forge.PullDetails(gctx, rf.repo, rf.num)
		cancel()
		if err != nil {
			return ErrInvalidWorkstream{fmt.Sprintf("could not resolve %s#%d: %v", rf.repo, rf.num, err)}
		}
		if !strings.EqualFold(d.State, "OPEN") {
			return ErrInvalidWorkstream{fmt.Sprintf("pull request %s#%d is %s; only open pull requests can seed a workstream", rf.repo, rf.num, strings.ToUpper(d.State))}
		}
		if d.Branch == "" || d.Base == "" || d.Head == "" {
			return ErrInvalidWorkstream{fmt.Sprintf("pull request %s#%d is missing branch, base, or head commit metadata", rf.repo, rf.num)}
		}
		if d.Repo == "" {
			d.Repo = rf.repo
		}
		if !strings.EqualFold(repoName(d.Repo), baseRepo) {
			return ErrInvalidWorkstream{fmt.Sprintf("pull request %s#%d targets %s, not %s", rf.repo, rf.num, d.Repo, baseRepo)}
		}
		d.Repo = repoName(d.Repo)
		if d.HeadRepo == "" {
			d.HeadRepo = d.Repo
		} else {
			d.HeadRepo = repoName(d.HeadRepo)
		}
		if d.URL == "" {
			d.URL = forge.PullURL(d.Repo, d.Number)
		}
		resolved = append(resolved, d)
	}
	ordered, rootBases, err := topoOrderPullDetails(resolved)
	if err != nil {
		return err
	}
	if w.Repo == "" {
		w.Repo = baseRepo
	}
	if strings.TrimSpace(w.Base) == "" && len(rootBases) > 0 {
		w.Base = rootBases[0]
	}
	ownership := "external"
	if w.Adopt {
		ownership = "owned"
	}
	created := false
	assigned := true
	zero := 0
	w.seedPulls = make([]trackedPull, 0, len(ordered))
	for _, d := range ordered {
		num := d.Number
		lastReviewed := d.Head
		if len(w.Stages) > 0 && !slices.Contains(w.Stages, "build") {
			lastReviewed = "" // the review covers the PRs as they are
		}
		w.seedPulls = append(w.seedPulls, trackedPull{
			ID:                fmt.Sprintf("pr:%s#%d", d.Repo, num),
			Repo:              d.Repo,
			HeadRepo:          d.HeadRepo,
			Branch:            d.Branch,
			Base:              d.Base,
			Title:             d.Title,
			Body:              d.Body,
			Number:            &num,
			URL:               d.URL,
			State:             "OPEN",
			Draft:             d.Draft,
			Head:              d.Head,
			PinnedHead:        d.Head,
			Ownership:         ownership,
			DescriptionPolicy: "preserve",
			CreatedBranch:     &created,
			Assigned:          &assigned,
			LastReviewedHead:  lastReviewed,
			LastSyncedHead:    d.Head,
			LastSyncedRound:   &zero,
		})
	}
	return nil
}

// Create records a new workstream and runs its first step.
func (r *Runner) Create(ctx context.Context, w Workstream) (Workstream, error) {
	stages, err := checkStages(w.Stages)
	if err != nil {
		return w, ErrInvalidWorkstream{err.Error()}
	}
	if w.Stages = stages; !slices.Contains(stages, "build") && len(w.PRs) == 0 {
		return w, ErrInvalidWorkstream{"without build, name at least one existing pull request in prs"}
	}
	if len(w.PRs) > 0 {
		if err := r.resolveSeedPRs(ctx, &w); err != nil {
			return w, err
		}
	}
	if w.Base == "" {
		w.Base = "main"
	}
	if err := r.placeEngine(&w); err != nil {
		return w, err
	}
	w, _, err = r.Store.CreateWorkstream(ctx, w)
	if err != nil {
		return w, err
	}
	r.Kick(w.ID)
	return w, nil
}

// Adopt flips tracked external PR(s) on ws to owned without losing history.
// When pr is empty, every open external PR on ws is adopted.
func (r *Runner) Adopt(ctx context.Context, ws, pr string, manageDescription bool) (Event, error) {
	body := map[string]any{"kind": "adopt"}
	if strings.TrimSpace(pr) != "" {
		body["pr"] = strings.TrimSpace(pr)
	}
	if manageDescription {
		body["manageDescription"] = true
	}
	ev, err := r.Store.AppendEvent(ctx, ws, body)
	if err != nil {
		return ev, err
	}
	r.Kick(ws)
	return ev, nil
}

// Steer appends a steer event.
func (r *Runner) Steer(ctx context.Context, ws, text string) (Event, error) {
	return r.steer(ctx, ws, text, "", 0, nil)
}

func (r *Runner) steer(ctx context.Context, ws, text, conversation string, turn int, images []ImageRef) (Event, error) {
	body := map[string]any{"kind": "steer", "text": attribute(ctx, text)}
	if ownDecision(ctx) != "" {
		body["by"] = "chief"
	}
	var validate func(*sql.Tx) error
	if len(images) > 0 {
		if !r.ownsThread(conversation) {
			return Event{}, ErrNotFound
		}
		if f, ok := r.Factory.(*EngineFactory); ok {
			if err := f.checkSteerSupport(ctx, ws); err != nil {
				return Event{}, err
			}
		}
		// Check and pin the complete set atomically with enqueue. Only the
		// references travel with the workstream, not the conversation itself.
		body["images"] = images
		validate = func(tx *sql.Tx) error {
			return checkSteerImages(ctx, tx, conversation, turn, images)
		}
	}
	ev, err := r.Store.queueEvent(ctx, ws, body, validate)
	if err != nil {
		return ev, err
	}
	r.Kick(ws)
	return ev, nil
}

// Answer records your answer to a question and appends the answered event.
func (r *Runner) Answer(ctx context.Context, id, answer string) (Question, error) {
	return r.answerExpected(ctx, id, answer, nil)
}

func (r *Runner) answerExpected(ctx context.Context, id, answer string, expected *int64) (Question, error) {
	q, _, err := r.Store.answerExpected(ctx, id, answer, expected)
	if err != nil {
		return q, err
	}
	r.Kick(q.WS)
	return q, nil
}

// Tick appends a tick event.
func (r *Runner) Tick(ctx context.Context, ws string) (Event, error) {
	ev, err := r.Store.AppendEvent(ctx, ws, map[string]any{"kind": "tick"})
	if err != nil {
		return ev, err
	}
	r.Kick(ws)
	return ev, nil
}

// PutNote records a note posted by the notes module (or anyone).
func (r *Runner) PutNote(ctx context.Context, in NoteInput) (Note, error) {
	n, err := r.Store.PutNote(ctx, in)
	if err != nil {
		return n, err
	}
	r.publish()
	return n, nil
}

// NoteRelay says where an answer to a note went.
type NoteRelay struct {
	// Steered names workstreams with a steer queued, not necessarily
	// delivered: work can finish before the factory gets to it.
	Steered []string `json:"steered"`
	// Unblocked are the other notes it held up directly (TASKs that are
	// not workstreams, follow-on QUESTIONs): they just unblock.
	Unblocked []string `json:"unblocked"`
	// Ready are the TASKs among Unblocked that are ready to start now
	// (NoteIndex.Ready: nothing else holds them up). Each gets a note.ready
	// feed entry: starting one is the owner's click.
	Ready []string `json:"ready"`
	// SentTo are agents the answer was sent to directly: the one a note
	// outside any workstream names.
	SentTo []string `json:"sentTo"`
}

// AnswerNote records your answer to a QUESTION note as a DECISION by USER,
// and routes it to everything blocked on it: a steer into the workstream
// containing the question (by path, or for an older note its ws: label),
// and one into each workstream whose TASK is blockedBy it (the factory
// decides who gets it). Finished work stays finished. Other notes it held
// up just unblock; a plain TASK now ready is announced (note.ready). A
// question outside any workstream goes straight to the agent it names.
func (r *Runner) AnswerNote(ctx context.Context, id, answer string) (Note, NoteRelay, error) {
	return r.answerNote(ctx, id, answer, nil, false)
}

// Unlike active, this leaves failed builds eligible for an answer.
func (w Workstream) finished() bool {
	return w.Phase == "done" || w.Phase == "abandoned"
}

// answerNote also records a chief's own decision (keepgoing.go): the
// DECISION is by AGENT, and what it is relayed to is told so.
func (r *Runner) answerNote(ctx context.Context, id, answer string, expected *questionVersion, reopen bool) (Note, NoteRelay, error) {
	relay := NoteRelay{Steered: []string{}, Unblocked: []string{}, Ready: []string{}, SentTo: []string{}}
	by, sender, why := "The owner", "fab", ownDecision(ctx)
	if why != "" {
		by, sender = "The owner's chief, not the owner, decided under Keep going. It", "chief"
	}
	// Keep the paths the index names valid until the steers are recorded.
	r.deleteMu.RLock()
	defer r.deleteMu.RUnlock()
	// What it holds up, as of before the answer resolves it.
	x, err := r.Store.NoteIndex(ctx)
	if err != nil {
		return Note{}, relay, err
	}
	q, d, err := r.Store.answerNote(ctx, id, answer, expected)
	if err != nil {
		return d, relay, err
	}
	defer r.publish()
	decider := ctx
	ctx = asFab(ctx)
	if why != "" {
		answer += "\nWhy: " + why
	}
	type target struct{ ws, msg string }
	var targets []target
	add := func(ws, msg string) {
		for _, t := range targets {
			if t.ws == ws {
				return
			}
		}
		targets = append(targets, target{ws, msg})
	}
	msg := fmt.Sprintf("%s answered note %s.\nQuestion: %s\nAnswer: %s", by, id, q.Text, answer)
	if ws := enclosing(x, q); ws != "" {
		add(ws, msg)
	}
	for _, b := range x.Blocks(id) {
		if n := x.Notes[b]; n.Kind == "TASK" && x.WS[b].ID != "" {
			add(b, fmt.Sprintf("%s answered note %s, which this workstream (%s) waits on.\nQuestion: %s\nAnswer: %s", by, id, b, q.Text, answer))
		} else {
			relay.Unblocked = append(relay.Unblocked, b)
		}
	}
	if err := r.announceReady(ctx, d, relay.Unblocked, &relay); err != nil {
		log.Printf("answer %s: what it readied: %v", id, err)
	}
	for _, t := range targets {
		w := x.WS[t.ws]
		// Only a chief's authorized own decision can opt into reopening
		// here. A regular answer isn't a request for more work.
		restart := w.Phase == "done" && why != "" && reopen
		if w.finished() && !restart {
			continue
		}
		body := map[string]any{"kind": "steer", "text": t.msg, "ifUnfinished": !restart}
		if why != "" {
			body["by"], body["text"] = "chief", chiefMark+"]\n"+t.msg
		}
		_, err := r.Store.AppendEvent(ctx, t.ws, body)
		if errors.Is(err, errAnswerFinished) || errors.Is(err, errAbandoned) {
			continue // finished since the index snapshot
		}
		if err != nil {
			return d, relay, err
		}
		r.Kick(t.ws)
		relay.Steered = append(relay.Steered, t.ws)
	}
	// Skipping a workstream must never redirect its answer to a mailbox.
	if len(targets) == 0 && q.Agent != "" {
		// Even outside the tree a note can name a workstream agent.
		if a, lookup := r.Store.Agent(ctx, q.Agent); lookup == nil {
			if x.WS[a.WS].finished() {
				return d, relay, nil
			}
			// Exclude completion between the phase check and send, without
			// queuing a writer ahead of a prompt answer the step needs.
			use := r.sessionLock(a.WS)
			use.RLock()
			defer use.RUnlock()
			use.commit.Lock()
			defer use.commit.Unlock()
			var w Workstream
			w, _, err = r.Store.Workstream(ctx, a.WS)
			if w.finished() {
				return d, relay, nil
			}
			if err == nil {
				err = w.canMessage()
			}
		} else if !errors.Is(lookup, ErrNotFound) {
			err = lookup
		}
		if err == nil {
			ctx, err = r.agentOperation(ctx, q.Agent)
		}
		var receipt MessageReceipt
		if err == nil {
			receipt, err = r.Agents.Send(ctx, q.Agent, msg)
		}
		if err != nil {
			r.Store.AddFeed(ctx, q.WS(), "note.relay-failed", decidedBy(decider, map[string]any{"note": id, "handle": q.Agent, "error": err.Error()}))
		} else {
			relay.SentTo = append(relay.SentTo, q.Agent)
			r.recordSend(ctx, q.WS(), q.Agent, msg, sender, receipt)
		}
	}
	return d, relay, nil
}

// enclosing is the workstream question q is inside, or for an older note
// the one its label names.
func enclosing(x *NoteIndex, q Note) string {
	if w, ok := x.EnclosingWorkstream(q.ID); ok {
		return w.ID
	}
	if ws := q.WS(); ws != "" && x.WS[ws].ID != "" {
		return ws
	}
	return ""
}

// announceReady records, for each of unblocked that the answer d left
// ready to start (NoteIndex.Ready, as of now), a note.ready feed entry
// naming it, in the feed of the workstream enclosing it if any, and adds it
// to relay.Ready. Pages reload on it, so the Ready list updates.
func (r *Runner) announceReady(ctx context.Context, d Note, unblocked []string, relay *NoteRelay) error {
	if len(unblocked) == 0 {
		return nil
	}
	x, err := r.Store.NoteIndex(ctx)
	if err != nil {
		return err
	}
	for _, id := range unblocked {
		if !x.Ready(id) {
			continue
		}
		relay.Ready = append(relay.Ready, id)
		ws := ""
		if w, ok := x.EnclosingWorkstream(id); ok {
			ws = w.ID
		}
		n := x.Notes[id]
		if err := r.Store.AddFeed(r.controlCtx(ctx), ws, "note.ready", map[string]any{
			"id": id, "title": firstLine(n.Text), "by": d.ID, "decidedBy": d.By, "leverage": x.Leverage(id),
		}); err != nil {
			return err
		}
	}
	return nil
}

// SendResult separates the engine's immutable delivery from the subsequent
// Resume. A failed Resume never makes the send retryable.
type SendResult struct {
	MessageReceipt
	Resumed     bool   `json:"resumed"`
	ResumeError string `json:"resumeError,omitempty"`
}

func (r *Runner) recordSend(ctx context.Context, ws, handle, text, by string, receipt MessageReceipt) {
	r.Store.AddFeed(ctx, ws, "agent.sent", map[string]any{
		"handle": handle, "ref": receipt.Ref, "delivery": receipt.Delivery, "text": text, "by": by,
	})
}

// Send addresses only this agent. Never infer permission to resume from
// QUEUED: even a plain send can race an intentional pause.
func (r *Runner) Send(ctx context.Context, handle, text string, resume bool) (SendResult, error) {
	var result SendResult
	a, err := r.Store.Agent(ctx, handle)
	if err != nil {
		return result, err
	}
	use := r.sessionLock(a.WS)
	if !use.TryRLock() {
		return result, errUpgrading
	}
	defer use.RUnlock()
	if err := r.canMessage(ctx, a.WS); err != nil {
		return result, err
	}
	if resume {
		if _, busy := r.controls.LoadOrStore(handle, true); busy {
			return result, errAgentBusy
		}
		defer r.controls.Delete(handle)
		if err := r.requirePaused(ctx, handle); err != nil {
			return result, err
		}
	}
	ctx, err = r.agentOperation(ctx, handle)
	if err != nil {
		return result, err
	}
	result.MessageReceipt, err = r.Agents.Send(ctx, handle, text)
	if err != nil {
		return result, err
	}
	r.recordSend(ctx, a.WS, handle, text, "you", result.MessageReceipt)
	if resume {
		if _, err := r.applyControl(ctx, a, "agent.resumed", r.resumePaused); err != nil {
			result.ResumeError = "Message accepted, but resume failed. If still paused, retry Resume without sending again. " + err.Error()
			r.Store.AddFeed(ctx, a.WS, "agent.resume-failed", map[string]string{
				"handle": handle, "ref": result.Ref, "by": "you", "error": result.ResumeError,
			})
		} else {
			result.Resumed = true
		}
	}
	r.publish()
	return result, nil
}

var (
	errAgentBusy = errors.New("another control is in progress for this agent")
	errNotPaused = errors.New("only a paused agent can be resumed")
)

func (r *Runner) canMessage(ctx context.Context, ws string) error {
	w, _, err := r.Store.Workstream(ctx, ws)
	if err != nil {
		return err
	}
	return w.canMessage()
}

func (w Workstream) canMessage() error {
	if w.Phase == "abandoned" {
		return errAbandoned
	}
	if w.ModelUncertain {
		return errModelUncertain
	}
	return nil
}

func (r *Runner) requirePaused(ctx context.Context, handle string) error {
	state, err := r.Agents.State(ctx, handle)
	if err != nil {
		return err
	}
	if state != "PAUSED" {
		return fmt.Errorf("%w (live state: %s)", errNotPaused, state)
	}
	return nil
}

// Check live state immediately before Resume, even after a successful send:
// the ledger may be stale and the agent may have changed state meanwhile.
func (r *Runner) resumePaused(ctx context.Context, handle string) error {
	if err := r.requirePaused(ctx, handle); err != nil {
		return err
	}
	return r.Agents.Resume(ctx, handle)
}

func (r *Runner) ResumeAgent(ctx context.Context, handle string) (string, error) {
	return r.control(ctx, handle, "agent.resumed", r.resumePaused)
}

// PauseAgent interrupts an agent until it is resumed.
func (r *Runner) PauseAgent(ctx context.Context, handle string) (string, error) {
	return r.control(ctx, handle, "agent.paused", r.Agents.Pause)
}

// StopAgent stops an agent, killing its turn. The factory decides what
// that means: a builder the workstream waits on settles STOPPED, which
// fails the workstream with a question asking to retry (with a new
// builder) or abandon.
func (r *Runner) StopAgent(ctx context.Context, handle string) (string, error) {
	return r.control(ctx, handle, "agent.stopped", r.Agents.Stop)
}

// control applies one of the owner's agent verbs, records it in the feed
// (under the selected session trace), and records the state it left the
// agent in, which it returns ("" if it can't be read).
func (r *Runner) control(ctx context.Context, handle, feedType string, verb func(context.Context, string) error) (string, error) {
	a, err := r.Store.Agent(ctx, handle)
	if err != nil {
		return "", err
	}
	use := r.sessionLock(a.WS)
	if !use.TryRLock() {
		return "", errUpgrading
	}
	defer use.RUnlock()
	if w, _, err := r.Store.Workstream(ctx, a.WS); err == nil && w.Phase == "abandoned" {
		return "", errAbandoned
	}
	if _, busy := r.controls.LoadOrStore(handle, true); busy {
		return "", errAgentBusy
	}
	defer r.controls.Delete(handle)
	ctx, err = r.agentOperation(ctx, handle)
	if err != nil {
		return "", err
	}
	state, err := r.applyControl(ctx, a, feedType, verb)
	r.publish()
	return state, err
}

func (r *Runner) applyControl(ctx context.Context, a AgentRow, feedType string, verb func(context.Context, string) error) (string, error) {
	handle := a.Handle
	info := map[string]any{"handle": handle, "by": "you"}
	attempt, err := r.Store.currentAttempt(ctx, a.WS)
	if err != nil {
		return "", err
	}
	info["attempt"] = attempt
	if err := verb(ctx, handle); err != nil {
		return "", err
	}
	if err := r.Store.AddFeed(context.WithoutCancel(ctx), a.WS, feedType, info); err != nil {
		return "", err
	}
	state, err := r.Agents.State(ctx, handle)
	if err != nil {
		log.Printf("%s %s: read its state: %v", feedType, handle, err)
		state = ""
	} else {
		errMsg := ""
		if state == "FAILED" {
			errMsg = a.Error
		}
		r.Store.setAgentState(ctx, handle, state, errMsg, attempt)
	}
	return state, nil
}
