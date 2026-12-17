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
	// Pause interrupts the turn and suspends mailbox draining.
	Pause(ctx context.Context, handle string) error
	// Resume also retries FAILED and relaunches STOPPED agents at the
	// engine level. Owner controls must check for PAUSED first.
	Resume(ctx context.Context, handle string) error
	// Stop releases the agent's runtime, killing the turn in flight
	// (stop(kill: true)). Waiting on it returns STOPPED.
	Stop(ctx context.Context, handle string) error
	// Conversation is the agent's conversation as of its last committed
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
	Role      string     `json:"role"`                // SYSTEM, USER, ASSISTANT
	TurnState string     `json:"turnState,omitempty"` // initial input of a conversation turn
	Ref       string     `json:"ref,omitempty"`       // mailbox ref within that turn
	SendState string     `json:"sendState,omitempty"` // pending, interrupted, uncertain or confirmed follow-up
	SendIndex int        `json:"sendIndex,omitempty"` // 1-based within the turn, even without a ref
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

// ErrNoMessages: the engine predates Agent.messages (dagger/dagger#15479 at
// 7dfa118), so a conversation can't be read across sessions.
var ErrNoMessages = errors.New("not yet: this engine has no Agent.messages (dagger/dagger#15479 at 7dfa118 or later reads an agent's conversation across sessions)")

const tokenUsageFields = `{ inputTokens outputTokens cachedTokenReads cachedTokenWrites totalTokens }`

// conversationQuery reads an agent's conversation; a tool result's text is
// kept, its nested content is not.
const conversationQuery = `query($h: String!) { agent(handle: $h) {
	messages { role tokenUsage ` + tokenUsageFields + ` content { kind text toolName arguments errored } }
	lastReply
	tokenUsage ` + tokenUsageFields + `
} }`

// EngineAgents prefers the owning holder: module children can be live
// there yet invisible to a newly opened control session. Never open a
// replacement session just to inspect an old handle.
type EngineAgents struct {
	Sessions Sessions
	Store    *Store
	// Session names the control session, default "control".
	Session string
}

// Pin the client and its trace together for the duration of one owner
// action. A session can end before we record the receipt.
type agentRoute struct{}

func (r *Runner) actionCtx(ctx context.Context, handle string) (context.Context, error) {
	ctx = r.controlCtx(ctx)
	if a, ok := r.Agents.(*EngineAgents); ok {
		c, info, err := a.owner(ctx, handle)
		if err != nil {
			return ctx, err
		}
		if c != nil {
			ctx = WithTrace(ctx, info.TraceID, "")
		}
		ctx = context.WithValue(ctx, agentRoute{}, c)
	}
	return ctx, nil
}

// Only a successful negative lookup permits fallback. A control-session
// miss for a holder-only handle would turn a retryable DB error into LOST.
func (a *EngineAgents) owner(ctx context.Context, handle string) (*Client, HolderInfo, error) {
	if hs, ok := a.Sessions.(heldSessioner); ok && a.Store != nil {
		row, err := a.Store.Agent(ctx, handle)
		if err == nil {
			if c, info, held := hs.HeldSession(row.WS); held {
				return c, info, nil
			}
		} else if !errors.Is(err, ErrNotFound) {
			return nil, HolderInfo{}, err
		}
	}
	return nil, HolderInfo{}, nil
}

func (a *EngineAgents) client(ctx context.Context, handle string) (*Client, error) {
	c, pinned := ctx.Value(agentRoute{}).(*Client)
	if !pinned {
		var err error
		c, _, err = a.owner(ctx, handle)
		if err != nil {
			return nil, err
		}
	}
	if c != nil {
		return c, nil
	}
	if s, ok := a.Sessions.(*ControlSessions); ok && s.Control != nil && a.Session == "" {
		return s.Control, nil
	}
	name := a.Session
	if name == "" {
		name = "control"
	}
	return a.Sessions.Session(ctx, name)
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
	var d struct{ Agent struct{ State string } }
	err = c.Query(ctx, `query($h: String!) { agent(handle: $h) { state } }`, map[string]any{"h": handle}, &d)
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
	if err := c.Query(ctx, conversationQuery, map[string]any{"h": handle}, &d); err != nil {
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
