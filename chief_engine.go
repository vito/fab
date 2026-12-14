package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// '@' cannot occur in a workstream path. A new name per turn also keeps
// prompt queues apart as the previous holder winds down.
const chiefPrefix = "chief@"

func (x turn) session() string { return fmt.Sprintf("%s%s-%d", chiefPrefix, x.ID, x.Number) }

// EngineChief opens exactly one holder and one agent per new turn.
type EngineChief struct {
	Factory *EngineFactory
	Store   *Store
}

type engineTurn struct {
	client              *Client
	store               *Store
	name, handle, input string
	fresh               bool
	parked              string
	parkedOutput        []AgentMessage
}

func (e EngineChief) canStart() bool { return e.Factory.FabPort != 0 }

func (e EngineChief) open(ctx context.Context, t thread, attach bool) (chiefTurn, string, error) {
	x := t.latest()
	f := e.Factory
	c := &engineTurn{store: e.Store, name: x.session(), input: x.Input, handle: x.Handle, fresh: !attach}
	if attach {
		hs, ok := f.Sessions.(heldSessioner)
		if !ok {
			return nil, "", errSessionGone
		}
		client, _, held := hs.HeldSession(c.name)
		if !held {
			return nil, "", errSessionGone
		}
		c.client = client
		return c, x.Handle, nil
	}
	client, err := f.Sessions.Session(ctx, c.name)
	if err != nil {
		return nil, "", err
	}
	c.client = client
	// A service ID belongs to this session only. Don't cache by port: the
	// OS may reuse one from a previous turn.
	tunnel := &EngineFactory{FabHost: f.FabHost, FabPort: f.FabPort}
	api, err := tunnel.fab(ctx, client)
	if err != nil {
		return nil, "", err
	}
	history, err := json.Marshal(t.replay())
	if err != nil {
		return nil, "", err
	}
	var data struct{ Factory struct{ Chief string } }
	query := fmt.Sprintf(`query($fab:ID!, $history:String!, $model:String!) { factory: %s(fab:$fab) { chief(history:$history, model:$model) } }`, f.field())
	if err := client.Query(ctx, query, map[string]any{"fab": api, "history": string(history), "model": x.Model}, &data); err != nil {
		return nil, "", err
	}
	c.handle = data.Factory.Chief
	if c.handle == "" {
		return nil, "", errors.New("chief returned no handle")
	}
	return c, c.handle, nil
}

