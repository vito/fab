package fab

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

// Independent of the agent transcript: the callback can commit before the
// next checkpoint (or even if the chief never returns). Turns are anchors
// for references, not commands to replay.
type proposal struct {
	Snapshot     string       `json:"snapshot,omitempty"` // generated evidence, not owner text
	Suggested    []string     `json:"suggested,omitempty"`
	Finding      string       `json:"finding,omitempty"`
	Version      string       `json:"version"`
	State        string       `json:"state"`
	Turns        []int        `json:"turns"`
	Base         *Note        `json:"base"`
	Note         Note         `json:"note"`
	Operation    string       `json:"operation,omitempty"` // empty for note drafts
	Reason       string       `json:"reason,omitempty"`
	Withdrawal   string       `json:"withdrawal,omitempty"` // distinct from the operation's rationale
	Move         *movePreview `json:"move,omitempty"`
	Steer        *steerDraft  `json:"steer,omitempty"`        // set with operation "steer", with no Note
	Prerequisite string       `json:"prerequisite,omitempty"` // derived on read
	ParentTask   string       `json:"parentTask,omitempty"`   // existing owner of a new question
	ParentSince  string       `json:"parentSince,omitempty"`  // distinguish a recreated TASK

	// Owner actions change Version but keep the last chief receipt as a
	// display anchor. Previous is only from before versions were kept.
	Previous    *Note       `json:"previous,omitempty"`
	ChiefAnchor string      `json:"chiefAnchor,omitempty"`
	OwnerEdit   bool        `json:"ownerEdit,omitempty"`
	DraftMoves  []draftMove `json:"draftMoves,omitempty"`
	MoveVersion string      `json:"moveVersion,omitempty"` // derived for noteProposals

	StartCandidate bool   `json:"startCandidate,omitempty"` // independent of live readiness
	AcceptedFrom   string `json:"acceptedFrom,omitempty"`   // reviewed version, for lost receipts

	receipts []string // every version, oldest first, if known
}

// New results and new or reopened questions go under their intended TASK.
// Revising an open question cannot change its owner, even if a nearer TASK is proposed.
func (p proposal) needsParent() bool {
	if p.Note.Kind == "RESULT" {
		return p.Base == nil
	}
	return p.Note.newOrReopenedQuestion(p.Base)
}

