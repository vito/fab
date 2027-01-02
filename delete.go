package fab

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Deleting what should never have existed: a note (with its history), a
// workstream (its TASK note, the notes it owns, and everything fab holds
// for it), or a whole scope (everything at or under a path). DROPPED and
// Abandon retire real work and keep it. Deletion logs the kind, path and
// counts, not the content. Surviving history is not rewritten.
//
// Only the owner deletes, through /v1 (and the UI on it): neither the notes
// module nor the factory can. Every deletion is previewed first; the
// preview's token names exactly what it lists, and a deletion whose set
// changed since is refused with the new preview. A workstream is stopped
// before it goes: its step in flight cancelled, its live agents stopped,
// its pending prompts cancelled, its session released. GitHub is left
// alone unless the owner opts in to closing its open draft pull requests
// and deleting its fab/<path>/... branches, and a branch with an open
// non-draft or a merged pull request is never deleted.

// Kinds of deletion.
const (
	deleteKindNote       = "note"
	deleteKindWorkstream = "workstream"
	deleteKindScope      = "scope"
)

// DeletePreview is what a deletion would remove, and what refers to it from
// outside. Token names the set: a deletion must send it back.
type DeletePreview struct {
	Kind          string `json:"kind"`
	Root          string `json:"root"`
	Token         string `json:"token"`
	HistoryNotice string `json:"historyNotice"`
	// Notes go with every revision they have.
	Notes []DeleteNote `json:"notes"`
	// Workstreams go with everything fab holds for them.
	Workstreams []DeleteWorkstream `json:"workstreams"`
	// Grants are forever grants given in these workstreams that no other
	// workstream's prompt was asked under.
	Grants []PromptGrant `json:"grants"`
	// Rules are fab.toml's rules that only these workstreams' branches
	// match (an "Always allow this" for one of them, say).
	Rules []DeleteRule `json:"rules"`
	// BlockedBy are notes outside the set that wait on notes in it: they
	// lose those edges (and are BLOCKED no longer, if that was all).
	BlockedBy []DeleteRef `json:"blockedBy"`
	// Context are notes outside the set that reference notes or namespaces
	// emptied by this deletion in context: they lose those edges.
	Context []DeleteRef `json:"context"`
	// Labelled are notes outside the set labelled ws:<a workstream in
	// it> (from before scopes): they lose the label.
	Labelled []DeleteRef `json:"labelled"`
	// Citations in surviving revisions stay as written but stop resolving.
	Citations []DeleteCitation `json:"citations"`
	// GitHub is what is there of the workstreams: listed, never touched
	// but by opt-in.
	GitHub DeleteGitHub `json:"github"`
	Counts DeleteCounts `json:"counts"`
}

// DeleteNote is a note a deletion removes.
type DeleteNote struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Status     string `json:"status"`
	Rev        int    `json:"rev"`
	Revisions  int    `json:"revisions"`
	Title      string `json:"title"`
	Workstream bool   `json:"workstream,omitempty"`
	// Unlike Rev, the revision sequence never restarts on path reuse.
	lastSeq int64
}

// DeleteWorkstream is a workstream a deletion removes, and what of it fab
// holds.
type DeleteWorkstream struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Phase string `json:"phase"`
	Repo  string `json:"repo,omitempty"`
	// Held: its session is held now (it is released first); Stepping: a
	// step of it is in flight (it is cancelled first).
	Held     bool          `json:"held"`
	Stepping bool          `json:"stepping"`
	Agents   []DeleteAgent `json:"agents"`
	// Sessions are the engine sessions it held, as recorded.
	Sessions int `json:"sessions"`
	// Prompts are every prompt its sessions queued; Pending those still
	// waiting (they are cancelled).
	Prompts        int      `json:"prompts"`
	PendingPrompts []string `json:"pendingPrompts"`
	Questions      int      `json:"questions"`
	OpenQuestions  int      `json:"openQuestions"`
	Events         int      `json:"events"`
	Steps          int      `json:"steps"`
	Feed           int      `json:"feed"`
	Reports        []string `json:"reports"`
	// Files are under $FAB_HOME: its session's json and log, its reports
	// and its pull requests' attachments.
	Files   []string `json:"files"`
	filesID string
}

// DeleteAgent is an agent of a workstream a deletion removes; Live ones
// are stopped first.
type DeleteAgent struct {
	Handle string `json:"handle"`
	Role   string `json:"role"`
	State  string `json:"state"`
	Live   bool   `json:"live"`
}

// DeleteRule is a fab.toml rule a deletion removes.
type DeleteRule struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Subject Patterns `json:"subject"`
	rule    PromptRule
}

// DeleteRef is a note outside the set that refers to it: Drops are the
// blockedBy edges it loses, Label the ws: label.
type DeleteRef struct {
	ID    string   `json:"id"`
	Kind  string   `json:"kind"`
	Drops []string `json:"drops,omitempty"`
	Label string   `json:"label,omitempty"`
}

// DeleteCitation identifies both the surviving revision and its lost evidence.
type DeleteCitation struct {
	ID        string `json:"id"`
	Rev       int    `json:"rev"`
	Source    string `json:"source"`
	Ref       string `json:"ref"`
	Target    string `json:"target"`
	TargetRev int    `json:"targetRev"`
	Image     int    `json:"image,omitempty"`
}

