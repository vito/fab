package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	client                   *Client
	store                    *Store
	name, handle             string
	parked                   string
	parkedOutput             []AgentMessage
	seed, previous, snapshot []AgentMessage
	settling                 bool
}

func (e EngineChief) canStart() bool { return e.Factory.FabPort != 0 }

func (e EngineChief) open(ctx context.Context, t thread, attach bool) (chiefTurn, string, error) {
	x := t.latest()
	f := e.Factory
	c := &engineTurn{store: e.Store, name: x.session(), handle: x.Handle}
	c.seed, c.previous = t.replay(), x.Output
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
	history, err := json.Marshal(c.seed)
	if err != nil {
		return nil, "", err
	}
	var data struct{ Factory struct{ Chief string } }
	query := fmt.Sprintf(`query($fab:ID!, $history:String!, $model:String!, $conversation:String!, $turn:Int!) { factory: %s(fab:$fab) { chief(history:$history, model:$model, conversation:$conversation, turn:$turn) } }`, f.field())
	if err := client.Query(ctx, query, map[string]any{"fab": api, "history": string(history), "model": x.Model, "conversation": x.ID, "turn": x.Number}, &data); err != nil {
		return nil, "", err
	}
	c.handle = data.Factory.Chief
	if c.handle == "" {
		return nil, "", errors.New("chief returned no handle")
	}
	// Bind before resume, after the seed. A missing display never
	// prevents a turn from running.
	if hs, ok := f.Sessions.(heldSessioner); ok {
		if _, info, held := hs.HeldSession(c.name); held {
			info.display(ctx, "POST", c.handle)
		}
	}
	return c, c.handle, nil
}

