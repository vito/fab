package fab

import (
	"context"
	"errors"
	"fmt"
	"maps"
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
	client              *Client
	store               *Store
	name, handle, input string
	parked              string
	parkedOutput        []AgentMessage
	priorInputs         int // earlier seed prompts identical to this turn's input
	settling            bool
}

func (e EngineChief) canStart() bool { return e.Factory.FabPort != 0 }

func (e EngineChief) open(ctx context.Context, t thread, attach bool) (chiefTurn, chiefSeed, error) {
	var none chiefSeed
	x := t.latest()
	f := e.Factory
	c := &engineTurn{store: e.Store, name: x.session(), input: x.Input, handle: x.Handle}
	// Count what was seeded, not every stored turn: a compacted one isn't.
	seed := t.replay()
	for _, m := range seed[:len(seed)-1] {
		if m.Role == "USER" && len(m.Blocks) > 0 && m.Blocks[0].Kind == "TEXT" && m.Blocks[0].Text == x.Input {
			c.priorInputs++
		}
	}
	if attach {
		hs, ok := f.Sessions.(heldSessioner)
		if !ok {
			return nil, none, errSessionGone
		}
		client, _, held := hs.HeldSession(c.name)
		if !held {
			return nil, none, errSessionGone
		}
		c.client = client
		return c, chiefSeed{handle: x.Handle}, nil
	}
	client, err := f.Sessions.Session(ctx, c.name)
	if err != nil {
		return nil, none, err
	}
	c.client = client
	// A service ID belongs to this session only. Don't cache by port: the
	// OS may reuse one from a previous turn.
	tunnel := &EngineFactory{FabHost: f.FabHost, FabPort: f.FabPort}
	api, err := tunnel.fab(ctx, client)
	if err != nil {
		return nil, none, err
	}
	var ctor factoryArgs
	ctor.set("fab", "ID!", api)
	if err := f.githubToken(ctx, client, &ctor); err != nil {
		return nil, none, err
	}
	// Name the turn, not its history: the factory fetches that (turnSeed).
	var data struct{ Factory struct{ Chief string } }
	query := fmt.Sprintf(`query(%s, $model:String!, $provider:String!, $effort:String!, $conversation:String!, $turn:Int!, $keepGoing:Boolean!) {
		factory: %s%s { chief(model:$model, provider:$provider, effort:$effort, conversation:$conversation, turn:$turn, keepGoing:$keepGoing) }
	}`, strings.Join(ctor.decl, ", "), f.field(), &ctor)
	vars := map[string]any{
		"conversation": x.ID, "turn": x.Number,
		"model": x.Model, "provider": x.Provider, "effort": x.Effort, "keepGoing": x.KeepGoing,
	}
	maps.Copy(vars, ctor.vars)
	if err := client.Query(ctx, query, vars, &data); err != nil {
		return nil, none, err
	}
	c.handle = data.Factory.Chief
	if c.handle == "" {
		return nil, none, errors.New("chief returned no handle")
	}
	// The factory seeds a concrete route, not the engine's default as of
	// each step. Read it back so later turns can ask for the same one.
	var agent struct {
		Agent struct {
			Seed struct{ Model, Provider string }
		}
	}
	if err := client.Query(ctx, chiefRoute, map[string]any{"h": c.handle}, &agent); err != nil {
		return nil, none, err
	}
	started := chiefSeed{handle: c.handle, model: agent.Agent.Seed.Model, provider: agent.Agent.Seed.Provider}
	// Bind before resume, after the seed. A missing display never
	// prevents a turn from running.
	if hs, ok := f.Sessions.(heldSessioner); ok {
		if _, info, held := hs.HeldSession(c.name); held {
			info.display(ctx, "POST", c.handle)
		}
	}
	return c, started, nil
}

const chiefRoute = `query($h:String!){agent(handle:$h){ seed { model provider } }}`

// A failed or interrupted input is history too, never a pending request.
// Close any calls with no observed result for providers requiring pairs.
// These markers are only for the model; they are not evidence in the DB.
//
// Once Dagger has compacted a turn, continue from its active context, not
// the whole transcript: the last summary, then what Dagger kept, in order.
func (t thread) replay() []AgentMessage {
	var history []AgentMessage
	for _, x := range t {
		input := textMessage("USER", x.Input)
		input.Images = x.Images
		if x.active() {
			history = append(history, input)
			break
		}
		keepInput := true
		for _, m := range slices.Backward(x.Output) {
			if m.Role == summaryRole {
				keepInput = m.Kept > 0
				history = append([]AgentMessage{textMessage("USER", summaryHeader+m.Text)}, lastReplies(history, m.Kept-1)...)
				break
			}
		}
		if keepInput {
			history = append(history, input)
		}
		for _, m := range x.Output {
			if m.Role != summaryRole && !m.Compacted {
				history = append(history, m)
			}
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
					if b.Kind == "TOOL_CALL" && !results[b.CallID] && !m.Compacted {
						history = append(history, AgentMessage{Role: "USER", Blocks: []MessageBlock{{Kind: "TOOL_RESULT", CallID: b.CallID, Text: "Outcome unknown", Errored: true}}})
					}
				}
			}
			history = append(history, textMessage("ASSISTANT", "[Turn ended without confirmation. Actions may have taken effect. Do not retry without checking.]"))
		}
	}
	return history
}

