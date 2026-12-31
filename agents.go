package fab

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"time"
)

// Agents addresses live agents by handle, from any session: Query.agent
// (dagger/dagger#15479) looks them up across every session of the engine.
type Agents interface {
	// Wait blocks until the agent settles (IDLE, FAILED or STOPPED) and
	// returns that state.
	Wait(ctx context.Context, handle string) (string, error)
	State(ctx context.Context, handle string) (string, error)
	// Send enqueues once. An accepted send is never an error just because
	// reading its receipt failed.
	Send(ctx context.Context, handle, text string) (MessageReceipt, error)
	// SendPassive offers text to the turn in flight and returns the
	// message's ref. It joins the next model step only if there is one
	// anyway: it never wakes an agent, extends a turn or queues past a
	// pause. errNoPassiveSend: nothing was sent, the engine can't.
	SendPassive(ctx context.Context, handle, text string) (string, error)
	// Delivery blocks until the passive message ref is STEERED (in a model
	// step) or EXPIRED (its turn ended or paused first).
	Delivery(ctx context.Context, handle, ref string) (string, error)
	// Pause interrupts the turn and suspends mailbox draining.
	Pause(ctx context.Context, handle string) error
	// Resume also retries FAILED and relaunches STOPPED agents at the
	// engine level. Owner controls must check for PAUSED first.
	Resume(ctx context.Context, handle string) error
	// Stop releases the agent's runtime, killing the turn in flight
	// (stop(kill: true)). Waiting on it returns STOPPED.
	Stop(ctx context.Context, handle string) error
	// Conversation is the agent's whole conversation as of its last committed
	// step, or ErrNoMessages on an engine without Agent.messages.
	Conversation(ctx context.Context, handle string) (Conversation, error)
}

// Conversation is an agent's message history.
type Conversation struct {
	Messages   []AgentMessage `json:"messages"`
	LastReply  string         `json:"lastReply"`
	TokenUsage *TokenUsage    `json:"tokenUsage,omitempty"`
}

// AgentMessage is one message of an agent's conversation.
type AgentMessage struct {
	Images    []ImageRef `json:"images,omitempty"`
	Role      string     `json:"role"`                // SYSTEM, USER, ASSISTANT, SUMMARY (a compaction)
	TurnState string     `json:"turnState,omitempty"` // initial input of a conversation turn
	Event     *fabEvent  `json:"event,omitempty"`     // that input was fab's, not the owner's
	Ref       string     `json:"ref,omitempty"`       // mailbox ref within that turn
	SendState string     `json:"sendState,omitempty"` // pending, interrupted, uncertain or confirmed follow-up
	SendIndex int        `json:"sendIndex,omitempty"` // 1-based within the turn, even without a ref
	// Replay only. Compacted: a summary has replaced this in the context.
	// Kept, on a turn's last SUMMARY: 0 if that includes the turn's input,
	// else 1 plus how many replies of earlier turns are still in context.
	Compacted bool `json:"compacted,omitempty"`
	Kept      int  `json:"kept,omitempty"`
	// Text is the message's TEXT blocks, joined.
	Text       string         `json:"text"`
	Blocks     []MessageBlock `json:"blocks"`
	TokenUsage *TokenUsage    `json:"tokenUsage,omitempty"`
}

// MessageBlock is one content block: TEXT, THINKING, TOOL_CALL,
// TOOL_RESULT, or media.
type MessageBlock struct {
	Kind      string          `json:"kind"`
	Text      string          `json:"text,omitempty"`
	ToolName  string          `json:"toolName,omitempty"`
	CallID    string          `json:"callId,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"` // as the engine sends it
	Errored   bool            `json:"errored,omitempty"`
	Signature string          `json:"signature,omitempty"` // opaque, replay only
	Activity  *toolActivity   `json:"activity,omitempty"`  // conversation display only
}