// A failed or interrupted input is history too, never a pending request.
// Close any calls with no observed result for providers requiring pairs.
// These markers are only for the model; they are not evidence in the DB.
func (t thread) replay() []AgentMessage {
	var history []AgentMessage
	for _, x := range t {
		if x.ModelContext != nil && x.State == "idle" {
			history = slices.Clip(x.ModelContext)
			continue
		}
		input := textMessage("USER", x.Input)
		input.Images = x.Images
		history = append(history, input)
		if x.active() {
			break
		}
		for _, msg := range x.Output {
			if msg.SendIndex > 0 && msg.SendIndex <= len(x.Followups) {
				if header := x.Followups[msg.SendIndex-1].Header; header != "" {
					msg.Blocks = append([]MessageBlock{{Kind: "TEXT", Text: header}}, msg.Blocks...)
				}
			}
			history = append(history, msg)
		}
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

func (c *engineTurn) failure(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var d struct{ Agent struct{ Error string } }
	_ = c.client.Query(ctx, `query($h:String!){agent(handle:$h){ error }}`, map[string]any{"h": c.handle}, &d)
	return d.Agent.Error
}

func (c *engineTurn) state(ctx context.Context) (string, error) {
	var d struct{ Agent struct{ State string } }
	err := c.client.Query(ctx, `query($h:String!){ agent(handle:$h){ state } }`, map[string]any{"h": c.handle}, &d)
	return d.Agent.State, err
}

func (c *engineTurn) control(ctx context.Context, action chiefAction) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	query := resumeQuery
	if action == pauseChief {
		query = pauseQuery
	} else if action != startChief {
		want := "PAUSED"
		if action == retryStep {
			want = "FAILED"
		}
		state, err := c.state(ctx)
		if err != nil {
			return err
		}
		if state != want {
			return errBusy
		}
	}
	c.parked = ""
	return c.client.Query(ctx, query, map[string]any{"h": c.handle}, nil)
}

// Request only the immediate ref: delivery can block on the in-flight
// step, and even QUEUED is a historical classification, not live state.
func (c *engineTurn) send(ctx context.Context, f followup) string {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	c.settling = false
	// A paused mailbox cannot drain. Keep its committed snapshot until
	// resume or a state change; still poll the lightweight state field.
	if c.parked != "PAUSED" {
		c.parked = ""
	}
	var d struct{ Agent struct{ Send string } }
	err := c.client.Query(ctx, `query($h:String!, $header:String!, $m:String!){ agent(handle:$h){ send(message:$header, content:[{kind:TEXT, text:$m}]) } }`,
		map[string]any{"h": c.handle, "header": f.Header, "m": f.Text}, &d)
	id := d.Agent.Send
	if err != nil || id == "" {
		return ""
	}
	var receipt struct{ Node MessageReceipt }
	// No receipt is ambiguous. Observe instead of retrying.
	_ = c.client.Query(ctx, `query($id: ID!) { node(id: $id) { ... on AgentMessage { ref } } }`, map[string]any{"id": id}, &receipt)
	return receipt.Node.Ref
}

const chiefMessages = `query($h:String!){ agent(handle:$h){ messages {role origin {kind ref} content {kind text signature toolName arguments callId errored content { kind text }}} } }`

type engineMessage struct {
	Role    string
	Origin  struct{ Kind, Ref string }
	Content []struct {
		MessageBlock
		Content []MessageBlock
	}
}

func (c *engineTurn) observe(ctx context.Context, sends ...followup) (string, []AgentMessage, error) {
	// Only retry reads, never spawn, resume or any owner action. A transient
	// failure reading the transcript is not evidence the agent stopped.
	for delay := time.Second; ; delay *= 2 {
		state, out, err := c.observeOnce(ctx, sends)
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

func (c *engineTurn) observeOnce(ctx context.Context, sends []followup) (string, []AgentMessage, error) {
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
	if state != "IDLE" {
		c.settling = false
	}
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
	out, err := c.project(data.Agent.Messages, sends)
	if err != nil {
		return "", nil, err
	}
	c.previous = out
	if park != "" {
		c.parked, c.parkedOutput = state, out
		return park, out, nil
	}
	switch state {
	case "IDLE":
		// A last-step send can open another engine turn between reads.
		// Check again on the next poll rather than retiring on the old
		// reply. Stable IDLE leaves any missing sends visibly uncertain.
		// A reply in the preserved transcript is not necessarily the
		// last message in the agent (e.g. a rewrite followed by a stop).
		tail := out
		if c.snapshot != nil {
			tail = c.snapshot
		}
		complete := len(tail) > 0 && tail[len(tail)-1].Role == "ASSISTANT" && tail[len(tail)-1].Text != ""
		observed := turn{Followups: sends, Output: out}
		if len(sends) > 0 && !c.settling && (!complete || len(observed.outstanding()) > 0) {
			c.settling = true
			return "running", out, nil
		}
		// A spawn before its first resume can also be IDLE.
		if complete {
			return "idle", out, nil
		}
	case "FAILED":
		return "failed", out, nil
	case "RUNNING":
		return "running", out, nil
	}
	return "interrupted", out, nil
}

// Client sends can appear as plain USER prompts without origins. Align the
// whole sequence: greedily consuming a prompt for a missing attempt can hide
// an identical retry and everything after it. Prefer explicit origin refs,
// then the most dialogue, breaking ties in favor of known receipts.
func matchFollowups(messages []engineMessage, sends []followup) map[int]int {
	type pair struct {
		message, send int
		prev          *pair
	}
	type alignment struct {
		refs, total, receipts int
		last                  *pair
	}
	better := func(a, b alignment) bool {
		if a.refs != b.refs {
			return a.refs > b.refs
		}
		if a.total != b.total {
			return a.total > b.total
		}
		return a.receipts > b.receipts
	}
	// best[j] covers the messages seen so far and the first j intents.
	best := make([]alignment, len(sends)+1)
	for i, m := range messages {
		if m.Role != "USER" || len(m.Content) == 0 || m.Content[0].Kind != "TEXT" || (m.Origin.Kind != "" && m.Origin.Kind != "USER") {
			continue
		}
		prior := best[0]
		for j, f := range sends {
			candidate := prior
			prior = best[j+1]
			if better(best[j], best[j+1]) {
				best[j+1] = best[j] // missing send
			}
			// A discarded send cannot claim a later, identical prompt,
			// nor can a later receipt claim an already confirmed prompt.
			if f.Interrupt == "interrupted" {
				continue
			}
			if f.Header != "" {
				if len(m.Content) != 2 || m.Content[0].Text != f.Header || m.Content[1].Kind != "TEXT" || m.Content[1].Text != f.Text {
					continue
				}
				candidate.refs++
			} else if len(m.Content) != 1 || candidate.total < f.After {
				continue
			} else if f.Ref != "" && m.Origin.Ref != "" {
				if f.Ref != m.Origin.Ref {
					continue
				}
				candidate.refs++
			} else if f.Text != m.Content[0].Text {
				continue
			}
			candidate.total++
			if f.Ref != "" {
				candidate.receipts++
			}
			if better(candidate, best[j+1]) {
				candidate.last = &pair{i, j, candidate.last}
				best[j+1] = candidate
			}
		}
	}
	matched := map[int]int{}
	for p := best[len(sends)].last; p != nil; p = p.prev {
		matched[p.message] = p.send
	}
	return matched
}

// Strip system instructions, non-owner mailbox events and raw media. Keep
// private attachments only as references to images from this seed.
func modelMessages(messages []engineMessage, seed []AgentMessage) ([]AgentMessage, []engineMessage) {
	var out []AgentMessage
	var sources []engineMessage
	calls := map[string]bool{}
	for _, m := range messages {
		if m.Role == "USER" && m.Origin.Kind != "" && m.Origin.Kind != "USER" {
			continue
		}
		msg := AgentMessage{Role: m.Role}
		var texts []string
		for _, raw := range m.Content {
			var b MessageBlock
			switch {
			case m.Role == "USER" && raw.Kind == "TEXT":
				b = MessageBlock{Kind: raw.Kind, Text: raw.Text}
				texts = append(texts, b.Text)
			case m.Role == "ASSISTANT" && (raw.Kind == "TEXT" || raw.Kind == "THINKING"):
				b = MessageBlock{Kind: raw.Kind, Text: raw.Text}
				if b.Kind == "TEXT" {
					texts = append(texts, b.Text)
				}
			case m.Role == "ASSISTANT" && raw.Kind == "TOOL_CALL":
				calls[raw.CallID] = true
				b = MessageBlock{Kind: raw.Kind, CallID: raw.CallID, ToolName: raw.ToolName, Arguments: raw.Arguments}
			case m.Role == "USER" && raw.Kind == "TOOL_RESULT" && calls[raw.CallID]:
				b = MessageBlock{Kind: raw.Kind, CallID: raw.CallID, Text: raw.Text, Errored: raw.Errored}
				for _, nested := range raw.Content {
					if nested.Kind == "TEXT" {
						b.Text += nested.Text
					}
				}
			default:
				continue
			}
			b.Signature = raw.Signature
			msg.Blocks = append(msg.Blocks, b)
		}
		msg.Text = strings.Join(texts, "\n\n")
		if len(msg.Blocks) > 0 {
			if m.Role == "USER" && len(m.Content) > len(msg.Blocks) {
				msg = restoreImages(m, msg, seed)
			}
			out = append(out, msg)
			sources = append(sources, m)
		}
	}
	return out, sources
}
