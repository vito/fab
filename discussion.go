package fab

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Resolve paths against current objects, not against a copy of notes made
// when the conversation ran. A TASK and its execution share a single path.
type discussionLink struct {
	Turn       int      `json:"turn"`
	Path       string   `json:"path"`
	Kind       string   `json:"kind"`
	Workstream bool     `json:"workstream"`
	Relation   string   `json:"relation"`
	Mentions   []string `json:"mentions,omitempty"` // actual spellings, including former paths
}

// Scope moves reserve the old ids for historical mentions. Resolve them
// for navigation in both directions without rewriting the conversation.
type formerPaths map[string]string

func (s *Store) formerPaths(ctx context.Context) (formerPaths, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT old,id FROM former_paths`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	paths := formerPaths{}
	for rows.Next() {
		var old, id string
		if err := rows.Scan(&old, &id); err != nil {
			return nil, err
		}
		paths[old] = id
	}
	return paths, rows.Err()
}

func (paths formerPaths) current(path string) string {
	if id := paths[path]; id != "" {
		return id
	}
	return path
}

func (s *Store) related(ctx context.Context, t thread, ps []proposal) ([]discussionLink, error) {
	paths, err := s.formerPaths(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT n.id,n.kind,w.id IS NOT NULL FROM notes n LEFT JOIN workstreams w ON n.id=w.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	objects := map[string]discussionLink{}
	for rows.Next() {
		var link discussionLink
		if err := rows.Scan(&link.Path, &link.Kind, &link.Workstream); err != nil {
			return nil, err
		}
		objects[link.Path] = link
		for _, path := range Ancestors(link.Path) {
			if _, ok := objects[path]; !ok && path != "" {
				objects[path] = discussionLink{Path: path, Kind: "scope"}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []discussionLink{}
	for _, x := range t {
		refs := x.references(paths, ps, true)
		for path, ref := range refs {
			if link, ok := objects[path]; ok {
				link.Turn, link.Relation, link.Mentions = x.Number, ref.relation, ref.mentions
				out = append(out, link)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b discussionLink) int {
		if a.Turn != b.Turn {
			return a.Turn - b.Turn
		}
		return strings.Compare(a.Path, b.Path)
	})
	return out, nil
}

type speech struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// Relationships and recall share this chronological projection. A mailbox
// receipt isn't dialogue, and USER alone can mean a tool result.
func (x turn) dialogue() []speech {
	parts := []speech{{"user", x.Input}}
	for _, msg := range x.Output {
		kind := "chief"
		switch {
		case msg.Role == "USER" && msg.SendState == "confirmed":
			kind = "user"
		case msg.Role != "ASSISTANT":
			continue
		}
		for _, b := range searchBlocks(msg) {
			if b.Kind == "TEXT" && b.Text != "" {
				parts = append(parts, speech{kind, b.Text})
			}
		}
	}
	return parts
}

// Match whole paths, not prefixes, URLs, or ordinary single words. A
// single-segment name needs a leading slash, as in a sent Discuss draft.
// Consume URLs whole, including query strings, instead of recognizing
// paths in them. Only the second alternative can be a mention.
var pathToken = regexp.MustCompile(`(?:[a-zA-Z][\w+.-]*:)?//\S+|([\pL\pN/._~-]+)`)

// Keep positions in the original source for Discussions and recall. A
// fenced sample isn't prose; inline code, often used for ids, is.
func mentions(text string, visit func(token string, pos int)) {
	fence := ""
	offset := 0
	for line := range strings.SplitAfterSeq(text, "\n") {
		start := offset
		offset += len(line)
		trim := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trim, fence) && strings.Trim(trim, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			fence = trim[:len(trim)-len(strings.TrimLeft(trim, trim[:1]))]
			continue
		}
		if !strings.Contains(line, "/") {
			continue
		}
		for _, span := range pathToken.FindAllStringSubmatchIndex(line, -1) {
			if span[2] < 0 {
				continue
			}
			raw := line[span[2]:span[3]]
			token := strings.TrimRight(raw, ".")
			pos := span[2]
			for len(token) > 2 && (token[0] == '_' || token[0] == '~') && token[0] == token[len(token)-1] {
				token = token[1 : len(token)-1]
				pos++
			}
			if strings.Contains(token, "/") && ValidPath(strings.TrimPrefix(token, "/")) == nil {
				visit(token, start+pos)
			}
		}
	}
}