// TokenUsage counts tokens an LLM call (or a whole conversation) used.
type TokenUsage struct {
	InputTokens       int64 `json:"inputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
	CachedTokenReads  int64 `json:"cachedTokenReads"`
	CachedTokenWrites int64 `json:"cachedTokenWrites"`
	TotalTokens       int64 `json:"totalTokens"`
}

// ErrNoMessages: the engine predates cross-session conversation reads.
var ErrNoMessages = errors.New("not yet: this engine has no Agent.messages; check the Dagger version")

const tokenUsageFields = `{ inputTokens outputTokens cachedTokenReads cachedTokenWrites totalTokens }`

// allMessages is every original message once, in order, with a SUMMARY where
// each compaction happened. The default leaves out what a summary replaced.
// Read it with queryMessages.
const allMessages = `messages(includeCompacted: true)`

// flaggedMessages also selects whether a summary has replaced each message.
const flaggedMessages = allMessages + ` { compacted`

// Dagger v1.0.0 refuses the argument and the field.
var plainMessages = strings.NewReplacer(flaggedMessages, "messages {", allMessages, "messages")

// queryMessages runs a query that selects allMessages. Dagger v1.0.0 refuses
// it, but never compacts: its messages are already complete.
func (c *Client) queryMessages(ctx context.Context, query string, vars map[string]any, dest any) error {
	err := c.Query(ctx, query, vars, dest)
	if err != nil && strings.Contains(err.Error(), `Unknown argument "includeCompacted"`) {
		return c.Query(ctx, plainMessages.Replace(query), vars, dest)
	}
	return err
}

// conversationQuery reads an agent's conversation; a tool result's text is
// kept, its nested content is not.
const conversationQuery = `query($h: String!) { agent(handle: $h) {
	` + allMessages + ` { role tokenUsage ` + tokenUsageFields + ` content { kind text toolName arguments errored } }
	lastReply
	tokenUsage ` + tokenUsageFields + `
} }`

// EngineAgents prefers an agent's own session where available. Some
// engines can't resolve another session's handles from control.
type EngineAgents struct {
	Sessions Sessions
	Store    *Store
	// Session names the control session, default "control".
	Session string
}

// Pin the client for a synchronous owner operation together with the trace
// used to record it. A holder can disappear between the call and the feed.
type agentClientKey struct{}

func (r *Runner) agentOperation(ctx context.Context, handle string) (context.Context, error) {
	ctx = r.controlCtx(ctx)
	a, ok := r.Agents.(*EngineAgents)
	if !ok {
		return ctx, nil
	}
	c, info, err := a.selectClient(ctx, handle)
	if err != nil {
		return ctx, err
	}
	if info != nil {
		ctx = WithTrace(ctx, info.TraceID, "")
	}
	return context.WithValue(ctx, agentClientKey{}, c), nil
}

func (a *EngineAgents) client(ctx context.Context, handle string) (*Client, error) {
	if c, ok := ctx.Value(agentClientKey{}).(*Client); ok {
		return c, nil
	}
	c, _, err := a.selectClient(ctx, handle)
	return c, err
}

func (a *EngineAgents) selectClient(ctx context.Context, handle string) (*Client, *HolderInfo, error) {
	if h, ok := a.Sessions.(heldSessioner); ok && a.Store != nil {
		row, err := a.Store.Agent(ctx, handle)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, nil, err
		}
		if err == nil {
			c, info, held := h.HeldSession(row.WS)
			// Its agents are on that engine alone. Another could have
			// one with the same handle, and a read must not open one.
			pin, _, err := a.Store.engine(ctx, row.WS)
			if err != nil {
				return nil, nil, err
			}
			if pin != "" && (!held || info.Engine == nil) {
				return nil, nil, errCloudAgentGone
			}
			if held {
				return c, &info, nil
			}
		}
	}
	name := a.Session
	if name == "" {
		name = "control"
	}
	c, err := a.Sessions.Session(ctx, name)
	return c, nil, err
}

func (a *EngineAgents) Wait(ctx context.Context, handle string) (string, error) {
	c, err := a.client(ctx, handle)
	if err != nil {
		return "", err
	}
	// In GraphQL the verbs return IDs: wait, then read the state it settled in.
	if err := c.Query(ctx, `query($h: String!) { agent(handle: $h) { wait } }`, map[string]any{"h": handle}, nil); err != nil {
		return "", err
	}
	return a.State(ctx, handle)
}

func (a *EngineAgents) State(ctx context.Context, handle string) (string, error) {
	c, err := a.client(ctx, handle)
	if err != nil {
		return "", err
	}
	return c.agentState(ctx, handle)
}

func (c *Client) agentState(ctx context.Context, handle string) (string, error) {
	var d struct{ Agent struct{ State string } }
	err := c.Query(ctx, `query($h: String!) { agent(handle: $h) { state } }`, map[string]any{"h": handle}, &d)
	return d.Agent.State, err
}

// Error is why a FAILED agent failed (Agent.error).
func (a *EngineAgents) Error(ctx context.Context, handle string) (string, error) {
	c, err := a.client(ctx, handle)
	if err != nil {
		return "", err
	}
	var d struct{ Agent struct{ Error string } }
	err = c.Query(ctx, `query($h: String!) { agent(handle: $h) { error } }`, map[string]any{"h": handle}, &d)
	return d.Agent.Error, err
}

// agentErrors is Agents that can say why an agent failed.
type agentErrors interface {
	Error(ctx context.Context, handle string) (string, error)
}

// MessageReceipt describes the send, not what the agent did afterwards.
type MessageReceipt struct {
	Ref      string `json:"ref"`
	Delivery string `json:"delivery"` // STARTED, STEERED, QUEUED; empty if unreadable
}

func sendMessage(ctx context.Context, c *Client, handle, text string) (string, error) {
	var d struct{ Agent struct{ Send string } }
	if err := c.Query(ctx, `query($h: String!, $m: String!) { agent(handle: $h) { send(message: $m) } }`,
		map[string]any{"h": handle, "m": text}, &d); err != nil {
		return "", err
	}
	if d.Agent.Send == "" {
		return "", errors.New("agent.send returned no message ID")
	}
	return d.Agent.Send, nil
}

func (a *EngineAgents) Send(ctx context.Context, handle, text string) (MessageReceipt, error) {
	c, err := a.client(ctx, handle)
	if err != nil {
		return MessageReceipt{}, err
	}
	id, err := sendMessage(ctx, c, handle, text)
	if err != nil {
		return MessageReceipt{}, err
	}
	// Delivery may wait for a step boundary. Don't strand a subsequent
	// Resume or invite a duplicate send if the receipt can't be read.
	read, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var m struct{ Node MessageReceipt }
	if err := c.Query(read, messageQuery, map[string]any{"id": id}, &m); err != nil {
		log.Printf("message to %s accepted but receipt unavailable: %v", handle, err)
	}
	return m.Node, nil
}

// errNoPassiveSend: v1.0.0 has only sends that wake.
var errNoPassiveSend = errors.New("this engine has no passive Agent.send; agents spawned later still start with the notification")

func (a *EngineAgents) SendPassive(ctx context.Context, handle, text string) (string, error) {
	c, err := a.client(ctx, handle)
	if err != nil {
		return "", err
	}
	var d struct{ Agent struct{ Send string } }
	if err := c.Query(ctx, `query($h: String!, $m: String!) { agent(handle: $h) { send(message: $m, passive: true) } }`,
		map[string]any{"h": handle, "m": text}, &d); err != nil {
		if strings.Contains(err.Error(), `Unknown argument "passive"`) {
			return "", errNoPassiveSend
		}
		return "", err
	}
	// Its delivery may wait for a step boundary; its ref doesn't.
	var m struct{ Node struct{ Ref string } }
	if err := c.Query(ctx, `query($id: ID!) { node(id: $id) { ... on AgentMessage { ref } } }`, map[string]any{"id": d.Agent.Send}, &m); err != nil {
		return "", err
	}
	if m.Node.Ref == "" {
		return "", errors.New("agent.send returned no message ref")
	}
	return m.Node.Ref, nil
}

func (a *EngineAgents) Delivery(ctx context.Context, handle, ref string) (string, error) {
	c, err := a.client(ctx, handle)
	if err != nil {
		return "", err
	}
	var d struct {
		Agent struct{ Message struct{ Delivery string } }
	}
	err = c.Query(ctx, `query($h: String!, $ref: String!) { agent(handle: $h) { message(ref: $ref) { delivery } } }`, map[string]any{"h": handle, "ref": ref}, &d)
	return d.Agent.Message.Delivery, err
}

const (
	messageQuery = `query($id: ID!) { node(id: $id) { ... on AgentMessage { ref delivery } } }`
	pauseQuery   = `query($h: String!) { agent(handle: $h) { pause(interrupt: true) } }`
	resumeQuery  = `query($h: String!) { agent(handle: $h) { resume } }`
	stopQuery    = `query($h: String!) { agent(handle: $h) { stop(kill: true) } }`
)

func (a *EngineAgents) Pause(ctx context.Context, handle string) error {
	return a.verb(ctx, handle, pauseQuery)
}

func (a *EngineAgents) Resume(ctx context.Context, handle string) error {
	return a.verb(ctx, handle, resumeQuery)
}

func (a *EngineAgents) Stop(ctx context.Context, handle string) error {
	return a.verb(ctx, handle, stopQuery)
}

// verb runs query, an Agent verb (which returns the agent's ID) on $h.
func (a *EngineAgents) verb(ctx context.Context, handle, query string) error {
	c, err := a.client(ctx, handle)
	if err != nil {
		return err
	}
	return c.Query(ctx, query, map[string]any{"h": handle}, nil)
}

// Conversation reads Agent.messages, lastReply and tokenUsage. An engine
// without them answers "Cannot query field": that is ErrNoMessages.
func (a *EngineAgents) Conversation(ctx context.Context, handle string) (Conversation, error) {
	c, err := a.client(ctx, handle)
	if err != nil {
		return Conversation{}, err
	}
	return ReadConversation(ctx, c, handle)
}

// ReadConversation reads an agent's conversation through c, from any
// session (Query.agent).
func ReadConversation(ctx context.Context, c *Client, handle string) (Conversation, error) {
	var d struct {
		Agent struct {
			Messages []struct {
				Role       string
				TokenUsage *TokenUsage
				Content    []MessageBlock
			}
			LastReply  string
			TokenUsage *TokenUsage
		}
	}
	if err := c.queryMessages(ctx, conversationQuery, map[string]any{"h": handle}, &d); err != nil {
		if strings.Contains(err.Error(), `Cannot query field "messages" on type "Agent"`) {
			return Conversation{}, ErrNoMessages
		}
		return Conversation{}, err
	}
	conv := Conversation{Messages: []AgentMessage{}, LastReply: d.Agent.LastReply, TokenUsage: d.Agent.TokenUsage}
	for _, m := range d.Agent.Messages {
		var texts []string
		for _, b := range m.Content {
			if b.Kind == "TEXT" {
				texts = append(texts, b.Text)
			}
		}
		if m.Content == nil {
			m.Content = []MessageBlock{}
		}
		conv.Messages = append(conv.Messages, AgentMessage{Role: m.Role, Text: strings.Join(texts, "\n\n"), Blocks: m.Content, TokenUsage: m.TokenUsage})
	}
	return conv, nil
}
