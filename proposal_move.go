package fab

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

type draftMove struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason"`
	Turn   int    `json:"turn"`
}

// A move can touch other slots. Fence the list the chief saw, including
// additions, withdrawals and owner decisions, without invalidating ordinary
// per-draft review buttons on unrelated edits.
func setMoveVersions(ps []proposal) {
	h := sha256.New()
	for _, p := range ps {
		fmt.Fprintln(h, p.Version)
	}
	snapshot := h.Sum(nil)
	for i, p := range ps {
		if p.State == "pending" && p.Base == nil && p.Operation == "" {
			ps[i].MoveVersion = fmt.Sprintf("%x", sha256.Sum256(append(snapshot, p.Version...)))
		}
	}
}

func moveDraft(ctx context.Context, tx *sql.Tx, id, from string, req proposalRequest) (proposal, error) {
	var moved proposal
	to := strings.TrimPrefix(strings.TrimSpace(req.To), "/")
	reason := strings.TrimSpace(req.Reason)
	if reason == "" || utf8.RuneCountInString(reason) > 240 {
		return moved, ErrInvalidNote{"give a move reason of 1–240 characters"}
	}
	for _, path := range []string{from, to} {
		if err := ValidPath(path); err != nil {
			return moved, ErrInvalidNote{err.Error()}
		}
	}
	ps, err := readProposals(ctx, tx, id, "")
	if err != nil {
		return moved, err
	}
	ps = noteDrafts(ps) // as listed
	setMoveVersions(ps)
	if req.Version == "" || !slices.ContainsFunc(ps, func(p proposal) bool {
		return p.Note.ID == from && p.MoveVersion == req.Version
	}) {
		return moved, errProposalChanged
	}
	if InScope(to, from) || InScope(from, to) {
		return moved, ErrInvalidNote{"source and destination must not overlap"}
	}
	// Don't merge scopes, revive a settled destination or split a mixed
	// subtree. Nothing here reserves a path in the real note tree.
	var taken bool
	err = tx.QueryRowContext(ctx, `WITH paths AS (SELECT id FROM notes UNION ALL SELECT id FROM workstreams)
		SELECT EXISTS(SELECT 1 FROM paths WHERE id=?1 OR id GLOB ?1 || '/*' OR id=?2 OR id GLOB ?2 || '/*')
		OR EXISTS(SELECT 1 FROM former_paths WHERE old=?2 OR old GLOB ?2 || '/*')`, from, to).Scan(&taken)
	if err != nil {
		return moved, err
	}
	if taken {
		return moved, fmt.Errorf("%w: source or destination overlaps real work or a reserved path", errMoveConflict)
	}
	// Do not move a pending draft that an already-accepted note relies on in context.
	var referrer string
	err = tx.QueryRowContext(ctx, `SELECT n.id FROM notes n, json_each(n.context) c
		WHERE (c.value = ?1 OR c.value GLOB ?1 || '/*' OR ?1 GLOB c.value || '/*')
		  AND NOT EXISTS (SELECT 1 FROM notes t WHERE t.id = c.value OR (length(t.id) > length(c.value) AND substr(t.id, 1, length(c.value) + 1) = c.value || '/'))
		LIMIT 1`, from).Scan(&referrer)
	if err == nil {
		return moved, fmt.Errorf("%w: accepted note /%s references /%s in context; update it or accept the draft first", errMoveConflict, referrer, from)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return moved, err
	}
	owners, err := taskOwnership(ctx, tx)
	if err != nil {
		return moved, err
	}
	paths := map[string]string{}
	for _, p := range ps {
		n := p.Note
		if InScope(n.ID, to) || p.State == "pending" && p.Move != nil && (InScope(to, p.Move.To) || InScope(p.Move.To, to)) {
			return moved, fmt.Errorf("%w: proposal at /%s conflicts with destination", errMoveConflict, n.ID)
		}
		if p.State != "pending" {
			continue
		}
		if InScope(n.ID, from) {
			paths[n.ID] = to + strings.TrimPrefix(n.ID, from)
		}
		if n.Kind == "TASK" && p.Base == nil {
			owners.Notes[n.ID] = n
			if dest, ok := paths[n.ID]; ok {
				n.ID = dest
				owners.Notes[dest] = n
			}
		}
	}
	for _, p := range ps {
		if p.State != "pending" {
			continue
		}
		before := p.Note
		before.BlockedBy = slices.Clone(before.BlockedBy)
		before.Context = slices.Clone(before.Context)
		before.Evidence = slices.Clone(before.Evidence)
		p.Previous, p.ChiefAnchor = &before, ""
		old := p.Note.ID
		dest, relocating := paths[old]
		dependencies := remapDraftRefs(p.Note.BlockedBy, paths)
		contexts := remapDraftContextRefs(p.Note.Context, from, to)
		evidence := remapDraftRefs(p.Note.Evidence, paths)
		if !relocating && !dependencies && !contexts && !evidence {
			continue
		}
		if p.Base != nil || p.Operation != "" {
			return moved, ErrInvalidNote{"cannot change an existing-note proposal at /" + old}
		}
		if p.Finding != "" {
			if _, err := followUpSource(ctx, tx, p.Finding, false, nil); err != nil {
				return moved, err
			}
		}
		if !relocating {
			// References can live outside the subtree checked above.
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM notes WHERE id=?)`, old).Scan(&exists); err != nil {
				return moved, err
			}
			if exists {
				return moved, errBaseChanged
			}
		} else {
			if p.needsParent() {
				before, _ := owners.EnclosingTask(old)
				after, ok := owners.EnclosingTask(dest)
				if !ok || after.ID != before.ID && after.ID != paths[before.ID] {
					return moved, ErrInvalidNote{"keep /" + old + " under its TASK"}
				}
			}
			p.Note.ID = dest
			p.DraftMoves = append(p.DraftMoves, draftMove{old, dest, reason, req.Turn})
		}
		if slices.Contains(p.Note.BlockedBy, p.Note.ID) {
			return moved, ErrInvalidNote{"move would block /" + p.Note.ID + " on itself"}
		}
		if err := validateContextRefs(p.Note.ID, p.Note.Context, p.Note.BlockedBy); err != nil {
			return moved, err
		}
		if !slices.Contains(p.Turns, req.Turn) {
			p.Turns = append(p.Turns, req.Turn)
		}
		saved, err := saveDraft(ctx, tx, id, old, p, false)
		if err != nil {
			return moved, err
		}
		if old == from {
			moved = saved
		}
	}
	return moved, nil
}

// Only whole path entries name other drafts. Leave prose, pinned citations
// and paths without a corresponding moved proposal exactly as supplied.
func remapDraftRefs(refs []string, paths map[string]string) bool {
	changed := false
	for i, ref := range refs {
		path := strings.TrimPrefix(ref, "/")
		if dest, ok := paths[path]; ok {
			refs[i] = strings.TrimSuffix(ref, path) + dest
			changed = true
		}
	}
	return changed
}

// Context entries may name either a moved draft note or a moved namespace
// prefix under from.
func remapDraftContextRefs(refs []string, from, to string) bool {
	changed := false
	for i, ref := range refs {
		path := strings.TrimPrefix(ref, "/")
		if InScope(path, from) {
			refs[i] = strings.TrimSuffix(ref, path) + to + strings.TrimPrefix(path, from)
			changed = true
		}
	}
	return changed
}
