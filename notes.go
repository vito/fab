package fab

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Notes: the ./context successor (design v4 §5). Agents write short records
// on purpose with the notes module's writeNote(), which posts here; fab keeps the
// latest revision of each id plus its history, and folds them into a brief.
// One id names a note for its whole life: a QUESTION is answered by a
// DECISION under the same id; evidence can support it without implying work.
//
// Ids are paths, and a note's scope is its id's parent (scopes.go): a
// workstream is the TASK note at its path. A QUESTION may be blocking (its
// scope's work waits on it), and a TASK or a follow-on QUESTION may be
// blockedBy notes in other scopes; what is BLOCKED, and how much an answer
// unblocks (its leverage), is derived, never written (NoteIndex).
const notesSchema = `
-- Reserved, not aliases for lookup. A workstream keeps its files at
-- its original path so moving it needs no filesystem transaction.
CREATE TABLE IF NOT EXISTS former_paths (
	old   TEXT PRIMARY KEY,
	id    TEXT NOT NULL,
	files INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS former_paths_id ON former_paths (id);
CREATE TABLE IF NOT EXISTS notes (
	id          TEXT PRIMARY KEY,
	rev         INTEGER NOT NULL,
	kind        TEXT NOT NULL,
	text        TEXT NOT NULL,
	by          TEXT NOT NULL,
	status      TEXT NOT NULL,
	evidence    TEXT NOT NULL DEFAULT '[]',
	options     TEXT NOT NULL DEFAULT '[]',
	recommended TEXT NOT NULL DEFAULT '',
	design      INTEGER NOT NULL DEFAULT 0,
	labels      TEXT NOT NULL DEFAULT '[]',
	agent       TEXT NOT NULL DEFAULT '', -- a handle holding on the answer
	created_at  TEXT NOT NULL,
	updated_at  TEXT NOT NULL,
	blocking    INTEGER NOT NULL DEFAULT 0, -- a QUESTION its scope's work waits on
	blocked_by  TEXT NOT NULL DEFAULT '[]', -- notes (in other scopes) it waits on
	context     TEXT NOT NULL DEFAULT '[]'  -- non-blocking cross-scope context paths
);
CREATE INDEX IF NOT EXISTS notes_open_questions ON notes (id) WHERE kind='QUESTION' AND status IN ('OPEN','BLOCKED');
CREATE TABLE IF NOT EXISTS note_revisions (
	seq    INTEGER PRIMARY KEY AUTOINCREMENT,
	id     TEXT NOT NULL,
	rev    INTEGER NOT NULL,
	record TEXT NOT NULL,                -- the Note JSON as of this revision
	at     TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS note_revisions_id ON note_revisions (id, rev);
-- Keep no copy of the note. Even after deletion the nonce is spent.
CREATE TABLE IF NOT EXISTS note_requests (
	nonce  TEXT PRIMARY KEY,
	digest BLOB NOT NULL,
	seq    INTEGER NOT NULL
);
`

