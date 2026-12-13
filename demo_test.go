package fab

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// Drive the worker synchronously so the queue order and the instant of
// settlement are under test control.
func waitingDemo(t *testing.T, questions ...string) (*Runner, *DemoAgents, string) {
	t.Helper()
	ctx := t.Context()
	d := &DemoAgents{}
	r := &Runner{Store: openTestStore(t), Factory: DemoFactory{Agents: d}, Agents: d}
	if _, err := r.Create(ctx, Workstream{ID: "w", Title: "test", Brief: "original brief"}); err != nil {
		t.Fatal(err)
	}
	drainDemo(t, r)
	blocking := true
	for _, id := range questions {
		putNotes(t, r, NoteInput{ID: id, Kind: "QUESTION", Text: "Which?", Blocking: &blocking})
	}
	agents, err := r.Store.Agents(ctx, "w")
	if err != nil || len(agents) != 1 {
		t.Fatalf("builders: %v %v", agents, err)
	}
	return r, d, agents[0].Handle
}

func drainDemo(t *testing.T, r *Runner) Workstream {
	t.Helper()
	if err := r.Drain(t.Context(), "w"); err != nil {
		t.Fatal(err)
	}
	w, _, err := r.Store.Workstream(t.Context(), "w")
	if err != nil || w.Phase != "build" {
		t.Fatalf("expected build, got %+v %v", w, err)
	}
	return w
}

func TestBuilderAnswerBatch(t *testing.T) {
	for _, mode := range []string{"rapid", "slow", "before-settle", "stopped"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			r, d, h := waitingDemo(t, "w/a", "w/b")
			settle := func() {
				if _, ok, err := r.Store.AgentSettled(ctx, h, "IDLE", ""); err != nil || !ok {
					t.Fatalf("settle: %v %v", ok, err)
				}
				if w := drainDemo(t, r); len(w.WaitingOn) == 0 {
					t.Fatal("didn't park")
				}
			}
			if mode != "before-settle" {
				settle()
			}
			if _, err := r.Steer(ctx, "w", "guidance"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := r.AnswerNote(ctx, "w/a", "first answer"); err != nil {
				t.Fatal(err)
			}
			if mode != "rapid" {
				drainDemo(t, r)
				if len(d.sent[h]) != 1 {
					t.Fatal("resumed early")
				}
			}
			if mode == "before-settle" {
				settle()
			}
			if mode == "stopped" {
				if err := d.Stop(ctx, h); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := r.AnswerNote(ctx, "w/b", "second answer"); err != nil {
				t.Fatal(err)
			}
			w := drainDemo(t, r)
			waits, err := r.Store.WaitingAgents(ctx)
			if err != nil || len(w.WaitingOn) != 0 || len(waits) != 1 || (waits[0].Handle == h) == (mode == "stopped") {
				t.Fatalf("after answers: %+v %+v %v", w, waits, err)
			}
			count := 0
			for _, msgs := range d.sent {
				count += len(msgs)
			}
			msgs := d.sent[waits[0].Handle]
			if count != 2 || len(msgs) == 0 {
				t.Fatalf("expected one combined resume: %v", d.sent)
			}
			for _, part := range []string{"guidance", "first answer", "second answer"} {
				if !strings.Contains(msgs[len(msgs)-1], part) {
					t.Fatalf("missing %s: %v", part, msgs)
				}
			}
		})
	}
}

func TestDemoPausedBeforeSettlement(t *testing.T) {
	ctx := t.Context()
	r, d, h := waitingDemo(t, "w/q")
	if err := d.Pause(ctx, h); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Steer(ctx, "w", "use green"); err != nil {
		t.Fatal(err)
	}
	drainDemo(t, r)
	if st, _ := d.State(ctx, h); st != "PAUSED" {
		t.Fatalf("resumed before unblocked: %s", st)
	}
	putNotes(t, r, NoteInput{ID: "w/q", Kind: "QUESTION", Status: "DROPPED", Text: "obsolete"})
	if _, err := r.Tick(ctx, "w"); err != nil {
		t.Fatal(err)
	}
	drainDemo(t, r)
	if st, _ := d.State(ctx, h); st == "PAUSED" || len(d.sent[h]) != 2 || !strings.Contains(d.sent[h][1], "use green") {
		t.Fatalf("after tick: %s %v", st, d.sent[h])
	}
}

