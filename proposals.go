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
	Move         *movePreview `json:"move,omitempty"`
	Prerequisite string       `json:"prerequisite,omitempty"` // derived only for display
}

// Only a new or reopened question acquires an owner. Revising an open
// question cannot change its owner, even if a nearer TASK is proposed.
func (p proposal) asksQuestion() bool {
	return p.Note.NeedsAnswer() && (p.Base == nil || !p.Base.NeedsAnswer())
}

type proposalRequest struct {
	Rejected  []string  `json:"rejected"`
	Finding   string    `json:"finding"`
	Turn      int       `json:"turn"`
	Version   string    `json:"version"`
	Note      NoteInput `json:"note"`
	Operation string    `json:"operation,omitempty"`
	To        string    `json:"to,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	Token     string    `json:"token,omitempty"`
}

var (
	errProposalChanged = errors.New("proposal changed or already reviewed; check the latest version")
	errBaseChanged     = errors.New("note changed since proposal; dismiss and propose again against the current note")
)

func (s *Store) proposals(ctx context.Context, id string) ([]proposal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT record FROM conversation_proposals WHERE conversation=? ORDER BY seq`, id)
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
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, p := range out {
		if p.State == "pending" && p.asksQuestion() {
			out[i].Prerequisite, err = proposedParent(ctx, s.db, id, p.Note.ID)
			if err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// Check ancestors nearest first. A real TASK wins over a proposal revising
// it. Don't let accepting a question first give it to a more distant TASK:
// that ownership would then prevent inserting the intended TASK.
func proposedParent(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, conversation, path string) (string, error) {
	for _, id := range Ancestors(path) {
		var actual, pending bool
		err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM notes WHERE id=? AND kind='TASK'),
			EXISTS(SELECT 1 FROM conversation_proposals WHERE conversation=? AND target=? AND pending
			AND json_extract(record,'$.operation') IS NULL AND json_extract(record,'$.note.kind')='TASK')`, id, conversation, id).Scan(&actual, &pending)
		if err != nil || actual {
			return "", err
		}
		if pending {
			return id, nil
		}
	}
	return "", nil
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
	if in.BlockedBy == nil && in.Kind != "DECISION" {
		in.BlockedBy = old.BlockedBy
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
	var turn int
	var state string
	err = tx.QueryRowContext(ctx, `SELECT turn,state FROM conversation_turns WHERE id=? ORDER BY turn DESC LIMIT 1`, id).Scan(&turn, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	target := strings.Trim(strings.TrimSpace(req.Note.ID), "/")
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT record FROM conversation_proposals WHERE conversation=? AND target=? ORDER BY seq DESC LIMIT 1`, id, target).Scan(&raw)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &p)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return p, err
	}
	fresh := p.State != "pending"
	if req.Version != p.Version || fresh && action != "propose" {
		return p, errProposalChanged
	}
	if action != "dismiss" {
		var base *Note
		n, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id=?`, target))
		if err == nil {
			base = &n
		} else if !errors.Is(err, sql.ErrNoRows) {
			return p, err
		}
		if fresh {
			var managed bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workstreams WHERE id=?)`, target).Scan(&managed); err != nil {
				return p, err
			}
			if managed {
				return p, ErrInvalidNote{"cannot propose a revision to a workstream's TASK"}
			}
			p = proposal{State: "pending", Base: base, Note: n}
		} else if !reflect.DeepEqual(p.Base, base) {
			return p, errBaseChanged
		}
	}
	if action == "propose" && req.Finding != "" {
		if p.Finding != "" && req.Finding != p.Finding {
			return p, ErrInvalidNote{"cannot change the source finding"}
		}
		p.Finding = req.Finding
	}
	var source *findingRow
	if p.Finding != "" && action != "dismiss" {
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
	switch action {
	case "propose", "edit":
		if action == "propose" {
			if req.Turn != turn || !(threadSummary{State: state}).active() {
				return p, errBusy
			}
			if !slices.Contains(p.Turns, turn) {
				p.Turns = append(p.Turns, turn)
			}
		}
		if !fresh && req.Operation != p.Operation || action == "edit" && p.Operation != "" {
			return p, ErrInvalidNote{"cannot change proposal type; dismiss first"}
		}
		if req.Operation != "" {
			if p.Base == nil {
				return p, ErrInvalidNote{"an operation needs an existing note"}
			}
			p.Operation, p.Reason = req.Operation, strings.TrimSpace(req.Reason)
			if err := r.noteOperation(ctx, tx, &p, req, false); err != nil {
				return p, err
			}
		} else if err := p.revise(req.Note); err != nil {
			return p, err
		}
		if source != nil {
			if p.Note.Kind != "TASK" || p.Note.Status != "OPEN" {
				return p, ErrInvalidNote{"a finding follow-up must be an open TASK"}
			}
			p.refreshHistory(source)
		}
		if err = checkImages(ctx, tx, p.Note.Images); err != nil {
			return p, err
		}
		for _, img := range p.Note.Images {
			if p.Base != nil && slices.ContainsFunc(p.Base.Images, func(b ImageRef) bool { return b.ID == img.ID }) {
				continue
			}
			var submitted bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_turns t,json_each(t.images) i WHERE t.id=? AND i.value ->> 'id'=?)`, id, img.ID).Scan(&submitted); err != nil {
				return p, err
			}
			if !submitted {
				return p, ErrInvalidNote{"image not submitted in this conversation"}
			}
		}
	case "dismiss":
		p.State = "dismissed"
	case "accept":
		if req.Operation != p.Operation {
			return p, errProposalChanged
		}
		if p.Operation != "" {
			if err := r.noteOperation(ctx, tx, &p, req, true); err != nil {
				return p, err
			}
			p.State = "accepted"
			break
		}
		// Only the persisted projection, never replacement text from the
		// accept request. Run the same ownership, path and dependency checks
		// as PutNote, including any TASKs accepted since this was drafted.
		n := p.Note
		in := NoteInput{Images: append([]ImageRef{}, n.Images...), ID: n.ID, Kind: n.Kind, Text: n.Text, By: n.By, Status: n.Status,
			Evidence: n.Evidence, Labels: n.Labels, BlockedBy: n.BlockedBy, Blocking: &n.Blocking,
			Options: n.Options, Recommended: n.Recommended, Design: &n.Design, KeepAgent: true}
		n, err = in.normalize()
		if err != nil {
			return p, err
		}
		if p.asksQuestion() {
			parent, err := proposedParent(ctx, tx, id, target)
			if err != nil {
				return p, err
			}
			if parent != "" {
				return p, ErrInvalidNote{"accept TASK /" + parent + " first"}
			}
		}
		p.Note, err = recordNote(ctx, tx, in, n)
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
	p.Version = rand.Text()
	data, err := json.Marshal(p)
	if err != nil {
		return p, err
	}
	if fresh {
		_, err = tx.ExecContext(ctx, `INSERT INTO conversation_proposals(conversation,target,pending,record) VALUES(?,?,1,?)`, id, target, string(data))
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE conversation_proposals SET pending=?,record=? WHERE conversation=? AND target=? AND pending`, p.State == "pending", string(data), id, target)
	}
	if err != nil {
		return p, err
	}
	// A refinement changes neither pending count nor transcript. Invalidate
	// the idle detail cache in other tabs without publishing a note event.
	if _, err = tx.ExecContext(ctx, `UPDATE conversation_turns SET updated_at=? WHERE id=? AND turn=?`, now(), id, turn); err != nil {
		return p, err
	}
	return p, tx.Commit()
}

func (s *server) listProposals(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.r.ownsThread(id) {
		storeError(w, ErrNotFound)
		return
	}
	ps, err := s.st.proposals(r.Context(), id)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, 200, ps)
}

func (s *server) propose(w http.ResponseWriter, r *http.Request) {
	s.changeProposal(w, r, "propose")
}

func (s *server) reviewProposal(w http.ResponseWriter, r *http.Request) {
	if !ownerNoteAction(w, r) {
		return
	}
	s.changeProposal(w, r, r.PathValue("action"))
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
	case errors.Is(err, errProposalChanged), errors.Is(err, errBaseChanged):
		httpError(w, 409, err)
	case err != nil:
		conversationError(w, err)
	default:
		if action == "accept" {
			s.r.publish()
		}
		writeJSON(w, 200, p)
	}
}
