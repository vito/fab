package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"strings"
	"sync"
	"time"
)

// DemoFactory is a stand-in for the factory module, for `fab serve --demo`,
// UI work and tests: it walks a workstream through the factory's shapes
// (intake → build → gate → deliver → done, questions, reports per round,
// history notes, sends, steers that respawn the builder) with fake agents
// and no engine. It is not the rules; factory/ is.
type DemoFactory struct {
	// NoToken makes delivery fail, as it does without a GitHub token: the
	// workstream fails with a "failed" question, as the live run did.
	// Without it, the first gate round asks "gate-incomplete" and delivery
	// opens a PR.
	NoToken bool
	// MergeAfter is how long after a pull request opens the demo's owner
	// merges it: the first tick in deliver after that sees it merged.
	MergeAfter time.Duration
}

// NoSessions is Sessions without an engine, for the demo: releasing does
// nothing, and nothing asks for a session.
type NoSessions struct{}

func (NoSessions) Session(context.Context, string) (*Client, error) {
	return nil, errors.New("no engine sessions in demo mode")
}

func (NoSessions) Release(string) {}

// demoMachine is factory.machine's table (contract v0's 14 transitions).
var demoMachine = Machine{
	Phases: Phases,
	Next: map[string][]string{
		"intake":  {"build", "failed"},
		"build":   {"gate", "failed"},
		"gate":    {"build", "deliver", "failed"},
		"deliver": {"done", "build", "failed"},
		"done":    {"build"},
		"failed":  {"build", "gate", "deliver"},
	},
}

func (DemoFactory) Machine(context.Context, string) (Machine, error) { return demoMachine, nil }

type demoState struct {
	Schema     int `json:"schema"`
	Workstream struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Brief string `json:"brief"`
		Repo  string `json:"repo"`
		Base  string `json:"base"`
		Phase string `json:"phase"`
	} `json:"workstream"`
	Agents    []StateAgent     `json:"agents"`
	PRs       []map[string]any `json:"prs"`
	Questions []QuestionSpec   `json:"questions"`
	Round     struct {
		Build     int `json:"build"`
		Gate      int `json:"gate"`
		Kickbacks int `json:"kickbacks"`
	} `json:"round"`
	Asked   int    `json:"asked"`
	Failure *struct {
		Phase string `json:"phase"`
		Error string `json:"error"`
	} `json:"failure,omitempty"`
	Waiting string `json:"waiting,omitempty"` // the agent in force, demo-only
}

