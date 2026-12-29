package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

// demoAsks are the prompts a message to the demo chief asks it for, by
// type: "Demo: ask approval choice".
func demoAsks(text string) []Prompt {
	kinds, ok := strings.CutPrefix(text, "Demo: ask ")
	if !ok {
		return nil
	}
	const tag = "https://github.com/sample/atlas @ refs/tags/v2.4.0"
	var asks []Prompt
	for _, kind := range strings.Fields(kinds) {
		switch kind {
		case "approval":
			asks = append(asks, Prompt{Type: "approval", Kind: "git-push", PersistentKey: "demo:chief", Approval: &PromptApproval{
				Question: "Push to " + tag + "?", Subject: tag, Decisions: []string{"deny", "once", "session", "forever"}}})
		case "danger":
			asks = append(asks, Prompt{Type: "approval", Kind: "git-force-push", Approval: &PromptApproval{
				Question: "Force-push to " + tag + "?", Subject: tag, Danger: true, Decisions: []string{"deny", "once"}}})
		case "boolean":
			asks = append(asks, Prompt{Type: "boolean", Kind: "prompt", Message: "Include archived orders in this export?", Boolean: &PromptBoolean{}})
		case "string":
			asks = append(asks, Prompt{Type: "string", Kind: "prompt", Title: "Release name", Message: "What should customers see?", String: &PromptString{Default: "Atlas 2.4"}})
		case "text":
			asks = append(asks, Prompt{Type: "string", Kind: "prompt", Title: "Release notes", Message: "What changed for customers?", String: &PromptString{Multiline: true}})
		case "secret":
			asks = append(asks, Prompt{Type: "secret", Kind: "secret", Title: "Registry token", Message: "Paste a token that can read the sample registry.", Secret: &PromptSecret{}})
		case "choice":
			c := &PromptChoice{Default: "1", Recommended: "2", AllowOther: true, AllowNotes: true}
			for i := range 9 {
				c.Choices = append(c.Choices, PromptChoiceOption{ID: fmt.Sprint(i + 1), Label: fmt.Sprintf("Export plan %d", i+1),
					Description: "Split the orders by month, then join the totals once every part has finished uploading."})
			}
			asks = append(asks, Prompt{Type: "choice", Kind: "prompt", Title: "Which export plan?", Message: "The full export no longer fits in one file.", Choice: c})
		}
	}
	return asks
}

// demoWatch registers the watch a message to the demo chief asks for:
// "Demo: watch atlas/export Check whether review can start".
func demoWatch(ctx context.Context, r *Runner, x turn) []AgentMessage {
	rest, ok := strings.CutPrefix(x.Input, "Demo: watch ")
	if !ok || r == nil || x.Event != nil {
		return nil
	}
	ws, reason, _ := strings.Cut(rest, " ")
	got, err := r.addWatch(ctx, x.ID, watchRequest{Turn: x.Number, Workstream: ws, Reason: reason})
	receipt := "Already ended, so there is nothing to watch.\n" + got.Outcome
	if got.Watch != nil {
		receipt = strings.TrimSpace(fmt.Sprintf("watching %s (watch %d) until it ends.\n%s", got.Watch.WS, got.Watch.ID, got.Now))
	}
	return demoCall("watch", map[string]any{"workstream": ws, "reason": reason}, receipt, err)
}

