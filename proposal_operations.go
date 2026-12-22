package fab

import (
	"context"
	"database/sql"
	"reflect"
	"slices"
	"strings"
)

// The version covers the entire move, not just the source note. Keep a
// stable list so a new descendant or reference requires a new review.
type movePreview struct {
	To         string   `json:"to"`
	Notes      []string `json:"notes"`
	References []string `json:"references"`
	Sequences  []int64  `json:"sequences"` // distinguishes reuse of a path
}

// A repeated branch label may move to the end during inheritance. Compare
// label sets, not their presentation order. Images retain order and captions.
func moveMetadata(n Note) NoteInput {
	in := draftInput(n)
	in.Text = ""
	in.Labels = slices.Sorted(slices.Values(n.Labels))
	if len(n.Images) > 0 {
		in.Images = n.Images
	}
	return in
}

func (r *Runner) noteOperation(ctx context.Context, tx *sql.Tx, conversation string, p *proposal, req proposalRequest, accept bool) error {
	from := p.Note.ID
	if err := ValidPath(from); err != nil {
		return ErrInvalidNote{err.Error()}
	}
	switch p.Operation {
	case "move":
		// A real move can carry a text revision, not a change of kind,
		// ownership or other metadata. Check both refinement orders.
		if !reflect.DeepEqual(moveMetadata(*p.Base), moveMetadata(p.Note)) {
			return ErrInvalidNote{"only text changes can be combined with a move"}
		}
		draft := *p.Base
		draft.Text = p.Note.Text
		p.Note = draft
		retarget := !accept && req.Operation == "move"
		to := strings.TrimPrefix(strings.TrimSpace(req.To), "/")
		if !retarget {
			to = p.Move.To
		}
		if err := ValidPath(to); err != nil {
			return ErrInvalidNote{err.Error()}
		}
		wss, err := r.planMove(ctx, tx, from, to)
		if err != nil {
			return err
		}
		if len(wss) != 0 {
			return ErrInvalidNote{"move workstreams separately in Notes"}
		}
		preview, err := previewNoteMove(ctx, tx, from, to)
		if err != nil {
			return err
		}
		if retarget {
			p.Move = preview
		} else if !reflect.DeepEqual(p.Move, preview) {
			return errBaseChanged
		}
		if !accept {
			return nil
		}
		// An older tab can fetch this exact version but only offer “Accept move”.
		revise := draft.Text != p.Base.Text
		if revise && !req.Revise {
			return errMoveReview
		}
		if err := applyMove(ctx, tx, from, to, nil); err != nil || !revise {
			return err
		}
		// Use the rewritten references, not a pre-move copy. The receipt
		// stays keyed by source, fencing late calls to that proposal.
		moved, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id=?`, to))
		if err != nil {
			return err
		}
		moved.Text = draft.Text
		moved.Labels = nil // inherit in place rather than reapplying the branch label
		saved, err := r.Store.recordDraft(ctx, tx, conversation, moved)
		if err != nil {
			return err
		}
		p.Note = saved
		p.Note.ID = from
		return nil

	case "deletion":
		if req.To != "" {
			return ErrInvalidNote{"deletion has no destination"}
		}
		// Never put the confirmation token into a conversation. The owner
		// obtains it through the same live preview as a direct deletion.
		x, err := deletionIndex(ctx, tx, from)
		if err != nil {
			return err
		}
		preview, err := r.planDeleteFrom(ctx, deleteKindNote, from, false, x, tx)
		if err != nil || !accept {
			return err
		}
		if req.Token == "" || req.Token != preview.Token {
			return &ErrDeleteChanged{Preview: preview, Missing: req.Token == ""}
		}
		return applyDeleteTx(ctx, tx, preview, DeleteResult{})
	default:
		return ErrInvalidNote{"expected move or deletion"}
	}
}

func previewNoteMove(ctx context.Context, tx *sql.Tx, from, to string) (*movePreview, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, (SELECT coalesce(max(seq),0) FROM note_revisions WHERE id=n.id)
		FROM notes n WHERE id=?1 OR id GLOB ?1 || '/*'
		OR EXISTS (SELECT 1 FROM json_each(blocked_by) WHERE value=?1 OR value GLOB ?1 || '/*')
		OR EXISTS (SELECT 1 FROM json_each(context) WHERE value=?1 OR value GLOB ?1 || '/*')
		OR EXISTS (SELECT 1 FROM json_each(labels) WHERE value='ws:' || ?1 OR value GLOB 'ws:' || ?1 || '/*')
		ORDER BY id`, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	p := &movePreview{To: to, References: []string{}}
	for rows.Next() {
		var id string
		var seq int64
		if err := rows.Scan(&id, &seq); err != nil {
			return nil, err
		}
		p.Sequences = append(p.Sequences, seq)
		if InScope(id, from) {
			p.Notes = append(p.Notes, id)
		} else {
			p.References = append(p.References, id)
		}
	}
	return p, rows.Err()
}

// A single-note preview needs all referring notes and only the workstream
// at the target (if any). Read both from the same snapshot as the draft.
func deletionIndex(ctx context.Context, tx *sql.Tx, id string) (*NoteIndex, error) {
	var managed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workstreams WHERE id=?)`, id).Scan(&managed); err != nil {
		return nil, err
	}
	if managed {
		return nil, ErrWorkstreamTask{id}
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+noteCols+` FROM notes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	x := &NoteIndex{Notes: map[string]Note{}}
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			return nil, err
		}
		x.Notes[n.ID] = n
	}
	return x, rows.Err()
}
