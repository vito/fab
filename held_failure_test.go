package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the same event loop and holder endpoint as serve. Mock only
// the engine's tunnel and factory selections.
func heldRunner(t *testing.T, phase string, query func(http.ResponseWriter, *http.Request, string, string)) (*Runner, string) {
	t.Helper()
	ctx := t.Context()
	st := openTestStore(t)
	w, ev, err := st.CreateWorkstream(ctx, Workstream{ID: "control", Title: "Probe"})
	if err != nil {
		t.Fatal(err)
	}
	state := State(fmt.Sprintf(`{"workstream":{"id":"control","phase":%q},"pendingKickback":true}`, phase))
	if err = st.ApplyStep(ctx, ev, nil, StepResult{State: state}, nil); err != nil {
		t.Fatal(err)
	}
	engine := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var q struct {
			Query     string
			Variables map[string]any
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(q.Query, "machine") {
			fmt.Fprint(rw, `{"data":{"factory":{"machine":"{\"transitions\":[]}"}}}`)
			return
		}
		event, _ := q.Variables["event"].(string)
		query(rw, r, q.Query, event)
	}))
	t.Cleanup(engine.Close)
	info := HolderInfo{Name: w.ID}
	c := &Client{BaseURL: engine.URL}
	stop, err := serveSteps(ctx, &info, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	sessions := &ControlSessions{Control: &Client{BaseURL: "http://unused.invalid"}, Sessions: &probeHeld{localSession{c}, info}}
	return &Runner{Store: st, Sessions: sessions, Factory: &EngineFactory{Sessions: sessions}, PollInterval: -1, PromptSyncInterval: -1}, w.ID
}

type probeHeld struct {
	localSession
	info HolderInfo
}

func (p *probeHeld) HeldSession(name string) (*Client, HolderInfo, bool) {
	return p.client, p.info, true
}

func heldOK(rw http.ResponseWriter, phase string) {
	result := fmt.Sprintf(`{"state":{"workstream":{"id":"control","phase":%q}}}`, phase)
	fmt.Fprintf(rw, `{"data":{"factory":{"step":%q}}}`, result)
}