// demoWoken is the demo chief's turn on a Fab event. It reports; under Keep
// going it also settles what it was asked, or finds blocked when that is
// switched on, with whatever is recommended.
func demoWoken(ctx context.Context, r *Runner, x turn) (calls []AgentMessage, reply string) {
	var said []string
	items := slices.Clone(x.Event.Items)
	if slices.ContainsFunc(items, func(i wakeItem) bool { return i.Kind == "on" }) {
		watches, _ := activeWatches(ctx, r.Store.db, `conversation=?`, x.ID)
		for _, w := range watches {
			stops, _ := r.Store.stops(ctx, r.Store.db, w.WS)
			for _, s := range stops {
				if s.Kind != "watch" && !slices.ContainsFunc(items, func(i wakeItem) bool { return i.Kind == s.Kind && i.Instance == s.Instance }) {
					items = append(items, s)
				}
			}
		}
	}
	for _, item := range items {
		const why = "It is what was recommended, and the export needs it to go on"
		act := withActor(ctx, chiefActor{x.ID, x.Number, why})
		answer := item.Recommended
		if answer == "" && len(item.Options) > 0 {
			answer = item.Options[0]
		}
		if !x.Event.KeepGoing && (item.Kind == "question" || item.Kind == "note") {
			said = append(said, fmt.Sprintf("/%s can’t go on by itself. I’d choose “%s”.", item.WS, answer))
			continue
		}
		var err error
		switch item.Kind {
		case "watch":
			said = append(said, fmt.Sprintf("I’m back for /%s: “%s”\n\n%s %s", item.WS, item.Reason, item.Outcome.headline(), item.Outcome.Review))
			continue
		case "question":
			_, err = r.Answer(act, item.ID, answer)
			calls = append(calls, demoCall("answerQuestion", map[string]any{"id": item.ID, "answer": answer, "ownDecision": why}, "answered "+item.ID, err)...)
		case "note":
			_, _, err = r.AnswerNote(act, item.ID, answer)
			calls = append(calls, demoCall("answerNote", map[string]any{"id": item.ID, "answer": answer, "ownDecision": why}, "answered "+item.ID, err)...)
		default:
			continue
		}
		if err != nil {
			said = append(said, fmt.Sprintf("I couldn’t settle /%s: %v.", item.WS, err))
		} else {
			said = append(said, fmt.Sprintf("/%s was waiting on an answer. I chose “%s” so it can go on.", item.WS, answer))
		}
	}
	if len(said) == 0 {
		said = []string{"Keep going is on. Nothing I’m watching is blocked."}
	}
	if !x.Event.KeepGoing {
		said = append(said, "I recommend looking at it before the next step. I haven’t started anything.")
	}
	return calls, strings.Join(said, "\n\n")
}

