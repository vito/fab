package fab

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Scopes. A note's id is a path, and its scope is the path's parent: the
// note fab/intake/repo-discovery lives in scope fab/intake. Roots are
// products or initiatives (fab, dagger), not repos. A path with no note is
// just a namespace. A workstream IS the TASK note at its path: its id is
// that path (fab/notes/dogfood), and fab attaches its execution there.
//
// Nothing about blocking is written to the notes a workstream owns: what
// waits on what is derived (NoteIndex) from the latest revision of every
// note, each time it is asked for.

// segmentRE is one segment of a note or workstream path: lowercase letters
// and digits, runs joined by single dots, dashes or underscores. It keeps
// paths safe in git refs (fab/<path>/<n>-<slug>), URLs and file names.
var segmentRE = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*$`)

// branchSegmentRE is a segment a workstream path may not have: its
// branches are fab/<path>/<n>-<slug>, and git can't hold both a ref and
// refs under it, so a child workstream named like a parent's branch
// ("1-core") would clash with it. Any other child is safe.
var branchSegmentRE = regexp.MustCompile(`^[0-9]+-`)

// ValidPath reports why p is not a path of notes ("" if it is).
func ValidPath(p string) error {
	if p == "" {
		return fmt.Errorf("the path is empty")
	}
	for _, seg := range strings.Split(p, "/") {
		if !segmentRE.MatchString(seg) {
			return fmt.Errorf("%q: segment %q is not lowercase letters and digits joined by '-', '_' or '.'", p, seg)
		}
	}
	return nil
}

// ValidWorkstreamPath is ValidPath for a workstream, whose segments also
// may not look like one of its branches' (<n>-<slug>).
func ValidWorkstreamPath(p string) error {
	if err := ValidPath(p); err != nil {
		return err
	}
	for _, seg := range strings.Split(p, "/") {
		if branchSegmentRE.MatchString(seg) {
			return fmt.Errorf("%q: segment %q looks like a branch's (<n>-<slug>), which would clash with a parent workstream's branches", p, seg)
		}
	}
	return nil
}

// ScopeOf is the scope a note lives in: its id's parent path ("" for a
// note at the root).
func ScopeOf(id string) string {
	if i := strings.LastIndex(id, "/"); i >= 0 {
		return id[:i]
	}
	return ""
}

// InScope reports whether id is scope or under it. Everything is in the
// root scope, "".
func InScope(id, scope string) bool {
	return scope == "" || id == scope || strings.HasPrefix(id, scope+"/")
}

// Ancestors are p's strict ancestors, nearest first: fab/a/b → fab/a, fab.
func Ancestors(p string) []string {
	var out []string
	for s := ScopeOf(p); s != ""; s = ScopeOf(s) {
		out = append(out, s)
	}
	return out
}

// wsFile is a workstream's name on disk (its session's json and log, its
// reports and attachments): a path's slashes as "~", which no segment
// has. Ids from before paths have no slash, so their files keep their names.
func wsFile(ws string) string { return strings.ReplaceAll(ws, "/", "~") }

// validWSName reports whether ws can name a workstream's files: every
// segment a plain file name (no "..", nothing hidden).
func validWSName(ws string) bool {
	for _, seg := range strings.Split(ws, "/") {
		if !validReportName(seg) || strings.Contains(seg, "~") {
			return false
		}
	}
	return true
}

// wsFromFile is wsFile's inverse.
func wsFromFile(name string) string { return strings.ReplaceAll(name, "~", "/") }

// Leverage weights: what a waiting thing weighs, from runtime facts, not
// from anyone's claim of priority. They are the one place the ranking of
// Needs-you is defined (see NoteIndex.Leverage).
const (
	// WeightIdleWorkstream is an open TASK that is a workstream with a
	// live agent idle and waiting: someone is sitting on it right now.
	WeightIdleWorkstream = 3
	// WeightTask is any other open TASK.
	WeightTask = 1
	// WeightQuestion is a QUESTION blocked on another one (a follow-on):
	// its own leverage counts too, since what waits on it waits on this.
	WeightQuestion = 1
)

// NoteIndex is the derived index of what blocks what, built from the latest
// revision of every note and the runtime state of the workstreams. Its
// edges are never written anywhere: a workstream's TASK note is never
// rewritten for them.
//
// An edge blocker → blocked exists while the blocker is unresolved (an
// open QUESTION, an open TASK) and the blocked note is open:
//   - implied: an open QUESTION with blocking: true blocks the nearest
//     TASK enclosing it by path (its scope's, or the closest ancestor's);
//   - explicit: a note's blockedBy, for dependencies across scopes.
type NoteIndex struct {
	Notes map[string]Note
	// WS are the workstreams, by id (path).
	WS map[string]Workstream
	// Idle are workstreams with a live agent idle and waiting (see
	// idleWorkstreams).
	Idle map[string]bool
	// blocks: blocker → what it blocks directly; blockers: the reverse.
	blocks, blockers map[string][]string
	// underway are the paths with an open TASK or a live workstream (one
	// neither done nor failed) strictly under them, which doesn't wait on
	// them: umbrellas, not work to start (Ready).
	underway map[string]bool
}

// open reports whether a note still asks for work or an answer.
func (n Note) open() bool {
	return !knowledge(n.Kind) && n.Status != "DONE" && n.Status != "DROPPED"
}

// unresolved reports whether n still holds up what waits on it: an open
// question, or an open task. Knowledge never blocks.
func (n Note) unresolved() bool {
	switch n.Kind {
	case "QUESTION":
		return n.NeedsAnswer()
	case "TASK":
		return n.open()
	}
	return false
}

// BuildNoteIndex derives the index from notes, workstreams and agents.
func BuildNoteIndex(notes []Note, wss []Workstream, agents []AgentRow) *NoteIndex {
	x := &NoteIndex{Notes: map[string]Note{}, WS: map[string]Workstream{}, blocks: map[string][]string{}, blockers: map[string][]string{}, underway: map[string]bool{}}
	for _, n := range notes {
		x.Notes[n.ID] = n
	}
	for _, w := range wss {
		x.WS[w.ID] = w
	}
	x.Idle = idleWorkstreams(agents)
	edge := func(from, to string) {
		if from == to || slices.Contains(x.blocks[from], to) {
			return
		}
		x.blocks[from] = append(x.blocks[from], to)
		x.blockers[to] = append(x.blockers[to], from)
	}
	for _, n := range notes {
		if n.Kind == "QUESTION" && n.Blocking && n.unresolved() {
			if t, ok := x.EnclosingTask(n.ID); ok && t.open() {
				edge(n.ID, t.ID)
			}
		}
		if !n.open() {
			continue
		}
		for _, b := range n.BlockedBy {
			if bn, ok := x.Notes[b]; ok && bn.unresolved() {
				edge(b, n.ID)
			}
		}
	}
	for _, m := range []map[string][]string{x.blocks, x.blockers} {
		for _, ids := range m {
			slices.Sort(ids)
		}
	}
	// Work under a path makes it an umbrella, unless that work waits on
	// it (a follow-up like a/polish blockedBy a): then a is what to start.
	waiting := map[string]map[string]bool{}
	markAbove := func(id string) {
		for _, a := range Ancestors(id) {
			if waiting[a] == nil {
				waiting[a] = map[string]bool{}
				for _, m := range x.Waiting(a) {
					waiting[a][m] = true
				}
			}
			if !waiting[a][id] {
				x.underway[a] = true
			}
		}
	}
	for _, n := range notes {
		if n.Kind == "TASK" && n.open() {
			markAbove(n.ID)
		}
	}
	for _, w := range wss {
		if w.active() {
			markAbove(w.ID)
		}
	}
	return x
}

// idleWorkstreams are the workstreams with a live agent idle and waiting:
// one IDLE or WAITING_INPUT (its turn over, alive), while nothing of the
// workstream runs (no agent RUNNING, none a step waits on).
func idleWorkstreams(agents []AgentRow) map[string]bool {
	idle, busy := map[string]bool{}, map[string]bool{}
	for _, a := range agents {
		switch {
		case a.Waiting || a.State == "RUNNING":
			busy[a.WS] = true
		case a.State == "IDLE" || a.State == "WAITING_INPUT":
			idle[a.WS] = true
		}
	}
	for ws := range busy {
		delete(idle, ws)
	}
	return idle
}

// EnclosingTask is the nearest TASK note enclosing id by path (strictly
// above it): the work a question inside it holds up.
func (x *NoteIndex) EnclosingTask(id string) (Note, bool) {
	for _, s := range Ancestors(id) {
		if n, ok := x.Notes[s]; ok && n.Kind == "TASK" {
			return n, true
		}
	}
	return Note{}, false
}

// EnclosingWorkstream is the nearest workstream at or above id.
func (x *NoteIndex) EnclosingWorkstream(id string) (Workstream, bool) {
	if w, ok := x.WS[id]; ok {
		return w, true
	}
	for _, s := range Ancestors(id) {
		if w, ok := x.WS[s]; ok {
			return w, true
		}
	}
	return Workstream{}, false
}

// Blocks are what id holds up directly.
func (x *NoteIndex) Blocks(id string) []string { return nonNil(x.blocks[id]) }

// Blockers are what holds id up directly: it is BLOCKED while there are any.
func (x *NoteIndex) Blockers(id string) []string { return nonNil(x.blockers[id]) }

// BlockingQuestions are the open blocking questions inside this TASK.
// Neither explicit cross-scope dependencies nor subtasks' questions count.
func (x *NoteIndex) BlockingQuestions(task string) []string {
	var ids []string
	for _, id := range x.Blockers(task) {
		if n := x.Notes[id]; n.Kind == "QUESTION" && n.Blocking {
			if t, ok := x.EnclosingTask(id); ok && t.ID == task {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// Blocked reports whether id is held up (a TASK's BLOCKED, derived).
func (x *NoteIndex) Blocked(id string) bool { return len(x.blockers[id]) > 0 }

// Weight is what a note weighs when something blocks it: an open TASK whose
// workstream has an agent idle and waiting weighs WeightIdleWorkstream,
// any other open TASK WeightTask, a QUESTION WeightQuestion.
func (x *NoteIndex) Weight(id string) int {
	n, ok := x.Notes[id]
	switch {
	case !ok || !n.open():
		return 0
	case n.Kind == "TASK" && x.Idle[id] && x.WS[id].ID != "":
		return WeightIdleWorkstream
	case n.Kind == "TASK":
		return WeightTask
	case n.Kind == "QUESTION":
		return WeightQuestion
	}
	return 0
}

// Waiting is everything id holds up, transitively, each once, nearest
// first; id itself is never in it, even on a cycle.
func (x *NoteIndex) Waiting(id string) []string {
	return x.waiting(id, nil)
}

// For a single reader, also retain one shortest incoming edge per wait.
// Don't materialize the graph (or fetch every note) for list rows.
func (x *NoteIndex) waiting(id string, via map[string]string) []string {
	seen := map[string]bool{id: true}
	var out []string
	queue := []string{id}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range x.blocks[cur] {
			if !seen[next] {
				seen[next] = true
				if via != nil && cur != id {
					via[next] = cur
				}
				out = append(out, next)
				queue = append(queue, next)
			}
		}
	}
	return out
}

type dependency struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Blockers int    `json:"blockers"`
	Via      string `json:"via,omitempty"`
	ViaKind  string `json:"viaKind,omitempty"`
}

func (x *NoteIndex) dependencies(id string) (blockers, waiting []dependency) {
	row := func(path string) dependency {
		n := x.Notes[path]
		return dependency{ID: path, Kind: n.Kind, Title: titleSource(n), Blockers: len(x.Blockers(path))}
	}
	for _, path := range x.Blockers(id) {
		blockers = append(blockers, row(path))
	}
	via := map[string]string{}
	for _, path := range x.waiting(id, via) {
		d := row(path)
		d.Via = via[path]
		d.ViaKind = x.Notes[d.Via].Kind
		waiting = append(waiting, d)
	}
	return blockers, waiting
}

// Leverage is how much an answer to id unblocks: the sum of the weights
// of everything it holds up, transitively, each counted once:
//
//	leverage(q) = Σ weight(m) for every m reachable from q along blocks
//
// so a blocked QUESTION adds WeightQuestion plus what it holds up in turn
// (its own leverage), and a TASK adds its weight plus whatever waits on it
// (cross-scope blockedBy). Each note counts once however many paths reach
// it, and a cycle ends where it meets a note already counted.
func (x *NoteIndex) Leverage(id string) int {
	sum := 0
	for _, m := range x.Waiting(id) {
		sum += x.Weight(m)
	}
	return sum
}

// LeverageOnTask is the leverage of something that blocks the TASK task
// outright (a factory question or a prompt in its workstream's session):
// the task's own weight plus its leverage. (A prompt an agent asked holds
// that agent: its workstream weighs WeightIdleWorkstream; see Needs.)
func (x *NoteIndex) LeverageOnTask(task string) int {
	return x.Weight(task) + x.Leverage(task)
}

// ScopeLink describes a cross-scope blockedBy or context edge connecting an
// external workstream to a focused scope.
type ScopeLink struct {
	Kind      string `json:"kind"`                // "blockedBy" or "context"
	Direction string `json:"direction,omitempty"` // "outgoing" (scope -> ws) or "incoming" (ws -> scope)
	Source    string `json:"source,omitempty"`    // note carrying the edge
	Target    string `json:"target,omitempty"`    // target path named on the edge
}

// ScopeLinks returns the cross-scope workstreams linked to scope via one-hop
// blockedBy or context edges (both outgoing from notes in scope and incoming
// from external workstreams pointing at scope or a note in scope). Workstreams
// inside scope (InScope(wsID, scope)) are excluded: they are path members, not
// cross-scope links.
func (x *NoteIndex) ScopeLinks(scope string) map[string][]ScopeLink {
	scope = strings.Trim(scope, "/")
	if scope == "" || len(x.WS) == 0 {
		return nil
	}
	wsIDs := make([]string, 0, len(x.WS))
	for id := range x.WS {
		wsIDs = append(wsIDs, id)
	}
	slices.Sort(wsIDs)

	ownerWorkstream := func(id string) string {
		if _, ok := x.WS[id]; ok {
			return id
		}
		for _, anc := range Ancestors(id) {
			if _, ok := x.WS[anc]; ok {
				return anc
			}
		}
		return ""
	}

	targetWorkstreams := func(target string) []string {
		// When target is an ancestor of scope, never expand it into sibling
		// subtrees under that ancestor; only match target itself if it is a
		// workstream outside scope.
		if InScope(scope, target) {
			if _, ok := x.WS[target]; ok && !InScope(target, scope) {
				return []string{target}
			}
			return nil
		}
		var out []string
		hasAnyUnderTarget := false
		for _, wsID := range wsIDs {
			if InScope(wsID, target) {
				hasAnyUnderTarget = true
				if !InScope(wsID, scope) {
					out = append(out, wsID)
				}
			}
		}
		if hasAnyUnderTarget {
			return out
		}
		if owner := ownerWorkstream(target); owner != "" && !InScope(owner, scope) {
			return []string{owner}
		}
		return nil
	}

	noteIDs := make([]string, 0, len(x.Notes))
	for id := range x.Notes {
		noteIDs = append(noteIDs, id)
	}
	slices.Sort(noteIDs)

	links := map[string][]ScopeLink{}
	add := func(wsID string, l ScopeLink) {
		if wsID == "" || InScope(wsID, scope) {
			return
		}
		if !slices.Contains(links[wsID], l) {
			links[wsID] = append(links[wsID], l)
		}
	}

	for _, id := range noteIDs {
		n := x.Notes[id]
		if n.Status == "DROPPED" {
			if _, isWS := x.WS[n.ID]; !isWS {
				continue
			}
		}
		if InScope(n.ID, scope) {
			for _, target := range n.BlockedBy {
				for _, wsID := range targetWorkstreams(target) {
					add(wsID, ScopeLink{Kind: "blockedBy", Direction: "outgoing", Source: n.ID, Target: target})
				}
			}
			for _, target := range n.Context {
				for _, wsID := range targetWorkstreams(target) {
					add(wsID, ScopeLink{Kind: "context", Direction: "outgoing", Source: n.ID, Target: target})
				}
			}
		} else {
			wsID := ownerWorkstream(n.ID)
			if wsID == "" || InScope(wsID, scope) {
				continue
			}
			for _, target := range n.BlockedBy {
				if InScope(target, scope) {
					add(wsID, ScopeLink{Kind: "blockedBy", Direction: "incoming", Source: n.ID, Target: target})
				}
			}
			for _, target := range n.Context {
				if InScope(target, scope) {
					add(wsID, ScopeLink{Kind: "context", Direction: "incoming", Source: n.ID, Target: target})
				}
			}
		}
	}

	kindRank := func(k string) int {
		if k == "blockedBy" {
			return 0
		}
		return 1
	}
	dirRank := func(d string) int {
		if d == "outgoing" {
			return 0
		}
		return 1
	}
	for wsID := range links {
		slices.SortFunc(links[wsID], func(a, b ScopeLink) int {
			if c := cmp.Compare(kindRank(a.Kind), kindRank(b.Kind)); c != 0 {
				return c
			}
			if c := cmp.Compare(dirRank(a.Direction), dirRank(b.Direction)); c != 0 {
				return c
			}
			if c := cmp.Compare(a.Source, b.Source); c != 0 {
				return c
			}
			return cmp.Compare(a.Target, b.Target)
		})
	}
	return links
}

// NoteIndex builds the index from the ledger as it is now.
func (s *Store) NoteIndex(ctx context.Context) (*NoteIndex, error) {
	notes, err := s.Notes(ctx, NoteQuery{})
	if err != nil {
		return nil, err
	}
	wss, err := s.Workstreams(ctx)
	if err != nil {
		return nil, err
	}
	agents, err := s.Agents(ctx, "")
	if err != nil {
		return nil, err
	}
	return BuildNoteIndex(notes, wss, agents), nil
}

// NoteView is a note with what the index derives for it.
type NoteView struct {
	Note
	// AnsweredQuestion is populated for Memory from the preceding revision.
	AnsweredQuestion string `json:"answeredQuestion,omitempty"`
	// Scope is the scope it lives in (its id's parent).
	Scope string `json:"scope"`
	// Workstream marks the TASK note that is a workstream.
	Workstream bool `json:"workstream,omitempty"`
	// Ready marks startable TASKs, not an in-progress workstream.
	Ready bool `json:"ready,omitempty"`
	// Blocked: something unresolved holds it up (a TASK's BLOCKED).
	Blocked bool `json:"blocked,omitempty"`
	// BlockedOn are its unresolved blockers, direct.
	BlockedOn []string `json:"blockedOn"`
	// Blocks are what it holds up, direct.
	Blocks []string `json:"blocks"`
	// Leverage is how much its answer (or completion) unblocks.
	Leverage int `json:"leverage"`
}

// View is n with what x derives for it.
func (x *NoteIndex) View(n Note) NoteView {
	_, ws := x.WS[n.ID]
	return NoteView{Note: n, Scope: ScopeOf(n.ID), Workstream: ws && n.Kind == "TASK", Ready: x.Ready(n.ID), Blocked: x.Blocked(n.ID),
		BlockedOn: x.Blockers(n.ID), Blocks: x.Blocks(n.ID), Leverage: x.Leverage(n.ID)}
}

// Need is one thing waiting on the owner: a factory question, a QUESTION
// note, or a prompt queued in a workstream's session.
type Need struct {
	Kind string    `json:"kind"` // question | note | prompt
	ID   string    `json:"id"`
	WS   string    `json:"ws,omitempty"`
	At   time.Time `json:"at"`
	// Leverage is how much answering it unblocks (NoteIndex.Leverage); a
	// factory question or a prompt holds up its workstream outright.
	Leverage int `json:"leverage"`
	// Blocks are what it holds up directly; Waiting counts everything it
	// holds up, transitively; Idle are the workstreams in that with an
	// agent idle and waiting on it.
	Blocks   []string      `json:"blocks"`
	Waiting  int           `json:"waiting"`
	Idle     []string      `json:"idle"`
	Question *Question     `json:"question,omitempty"`
	Note     *NoteView     `json:"note,omitempty"`
	Prompt   *PromptRecord `json:"prompt,omitempty"`
}

func (w Workstream) active() bool {
	return w.Phase != "done" && w.Phase != "failed" && w.Phase != "abandoned"
}

// urgentQuestions walks the same edges as Waiting, backwards from active
// workstreams. Include explicit factory waits even if the blocking flag has
// since changed. Neither idle agents nor leverage establish a dependency.
func (x *NoteIndex) urgentQuestions() map[string]bool {
	urgent, seen := map[string]bool{}, map[string]bool{}
	var queue []string
	for id, w := range x.WS {
		if w.active() {
			queue = append(queue, id)
			queue = append(queue, w.WaitingOn...)
		}
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		if x.Notes[id].NeedsAnswer() {
			urgent[id] = true
		}
		queue = append(queue, x.blockers[id]...)
	}
	return urgent
}

// Needs separates active waits from other open questions, ranking each
// by leverage, highest first, then age, oldest first. Pending prompts and
// factory questions (including Retry on a failed build) are explicit waits.
func (x *NoteIndex) Needs(qs []Question, prompts []PromptRecord) (needs, other []Need) {
	urgent := x.urgentQuestions()
	needs, other = []Need{}, []Need{}
	// agentWaits: an agent sits waiting on this very need (a prompt it
	// asked), so its workstream weighs as one with an agent idle and
	// waiting, whatever the engine calls the agent's state meanwhile.
	onTask := func(nd Need, ws string, agentWaits bool) Need {
		nd.Blocks, nd.Idle = []string{}, []string{}
		if t, ok := x.Notes[ws]; ok && t.open() {
			nd.Blocks = []string{ws}
			nd.Leverage = x.LeverageOnTask(ws)
			waiting := append([]string{ws}, x.Waiting(ws)...)
			nd.Waiting = len(waiting)
			nd.Idle = x.idleIn(waiting)
			if agentWaits && x.Weight(ws) != WeightIdleWorkstream {
				nd.Leverage += WeightIdleWorkstream - x.Weight(ws)
				nd.Idle = append([]string{ws}, nd.Idle...)
			}
		}
		return nd
	}
	for i := range qs {
		q := qs[i]
		needs = append(needs, onTask(Need{Kind: "question", ID: q.ID, WS: q.WS, At: q.AskedAt, Question: &q}, q.WS, false))
	}
	for i := range prompts {
		p := prompts[i]
		asker := p.Requester != nil && p.Requester.AgentHandle != ""
		needs = append(needs, onTask(Need{Kind: "prompt", ID: p.WS + ":" + p.ID, WS: p.WS, At: p.CreatedAt, Prompt: &p}, p.WS, asker))
	}
	for _, n := range x.Notes {
		if !n.NeedsAnswer() {
			continue
		}
		v := x.View(n)
		waiting := x.Waiting(n.ID)
		nd := Need{Kind: "note", ID: n.ID, At: n.CreatedAt, Leverage: v.Leverage, Blocks: v.Blocks,
			Waiting: len(waiting), Idle: x.idleIn(waiting), Note: &v}
		if w, ok := x.EnclosingWorkstream(n.ID); ok {
			nd.WS = w.ID
		}
		if urgent[n.ID] {
			needs = append(needs, nd)
		} else {
			other = append(other, nd)
		}
	}
	rank := func(a, b Need) int {
		if c := cmp.Compare(b.Leverage, a.Leverage); c != 0 {
			return c
		}
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	}
	slices.SortStableFunc(needs, rank)
	slices.SortStableFunc(other, rank)
	return needs, other
}

// Ready reports whether id is a TASK ready to start: open (not DONE or
// DROPPED), not BLOCKED, with no workstream at its path, no open TASK or
// live workstream under it that doesn't wait on it (an umbrella, like fab
// or fab/intake, whose work is its children's), and no pr: label (its work
// is underway in a pull request already). Like BLOCKED, it is derived,
// never written.
func (x *NoteIndex) Ready(id string) bool {
	n, ok := x.Notes[id]
	if !ok || n.Kind != "TASK" || !n.open() || x.Blocked(id) || x.underway[id] {
		return false
	}
	if slices.ContainsFunc(n.Labels, func(l string) bool { return strings.HasPrefix(l, "pr:") }) {
		return false
	}
	_, ws := x.WS[id]
	return !ws
}

// ReadyTask is a TASK the owner could start a workstream at now (Ready).
type ReadyTask struct {
	ID        string    `json:"id"`
	Scope     string    `json:"scope"`
	Rev       int       `json:"rev"`
	UpdatedAt time.Time `json:"updatedAt"`
	// Title is the TASK's first line; Brief the rest of its text, which a
	// workstream started there keeps.
	Title string `json:"title"`
	Brief string `json:"brief"`
	// Leading indentation for the Markdown preview, not the launch text.
	BriefIndent string `json:"briefIndent,omitempty"`
	// Repos are its repo: labels' repos ("owner/name"): with exactly one,
	// a workstream started there is in it.
	Repos []string `json:"repos"`
	// Unblocks are what waits on it directly; Waiting counts everything
	// that does, transitively; Leverage weighs them (NoteIndex.Leverage).
	Unblocks []string  `json:"unblocks"`
	Waiting  int       `json:"waiting"`
	Leverage int       `json:"leverage"`
	At       time.Time `json:"at"`
}

// ReadyTasks ranks the ready TASKs (Ready) by what starting them would
// unblock, their leverage, highest first, then oldest first. With a scope,
// only those in its subtree, and ready TASKs elsewhere that its work waits
// on (as Needs-you narrows to a scope).
func (x *NoteIndex) ReadyTasks(scope string) []ReadyTask {
	out := []ReadyTask{}
	for id, n := range x.Notes {
		if !x.Ready(id) {
			continue
		}
		waiting := x.Waiting(id)
		if !InScope(id, scope) && !slices.ContainsFunc(waiting, func(m string) bool { return InScope(m, scope) }) {
			continue
		}
		r := ReadyTask{ID: id, Scope: ScopeOf(id), Rev: n.Rev, UpdatedAt: n.UpdatedAt, Title: firstLine(n.Text), Brief: taskBrief(n.Text),
			Repos: repoLabels(n.Labels), Unblocks: x.Blocks(id), Waiting: len(waiting), Leverage: x.Leverage(id), At: n.CreatedAt}
		_, rest, _ := strings.Cut(strings.TrimSpace(n.Text), "\n")
		prefix := strings.TrimSuffix(rest, r.Brief)
		r.BriefIndent = prefix[strings.LastIndexByte(prefix, '\n')+1:]
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b ReadyTask) int {
		if c := cmp.Compare(b.Leverage, a.Leverage); c != 0 {
			return c
		}
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

// repoLabels are the repos ("owner/name") of labels' repo: labels, each once.
func repoLabels(labels []string) []string {
	out := []string{}
	for _, l := range labels {
		if repo, ok := strings.CutPrefix(l, "repo:"); ok && repo != "" && !slices.Contains(out, repo) {
			out = append(out, repo)
		}
	}
	return out
}

// idleIn are the workstreams among ids with an agent idle and waiting.
func (x *NoteIndex) idleIn(ids []string) []string {
	out := []string{}
	for _, id := range ids {
		if x.Weight(id) == WeightIdleWorkstream {
			out = append(out, id)
		}
	}
	return out
}

// ScopeNode is one path of the scopes tree: a note's, a workstream's, or a
// namespace (an ancestor of one), with counts over its subtree.
type ScopeNode struct {
	Path  string `json:"path"`
	Depth int    `json:"depth"`
	// Kind, Status and Title are its note's, if it has one (Title is the
	// first line of the text); Phase its workstream's, if it is one.
	Kind    string `json:"kind,omitempty"`
	Status  string `json:"status,omitempty"`
	Title   string `json:"title,omitempty"`
	HasBody bool   `json:"hasBody,omitempty"`
	// TitleSource supplies Markdown context when the first line alone
	// isn't enough. Recorded answers are literal and never need context.
	TitleSource string `json:"titleSource,omitempty"`
	Origin      string `json:"origin,omitempty"`
	Answered    bool   `json:"answered,omitempty"`
	Phase       string `json:"phase,omitempty"`
	Blocked     bool   `json:"blocked,omitempty"`
	// Ready: a TASK ready to start (NoteIndex.Ready).
	Ready bool `json:"ready,omitempty"`
	// Counts over the subtree, itself included.
	Questions   int `json:"questions"`    // open questions
	Blocking    int `json:"blocking"`     // open questions that block something
	Tasks       int `json:"tasks"`        // open tasks
	BlockedN    int `json:"blockedTasks"` // open tasks held up
	Done        int `json:"done"`         // tasks done
	Decisions   int `json:"decisions"`    // decisions, not dropped
	Results     int `json:"results"`      // results, not dropped
	Workstreams int `json:"workstreams"`  // workstreams, any phase
	// Leverage is the most any open question in the subtree unblocks.
	Leverage int `json:"leverage"`
}

// Scopes is the tree of every path with a note or a workstream, and the
// namespaces above them, in path order (a parent before its children).
func (x *NoteIndex) Scopes() []ScopeNode {
	nodes := map[string]*ScopeNode{}
	get := func(p string) *ScopeNode {
		if n, ok := nodes[p]; ok {
			return n
		}
		n := &ScopeNode{Path: p, Depth: strings.Count(p, "/")}
		nodes[p] = n
		return n
	}
	add := func(id string, f func(*ScopeNode)) {
		f(get(id))
		for _, a := range Ancestors(id) {
			f(get(a))
		}
	}
	for id, n := range x.Notes {
		node := get(id)
		node.Kind, node.Status, node.Title = n.Kind, n.Status, firstLine(n.Text)
		node.HasBody = strings.Contains(strings.TrimSpace(n.Text), "\n")
		node.Blocked = n.Kind == "TASK" && x.Blocked(id)
		node.Ready = x.Ready(id)
		lev := 0
		if n.NeedsAnswer() {
			lev = x.Leverage(id)
		}
		add(id, func(s *ScopeNode) {
			switch {
			case n.Status == "DROPPED":
			case n.NeedsAnswer():
				s.Questions++
				if len(x.blocks[id]) > 0 {
					s.Blocking++
				}
				s.Leverage = max(s.Leverage, lev)
			case n.Kind == "TASK" && n.Status == "DONE":
				s.Done++
			case n.Kind == "TASK":
				s.Tasks++
				if x.Blocked(id) {
					s.BlockedN++
				}
			case n.Kind == "DECISION":
				s.Decisions++
			case n.Kind == "RESULT":
				s.Results++
			}
		})
	}
	for id, w := range x.WS {
		get(id).Phase = w.Phase
		if get(id).Title == "" {
			get(id).Title = w.Title
		}
		add(id, func(s *ScopeNode) { s.Workstreams++ })
	}
	out := make([]ScopeNode, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, *n)
	}
	// Path order with "/" sorting before any other character, so a parent
	// comes right before its children.
	slices.SortFunc(out, func(a, b ScopeNode) int {
		return cmp.Compare(strings.ReplaceAll(a.Path, "/", "\x00"), strings.ReplaceAll(b.Path, "/", "\x00"))
	})
	return out
}

// scopesVersion is fab.db's user_version once its workstreams have TASK
// notes and their ws:-labeled notes live in their scopes.
const scopesVersion = 1

// migrateScopes brings a fab.db from before scopes in line, once:
//   - every workstream keeps its id, now a path of one segment (so its
//     branches, pull requests, sessions and reports stay as they are), and
//     gets its TASK note: its title and brief, OPEN, or DONE with its pull
//     requests as evidence if it is done;
//   - a note labeled ws:<id> of a workstream whose id isn't under it moves
//     into the workstream's scope, as <id>/<its old id>, with its history
//     and a was:<old id> label. Notes already under it stay where they are.
func migrateScopes(ctx context.Context, db *sql.DB) error {
	var v int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v >= scopesVersion {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	type wsRow struct {
		w     Workstream
		state string
	}
	var wss []wsRow
	rows, err := tx.QueryContext(ctx, `SELECT id, title, brief, repo, base, phase, state FROM workstreams ORDER BY created_at, id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var r wsRow
		if err := rows.Scan(&r.w.ID, &r.w.Title, &r.w.Brief, &r.w.Repo, &r.w.Base, &r.w.Phase, &r.state); err != nil {
			rows.Close()
			return err
		}
		wss = append(wss, r)
	}
	rows.Close()
	isWS := map[string]bool{}
	for _, r := range wss {
		isWS[r.w.ID] = true
		status, evidence := workstreamTaskStatus(r.w.ID, r.w.Phase, State(r.state))
		var bad ErrInvalidWorkstream
		if err := putWorkstreamTask(ctx, tx, r.w, status, evidence); errors.As(err, &bad) || errors.Is(err, ErrExists) {
			log.Printf("migrate: workstream %s gets no TASK note: %v", r.w.ID, err)
		} else if err != nil {
			return fmt.Errorf("workstream %s: %w", r.w.ID, err)
		}
	}
	var moves [][2]string
	rows, err = tx.QueryContext(ctx, `SELECT `+noteCols+` FROM notes ORDER BY id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			rows.Close()
			return err
		}
		if ws := n.WS(); isWS[ws] && !InScope(n.ID, ws) {
			moves = append(moves, [2]string{n.ID, ws + "/" + n.ID})
		}
	}
	rows.Close()
	for _, m := range moves {
		from, to := m[0], m[1]
		var k int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM notes WHERE id = ?`, to).Scan(&k); err != nil {
			return err
		}
		if k > 0 {
			log.Printf("migrate: note %s stays: %s is taken", from, to)
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE notes SET id = ?2,
			labels = json_insert(labels, '$[#]', 'was:' || ?1) WHERE id = ?1`, from, to); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE note_revisions SET id = ?2, record = json_set(record, '$.id', ?2) WHERE id = ?1`, from, to); err != nil {
			return err
		}
		log.Printf("migrate: note %s moved into its workstream's scope: %s", from, to)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, scopesVersion))
	return err
}

func taskBrief(s string) string {
	_, rest, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(rest)
}

// A task title is its own block. Other Markdown can span the opening
// paragraph, and link definitions can occur anywhere in the document.
func titleSource(n Note) string {
	lead := firstLine(n.Text)
	if n.Kind != "TASK" {
		lead, _, _ = strings.Cut(n.Text, "\n\n")
	}
	if strings.Contains(lead, "[") && strings.Contains(n.Text, "]:") {
		return n.Text
	}
	return lead
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(s)
}
