package fab

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

// Held, the demo stands still but for what a test settles, and time spent
// held doesn't count.
func TestDemoClock(t *testing.T) {
	st := openTestStore(t)
	clock := &DemoClock{}
	clock.Hold(true)
	d := &DemoAgents{Settle: 50 * time.Millisecond, Clock: clock}
	srv := httptest.NewServer(Handler(st, &Runner{Store: st, Demo: clock}))
	defer srv.Close()
	if _, _, err := st.CreateWorkstream(t.Context(), Workstream{ID: "atlas/x", Title: "X"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO agents(handle,ws,role,created_at,updated_at) VALUES('a','atlas/x','builder',?1,?1)`, now()); err != nil {
		t.Fatal(err)
	}
	state := func(h, want string) {
		t.Helper()
		if got, _ := d.State(t.Context(), h); got != want {
			t.Errorf("%s is %s, want %s", h, got, want)
		}
	}
	call(t, srv, "POST", "/v1/demo", map[string]any{"settle": "atlas/x"}, 409, nil) // not started
	state("a", "RUNNING")
	state("b", "RUNNING")
	time.Sleep(100 * time.Millisecond)
	state("a", "RUNNING")
	call(t, srv, "POST", "/v1/demo", map[string]any{"settle": "atlas/x"}, 204, nil)
	call(t, srv, "POST", "/v1/demo", map[string]any{"settle": "atlas/x"}, 409, nil)
	state("a", "IDLE")
	state("b", "RUNNING")
	call(t, srv, "POST", "/v1/demo", map[string]any{"hold": false}, 204, nil)
	if left, _ := clock.left("b"); left == 0 {
		t.Error("time spent held counted")
	}
	if st, err := d.Wait(t.Context(), "b"); st != "IDLE" || err != nil {
		t.Errorf("released: %s %v", st, err)
	}
}

// The demo's agents stay paused until a steer's send resumes them, as
// factory/'s does (a plain message only queues), and a stopped one settles
// STOPPED, so the demo shows what Pause and Stop do.
func TestDemoAgentsPauseStop(t *testing.T) {
	ctx := context.Background()
	d := &DemoAgents{Settle: 20 * time.Millisecond}
	f := DemoFactory{Agents: d}
	if err := d.Pause(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Send(ctx, "a", "a message"); err != nil {
		t.Fatal(err)
	}
	if st, _ := d.State(ctx, "a"); st != "PAUSED" {
		t.Fatalf("paused, then messaged: %s", st)
	}
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if st, err := d.Wait(short, "a"); err == nil {
		t.Fatalf("a paused agent settled %s", st)
	}
	state := `{"workstream":{"phase":"build"},"agents":[{"handle":"a","role":"builder"}],"waiting":"a"}`
	if _, err := f.Step(ctx, "ws", State(state), []byte(`{"kind":"steer","text":"go on"}`)); err != nil {
		t.Fatal(err)
	}
	if st, err := d.Wait(ctx, "a"); err != nil || st != "IDLE" {
		t.Fatalf("steered: %s %v", st, err)
	}
	if conv, _ := d.Conversation(ctx, "a"); conv.Messages[len(conv.Messages)-1].Text != "go on" {
		t.Errorf("the steer was not sent: %+v", conv.Messages)
	}

	if err := d.Stop(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if st, err := d.Wait(ctx, "b"); err != nil || st != "STOPPED" {
		t.Fatalf("stopped: %s %v", st, err)
	}
	if err := d.Pause(ctx, "b"); err == nil {
		t.Error("paused a stopped agent")
	}
}