func (f DemoFactory) Step(_ context.Context, ws string, state State, event json.RawMessage) (json.RawMessage, error) {
	var s demoState
	if err := json.Unmarshal(state, &s); err != nil {
		return nil, err
	}
	var ev struct {
		Kind, Handle, State, Question, Answer, Text string
	}
	if err := json.Unmarshal(event, &ev); err != nil {
		return nil, err
	}
	res := StepResult{Transitions: []Transition{}, Waits: []Wait{}, Questions: []QuestionSpec{}, Reports: []ReportSpec{}}
	move := func(to, why string) {
		res.Transitions = append(res.Transitions, Transition{From: s.Workstream.Phase, To: to, Reason: why})
		s.Workstream.Phase = to
		s.Questions = nil // a transition closes every open question
	}
	spawn := func(role, unit string) {
		h := fmt.Sprintf("DEMO-%s-%s-%d", ws, role, len(s.Agents)+1)
		s.Agents = append(s.Agents, StateAgent{Handle: h, Role: role, Unit: unit})
		s.Waiting = h
	}
	ask := func(kind, text string, options ...string) {
		s.Asked++
		q := QuestionSpec{ID: fmt.Sprintf("Q-%d", s.Asked), Kind: kind, Text: text, Options: options, Recommended: options[0]}
		s.Questions = append(s.Questions, q)
		res.Questions = append(res.Questions, q)
	}
	picked := func(i int, opts ...string) bool {
		a := strings.ToLower(strings.TrimSpace(ev.Answer))
		return a == strings.ToLower(opts[i]) || a == strings.ToLower(string(rune('a'+i)))
	}
	report := func(name, title, body string) {
		res.Reports = append(res.Reports, ReportSpec{Name: name, HTML: fmt.Sprintf(
			"<!doctype html><meta charset=utf-8><title>%s</title><h1>%s</h1><p>%s</p>",
			html.EscapeString(title), html.EscapeString(title), html.EscapeString(body))})
	}
	note := func(text string) {
		n, _ := json.Marshal(text)
		res.Notes = append(res.Notes, n)
	}
	roleOf := func(h string) string {
		for _, a := range s.Agents {
			if a.Handle == h {
				return a.Role
			}
		}
		return ""
	}

	branch := "fab/" + ws + "/1-change"
	spawnBuilder := func(task string) {
		spawn("builder", "U1")
		res.Sends = append(res.Sends, SendSpec{Agent: s.Waiting, Message: task})
		note(fmt.Sprintf("builder %s spawned on %s (round %d)", s.Waiting, branch, s.Round.Build))
	}
	fail := func(phase, why string) {
		s.Failure = &struct {
			Phase string `json:"phase"`
			Error string `json:"error"`
		}{phase, why}
		move("failed", why)
		ask("failed", fmt.Sprintf("%s failed: %s. Retry, or abandon the workstream?", phase, why), "Retry", "Abandon")
	}
	questionKind := func(id string) string {
		for _, q := range s.Questions {
			if q.ID == id {
				return q.Kind
			}
		}
		return ""
	}
	gateOpts := []string{"Rerun the gate", "Deliver anyway"}
	if ev.Kind == "tick" && s.Workstream.Phase == "intake" && len(s.Questions) == 0 {
		ev.Kind = "created" // a tick in intake retries the spawn
	}
	switch ev.Kind {
	case "created":
		move("build", "trivial lane: the brief names one unit")
		s.Round.Build = 1
		spawnBuilder(s.Workstream.Brief)
		report("01-brief.html", s.Workstream.Title, s.Workstream.Brief)
	case "agent-settled":
		if ev.Handle == s.Waiting {
			s.Waiting = ""
		}
		switch roleOf(ev.Handle) {
		case "builder":
			if ev.State != "IDLE" {
				fail("build", "the builder is "+ev.State)
				break
			}
			report(fmt.Sprintf("build-r%d.html", s.Round.Build), fmt.Sprintf("Build round %d", s.Round.Build), "Pushed to "+branch+".")
			if len(s.PRs) == 0 {
				s.PRs = []map[string]any{{"repo": s.Workstream.Repo, "branch": branch, "base": s.Workstream.Base}}
			}
			move("gate", fmt.Sprintf("build round %d pushed", s.Round.Build))
			res.Again = true // the gate runs in its own tick
		case "gate":
			incomplete := !f.NoToken && s.Round.Gate == 1
			verdict := "PASS · 0 important"
			if incomplete {
				verdict = "no verdict: a finder timed out"
			}
			report(fmt.Sprintf("gate-r%d.html", s.Round.Gate), fmt.Sprintf("Gate round %d", s.Round.Gate), verdict)
			if incomplete {
				ask("gate-incomplete", "The gate reached no verdict. Rerun it, or deliver anyway?", gateOpts...)
				break
			}
			move("deliver", fmt.Sprintf("gate round %d PASS", s.Round.Gate))
			res.Again = true // the PR opens in its own tick
		}
	case "tick":
		if len(s.Questions) > 0 {
			break // nothing to do while a question is open
		}
		switch s.Workstream.Phase {
		case "gate":
			if s.Waiting == "" {
				s.Round.Gate++
				spawn("gate", "")
				note(fmt.Sprintf("gate round %d: 2 finders on %s", s.Round.Gate, branch))
			}
		case "deliver":
			if f.NoToken {
				fail("deliver", "gh: no GitHub token (dagger settings --global factory githubToken 'cmd://gh auth token')")
				break
			}
			if !strings.Contains(s.Workstream.Repo, "/") {
				fail("deliver", fmt.Sprintf("gh: %q is not a repository (want owner/name)", s.Workstream.Repo))
				break
			}
			// As factory/ does: open the draft and wait for the owner to
			// merge it (here, MergeAfter after it opened).
			pr := s.PRs[len(s.PRs)-1]
			if pr["state"] == "MERGED" {
				// New work after a merge: a new pull request beside it.
				pr = map[string]any{"repo": pr["repo"], "branch": pr["branch"], "base": pr["base"]}
				s.PRs = append(s.PRs, pr)
			}
			n := 1000 + 10*len(ws) + len(s.PRs)
			if num, ok := pr["number"].(float64); ok {
				n = int(num) // decoded from the stored state
			}
			label := fmt.Sprintf("#%d", n)
			if pr["number"] == nil {
				pr["number"] = n
				pr["url"] = fmt.Sprintf("https://github.com/%s/pull/%d", s.Workstream.Repo, n)
				pr["state"], pr["draft"] = "OPEN", true
				pr["openedAt"] = time.Now().UTC().Format(time.RFC3339Nano)
				report("deliver.html", "Delivered: "+s.Workstream.Title, "Draft pull request "+label+" is open.")
				note("draft pull request " + label + " is open: waiting on you to mark it ready and merge")
				break
			}
			opened, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(pr["openedAt"]))
			if pr["state"] == "OPEN" && time.Since(opened) >= f.MergeAfter {
				pr["state"], pr["draft"] = "MERGED", false
				move("done", "pull request "+label+" merged")
				report("deliver.html", "Done: "+s.Workstream.Title, "Pull request "+label+" merged.")
			}
		}
	case "answered":
		switch questionKind(ev.Question) {
		case "gate-incomplete":
			if picked(1, gateOpts...) {
				move("deliver", "you: deliver anyway")
				res.Again = true
				break
			}
			s.Questions = nil
			s.Round.Gate++
			spawn("gate", "")
		case "failed":
			if picked(1, "Retry", "Abandon") {
				s.Questions = nil
				note("you abandoned it")
				break
			}
			if s.Failure != nil {
				move(s.Failure.Phase, "you: retry")
				s.Failure = nil
				res.Again = true
			}
		}
	case "steer":
		note("steer: " + ev.Text)
		if s.Workstream.Phase == "build" && s.Waiting != "" {
			res.Sends = append(res.Sends, SendSpec{Agent: s.Waiting, Message: ev.Text})
			break
		}
		// Anywhere else, the steer reopens build with a fresh builder on the
		// branch head (the last one may be gone with its session).
		if p := s.Workstream.Phase; p == "deliver" || p == "done" {
			s.Round.Kickbacks = 0
		}
		s.Round.Build++
		s.Failure = nil
		if s.Workstream.Phase != "build" {
			move("build", "steered: "+ev.Text)
		}
		spawnBuilder(ev.Text)
	}
	// Waits are the whole set: an event that changes nothing keeps them.
	res.Waits = []Wait{}
	if s.Waiting != "" {
		res.Waits = append(res.Waits, Wait{Agent: s.Waiting})
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	res.State = raw
	return json.Marshal(res)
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
// once the agent has settled, and whatever you sent it.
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
		conv.Messages = append(conv.Messages,
			AgentMessage{Role: "ASSISTANT", Blocks: []MessageBlock{
				{Kind: "TOOL_CALL", ToolName: "push", Arguments: json.RawMessage(`{"branch":"fab/demo/1-change"}`)},
			}, TokenUsage: &TokenUsage{InputTokens: 2100, OutputTokens: 80, TotalTokens: 2180}},
			AgentMessage{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", Text: "Pushed refs/heads/fab/demo/1-change."}}},
			text("ASSISTANT", "Done: one commit pushed to fab/demo/1-change; checks pass.", usage))
		conv.LastReply = "Done: one commit pushed to fab/demo/1-change; checks pass."
		conv.TokenUsage = &TokenUsage{InputTokens: 6310, OutputTokens: 692, CachedTokenReads: 18000, TotalTokens: 25002}
	}
	for _, s := range sent {
		conv.Messages = append(conv.Messages, text("USER", s, nil))
	}
	return conv, nil
}