func TestDemoStoppedBeforeAnswerStep(t *testing.T) {
	ctx := t.Context()
	r, d, h := waitingDemo(t, "w/q")
	putNotes(t, r, NoteInput{ID: "w/q", Kind: "QUESTION", Text: "Should this be a stack?"})
	if _, _, err := r.AnswerNote(ctx, "w/q", "No, one PR"); err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(ctx, h); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := r.Store.AgentSettled(ctx, h, "STOPPED", ""); err != nil || !ok {
		t.Fatalf("settle: %v %v", ok, err)
	}
	drainDemo(t, r)
	waits, err := r.Store.WaitingAgents(ctx)
	if err != nil || len(waits) != 1 || waits[0].Handle == h {
		t.Fatalf("replacement: %v %v", waits, err)
	}
	fresh := waits[0].Handle
	if msgs := d.sent[fresh]; len(msgs) != 1 || !strings.Contains(msgs[0], "No, one PR") {
		t.Fatalf("lost answer: %v", msgs)
	}
	if _, ok, err := r.Store.AgentSettled(ctx, fresh, "IDLE", ""); err != nil || !ok {
		t.Fatalf("replacement settle: %v %v", ok, err)
	}
	if err := r.Drain(ctx, "w"); err != nil {
		t.Fatal(err)
	}
	_, state, err := r.Store.Workstream(ctx, "w")
	var s demoState
	if err != nil || json.Unmarshal(state, &s) != nil || s.Plan == nil || len(s.Plan.Layers) != 1 {
		t.Fatalf("quoted question changed delivery: %s %v", state, err)
	}
}

func TestDemoRecreateWorkstream(t *testing.T) {
	ctx := t.Context()
	r, d, old := waitingDemo(t)
	p, err := r.PreviewDelete(ctx, "workstream", "w")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Delete(ctx, "workstream", "w", DeleteOptions{Token: p.Token}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Create(ctx, Workstream{ID: "w", Title: "new", Brief: "new task"}); err != nil {
		t.Fatal(err)
	}
	drainDemo(t, r)
	waits, err := r.Store.WaitingAgents(ctx)
	if err != nil || len(waits) != 1 || waits[0].Handle == old || !slices.Equal(d.sent[waits[0].Handle], []string{"new task"}) {
		t.Fatalf("recreated: %v %v %v", waits, d.sent, err)
	}
}

func TestReconcileWaiting(t *testing.T) {
	for _, mode := range []string{"delete", "drop", "child"} {
		t.Run(mode, func(t *testing.T) {
			const id = "w/sub/q"
			ctx := t.Context()
			r, d, h := waitingDemo(t, id)
			if _, ok, err := r.Store.AgentSettled(ctx, h, "IDLE", ""); err != nil || !ok {
				t.Fatalf("settle: %v %v", ok, err)
			}
			tick := func() Workstream {
				if _, err := r.Tick(ctx, "w"); err != nil {
					t.Fatal(err)
				}
				return drainDemo(t, r)
			}
			if w := tick(); !slices.Equal(w.WaitingOn, []string{id}) || len(d.sent[h]) != 1 {
				t.Fatalf("tick woke builder: %+v", w)
			}
			switch mode {
			case "delete":
				p, err := r.PreviewDelete(ctx, "note", id)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := r.Delete(ctx, "note", id, DeleteOptions{Token: p.Token}); err != nil {
					t.Fatal(err)
				}
			case "drop":
				putNotes(t, r, NoteInput{ID: id, Kind: "QUESTION", Status: "DROPPED", Text: "obsolete"})
			case "child":
				if _, err := r.Create(ctx, Workstream{ID: "w/sub", Title: "sub"}); err != nil {
					t.Fatal(err)
				}
			}
			if w := tick(); len(w.WaitingOn) != 0 || len(d.sent[h]) != 2 {
				t.Fatalf("still parked: %+v", w)
			}
		})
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
