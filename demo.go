package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// The demo's factory is DemoFactory (demofactory.go); here are its other
// stand-ins: prompts answered without an engine, a seeded workstream with
// a prompt of every type, and fake agents.

// DemoPrompts answers prompts without an engine: every answer that answers
// its prompt is taken.
type DemoPrompts struct{}

func (DemoPrompts) AnswerPrompt(context.Context, string, string, PromptAnswer) error { return nil }

// SeedDemoPrompts gives the demo a workstream with a prompt of every type
// pending in its "session", as an engine's prompt queue would, so the
// cards can be seen and answered without one. It does nothing if fab.db
// has prompts already.
func SeedDemoPrompts(ctx context.Context, r *Runner) error {
	if ps, err := r.Store.Prompts(ctx, PromptQuery{Limit: 1}); err != nil || len(ps) > 0 {
		return err
	}
	w, err := r.Create(ctx, Workstream{
		Title: "Demo: prompts from the session",
		Repo:  "vito/fab",
		Base:  "main",
		Brief: "Seeded by fab serve --demo: a prompt of every type waits in this workstream's session.",
	})
	if err != nil {
		return err
	}
	builder := fmt.Sprintf("DEMO-%s-builder-1", w.ID) // the demo factory's first spawn
	by := func(name, module, fn string) *PromptRequester {
		r := &PromptRequester{AgentName: name, AgentHandle: builder, Module: module, Function: fn}
		if module == "committer" {
			r.ModuleRef = "github.com/vito/agents/committer@3f9c2e1"
		}
		return r
	}
	main := "https://github.com/vito/fab @ refs/heads/main"
	branch := fmt.Sprintf("https://github.com/vito/fab @ refs/heads/fab/%s/1-change", w.ID)
	t0 := time.Now().UTC().Add(-90 * time.Second)
	prompts := []Prompt{
		{
			Type: "approval", Kind: "git-push", Message: `Allow push to ` + main + ` (requested by agent "builder", module "committer", function "Committer.push")?`,
			Requester:     by("builder", "committer", "Committer.push"),
			// Not an engine's key ("approval:v2:..."): allowing this forever
			// in the demo allows nothing a real session asks.
			PersistentKey: `demo:"git-push":"github.com/vito/agents/committer|committer":"` + main + `"`,
			Approval:      &PromptApproval{Question: "Push to " + main + "?", Subject: main, Decisions: []string{"deny", "once", "session", "forever"}},
		},
		{
			Type: "approval", Kind: "git-force-push", Message: `Allow force-push to ` + branch + ` (requested by agent "builder", module "committer", function "Committer.push")?`,
			Requester: by("builder", "committer", "Committer.push"),
			Approval:  &PromptApproval{Question: "Force-push to " + branch + "?", Subject: branch, Danger: true, Decisions: []string{"deny", "once", "session"}},
		},
		{
			Type: "choice", Kind: "prompt", Title: "Which lane?",
			Message:   "The brief touches the runner and the UI. Which lane should the build take?",
			Requester: by("builder", "", ""),
			Choice: &PromptChoice{
				Choices: []PromptChoiceOption{
					{ID: "trivial", Label: "Trivial lane", Description: "One builder, one unit, one gate round."},
					{ID: "split", Label: "Split into two units", Description: "Runner and UI build in parallel; the gate reviews both."},
					{ID: "design", Label: "Design first", Description: "Write the design note and ask before building."},
				},
				Default: "trivial", Recommended: "split", AllowOther: true, AllowNotes: true,
			},
		},
		{
			Type: "boolean", Kind: "prompt", Message: "The integration suite takes ~20 minutes. Run it before the gate?",
			Requester: by("builder", "", ""), Boolean: &PromptBoolean{Default: false},
		},
		{
			Type: "string", Kind: "prompt", Title: "Changelog entry",
			Message:   "One line for the changelog, as users should read it:",
			Requester: by("builder", "", ""), String: &PromptString{Default: "Prompts from agents now wait in fab's UI."},
		},
		{
			Type: "secret", Kind: "secret", Title: "A token for the release check",
			Message:   "Paste a GitHub token with read access to vito/fab's releases.",
			Requester: by("builder", "jev", "Jev.releaseCheck"), Secret: &PromptSecret{},
		},
		// fab.toml's default rule answers this one: the event log shows it.
		{
			Type: "approval", Kind: "git-push", Message: `Allow push to ` + branch + ` (requested by agent "builder", module "committer", function "Committer.push")?`,
			Requester: by("builder", "committer", "Committer.push"),
			Approval:  &PromptApproval{Question: "Push to " + branch + "?", Subject: branch, Decisions: []string{"deny", "once", "session"}},
		},
	}
	for i, p := range prompts {
		p.ID = fmt.Sprintf("demo%02d%s", i+1, strings.Repeat("0", 18))[:24]
		p.TraceID = fmt.Sprintf("4bf92f3577b34da6a3ce929d0e0e47%02d", i+1)
		p.SpanID = fmt.Sprintf("00f067aa0ba902%02d", i+1)
		p.CreatedAt = t0.Add(time.Duration(i) * 10 * time.Second)
		// As the queue's added event would be: recorded, and answered if
		// fab may (a grant or rule).
		if _, err := r.Store.AddPrompt(ctx, w.ID, p); err != nil {
			return err
		}
		if a, why, ok := r.autoAnswer(ctx, w.ID, p); ok {
			if _, err := r.answerPrompt(ctx, w.ID, p.ID, a, "fab", why); err != nil && !errors.Is(err, ErrPromptResolved) {
				return err // (resolved: the rules watcher got to it first)
			}
		}
	}
	r.SetPromptQueueStatus(w.ID, "queued", "demo: fake prompts, no engine")
	r.publish()
	return nil
}