// Note is one revision of a note.
type Note struct {
	// Read-only. Links resolve explicit Evidence entries at read time.
	Citation string      `json:"citation,omitempty"`
	Links    []*noteLink `json:"links,omitempty"`
	// EvidenceURLs are the web pages of the pull requests Evidence names
	// as <repo>#N, by entry.
	EvidenceURLs map[string]string `json:"evidenceUrls,omitempty"`

	Files       []FileRef  `json:"files,omitempty"`
	Images      []ImageRef `json:"images,omitempty"`
	ID          string     `json:"id"`
	Rev         int        `json:"rev"`
	Kind        string     `json:"kind"`   // QUESTION | DECISION | TASK | RESULT
	Text        string     `json:"text"`   // short Markdown; a TASK's first line is its title
	By          string     `json:"by"`     // USER | AGENT
	Status      string     `json:"status"` // OPEN | DONE | DROPPED (BLOCKED only on notes from before it was derived)
	Evidence    []string   `json:"evidence"`
	Options     []string   `json:"options"`
	Recommended string     `json:"recommended,omitempty"`
	Design      bool       `json:"design"`
	Labels      []string   `json:"labels"`
	Agent       string     `json:"agent,omitempty"`
	// Blocking marks a QUESTION its scope's work waits on: the TASK
	// enclosing it is BLOCKED until it is answered. The asker (the waiting
	// side) sets it.
	Blocking bool `json:"blocking"`
	// BlockedBy are notes in other scopes this TASK (or follow-on
	// QUESTION) waits on, written when it is created. Never on knowledge.
	BlockedBy []string `json:"blockedBy"`
	// Context are non-blocking paths (notes or namespaces) outside this
	// scope whose direct decisions or results this TASK (or QUESTION) needs.
	// Never on knowledge.
	Context   []string  `json:"context"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func knowledge(kind string) bool { return kind == "DECISION" || kind == "RESULT" }

// Results have their own identities. In particular, replacing a TASK with
// its output would silently release everything waiting on the TASK.
func (n Note) checkRevision(old Note) error {
	if old.Kind != "" && (old.Kind == "RESULT") != (n.Kind == "RESULT") {
		return ErrInvalidNote{"a RESULT needs its own path beneath a TASK"}
	}
	return nil
}

// NeedsAnswer reports whether the note is an open question.
func (n Note) NeedsAnswer() bool {
	return n.Kind == "QUESTION" && (n.Status == "OPEN" || n.Status == "BLOCKED")
}

// Even a new QUESTION recorded as DROPPED needs a TASK. Editing an
// existing QUESTION only requires one when reopening it.
func (n Note) newOrReopenedQuestion(old *Note) bool {
	return n.Kind == "QUESTION" && (old == nil || old.Kind != "QUESTION" || n.NeedsAnswer() && !old.NeedsAnswer())
}

// WS is the workstream a note is labeled with (ws:<id>), if any: notes
// from before scopes (and from notes modules in sessions held since) carry
// one. A note's scope says the same thing now.
func (n Note) WS() string {
	for _, l := range n.Labels {
		if ws, ok := strings.CutPrefix(l, "ws:"); ok {
			return ws
		}
	}
	return ""
}

// NoteInput is a note as posted. Design is a pointer: an unflagged
// QUESTION is the owner's. Blocking, BlockedBy and Context left out of a new
// revision keep the last one's.
type NoteInput struct {
	Conversation string `json:"conversation,omitempty"` // source of new image references
	Turn         int    `json:"turn,omitempty"`

	writer             string     // builder grant from the request header, never part of a revision
	nonce              string     // keyed callback route only
	batch              *fileBatch // only from the binary route, never client-supplied references
	pendingContextConv string     // proposal accept only: conversation whose pending drafts may satisfy context

	Images      []ImageRef    `json:"images"`
	Uploads     []ImageUpload `json:"uploads,omitempty"`
	ID          string        `json:"id"`
	Kind        string        `json:"kind"`
	Text        string        `json:"text"`
	By          string        `json:"by"`
	Status      string        `json:"status"`
	Evidence    []string      `json:"evidence"`
	Options     []string      `json:"options"`
	Recommended string        `json:"recommended"`
	Design      *bool         `json:"design"`
	Labels      []string      `json:"labels"`
	Agent       string        `json:"agent"`
	KeepAgent   bool          `json:"keepAgent"` // edit an open question without changing the answer recipient
	Blocking    *bool         `json:"blocking"`
	BlockedBy   []string      `json:"blockedBy"`
	Context     []string      `json:"context"`
}

// ErrInvalidNote is a note that breaks the rules.
type ErrInvalidNote struct{ Reason string }

func (e ErrInvalidNote) Error() string { return "invalid note: " + e.Reason }

// normalize validates in and fills defaults.
func (in NoteInput) normalize() (Note, error) {
	bad := func(f string, a ...any) (Note, error) { return Note{}, ErrInvalidNote{fmt.Sprintf(f, a...)} }
	n := Note{
		ID: strings.Trim(strings.TrimSpace(in.ID), "/"), Kind: strings.ToUpper(in.Kind), Text: strings.TrimSpace(in.Text),
		By: strings.ToUpper(in.By), Status: strings.ToUpper(in.Status),
		Evidence: nonNil(in.Evidence), Options: nonNil(in.Options), Recommended: in.Recommended,
		Agent: in.Agent, Blocking: in.Blocking != nil && *in.Blocking,
	}
	if n.ID == "" || n.Text == "" {
		return bad("id and text are required")
	}
	if !slices.Contains([]string{"QUESTION", "DECISION", "TASK", "RESULT"}, n.Kind) {
		return bad("kind %q is not QUESTION, DECISION, TASK or RESULT", in.Kind)
	}
	if n.Kind == "RESULT" && (n.Status == "DONE" || n.Status == "BLOCKED") {
		return bad("a RESULT takes only OPEN or DROPPED")
	}
	if n.By == "" {
		n.By = "AGENT"
	}
	if n.By != "USER" && n.By != "AGENT" {
		return bad("by %q is not USER or AGENT", in.By)
	}
	if n.Status == "" {
		n.Status = "OPEN"
	}
	if n.Status == "BLOCKED" {
		// BLOCKED is derived (a blocking QUESTION, a TASK's blockedBy), never
		// written; notes modules from before still offer it: it is OPEN.
		n.Status = "OPEN"
	}
	if !slices.Contains([]string{"OPEN", "DONE", "DROPPED"}, n.Status) {
		return bad("status %q is not OPEN, DONE or DROPPED", in.Status)
	}
	if n.Status == "DONE" && len(n.Evidence) == 0 {
		return bad("DONE needs evidence (a commit, PR, check, span or RESULT path)")
	}
	if n.Kind == "QUESTION" {
		n.Design = in.Design == nil || *in.Design // an unflagged question is yours
		if n.Recommended != "" && len(n.Options) > 0 && !slices.Contains(n.Options, n.Recommended) {
			return bad("recommended %q is not one of the options", n.Recommended)
		}
	} else if len(n.Options) > 0 || n.Recommended != "" || (in.Design != nil && *in.Design) {
		return bad("options, recommended and design are for QUESTIONs only")
	}
	if n.Kind != "QUESTION" && n.Blocking {
		return bad("blocking is for QUESTIONs only: a TASK waits on what it is blockedBy")
	}
	if in.BlockedBy != nil {
		if knowledge(n.Kind) && len(in.BlockedBy) > 0 {
			return bad("a %s is never blocked", n.Kind)
		}
		n.BlockedBy = []string{}
		for _, b := range in.BlockedBy {
			b = strings.Trim(strings.TrimSpace(b), "/")
			if b == "" || slices.Contains(n.BlockedBy, b) {
				continue
			}
			if b == n.ID {
				return bad("%s can't be blocked by itself", n.ID)
			}
			n.BlockedBy = append(n.BlockedBy, b)
		}
	}
	if in.Context != nil {
		if knowledge(n.Kind) && len(in.Context) > 0 {
			return bad("a %s cannot have context links", n.Kind)
		}
		cleaned, err := cleanContextRefs(n.ID, in.Context, n.BlockedBy)
		if err != nil {
			return Note{}, err
		}
		n.Context = cleaned
	}
	n.Labels = mergeLabels(nil, in.Labels)
	// A note is on one branch: the one it was last revised on.
	branch := ""
	for _, l := range n.Labels {
		if l == "branch:" {
			return bad("label %q names no branch", l)
		}
		if strings.HasPrefix(l, "branch:") {
			if branch != "" {
				return bad("labels name two branches, %s and %s", branch, l)
			}
			branch = l
		}
	}
	return n, nil
}

func validateContextRef(id, c string, blockedBy []string) error {
	if c == id {
		return ErrInvalidNote{fmt.Sprintf("%s can't list itself in context", id)}
	}
	if InScope(id, c) {
		return ErrInvalidNote{fmt.Sprintf("context %s is an ancestor of %s (already inherited by scope; omit it)", c, id)}
	}
	if InScope(c, id) {
		return ErrInvalidNote{fmt.Sprintf("context %s is inside %s (already in this scope; omit it)", c, id)}
	}
	if slices.Contains(blockedBy, c) {
		return ErrInvalidNote{fmt.Sprintf("context %s is already in blockedBy (blockedBy already folds its decisions; don't duplicate it in context)", c)}
	}
	return nil
}

func validateContextRefs(id string, contextRefs, blockedBy []string) error {
	for _, c := range contextRefs {
		if err := validateContextRef(id, c, blockedBy); err != nil {
			return err
		}
	}
	return nil
}

func cleanContextRefs(id string, raw, blockedBy []string) ([]string, error) {
	out := []string{}
	for _, c := range raw {
		c = strings.Trim(strings.TrimSpace(c), "/")
		if c == "" || slices.Contains(out, c) {
			continue
		}
		if err := validateContextRef(id, c, blockedBy); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// contextTargetExists reports whether target names an existing note or a
// namespace containing at least one note. Use substr instead of GLOB/LIKE so
// metacharacters cannot match unrelated paths.
func contextTargetExists(ctx context.Context, tx *sql.Tx, target string) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM notes WHERE id = ?1 OR (length(id) > length(?1) AND substr(id, 1, length(?1) + 1) = ?1 || '/'))`, target).Scan(&ok)
	return ok, err
}

