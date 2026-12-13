package fab

import (
	"context"
	"testing"
	"time"
)

func TestDemoDiscardedRefs(t *testing.T) {
	ctx := context.Background()
	d := &DemoAgents{}
	d.Pause(ctx, "a")
	first, _ := d.Send(ctx, "a", "discard me")
	d.Pause(ctx, "a")
	second, _ := d.Send(ctx, "a", "keep me")
	if first.Ref != "#1" || second.Ref != "#2" {
		t.Fatalf("refs across interrupt: %+v %+v", first, second)
	}
}

func TestDemoHistorySurvivesControls(t *testing.T) {
	ctx := context.Background()
	d := &DemoAgents{}
	before, _ := d.Conversation(ctx, "a")
	d.Settle = time.Hour
	d.Send(ctx, "a", "second turn")
	d.Pause(ctx, "a")
	d.Send(ctx, "a", "still queued")
	d.Stop(ctx, "a")
	after, _ := d.Conversation(ctx, "a")
	if before.LastReply == "" || after.LastReply != before.LastReply || after.TokenUsage == nil || len(after.Messages) != len(before.Messages)+1 || after.Messages[len(before.Messages)].Text != "second turn" {
		t.Fatalf("committed history: %+v", after)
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