type proposalRequest struct {
	Edits        []proposalEdit `json:"edits,omitempty"`
	BaseCitation string         `json:"baseCitation,omitempty"`
	ParentTask   string         `json:"parentTask,omitempty"`
	ParentSince  string         `json:"parentSince,omitempty"`

	Rejected  []string  `json:"rejected"`
	Finding   string    `json:"finding"`
	Turn      int       `json:"turn"`
	Version   string    `json:"version"`
	Note      NoteInput `json:"note"`
	Operation string    `json:"operation,omitempty"`
	Revise    bool      `json:"revise,omitempty"` // owner reviewed the text change with the move
	To        string    `json:"to,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	Token     string    `json:"token,omitempty"`
}

var (
	errProposalChanged = errors.New("proposal changed or no longer pending; check the latest version")
	errMoveReview      = errors.New("this move also revises the note; reload the page to review both changes")
	errBaseChanged     = errors.New("note changed since proposal; dismiss or withdraw and propose again against the current note")
)

func (s *Store) proposals(ctx context.Context, id string) ([]proposal, error) {
	return readProposals(ctx, s.db, id, "")
}

func normalizeStoredNote(n *Note) {
	n.Evidence = nonNil(n.Evidence)
	n.Options = nonNil(n.Options)
	n.Labels = nonNil(n.Labels)
	n.BlockedBy = nonNil(n.BlockedBy)
	n.Context = nonNil(n.Context)
}

func unmarshalProposal(raw []byte, p *proposal) error {
	if err := json.Unmarshal(raw, p); err != nil {
		return err
	}
	normalizeStoredNote(&p.Note)
	if p.Previous != nil {
		normalizeStoredNote(p.Previous)
	}
	if p.Base != nil {
		normalizeStoredNote(p.Base)
	}
	return nil
}

// When checking a proposed TASK's dependents, resolve only pending descendants.
func readProposals(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id, pendingUnder string) ([]proposal, error) {
	rows, err := db.QueryContext(ctx, `SELECT record FROM conversation_proposals WHERE conversation=?1
		AND (?2='' OR (pending AND target GLOB ?2 || '/*')) ORDER BY seq`, id, pendingUnder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proposal{}
	for rows.Next() {
		var raw string
		var p proposal
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := unmarshalProposal([]byte(raw), &p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, p := range out {
		if p.State == "pending" && p.needsParent() {
			parent, since, err := proposedParent(ctx, db, id, p.Note.ID)
			if err != nil {
				return nil, err
			}
			if since == "" {
				out[i].Prerequisite = parent
			} else if p.Note.Kind == "QUESTION" {
				out[i].ParentTask, out[i].ParentSince = parent, since
			}
		}
	}
	return out, nil
}

// Check ancestors nearest first. A real TASK wins over a proposal revising
// it. Don't let accepting a question first give it to a more distant TASK:
// that ownership would then prevent inserting the intended TASK. Only a
// recorded TASK has a creation timestamp, identifying the reviewed owner.
func proposedParent(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, conversation, path string) (parent, since string, err error) {
	for _, id := range Ancestors(path) {
		var pending bool
		err = q.QueryRowContext(ctx, `SELECT coalesce((SELECT created_at FROM notes WHERE id=? AND kind='TASK'), ''),
			EXISTS(SELECT 1 FROM conversation_proposals WHERE conversation=? AND target=? AND pending
			AND json_extract(record,'$.operation') IS NULL AND json_extract(record,'$.note.kind')='TASK')`, id, conversation, id).Scan(&since, &pending)
		if err != nil || since != "" || pending {
			return id, since, err
		}
	}
	return "", "", nil
}

// Materialize defaults now so the owner reviews the effective revision.
// Missing fields on refinement inherit from the draft, not the older note.
func (p *proposal) revise(in NoteInput) error {
	old := p.Note
	in.Agent, in.KeepAgent = "", true
	if in.Status == "" {
		in.Status = old.Status
	}
	if in.By == "" {
		in.By = old.By
	}
	if in.Evidence == nil {
		in.Evidence = old.Evidence
	}
	if in.Labels == nil {
		in.Labels = old.Labels
	}
	if in.BlockedBy == nil && !knowledge(strings.ToUpper(in.Kind)) {
		in.BlockedBy = old.BlockedBy
	}
	if in.Context == nil && !knowledge(strings.ToUpper(in.Kind)) {
		in.Context = old.Context
	}
	if old.Kind == "QUESTION" && in.Kind == "QUESTION" {
		if in.Design == nil {
			in.Design = &old.Design
		}
		if in.Blocking == nil {
			in.Blocking = &old.Blocking
		}
		if in.Options == nil {
			in.Options = old.Options
			if in.Recommended == "" {
				in.Recommended = old.Recommended
			}
		}
	}
	n, err := in.normalize()
	if err != nil {
		return err
	}
	if n.Status == "DONE" && n.Kind != "TASK" {
		return ErrInvalidNote{"only TASKs take DONE"}
	}
	if p.Base != nil {
		if err := n.checkRevision(*p.Base); err != nil {
			return err
		}
		n.Labels = mergeLabels(p.Base.Labels, n.Labels)
		if p.Base.NeedsAnswer() {
			if !n.NeedsAnswer() {
				return ErrInvalidNote{"use the owner's answer to close an open question"}
			}
			n.Agent = p.Base.Agent
		}
	} else if err := ValidPath(n.ID); err != nil {
		return ErrInvalidNote{err.Error()}
	}
	if n.WS() != "" {
		return ErrInvalidNote{"legacy ws: labels can redirect a note"}
	}
	n.BlockedBy = nonNil(n.BlockedBy)
	n.Context = nonNil(n.Context)
	n.Images = in.Images
	if n.Images == nil {
		n.Images = old.Images
	}
	p.Note = n
	return nil
}

// The immediate transaction serializes both sides of the review. Even a
// settled version must be named before proposing again at the same path:
// a late retry must not resurrect a dismissed or accepted draft.
func (r *Runner) changeProposal(ctx context.Context, id, action string, req proposalRequest) (proposal, error) {
	var p proposal
	if req.Edits != nil || req.BaseCitation != "" {
		if action != "propose" || req.Operation != "" || req.Finding != "" ||
			len(req.Edits) == 0 || !reflect.DeepEqual(req.Note, NoteInput{ID: req.Note.ID}) {
			return p, ErrInvalidNote{"supply text edits alone with a note id"}
		}
	}
	// Operation acceptance requires an explicit, matching discriminator.
	// Take the same lock as a direct move/delete before starting the tx.
	if action == "accept" && req.Operation != "" {
		if !r.deleteMu.TryLock() {
			return p, errBusy
		}
		defer r.deleteMu.Unlock()
	}
	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	turn, active, err := latestTurn(ctx, tx, id)
	if err != nil {
		return p, err
	}
	if action == "propose" || action == "withdraw" || action == "move" {
		if req.Turn != turn || !active {
			return p, errBusy
		}
	}
	target := strings.Trim(strings.TrimSpace(req.Note.ID), "/")
	if action == "move" {
		p, err = moveDraft(ctx, tx, id, target, req)
	} else {
		p, err = r.reviewDraft(ctx, tx, id, target, action, turn, req)
	}
	if err != nil {
		return p, err
	}
	if err := touchTurn(ctx, tx, id, turn); err != nil {
		return p, err
	}
	return p, tx.Commit()
}

func latestTurn(ctx context.Context, tx *sql.Tx, id string) (turn int, active bool, err error) {
	var state string
	err = tx.QueryRowContext(ctx, `SELECT turn,state FROM conversation_turns WHERE id=? ORDER BY turn DESC LIMIT 1`, id).Scan(&turn, &state)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return turn, threadSummary{State: state}.active(), err
}

// A refinement changes neither pending count nor transcript. Invalidate
// the idle detail cache in other tabs without publishing a note event.
func touchTurn(ctx context.Context, tx *sql.Tx, id string, turn int) error {
	_, err := tx.ExecContext(ctx, `UPDATE conversation_turns SET updated_at=? WHERE id=? AND turn=?`, now(), id, turn)
	return err
}

func latestProposal(ctx context.Context, tx *sql.Tx, id, target string) (proposal, error) {
	var p proposal
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT record FROM conversation_proposals WHERE conversation=? AND target=? ORDER BY seq DESC LIMIT 1`, id, target).Scan(&raw)
	if err == nil {
		err = unmarshalProposal([]byte(raw), &p)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	return p, err
}

