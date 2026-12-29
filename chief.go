package fab

import (
	"context"
	"errors"
	"fmt"
	"log"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// A fresh chief is seeded, not started. Save its handle before resume.
// On restart only observe an existing turn; never run its input again.
type chiefRuntime interface {
	canStart() bool
	open(ctx context.Context, history thread, attach bool) (chiefTurn, chiefSeed, error)
}

// A new agent and the route it resolved to. The model is empty when
// attaching, or if the runtime has none to report.
type chiefSeed struct{ handle, model, provider string }

type chiefTurn interface {
	observe(context.Context, ...followup) (state string, output []AgentMessage, err error)
	control(ctx context.Context, action chiefAction) error
	send(ctx context.Context, text string) (ref string)
}

type chiefCommand struct {
	text       string // non-empty for sends, otherwise pause/resume
	pausedTurn int    // queue only on this paused turn
	pause      bool
	result     chan error
}

type chiefWorker struct {
	commands chan chiefCommand
	done     chan struct{}
	cursor   atomic.Pointer[replyCursor]
}

// Only race retirement up to the handoff. If the worker finished before
// receiving the command, start a normal turn (or use its successor). Once
// handed off, even a lost acknowledgement must never trigger another send.
func (r *Runner) sendChief(ctx context.Context, id, text string, choice modelChoice, pausedTurn int, uploads ...ImageUpload) (thread, error) {
	if id != "" && !r.ownsThread(id) {
		return nil, ErrNotFound
	}
	for {
		r.chiefStart.Lock()
		v, ok := r.chiefs.Load(id)
		if !ok {
			defer r.chiefStart.Unlock()
			if pausedTurn != 0 {
				return nil, errBusy
			}
			id, err := r.Store.acceptTurn(ctx, id, text, choice, r.demoChief(), uploads...)
			if err != nil {
				return nil, err
			}
			// After commit a disconnected browser cannot cancel dispatch.
			t, err := r.Store.thread(r.ctx, id)
			if err == nil {
				r.watchChief(t, startChief)
			}
			return t, err
		}
		r.chiefStart.Unlock()
		if len(uploads) > 0 {
			return nil, ErrInvalidNote{"send images when the current turn finishes"}
		}
		w := v.(*chiefWorker)
		err := w.command(ctx, chiefCommand{text: text, pausedTurn: pausedTurn})
		if err == errRetired {
			// Only a successful completion authorizes the ordinary send
			// fallback. Losing a holder is not permission to run a draft.
			if last := w.cursor.Load(); pausedTurn != 0 || last == nil || last.state != "idle" {
				return nil, errBusy
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		return r.Store.thread(ctx, id)
	}
}

// A retry is conditional on the exact failure the owner saw. Unlike an
// ordinary send it must never become a follow-up on a racing turn.
func (r *Runner) retryChief(ctx context.Context, id, failedAt string) (thread, error) {
	if !r.ownsThread(id) {
		return nil, ErrNotFound
	}
	r.chiefStart.Lock()
	defer r.chiefStart.Unlock()
	if _, busy := r.chiefs.Load(id); busy {
		return nil, errBusy
	}
	t, err := r.Store.thread(ctx, id)
	if err != nil {
		return nil, err
	}
	x := t.latest()
	if x.State != "failed" || x.UpdatedAt != failedAt {
		return nil, errBusy
	}
	mode := startChief
	if hs, ok := r.Sessions.(heldSessioner); ok && x.Handle != "" {
		if _, _, held := hs.HeldSession(x.session()); held {
			mode = retryStep
		}
	}
	if mode == startChief && !r.Chief.canStart() {
		return nil, errors.New("chief unavailable")
	}
	if err := r.Store.retryTurn(ctx, x, mode == retryStep); err != nil {
		return nil, err
	}
	t, err = r.Store.thread(r.ctx, id)
	if err == nil {
		r.watchChief(t, mode)
	}
	return t, err
}

// Turns start under the same lock, so one always sees either the old
// choice or the new one. A stopping holder can take seconds; release it
// outside. Until then Retry can already start a turn in its own session.
func (r *Runner) chooseModel(ctx context.Context, id string, choice modelChoice) error {
	r.chiefStart.Lock()
	stale, err := r.Store.chooseModel(ctx, id, choice)
	r.chiefStart.Unlock()
	if err == nil && stale != nil && r.Sessions != nil {
		r.Sessions.Release(stale.session())
	}
	return err
}

type chiefAction int

const (
	startChief chiefAction = iota
	recoverChief
	retryStep
	pauseChief
	resumeChief
)

func (r *Runner) watchChief(t thread, mode chiefAction) {
	w := &chiefWorker{commands: make(chan chiefCommand), done: make(chan struct{})}
	id := t.latest().ID
	r.chiefs.Store(id, w)
	go func() {
		defer r.kickWakes() // what waited for this turn
		defer close(w.done)
		defer r.chiefs.CompareAndDelete(id, w)
		if mode == startChief && len(t) > 1 {
			prev := t[len(t)-2]
			if prev.State == "failed" && prev.Handle != "" {
				r.releaseFailedChief(prev.ID, prev.Number, prev.LastFailedAt)
			}
		}
		w.run(r, t, mode)
	}()
}

func (w *chiefWorker) run(r *Runner, t thread, mode chiefAction) {
	attach := mode != startChief
	ctx := r.ctx
	x := t.latest()
	base := len(t) // accepted inputs plus all earlier outputs
	for _, prior := range t[:len(t)-1] {
		base += len(prior.Output)
	}
	if mode == retryStep {
		// A retry starts a new engine loop on the same handle. Reset the
		// optional preview before exposing the cursor or resuming.
		if hs, ok := r.Sessions.(heldSessioner); ok {
			if _, info, held := hs.HeldSession(x.session()); held {
				info.requestDisplay(ctx, "POST", x.Handle, x.LastFailedAt, x.nextStep())
			}
		}
	}
	if attach {
		w.publishCursor(base, x)
	}
	// Never retire a live turn merely because serve is shutting down.
	// Otherwise release before declaring an unknown outcome continuable.
	retired := false
	retire := func() {
		if !retired && r.Sessions != nil && ctx.Err() == nil {
			r.Sessions.Release(x.session())
			retired = true
		}
	}
	save := func() bool {
		if x.State == "interrupted" {
			retire()
		}
		for ctx.Err() == nil {
			err := r.Store.checkpoint(ctx, x)
			if err == nil {
				w.publishCursor(base, x)
				if x.State == "failed" && x.Handle != "" {
					r.keepFailedChief(x.ID, x.Number, time.Now())
				} else if !x.active() {
					if x.State == "failed" {
						// A launch failure has no agent. Retry can start the next
						// turn in its own session while this holder shuts down.
						r.chiefs.CompareAndDelete(x.ID, w)
					}
					retire()
				}
				return true
			}
			if errors.Is(err, errBusy) {
				return false
			}
			log.Printf("conversation %s: checkpoint: %v", x.ID, err)
			select {
			case <-ctx.Done():
				return false
			case <-time.After(time.Second):
			}
		}
		return false
	}
	var c chiefTurn
	var err error
	if !attach || x.Handle != "" {
		var seed chiefSeed
		c, seed, err = r.Chief.open(ctx, t, attach)
		if err == nil && !attach && seed.model != "" {
			x.Model, x.Provider = seed.model, seed.provider
			err = r.Store.pinModel(ctx, x)
		}
		x.Handle = seed.handle
		if err != nil {
			x.Handle = "" // never started, so there is nothing to resume
		}
	}
	if c == nil || err != nil {
		x.State = "failed"
		if attach {
			x.State = "interrupted"
		} else if err != nil {
			x.Failure = err.Error()
		}
		save()
		return
	}
	var resumeErr error
	if mode != recoverChief {
		if !attach && !save() {
			return
		}
		// A lost response is ambiguous. Observe, don't retry the resume.
		resumeErr = c.control(ctx, mode)
	}
	var cmd *chiefCommand
	for ctx.Err() == nil {
		state, out, err := c.observe(ctx, x.Followups...)
		if err != nil || len(out) < len(x.Output) {
			// Never erase already checkpointed dialogue on reattachment.
			state, out = "interrupted", x.Output
		}
		if state == "failed" {
			if reporter, ok := c.(interface{ failure(context.Context) string }); ok {
				x.Failure = reporter.failure(ctx)
			}
			if resumeErr != nil {
				x.Failure = "Resume: " + resumeErr.Error() + "\n" + x.Failure
			}
		}
		resumeErr = nil // only relevant if the first observation is still FAILED
		// No output yet can be nil or empty: that is no change to save.
		changed := state != x.State || len(out)+len(x.Output) > 0 && !reflect.DeepEqual(out, x.Output)
		x.State, x.Output = state, out
		// Dagger clears the mailbox synchronously, even if the step is
		// still unwinding. Reconcile against the *post*-interrupt messages
		// before accepting more sends. A lost acknowledgement (including
		// restart) leaves only the observed pause as evidence.
		if state == "paused" || (cmd != nil && cmd.pause && x.active()) {
			changed = x.markOutstanding("requested", "interrupted") || changed
		}
		if changed {
			if !save() {
				return
			}
		}
		if cmd != nil {
			// Acknowledge after observing the agent. A resume may
			// already have finished the turn.
			cmd.result <- nil
			cmd = nil
		}
		if !x.active() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(chiefPollInterval(state)):
		case req := <-w.commands:
			if req.text != "" {
				if req.pausedTurn != 0 && (x.Number != req.pausedTurn || state != "paused") {
					req.result <- errBusy
					continue
				}
				if state == "paused" {
					// The last poll may be old. Sending to a stopped agent would
					// restart it; verify the pause before touching its mailbox.
					if live, _, err := c.observe(ctx, x.Followups...); err != nil || live != "paused" {
						req.result <- errBusy
						continue
					}
				}
				// Serialize with observation and retirement. From here on only
				// the runner's context matters, not the HTTP connection.
				after := len(x.Followups) - len(x.outstanding())
				x.Followups = append(x.Followups, followup{Text: req.text, After: after, At: now()})
				if !save() {
					return
				}
				x.Followups[len(x.Followups)-1].Ref = c.send(ctx, req.text)
				if !save() {
					return
				}
				req.result <- nil
				continue
			}
			if req.pause == (state == "paused") {
				req.result <- errBusy
				continue
			}
			// Fence just the pre-interrupt attempts across a lost
			// response or restart. Never dispatch them again.
			if req.pause && x.markOutstanding("", "requested") && !save() {
				return
			}
			action := resumeChief
			if req.pause {
				action = pauseChief
			}
			if err := c.control(ctx, action); err != nil {
				req.result <- errors.New("control outcome unknown; check the conversation")
				continue
			}
			cmd = &req
		}
	}
}

func chiefPollInterval(state string) time.Duration {
	if state == "paused" {
		return 30 * time.Second // commands wake the worker immediately
	}
	return time.Second
}

func (r *Runner) controlChief(ctx context.Context, id string, pause bool) error {
	v, ok := r.chiefs.Load(id)
	if !ok {
		if _, err := r.Store.thread(ctx, id); err != nil {
			return err
		}
		return errBusy
	}
	err := v.(*chiefWorker).command(ctx, chiefCommand{pause: pause})
	if err == errRetired {
		return errBusy
	}
	return err
}

var errRetired = errors.New("chief worker retired before handoff")

func (w *chiefWorker) command(ctx context.Context, req chiefCommand) error {
	req.result = make(chan error, 1)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-w.done:
		return errRetired
	case w.commands <- req:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-w.done:
		// A fast resume may have finished and closed done before
		// this handler was scheduled again.
		select {
		case err := <-req.result:
			return err
		default:
			return errors.New("command outcome unknown; check the conversation")
		}
	case err := <-req.result:
		return err
	}
}

func (r *Runner) demoChief() bool {
	if r != nil {
		switch r.Chief.(type) {
		case DemoChief, *DemoChief:
			return true
		}
	}
	return false
}

func (r *Runner) ownsThread(id string) bool {
	return strings.HasPrefix(id, demoPrefix) == r.demoChief()
}

// Keep a failed agent available for Retry, but don't leave an abandoned
// holder running indefinitely. An earlier timer must not retire a retry
// (including a retry that has already failed again).
const failedChiefTTL = 30 * time.Minute

func (r *Runner) keepFailedChief(id string, number int, failed time.Time) {
	time.AfterFunc(time.Until(failed.Add(failedChiefTTL)), func() {
		r.releaseFailedChief(id, number, failed.UTC().Format(timeFormat))
	})
}

func (r *Runner) releaseFailedChief(id string, number int, cutoff string) {
	if r.Sessions == nil || r.ctx.Err() != nil {
		return
	}
	// Compete with retryTurn in the database. Stopping a holder can take
	// seconds; don't block sends in unrelated conversations on chiefStart.
	res, err := r.Store.db.ExecContext(r.ctx, `UPDATE conversation_turns SET handle=''
		WHERE id=? AND turn=? AND state='failed' AND handle!='' AND last_failed_at<=?`, id, number, cutoff)
	if err != nil {
		log.Printf("conversation %s: release failed chief: %v", id, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 1 {
		x := turn{threadSummary: threadSummary{ID: id}, Number: number}
		r.Sessions.Release(x.session())
	}
}

func (r *Runner) recoverChiefs(ctx context.Context) error {
	if r.Chief == nil {
		return nil
	}
	list, err := r.Store.threads(ctx)
	if err != nil {
		return err
	}
	active := map[string]bool{}
	for _, s := range list {
		if !r.ownsThread(s.ID) || (!s.active() && s.State != "failed") {
			continue
		}
		failed, _ := time.Parse(timeFormat, s.LastFailedAt)
		if s.State == "failed" && time.Since(failed) >= failedChiefTTL {
			continue
		}
		t, err := r.Store.thread(ctx, s.ID)
		if err != nil {
			return err
		}
		x := t.latest()
		if s.active() {
			mode := recoverChief
			if x.Event != nil && x.Handle == "" {
				// Its event is spent, but no agent was ever resumed: the
				// handle is saved first. Launch it, as nobody will ask again.
				mode = startChief
			}
			r.watchChief(t, mode)
		} else if x.Handle != "" {
			r.keepFailedChief(x.ID, x.Number, failed)
		} else {
			continue
		}
		active[x.session()] = true
	}
	if hn, ok := r.Sessions.(heldNamer); ok {
		for _, name := range hn.HeldNames() {
			if strings.HasPrefix(name, chiefPrefix) && !active[name] {
				r.Sessions.Release(name)
			}
		}
	}
	return nil
}

// DemoChief makes no engine calls. A restart loses its timer, like losing
// a holder, not the inputs or any earlier turns. With a Runner, a message
// like "Demo: ask approval secret" has it wait on such prompts (demoAsks).
type DemoChief struct {
	Settle time.Duration
	Runner *Runner
	Clock  *DemoClock // its own if nil
}

type demoTurn struct {
	runner  *Runner
	session string
	id      string
	settle  time.Duration
	clock   *DemoClock
	paused  bool
	reply   string
	turn    turn
	begun   bool
	calls   []AgentMessage // before the inbox
	inbox   []AgentMessage
	visible int
	asks    []Prompt
	asked   int
	waiting bool
}

func (DemoChief) canStart() bool { return true }

func (d DemoChief) open(ctx context.Context, t thread, attach bool) (chiefTurn, chiefSeed, error) {
	x := t.latest()
	if attach {
		if d.Runner != nil {
			d.Runner.endPrompts(ctx, x.session(), nil, "demo ended")
		}
		return nil, chiefSeed{}, errors.New("demo ended")
	}
	seed := chiefSeed{"demo", x.Model, x.Provider}
	if x.Model == "" {
		seed.model, seed.provider = "claude-opus-4-6", "anthropic"
	}
	clock := d.Clock
	if clock == nil {
		clock = &DemoClock{}
	}
	clock.start(x.ID, d.Settle)
	return &demoTurn{
		runner: d.Runner, session: x.session(), id: x.ID, settle: d.Settle, clock: clock, asks: demoAsks(x.Input), turn: x,
		reply: fmt.Sprintf("Demo chief · turn %d. You started with: %s", len(t), t[0].Input),
	}, seed, nil
}
func (d *demoTurn) control(ctx context.Context, action chiefAction) error {
	d.paused = action == pauseChief
	if d.paused {
		// An interrupt cancels the call that asked.
		for _, p := range d.pending(ctx) {
			d.runner.promptRemoved(ctx, d.session, p.ID, "canceled")
		}
	}
	return nil
}
func (d *demoTurn) pending(ctx context.Context) []PromptRecord {
	if d.runner == nil {
		return nil
	}
	ps, _ := d.runner.Store.Prompts(ctx, PromptQuery{WS: d.session, Pending: true})
	return ps
}
func (d *demoTurn) send(_ context.Context, text string) string {
	m := textMessage("USER", text)
	m.SendIndex = len(d.inbox) + 1
	m.Ref, m.SendState = fmt.Sprintf("#%d", m.SendIndex), "confirmed"
	d.inbox = append(d.inbox, m)
	d.asks = append(d.asks, demoAsks(text)...)
	return m.Ref
}
func (d *demoTurn) observe(ctx context.Context, _ ...followup) (string, []AgentMessage, error) {
	if !d.begun {
		d.begun, d.calls = true, demoWatch(ctx, d.runner, d.turn)
	}
	if d.paused {
		return "paused", slices.Concat(d.calls, d.inbox[:d.visible]), nil
	}
	d.visible = len(d.inbox)
	said := slices.Concat(d.calls, d.inbox)
	if left, _ := d.clock.left(d.id); left > 0 {
		return "running", said, nil
	}
	if d.runner != nil {
		for _, p := range d.asks {
			d.asked++
			p.ID, p.CreatedAt = fmt.Sprint(d.asked), time.Now().UTC()
			p.Requester = &PromptRequester{AgentName: "chief", AgentHandle: "demo", Module: "fab", Function: "Fab.demo"}
			d.runner.promptAdded(ctx, d.session, p)
			d.waiting = true
		}
		d.asks = nil
	}
	if len(d.pending(ctx)) > 0 {
		return "waiting", said, nil
	}
	if d.waiting {
		// Answered or canceled: finish the call before replying.
		d.waiting = false
		d.clock.start(d.id, d.settle)
		return "running", said, nil
	}
	if d.runner != nil && d.turn.Event != nil {
		calls, reply := demoWoken(ctx, d.runner, d.turn)
		said, d.reply = append(said, calls...), reply
	}
	return "idle", append(said, textMessage("ASSISTANT", d.reply)), nil
}