// Every surviving revision can still be opened, not just the current head.
// Use the integer prefix after "note:" for an indexed candidate lookup only;
// parseCitation still decides whether the whole entry is a link.
func deleteCitations(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, removed string) ([]DeleteCitation, error) {
	rows, err := db.QueryContext(ctx, `SELECT n.id,n.rev,n.seq,e.value,t.id,t.rev,t.seq
		FROM note_revisions n CROSS JOIN json_each(n.record,'$.evidence') e
		CROSS JOIN note_revisions t ON t.seq=CAST(substr(e.value,6) AS INTEGER)
		WHERE e.value GLOB 'note:*' AND n.id NOT IN (SELECT value FROM json_each(?1))
		AND t.id IN (SELECT value FROM json_each(?1)) ORDER BY n.id,n.rev,e.key`, removed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeleteCitation{}
	for rows.Next() {
		var c DeleteCitation
		var source, target int64
		if err := rows.Scan(&c.ID, &c.Rev, &source, &c.Ref, &c.Target, &c.TargetRev, &target); err != nil {
			return nil, err
		}
		if seq, link := parseCitation(c.Ref); seq == target && link.Rev == c.TargetRev {
			c.Source, c.Image = citation(source, c.Rev), link.Image
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

// DeleteGitHub is what their forge has of the workstreams.
type DeleteGitHub struct {
	// Checked: read from there now; otherwise from what the factory's
	// state recorded, and nothing can be done there.
	Checked  bool           `json:"checked"`
	Error    string         `json:"error,omitempty"`
	Pulls    []DeletePull   `json:"pulls"`
	Branches []DeleteBranch `json:"branches"`
	forges   []string       // the names of those read
}

// DeletePull is a pull request of a workstream a deletion removes.
// Closable: an open draft, which closeDraftPRs closes.
type DeletePull struct {
	WS       string `json:"ws"`
	Repo     string `json:"repo"`
	HeadRepo string `json:"headRepo,omitempty"`
	Number   int    `json:"number"`
	URL      string `json:"url,omitempty"`
	Branch   string `json:"branch"`
	State    string `json:"state"`
	Draft    bool   `json:"draft"`
	Closable bool   `json:"closable"`
}

// DeleteBranch is a fab/<path>/... branch of a workstream a deletion
// removes. Deletable: deleteBranches deletes it (Why says on what terms, or
// why not).
type DeleteBranch struct {
	WS        string `json:"ws"`
	Repo      string `json:"repo"`
	Name      string `json:"name"`
	Deletable bool   `json:"deletable"`
	Why       string `json:"why,omitempty"`
	// Drafts are its open draft pull requests: it is deleted only once
	// they are closed (closeDraftPRs).
	Drafts []int `json:"drafts,omitempty"`
}

// DeleteCounts sums a preview.
type DeleteCounts struct {
	Notes       int `json:"notes"`
	Revisions   int `json:"revisions"`
	Workstreams int `json:"workstreams"`
	Agents      int `json:"agents"`
	Sessions    int `json:"sessions"`
	Prompts     int `json:"prompts"`
	Questions   int `json:"questions"`
	Events      int `json:"events"`
	Steps       int `json:"steps"`
	Feed        int `json:"feed"`
	Files       int `json:"files"`
	PrivateRefs int `json:"privateRefs"` // attachment references, including history
	Grants      int `json:"grants"`
	Rules       int `json:"rules"`
	References  int `json:"references"`
}

// DeleteOptions are a deletion's: the preview's token, and what it may do
// on GitHub.
type DeleteOptions struct {
	Token          string `json:"token"`
	CloseDraftPRs  bool   `json:"closeDraftPRs"`
	DeleteBranches bool   `json:"deleteBranches"`
}

// DeleteResult is what a deletion did.
type DeleteResult struct {
	Deleted DeletePreview `json:"deleted"`
	// Closed and DeletedBranches are what it did on GitHub.
	Closed          []DeletePull   `json:"closed"`
	DeletedBranches []DeleteBranch `json:"deletedBranches"`
	// Errors are what went wrong on the way that didn't stop it: an agent
	// that wouldn't stop, a file, fab.toml, GitHub.
	Errors []string `json:"errors"`
}

// ErrDeleteChanged refuses a deletion whose set changed since its preview
// (or was never previewed): Preview is the set as it is now.
type ErrDeleteChanged struct {
	Preview DeletePreview
	Missing bool // no token was sent
}

func (e *ErrDeleteChanged) Error() string {
	if e.Missing {
		return "preview it first (?preview=1) and send its token"
	}
	return "what this would delete changed since its preview: review the new one"
}

// ErrWorkstreamTask refuses deleting a workstream's TASK note on its own.
type ErrWorkstreamTask struct{ ID string }

func (e ErrWorkstreamTask) Error() string {
	return fmt.Sprintf("%s is workstream %s's TASK, which fab keeps: delete the workstream instead", e.ID, e.ID)
}

// ErrInvalidDelete is a deletion of nothing: no path, or an unknown kind.
type ErrInvalidDelete struct{ Reason string }

func (e ErrInvalidDelete) Error() string { return "invalid deletion: " + e.Reason }

// deleteTargets resolves what a deletion of kind at root removes: the notes
// and workstreams.
func (x *NoteIndex) deleteTargets(kind, root string) ([]Note, []Workstream, error) {
	if root == "" {
		return nil, nil, ErrInvalidDelete{"no path: name a note, a workstream or a scope"}
	}
	var notes []Note
	var wss []Workstream
	switch kind {
	case deleteKindNote:
		n, ok := x.Notes[root]
		if !ok {
			return nil, nil, fmt.Errorf("note %s: %w", root, ErrNotFound)
		}
		if _, ok := x.WS[root]; ok {
			return nil, nil, ErrWorkstreamTask{root}
		}
		notes = []Note{n}
	case deleteKindWorkstream:
		w, ok := x.WS[root]
		if !ok {
			return nil, nil, fmt.Errorf("workstream %s: %w", root, ErrNotFound)
		}
		wss = []Workstream{w}
		// Its TASK and the notes it owns: under its path, and not inside a
		// workstream of its own (that one is kept, with what it owns).
		for id, n := range x.Notes {
			if w, ok := x.EnclosingWorkstream(id); ok && w.ID == root {
				notes = append(notes, n)
			}
		}
	case deleteKindScope:
		for id, n := range x.Notes {
			if InScope(id, root) {
				notes = append(notes, n)
			}
		}
		for id, w := range x.WS {
			if InScope(id, root) {
				wss = append(wss, w)
			}
		}
		if len(notes) == 0 && len(wss) == 0 {
			return nil, nil, fmt.Errorf("scope %s: %w", root, ErrNotFound)
		}
	default:
		return nil, nil, ErrInvalidDelete{fmt.Sprintf("kind %q is not note, workstream or scope", kind)}
	}
	slices.SortFunc(notes, func(a, b Note) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(wss, func(a, b Workstream) int { return strings.Compare(a.ID, b.ID) })
	return notes, wss, nil
}

func jsonList(ids []string) string {
	b, _ := json.Marshal(nonNil(ids))
	return string(b)
}

func (s *Store) count(ctx context.Context, q string, args ...any) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&n)
	return n, err
}

// feedOf is the feed entries a deletion removes: its workstreams', and
// those telling of its notes.
const feedOf = `(ws IN (SELECT value FROM json_each(?1))
	OR (type IN ('note.recorded', 'note.answered', 'note.ready') AND json_extract(data, '$.id') IN (SELECT value FROM json_each(?2)))
	OR (type = 'note.relay-failed' AND json_extract(data, '$.note') IN (SELECT value FROM json_each(?2))))`

// planDelete is the preview of a deletion of kind at root, with GitHub read
// if withGitHub.
func (r *Runner) planDelete(ctx context.Context, kind, root string, withGitHub bool) (DeletePreview, error) {
	x, err := r.Store.NoteIndex(ctx)
	if err != nil {
		return DeletePreview{}, err
	}
	return r.planDeleteFrom(ctx, kind, strings.Trim(strings.TrimSpace(root), "/"), withGitHub, x, r.Store.db)
}

// Note-only proposals also use this planner inside the transaction that
// checks the preview token and consumes the proposal. Only workstream
// deletions need any reads beyond the index, revisions and feed.
func (r *Runner) planDeleteFrom(ctx context.Context, kind, root string, withGitHub bool, x *NoteIndex, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (DeletePreview, error) {
	p := DeletePreview{Kind: kind, Root: root,
		HistoryNotice: "Prior messages and copies of this content can remain in surviving workstreams, conversations and reports.",
		Notes:         []DeleteNote{}, Workstreams: []DeleteWorkstream{}, Grants: []PromptGrant{},
		Rules: []DeleteRule{}, BlockedBy: []DeleteRef{}, Context: []DeleteRef{}, Labelled: []DeleteRef{},
		GitHub: DeleteGitHub{Pulls: []DeletePull{}, Branches: []DeleteBranch{}}}
	notes, wss, err := x.deleteTargets(kind, root)
	if err != nil {
		return p, err
	}
	st := r.Store
	gone := map[string]bool{}
	var noteIDs, wsIDs []string
	for _, n := range notes {
		gone[n.ID] = true
		noteIDs = append(noteIDs, n.ID)
		_, ws := x.WS[n.ID]
		d := DeleteNote{ID: n.ID, Kind: n.Kind, Status: n.Status, Rev: n.Rev,
			Title: truncate(firstLine(n.Text), 120), Workstream: ws && n.Kind == "TASK"}
		var refs int
		if err := db.QueryRowContext(ctx, `SELECT count(*), coalesce(max(seq), 0),
			coalesce(sum(json_array_length(record,'$.files')), 0)
			FROM note_revisions WHERE id = ?`, n.ID).Scan(&d.Revisions, &d.lastSeq, &refs); err != nil {
			return p, err
		}
		p.Counts.PrivateRefs += refs
		p.Notes = append(p.Notes, d)
		p.Counts.Revisions += d.Revisions
	}
	var detached bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM final_reports f JOIN note_revisions n ON n.seq=f.seq
		WHERE n.id IN (SELECT value FROM json_each(?1)) AND f.ws NOT IN (SELECT value FROM json_each(?1)))`, jsonList(noteIDs)).Scan(&detached); err != nil {
		return p, err
	}
	if detached {
		return p, ErrInvalidDelete{"delete the final report with its workstream"}
	}
	if reason := x.ownershipConflict("", gone); reason != "" {
		return p, ErrInvalidDelete{reason}
	}
	deletedWS := map[string]bool{}
	for _, w := range wss {
		deletedWS[w.ID] = true
		wsIDs = append(wsIDs, w.ID)
	}
	r.mu.Lock()
	stepping := map[string]bool{}
	for ws := range r.stepping {
		stepping[ws] = true
	}
	r.mu.Unlock()
	for _, w := range wss {
		d := DeleteWorkstream{ID: w.ID, Title: truncate(w.Title, 120), Phase: w.Phase, Repo: w.Repo, Agents: []DeleteAgent{},
			PendingPrompts: []string{}, Reports: []string{}, Files: []string{}, Stepping: stepping[w.ID]}
		d.Held = r.SessionHeld(ctx, w.ID)
		agents, err := st.Agents(ctx, w.ID)
		if err != nil {
			return p, err
		}
		for _, a := range agents {
			live := a.State != "STOPPED" && a.State != "LOST" && a.State != "RELEASED"
			d.Agents = append(d.Agents, DeleteAgent{Handle: a.Handle, Role: strings.TrimSpace(a.Role + " " + a.Unit), State: a.State, Live: live})
		}
		prompts, err := st.Prompts(ctx, PromptQuery{WS: w.ID})
		if err != nil {
			return p, err
		}
		d.Prompts = len(prompts)
		for _, pr := range prompts {
			if pr.Pending() {
				d.PendingPrompts = append(d.PendingPrompts, pr.ID)
			}
		}
		qs, err := st.Questions(ctx, w.ID, false)
		if err != nil {
			return p, err
		}
		d.Questions = len(qs)
		for _, q := range qs {
			if q.Open() {
				d.OpenQuestions++
			}
		}
		for _, c := range []struct {
			n *int
			q string
		}{
			{&d.Sessions, `SELECT count(*) FROM ws_sessions WHERE ws = ?`},
			{&d.Events, `SELECT count(*) FROM events WHERE ws = ?`},
			{&d.Steps, `SELECT count(*) FROM steps WHERE ws = ?`},
			{&d.Feed, `SELECT count(*) FROM feed WHERE ws = ?`},
		} {
			if *c.n, err = st.count(ctx, c.q, w.ID); err != nil {
				return p, err
			}
		}
		reports, err := st.Reports(ctx, w.ID)
		if err != nil {
			return p, err
		}
		for _, rep := range reports {
			d.Reports = append(d.Reports, rep.Name)
		}
		d.filesID = w.filesID()
		d.Files = r.workstreamFiles(d.filesID)
		p.Workstreams = append(p.Workstreams, d)
		p.Counts.Agents += len(d.Agents)
		p.Counts.Sessions += d.Sessions
		p.Counts.Prompts += d.Prompts
		p.Counts.Questions += d.Questions
		p.Counts.Events += d.Events
		p.Counts.Steps += d.Steps
		p.Counts.Files += len(d.Files)
	}
	// Every feed entry that goes: the workstreams', and those of notes in
	// the set that landed in another workstream's (or none).
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM feed WHERE `+feedOf, jsonList(wsIDs), jsonList(noteIDs)).Scan(&p.Counts.Feed); err != nil {
		return p, err
	}

	// What refers to the set from outside.
	var ids, keptIDs []string
	for id := range x.Notes {
		ids = append(ids, id)
		if !gone[id] {
			keptIDs = append(keptIDs, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		if gone[id] {
			continue
		}
		n := x.Notes[id]
		var drops []string
		for _, b := range n.BlockedBy {
			if gone[b] {
				drops = append(drops, b)
			}
		}
		if len(drops) > 0 {
			p.BlockedBy = append(p.BlockedBy, DeleteRef{ID: id, Kind: n.Kind, Drops: drops})
		}
		var ctxDrops []string
		for _, c := range n.Context {
			affected := slices.ContainsFunc(noteIDs, func(g string) bool { return InScope(g, c) })
			remains := slices.ContainsFunc(keptIDs, func(k string) bool { return InScope(k, c) })
			if affected && !remains {
				ctxDrops = append(ctxDrops, c)
			}
		}
		if len(ctxDrops) > 0 {
			p.Context = append(p.Context, DeleteRef{ID: id, Kind: n.Kind, Drops: ctxDrops})
		}
		for _, l := range n.Labels {
			if ws, ok := strings.CutPrefix(l, "ws:"); ok && deletedWS[ws] {
				p.Labelled = append(p.Labelled, DeleteRef{ID: id, Kind: n.Kind, Label: l})
			}
		}
	}
	p.Citations, err = deleteCitations(ctx, db, jsonList(noteIDs))
	if err != nil {
		return p, err
	}
	p.Counts.References = len(p.BlockedBy) + len(p.Context) + len(p.Labelled) + len(p.Citations)

	if len(wsIDs) > 0 {
		// Forever grants given in these workstreams, and never asked for
		// elsewhere.
		rows, err := st.db.QueryContext(ctx, `SELECT persistent_key, decision, kind, subject, module, ws, prompt_id, granted_at FROM prompt_grants g
			WHERE ws IN (SELECT value FROM json_each(?1))
			AND NOT EXISTS (SELECT 1 FROM prompts p WHERE p.persistent_key = g.persistent_key AND p.ws NOT IN (SELECT value FROM json_each(?1)))
			ORDER BY persistent_key`, jsonList(wsIDs))
		if err != nil {
			return p, err
		}
		for rows.Next() {
			var g PromptGrant
			var at string
			if err := rows.Scan(&g.Key, &g.Decision, &g.Kind, &g.Subject, &g.Module, &g.WS, &g.PromptID, &at); err != nil {
				rows.Close()
				return p, err
			}
			g.GrantedAt = parseT(at)
			p.Grants = append(p.Grants, g)
		}
		rows.Close()
		// fab.toml's rules only these workstreams' branches match.
		if rules, err := r.Rules.Rules(); err == nil {
			var kept []string
			for id := range x.WS {
				if !deletedWS[id] {
					kept = append(kept, id)
				}
			}
			for _, rule := range rules {
				if ruleOnlyFor(rule, deletedWS, kept) {
					p.Rules = append(p.Rules, DeleteRule{Name: rule.Name, Kind: rule.Kind, Subject: rule.Subject, rule: rule})
				}
			}
		}
	}
	p.Counts.Grants, p.Counts.Rules = len(p.Grants), len(p.Rules)
	p.Counts.Notes, p.Counts.Workstreams = len(p.Notes), len(p.Workstreams)
	p.Token = deleteToken(p, r.SessionsDir)
	if withGitHub && len(wss) > 0 {
		p.GitHub = r.onForge(ctx, wss)
	}
	return p, nil
}

// deleteToken names a preview's set: what it names (notes at their
// revisions, workstreams and their phases, agents, prompts and questions,
// reports, files, grants, rules, and the notes outside it rewritten). Not
// the bookkeeping that always goes with a workstream and grows while it
// runs (events, steps, sessions, its feed): an idle workstream's tick
// would refuse every deletion of it. Nor its session's json and log in
// sessionsDir, which come and go as a tick opens and releases its session.
// Nor what stopping it changes (agents' and prompts' states, its session),
// or what GitHub has (a deletion reads that again).
func deleteToken(p DeletePreview, sessionsDir string) string {
	type ws struct {
		ID, Phase      string
		Agents         []string
		Prompts        int
		Questions      int
		Reports, Files []string
	}
	t := struct {
		Kind, Root string
		Notes      []string
		WS         []ws
		Grants     []string
		Rules      []DeleteRule
		BlockedBy  []DeleteRef
		Context    []DeleteRef
		Labelled   []DeleteRef
		Citations  []DeleteCitation
		Revisions  int
	}{Kind: p.Kind, Root: p.Root, BlockedBy: p.BlockedBy, Context: p.Context, Labelled: p.Labelled,
		Citations: p.Citations, Rules: p.Rules, Revisions: p.Counts.Revisions}
	for _, n := range p.Notes {
		t.Notes = append(t.Notes, fmt.Sprintf("%s@%d:%d", n.ID, n.Rev, n.lastSeq))
	}
	for _, w := range p.Workstreams {
		x := ws{ID: w.ID, Phase: w.Phase, Prompts: w.Prompts, Questions: w.Questions, Reports: w.Reports}
		for _, f := range w.Files {
			if sessionsDir == "" || filepath.Dir(f) != filepath.Clean(sessionsDir) {
				x.Files = append(x.Files, f) // reports and attachments
			}
		}
		for _, a := range w.Agents {
			x.Agents = append(x.Agents, a.Handle)
		}
		t.WS = append(t.WS, x)
	}
	for _, g := range p.Grants {
		t.Grants = append(t.Grants, g.Key)
	}
	raw, _ := json.Marshal(t)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// workstreamFiles are ws's files under $FAB_HOME: its session's json and
// log, its reports and its attachments.
func (r *Runner) workstreamFiles(ws string) []string {
	files := []string{}
	if !validWSName(ws) {
		return files
	}
	if r.SessionsDir != "" {
		for _, ext := range []string{".json", ".log"} {
			f := filepath.Join(r.SessionsDir, wsFile(ws)+ext)
			if _, err := os.Lstat(f); err == nil {
				files = append(files, f)
			}
		}
	}
	for _, dir := range []string{r.ReportsDir, r.AttachmentsDir} {
		if dir == "" {
			continue
		}
		root := filepath.Join(dir, wsFile(ws))
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files = append(files, p)
			}
			return nil
		})
	}
	slices.Sort(files)
	return files
}

// Both previews inspect the actual head, never another repository's
// same-named branch. Abandon also requires an exact delivery record.
// A forge lists them by plain branch name: filter by Fork + HeadRepo.
func previewPulls(ctx context.Context, forge Forge, ws, repo, headRepo, branch string) ([]DeletePull, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	hr := repoName(headRepo)
	crossFork := hr != "" && !strings.EqualFold(hr, repoName(repo))
	prs, err := forge.Pulls(ctx, repo, branch)
	var pulls []DeletePull
	for _, pr := range prs {
		if pr.Branch != branch {
			continue
		}
		if crossFork {
			if !pr.Fork || !strings.EqualFold(repoName(pr.HeadRepo), hr) {
				continue
			}
		} else if pr.Fork {
			continue
		}
		dp := DeletePull{WS: ws, Repo: repo, Number: pr.Number, URL: pr.URL, Branch: branch,
			State: strings.ToUpper(pr.State), Draft: pr.Draft, Closable: strings.EqualFold(pr.State, "OPEN") && pr.Draft}
		if crossFork {
			dp.HeadRepo = hr
		}
		pulls = append(pulls, dp)
	}
	return pulls, err
}

func (r *Runner) closeDraft(ctx context.Context, pr DeletePull) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	forge, err := r.forge(pr.Repo)
	if err != nil {
		return err
	}
	return forge.ClosePull(ctx, pr.Repo, pr.Number)
}

// onForge is what their forge has of wss: their fab/<path>/... branches and
// the pull requests from them (and any their states name), read now if fab
// can read it, else as the states recorded them.
func (r *Runner) onForge(ctx context.Context, wss []Workstream) DeleteGitHub {
	out := DeleteGitHub{Pulls: []DeletePull{}, Branches: []DeleteBranch{}}
	var errs []string
	for _, w := range wss {
		_, raw, err := r.Store.Workstream(ctx, w.ID)
		if err != nil {
			continue
		}
		var st struct {
			PRs       []trackedPull `json:"prs"`
			OwnerFork string        `json:"ownerFork"`
		}
		json.Unmarshal(raw, &st)
		type key struct{ repo, headRepo, branch string }
		type bkey struct{ repo, branch string }
		var branches []key
		add := func(k key) {
			if k.repo != "" && k.branch != "" {
				if k.headRepo == "" {
					k.headRepo = k.repo
				}
				if !slices.Contains(branches, k) {
					branches = append(branches, k)
				}
			}
		}
		existing := map[bkey]bool{}
		excluded := map[bkey]bool{}
		var ownedTracked []key
		var forkHeadRepos []string
		repo := repoName(w.Repo)
		forge, unreadable := r.forge(repo)
		if unreadable == nil {
			out.Checked = true
			if !slices.Contains(out.forges, forge.Name()) {
				out.forges = append(out.forges, forge.Name())
			}
		}
		for _, pr := range st.PRs {
			rp := repoName(pr.Repo)
			if rp == "" {
				rp = repo
			}
			hr := repoName(pr.HeadRepo)
			if hr == "" {
				hr = rp
			}
			if hr != "" && !strings.EqualFold(hr, repo) && !slices.Contains(forkHeadRepos, hr) {
				forkHeadRepos = append(forkHeadRepos, hr)
			}
			if !pr.isOwned(w.ID) || !pr.isCreatedBranch(w.ID) {
				excluded[bkey{rp, pr.Branch}] = true
				excluded[bkey{hr, pr.Branch}] = true
				continue
			}
			ownedTracked = append(ownedTracked, key{rp, hr, pr.Branch})
		}
		scanRepos := []string{}
		if fork := repoName(st.OwnerFork); fork != "" {
			// He can't push to the repository, so a branch there isn't his.
			if !slices.Contains(forkHeadRepos, fork) {
				scanRepos = append(scanRepos, fork)
			}
		} else if repo != "" {
			scanRepos = append(scanRepos, repo)
		}
		scanRepos = append(scanRepos, forkHeadRepos...)
		if unreadable == nil {
			for _, scanRepo := range scanRepos {
				gctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				names, err := forge.Branches(gctx, scanRepo, "fab/"+w.ID+"/")
				cancel()
				if err != nil {
					errs = append(errs, err.Error())
				}
				for _, b := range names {
					bk := bkey{scanRepo, b}
					if ownBranch(w.ID, b) && !excluded[bk] {
						existing[bk] = true
						add(key{repo, scanRepo, b})
					}
				}
			}
		}
		for _, k := range ownedTracked {
			add(k)
			bk := bkey{k.headRepo, k.branch}
			if unreadable == nil && !existing[bk] && k.headRepo != "" && k.branch != "" {
				gctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				names, err := forge.Branches(gctx, k.headRepo, k.branch)
				cancel()
				if err != nil {
					errs = append(errs, err.Error())
				}
				for _, b := range names {
					if b == k.branch {
						existing[bk] = true
						break
					}
				}
			}
		}
		for _, k := range branches {
			var pulls []DeletePull
			unread := false // its pull requests couldn't be read
			if unreadable == nil {
				pulls, err = previewPulls(ctx, forge, w.ID, k.repo, k.headRepo, k.branch)
				if err != nil {
					errs = append(errs, err.Error())
					unread = true
				}
			} else {
				for _, pr := range st.PRs {
					if !pr.isOwned(w.ID) || !pr.isCreatedBranch(w.ID) {
						continue
					}
					rp := repoName(pr.Repo)
					if rp == "" {
						rp = repo
					}
					hr := repoName(pr.HeadRepo)
					if hr == "" {
						hr = rp
					}
					if rp == k.repo && hr == k.headRepo && pr.Branch == k.branch && pr.Number != nil {
						dp := DeletePull{WS: w.ID, Repo: rp, Number: *pr.Number, URL: pr.URL, Branch: pr.Branch,
							State: strings.ToUpper(pr.State), Draft: pr.Draft}
						if !strings.EqualFold(hr, rp) {
							dp.HeadRepo = hr
						}
						pulls = append(pulls, dp)
					}
				}
			}
			out.Pulls = append(out.Pulls, pulls...)
			if unreadable != nil {
				out.Branches = append(out.Branches, DeleteBranch{WS: w.ID, Repo: k.headRepo, Name: k.branch, Why: unreadable.Error() + ": nothing is done there"})
				continue
			}
			if !existing[bkey{k.headRepo, k.branch}] {
				continue // never pushed, or deleted already
			}
			b := DeleteBranch{WS: w.ID, Repo: k.headRepo, Name: k.branch, Deletable: true}
			if unread {
				// It may have an open or merged pull request: never delete
				// what can't be checked.
				b.Deletable, b.Why = false, "couldn't read its pull requests: kept"
			}
			for _, pr := range pulls {
				switch {
				case pr.State == "MERGED":
					b.Deletable, b.Why = false, fmt.Sprintf("#%d merged from it: kept", pr.Number)
				case pr.State == "OPEN" && !pr.Draft:
					b.Deletable, b.Why = false, fmt.Sprintf("#%d is open and ready for review: kept", pr.Number)
				case pr.State == "OPEN":
					b.Drafts = append(b.Drafts, pr.Number)
				}
				if !b.Deletable {
					break
				}
			}
			if err := forge.Deletes(k.headRepo); b.Deletable && err != nil {
				b.Deletable, b.Why = false, err.Error()
			}
			if b.Deletable && len(b.Drafts) > 0 {
				b.Why = fmt.Sprintf("only once its open drafts (%s) are closed", joinNumbers(b.Drafts))
			}
			out.Branches = append(out.Branches, b)
		}
	}
	if len(errs) > 0 {
		out.Error = strings.Join(errs, "; ")
	}
	return out
}

func joinNumbers(ns []int) string {
	var s []string
	for _, n := range ns {
		s = append(s, fmt.Sprintf("#%d", n))
	}
	return strings.Join(s, ", ")
}

// ownBranch reports whether branch is ws's own: fab/<ws>/<n>-<slug>, not a
// workstream's inside it (fab/<ws>/<child>/...).
func ownBranch(ws, branch string) bool {
	rest, ok := strings.CutPrefix(branch, "fab/"+ws+"/")
	return ok && rest != "" && !strings.Contains(rest, "/")
}

// ruleOnlyFor reports whether every subject of rule names a branch of a
// workstream in gone (exactly, no {ws}), so that no workstream kept can
// match it: a rule "Always allow this" wrote for one of them, say.
func ruleOnlyFor(rule PromptRule, gone map[string]bool, kept []string) bool {
	if len(rule.Subject) == 0 {
		return false
	}
	for _, s := range rule.Subject {
		ws, wild, ok := ruleBranchWorkstream(s)
		if ok {
			if !gone[ws] {
				return false
			}
			// A glob right after the path matches the branches of
			// workstreams inside it too.
			if wild && slices.ContainsFunc(kept, func(k string) bool { return InScope(k, ws) }) {
				return false
			}
			continue
		}
		if strings.Contains(s, "{ws}") {
			return false
		}
		_, rest, found := strings.Cut(s, "refs/heads/fab/")
		if !found {
			return false
		}
		branch := "fab/" + rest
		matched := false
		for id := range gone {
			if ownBranch(id, branch) {
				matched = true
				break
			}
		}
		if !matched || slices.ContainsFunc(kept, func(k string) bool { return ownBranch(k, branch) }) {
			return false
		}
	}
	return true
}

// ruleBranchWorkstream is the workstream whose branch a subject pattern
// names (".. @ refs/heads/fab/<ws>/<n>-<slug>"); wild if a glob follows the
// path where a branch's segment would be.
func ruleBranchWorkstream(pattern string) (ws string, wild, ok bool) {
	if strings.Contains(pattern, "{ws}") {
		return "", false, false
	}
	_, rest, found := strings.Cut(pattern, "refs/heads/fab/")
	if !found {
		return "", false, false
	}
	var segs []string
	for _, seg := range strings.Split(rest, "/") {
		if branchSegmentRE.MatchString(seg) {
			break
		}
		if strings.ContainsAny(seg, globMeta) {
			wild = true
			break
		}
		segs = append(segs, seg)
	}
	if len(segs) == 0 || len(segs) == len(strings.Split(rest, "/")) {
		return "", false, false // no branch after the path
	}
	return strings.Join(segs, "/"), wild, true
}

// PreviewDelete is what a deletion of kind ("note", "workstream" or
// "scope") at root would remove, with its token.
func (r *Runner) PreviewDelete(ctx context.Context, kind, root string) (DeletePreview, error) {
	return r.planDelete(ctx, kind, root, true)
}

// Delete deletes what PreviewDelete listed, if o.Token is still its token:
// it stops its workstreams (their steps, agents, prompts and sessions),
// does on GitHub what o opts in to, removes the rows and files, rewrites
// what refers to the set from outside, and records one feed entry.
func (r *Runner) Delete(ctx context.Context, kind, root string, o DeleteOptions) (DeleteResult, error) {
	res := DeleteResult{Closed: []DeletePull{}, DeletedBranches: []DeleteBranch{}, Errors: []string{}}
	r.deleteMu.Lock()
	defer r.deleteMu.Unlock()
	// Once it starts, it finishes, even if the asker goes.
	ctx = context.WithoutCancel(ctx)
	before, err := r.planDelete(ctx, kind, root, false)
	if err != nil {
		return res, err
	}
	if o.Token == "" || o.Token != before.Token {
		p, _ := r.planDelete(ctx, kind, root, true)
		return res, &ErrDeleteChanged{Preview: p, Missing: o.Token == ""}
	}
	var wss []string
	for _, w := range before.Workstreams {
		wss = append(wss, w.ID)
	}
	r.setDeleting(wss, true)
	defer r.setDeleting(wss, false)
	for _, ws := range wss {
		res.Errors = append(res.Errors, r.stopForDelete(ctx, ws)...)
	}
	// The set as it is now that they are stopped: what they wrote on the
	// way goes with them. GitHub is read again only if asked to act there.
	onGitHub := o.CloseDraftPRs || o.DeleteBranches
	p, err := r.planDelete(ctx, kind, root, onGitHub)
	if err != nil {
		return res, err
	}
	if !slices.Equal(p.Citations, before.Citations) {
		return res, &ErrDeleteChanged{Preview: p}
	}
	res.Deleted = p
	if onGitHub && p.GitHub.Error != "" {
		res.Errors = append(res.Errors, strings.Join(p.GitHub.forges, ", ")+": "+p.GitHub.Error)
	}
	if onGitHub && p.GitHub.Checked {
		r.deleteOnForge(ctx, p.GitHub, o, &res)
	}
	if err := r.Store.applyDelete(ctx, p, res); err != nil {
		var changed *ErrDeleteChanged
		if errors.As(err, &changed) {
			changed.Preview, _ = r.planDelete(ctx, kind, root, true)
		}
		return res, err
	}
	for _, w := range p.Workstreams {
		for _, f := range w.Files {
			if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
				res.Errors = append(res.Errors, err.Error())
			}
		}
		for _, dir := range []string{r.ReportsDir, r.AttachmentsDir} {
			if dir != "" && validWSName(w.filesID) {
				// What is left: the directories the files were in.
				removeEmptyDirs(filepath.Join(dir, wsFile(w.filesID)))
			}
		}
		r.forgetWorkstream(w.ID)
	}
	if len(p.Rules) > 0 {
		var rules []PromptRule
		for _, rule := range p.Rules {
			rules = append(rules, rule.rule)
		}
		if err := r.Rules.Remove(rules); err != nil {
			res.Errors = append(res.Errors, "fab.toml: "+err.Error())
		}
	}
	log.Printf("deleted %s %s: %d notes, %d workstreams, %d feed entries, %d files", kind, p.Root, p.Counts.Notes, p.Counts.Workstreams, p.Counts.Feed, p.Counts.Files)
	r.publish()
	return res, nil
}