// Keep the first prose location even if a call supplies a stronger relation.
// With no mention, the zero location is the start of the owner's input.
type discussionRef struct {
	relation string
	mentions []string
	part     speech
	base     int // characters before this part of the turn
	pos, end int // byte offsets within part.Text
}

func (x turn) references(paths formerPaths, ps []proposal, actions bool) map[string]discussionRef {
	refs := map[string]discussionRef{}
	base := 0
	for _, part := range x.dialogue() {
		text := part.Text
		mentions(text, func(token string, pos int) {
			path := paths.current(strings.TrimPrefix(token, "/"))
			ref, seen := refs[path]
			if !seen {
				ref = discussionRef{relation: "Mentioned", part: part, base: base, pos: pos, end: pos + len(token)}
			}
			if !slices.Contains(ref.mentions, token) {
				ref.mentions = append(ref.mentions, token)
				refs[path] = ref
			}
		})
		base += utf8.RuneCountInString(text)
	}
	for _, p := range ps {
		if p.State == "accepted" && slices.Contains(p.Turns, x.Number) {
			path := paths.current(p.Note.ID)
			ref := refs[path]
			ref.relation = "Accepted proposal"
			refs[path] = ref
		}
	}
	if !actions {
		return refs
	}
	// Only successful calls from this turn. Use the receipt for starts:
	// the server may have chosen the path, including a collision suffix.
	calls := map[string]MessageBlock{}
	for _, msg := range x.Output {
		for _, b := range msg.Blocks {
			if b.CallID == "" {
				continue
			}
			if b.Kind == "TOOL_CALL" && msg.Role == "ASSISTANT" {
				calls[b.CallID] = b
				continue
			}
			if b.Kind != "TOOL_RESULT" || msg.Role != "USER" {
				continue
			}
			call := calls[b.CallID]
			delete(calls, b.CallID)
			if b.Errored {
				continue
			}
			path, relation := call.reference(b.Text)
			path = paths.current(path)
			ref := refs[path]
			if path != "" && ref.relation != "Accepted proposal" && (relation != "Inspected" || ref.relation == "" || ref.relation == "Mentioned") {
				ref.relation = relation
				refs[path] = ref
			}
		}
	}
	return refs
}

func (b MessageBlock) reference(receipt string) (string, string) {
	args := b.Arguments
	var quoted string
	if json.Unmarshal(args, &quoted) == nil {
		args = []byte(quoted)
	}
	var a struct{ ID, Workstream, Scope, Under, Prompt string }
	_ = json.Unmarshal(args, &a)
	clean := func(s string) string { return strings.Trim(strings.TrimSpace(s), "/") }
	switch b.ToolName {
	case "startWorkstream":
		if rest, ok := strings.CutPrefix(receipt, "started "); ok {
			if id, _, ok := strings.Cut(rest, ":"); ok && ValidPath(id) == nil {
				return id, "Started workstream"
			}
		}
	case "writeNote":
		return clean(a.ID), "Wrote note"
	case "answerNote":
		return clean(a.ID), "Answered question"
	case "answerQuestion", "answerPrompt":
		// Only the workstream is a navigation target. Never index a
		// prompt's private id, question, answer or receipt.
		id, relation := a.ID, "Answered question"
		if b.ToolName == "answerPrompt" {
			id, relation = a.Prompt, "Answered prompt"
		}
		if ws, key, ok := strings.Cut(id, ":"); ok && key != "" {
			return clean(ws), relation
		}
	case "readNote", "note", "workstream":
		return clean(a.ID), "Inspected"
	case "events", "report", "gate", "prompts":
		return clean(a.Workstream), "Inspected"
	case "brief", "notes", "ready", "needs":
		return clean(a.Scope), "Inspected"
	case "scopes":
		return clean(a.Under), "Inspected"
	case "steer":
		return clean(a.Workstream), "Steered workstream"
	case "tick":
		return clean(a.Workstream), "Ticked workstream"
	}
	return "", ""
}