// DemoAgents are fake agents for DemoFactory: each runs for Settle after the
// runner first asks about it, then goes IDLE.
type DemoAgents struct {
	Settle time.Duration

	mu    sync.Mutex
	since map[string]time.Time
	sent  map[string][]string
}

func (d *DemoAgents) settleAt(h string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.since == nil {
		d.since = map[string]time.Time{}
	}
	t, ok := d.since[h]
	if !ok {
		t = time.Now()
		d.since[h] = t
	}
	return t.Add(d.Settle)
}

func (d *DemoAgents) Wait(ctx context.Context, h string) (string, error) {
	select {
	case <-time.After(time.Until(d.settleAt(h))):
		return "IDLE", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (d *DemoAgents) State(_ context.Context, h string) (string, error) {
	if time.Now().Before(d.settleAt(h)) {
		return "RUNNING", nil
	}
	return "IDLE", nil
}

func (d *DemoAgents) Send(_ context.Context, h, text string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sent == nil {
		d.sent = map[string][]string{}
	}
	d.sent[h] = append(d.sent[h], text)
	return fmt.Sprintf("#%d", len(d.sent[h])), nil
}

// Conversation makes up a plausible one: the task, a tool call and a reply
// once the agent has settled, and whatever you sent it. A builder's hands
// fab its plan (planPullRequests); a reporter's submits the report.
func (d *DemoAgents) Conversation(_ context.Context, h string) (Conversation, error) {
	settled := !time.Now().Before(d.settleAt(h))
	d.mu.Lock()
	sent := append([]string(nil), d.sent[h]...)
	d.mu.Unlock()
	text := func(role, s string, usage *TokenUsage) AgentMessage {
		return AgentMessage{Role: role, Text: s, Blocks: []MessageBlock{{Kind: "TEXT", Text: s}}, TokenUsage: usage}
	}
	conv := Conversation{Messages: []AgentMessage{
		text("SYSTEM", "You are a fab agent ("+h+"). Work on the branch you are given; push it when you're done.", nil),
		text("USER", "Your task, from the factory: the workstream's brief.", nil),
	}}
	if settled {
		usage := &TokenUsage{InputTokens: 4210, OutputTokens: 612, CachedTokenReads: 18000, TotalTokens: 22822}
		call, result, reply := MessageBlock{Kind: "TOOL_CALL", ToolName: "push", Arguments: json.RawMessage(`{"branch":"fab/demo/1-change"}`)},
			"Pushed refs/heads/fab/demo/1-change.", "Done: one commit pushed to fab/demo/1-change; checks pass."
		switch {
		case strings.Contains(h, "-builder-"):
			call = MessageBlock{Kind: "TOOL_CALL", ToolName: "planPullRequests", Arguments: json.RawMessage(`{"branches":["fab/demo/1-change"],"titles":["demo: the change"],"bodies":["What changed, and how it was verified."]}`)}
			result = "fab will deliver one pull request: fab/demo/1-change \"demo: the change\"."
		case strings.Contains(h, "-report-"):
			call = MessageBlock{Kind: "TOOL_CALL", ToolName: "submitReport", Arguments: json.RawMessage(`{"html":"<!doctype html>…"}`)}
			result, reply = "fab keeps this report.", "Submitted the final report."
		}
		conv.Messages = append(conv.Messages,
			AgentMessage{Role: "ASSISTANT", Blocks: []MessageBlock{call}, TokenUsage: &TokenUsage{InputTokens: 2100, OutputTokens: 80, TotalTokens: 2180}},
			AgentMessage{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", Text: result}}},
			text("ASSISTANT", reply, usage))
		conv.LastReply = reply
		conv.TokenUsage = &TokenUsage{InputTokens: 6310, OutputTokens: 692, CachedTokenReads: 18000, TotalTokens: 25002}
	}
	for _, s := range sent {
		conv.Messages = append(conv.Messages, text("USER", s, nil))
	}
	return conv, nil
}