// removeEmptyDirs removes dir and the directories under it, if they hold
// no file.
func removeEmptyDirs(dir string) {
	var dirs []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	for i := len(dirs) - 1; i >= 0; i-- {
		os.Remove(dirs[i]) // only if empty
	}
}

// deleteOnForge closes the open drafts and deletes the branches o opts in
// to. A branch with an open draft is deleted only once the draft closed; one
// with an open non-draft or a merged pull request never is (onForge).
func (r *Runner) deleteOnForge(ctx context.Context, g DeleteGitHub, o DeleteOptions, res *DeleteResult) {
	closed := map[string]bool{}
	if o.CloseDraftPRs {
		for _, pr := range g.Pulls {
			if !pr.Closable {
				continue
			}
			err := r.closeDraft(ctx, pr)
			if err != nil {
				res.Errors = append(res.Errors, err.Error())
				continue
			}
			headRepo := pr.HeadRepo
			if headRepo == "" {
				headRepo = pr.Repo
			}
			closed[fmt.Sprintf("%s:%s#%d", headRepo, pr.Branch, pr.Number)] = true
			res.Closed = append(res.Closed, pr)
		}
	}
	if !o.DeleteBranches {
		return
	}
	for _, b := range g.Branches {
		if !b.Deletable {
			continue
		}
		open := false
		for _, n := range b.Drafts {
			if !closed[fmt.Sprintf("%s:%s#%d", b.Repo, b.Name, n)] {
				open = true
			}
		}
		if open {
			res.Errors = append(res.Errors, fmt.Sprintf("kept branch %s: its draft %s is still open", b.Name, joinNumbers(b.Drafts)))
			continue
		}
		gctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		forge, err := r.forge(b.Repo)
		if err == nil {
			err = forge.DeleteBranch(gctx, b.Repo, b.Name)
		}
		cancel()
		if err != nil {
			res.Errors = append(res.Errors, err.Error())
			continue
		}
		res.DeletedBranches = append(res.DeletedBranches, b)
	}
}

