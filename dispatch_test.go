package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// A second serve can arrive before the first request finishes, after a
// successful send, or after the session dropped the response. Only the
// first case may still be in flight. None permits another engine call.
func TestDispatchLostWaiter(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		t.Run(fmt.Sprint(uncertain), func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					close(started)
					<-release
				}
				if uncertain {
					panic(http.ErrAbortHandler)
				}
				fmt.Fprint(w, `{"data":{"ref":"accepted"}}`)
			}))
			defer engine.Close()
			info := HolderInfo{}
			closeSlot, err := serveDispatch(t.Context(), &Client{BaseURL: engine.URL, Token: "test"}, &info)
			if err != nil {
				t.Fatal(err)
			}
			defer closeSlot()
			client := Client{BaseURL: fmt.Sprintf("http://127.0.0.1:%d/4", info.DispatchPort), Token: "test"}
			ctx, cancel := context.WithCancel(t.Context())
			gone := make(chan error, 1)
			go func() { gone <- client.Query(ctx, "send", nil, nil) }()
			<-started
			cancel()
			if err := <-gone; err == nil {
				t.Error("first serve got receipt")
			}
			close(release)
			for range 2 {
				var got struct{ Ref string }
				err := client.Query(t.Context(), "send", nil, &got)
				if (err != nil) != uncertain || (!uncertain && got.Ref != "accepted") {
					t.Fatalf("receipt: %v %v", got, err)
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("%d sends", calls.Load())
			}
		})
	}
}

type dispatchSession struct {
	Sessions
	token string
}

func (s *dispatchSession) HeldSession(string) (*Client, HolderInfo, bool) {
	return &Client{Token: s.token}, HolderInfo{DispatchPort: 1}, true
}

func TestPinnedDispatch(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	session := &dispatchSession{token: "one"}
	r := &Runner{Store: st, Factory: &EngineFactory{}, Sessions: session}
	_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: "probe", Title: "Probe"})
	if err != nil {
		t.Fatal(err)
	}
	state := State(`{"workstream":{"phase":"gate"}}`)
	var writer string
	for range 2 {
		ev.writer = ""
		_, _, err := r.startStep(ctx, &ev, state, json.RawMessage(`{"kind":"tick"}`))
		if err != nil || ev.writer == "" || writer != "" && writer != ev.writer {
			t.Fatalf("writer %q: %v", ev.writer, err)
		}
		writer = ev.writer
	}
	var busy bool
	if err := st.db.QueryRow(`SELECT step_started_at IS NOT NULL FROM events WHERE seq=?`, ev.Seq).Scan(&busy); err != nil || !busy {
		t.Fatalf("new agents could submit before grant commit: %v", err)
	}
	if interrupted, err := st.InterruptedSteps(ctx); err != nil || len(interrupted) > 0 {
		t.Fatalf("would retire dispatch holder: %v %v", interrupted, err)
	}
	session.token = "two"
	if _, _, err = r.startStep(ctx, &ev, state, ev.Body); err != errDispatchLost {
		t.Fatal("would send again on replacement holder")
	}
}

func TestDispatchMultiChainGateNextChain(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	r := &Runner{Store: st, Factory: &EngineFactory{}, Sessions: &dispatchSession{token: "one"}}
	_, ev, err := st.CreateWorkstream(ctx, Workstream{ID: "parallel", Title: "Parallel PRs"})
	if err != nil {
		t.Fatal(err)
	}
	ev.Kind = "tick"
	// Between multi-chain gate runs, gateWork is present with run="" and again=true.
	state := State(`{"workstream":{"phase":"gate"},"gateWork":{"run":"","again":true,"multiChain":true,"chainIndex":1}}`)
	_, body, err := r.startStep(ctx, &ev, state, json.RawMessage(`{"kind":"tick"}`))
	if err != nil {
		t.Fatalf("startStep failed for next chain gateWork with empty run: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if _, has := got["reviewGrants"]; has {
		t.Fatalf("unexpected reviewGrants when gateWork.run is empty: %v", got)
	}
}