// pendingContextTargetExists reports whether conversation convID has a
// pending note draft (not a move/deletion operation, and not selfID) at
// target or under target/. Used on proposal acceptance so mutually
// referencing drafts can be accepted sequentially without deadlocking.
func pendingContextTargetExists(ctx context.Context, tx *sql.Tx, convID, selfID, target string) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM conversation_proposals
		WHERE conversation = ?1 AND pending
		  AND json_extract(record, '$.operation') IS NULL
		  AND target <> ?2
		  AND (target = ?3 OR (length(target) > length(?3) AND substr(target, 1, length(?3) + 1) = ?3 || '/'))
	)`, convID, selfID, target).Scan(&ok)
	return ok, err
}

// mergeLabels is old followed by the labels of add it lacks, trimmed, with
// no blanks or repeats. A branch: label in add replaces old's: a note
// revised on a later branch of a stack moves to it.
func mergeLabels(old, add []string) []string {
	moved := slices.ContainsFunc(add, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "branch:") })
	seen := map[string]bool{}
	out := []string{}
	for i, l := range slices.Concat(old, add) {
		l = strings.TrimSpace(l)
		if moved && i < len(old) && strings.HasPrefix(l, "branch:") {
			continue
		}
		if l != "" && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}

// Receipt is the one line writeNote() returns.
func (n Note) Receipt() string {
	var b strings.Builder
	fmt.Fprintf(&b, "noted %s (rev %d): %s %s", n.ID, n.Rev, n.Kind, n.Status)
	if n.NeedsAnswer() {
		if n.Design {
			b.WriteString(", the owner's to answer")
		} else {
			b.WriteString(", engineering")
		}
		if n.Blocking {
			if s := ScopeOf(n.ID); s != "" {
				b.WriteString(", blocking " + s)
			} else {
				b.WriteString(", blocking")
			}
		}
	}
	if len(n.BlockedBy) > 0 {
		b.WriteString(" · blocked by " + strings.Join(n.BlockedBy, ", "))
	}
	if len(n.Context) > 0 {
		b.WriteString(" · context " + strings.Join(n.Context, ", "))
	}
	if len(n.Labels) > 0 {
		b.WriteString(" · " + strings.Join(n.Labels, " "))
	}
	return b.String()
}

const noteCols = `id, rev, kind, text, by, status, evidence, options, recommended, design, labels, agent, created_at, updated_at, blocking, blocked_by, context, images, files`

func scanNote(sc interface{ Scan(...any) error }) (Note, error) {
	var n Note
	var ev, opts, labels, blockedBy, contextRefs, c, u string
	var images, files string
	err := sc.Scan(&n.ID, &n.Rev, &n.Kind, &n.Text, &n.By, &n.Status, &ev, &opts, &n.Recommended, &n.Design, &labels, &n.Agent, &c, &u, &n.Blocking, &blockedBy, &contextRefs, &images, &files)
	if err == nil {
		err = json.Unmarshal([]byte(files), &n.Files)
	}
	if err == nil {
		err = json.Unmarshal([]byte(images), &n.Images)
	}
	json.Unmarshal([]byte(ev), &n.Evidence)
	json.Unmarshal([]byte(opts), &n.Options)
	json.Unmarshal([]byte(labels), &n.Labels)
	json.Unmarshal([]byte(blockedBy), &n.BlockedBy)
	json.Unmarshal([]byte(contextRefs), &n.Context)
	n.Evidence, n.Options, n.Labels, n.BlockedBy, n.Context = nonNil(n.Evidence), nonNil(n.Options), nonNil(n.Labels), nonNil(n.BlockedBy), nonNil(n.Context)
	n.CreatedAt, n.UpdatedAt = parseT(c), parseT(u)
	return n, err
}

// PutNote records a revision of a note, as an agent (or anyone) posts it.
// A new id must be a valid path; its blockedBy must name notes that exist.
// A workstream's TASK is fab's to write.
func (s *Store) PutNote(ctx context.Context, in NoteInput) (Note, error) {
	n, err := in.normalize()
	if err != nil {
		return n, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return n, err
	}
	defer tx.Rollback()
	n, err = s.recordNote(ctx, tx, in, n)
	if err != nil {
		return n, err
	}
	return n, tx.Commit()
}

// recordNote also runs inside the transaction consuming a reviewed proposal.
func (s *Store) recordNote(ctx context.Context, tx *sql.Tx, in NoteInput, n Note) (Note, error) {
	// Check the normalized request against the grant in this transaction,
	// before returning even a cached receipt.
	if in.writer != "" {
		ws, err := builderNoteScope(ctx, tx, in.writer)
		if err != nil {
			return n, err
		}
		if n.By != "AGENT" {
			return n, ErrInvalidNote{"builders can only record notes by: AGENT, never by: USER"}
		}
		if n.Kind == "DECISION" && !strings.HasPrefix(n.ID, ws+"/") {
			return n, ErrInvalidNote{"keep builder decisions under " + ws + "/* or ask a blocking QUESTION for an owner or broader decision"}
		}
	}
	// The immediate transaction serializes retries with the original write.
	// Return that revision, even if someone has since edited the note.
	var digest [sha256.Size]byte
	if in.nonce != "" {
		if in.batch != nil {
			// Bind the nonce to the manifest and all bytes, including
			// the distinction between preserve (null) and clear ([]).
			digest = in.batch.digest
		} else {
			body, _ := json.Marshal(in)
			digest = sha256.Sum256(body)
		}
		var record []byte
		err := tx.QueryRowContext(ctx, `SELECT r.record FROM note_requests q
			LEFT JOIN note_revisions r ON r.seq = q.seq AND q.digest = ? WHERE q.nonce = ?`, digest[:], in.nonce).Scan(&record)
		switch {
		case errors.Is(err, sql.ErrNoRows): // new request
		case err != nil:
			return n, err
		case record == nil:
			return n, ErrInvalidNote{"nonce already used or revision removed"}
		default:
			var saved Note
			err := json.Unmarshal(record, &saved)
			if err == nil && in.batch != nil {
				// A receipt proves the revision exists, not that every
				// blob survived a restore. Recheck or replace missing bytes.
				err = s.blobs.publish(ctx, in.batch)
			}
			return saved, err
		}
	}
	isWS := func(id string) (bool, error) {
		var k int
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workstreams WHERE id = ?`, id).Scan(&k)
		return k > 0, err
	}
	exists := func(id string) (bool, error) {
		var k int
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM notes WHERE id = ?`, id).Scan(&k)
		return k > 0, err
	}
	// A notes module from before scopes (in a session held since) labels
	// its workstream's notes ws:<id> but names them by topic: they belong
	// in the workstream's scope, where the migration moved earlier ones.
	// Grant-bearing clients already resolve paths; never let a label
	// redirect a validated builder write into another workstream.
	if ws := n.WS(); in.writer == "" && ws != "" && !InScope(n.ID, ws) {
		w, err := isWS(ws)
		if err != nil {
			return n, err
		}
		here, err := exists(n.ID)
		if err != nil {
			return n, err
		}
		moved, err := exists(ws + "/" + n.ID)
		if err != nil {
			return n, err
		}
		if w && (moved || !here) {
			n.ID = ws + "/" + n.ID
		}
	}
	if w, err := isWS(n.ID); err != nil {
		return n, err
	} else if w {
		return n, ErrInvalidNote{fmt.Sprintf("%s is a workstream's TASK, which fab keeps: write notes inside it (%s/<slug>), or steer the workstream", n.ID, n.ID)}
	}
	old, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id = ?`, n.ID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var reserved bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM former_paths WHERE old = ?)`, n.ID).Scan(&reserved); err != nil {
			return n, err
		}
		if reserved {
			return n, ErrInvalidNote{n.ID + " is reserved by a previous move"}
		}
		// Ids from before paths stay revisable; a new one must be a path.
		if err := ValidPath(n.ID); err != nil {
			return n, ErrInvalidNote{"id " + err.Error()}
		}
	case err != nil:
		return n, err
	default:
		if ownDecision(ctx) != "" && old.Kind == "DECISION" && old.By == "USER" {
			return n, ErrInvalidNote{n.ID + " is the owner's decision: propose a change instead of rewriting it"}
		}
		if old.Kind == "RESULT" {
			var managed bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM final_reports f JOIN note_revisions n ON n.seq=f.seq WHERE n.id=?)`, n.ID).Scan(&managed); err != nil {
				return n, err
			}
			if managed {
				return n, ErrInvalidNote{n.ID + " is a workstream's final report, which fab keeps"}
			}
		}
		// Keep the waiting agent when the owner edits an open question.
		// Read it here, not in the client: another revision can reassign it.
		if in.KeepAgent && n.Agent == "" && old.NeedsAnswer() && n.NeedsAnswer() {
			n.Agent = old.Agent
		}
		if in.Blocking == nil && n.Kind == "QUESTION" {
			n.Blocking = old.Blocking
		}
		if in.BlockedBy == nil && !knowledge(n.Kind) {
			n.BlockedBy = old.BlockedBy
		}
		if in.Context == nil && !knowledge(n.Kind) {
			n.Context = old.Context
		}
	}
	for _, b := range n.BlockedBy {
		var k int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM notes WHERE id = ?`, b).Scan(&k); err != nil {
			return n, err
		}
		if k == 0 {
			return n, ErrInvalidNote{fmt.Sprintf("blockedBy %s: no such note", b)}
		}
	}
	if !knowledge(n.Kind) {
		if in.Context != nil {
			if err := validateContextRefs(n.ID, n.Context, n.BlockedBy); err != nil {
				return n, err
			}
		} else if in.BlockedBy != nil {
			for _, c := range n.Context {
				if slices.Contains(n.BlockedBy, c) {
					return n, ErrInvalidNote{fmt.Sprintf("context %s is already in blockedBy (blockedBy already folds its decisions; don't duplicate it in context)", c)}
				}
			}
		}
		for _, c := range n.Context {
			if in.Context == nil && slices.Contains(old.Context, c) {
				continue
			}
			ok, err := contextTargetExists(ctx, tx, c)
			if err != nil {
				return n, err
			}
			if !ok && in.pendingContextConv != "" {
				ok, err = pendingContextTargetExists(ctx, tx, in.pendingContextConv, n.ID, c)
				if err != nil {
					return n, err
				}
			}
			if !ok {
				return n, ErrInvalidNote{fmt.Sprintf("context %s: no such note or scope", c)}
			}
		}
	}
	switch {
	case in.Uploads != nil && in.Images != nil:
		return n, ErrInvalidNote{"choose uploads or existing images"}
	case in.Uploads != nil:
		n.Images, err = storeImages(ctx, tx, in.Uploads)
	case in.Images != nil:
		if len(in.Images) > 0 && in.Conversation != "" {
			if err := checkImageTurn(ctx, tx, in.Conversation, in.Turn); err != nil {
				return n, err
			}
		}
		n.Images = in.Images
		err = checkImageRefs(ctx, tx, in.Conversation, &old, n.Images)
	default:
		// Accepted proposals carry their already reviewed references on n.
		err = checkImages(ctx, tx, n.Images)
	}
	if err != nil {
		return n, err
	}
	if in.batch != nil {
		n.Files = in.batch.refs
	}
	// Capture what this writer supplied, not the merged labels. Chief
	// edits and proposals (KeepAgent) may retain a builder's metadata.
	var askSource string
	if n.NeedsAnswer() && n.By == "AGENT" && !in.KeepAgent {
		switch {
		case slices.ContainsFunc(n.Labels, func(l string) bool { return strings.HasPrefix(l, "branch:") }):
			askSource = "branch"
		case in.Agent != "":
			askSource = "agent"
		}
	}
	if ownDecision(ctx) != "" {
		n.By = "AGENT"
	}
	n, err = putRevision(ctx, tx, n, "note.recorded", askSource)
	if err != nil {
		return n, err
	}
	if err := authorize(ctx, tx, "writeNote", n.ID, noteFeedWS(ctx, tx, n)); err != nil {
		return n, err
	}
	// Finish validation before creating any objects. The new revision
	// isn't visible until the transaction commits after publication.
	if in.batch != nil {
		if err := s.blobs.publish(ctx, in.batch); err != nil {
			return n, err
		}
	}
	if in.nonce != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO note_requests(nonce,digest,seq)
			VALUES (?, ?, (SELECT seq FROM note_revisions WHERE id = ? AND rev = ?))`, in.nonce, digest[:], n.ID, n.Rev); err != nil {
			return n, err
		}
	}
	return n, nil
}

