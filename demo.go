package fab

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"sync"
	"time"
)

// DemoFactory is a stand-in for the factory module, for `fab serve --demo`,
// UI work and tests: it walks a workstream intake → build → gate → deliver →
// done with fake agents and one question, without an engine. It is not the
// rules; factory/ is.
type DemoFactory struct{}

var demoMachine = Machine{
	Phases: Phases,
	Next: map[string][]string{
		"intake":  {"build", "failed"},
		"build":   {"gate", "failed"},
		"gate":    {"build", "deliver", "failed"},
		"deliver": {"done", "failed"},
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
		Build int `json:"build"`
		Gate  int `json:"gate"`
	} `json:"round"`
}

func (DemoFactory) Step(_ context.Context, ws string, state State, event json.RawMessage) (json.RawMessage, error) {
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
	}
	spawn := func(role, unit string) {
		h := fmt.Sprintf("DEMO-%s-%s-%d", ws, role, len(s.Agents)+1)
		s.Agents = append(s.Agents, StateAgent{Handle: h, Role: role, Unit: unit})
		res.Waits = append(res.Waits, Wait{Agent: h})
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

	switch ev.Kind {
	case "created":
		move("build", "trivial lane: the brief names one unit")
		s.Round.Build = 1
		spawn("builder", "U1")
		report("01-brief.html", s.Workstream.Title, s.Workstream.Brief)
	case "agent-settled":
		switch roleOf(ev.Handle) {
		case "builder":
			if ev.State != "IDLE" {
				move("failed", "builder "+ev.State)
				break
			}
			move("gate", "U1 landed; gating the PR")
			s.Round.Gate++
			s.PRs = []map[string]any{{"repo": s.Workstream.Repo, "branch": "fab/" + ws + "/1"}}
			spawn("gate", "")
		case "gate":
			move("deliver", "gate PASS")
			q := QuestionSpec{ID: "ready", Text: "Mark the PR ready for review?",
				Options: []string{"Mark ready", "Keep as draft"}, Recommended: "Mark ready"}
			s.Questions = append(s.Questions, q)
			res.Questions = append(res.Questions, q)
			report(fmt.Sprintf("02-gate-r%d.html", s.Round.Gate), "Gate round "+fmt.Sprint(s.Round.Gate), "PASS: no findings.")
		}
	case "answered":
		if s.Workstream.Phase == "deliver" {
			move("done", "you answered: "+ev.Answer)
			report("03-final.html", "Done: "+s.Workstream.Title, "Answer: "+ev.Answer)
		}
	case "steer":
		note("steer noted: " + ev.Text)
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
	sent  map[string]int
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

func (d *DemoAgents) Send(_ context.Context, h, _ string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sent == nil {
		d.sent = map[string]int{}
	}
	d.sent[h]++
	return fmt.Sprintf("#%d", d.sent[h]), nil
}

func (d *DemoAgents) Messages(context.Context, string) ([]AgentMessage, error) {
	return nil, ErrNoMessages
}
