package fab

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ProbeStep is one observation of the cross-session probe.
type ProbeStep struct {
	Session string `json:"session"` // "A" (owner) or "B" (other)
	Query   string `json:"query"`
	Result  string `json:"result"`
	OK      bool   `json:"ok"`
}

// ProbeReport is what Probe saw.
type ProbeReport struct {
	Handle string      `json:"handle"`
	Steps  []ProbeStep `json:"steps"`
}

func (r ProbeReport) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "agent %s spawned in session A\n", r.Handle)
	for _, s := range r.Steps {
		mark := "✔"
		if !s.OK {
			mark = "✘"
		}
		fmt.Fprintf(&b, "%s [%s] %s\n    → %s\n", mark, s.Session, s.Query, s.Result)
	}
	return b.String()
}

// Probe validates fab's core assumption: an agent spawned in session a can be
// looked up, paused, messaged and waited on from session b, by handle alone,
// and an unknown handle is an error. It makes no model calls: the messaged
// agent is paused first, and the waited-on agent is idle and never prompted.
// Pass the same client twice for a same-session baseline.
func Probe(ctx context.Context, a, b *Client) (ProbeReport, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var rep ProbeReport
	var failed []string
	step := func(sess string, c *Client, query string, vars map[string]any, check func(map[string]any) (string, bool)) map[string]any {
		var data map[string]any
		err := c.Query(ctx, query, vars, &data)
		s := ProbeStep{Session: sess, Query: oneLine(query)}
		s.Result, s.OK = check(withErr(data, err))
		rep.Steps = append(rep.Steps, s)
		if !s.OK {
			failed = append(failed, s.Query)
		}
		return data
	}

	h, err := spawnIdle(ctx, a)
	if err != nil {
		return rep, fmt.Errorf("spawn in session A: %w", err)
	}
	rep.Handle = h
	vars := map[string]any{"h": h}
	expect := func(path, want string) func(map[string]any) (string, bool) {
		return func(d map[string]any) (string, bool) {
			if e, ok := d["error"].(string); ok {
				return "error: " + e, false
			}
			got := dig(d, path)
			if want == "" { // anything but nothing, e.g. an ID
				return truncate(got, 48), got != ""
			}
			return got, got == want
		}
	}

	// In GraphQL, the Agent verbs (pause, send, wait, stop) return IDs, not
	// objects: state is read back with a second lookup.
	const state = `query($h: String!) { agent(handle: $h) { state } }`
	step("B", b, `query($h: String!) { agent(handle: $h) { handle name state } }`, vars, expect("agent.state", "IDLE"))
	// Pause and stop as the owner's buttons send them (EngineAgents).
	step("B", b, pauseQuery, vars, expect("agent.pause", ""))
	step("B", b, state, vars, expect("agent.state", "PAUSED"))
	msg := step("B", b, `query($h: String!) { agent(handle: $h) { send(message: "ping from session B") } }`, vars, expect("agent.send", ""))
	if id := dig(msg, "agent.send"); id != "" {
		step("B", b, messageQuery, map[string]any{"id": id}, expect("node.delivery", "QUEUED"))
	}
	step("A", a, state, vars, expect("agent.state", "PAUSED"))

	// Agent.messages across sessions (#15479 at 7dfa118): the never-started
	// agent's seed, its system prompt. An older engine says "not yet".
	conv, err := ReadConversation(ctx, b, h)
	s := ProbeStep{Session: "B", Query: "agent(handle:) { messages { role content { kind text … } } lastReply tokenUsage { … } }"}
	switch {
	case errors.Is(err, ErrNoMessages):
		s.Result, s.OK = "not yet: this engine has no Agent.messages", true
	case err != nil:
		s.Result = "error: " + err.Error()
	default:
		var roles []string
		seen := false
		for _, m := range conv.Messages {
			roles = append(roles, m.Role)
			seen = seen || strings.Contains(m.Text, "fab probe: never prompted")
		}
		s.Result = fmt.Sprintf("%d messages %v, system prompt seen: %v", len(conv.Messages), roles, seen)
		s.OK = seen
	}
	rep.Steps = append(rep.Steps, s)
	if !s.OK {
		failed = append(failed, s.Query)
	}

	// wait across sessions, on a second agent that is idle (settled), so it
	// returns at once.
	idle, err := spawnIdle(ctx, a)
	if err != nil {
		return rep, fmt.Errorf("spawn second agent in session A: %w", err)
	}
	// Exercise resume on the empty mailbox only, so no model runs.
	idleVars := map[string]any{"h": idle}
	step("B", b, pauseQuery, idleVars, expect("agent.pause", ""))
	resumed := step("B", b, resumeQuery, idleVars, expect("agent.resume", ""))
	observed := step("B", b, state, idleVars, expect("agent.state", "IDLE"))
	if dig(resumed, "agent.resume") != "" && dig(observed, "agent.state") == "IDLE" {
		step("B", b, `query($h: String!) { agent(handle: $h) { wait } }`, idleVars, expect("agent.wait", ""))
	}

	step("B", b, stopQuery, vars, expect("agent.stop", ""))
	// Observed, not asserted: whether a stopped agent is still addressable.
	step("A", a, state, vars, func(d map[string]any) (string, bool) {
		if e, ok := d["error"].(string); ok {
			return "after stop, lookup fails: " + e, true
		}
		return "after stop: " + dig(d, "agent.state"), true
	})
	a.Query(ctx, `query($h: String!) { agent(handle: $h) { stop } }`, map[string]any{"h": idle}, nil)

	step("B", b, `{ agent(handle: "fab-probe-bogus-0000") { state } }`, nil, func(d map[string]any) (string, bool) {
		if e, ok := d["error"].(string); ok {
			return "error (as it should): " + e, true
		}
		return "no error: " + dig(d, "agent.state"), false
	})

	if len(failed) > 0 {
		return rep, errors.New("probe failed: " + strings.Join(failed, "; "))
	}
	return rep, nil
}

// SpawnIdle spawns an agent in c's session that is never prompted, so it
// costs nothing, and returns its handle.
func SpawnIdle(ctx context.Context, c *Client) (string, error) { return spawnIdle(ctx, c) }

// spawnIdle spawns an agent that is never prompted, so it costs nothing, and
// returns its handle. In GraphQL, LLM.spawn returns the agent's ID, which
// node(id:) loads.
func spawnIdle(ctx context.Context, c *Client) (string, error) {
	var spawned struct {
		LLM struct{ WithSystemPrompt struct{ Spawn string } }
	}
	if err := c.Query(ctx, `{ llm { withSystemPrompt(prompt: "fab probe: never prompted") { spawn(name: "fab-probe") } } }`, nil, &spawned); err != nil {
		return "", err
	}
	var agent struct{ Node struct{ Handle string } }
	if err := c.Query(ctx, `query($id: ID!) { node(id: $id) { ... on Agent { handle } } }`,
		map[string]any{"id": spawned.LLM.WithSystemPrompt.Spawn}, &agent); err != nil {
		return "", err
	}
	if agent.Node.Handle == "" {
		return "", errors.New("spawned agent has no handle")
	}
	return agent.Node.Handle, nil
}

func withErr(d map[string]any, err error) map[string]any {
	if err == nil {
		if d == nil {
			d = map[string]any{}
		}
		return d
	}
	return map[string]any{"error": err.Error()}
}

// dig follows a dotted path through decoded JSON objects.
func dig(d map[string]any, path string) string {
	var cur any = d
	for _, k := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = m[k]
	}
	if cur == nil {
		return ""
	}
	if s, ok := cur.(string); ok {
		return s
	}
	return fmt.Sprint(cur)
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
