package fab

import (
	"context"
	"errors"
	"fmt"
	"log"
	"reflect"
	"strings"
	"sync/atomic"
	"time"
)

// A fresh chief is seeded, not started. Save its handle before resume.
// On restart only observe an existing turn; never run its input again.
type chiefRuntime interface {
	canStart() bool
	open(ctx context.Context, history thread, attach bool) (chiefTurn, string, error)
}

type chiefTurn interface {
	observe(context.Context, ...followup) (state string, output []AgentMessage, err error)
	control(ctx context.Context, pause bool) error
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
func (r *Runner) sendChief(ctx context.Context, id, text, model string, pausedTurn int, uploads ...ImageUpload) (thread, error) {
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
			id, err := r.Store.accept(ctx, id, text, model, r.demoChief(), uploads...)
			if err != nil {
				return nil, err
			}
			// After commit a disconnected browser cannot cancel dispatch.
			t, err := r.Store.thread(r.ctx, id)
			if err == nil {
				r.watchChief(t, false)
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

func (r *Runner) watchChief(t thread, attach bool) {
	w := &chiefWorker{commands: make(chan chiefCommand), done: make(chan struct{})}
	id := t.latest().ID
	r.chiefs.Store(id, w)
	go func() {
		defer close(w.done)
		defer r.chiefs.CompareAndDelete(id, w)
		w.run(r, t, attach)
	}()
}

func (w *chiefWorker) run(r *Runner, t thread, attach bool) {
	ctx := r.ctx
	x := t.latest()
	base := len(t) // accepted inputs plus all earlier outputs
	for _, prior := range t[:len(t)-1] {
		base += len(prior.Output)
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
				if !x.active() {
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
		c, x.Handle, err = r.Chief.open(ctx, t, attach)
	}
	if c == nil || err != nil {
		x.State = "failed"
		if attach {
			x.State = "interrupted"
		} else {
			why := ""
			if err != nil {
				why = err.Error()
			}
			x.Failure = chiefFailure("Chief launch failed", why)
		}
		save()
		return
	}
	if !attach {
		if !save() {
			return
		}
		// A lost response is ambiguous. Observe, don't retry the resume.
		_ = c.control(ctx, false)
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
		}
		changed := state != x.State || !reflect.DeepEqual(out, x.Output)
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
				x.Followups = append(x.Followups, followup{Text: req.text, After: after})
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
			if err := c.control(ctx, req.pause); err != nil {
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
		if s.active() && r.ownsThread(s.ID) {
			t, err := r.Store.thread(ctx, s.ID)
			if err != nil {
				return err
			}
			active[t.latest().session()] = true
			r.watchChief(t, true)
		}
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
// a holder, not the inputs or any earlier turns.
type DemoChief struct{ Settle time.Duration }

type demoTurn struct {
	ready   time.Time
	paused  bool
	reply   string
	inbox   []AgentMessage
	visible int
}

func (DemoChief) canStart() bool { return true }

func (d DemoChief) open(_ context.Context, t thread, attach bool) (chiefTurn, string, error) {
	if attach {
		return nil, "", errors.New("demo ended")
	}
	return &demoTurn{ready: time.Now().Add(d.Settle), reply: fmt.Sprintf("Demo chief · turn %d. You started with: %s", len(t), t[0].Input)}, "demo", nil
}
func (d *demoTurn) control(_ context.Context, pause bool) error { d.paused = pause; return nil }
func (d *demoTurn) send(_ context.Context, text string) string {
	m := textMessage("USER", text)
	m.SendIndex = len(d.inbox) + 1
	m.Ref, m.SendState = fmt.Sprintf("#%d", m.SendIndex), "confirmed"
	d.inbox = append(d.inbox, m)
	return m.Ref
}
func (d *demoTurn) observe(context.Context, ...followup) (string, []AgentMessage, error) {
	if d.paused {
		return "paused", d.inbox[:d.visible], nil
	}
	d.visible = len(d.inbox)
	if time.Now().Before(d.ready) {
		return "running", d.inbox, nil
	}
	return "idle", append(d.inbox, textMessage("ASSISTANT", d.reply)), nil
}
