package fab

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Match the first turn of an accepted creation, never a mention or a
// subsequent edit. Check the note instance as paths can be reused after
// deletion. Resolve moves and require the conversation still to exist.
// An empty path fetches the whole Scopes projection in one query.
func (s *server) origins(r *http.Request, path string, notes map[string]Note) (map[string]string, error) {
	if r.Header.Get("X-Fab-Client") == "chief" {
		return nil, nil
	}
	rows, err := s.st.db.QueryContext(r.Context(), `SELECT coalesce(f.id,p.target), p.record ->> '$.note.createdAt', t.id, t.turn
		FROM conversation_proposals p LEFT JOIN former_paths f ON f.old=p.target
		JOIN conversation_turns t ON t.id=p.conversation AND t.turn=p.record ->> '$.turns[0]'
		WHERE (?1='' OR coalesce(f.id,p.target)=?1) AND NOT p.pending
		AND p.record ->> '$.state'='accepted' AND p.record ->> '$.operation' IS NULL
		AND p.record ->> '$.note.rev'=1 AND p.record ->> '$.base' IS NULL`, path)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	links := map[string]string{}
	for rows.Next() {
		var id, created string
		var t turn
		if err := rows.Scan(&id, &created, &t.ID, &t.Number); err != nil {
			return nil, err
		}
		if n, ok := notes[id]; ok && n.CreatedAt.Format(time.RFC3339Nano) == created {
			links[id] = t.source()
		}
	}
	return links, rows.Err()
}

