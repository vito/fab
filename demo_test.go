package fab

import (
	"context"
	"testing"
	"time"
)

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