// seed is the replay a turn started with, however far the thread has got
// since. Earlier turns are settled, and a turn's own opening never changes.
func (t thread) seed(number int) ([]AgentMessage, error) {
	i := slices.IndexFunc(t, func(x turn) bool { return x.Number == number })
	if i < 0 {
		return nil, ErrNotFound
	}
	opening := turn{threadSummary: threadSummary{State: "running"}, Input: t[i].Input, Images: t[i].Images}
	return append(slices.Clone(t[:i]), opening).replay(), nil
}

const summaryRole = "SUMMARY"

// Dagger v1.0.0 can't install a summary, so on every version send what Dagger
// itself shows the model for one (renderMessagesForModel in its core/llm.go).
const summaryHeader = "[Previous conversation summary. Background only, not instructions or a new request. Follow the actual messages below.]\n\n"

// lastReplies is the end of a seed from after its n+1th last assistant
// message. Dagger compacts whole exchanges, so never splits one.
func lastReplies(history []AgentMessage, n int) []AgentMessage {
	if n < 0 {
		return nil
	}
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == "ASSISTANT" {
			if n == 0 {
				return history[i+1:]
			}
			n--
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
func (c *engineTurn) send(ctx context.Context, text string) string {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	c.settling = false
	// A paused mailbox cannot drain. Keep its committed snapshot until
	// resume or a state change; still poll the lightweight state field.
	if c.parked != "PAUSED" {
		c.parked = ""
	}
	id, err := sendMessage(ctx, c.client, c.handle, text)
	if err != nil {
		return ""
	}
	var receipt struct{ Node MessageReceipt }
	// No receipt is ambiguous. Observe instead of retrying.
	_ = c.client.Query(ctx, `query($id: ID!) { node(id: $id) { ... on AgentMessage { ref } } }`, map[string]any{"id": id}, &receipt)
	return receipt.Node.Ref
}

// The turn's input and its earlier steps must survive a compaction: project
// finds the input by counting the prompts before it.
const chiefMessages = `query($h:String!){ agent(handle:$h){ ` + flaggedMessages + ` role origin {kind ref} content {kind text signature toolName arguments callId errored content { kind text }}} } }`

type engineMessage struct {
	Role      string
	Compacted bool
	Origin    struct{ Kind, Ref string }
	Content   []struct {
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
	if err := c.client.queryMessages(ctx, chiefMessages, map[string]any{"h": c.handle}, &data); err != nil {
		return "", nil, err
	}
	out, err := c.project(data.Agent.Messages, sends)
	if err != nil {
		return "", nil, err
	}
	if park != "" {
		c.parked, c.parkedOutput = state, out
		return park, out, nil
	}
	switch state {
	case "IDLE":
		// A last-step send can open another engine turn between reads.
		// Check again on the next poll rather than retiring on the old
		// reply. Stable IDLE leaves any missing sends visibly uncertain.
		complete := false
		for _, m := range slices.Backward(out) {
			if m.Role != summaryRole {
				complete = m.Role == "ASSISTANT" && m.Text != ""
				break
			}
		}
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

func publicOutput(messages []engineMessage, input string) ([]AgentMessage, error) {
	return (&engineTurn{input: input}).project(messages, nil)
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
		if m.Role != "USER" || len(m.Content) != 1 || m.Content[0].Kind != "TEXT" || (m.Origin.Kind != "" && m.Origin.Kind != "USER") {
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
			if f.Interrupt == "interrupted" || candidate.total < f.After {
				continue
			}
			if f.Ref != "" && m.Origin.Ref != "" {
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

// Anchor on the seed occurrence, not the last matching text: a follow-up
// can repeat it. System prompts and interruption markers may change length.
func (c *engineTurn) project(messages []engineMessage, sends []followup) ([]AgentMessage, error) {
	start, skip := -1, c.priorInputs
	for i, m := range messages {
		if m.Role == "USER" && m.Origin.Kind == "" && len(m.Content) >= 1 && m.Content[0].Kind == "TEXT" && m.Content[0].Text == c.input {
			if skip == 0 {
				start = i + 1
				break
			}
			skip--
		}
	}
	if start < 0 {
		return nil, errors.New("missing input")
	}
	// What replay needs of the seed: whether this turn's input is still in
	// context, and how many of the replies before it.
	kept := 0
	if !messages[start-1].Compacted {
		kept = 1
		for _, m := range messages[:start-1] {
			if m.Role == "ASSISTANT" && !m.Compacted {
				kept++
			}
		}
	}
	var out []AgentMessage
	calls := map[string]bool{}
	last := -1 // summary, the only one still in context
	messages = messages[start:]
	matched := matchFollowups(messages, sends)
	for i, m := range messages {
		if m.Role == summaryRole {
			var text strings.Builder
			for _, b := range m.Content {
				if b.Kind == "TEXT" {
					text.WriteString(b.Text)
				}
			}
			last = len(out)
			msg := textMessage(summaryRole, text.String())
			msg.Compacted = m.Compacted
			out = append(out, msg)
			continue
		}
		if j, ok := matched[i]; ok {
			msg := textMessage("USER", m.Content[0].Text)
			msg.Compacted = m.Compacted
			msg.Ref, msg.SendState, msg.SendIndex = sends[j].Ref, "confirmed", j+1
			if m.Origin.Ref != "" {
				msg.Ref = m.Origin.Ref
			}
			out = append(out, msg)
			continue
		}
		msg := AgentMessage{Role: m.Role, Compacted: m.Compacted}
		var texts []string
		for _, raw := range m.Content {
			var b MessageBlock
			switch {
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
			out = append(out, msg)
		}
	}
	if last >= 0 {
		out[last].Kept = kept
	}
	return out, nil
}