// taskOwnership reads just enough of the transaction's snapshot to check
// the TASK ancestors of questions and results, including intermediate scopes.
func taskOwnership(ctx context.Context, tx *sql.Tx) (*NoteIndex, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, kind, status FROM notes WHERE kind IN ('TASK', 'QUESTION', 'RESULT')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	x := &NoteIndex{Notes: map[string]Note{}}
	for rows.Next() {
		var n Note
		if err := rows.Scan(&n.ID, &n.Kind, &n.Status); err != nil {
			return nil, err
		}
		x.Notes[n.ID] = n
	}
	return x, rows.Err()
}

// Keep an open question with its TASK. Removing the TASK can orphan it
// or pass it up to another TASK; inserting one can take it over instead.
func (x *NoteIndex) ownershipConflict(adding string, removing map[string]bool) string {
	for id, n := range x.Notes {
		if removing[id] || (n.Kind != "RESULT" && !n.NeedsAnswer()) {
			continue
		}
		t, ok := x.EnclosingTask(id)
		if !ok {
			continue
		}
		if n.Kind == "RESULT" {
			// Any surviving TASK ancestor suffices for a result.
			for removing[t.ID] {
				t, ok = x.EnclosingTask(t.ID)
				if !ok {
					return fmt.Sprintf("RESULT %s needs a TASK ancestor", id)
				}
			}
			continue
		}
		if removing[t.ID] || adding != "" && InScope(id, adding) && InScope(adding, t.ID) {
			return fmt.Sprintf("TASK %s owns open QUESTION %s; answer it before changing its TASK", t.ID, id)
		}
	}
	return ""
}

