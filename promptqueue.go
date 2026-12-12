package fab

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The engine's prompt queue (dagger/dagger#15488). A session opened with
// `dagger session --prompt-queue` gets the prompts it owns (approvals such as
// an agent's git push, and Query.prompt questions) queued for it instead of
// failing for want of a terminal, and reads and answers them over HTTP on
// its session port, with the session token as for /query:
//
//	GET  /v1/prompts        {"prompts": [...]}, oldest first; with Accept:
//	                        text/event-stream, "added" (a prompt) and
//	                        "removed" ({"id", "reason"}) events instead.
//	POST /v1/prompts/{id}   one answer: 204, or 400 (stays pending), 404,
//	                        409 (first answer wins), 403 (not opted in).
//
// A queued prompt waits until it is answered or its asker gives up. A
// "forever" approval is a session grant to the engine: remembering it is
// the client's, under its persistentKey.

// Prompt is a queued prompt, as the engine serves it. Only the field of its
// Type is set.
type Prompt struct {
	ID            string           `json:"id"`
	Type          string           `json:"type"` // boolean, string, secret, choice, approval
	Kind          string           `json:"kind,omitempty"`
	Title         string           `json:"title,omitempty"`
	Message       string           `json:"message"`
	Requester     *PromptRequester `json:"requester,omitempty"`
	TraceID       string           `json:"traceId,omitempty"`
	SpanID        string           `json:"spanId,omitempty"`
	PersistentKey string           `json:"persistentKey,omitempty"`
	CreatedAt     time.Time        `json:"createdAt"`

	Boolean  *PromptBoolean  `json:"boolean,omitempty"`
	String   *PromptString   `json:"string,omitempty"`
	Secret   *PromptSecret   `json:"secret,omitempty"`
	Choice   *PromptChoice   `json:"choice,omitempty"`
	Approval *PromptApproval `json:"approval,omitempty"`
}

// PromptRequester is who asks, as the engine resolved it.
type PromptRequester struct {
	AgentName   string `json:"agentName,omitempty"`
	AgentHandle string `json:"agentHandle,omitempty"`
	Module      string `json:"module,omitempty"`
	ModuleRef   string `json:"moduleRef,omitempty"`
	Function    string `json:"function,omitempty"`
}

type PromptBoolean struct {
	Default bool `json:"default"`
}

type PromptString struct {
	Default   string `json:"default"`
	Multiline bool   `json:"multiline"`
}

type PromptSecret struct {
	Multiline bool `json:"multiline"`
}

type PromptChoice struct {
	Choices     []PromptChoiceOption `json:"choices"`
	Default     string               `json:"default"`
	Recommended string               `json:"recommended,omitempty"`
	AllowOther  bool                 `json:"allowOther"`
	AllowNotes  bool                 `json:"allowNotes"`
}

type PromptChoiceOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type PromptApproval struct {
	Question  string   `json:"question,omitempty"`
	Subject   string   `json:"subject,omitempty"`
	Danger    bool     `json:"danger"`
	Decisions []string `json:"decisions"` // deny, once, session, and forever iff persistentKey
}

// Agent is the handle of the agent asking, if any.
func (p Prompt) Agent() string {
	if p.Requester == nil {
		return ""
	}
	return p.Requester.AgentHandle
}

// Module is the name of the module asking, if any.
func (p Prompt) Module() string {
	if p.Requester == nil {
		return ""
	}
	return p.Requester.Module
}

// PromptAnswer answers a prompt: exactly one field, of its type.
type PromptAnswer struct {
	Boolean  *bool         `json:"boolean,omitempty"`
	String   *string       `json:"string,omitempty"`
	Secret   *string       `json:"secret,omitempty"`
	Choice   *ChoiceAnswer `json:"choice,omitempty"`
	Approval *string       `json:"approval,omitempty"`
}

// ChoiceAnswer picks a choice by ID, or, if the prompt allows it, other text;
// notes only if it allows notes.
type ChoiceAnswer struct {
	ID    string `json:"id,omitempty"`
	Other string `json:"other,omitempty"`
	Notes string `json:"notes,omitempty"`
}

// ErrBadAnswer is an answer that does not answer its prompt.
var ErrBadAnswer = errors.New("invalid answer")

// Check reports whether a answers p, as far as fab can tell before the
// engine does: one field, of p's type, naming an offered decision or choice.
func (a PromptAnswer) Check(p Prompt) error {
	set := 0
	for _, ok := range []bool{a.Boolean != nil, a.String != nil, a.Secret != nil, a.Choice != nil, a.Approval != nil} {
		if ok {
			set++
		}
	}
	if set != 1 {
		return fmt.Errorf("%w: an answer has exactly one field, %q", ErrBadAnswer, p.Type)
	}
	switch p.Type {
	case "boolean":
		if a.Boolean == nil {
			return fmt.Errorf("%w: a boolean prompt is answered with \"boolean\"", ErrBadAnswer)
		}
	case "string":
		if a.String == nil {
			return fmt.Errorf("%w: a string prompt is answered with \"string\"", ErrBadAnswer)
		}
	case "secret":
		if a.Secret == nil {
			return fmt.Errorf("%w: a secret prompt is answered with \"secret\"", ErrBadAnswer)
		}
	case "choice":
		if a.Choice == nil {
			return fmt.Errorf("%w: a choice prompt is answered with \"choice\"", ErrBadAnswer)
		}
		c := p.Choice
		if c == nil {
			c = &PromptChoice{}
		}
		switch {
		case a.Choice.ID != "" && a.Choice.Other != "":
			return fmt.Errorf("%w: pick a choice or write another answer, not both", ErrBadAnswer)
		case a.Choice.ID != "":
			if !slices.ContainsFunc(c.Choices, func(o PromptChoiceOption) bool { return o.ID == a.Choice.ID }) {
				return fmt.Errorf("%w: %q is not one of the choices", ErrBadAnswer, a.Choice.ID)
			}
		case a.Choice.Other != "":
			if !c.AllowOther {
				return fmt.Errorf("%w: this prompt takes one of its choices only", ErrBadAnswer)
			}
		default:
			return fmt.Errorf("%w: no choice", ErrBadAnswer)
		}
		if a.Choice.Notes != "" && !c.AllowNotes {
			return fmt.Errorf("%w: this prompt takes no notes", ErrBadAnswer)
		}
	case "approval":
		if a.Approval == nil {
			return fmt.Errorf("%w: an approval is answered with \"approval\"", ErrBadAnswer)
		}
		var offered []string
		if p.Approval != nil {
			offered = p.Approval.Decisions
		}
		if !slices.Contains(offered, *a.Approval) {
			return fmt.Errorf("%w: %q is not one of %q", ErrBadAnswer, *a.Approval, offered)
		}
	default:
		return fmt.Errorf("%w: unknown prompt type %q", ErrBadAnswer, p.Type)
	}
	return nil
}

