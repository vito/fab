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
	Role string `json:"role"` // SYSTEM, USER, ASSISTANT
	// Text is the message's TEXT blocks, joined.
	Text       string         `json:"text"`
	Blocks     []MessageBlock `json:"blocks"`
	TokenUsage *TokenUsage    `json:"tokenUsage,omitempty"`
}

// MessageBlock is one content block: TEXT, THINKING, TOOL_CALL,
// TOOL_RESULT, or media.
type MessageBlock struct {
	Kind      string `json:"kind"`
	Text      string `json:"text,omitempty"`
	ToolName  string `json:"toolName,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"` // as the engine sends it
	Errored   bool   `json:"errored,omitempty"`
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

// EngineAgents addresses agents from the runner's control session.
type EngineAgents struct {
	Sessions Sessions
	// Session names the control session, default "control".
	Session string
}

func (a *EngineAgents) client(ctx context.Context) (*Client, error) {
	name := a.Session
	if name == "" {
		name = "control"
	}
	return a.Sessions.Session(ctx, name)
}

func (a *EngineAgents) Wait(ctx context.Context, handle string) (string, error) {
	c, err := a.client(ctx)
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
	c, err := a.client(ctx)
	if err != nil {
		return "", err
	}
	var d struct{ Agent struct{ State string } }
	err = c.Query(ctx, `query($h: String!) { agent(handle: $h) { state } }`, map[string]any{"h": handle}, &d)
	return d.Agent.State, err
}

// Error is why a FAILED agent failed (Agent.error).
func (a *EngineAgents) Error(ctx context.Context, handle string) (string, error) {
	c, err := a.client(ctx)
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
	Ref           string `json:"ref"`
	Delivery      string `json:"delivery"`                // STARTED, STEERED, QUEUED; empty if unreadable
	DeliveryError string `json:"deliveryError,omitempty"` // explicit non-delivery, not a timeout
}

func (a *EngineAgents) Send(ctx context.Context, handle, text string) (MessageReceipt, error) {
	c, err := a.client(ctx)
	if err != nil {
		return MessageReceipt{}, err
	}
	var d struct{ Agent struct{ Send string } }
	if err := c.Query(ctx, `query($h: String!, $m: String!) { agent(handle: $h) { send(message: $m) } }`,
		map[string]any{"h": handle, "m": text}, &d); err != nil {
		return MessageReceipt{}, err
	}
	// Delivery may wait for a step boundary. Don't strand a subsequent
	// Resume or invite a duplicate send if the receipt can't be read.
	ctx = context.WithoutCancel(ctx)
	read, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	vars := map[string]any{"id": d.Agent.Send}
	var m struct{ Node MessageReceipt }
	if err := c.Query(read, messageQuery, vars, &m); err != nil {
		// A delivery resolver error records discarded mail. A lookup or
		// transport failure, on the other hand, proves nothing either way.
		var gql GraphQLErrors
		if errors.As(err, &gql) {
			for _, e := range gql {
				if (len(e.Path) > 0 && e.Path[len(e.Path)-1] == "delivery") || strings.Contains(e.Message, "before consuming") {
					m.Node.DeliveryError = e.Message
				}
			}
		}
		log.Printf("message to %s: %v", handle, err)
		// The ref is immediately available even when delivery is pending.
		// Re-read only the returned ID, never the send expression.
		lookup, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		var ref struct{ Node struct{ Ref string } }
		if err := c.Query(lookup, `query($id: ID!) { node(id: $id) { ... on AgentMessage { ref } } }`, vars, &ref); err == nil {
			m.Node.Ref = ref.Node.Ref
		}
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
	c, err := a.client(ctx)
	if err != nil {
		return err
	}
	return c.Query(ctx, query, map[string]any{"h": handle}, nil)
}

// Conversation reads Agent.messages, lastReply and tokenUsage. An engine
// without them answers "Cannot query field": that is ErrNoMessages.
func (a *EngineAgents) Conversation(ctx context.Context, handle string) (Conversation, error) {
	c, err := a.client(ctx)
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