// A failed or interrupted input is history too, never a pending request.
// Close any calls with no observed result for providers requiring pairs.
// These markers are only for the model; they are not evidence in the DB.
func (t thread) replay() []AgentMessage {
	var history []AgentMessage
	for _, x := range t {
		history = append(history, textMessage("USER", x.Input))
		if x.active() {
			break
		}
		history = append(history, x.Output...)
		if x.State != "idle" {
			results := map[string]bool{}
			for _, m := range x.Output {
				for _, b := range m.Blocks {
					if b.Kind == "TOOL_RESULT" {
						results[b.CallID] = true
					}
				}
			}
			for _, m := range x.Output {
				for _, b := range m.Blocks {
					if b.Kind == "TOOL_CALL" && !results[b.CallID] {
						history = append(history, AgentMessage{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", CallID: b.CallID, Text: "Outcome unknown", Errored: true}}})
					}
				}
			}
			history = append(history, textMessage("ASSISTANT", "[Turn ended without confirmation. Actions may have taken effect. Do not retry without checking.]"))
		}
	}
	return history
}

// Errors may include prompts, tool arguments or credentials. Only store
// a fixed category and the stage, never engine prose.
func chiefFailure(stage, reason string) string {
	s := strings.ToLower(reason)
	switch {
	case strings.Contains(s, "cannot query field"), strings.Contains(s, "module"):
		return stage + ": check the configured module and its chief entry point."
	case strings.Contains(s, "unauthorized"), strings.Contains(s, "authentication"), strings.Contains(s, "api key"), strings.Contains(s, "401"):
		return stage + ": check provider authentication."
	case strings.Contains(s, "rate limit"), strings.Contains(s, "429"):
		return stage + ": provider rate limit reached."
	case strings.Contains(s, "context length"), strings.Contains(s, "context window"):
		return stage + ": model context exhausted."
	case strings.Contains(s, "model"), strings.Contains(s, "provider"):
		return stage + ": check the model and provider configuration."
	case strings.Contains(s, "session"), strings.Contains(s, "connect"), strings.Contains(s, "timeout"):
		return stage + ": check the engine session and connectivity."
	}
	return stage + "."
}

func (c *engineTurn) failure(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var d struct{ Agent struct{ Error string } }
	_ = c.client.Query(ctx, `query($h:String!){agent(handle:$h){ error }}`, map[string]any{"h": c.handle}, &d)
	return chiefFailure("Chief turn failed", d.Agent.Error)
}

func (c *engineTurn) state(ctx context.Context) (string, error) {
	var d struct{ Agent struct{ State string } }
	err := c.client.Query(ctx, `query($h:String!){ agent(handle:$h){ state } }`, map[string]any{"h": c.handle}, &d)
	return d.Agent.State, err
}

func (c *engineTurn) control(ctx context.Context, pause bool) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	query := resumeQuery
	if pause {
		// Park at a step boundary. Interrupting a tool in flight could cause
		// resume to issue the same effect again.
		query = `query($h:String!){ agent(handle:$h){ pause(interrupt:false) } }`
	} else if !c.fresh {
		if state, err := c.state(ctx); err != nil || state != "PAUSED" {
			return errBusy
		}
	}
	c.parked = ""
	c.fresh = false
	return c.client.Query(ctx, query, map[string]any{"h": c.handle}, nil)
}

const chiefMessages = `query($h:String!){ agent(handle:$h){ messages {role content {kind text toolName arguments callId errored content { kind text }}} } }`

type engineMessage struct {
	Role    string
	Content []struct {
		MessageBlock
		Content []MessageBlock
	}
}

func (c *engineTurn) observe(ctx context.Context) (string, []AgentMessage, error) {
	// Only retry reads, never spawn, resume or any owner action. A transient
	// failure reading the transcript is not evidence the agent stopped.
	for delay := time.Second; ; delay *= 2 {
		state, out, err := c.observeOnce(ctx)
		if err == nil || delay > 4*time.Second {
			return state, out, err
		}
		select {
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (c *engineTurn) observeOnce(ctx context.Context) (string, []AgentMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Read state first: if settled, the messages read afterwards must
	// include the final step, even across a restart.
	state, err := c.state(ctx)
	if err != nil {
		return "", nil, err
	}
	// The engine can report RUNNING while a tool waits on the queue.
	// Check the pending ID before fetching the (possibly large) history.
	park := ""
	switch state {
	case "PAUSED":
		park = "paused"
	case "WAITING_INPUT":
		park = "waiting"
	case "RUNNING":
		var id string
		if err := c.store.db.QueryRowContext(ctx, `SELECT id FROM prompts WHERE ws=? AND resolved_at IS NULL ORDER BY created_at,id LIMIT 1`, c.name).Scan(&id); err == nil {
			park = "waiting"
			state += ":" + id
		}
	}
	if park != "" && state == c.parked {
		return park, c.parkedOutput, nil
	}
	c.parked, c.parkedOutput = "", nil
	var data struct {
		Agent struct{ Messages []engineMessage }
	}
	if err := c.client.Query(ctx, chiefMessages, map[string]any{"h": c.handle}, &data); err != nil {
		return "", nil, err
	}
	out, err := publicOutput(data.Agent.Messages, c.input)
	if err != nil {
		return "", nil, err
	}
	if park != "" {
		c.parked, c.parkedOutput = state, out
		return park, out, nil
	}
	switch state {
	case "IDLE":
		// A spawn before its first resume can also be IDLE.
		if len(out) > 0 && out[len(out)-1].Role == "ASSISTANT" && out[len(out)-1].Text != "" {
			return "idle", out, nil
		}
	case "FAILED":
		return "failed", out, nil
	case "RUNNING":
		return "running", out, nil
	}
	return "interrupted", out, nil
}

// Keep an exchange's shape without replaying private questions or answers.
func privateCall(name string, args json.RawMessage) bool {
	// Timeout forwards another call, including its private arguments and
	// result. The engine's JSON scalar may itself be a JSON string.
	for depth := 0; strings.EqualFold(name, "Timeout"); depth++ {
		if depth >= 8 {
			return true
		}
		var encoded string
		if json.Unmarshal(args, &encoded) == nil {
			args = json.RawMessage(encoded)
		}
		var inner struct {
			Tool      string
			Arguments json.RawMessage
		}
		if json.Unmarshal(args, &inner) != nil || inner.Tool == "" {
			return true
		}
		name, args = inner.Tool, inner.Arguments
	}
	name = strings.ToLower(name)
	return strings.Contains(name, "prompt") || strings.Contains(name, "secret")
}

// Look back to the exact accepted input, not a count of seed messages:
// system prompts may change, and replay may add interruption markers.
// No system, thinking, signatures, media or injected user prompts.
func publicOutput(messages []engineMessage, input string) ([]AgentMessage, error) {
	start := -1
	for i, m := range messages {
		if m.Role == "USER" && len(m.Content) == 1 && m.Content[0].Kind == "TEXT" && m.Content[0].Text == input {
			start = i + 1
		}
	}
	if start < 0 {
		return nil, errors.New("missing input")
	}
	var out []AgentMessage
	calls := map[string]bool{} // call ID -> private
	for _, m := range messages[start:] {
		msg := AgentMessage{Role: m.Role}
		var texts []string
		for _, raw := range m.Content {
			var b MessageBlock
			switch {
			case m.Role == "ASSISTANT" && raw.Kind == "TEXT":
				b = MessageBlock{Kind: "TEXT", Text: raw.Text}
				texts = append(texts, b.Text)
			case m.Role == "ASSISTANT" && raw.Kind == "TOOL_CALL":
				calls[raw.CallID] = privateCall(raw.ToolName, raw.Arguments)
				b = MessageBlock{Kind: raw.Kind, CallID: raw.CallID, ToolName: raw.ToolName, Arguments: raw.Arguments}
				if calls[raw.CallID] {
					b.Arguments = json.RawMessage(`"{}"`)
				}
			case m.Role == "USER" && raw.Kind == "TOOL_RESULT":
				if _, known := calls[raw.CallID]; !known {
					continue
				}
				b = MessageBlock{Kind: raw.Kind, CallID: raw.CallID, Text: raw.Text, Errored: raw.Errored}
				for _, nested := range raw.Content {
					if nested.Kind == "TEXT" {
						b.Text += nested.Text
					}
				}
				if calls[raw.CallID] {
					b.Text = "[private prompt omitted]"
				}
			default:
				continue
			}
			msg.Blocks = append(msg.Blocks, b)
		}
		msg.Text = strings.Join(texts, "\n\n")
		if len(msg.Blocks) > 0 {
			out = append(out, msg)
		}
	}
	return out, nil
}