// putNote writes n as the next revision of its id, with a feed entry of
// feedType. Workstream creation also comes through here.
func putNote(ctx context.Context, tx *sql.Tx, n Note, feedType string) (Note, error) {
	return putRevision(ctx, tx, n, feedType, "")
}

func putRevision(ctx context.Context, tx *sql.Tx, n Note, feedType, askSource string) (Note, error) {
	t := now()
	created := t
	n.Rev = 0
	n.Evidence, n.Options, n.Labels, n.BlockedBy, n.Context = nonNil(n.Evidence), nonNil(n.Options), nonNil(n.Labels), nonNil(n.BlockedBy), nonNil(n.Context)
	if n.Kind != "QUESTION" {
		n.Blocking = false
	}
	if knowledge(n.Kind) {
		n.BlockedBy = []string{}
		n.Context = []string{}
	}
	old, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id = ?`, n.ID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return n, err
	default:
		if err := n.checkRevision(old); err != nil {
			return n, err
		}
		// Only the owner answers an open question (POST /v1/notes/:id/answer).
		if old.NeedsAnswer() && n.Kind != "QUESTION" && feedType != "note.answered" {
			return n, ErrInvalidNote{fmt.Sprintf("%s is an open question: only the owner's answer closes it", n.ID)}
		}
		// A revision keeps the labels before it, so one that names only
		// some (a note marked DONE without its pr: label) leaves no
		// scope it was in; a new branch: replaces the old one.
		if n.Files == nil {
			n.Files = old.Files
		}
		if n.Images == nil {
			n.Images = old.Images
		}
		n.Labels = mergeLabels(old.Labels, n.Labels)
		n.Rev = old.Rev
		created = old.CreatedAt.UTC().Format(timeFormat)
	}
	if old.Kind == "TASK" && n.Kind != "TASK" {
		// Preserve the historical feed event, not an active link to a non-TASK.
		if _, err := tx.ExecContext(ctx, `DELETE FROM finding_links WHERE task=?`, n.ID); err != nil {
			return n, err
		}
	}
	changingTask := (n.Kind == "TASK") != (old.Kind == "TASK")
	needsTask := n.newOrReopenedQuestion(&old) || n.Kind == "RESULT"
	if needsTask || changingTask {
		x, err := taskOwnership(ctx, tx)
		if err != nil {
			return n, err
		}
		if _, ok := x.EnclosingTask(n.ID); needsTask && !ok {
			return n, ErrInvalidNote{fmt.Sprintf("%s %s needs a TASK ancestor: create the TASK first or write below an existing TASK (e.g. atlas/export/format under atlas/export)", n.Kind, n.ID)}
		}
		if changingTask {
			adding := ""
			if n.Kind == "TASK" {
				adding = n.ID
			}
			if reason := x.ownershipConflict(adding, map[string]bool{n.ID: old.Kind == "TASK"}); reason != "" {
				return n, ErrInvalidNote{reason}
			}
		}
	}
	// Do not let a forward reference silently acquire a target later.
	// Allow keeping evidence even if its target has since been deleted.
	for _, ev := range n.Evidence {
		seq, link := parseCitation(ev)
		if seq == 0 || slices.Contains(old.Evidence, ev) {
			continue
		}
		var ok bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM note_revisions
			WHERE seq=? AND rev=? AND coalesce(json_array_length(record,'$.images'),0)>=?)`, seq, link.Rev, link.Image).Scan(&ok)
		if err != nil {
			return n, err
		}
		if !ok {
			return n, ErrInvalidNote{"note revision or image unavailable: " + ev}
		}
	}
	n.Citation, n.Links, n.EvidenceURLs = "", nil, nil
	n.Rev++
	n.CreatedAt, n.UpdatedAt = parseT(created), parseT(t)
	ev, _ := json.Marshal(n.Evidence)
	opts, _ := json.Marshal(n.Options)
	labels, _ := json.Marshal(n.Labels)
	blockedBy, _ := json.Marshal(n.BlockedBy)
	contextRefs, _ := json.Marshal(n.Context)
	if len(n.Images) == 0 {
		n.Images = nil
	}
	images, _ := json.Marshal(n.Images)
	if len(n.Files) == 0 {
		n.Files = nil
	}
	files, _ := json.Marshal(n.Files)
	if _, err := tx.ExecContext(ctx, `INSERT INTO notes (`+noteCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET rev = excluded.rev, kind = excluded.kind, text = excluded.text, by = excluded.by,
			status = excluded.status, evidence = excluded.evidence, options = excluded.options,
			recommended = excluded.recommended, design = excluded.design, labels = excluded.labels,
			agent = excluded.agent, updated_at = excluded.updated_at, blocking = excluded.blocking, blocked_by = excluded.blocked_by, context = excluded.context, images=excluded.images, files=excluded.files`,
		n.ID, n.Rev, n.Kind, n.Text, n.By, n.Status, string(ev), string(opts), n.Recommended, n.Design,
		string(labels), n.Agent, created, t, n.Blocking, string(blockedBy), string(contextRefs), string(images), string(files)); err != nil {
		return n, err
	}
	// Attribution belongs to this write only, not the mutable note.
	rec, _ := json.Marshal(struct {
		Note
		AskSource string `json:"askSource,omitempty"`
	}{n, askSource})
	if _, err := tx.ExecContext(ctx, `INSERT INTO note_revisions (id, rev, record, at) VALUES (?, ?, ?, ?)`, n.ID, n.Rev, string(rec), t); err != nil {
		return n, err
	}
	return n, addFeed(ctx, tx, noteFeedWS(ctx, tx, n), feedType, n)
}

// noteFeedWS is the workstream a note's feed entry goes to: the nearest
// workstream enclosing it by path (its own, for a workstream's TASK), or
// else the one it is labeled with.
func noteFeedWS(ctx context.Context, tx *sql.Tx, n Note) string {
	for _, p := range append([]string{n.ID}, Ancestors(n.ID)...) {
		var k int
		if tx.QueryRowContext(ctx, `SELECT count(*) FROM workstreams WHERE id = ?`, p).Scan(&k) == nil && k > 0 {
			return p
		}
	}
	return n.WS()
}

// Note returns a note and its revisions, oldest first.
func (s *Store) Note(ctx context.Context, id string) (Note, []Note, error) {
	n, err := scanNote(s.db.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return n, nil, ErrNotFound
	} else if err != nil {
		return n, nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT seq, record FROM note_revisions WHERE id = ? ORDER BY rev`, id)
	if err != nil {
		return n, nil, err
	}
	defer rows.Close()
	hist := []Note{}
	for rows.Next() {
		var seq int64
		var raw string
		if err := rows.Scan(&seq, &raw); err != nil {
			return n, nil, err
		}
		var r Note
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return n, nil, err
		}
		r.Citation = citation(seq, r.Rev)
		if r.Rev == n.Rev && r.CreatedAt.Equal(n.CreatedAt) {
			n.Citation = r.Citation
		}
		r.Evidence, r.Options, r.Labels, r.BlockedBy, r.Context = nonNil(r.Evidence), nonNil(r.Options), nonNil(r.Labels), nonNil(r.BlockedBy), nonNil(r.Context)
		hist = append(hist, r)
	}
	return n, hist, rows.Err()
}