func TestHeldSetupRetry(t *testing.T) {
	for _, phase := range []string{"gate", "deliver"} {
		t.Run(phase, func(t *testing.T) {
			ctx := t.Context()
			var lookups, calls atomic.Int32
			r, ws := heldRunner(t, phase, func(rw http.ResponseWriter, req *http.Request, q, event string) {
				if strings.Contains(q, "service(") {
					if lookups.Add(1) == 1 {
						http.Error(rw, "tunnel unavailable", 503)
						return
					}
					fmt.Fprint(rw, `{"data":{"host":{"service":{"id":"service"}}}}`)
					return
				}
				if !strings.Contains(event, fmt.Sprintf("steer-%d", calls.Add(1))) {
					t.Error("steers out of order")
				}
				heldOK(rw, phase)
			})
			r.Factory.(*EngineFactory).FabPort = 7070
			for _, text := range []string{"steer-1", "steer-2"} {
				if _, err := r.Steer(ctx, ws, text); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.Drain(ctx, ws); err == nil {
				t.Fatal("expected setup error")
			}
			if p, _ := r.Store.PendingEvents(ctx, ws); len(p) != 2 || calls.Load() != 0 {
				t.Fatal("consumed a steer")
			}
			if err := r.Drain(ctx, ws); err != nil {
				t.Fatal(err)
			}
			if lookups.Load() != 2 || calls.Load() != 2 {
				t.Fatal(lookups.Load(), calls.Load())
			}
		})
	}
}

func TestHeldUnknownOutcome(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var sends atomic.Int32
	r, ws := heldRunner(t, "gate", func(rw http.ResponseWriter, req *http.Request, q, event string) {
		if sends.Add(1) == 1 {
			panic(http.ErrAbortHandler)
		} // engine read the send, lost its reply
		heldOK(rw, "gate")
	})
	r.TickInterval = 30 * time.Millisecond
	if _, err := r.Tick(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); r.Stop(time.Second) }()
	eventually(t, "recovery question", func() bool { qs, _ := r.Store.Questions(ctx, ws, true); return len(qs) == 1 })
	if _, err := r.Tick(ctx, ws); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	cancel()
	r.Stop(time.Second)
	if sends.Load() != 1 {
		t.Fatal("replayed before confirmation")
	}
	ctx = t.Context()
	if err := r.Drain(ctx, ws); !errors.Is(err, errAwaitConfirmation) {
		t.Fatal(err)
	}
	qs, _ := r.Store.Questions(ctx, ws, true)
	if _, _, err := r.Store.AnswerQuestion(ctx, qs[0].ID, "no"); err == nil {
		t.Fatal("unexpected retry")
	}
	if _, _, err := r.Store.AnswerQuestion(ctx, qs[0].ID, "Retry original step"); err != nil {
		t.Fatal(err)
	}
	if err := r.Drain(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if sends.Load() != 3 {
		t.Fatal("expected authorized retry then queued tick", sends.Load())
	}
}

// The deleting server died after closing admission but before release.
// Even a completed call may have effects we never committed.
func TestHeldInterruptedDelete(t *testing.T) {
	for _, phase := range []string{"gate", "deliver"} {
		t.Run(phase, func(t *testing.T) {
			ctx := t.Context()
			st := openTestStore(t)
			e := newFakeGQL(t, DemoFactory{Reporter: true})
			dir := t.TempDir()
			w, created, err := st.CreateWorkstream(ctx, Workstream{ID: "probe", Title: "Probe"})
			if err != nil {
				t.Fatal(err)
			}
			state := State(fmt.Sprintf(`{"workstream":{"id":"probe","phase":%q,"repo":"o/r"},"round":{"gate":1}}`, phase))
			if err := st.ApplyStep(ctx, created, nil, StepResult{State: state}, nil); err != nil {
				t.Fatal(err)
			}
			h := testHolder(t, e, dir)
			if _, err := h.Session(ctx, w.ID); err != nil {
				t.Fatal(err)
			}
			_, info, _ := h.HeldSession(w.ID)
			ev, err := st.AppendEvent(ctx, w.ID, map[string]any{"kind": "tick"})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.reserveStep(ctx, ev, info); err != nil {
				t.Fatal(err)
			}
			if err := st.StepStarted(ctx, ev.Seq); err != nil {
				t.Fatal(err)
			}
			if _, err := st.joinStep(ctx, &ev, info, &EngineFactory{}, state, json.RawMessage(`{"kind":"tick","writer":"first"}`)); err != nil {
				t.Fatal(err)
			}
			if err := info.cancelSelection(ctx); err != nil {
				t.Fatal(err)
			}
			var r *Runner
			for range 2 {
				r = holderRunner(t, e, st, testHolder(t, e, dir), t.TempDir())
				if err := r.Drain(ctx, w.ID); !errors.Is(err, errAwaitConfirmation) {
					t.Fatal(err)
				}
				if h.Held(w.ID) || e.stepsIn(w.ID, "tick") != 1 {
					t.Fatal("closed holder survived or tick replayed")
				}
			}
			qs, err := st.Questions(ctx, w.ID, true)
			if err != nil || len(qs) != 1 || qs[0].Kind != "held-retry" {
				t.Fatal(qs, err)
			}
			if _, _, err := st.AnswerQuestion(ctx, qs[0].ID, "Retry original step"); err != nil {
				t.Fatal(err)
			}
			if err := r.Drain(ctx, w.ID); err != nil {
				t.Fatal(err)
			}
			if pending, err := st.PendingEvents(ctx, w.ID); err != nil || len(pending) != 0 || e.stepsIn(w.ID, "tick") != 2 {
				t.Fatal("expected one confirmed retry", pending, err)
			}
		})
	}
}

func TestHeldDeleteCancelsSelection(t *testing.T) {
	ctx := t.Context()
	started, stopped := make(chan struct{}), make(chan struct{})
	r, ws := heldRunner(t, "deliver", func(rw http.ResponseWriter, req *http.Request, q, event string) {
		close(started)
		<-req.Context().Done()
		close(stopped)
	})
	if _, err := r.Tick(ctx, ws); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- r.Drain(ctx, ws) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatal(err)
	}
	if errs := r.stopForDelete(ctx, ws); len(errs) != 0 {
		t.Fatal(errs)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("selection still running")
	}
	<-done
}