// applyDelete removes p's set from fab.db in one transaction: its notes
// with their revisions, its workstreams' rows, its feed entries and grants;
// rewrites the notes outside it that refer to it (a revision each); and
// records the deletion in the feed, without its content.
func (s *Store) applyDelete(ctx context.Context, p DeletePreview, res DeleteResult) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Direct deletion can spend time stopping work and contacting GitHub.
	// Proposal acceptance already checks its preview inside the transaction.
	var ids []string
	for _, n := range p.Notes {
		ids = append(ids, n.ID)
	}
	citations, err := deleteCitations(ctx, tx, jsonList(ids))
	if err != nil {
		return err
	}
	if !slices.Equal(citations, p.Citations) {
		return &ErrDeleteChanged{}
	}
	if err := applyDeleteTx(ctx, tx, p, res); err != nil {
		return err
	}
	return tx.Commit()
}

func applyDeleteTx(ctx context.Context, tx *sql.Tx, p DeletePreview, res DeleteResult) error {
	var noteIDs, wsIDs, grants []string
	gone := map[string]bool{}
	for _, n := range p.Notes {
		noteIDs = append(noteIDs, n.ID)
		gone[n.ID] = true
	}
	// A new question or result may have arrived since the preview.
	x, err := taskOwnership(ctx, tx)
	if err != nil {
		return err
	}
	if reason := x.ownershipConflict("", gone); reason != "" {
		return ErrInvalidDelete{reason}
	}
	for _, w := range p.Workstreams {
		wsIDs = append(wsIDs, w.ID)
	}
	for _, g := range p.Grants {
		grants = append(grants, g.Key)
	}
	notes, ws := jsonList(noteIDs), jsonList(wsIDs)
	if err := endWatches(ctx, tx, ws); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM feed WHERE `+feedOf, ws, notes); err != nil {
		return err
	}
	for _, q := range []string{
		`DELETE FROM former_paths WHERE id IN (SELECT value FROM json_each(?1))`,
		`DELETE FROM finding_links WHERE task IN (SELECT value FROM json_each(?1))`,
		`DELETE FROM notes WHERE id IN (SELECT value FROM json_each(?1))`,
		`DELETE FROM note_revisions WHERE id IN (SELECT value FROM json_each(?1))`,
	} {
		if _, err := tx.ExecContext(ctx, q, notes); err != nil {
			return err
		}
	}
	for _, table := range []string{"workstreams", "events", "steps", "agents", "questions", "reports", "ws_sessions", "prompts", "reviews", "finding_links", "delivery_grants", "draft_diffs", "submissions", "final_reports", "notifications"} {
		col := "ws"
		if table == "workstreams" {
			col = "id"
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+col+` IN (SELECT value FROM json_each(?1))`, ws); err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM prompt_grants WHERE persistent_key IN (SELECT value FROM json_each(?1))`, jsonList(grants)); err != nil {
		return err
	}
	// The notes outside that referred to it: one revision each, without
	// the edges and labels.
	type refDrops struct {
		blockedBy []string
		context   []string
		labels    []string
	}
	refs := map[string]*refDrops{}
	var order []string
	entry := func(id string) *refDrops {
		if refs[id] == nil {
			refs[id] = &refDrops{}
			order = append(order, id)
		}
		return refs[id]
	}
	for _, ref := range p.BlockedBy {
		e := entry(ref.ID)
		e.blockedBy = append(e.blockedBy, ref.Drops...)
	}
	for _, ref := range p.Context {
		e := entry(ref.ID)
		e.context = append(e.context, ref.Drops...)
	}
	for _, ref := range p.Labelled {
		e := entry(ref.ID)
		if ref.Label != "" {
			e.labels = append(e.labels, ref.Label)
		}
	}
	for _, id := range order {
		ref := refs[id]
		n, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id = ?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		} else if err != nil {
			return err
		}
		n.BlockedBy = slices.DeleteFunc(slices.Clone(n.BlockedBy), func(b string) bool { return slices.Contains(ref.blockedBy, b) })
		n.Context = slices.DeleteFunc(slices.Clone(n.Context), func(c string) bool { return slices.Contains(ref.context, c) })
		n.Labels = slices.DeleteFunc(slices.Clone(n.Labels), func(l string) bool { return slices.Contains(ref.labels, l) })
		// putNote keeps the labels a note had: drop them from it first.
		raw, _ := json.Marshal(nonNil(n.Labels))
		if _, err := tx.ExecContext(ctx, `UPDATE notes SET labels = ? WHERE id = ?`, string(raw), id); err != nil {
			return err
		}
		if _, err := putNote(ctx, tx, n, "note.recorded"); err != nil {
			return fmt.Errorf("rewrite %s: %w", id, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM private_images WHERE id NOT IN referenced_images`); err != nil {
		return err
	}
	record := map[string]any{"kind": p.Kind, "root": p.Root, "counts": p.Counts,
		"github": map[string]int{"closed": len(res.Closed), "deletedBranches": len(res.DeletedBranches)}}
	return addFeed(ctx, tx, "", "deleted", record)
}

// setDeleting marks wss as being deleted (or not): no step of them starts,
// and their workers leave them be.
func (r *Runner) setDeleting(wss []string, on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleting == nil {
		r.deleting = map[string]bool{}
	}
	for _, ws := range wss {
		if on {
			r.deleting[ws] = true
		} else {
			delete(r.deleting, ws)
		}
	}
}

func (r *Runner) isDeleting(ws string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deleting[ws]
}

// stopForDelete stops what ws runs, for its deletion: its step in flight is
// cancelled (and waited for), its live agents stopped, its pending prompts
// cancelled, and its session released. It returns what went wrong.
func (r *Runner) stopForDelete(ctx context.Context, ws string) []string {
	var errs []string
	r.mu.Lock()
	if cancel := r.stepCancel[ws]; cancel != nil {
		cancel()
	}
	r.mu.Unlock()
	for deadline := time.Now().Add(30 * time.Second); ; {
		r.mu.Lock()
		busy := r.stepping[ws]
		r.mu.Unlock()
		if !busy {
			break
		}
		if time.Now().After(deadline) {
			errs = append(errs, ws+": its step didn't stop within 30s")
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.unwatch(ws, nil)
	agents, err := r.Store.Agents(ctx, ws)
	if err != nil {
		errs = append(errs, err.Error())
	}
	for _, a := range agents {
		if a.State == "STOPPED" || a.State == "LOST" || a.State == "RELEASED" {
			continue
		}
		if r.Agents != nil {
			sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := r.Agents.Stop(sctx, a.Handle)
			cancel()
			if err != nil {
				var gqlErr GraphQLErrors
				if !errors.As(err, &gqlErr) {
					errs = append(errs, fmt.Sprintf("stop %s: %v", a.Handle, err))
				}
				// The engine answered: it is gone already.
			}
		}
		r.Store.SetAgentState(ctx, a.Handle, "STOPPED", "")
	}
	r.stopPromptWatch(ws)
	if ps, err := r.Store.Prompts(ctx, PromptQuery{WS: ws, Pending: true}); err == nil {
		for _, p := range ps {
			r.Store.ResolvePrompt(ctx, ws, p.ID, "canceled", "", "", "its workstream was deleted")
		}
	}
	if r.Sessions != nil {
		r.release(ctx, ws)
	}
	return errs
}

// stopPromptWatch stops following ws's prompt queue.
func (r *Runner) stopPromptWatch(ws string) {
	r.prompts.mu.Lock()
	if w := r.prompts.watches[ws]; w != nil {
		w.cancel()
		delete(r.prompts.watches, ws)
	}
	delete(r.prompts.status, ws)
	r.prompts.mu.Unlock()
}

// forgetWorkstream drops what the runner keeps in memory of a deleted ws.
func (r *Runner) forgetWorkstream(ws string) {
	r.mu.Lock()
	delete(r.released, ws)
	delete(r.pullErrs, ws)
	r.mu.Unlock()
}