// Only the revision that actually answered the question gets its context.
// A later edit may no longer say what was answered.
func (v *NoteView) withPrevious(prev Note) {
	if v.Kind == "DECISION" && prev.NeedsAnswer() && prev.ID == v.ID && prev.Rev+1 == v.Rev {
		v.AnsweredQuestion = prev.Text
	}
}

// attachListRevisions looks up answered questions and download citations in
// one indexed join. Use the displayed revisions, not a fresh read of the heads.
func (s *Store) attachListRevisions(ctx context.Context, views []NoteView) error {
	wanted := map[string]int{}
	byID := map[string]*NoteView{}
	for i := range views {
		v := &views[i]
		switch {
		case v.Kind == "DECISION" && v.Rev > 1:
			wanted[v.ID] = v.Rev - 1
		case v.Kind == "RESULT" && len(v.Files) > 0:
			wanted[v.ID] = v.Rev
		default:
			continue
		}
		byID[v.ID] = v
	}
	if len(wanted) == 0 {
		return nil
	}
	ids, _ := json.Marshal(wanted)
	rows, err := s.db.QueryContext(ctx, `SELECT r.id, r.seq, r.record FROM json_each(?) w
		CROSS JOIN note_revisions r ON r.id = w.key AND r.rev = w.value`, string(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var seq int64
		var raw []byte
		if err := rows.Scan(&id, &seq, &raw); err != nil {
			return err
		}
		if v := byID[id]; v.Kind == "RESULT" {
			v.Citation = citation(seq, v.Rev)
			continue
		}
		var prev Note
		if err := json.Unmarshal(raw, &prev); err != nil {
			return err
		}
		byID[id].withPrevious(prev)
	}
	return rows.Err()
}

// NoteQuery filters Notes.
type NoteQuery struct {
	Label  string // carries this label
	Scope  string // at or under this path
	Kind   string
	Status string
	Open   bool // open questions only
}

// Notes lists the latest revision of each matching note, oldest first.
func (s *Store) Notes(ctx context.Context, q NoteQuery) ([]Note, error) {
	return readNotes(ctx, s.db, q)
}

type rowQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readNotes(ctx context.Context, db rowQueryer, q NoteQuery) ([]Note, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+noteCols+` FROM notes
		WHERE (?1 = '' OR kind = ?1) AND (?2 = '' OR status = ?2) ORDER BY created_at, id`,
		strings.ToUpper(q.Kind), strings.ToUpper(q.Status))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Note{}
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			return nil, err
		}
		if q.Label != "" && !slices.Contains(n.Labels, q.Label) {
			continue
		}
		if !InScope(n.ID, q.Scope) {
			continue
		}
		if q.Open && !n.NeedsAnswer() {
			continue
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Revisions restart when a path is deleted and recreated.
type questionVersion struct {
	Rev       int
	CreatedAt time.Time
}

var errQuestionChanged = errors.New("question changed; review the new question before answering")

// AnswerNote records your answer to an open QUESTION note: a DECISION by
// USER, OPEN, under the same id. It returns the question as it was and the
// decision. What a chief decides itself is by AGENT, with its reason.
func (s *Store) AnswerNote(ctx context.Context, id, answer string) (question, decision Note, err error) {
	return s.answerNote(ctx, id, answer, nil)
}

func (s *Store) answerNote(ctx context.Context, id, answer string, expected *questionVersion) (question, decision Note, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return question, decision, err
	}
	defer tx.Rollback()
	question, err = scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return question, decision, ErrNotFound
	} else if err != nil {
		return question, decision, err
	}
	if !question.NeedsAnswer() {
		return question, decision, ErrAnswered
	}
	if expected != nil && (expected.Rev != question.Rev || !expected.CreatedAt.Equal(question.CreatedAt)) {
		return question, decision, errQuestionChanged
	}
	decision = Note{
		ID: id, Kind: "DECISION", Text: answer, By: "USER", Status: "OPEN",
		Evidence: []string{}, Options: []string{}, Labels: question.Labels, Agent: question.Agent,
	}
	if why := ownDecision(ctx); why != "" {
		decision.By = "AGENT"
		decision.Text += "\n\nDecided by the owner's chief under Keep going: " + why
	}
	if err := authorize(ctx, tx, "answerNote", id, noteFeedWS(ctx, tx, question)); err != nil {
		return question, decision, err
	}
	decision, err = putNote(ctx, tx, decision, "note.answered")
	if err != nil {
		return question, decision, err
	}
	return question, decision, tx.Commit()
}

// BriefQuery is what a brief is of: a scope (a path; "" is the root, the
// owner's view of everything), or, for notes from before scopes, a label.
// A "ws:<id>" label is the workstream's scope.
type BriefQuery struct {
	Scope string
	Label string
	// Decisions folds only what is decided: the scope's DECISIONs, its
	// ancestors' (constraints), the answers its work waited on elsewhere
	// (blockedBy), and one-hop direct child DECISIONs of blockedBy and
	// context targets (plus direct DECISION context targets), no questions,
	// tasks, results, sessions or handles; "" if there are none. A builder's
	// opening task carries it.
	Decisions bool
}