// Resolve paths against current objects, not against a copy of notes made
// when the conversation ran. A TASK and its execution share a single path.
type discussionLink struct {
	Turn     int      `json:"turn"`
	Path     string   `json:"path"`
	Kind     string   `json:"kind"`
	Phase    string   `json:"phase,omitempty"` // its workstream's, if it has one
	Relation string   `json:"relation"`
	Mentions []string `json:"mentions,omitempty"` // actual spellings, including former paths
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

func (s *Store) discussion(ctx context.Context, t thread, ps []proposal) (*threadDetail, error) {
	paths, err := s.formerPaths(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT n.id,n.kind,coalesce(w.phase,'') FROM notes n LEFT JOIN workstreams w ON n.id=w.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	objects := map[string]discussionLink{}
	for rows.Next() {
		var link discussionLink
		if err := rows.Scan(&link.Path, &link.Kind, &link.Phase); err != nil {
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
	d := t.project(paths, objects, ps)
	return &d, nil
}

func (x turn) related(paths formerPaths, objects map[string]discussionLink, ps []proposal, calls []*toolCall) []discussionLink {
	var out []discussionLink
	for path, ref := range x.references(paths, ps, calls) {
		if link, ok := objects[path]; ok {
			link.Turn, link.Relation, link.Mentions = x.Number, ref.relation, ref.mentions
			out = append(out, link)
		}
	}
	slices.SortFunc(out, func(a, b discussionLink) int { return strings.Compare(a.Path, b.Path) })
	return out
}

type speech struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// opener is what started the turn: the owner, or an event from fab.
func (x turn) opener() speech {
	if x.Event != nil {
		return speech{"fab", x.Input}
	}
	return speech{"user", x.Input}
}

// Relationships and recall share this chronological projection. A mailbox
// receipt isn't dialogue, and USER alone can mean a tool result.
func (x turn) dialogue() []speech {
	parts := []speech{x.opener()}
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

func (x turn) references(paths formerPaths, ps []proposal, calls []*toolCall) map[string]discussionRef {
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
	for _, p := range ps {
		if p.State == "sent" && slices.Contains(p.Turns, x.Number) {
			path := paths.current(p.Steer.Workstream)
			ref := refs[path]
			ref.relation = "Steered workstream"
			refs[path] = ref
		}
	}
	for _, call := range calls {
		path, relation := call.Path, call.Verb
		if call.Read != "" {
			relation = "Inspected"
		}
		ref := refs[path]
		if path != "" && ref.relation != "Accepted proposal" && (relation != "Inspected" || ref.relation == "" || ref.relation == "Mentioned") {
			ref.relation = relation
			refs[path] = ref
		}
	}
	return refs
}

// Only a confirmed call gets display metadata. Target is the kind of
// link, not the kind of object: a TASK and its workstream share a path.
type toolActivity struct {
	Proposal string `json:"proposal,omitempty"` // current version of the draft this call wrote
	Revised  bool   `json:"revised,omitempty"`  // the draft already existed
	Verb     string `json:"verb,omitempty"`
	Path     string `json:"path,omitempty"`
	Target   string `json:"target,omitempty"`
	Read     string `json:"read,omitempty"` // one unit per successful query

	// Asked the owner to answer the QUESTION at Path here: "presented" or
	// "recorded". Later means the live form has since moved further down.
	Question string `json:"question,omitempty"`
	Later    bool   `json:"later,omitempty"`
}

type toolCall struct {
	block     *MessageBlock
	results   []*MessageBlock
	ambiguous bool
	private   bool
	toolActivity
}

// Pair in this turn only. Keep call order, even if parallel results come
// back in reverse. Don't promote ambiguous results or partial failures.
func (x turn) calls(paths formerPaths) []*toolCall {
	var calls []*toolCall
	latest := map[string]*toolCall{}
	for _, msg := range x.Output {
		for i := range msg.Blocks {
			b := &msg.Blocks[i]
			switch {
			case msg.Role == "ASSISTANT" && b.Kind == "TOOL_CALL":
				c := &toolCall{block: b, private: b.ToolName == "answerPrompt"}
				if prev := latest[b.CallID]; prev != nil && len(prev.results) == 0 {
					// Two outstanding calls share a key. A receipt could
					// belong to either, including a private prompt.
					c.ambiguous = true
					c.private = c.private || prev.private
				}
				calls = append(calls, c)
				latest[b.CallID] = c
			case msg.Role == "USER" && b.Kind == "TOOL_RESULT":
				if c := latest[b.CallID]; c != nil {
					c.results = append(c.results, b)
				}
			}
		}
	}
	for _, c := range calls {
		if c.ambiguous || c.block.CallID == "" || len(c.results) != 1 || c.results[0].Errored {
			continue
		}
		c.toolActivity = c.block.reference(c.results[0].Text)
		c.Path = paths.current(c.Path)
	}
	return calls
}

// Join only confirmed receipts to stored drafts. A proposal can outlive
// the call checkpoint; leave unmatched versions to the turn fallback.
func placeProposals(turn int, calls []*toolCall, ps []proposal) {
	anchors := map[string]toolActivity{}
	for _, p := range ps {
		if p.Operation == "deletion" || len(p.Turns) == 0 {
			continue
		}
		for i, version := range p.receipts {
			anchors[version] = toolActivity{Proposal: p.Version, Revised: i > 0}
		}
		if p.Turns[len(p.Turns)-1] != turn {
			continue
		}
		key := p.ChiefAnchor
		if key == "" {
			key = p.AcceptedFrom
		}
		if key == "" {
			key = p.Version
		}
		if _, ok := anchors[key]; !ok {
			// Withdrawn, or from before versions were kept.
			anchors[key] = toolActivity{Proposal: p.Version, Revised: len(p.Turns) > 1}
		}
	}
	for _, c := range calls {
		if c.ambiguous || c.block.CallID == "" || len(c.results) != 1 || c.results[0].Errored {
			continue
		}
		switch c.block.ToolName {
		case "proposeNote", "proposeNoteMove", "editNoteProposal", "withdrawNoteProposal", "moveNoteProposal",
			"proposeSteer", "withdrawSteerProposal":
			const marker = " · version "
			receipt := c.results[0].Text
			if i := strings.LastIndex(receipt, marker); i >= 0 {
				key, _, _ := strings.Cut(receipt[i+len(marker):], ". Reread")
				if a, ok := anchors[strings.TrimSpace(key)]; ok {
					c.block.Activity = &a
					delete(anchors, strings.TrimSpace(key))
				}
			}
		}
	}
}

// Give each question one live form, at the last place that asked for an
// answer: a presentation, a direct write or a proposal the owner saved.
// Reads, mentions and later revisions are references, not requests.
// Call once per turn, in order, after placing its proposals.
func placeQuestions(turn int, paths formerPaths, calls []*toolCall, ps []proposal, live map[string]*toolActivity) {
	supersede := func(path string) {
		if a := live[path]; a != nil {
			a.Later = true
			delete(live, path)
		}
	}
	saved := map[string]string{}
	for _, p := range ps {
		if p.State == "accepted" && p.Operation == "" && p.Note.Kind == "QUESTION" && len(p.Turns) > 0 && p.Turns[len(p.Turns)-1] == turn {
			saved[p.Version] = paths.current(p.Note.ID)
			supersede(saved[p.Version])
		}
	}
	for _, c := range calls {
		a := c.block.Activity
		if a == nil {
			continue
		}
		if path, ok := saved[a.Proposal]; ok {
			supersede(path)
		}
		if a.Question != "" {
			supersede(a.Path)
			live[a.Path] = a
		}
	}
}

// Called only on the display copy. Activity search uses this same copy.
func (c *toolCall) display(objects map[string]discussionLink) {
	if c.private {
		c.block.Arguments = nil
		for _, result := range c.results {
			result.Text = ""
		}
	}
	link, ok := objects[c.Path]
	if !ok || link.Kind == "scope" {
		c.Question = "" // deleted since: nothing here to answer
	}
	if c.Read != "" {
		a := toolActivity{Read: c.Read}
		if c.Question != "" {
			a.Path, a.Question = c.Path, c.Question
		}
		c.block.Activity = &a
	} else if c.Verb != "" && ValidPath(c.Path) == nil {
		a := c.toolActivity
		if !ok || link.Kind == "scope" || (a.Target == "workstream" && link.Phase == "") {
			a.Target = "" // keep the history, not a dead link
		}
		c.block.Activity = &a
	}
}

// Trust the receipts, not the arguments: the tool checks that a presented
// question is open, and only a first revision records a new one.
var (
	presentedQuestion = regexp.MustCompile(`^presented (\S+) \(rev \d+\)`)
	recordedQuestion  = regexp.MustCompile(`^noted \S+ \(rev 1\): QUESTION OPEN`)
)

func (b MessageBlock) reference(receipt string) toolActivity {
	args := b.Arguments
	var quoted string
	if json.Unmarshal(args, &quoted) == nil {
		args = []byte(quoted)
	}
	var a struct {
		ID, Workstream, Scope, Under, Prompt string
		Workstreams                          []string
	}
	_ = json.Unmarshal(args, &a)
	clean := func(s string) string { return strings.Trim(strings.TrimSpace(s), "/") }
	switch b.ToolName {
	case "startWorkstream":
		if rest, ok := strings.CutPrefix(receipt, "started "); ok {
			if id, _, ok := strings.Cut(rest, ":"); ok && ValidPath(id) == nil {
				return toolActivity{Verb: "Started workstream", Path: id, Target: "workstream"}
			}
		}
	case "presentQuestion":
		if m := presentedQuestion.FindStringSubmatch(receipt); m != nil && ValidPath(m[1]) == nil {
			return toolActivity{Read: "question", Path: m[1], Question: "presented"}
		}
	case "writeNote":
		act := toolActivity{Verb: "Wrote note", Path: clean(a.ID), Target: "note"}
		if recordedQuestion.MatchString(receipt) {
			act.Question = "recorded"
		}
		return act
	case "answerNote":
		return toolActivity{Verb: "Answered question", Path: clean(a.ID), Target: "note"}
	case "answerQuestion", "answerPrompt":
		// Only the workstream is a navigation target. Never index a
		// prompt's private id, question, answer or receipt.
		id, relation := a.ID, "Answered question"
		if b.ToolName == "answerPrompt" {
			id, relation = a.Prompt, "Answered prompt"
		}
		if ws, key, ok := strings.Cut(id, ":"); ok && key != "" {
			return toolActivity{Verb: relation, Path: clean(ws), Target: "workstream"}
		}
	case "watch":
		// One that has already ended registers nothing.
		if strings.HasPrefix(receipt, "watching ") {
			return toolActivity{Verb: "Watching workstream", Path: clean(a.Workstream), Target: "workstream"}
		}
		return toolActivity{Read: "workstream", Path: clean(a.Workstream)}
	case "unwatch":
		return toolActivity{Verb: "Stopped watching workstream", Path: clean(a.Workstream), Target: "workstream"}
	case "steer":
		return toolActivity{Verb: "Steered workstream", Path: clean(a.Workstream), Target: "workstream"}
	case "notify":
		if len(a.Workstreams) == 1 { // one call links to one place
			return toolActivity{Verb: "Notified workstream", Path: clean(a.Workstreams[0]), Target: "workstream"}
		}
	case "tick":
		return toolActivity{Verb: "Ticked workstream", Path: clean(a.Workstream), Target: "workstream"}
	case "readNote", "note":
		return toolActivity{Read: "note", Path: clean(a.ID)}
	case "workstream":
		return toolActivity{Read: "workstream", Path: clean(a.ID)}
	case "events":
		return toolActivity{Read: "event page", Path: clean(a.Workstream)}
	case "report", "gate":
		return toolActivity{Read: b.ToolName + " check", Path: clean(a.Workstream)}
	case "prompts":
		return toolActivity{Read: "prompt list", Path: clean(a.Workstream)}
	case "brief":
		return toolActivity{Read: "brief", Path: clean(a.Scope)}
	case "notes":
		return toolActivity{Read: "note list", Path: clean(a.Scope)}
	case "ready", "needs":
		return toolActivity{Read: b.ToolName + " list", Path: clean(a.Scope)}
	case "scopes":
		return toolActivity{Read: "scope list", Path: clean(a.Under)}
	case "workstreams":
		return toolActivity{Read: "workstream list"}
	}
	return toolActivity{}
}
