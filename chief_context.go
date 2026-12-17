package fab

import (
	"fmt"
	"reflect"
	"slices"
)

// Dagger omits origins on plain client prompts. Carry the send's position
// in a separate block so even a verbatim withPrompt summary cannot confirm
// an outstanding send. Store the envelope before dispatch, like the text.
func newFollowup(x turn, text string, after int) followup {
	return followup{Text: text, After: after, Header: fmt.Sprintf("Owner follow-up %d.%d:\n", x.Number, len(x.Followups)+1)}
}

// Reverse imageBlocks in factory/chief.dang only for complete, known
// private image groups. Never take a file ID or inline bytes from the LLM.
func restoreImages(raw engineMessage, msg AgentMessage, seed []AgentMessage) AgentMessage {
	for _, m := range seed {
		n := len(raw.Content) - 2*len(m.Images)
		if len(m.Images) == 0 || n < 1 || n+len(m.Images) != len(msg.Blocks) {
			continue
		}
		match := true
		for j, img := range m.Images {
			label := fmt.Sprintf("Private image %d (%s; do not publish): %s", j+1, img.ID, img.Caption)
			if raw.Content[n+2*j].Text != label || raw.Content[n+2*j+1].Kind != "IMAGE" {
				match = false
				break
			}
		}
		if match {
			msg.Images = m.Images
			msg.Blocks = msg.Blocks[:n]
			msg.Text = msg.Blocks[0].Text
			break
		}
	}
	return msg
}

func sameContent(a, b AgentMessage) bool {
	return a.Role == b.Role && slices.Equal(a.Images, b.Images) && reflect.DeepEqual(a.Blocks, b.Blocks)
}

func (c *engineTurn) replacement() []AgentMessage { return c.snapshot }

// The conversation is evidence of two different things. The entire
// resulting non-system history is the next model context. Only new replies,
// actions and confirmed mailbox deliveries are transcript entries. Keep
// prior observations even if a continuation erased them from the agent.
func (c *engineTurn) project(messages []engineMessage, sends []followup) ([]AgentMessage, error) {
	seed := c.seed
	model, sources := modelMessages(messages, seed)
	// A truncated read of the seed is not a new reply.
	if len(model) < len(seed) && slices.EqualFunc(model, seed[:len(model)], sameContent) {
		return nil, fmt.Errorf("incomplete chief history")
	}
	start := 0
	if len(model) >= len(seed) && slices.EqualFunc(model[:len(seed)], seed, sameContent) {
		start = len(seed)
	}
	matched := matchFollowups(sources[start:], sends)
	rewritten := start == 0
	var visible []AgentMessage
	for i, msg := range model[start:] {
		if msg.Role == "USER" && msg.Blocks[0].Kind == "TEXT" {
			j, ok := matched[i]
			if !ok || start == 0 && sends[j].Header == "" && sources[start+i].Origin.Ref == "" {
				// A replacement can include old assistant messages, calls
				// and even the current input. Don't publish that prefix.
				if start == 0 {
					visible = nil
				}
				rewritten = true
				continue
			}
			msg = textMessage("USER", sends[j].Text)
			msg.Ref, msg.SendState, msg.SendIndex = sends[j].Ref, "confirmed", j+1
			if ref := sources[start+i].Origin.Ref; ref != "" {
				msg.Ref = ref
			}
		}
		visible = append(visible, msg)
	}
	c.snapshot = nil
	if !rewritten {
		if len(visible) >= len(c.previous) && slices.EqualFunc(c.previous, visible[:len(c.previous)], sameContent) {
			return visible, nil
		}
		if len(visible) < len(c.previous) && slices.EqualFunc(visible, c.previous[:len(visible)], sameContent) {
			return nil, fmt.Errorf("incomplete chief output")
		}
	}
	c.snapshot = model
	// A rewrite can retain a subset of the activity already on record.
	// Consume those entries in order; append only the new tail. This also
	// makes re-reading the same snapshot on recovery idempotent.
	for _, old := range c.previous {
		if len(visible) > 0 && reflect.DeepEqual(old, visible[0]) {
			visible = visible[1:]
		}
	}
	return append(c.previous, visible...), nil
}
