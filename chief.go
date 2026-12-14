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
	observe(context.Context) (state string, output []AgentMessage, err error)
	control(ctx context.Context, pause bool) error
}

type chiefCommand struct {
	pause  bool
	result chan error
}

type chiefWorker struct {
	commands chan chiefCommand
	done     chan struct{}
	cursor   atomic.Pointer[replyCursor]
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
		state, out, err := c.observe(ctx)
		if err != nil {
			state, out = "interrupted", x.Output
		}
		if state == "failed" {
			if reporter, ok := c.(interface{ failure(context.Context) string }); ok {
				x.Failure = reporter.failure(ctx)
			}
		}
		if state != x.State || !reflect.DeepEqual(out, x.Output) {
			x.State, x.Output = state, out
			if !save() {
				return
			}
		}
		if cmd != nil {
			// Acknowledged, not necessarily parked yet: a pause waits
			// for the current step, a resume may already have finished.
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
			if req.pause == (state == "paused") {
				req.result <- errBusy
				continue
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
	w := v.(*chiefWorker)
	req := chiefCommand{pause, make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-w.done:
		return errBusy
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
			return errBusy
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
	ready  time.Time
	paused bool
	reply  string
}

func (DemoChief) canStart() bool { return true }

func (d DemoChief) open(_ context.Context, t thread, attach bool) (chiefTurn, string, error) {
	if attach {
		return nil, "", errors.New("demo ended")
	}
	return &demoTurn{ready: time.Now().Add(d.Settle), reply: fmt.Sprintf("Demo chief · turn %d. You started with: %s", len(t), t[0].Input)}, "demo", nil
}
func (d *demoTurn) control(_ context.Context, pause bool) error { d.paused = pause; return nil }
func (d *demoTurn) observe(context.Context) (string, []AgentMessage, error) {
	if d.paused {
		return "paused", nil, nil
	}
	if time.Now().Before(d.ready) {
		return "running", nil, nil
	}
	return "idle", []AgentMessage{textMessage("ASSISTANT", d.reply)}, nil
}