func proposalBase(ctx context.Context, tx *sql.Tx, target string) (*Note, error) {
	n, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id=?`, target))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &n, err
}

func (r *Runner) reviewDraft(ctx context.Context, tx *sql.Tx, id, target, action string, turn int, req proposalRequest) (proposal, error) {
	p, err := latestProposal(ctx, tx, id, target)
	if err != nil {
		return p, err
	}
	fresh := p.State != "pending"
	if req.Version != p.Version || fresh && action != "propose" {
		return p, errProposalChanged
	}
	// Retiring a draft doesn't depend on the note or finding still being current.
	retire := action == "dismiss" || action == "withdraw"
	if !retire {
		base, err := proposalBase(ctx, tx, target)
		if err != nil {
			return p, err
		}
		if fresh || req.Edits != nil {
			var managed bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workstreams WHERE id=?)`, target).Scan(&managed); err != nil {
				return p, err
			}
			if managed {
				return p, ErrInvalidNote{"cannot propose a revision to a workstream's TASK"}
			}
		}
		if fresh {
			p = proposal{State: "pending", Base: base}
			if base != nil {
				p.Note = *base
			}
		} else if !reflect.DeepEqual(p.Base, base) {
			return p, errBaseChanged
		}
	}
	if req.Edits != nil {
		if p.Operation == "deletion" {
			return p, ErrInvalidNote{"cannot edit the text of a deletion proposal"}
		}
		// A citation selects stored text, never an existing draft.
		fromStored := req.BaseCitation != ""
		if fresh != fromStored {
			return p, errProposalChanged
		}
		if fromStored {
			ref, err := proposalCitation(ctx, tx, p.Base)
			if err != nil {
				return p, err
			}
			if req.BaseCitation != ref {
				return p, errEditBaseChanged
			}
		}
		text, err := editProposalText(p.Note.Text, req.Edits)
		if err != nil {
			return p, err
		}
		req.Note = NoteInput{ID: target, Kind: p.Note.Kind, Text: text}
	}
	if action == "propose" && req.Finding != "" {
		if p.Finding != "" && req.Finding != p.Finding {
			return p, ErrInvalidNote{"cannot change the source finding"}
		}
		p.Finding = req.Finding
	}
	var source *findingRow
	if p.Finding != "" && !retire {
		if p.Base != nil {
			return p, ErrInvalidNote{"link existing work from Findings instead"}
		}
		if action == "accept" && !slices.Equal(p.Suggested, req.Rejected) {
			return p, ErrInvalidNote{"review suggested TASKs before accepting separate work"}
		}
		source, err = followUpSource(ctx, tx, p.Finding, action == "accept", req.Rejected)
		if err != nil {
			return p, err
		}
	}
	if !fresh && req.Operation == "" && (action == "propose" || action == "edit") {
		p.OwnerEdit = action == "edit"
	}
	if action == "propose" || action == "withdraw" {
		p.ChiefAnchor = ""
		if !slices.Contains(p.Turns, turn) {
			p.Turns = append(p.Turns, turn)
		}
	}
	if action != "propose" && action != "withdraw" && p.ChiefAnchor == "" {
		p.ChiefAnchor = p.Version
	}
	wasTask := !fresh && p.Operation == "" && p.Note.Kind == "TASK"
	switch action {
	case "withdraw":
		p.Withdrawal = strings.TrimSpace(req.Reason)
		if p.Withdrawal == "" || utf8.RuneCountInString(p.Withdrawal) > 240 {
			return p, ErrInvalidNote{"give a withdrawal reason of 1–240 characters"}
		}
		p.State = "withdrawn"
	case "propose", "edit":
		if !fresh && (req.Operation == "deletion") != (p.Operation == "deletion") {
			return p, ErrInvalidNote{"cannot combine a deletion with another proposal"}
		}
		if req.Operation != "" {
			if action != "propose" || !reflect.DeepEqual(req.Note, NoteInput{ID: req.Note.ID}) {
				return p, ErrInvalidNote{"propose an operation separately from a revision"}
			}
			if p.Base == nil {
				return p, ErrInvalidNote{"an operation needs an existing note"}
			}
			p.Operation, p.Reason = req.Operation, strings.TrimSpace(req.Reason)
		} else if err := p.revise(req.Note); err != nil {
			return p, err
		}
		if source != nil {
			if p.Note.Kind != "TASK" || p.Note.Status != "OPEN" {
				return p, ErrInvalidNote{"a finding follow-up must be an open TASK"}
			}
			p.refreshHistory(source)
			if req.Edits != nil && p.Note.Text != strings.TrimSpace(req.Note.Text) {
				return p, ErrInvalidNote{"leave generated historical evidence intact; use a full proposal to refresh it"}
			}
		}
		// Resolve omitted image types before comparing move metadata.
		if err = checkImageRefs(ctx, tx, id, p.Base, p.Note.Images); err != nil {
			return p, err
		}
		if p.Operation != "" {
			if err := r.noteOperation(ctx, tx, id, &p, req, false); err != nil {
				return p, err
			}
		}
	case "dismiss":
		p.State = "dismissed"
	case "accept":
		if req.Operation != p.Operation {
			return p, errProposalChanged
		}
		if p.Operation != "" {
			if err := r.noteOperation(ctx, tx, id, &p, req, true); err != nil {
				return p, err
			}
			p.State = "accepted"
			break
		}
		// Only the persisted projection, never replacement text from the
		// accept request. Run the same ownership, path and dependency checks
		// as PutNote, including any TASKs accepted since this was drafted.
		if p.needsParent() {
			parent, since, err := proposedParent(ctx, tx, id, target)
			if err != nil {
				return p, err
			}
			if req.ParentTask != "" && (parent != req.ParentTask || since != req.ParentSince) {
				return p, errProposalChanged
			}
			if parent != "" && since == "" {
				return p, ErrInvalidNote{"accept TASK /" + parent + " first"}
			}
		}
		p.Note, err = r.Store.recordDraft(ctx, tx, id, p.Note)
		if err != nil {
			return p, err
		}
		if source != nil {
			if err := source.link(ctx, tx, p.Note.ID); err != nil {
				return p, err
			}
		}
		p.State = "accepted"
	default:
		return p, ErrNotFound
	}
	// Check before replacing the stored TASK: a chief must not orphan a
	// draft or silently change which TASK it will block on acceptance.
	if wasTask && (action == "withdraw" || action == "propose" && p.Note.Kind != "TASK") {
		drafts, err := readProposals(ctx, tx, id, target)
		if err != nil {
			return p, err
		}
		var dependents []string
		for _, draft := range drafts {
			if draft.Prerequisite == target {
				dependents = append(dependents, draft.Note.Kind+" /"+draft.Note.ID)
			}
		}
		if len(dependents) > 0 {
			return p, ErrInvalidNote{"TASK /" + target + " is required; resolve dependent drafts first: " + strings.Join(dependents, ", ")}
		}
	}
	if p.State == "accepted" {
		p.AcceptedFrom = p.Version
	}
	saved, err := saveDraft(ctx, tx, id, target, p, fresh, authorOf(action))
	if err != nil {
		return saved, err
	}
	// If a pending new draft is retired, strip any context links on already-accepted
	// notes that depended solely on this draft so no dangling context remains.
	if retire && p.Operation == "" && p.Base == nil {
		if err := pruneUnfulfilledContext(ctx, tx, id, target); err != nil {
			return saved, err
		}
	}
	return saved, nil
}