// Brief folds the notes that matter for a scope into what an agent reads
// first, so it isn't distracted by the rest. For scope S:
//   - everything in S's subtree;
//   - only DECISIONs from S's ancestors (the constraints it works under);
//   - only questions in S, or (from elsewhere) blocking S's work;
//   - what S's work waits on elsewhere (cross-scope blockedBy), once resolved
//     what settled it, and one-hop direct child DECISIONs of blockedBy and
//     context targets (never walking up to a target's ancestors or recursing);
//   - non-blocking context targets (DECISIONs, RESULTs, or compact TASK refs);
//   - nothing from unrelated siblings.
//
// Sections, in order: open questions (by leverage, then age) → waiting
// on → context → constraints → decisions → open and completed tasks → results →
// agent's reading → recent sessions → handles. It stays under maxBriefChars (~1.5k tokens).
func (s *Store) Brief(ctx context.Context, q BriefQuery) (string, error) {
	if ws, ok := strings.CutPrefix(q.Label, "ws:"); ok {
		q.Scope, q.Label = ws, ""
	}
	q.Scope = strings.Trim(q.Scope, "/")
	x, err := s.NoteIndex(ctx)
	if err != nil {
		return "", err
	}
	all, err := s.Notes(ctx, NoteQuery{})
	if err != nil {
		return "", err
	}
	scope := q.Scope
	var mine, constraints, elsewhere, contextNotes []Note
	if q.Label != "" {
		// A label: the notes carrying it, flat.
		for _, n := range all {
			if slices.Contains(n.Labels, q.Label) {
				mine = append(mine, n)
			}
		}
	} else {
		// Questions from elsewhere that hold up work in the scope, and
		// what its work waits on there.
		blocksHere := func(id string) bool {
			for _, m := range x.Waiting(id) {
				if InScope(m, scope) {
					return true
				}
			}
			return false
		}
		// What the scope's open work named in blockedBy or context:
		//   - resolved blockedBy targets stay in the brief;
		//   - both blockedBy and context fold one-hop direct child DECISIONs
		//     (ScopeOf(d.ID) == target), never walking up to the target's
		//     ancestors or recursing through its own links;
		//   - context targets themselves surface as decisions, results, or
		//     compact task/question references (never blocking).
		waitedOn := map[string]bool{}
		contextTargets := map[string]bool{}
		linked := map[string]bool{}
		for _, n := range all {
			if InScope(n.ID, scope) && n.open() {
				for _, b := range n.BlockedBy {
					waitedOn[b] = true
					linked[b] = true
				}
				for _, c := range n.Context {
					contextTargets[c] = true
					linked[c] = true
				}
			}
		}
		for _, n := range all {
			switch {
			case InScope(n.ID, scope):
				mine = append(mine, n)
			case n.Status == "DROPPED":
			case n.Kind == "DECISION" && InScope(scope, ScopeOf(n.ID)):
				constraints = append(constraints, n)
			case n.unresolved() && blocksHere(n.ID):
				elsewhere = append(elsewhere, n)
			case waitedOn[n.ID] && !n.unresolved() && n.Kind != "RESULT":
				mine = append(mine, n)
			case n.Kind == "DECISION" && ScopeOf(n.ID) != "" && linked[ScopeOf(n.ID)]:
				mine = append(mine, n)
			case contextTargets[n.ID] && (n.Kind == "DECISION" || n.Kind == "RESULT"):
				mine = append(mine, n)
			case contextTargets[n.ID]:
				contextNotes = append(contextNotes, n)
			}
		}
	}
	var needs, waitingOn, decisions, tasks, done, results, reading []Note
	for _, n := range elsewhere {
		if n.NeedsAnswer() {
			needs = append(needs, n)
		} else {
			waitingOn = append(waitingOn, n)
		}
	}
	_, isNote := x.Notes[scope]
	for _, n := range mine {
		switch {
		case n.Status == "DROPPED":
		case n.ID == scope && isNote && n.Kind == "TASK":
			// The scope's own TASK: its text is the brief the agent has.
		case n.NeedsAnswer():
			needs = append(needs, n)
		case n.Kind == "RESULT" && !q.Decisions:
			results = append(results, n)
		case n.Kind == "DECISION" && n.By == "AGENT":
			reading = append(reading, n)
		case n.Kind == "DECISION": // Includes legacy DONE, still authoritative.
			decisions = append(decisions, n)
		case n.Kind == "TASK" && n.Status == "DONE":
			done = append(done, n)
		case n.Kind == "TASK":
			tasks = append(tasks, n)
		}
	}
	slices.SortStableFunc(needs, func(a, b Note) int {
		if la, lb := x.Leverage(a.ID), x.Leverage(b.ID); la != lb {
			return lb - la
		}
		return a.CreatedAt.Compare(b.CreatedAt)
	})
	decisionCount := len(constraints) + len(decisions) + len(reading)
	if q.Decisions {
		needs, waitingOn, contextNotes, tasks, done = nil, nil, nil, nil, nil
		if decisionCount == 0 {
			return "", nil
		}
	}

	// Workstreams in the scope, for their sessions and agents.
	var wss []string
	if q.Label == "" && !q.Decisions {
		for id := range x.WS {
			if InScope(id, scope) {
				wss = append(wss, id)
			}
		}
		slices.Sort(wss)
	}
	var recent []Session
	if len(wss) > 0 {
		sessions, err := s.List(ctx, Query{})
		if err != nil {
			return "", err
		}
		for _, se := range sessions {
			if len(recent) == 5 {
				break
			}
			// fab titles a workstream's session "fab: <ws>" (Holder).
			if t, ok := strings.CutPrefix(se.Title, "fab: "); scope == "" || ok && slices.Contains(wss, t) {
				recent = append(recent, se)
			}
		}
	}
	var agents []AgentRow
	if len(wss) > 0 && scope != "" {
		every, err := s.Agents(ctx, "")
		if err != nil {
			return "", err
		}
		for _, a := range every {
			if slices.Contains(wss, a.WS) && a.State != "STOPPED" && a.State != "LOST" && a.State != "RELEASED" {
				agents = append(agents, a)
			}
		}
	}

	var b strings.Builder
	title := scope
	switch {
	case q.Label != "":
		title = q.Label
	case scope == "":
		title = "everything"
	}
	if q.Decisions {
		fmt.Fprintf(&b, "DECISIONS · %s · %d notes\n", title, decisionCount)
	} else {
		fmt.Fprintf(&b, "BRIEF · %s · %d notes · %d sessions\n", title, len(mine)+len(constraints)+len(elsewhere)+len(contextNotes), len(recent))
	}
	if scope != "" && q.Label == "" {
		fmt.Fprintf(&b, "(ids inside %s are relative to it; a leading / is absolute)\n", scope)
	}
	// Ids as the notes module reads them in this scope: relative inside
	// it, absolute ("/"-led) outside, so an agent can use what it reads.
	rel := func(id string) string {
		if q.Label != "" {
			if i := strings.LastIndex(id, "/"); i >= 0 {
				return id[i+1:]
			}
			return id
		}
		if r, ok := strings.CutPrefix(id, scope+"/"); ok && scope != "" {
			return r
		}
		return "/" + id
	}
	if isNote && q.Label == "" && !q.Decisions && x.Blocked(scope) {
		on := []string{}
		for _, id := range x.Blockers(scope) {
			on = append(on, rel(id))
		}
		fmt.Fprintf(&b, "BLOCKED on %s\n", strings.Join(on, ", "))
	}
	// Reserve room for the text first: citations on inherited decisions
	// must not crowd out the answers this task was waiting for.
	type citation struct {
		at   int
		text string
	}
	var citations []citation
	// Give one example, using the actual absolute id even when this brief
	// is for a different scope than the caller's.
	var example string
	clip := func(id, text string) string {
		line := oneLine(text)
		short := truncate(line, 160)
		if short != line && example == "" {
			example = id
		}
		return short
	}
	section := func(title string, ns []Note, line func(Note) string) {
		if len(ns) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s\n", title)
		for _, n := range ns {
			n.Text = clip(n.ID, n.Text)
			b.WriteString(line(n))
			b.WriteString(imageSummary(n.Images))
			if len(n.Files) > 0 {
				fmt.Fprintf(&b, " · %d file(s)", len(n.Files))
			}
			if knowledge(n.Kind) && len(n.Evidence) > 0 {
				citations = append(citations, citation{b.Len(), " · " + clip(n.ID, strings.Join(n.Evidence, ", "))})
			}
			b.WriteByte('\n')
			if b.Len() > maxBriefChars && example == "" {
				example = n.ID // First note that didn't fit.
			}
		}
	}
	blocks := func(n Note) string {
		var parts []string
		if ws := x.Waiting(n.ID); len(ws) > 0 {
			ids := []string{}
			for _, id := range x.Blocks(n.ID) {
				ids = append(ids, rel(id))
			}
			parts = append(parts, fmt.Sprintf("blocks %s (leverage %d)", strings.Join(ids, ", "), x.Leverage(n.ID)))
		}
		if bs := x.Blockers(n.ID); len(bs) > 0 {
			ids := []string{}
			for _, id := range bs {
				ids = append(ids, rel(id))
			}
			parts = append(parts, "blocked by "+strings.Join(ids, ", "))
		}
		if len(parts) == 0 {
			return ""
		}
		return " · " + strings.Join(parts, " · ")
	}
	section("OPEN QUESTIONS", needs, func(n Note) string {
		var opts []string
		rec := ""
		for i, o := range n.Options {
			opts = append(opts, fmt.Sprintf("%c %s", 'A'+i, o))
			if o == n.Recommended {
				rec = fmt.Sprintf(" · rec %c", 'A'+i)
			}
		}
		who := ""
		if !n.Design {
			who = " · engineering"
		}
		return fmt.Sprintf("? %s  %s  %s%s%s%s", rel(n.ID), n.Text, strings.Join(opts, " · "), rec, who, blocks(n))
	})
	section("WAITING ON", waitingOn, func(n Note) string {
		return fmt.Sprintf("⧗ %s  %s%s", rel(n.ID), n.Text, blocks(n))
	})
	section("CONTEXT", contextNotes, func(n Note) string {
		ws := ""
		if n.Kind == "TASK" {
			if _, ok := x.WS[n.ID]; ok {
				ws = " · workstream"
			}
		}
		return fmt.Sprintf("↗ %s  %s · %s %s%s", rel(n.ID), n.Text, n.Kind, n.Status, ws)
	})
	byWho := func(n Note) string {
		if n.By == "USER" {
			return "you"
		}
		return "agent"
	}
	section("CONSTRAINTS", constraints, func(n Note) string {
		return fmt.Sprintf("! %s  %s · %s", rel(n.ID), n.Text, byWho(n))
	})
	section("OWNER DECISIONS", decisions, func(n Note) string {
		return fmt.Sprintf("○ %s  %s · you", rel(n.ID), n.Text)
	})
	section("OPEN TASKS", tasks, func(n Note) string {
		ws := ""
		if _, ok := x.WS[n.ID]; ok {
			ws = " · workstream"
		}
		return fmt.Sprintf("□ %s  %s · %s%s%s", rel(n.ID), n.Text, byWho(n), ws, blocks(n))
	})
	section("COMPLETED TASKS", done, func(n Note) string {
		return fmt.Sprintf("✓ %s  %s · %s", rel(n.ID), n.Text, strings.Join(n.Evidence, ", "))
	})
	section("RESULTS", results, func(n Note) string {
		return fmt.Sprintf("· %s  %s · %s", rel(n.ID), n.Text, byWho(n))
	})
	section("AGENT'S READING", reading, func(n Note) string {
		return fmt.Sprintf("~ %s  %s", rel(n.ID), n.Text)
	})
	if len(recent) > 0 {
		b.WriteString("\nRECENT SESSIONS\n")
		for _, se := range recent {
			title := se.Title
			if title == "" {
				title = "(untitled)"
			}
			fmt.Fprintf(&b, "· %s · %s · %s\n", title, se.State, se.TraceID)
		}
	}
	if len(agents) > 0 {
		b.WriteString("\nHANDLES\n")
		for _, a := range agents {
			where := ""
			if a.WS != scope {
				where = " · " + a.WS
			}
			fmt.Fprintf(&b, "· %s %s %s%s\n", strings.TrimSpace(a.Role+" "+a.Unit), a.Handle, strings.ToLower(a.State), where)
		}
	}
	out := b.String()
	hint := ""
	switch {
	case example != "" && len(example) <= 160:
		hint = fmt.Sprintf("Full note: readNote(id: %q)\n", "/"+example)
	case example != "" || len(out) > maxBriefChars:
		// Don't repeat an unusually long path or cut it into a different id.
		hint = "Full notes: readNote(id)\n"
	}
	if len(out)+len(hint) > maxBriefChars {
		footer := "… (brief truncated)\n" + hint
		// Cut at a line end, so no rune is split.
		cut := strings.LastIndex(out[:maxBriefChars-len(footer)], "\n")
		return out[:cut+1] + footer, nil
	}
	out += hint
	if len(citations) > 0 {
		var cited strings.Builder
		from, room := 0, maxBriefChars-len(out)
		for _, c := range citations {
			if len(c.text) > room {
				continue
			}
			cited.WriteString(out[from:c.at])
			cited.WriteString(c.text)
			from = c.at
			room -= len(c.text)
		}
		cited.WriteString(out[from:])
		out = cited.String()
	}
	return out, nil
}

// maxBriefChars keeps a brief near 1.5k tokens.
const maxBriefChars = 6000