// Summary is a as the ledger records it: never a secret.
func (a PromptAnswer) Summary(p Prompt) string {
	switch {
	case a.Secret != nil:
		return "(secret)"
	case a.Boolean != nil:
		if *a.Boolean {
			return "yes"
		}
		return "no"
	case a.String != nil:
		return truncate(*a.String, 500)
	case a.Choice != nil:
		s := a.Choice.Other
		if a.Choice.ID != "" {
			s = a.Choice.ID
			if p.Choice != nil {
				for _, o := range p.Choice.Choices {
					if o.ID == a.Choice.ID && o.Label != "" {
						s = o.Label
					}
				}
			}
		}
		if a.Choice.Notes != "" {
			s += " (notes: " + a.Choice.Notes + ")"
		}
		return truncate(s, 500)
	case a.Approval != nil:
		return *a.Approval
	}
	return ""
}

// ErrNoPromptQueue is an engine without a prompt queue (404 on /v1/prompts).
var ErrNoPromptQueue = errors.New("the engine has no prompt queue (it predates dagger/dagger#15488)")

// ErrPromptQueueRefused is a session that did not opt in to the prompt queue
// (403): it was opened without --prompt-queue, which only counts when a
// session opens.
var ErrPromptQueueRefused = errors.New("the session did not opt in to the prompt queue (it was opened without --prompt-queue)")

// PromptAnswerError is the engine refusing an answer.
type PromptAnswerError struct {
	Status  int // 400: not an answer (it stays pending); 404: no such prompt; 409: already answered or canceled
	Message string
}

func (e *PromptAnswerError) Error() string {
	return fmt.Sprintf("engine: %d %s: %s", e.Status, http.StatusText(e.Status), e.Message)
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) promptRequest(ctx context.Context, method, path, accept string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.Token, "")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	return c.httpClient().Do(req)
}

// queueStatusError maps the statuses of GET /v1/prompts that say the queue
// is not there for this session.
func queueStatusError(resp *http.Response) error {
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return ErrNoPromptQueue
	case http.StatusForbidden:
		return ErrPromptQueueRefused
	}
	return fmt.Errorf("GET /v1/prompts: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
}

// Prompts lists the session's pending prompts, oldest first.
func (c *Client) Prompts(ctx context.Context) ([]Prompt, error) {
	resp, err := c.promptRequest(ctx, http.MethodGet, "/v1/prompts", "application/json", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, queueStatusError(resp)
	}
	var out struct {
		Prompts []Prompt `json:"prompts"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("GET /v1/prompts: %w", err)
	}
	return out.Prompts, nil
}

// PromptStream follows the session's prompt events until ctx ends or the
// stream does: opened runs once the engine has subscribed (every prompt
// queued from then on is sent), then event for each "added" or "removed".
// It returns ErrNoPromptQueue or ErrPromptQueueRefused if the queue is not
// there, and otherwise why the stream ended.
func (c *Client) PromptStream(ctx context.Context, opened func(), event func(name string, data []byte)) error {
	resp, err := c.promptRequest(ctx, http.MethodGet, "/v1/prompts", "text/event-stream", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return queueStatusError(resp)
	}
	if opened != nil {
		opened()
	}
	return readSSE(resp.Body, event)
}

// readSSE calls event for each event of an SSE stream until it ends.
func readSSE(r io.Reader, event func(name string, data []byte)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	name := ""
	var data bytes.Buffer
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if data.Len() > 0 || name != "" {
				event(name, bytes.TrimSuffix(data.Bytes(), []byte("\n")))
			}
			name = ""
			data.Reset()
		case strings.HasPrefix(line, ":"):
			// a keep-alive
		case strings.HasPrefix(line, "event:"):
			name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			data.WriteByte('\n')
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// AnswerPrompt answers prompt id. The engine's refusals are
// *PromptAnswerError.
func (c *Client) AnswerPrompt(ctx context.Context, id string, a PromptAnswer) error {
	body, err := json.Marshal(a)
	if err != nil {
		return err
	}
	resp, err := c.promptRequest(ctx, http.MethodPost, "/v1/prompts/"+url.PathEscape(id), "", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK {
		return nil
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusForbidden {
		return ErrPromptQueueRefused
	}
	return &PromptAnswerError{Status: resp.StatusCode, Message: strings.TrimSpace(string(msg))}
}
