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
		ID:    "fab/demo/prompts",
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

// SeedDemoScopes gives the demo scopes to look at: two roots (fab, dagger),
// workstreams at paths, decisions above them (constraints), blocking
// questions, a follow-on question and tasks blockedBy work in other scopes,
// so Needs-you ranks by leverage and BLOCKED shows where it's derived; and
// TASKs ready to start, one of them readied by a seeded answer. It does
// nothing if fab.db has a note at "fab" already.
func SeedDemoScopes(ctx context.Context, r *Runner) error {
	if _, _, err := r.Store.Note(ctx, "fab"); err == nil || !errors.Is(err, ErrNotFound) {
		return err
	}
	yes, no := true, false
	note := func(in NoteInput) error {
		if in.By == "" {
			in.By = "AGENT"
		}
		_, err := r.PutNote(ctx, in)
		if err != nil {
			return fmt.Errorf("%s: %w", in.ID, err)
		}
		return nil
	}
	ws := func(w Workstream) error {
		_, err := r.Create(ctx, w)
		if err != nil {
			return fmt.Errorf("%s: %w", w.ID, err)
		}
		return nil
	}
	steps := []func() error{
		func() error {
			return note(NoteInput{ID: "fab", Kind: "TASK", By: "USER", Text: "fab: a Dagger-native software factory\n\nWorkstreams through the factory's rules, notes as memory, a UI for the owner.", Labels: []string{"repo:vito/fab"}})
		},
		func() error {
			return note(NoteInput{ID: "fab/engine-only", Kind: "DECISION", By: "USER", Text: "fab talks to the engine with plain GraphQL over HTTP: no SDK."})
		},
		func() error {
			return note(NoteInput{ID: "fab/intake", Kind: "TASK", By: "USER", Text: "Intake: from a sentence to a brief the factory can run"})
		},
		func() error {
			return note(NoteInput{ID: "fab/intake/one-question-at-a-time", Kind: "DECISION", By: "USER", Text: "Intake asks one question at a time, never a form."})
		},
		func() error {
			return note(NoteInput{ID: "fab/intake/repo-discovery", Kind: "QUESTION", Blocking: &yes,
				Text:    "Should intake find the repo from the brief, or always ask for owner/repo?",
				Options: []string{"Find it, confirm it", "Always ask"}, Recommended: "Find it, confirm it"})
		},
		func() error {
			return ws(Workstream{ID: "fab/intake/triage-box", Title: "Triage box", Repo: "vito/fab", Base: "main",
				Brief: "A box on the home page where a sentence becomes a draft workstream.", Model: "claude-opus-4-6"})
		},
		func() error {
			return note(NoteInput{ID: "fab/intake/triage-box/shape", Kind: "QUESTION", Blocking: &yes,
				Text:    "One box that drafts a brief, or a box per field (title, repo, brief)?",
				Options: []string{"One box", "A box per field"}, Recommended: "One box",
				Agent: "DEMO-fab/intake/triage-box-builder-1"})
		},
		func() error {
			return note(NoteInput{ID: "fab/intake/triage-box/keyed", Kind: "DECISION", Text: "Drafts are keyed by the sentence's hash, so a resubmit is the same draft."})
		},
		func() error {
			return note(NoteInput{ID: "fab/notes", Kind: "TASK", By: "USER", Text: "Notes: memory with scopes and leverage"})
		},
		func() error {
			return ws(Workstream{ID: "fab/notes/dogfood", Title: "Dogfood notes on fab", Repo: "vito/fab", Base: "main",
				Brief:     "Use notes and scopes for fab's own work, and fix what hurts.",
				BlockedBy: []string{"fab/intake/repo-discovery"}})
		},
		func() error {
			return note(NoteInput{ID: "fab/notes/dogfood/naming", Kind: "QUESTION", Design: &no, Blocking: &no,
				Text: "Name the brief's sections after the design doc, or after what agents do with them?", Options: []string{"Design doc", "Agent verbs"}})
		},
		func() error {
			return note(NoteInput{ID: "fab/notes/follow-up", Kind: "QUESTION", Blocking: &yes,
				Text:      "Once the triage box's shape is settled: should its drafts become TASK notes directly?",
				Options:   []string{"Yes, as TASKs", "Only when started"},
				BlockedBy: []string{"fab/intake/triage-box/shape"}})
		},
		func() error {
			return note(NoteInput{ID: "dagger", Kind: "TASK", By: "USER", Text: "dagger: engine work fab needs"})
		},
		func() error {
			return note(NoteInput{ID: "dagger/engine/cross-session", Kind: "TASK", Status: "DONE", Evidence: []string{"dagger/dagger#15479"},
				Text: "Query.agent(handle:) across sessions"})
		},
		func() error {
			return note(NoteInput{ID: "dagger/engine/prompt-queue", Kind: "TASK", Text: "A session's prompts queue for fab to answer", Labels: []string{"pr:dagger/dagger#15488"}})
		},
		func() error {
			return note(NoteInput{ID: "fab/ui/prompt-history", Kind: "TASK", Text: "Show answered prompts in each workstream's history",
				BlockedBy: []string{"dagger/engine/prompt-queue"}})
		},
		// Ready to start: plain TASKs nothing holds up, with no workstream
		// at their path. The first holds up other work, so it ranks first;
		// one names its repo; one names two, so you pick. (The prompt queue
		// is not: it has a pull request already. Nor are umbrellas like fab
		// and dagger, with open work under them.)
		func() error {
			return note(NoteInput{ID: "dagger/engine/agent-events", Kind: "TASK", Labels: []string{"repo:dagger/dagger"},
				Text: "Stream an agent's state changes to the session's clients"})
		},
		func() error {
			return note(NoteInput{ID: "fab/ui/live-agents", Kind: "TASK", Labels: []string{"repo:vito/fab"},
				Text: "Show agents' states live, without polling\n\nAs /fab/ui/no-polling says.", BlockedBy: []string{"dagger/engine/agent-events"}})
		},
		func() error {
			return note(NoteInput{ID: "fab/ui/pause-stop", Kind: "TASK", By: "USER", Labels: []string{"repo:vito/fab"},
				Text: "Pause and Stop buttons for agents\n\nThe engine calls are agent(handle:) { pause(interrupt: true) } and { stop(kill: true) }."})
		},
		func() error {
			return note(NoteInput{ID: "fab/tools/browser", Kind: "TASK", Labels: []string{"repo:vito/fab", "repo:vito/agents"},
				Text: "Share the browser tools between fab's agents and vito/agents"})
		},
		// One that becomes ready when its blocking question is answered,
		// as the seed does: the feed says so (note.ready).
		func() error {
			return note(NoteInput{ID: "fab/intake/one-box", Kind: "TASK", By: "USER", Labels: []string{"repo:vito/fab"},
				Text: "One box for every ask\n\nThe composer becomes one box; what you type is routed to a workstream, a question or new work."})
		},
		func() error {
			return note(NoteInput{ID: "fab/intake/one-box/path-field", Kind: "QUESTION", Blocking: &yes,
				Text:    "Does the one box keep a path field, or is the path always suggested?",
				Options: []string{"Suggested, editable under 'more'", "Always a field"}, Recommended: "Suggested, editable under 'more'"})
		},
		func() error {
			_, _, err := r.AnswerNote(ctx, "fab/intake/one-box/path-field", "Suggested, editable under 'more'")
			return err
		},
		// Decided, not done: the owner's decisions nothing implements yet.
		// fab/engine-only and one-question-at-a-time above are (their
		// scopes are umbrellas), and so are a plain one under fab/notes and
		// an answer in fab/ui, a namespace. Not so: no-polling, which
		// fab/ui/live-agents names, and path-field, under the TASK one-box.
		func() error {
			return note(NoteInput{ID: "fab/ui/no-polling", Kind: "DECISION", By: "USER", Text: "The UI never polls: every change arrives over SSE."})
		},
		func() error {
			return note(NoteInput{ID: "fab/notes/plain-text", Kind: "DECISION", By: "USER", Labels: []string{"repo:vito/fab"},
				Text: "Briefs stay plain text: no Markdown rendering in agents' context."})
		},
		func() error {
			return note(NoteInput{ID: "fab/ui/theme-default", Kind: "QUESTION", Labels: []string{"repo:vito/fab"},
				Text:    "Which theme does the UI start in?",
				Options: []string{"Follow the system, with a toggle", "Always dark"}, Recommended: "Follow the system, with a toggle"})
		},
		func() error {
			_, _, err := r.AnswerNote(ctx, "fab/ui/theme-default", "Follow the system, with a toggle")
			return err
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	r.publish()
	return nil
}

// DemoAgents are fake agents for DemoFactory: each runs for Settle after the
// runner first asks about it, then goes IDLE. A paused one stays PAUSED
// until it is resumed (DemoFactory's sends resume it, as factory/'s do),
// then runs for Settle again; a stopped one is STOPPED.
type DemoAgents struct {
	Settle time.Duration

	mu        sync.Mutex
	since     map[string]time.Time
	sent      map[string][]string // consumed, visible in Conversation
	queued    map[string][]string // waiting for Resume
	sequence  map[string]int      // includes discarded messages
	completed map[string]bool     // a committed reply survives subsequent turns
	paused    map[string]bool
	stopped   map[string]bool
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

// Wait returns once the agent settles: IDLE once it ran for Settle
// unpaused, or STOPPED.
func (d *DemoAgents) Wait(ctx context.Context, h string) (string, error) {
	for {
		st, _ := d.State(ctx, h)
		if st == "IDLE" || st == "STOPPED" {
			return st, nil
		}
		wait := 100 * time.Millisecond
		if st == "RUNNING" {
			wait = min(wait, time.Until(d.settleAt(h)))
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func (d *DemoAgents) State(_ context.Context, h string) (string, error) {
	d.settleAt(h)
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stateLocked(h), nil
}

func (d *DemoAgents) stateLocked(h string) string {
	switch {
	case d.stopped[h]:
		return "STOPPED"
	case d.paused[h]:
		return "PAUSED"
	case d.since[h].IsZero():
		return "IDLE"
	case time.Now().Before(d.since[h].Add(d.Settle)):
		return "RUNNING"
	}
	if d.completed == nil {
		d.completed = map[string]bool{}
	}
	d.completed[h] = true
	return "IDLE"
}

func (d *DemoAgents) Send(_ context.Context, h, text string) (MessageReceipt, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped[h] {
		return MessageReceipt{}, fmt.Errorf("agent %s is stopped", h)
	}
	if d.sent == nil {
		d.sent = map[string][]string{}
		d.queued = map[string][]string{}
		d.sequence = map[string]int{}
	}
	d.sequence[h]++
	receipt := MessageReceipt{Ref: fmt.Sprintf("#%d", d.sequence[h])}
	if d.paused[h] {
		d.queued[h] = append(d.queued[h], text)
		receipt.Delivery = "QUEUED"
	} else {
		if d.stateLocked(h) == "RUNNING" {
			receipt.Delivery = "STEERED"
		} else {
			receipt.Delivery = "STARTED"
			if d.since == nil {
				d.since = map[string]time.Time{}
			}
			d.since[h] = time.Now()
		}
		d.sent[h] = append(d.sent[h], text)
	}
	return receipt, nil
}

// Resume drains queued input once and runs the paused agent for Settle again.
func (d *DemoAgents) Resume(_ context.Context, h string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped[h] {
		return fmt.Errorf("agent %s is stopped", h)
	}
	if d.paused[h] {
		delete(d.paused, h)
		if len(d.queued[h]) > 0 {
			d.sent[h] = append(d.sent[h], d.queued[h]...)
			delete(d.queued, h)
		}
		d.since[h] = time.Now()
	}
	return nil
}

func (d *DemoAgents) Pause(_ context.Context, h string) error {
	d.settleAt(h)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped[h] {
		return fmt.Errorf("agent %s is stopped", h)
	}
	if d.paused == nil {
		d.paused = map[string]bool{}
	}
	d.stateLocked(h)
	delete(d.queued, h) // pause(interrupt: true) discards unconsumed mail
	d.paused[h] = true
	return nil
}

func (d *DemoAgents) Stop(_ context.Context, h string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped == nil {
		d.stopped = map[string]bool{}
	}
	d.stateLocked(h)
	d.stopped[h] = true
	return nil
}

// Conversation makes up a plausible one: the task, a tool call and a reply
// once the agent has settled, and whatever you sent it. A builder's hands
// fab its plan (planPullRequests); a reporter's submits the report.
func (d *DemoAgents) Conversation(ctx context.Context, h string) (Conversation, error) {
	d.settleAt(h)
	d.mu.Lock()
	d.stateLocked(h)
	completed := d.completed[h]
	sent := append([]string(nil), d.sent[h]...)
	d.mu.Unlock()
	text := func(role, s string, usage *TokenUsage) AgentMessage {
		return AgentMessage{Role: role, Text: s, Blocks: []MessageBlock{{Kind: "TEXT", Text: s}}, TokenUsage: usage}
	}
	conv := Conversation{Messages: []AgentMessage{
		text("SYSTEM", "You are a fab agent ("+h+"). Work on the branch you are given; push it when you're done.", nil),
		text("USER", "Your task, from the factory: the workstream's brief.", nil),
	}}
	if completed {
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
