package fab

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// Opening a pull request on someone else's project. The factory asks, with
// a question of kind "opening"; only the owner answers, with the form fab's
// UI shows for it, and the pull request opens with the text it showed.

const openingKind = "opening"

// openingDraft is the pull request such a question is about: the draft in
// the workstream's state, which is the only one there is.
type openingDraft struct {
	Repo  string `json:"repo"`
	Name  string `json:"name"` // Repo without its forge's host
	Head  string `json:"head"`
	Base  string `json:"base"`
	Note  string `json:"note"` // the owner's, from the last time it asked
	Title string `json:"title"`
	Body  string `json:"body"`
	// Revision names all of the above, as this question shows it.
	Revision string `json:"revision"`
}

var (
	errOpeningForm    = errNotAllowed{"only the owner can open this pull request, with the form in fab's UI, where he can add a note of his own. Leave it in Needs you"}
	errOpeningChanged = errors.New("the pull request changed since this form was loaded, so nothing was opened. Look at what changed, then open it")
	errOpeningQueued  = errors.New("fab is still working on something you sent this workstream, so nothing was opened. Try again once it has")
)

// draftToOpen is what question q asks to open, or nil if state has none.
func draftToOpen(q Question, state State) *openingDraft {
	var f struct{ PRs []trackedPull }
	json.Unmarshal(state, &f)
	i := slices.IndexFunc(f.PRs, func(p trackedPull) bool {
		return p.held() && !p.Retired && cmp.Or(p.State, "OPEN") == "OPEN"
	})
	if i < 0 {
		return nil
	}
	p := f.PRs[i]
	d := openingDraft{Repo: p.Repo, Name: repoTitle(p.Repo), Head: p.Head, Base: p.Base, Note: p.OwnerNote, Title: p.Title, Body: p.Body}
	raw, _ := json.Marshal([]any{q.Instance, d, p.HeadRepo})
	sum := sha256.Sum256(raw)
	d.Revision = hex.EncodeToString(sum[:])
	return &d
}

// repoTitle is a repository's name without its forge's host, as people
// there call it (the factory's repoTitle).
func repoTitle(repo string) string {
	if strings.Count(repo, "/") > 1 {
		_, repo, _ = strings.Cut(repo, "/")
	}
	return repo
}

// attachOpenings gives each open question of kind opening its draft.
func (s *Store) attachOpenings(ctx context.Context, qs []Question) error {
	for i, q := range qs {
		if q.Kind != openingKind || !q.Open() {
			continue
		}
		_, state, err := s.Workstream(ctx, q.WS)
		if errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return err
		}
		qs[i].Opening = draftToOpen(q, State(state))
	}
	return nil
}

// openingInput is the form as the owner sent it.
type openingInput struct {
	Instance int64  `json:"instance"`
	Revision string `json:"revision"`
	Note     string `json:"note"`
	Title    string `json:"title"`
	Body     string `json:"body"`
}

// openPull answers the question id with the owner's text, unless what the
// form showed has changed.
func (s *Store) openPull(ctx context.Context, id string, in openingInput) (Question, error) {
	ws, key, ok := parseQuestionID(id)
	if !ok {
		return Question{}, ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Question{}, err
	}
	defer tx.Rollback()
	q, err := scanQ(tx.QueryRowContext(ctx, `SELECT `+qCols+` FROM questions WHERE ws = ? AND key = ?`, ws, key))
	if errors.Is(err, sql.ErrNoRows) || err == nil && q.Kind != openingKind {
		return q, ErrNotFound
	} else if err != nil {
		return q, err
	}
	if !q.Open() {
		return q, ErrAnswered
	}
	// A steer goes first, and closes the question. The text would go with it.
	var queued bool
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(state,''), EXISTS(SELECT 1 FROM events e WHERE e.ws=workstreams.id AND e.kind!='tick'
		AND NOT EXISTS(SELECT 1 FROM steps s WHERE s.event_seq=e.seq)) FROM workstreams WHERE id=?`, ws).Scan(&state, &queued); err != nil {
		return q, err
	}
	if queued {
		return q, errOpeningQueued
	}
	if d := draftToOpen(q, State(state)); in.Instance != q.Instance || d == nil || d.Revision != in.Revision {
		return q, errOpeningChanged
	}
	text := map[string]string{"note": ownersNote(in.Note), "title": strings.TrimSpace(in.Title), "body": plainLines(in.Body)}
	answer := "Open pull request"
	if text["note"] == "" {
		answer = "Open without a note"
	}
	q, _, err = recordAnswer(ctx, tx, q, answer, "", map[string]any{"kind": "answered", "question": q.Key, "answer": answer, "opening": text})
	if err != nil {
		return q, err
	}
	return q, tx.Commit()
}

func plainLines(text string) string { return strings.ReplaceAll(text, "\r\n", "\n") }

// ownersNote is the note as written, without the blank lines around it: the
// description has one between the note and the rest.
func ownersNote(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return strings.Trim(plainLines(text), "\n")
}

// openPull is the form's submit.
func (s *server) openPull(w http.ResponseWriter, r *http.Request) {
	if !ownersView(r) {
		storeError(w, errOpeningForm)
		return
	}
	var in openingInput
	if !readBody(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Title) == "" {
		httpError(w, http.StatusBadRequest, errors.New("the pull request needs a title"))
		return
	}
	q, err := s.st.openPull(r.Context(), r.PathValue("id"), in)
	switch {
	case errors.Is(err, errOpeningChanged), errors.Is(err, errOpeningQueued):
		httpError(w, http.StatusConflict, err)
		return
	case err != nil:
		storeError(w, fmt.Errorf("open the pull request: %w", err))
		return
	}
	s.r.Kick(q.WS)
	writeJSON(w, http.StatusOK, map[string]any{"question": q})
}
