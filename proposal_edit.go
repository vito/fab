package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

type proposalEdit struct {
	OldText string  `json:"oldText"`
	NewText *string `json:"newText"` // deletion must be explicit
}

// Locate every range before applying any replacement. Start the second
// search one byte later: even "aa" in "aaa" is ambiguous.
func editProposalText(source string, edits []proposalEdit) (string, error) {
	type match struct{ start, end, index int }
	matches := make([]match, len(edits))
	for i, e := range edits {
		if e.OldText == "" || e.NewText == nil {
			return "", ErrInvalidNote{fmt.Sprintf("edit %d: supply nonempty oldText and explicit newText", i+1)}
		}
		at := strings.Index(source, e.OldText)
		if at < 0 {
			return "", ErrInvalidNote{fmt.Sprintf("edit %d: oldText not found; reread the source", i+1)}
		}
		if strings.Contains(source[at+1:], e.OldText) {
			return "", ErrInvalidNote{fmt.Sprintf("edit %d: oldText is ambiguous; include more context", i+1)}
		}
		matches[i] = match{at, at + len(e.OldText), i}
	}
	slices.SortFunc(matches, func(a, b match) int { return a.start - b.start })
	var out strings.Builder
	pos := 0
	for _, m := range matches {
		if m.start < pos {
			return "", ErrInvalidNote{fmt.Sprintf("edit %d overlaps another edit; combine them", m.index+1)}
		}
		out.WriteString(source[pos:m.start])
		out.WriteString(*edits[m.index].NewText)
		pos = m.end
	}
	out.WriteString(source[pos:])
	return out.String(), nil
}

var errEditBaseChanged = errors.New("stored note changed or missing; reread noteProposals(id) before proposing an amendment")

// Keep the revision identity separate from the proposal version and out
// of the stored Base, which must still compare equal to a plain scanNote.
func proposalCitation(ctx context.Context, tx *sql.Tx, n *Note) (string, error) {
	if n == nil {
		return "", nil
	}
	var seq int64
	err := tx.QueryRowContext(ctx, `SELECT seq FROM note_revisions WHERE id=? AND rev=?`, n.ID, n.Rev).Scan(&seq)
	if err != nil {
		return "", err
	}
	return citation(seq, n.Rev), nil
}

type proposalPage struct {
	ID           string `json:"id"`
	Version      string `json:"version"`
	State        string `json:"state"`
	Operation    string `json:"operation,omitempty"`
	To           string `json:"to,omitempty"`
	BaseCitation string `json:"baseCitation,omitempty"`
	Kind         string `json:"kind,omitempty"`
	NextOffset   int    `json:"nextOffset,omitempty"`
	Text         string `json:"text,omitempty"`
}

// Only a pending note draft supplies text. A settled proposal fences the
// slot but its historical text is never a source for a new amendment.
func (s *server) proposalSource(w http.ResponseWriter, r *http.Request, id string) {
	target := strings.Trim(strings.TrimSpace(r.URL.Query().Get("id")), "/")
	offset, err := recallOffset(r)
	if err != nil || target == "" {
		httpError(w, 400, errors.New("supply a note id and nonnegative offset"))
		return
	}
	page, err := s.st.proposalSource(r.Context(), id, target)
	if err != nil {
		storeError(w, err)
		return
	}
	// Recorded chief results can be clipped at 2000. Account for JSON
	// escaping and multibyte characters, but keep offsets in runes.
	text := []rune(page.Text)
	offset = min(offset, len(text))
	end := min(offset+1800, len(text))
	for {
		page.Text = string(text[offset:end])
		if end < len(text) {
			page.NextOffset = end
		}
		encoded, _ := json.Marshal(page)
		if len(encoded) < 2000 {
			writeJSON(w, 200, page)
			return
		}
		if end-offset <= 1 {
			httpError(w, 400, errors.New("note id too long for a scoped read"))
			return
		}
		end = offset + (end-offset)/2
	}
}

func (s *Store) proposalSource(ctx context.Context, id, target string) (proposalPage, error) {
	var page proposalPage
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	p, err := latestProposal(ctx, tx, id, target)
	if err != nil {
		return page, err
	}
	page = proposalPage{ID: target, Version: p.Version, State: p.State, Operation: p.Operation}
	if p.State == "pending" {
		if p.Move != nil {
			page.To = p.Move.To
		}
		if p.Operation != "deletion" {
			page.Kind, page.Text = p.Note.Kind, p.Note.Text
		}
		return page, nil
	}
	if page.State == "" {
		page.State = "none"
	}
	n, err := proposalBase(ctx, tx, target)
	if err != nil || n == nil {
		return page, err
	}
	page.Kind, page.Text = n.Kind, n.Text
	page.BaseCitation, err = proposalCitation(ctx, tx, n)
	return page, err
}
