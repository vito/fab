package fab

import (
	"context"
	"database/sql"
	"reflect"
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

func (r *Runner) noteOperation(ctx context.Context, tx *sql.Tx, p *proposal, req proposalRequest, accept bool) error {
	from := p.Note.ID
	if err := ValidPath(from); err != nil {
		return ErrInvalidNote{err.Error()}
	}
	switch p.Operation {
	case "move":
		to := strings.TrimPrefix(strings.TrimSpace(req.To), "/")
		if accept {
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
		if !accept {
			p.Move = preview
			return nil
		}
		if !reflect.DeepEqual(p.Move, preview) {
			return errBaseChanged
		}
		return applyMove(ctx, tx, from, to, nil)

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