func draftInput(n Note) NoteInput {
	return NoteInput{ID: n.ID, Kind: n.Kind, Text: n.Text, By: n.By, Status: n.Status,
		Evidence: n.Evidence, Labels: n.Labels, BlockedBy: n.BlockedBy, Context: n.Context, Blocking: &n.Blocking,
		Options: n.Options, Recommended: n.Recommended, Design: &n.Design, KeepAgent: true}
}

func (s *Store) recordDraft(ctx context.Context, tx *sql.Tx, id string, draft Note) (Note, error) {
	in := draftInput(draft)
	in.pendingContextConv = id
	n, err := in.normalize()
	if err != nil {
		return n, err
	}
	n.Images = append([]ImageRef{}, draft.Images...) // an empty reviewed list clears
	return s.recordNote(ctx, tx, in, n)
}

func pruneUnfulfilledContext(ctx context.Context, tx *sql.Tx, convID, retired string) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+noteCols+` FROM notes WHERE context <> '[]'`)
	if err != nil {
		return err
	}
	var affected []Note
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			rows.Close()
			return err
		}
		if slices.ContainsFunc(n.Context, func(c string) bool { return InScope(retired, c) }) {
			affected = append(affected, n)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, n := range affected {
		var kept []string
		changed := false
		for _, c := range n.Context {
			if InScope(retired, c) {
				exists, err := contextTargetExists(ctx, tx, c)
				if err != nil {
					return err
				}
				if !exists {
					pending, err := pendingContextTargetExists(ctx, tx, convID, n.ID, c)
					if err != nil {
						return err
					}
					if !pending {
						changed = true
						continue
					}
				}
			}
			kept = append(kept, c)
		}
		if changed {
			n.Context = nonNil(kept)
			if _, err := putNote(ctx, tx, n, "note.recorded"); err != nil {
				return err
			}
		}
	}
	return nil
}