func demoCall(tool string, args map[string]any, receipt string, err error) []AgentMessage {
	raw, _ := json.Marshal(args)
	id := fmt.Sprintf("%s-%x", tool, raw)
	result := MessageBlock{Kind: "TOOL_RESULT", CallID: id, Text: receipt}
	if err != nil {
		result.Text, result.Errored = err.Error(), true
	}
	return []AgentMessage{
		{Role: "ASSISTANT", Blocks: []MessageBlock{{Kind: "TOOL_CALL", CallID: id, ToolName: tool, Arguments: raw}}},
		{Role: "USER", Blocks: []MessageBlock{result}},
	}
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
		// Give the question its TASK before starting even an instant builder.
		func() error {
			return note(NoteInput{ID: "fab/intake/triage-box", Kind: "TASK", By: "USER", Text: "Triage box"})
		},
		func() error {
			return note(NoteInput{ID: "fab/intake/triage-box/shape", Kind: "QUESTION", Blocking: &yes,
				Text:    "One box that drafts a brief, or a box per field (title, repo, brief)?",
				Options: []string{"One box", "A box per field"}, Recommended: "One box",
				Agent: "DEMO-fab/intake/triage-box-builder-1"})
		},
		func() error {
			return ws(Workstream{ID: "fab/intake/triage-box", Title: "Triage box", Repo: "vito/fab", Base: "main",
				Brief: "A box on the home page where a sentence becomes a draft workstream. Deliver a stack: core first, then UI.",
				Models: modelSettings{Build: modelChoice{Model: "claude-opus-4-6"}, Gate: modelChoice{Model: "gpt-5"}}})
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
		func() error {
			return note(NoteInput{ID: "fab/ui/no-polling", Kind: "DECISION", By: "USER", Text: "The UI never polls: every change arrives over SSE."})
		},
		func() error {
			return note(NoteInput{ID: "fab/notes/plain-text", Kind: "DECISION", By: "USER", Labels: []string{"repo:vito/fab"},
				Text: "Briefs stay plain text: no Markdown rendering in agents' context."})
		},
		func() error {
			// Legacy DONE is still knowledge, with its original evidence.
			return note(NoteInput{ID: "fab/ui/theme-default", Kind: "DECISION", By: "USER", Status: "DONE", Evidence: []string{"check:themes"},
				Labels: []string{"repo:vito/fab"}, Text: "Follow the system, with a toggle"})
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
	Clock  *DemoClock // its own if nil

	mu      sync.Mutex
	sent    map[string][]SendSpec // consumed, visible in Conversation
	queued  map[string][]SendSpec // waiting for Resume
	paused  map[string]bool
	stopped map[string]bool
}

// clock is called with d.mu held, as is left.
func (d *DemoAgents) clock() *DemoClock {
	if d.Clock == nil {
		d.Clock = &DemoClock{}
	}
	return d.Clock
}

// left is how long h still runs, from its first mention.
func (d *DemoAgents) left(h string) time.Duration {
	if _, known := d.clock().left(h); !known {
		d.clock().start(h, d.Settle)
	}
	left, _ := d.clock().left(h)
	return left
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
			d.mu.Lock()
			wait = min(wait, max(d.left(h), time.Millisecond))
			d.mu.Unlock()
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func (d *DemoAgents) State(_ context.Context, h string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case d.stopped[h]:
		return "STOPPED", nil
	case d.paused[h]:
		return "PAUSED", nil
	case d.left(h) > 0:
		return "RUNNING", nil
	}
	return "IDLE", nil
}

func (d *DemoAgents) Send(_ context.Context, h, text string) (MessageReceipt, error) {
	return d.send(SendSpec{Agent: h, Message: text})
}

func (d *DemoAgents) send(m SendSpec) (MessageReceipt, error) {
	h := m.Agent
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped[h] {
		return MessageReceipt{}, fmt.Errorf("agent %s is stopped", h)
	}
	if d.sent == nil {
		d.sent = map[string][]SendSpec{}
		d.queued = map[string][]SendSpec{}
	}
	receipt := MessageReceipt{Ref: fmt.Sprintf("#%d", len(d.sent[h])+len(d.queued[h])+1)}
	if d.paused[h] {
		d.queued[h] = append(d.queued[h], m)
		receipt.Delivery = "QUEUED"
	} else {
		if left, _ := d.clock().left(h); left > 0 {
			receipt.Delivery = "STEERED"
		} else {
			receipt.Delivery = "STARTED"
			d.clock().start(h, d.Settle)
		}
		d.sent[h] = append(d.sent[h], m)
	}
	return receipt, nil
}

// SendPassive reaches an agent mid-turn, as at its next model step. To any
// other it expires.
func (d *DemoAgents) SendPassive(ctx context.Context, h, text string) (string, error) {
	if st, _ := d.State(ctx, h); st != "RUNNING" {
		return "expired", nil
	}
	receipt, err := d.Send(ctx, h, text)
	return receipt.Ref, err
}

func (d *DemoAgents) Delivery(_ context.Context, _, ref string) (string, error) {
	if ref == "expired" {
		return "EXPIRED", nil
	}
	return "STEERED", nil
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
		d.clock().start(h, d.Settle)
	}
	return nil
}

func (d *DemoAgents) Pause(_ context.Context, h string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.left(h) // starts it
	if d.stopped[h] {
		return fmt.Errorf("agent %s is stopped", h)
	}
	if d.paused == nil {
		d.paused = map[string]bool{}
	}
	d.paused[h] = true
	return nil
}

func (d *DemoAgents) Stop(_ context.Context, h string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped == nil {
		d.stopped = map[string]bool{}
	}
	d.stopped[h] = true
	return nil
}

// Conversation makes up a plausible one: the task, a tool call and a reply
// once the agent has settled, and whatever you sent it. A builder's hands
// fab its delivery op (openPullRequest); a reporter's submits the report.
func (d *DemoAgents) Conversation(ctx context.Context, h string) (Conversation, error) {
	state, _ := d.State(ctx, h)
	d.mu.Lock()
	sent := append([]SendSpec(nil), d.sent[h]...)
	d.mu.Unlock()
	text := func(role, s string, usage *TokenUsage) AgentMessage {
		return AgentMessage{Role: role, Text: s, Blocks: []MessageBlock{{Kind: "TEXT", Text: s}}, TokenUsage: usage}
	}
	conv := Conversation{Messages: []AgentMessage{
		text("SYSTEM", "You are a fab agent ("+h+"). Work on the branch you are given; push it when you're done.", nil),
		text("USER", "Your task, from the factory: the workstream's brief.", nil),
	}}
	if state == "IDLE" {
		usage := &TokenUsage{InputTokens: 4210, OutputTokens: 612, CachedTokenReads: 18000, TotalTokens: 22822}
		call, result, reply := MessageBlock{Kind: "TOOL_CALL", ToolName: "push", Arguments: json.RawMessage(`{"branch":"fab/demo/1-change"}`)},
			"Pushed refs/heads/fab/demo/1-change.", "Done: one commit pushed to fab/demo/1-change; checks pass."
		switch {
		case strings.Contains(h, "-builder-"):
			call = MessageBlock{Kind: "TOOL_CALL", ToolName: "openPullRequest", Arguments: json.RawMessage(`{"branch":"fab/demo/1-change","base":"main","title":"demo: the change","body":"What changed, and how it was verified."}`)}
			result = `planned draft pull request on fab/demo/1-change -> main: "demo: the change".`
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
		m := text("USER", s.Message, nil)
		m.Images = s.Images
		conv.Messages = append(conv.Messages, m)
	}
	return conv, nil
}