// authorOf is empty if action settles a draft instead of rewriting it.
func authorOf(action string) string {
	switch action {
	case "propose":
		return byChief
	case "edit":
		return byOwner
	}
	return ""
}

// saveDraft keeps what p says as a new version if it has an author.
func saveDraft(ctx context.Context, tx *sql.Tx, id, target string, p proposal, fresh bool, author string) (proposal, error) {
	if author != "" && !fresh {
		var seq int64
		var raw string
		var before proposal
		err := tx.QueryRowContext(ctx, `SELECT seq,record FROM conversation_proposals WHERE conversation=? AND target=? AND pending`, id, target).Scan(&seq, &raw)
		if err == nil {
			err = unmarshalProposal([]byte(raw), &before)
		}
		if err == nil {
			err = keepLegacyVersions(ctx, tx, seq, before)
		}
		if err != nil {
			return p, err
		}
		p.Previous = nil
		if p.Steer != nil {
			p.Steer.Previous = nil
		}
	}
	p.Prerequisite, p.MoveVersion = "", ""
	p.ParentTask, p.ParentSince = "", ""
	p.Version = rand.Text()
	data, err := json.Marshal(p)
	if err != nil {
		return p, err
	}
	var seq int64
	if fresh {
		err = tx.QueryRowContext(ctx, `INSERT INTO conversation_proposals(conversation,target,pending,record) VALUES(?,?,1,?) RETURNING seq`, id, p.slot(), string(data)).Scan(&seq)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE conversation_proposals SET target=?,pending=?,record=? WHERE conversation=? AND target=? AND pending RETURNING seq`, p.slot(), p.State == "pending", string(data), id, target).Scan(&seq)
	}
	if err == nil && author != "" {
		err = addVersion(ctx, tx, seq, draftVersion{p.Version, author, now(), p.content()})
	}
	return p, err
}

func (s *server) listProposals(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	if r.URL.Query().Has("readiness") {
		s.proposalReadiness(w, r, id)
		return
	}
	if r.URL.Query().Has("id") {
		s.proposalSource(w, r, id)
		return
	}
	ps, err := s.st.proposals(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	ps = noteDrafts(ps)
	setMoveVersions(ps)
	for i := range ps {
		ps[i].Previous = nil // comparison is for the conversation reader only
	}
	writeJSON(w, 200, ps)
}

func (s *server) propose(w http.ResponseWriter, r *http.Request) {
	s.changeProposal(w, r, "propose")
}

func (s *server) reviewProposal(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if action == "withdraw" || action == "move" {
		if r.Header.Get("X-Fab-Client") != "chief" || r.Header.Get("X-Fab-Persistent") != "1" {
			httpError(w, 403, errors.New("only a conversation chief can "+action+" a proposal"))
			return
		}
	} else if !ownerNoteAction(w, r) {
		return
	}
	s.changeProposal(w, r, action)
}

func (s *server) changeProposal(w http.ResponseWriter, r *http.Request, action string) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	var req proposalRequest
	if !readBody(w, r, &req) {
		return
	}
	p, err := s.r.changeProposal(r.Context(), id, action, req)
	var bad ErrInvalidNote
	var invalid ErrInvalidDelete
	var managed ErrWorkstreamTask
	var changed *ErrDeleteChanged
	switch {
	case errors.As(err, &invalid), errors.As(err, &managed), errors.As(err, &changed):
		deleteError(w, err)
	case errors.Is(err, errMoveConflict):
		httpError(w, 409, err)
	case errors.As(err, &bad):
		httpError(w, 400, err)
	case errors.Is(err, errProposalChanged), errors.Is(err, errBaseChanged), errors.Is(err, errEditBaseChanged), errors.Is(err, errMoveReview):
		httpError(w, 409, err)
	case err != nil:
		conversationError(w, err)
	default:
		if action == "accept" {
			s.r.publish()
		}
		if req.Edits != nil {
			writeJSON(w, 200, map[string]string{"version": p.Version, "state": p.State})
			return
		}
		writeJSON(w, 200, p)
	}
}
