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
	// Automatic: fab opens later ones on Repo without asking, as set now.
	Automatic bool `json:"automatic"`
	headRepo  string
	// Revision names all of the above, as this question shows it.
	Revision string `json:"revision"`
}

var (
	errOpeningForm    = errNotAllowed{"only the owner can open this pull request, with the form in fab's UI, where he can add a note of his own. Leave it in Needs you"}
	errOpeningChanged = errors.New("the pull request changed since this form was loaded, so nothing was opened. Look at what changed, then open it")
	errOpeningSetting = errors.New("whether fab asks before it opens pull requests on this repository changed since this form was loaded, so nothing was opened. Check the box below, then open it")
	errOpeningQueued  = errors.New("fab is still working on something you sent this workstream, so nothing was opened. Try again once it has")
)

// draftToOpen is what question q asks to open, or nil if state has none.
func draftToOpen(q Question, state State, automatic []automaticRepo) *openingDraft {
	i, p := draftIn(state)
	if i < 0 {
		return nil
	}
	d := openingDraft{Repo: p.Repo, Name: repoTitle(p.Repo), Head: p.Head, Base: p.Base, Note: p.OwnerNote, Title: p.Title, Body: p.Body, headRepo: p.HeadRepo}
	// As the factory's openedUnasked has it.
	d.Automatic = slices.ContainsFunc(automatic, func(r automaticRepo) bool {
		return strings.EqualFold(r.Repo, p.Repo) && r.ID == repoID(state)
	})
	d.Revision = d.revision(q)
	return &d
}

func (d openingDraft) revision(q Question) string {
	d.Revision = ""
	raw, _ := json.Marshal([]any{q.Instance, d, d.headRepo})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// repoID is the forge's ID of the workstream's repository, if it has any.
func repoID(state State) string {
	var known struct{ RepoID string }
	json.Unmarshal(state, &known)
	return known.RepoID
}

// draftIn is the draft fab keeps in state and its place in prs, or -1.
func draftIn(state State) (int, trackedPull) {
	var f struct{ PRs []trackedPull }
	json.Unmarshal(state, &f)
	i := slices.IndexFunc(f.PRs, func(p trackedPull) bool {
		return p.held() && !p.Retired && cmp.Or(p.State, "OPEN") == "OPEN"
	})
	if i < 0 {
		return i, trackedPull{}
	}
	return i, f.PRs[i]
}

// keepOpening puts the text of a form into its draft when the step that
// should have done so was refused, so that the form has it when fab asks
// again. With a lost step the factory does the same (withOwnersText).
func keepOpening(ctx context.Context, tx *sql.Tx, ws string, said openingText) error {
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(state,'') FROM workstreams WHERE id=?`, ws).Scan(&state); err != nil {
		return err
	}
	i, p := draftIn(State(state))
	if i < 0 {
		return nil
	}
	edited := p.OwnerEdited || said.Title != strings.TrimSpace(p.Title) || said.Body != plainLines(p.Body)
	at := fmt.Sprintf("$.prs[%d].", i)
	_, err := tx.ExecContext(ctx, `UPDATE workstreams SET state=json_set(state, ?,?, ?,?, ?,?, ?,json(?)) WHERE id=?`,
		at+"ownerNote", said.Note, at+"title", said.Title, at+"body", said.Body, at+"ownerEdited", fmt.Sprint(edited), ws)
	return err
}

// guardSeeds gives pull requests assigned to a new workstream what protects
// the owner's words on them where another one already records them.
func guardSeeds(ctx context.Context, tx *sql.Tx, seeds []trackedPull) error {
	for i, seed := range seeds {
		rows, err := tx.QueryContext(ctx, `SELECT p.value FROM workstreams w, json_each(nullif(w.state,''),'$.prs') p
			WHERE json_extract(p.value,'$.number')=? ORDER BY w.updated_at DESC, w.id`, seed.Number)
		if err != nil {
			return err
		}
		for rows.Next() && seeds[i].pullGuard == (pullGuard{}) {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				rows.Close()
				return err
			}
			var p trackedPull
			if json.Unmarshal([]byte(raw), &p) == nil && strings.EqualFold(repoName(p.Repo), repoName(seed.Repo)) {
				seeds[i].pullGuard = p.pullGuard
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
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
	automatic, err := automaticRepos(ctx, s.db)
	if err != nil {
		return err
	}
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
		qs[i].Opening = draftToOpen(q, State(state), automatic)
	}
	return nil
}

// openingInput is the form as the owner sent it.
type openingInput struct {
	Instance int64  `json:"instance"`
	Revision string `json:"revision"`
	openingText
	// Automatic: whether later ones on this repository open without asking.
	Automatic bool `json:"automatic"`
}

type openingText struct {
	Note  string `json:"note"`
	Title string `json:"title"`
	Body  string `json:"body"`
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
	automatic, err := automaticRepos(ctx, tx)
	if err != nil {
		return q, err
	}
	d := draftToOpen(q, State(state), automatic)
	if in.Instance != q.Instance || d == nil || d.Revision != in.Revision {
		if d != nil {
			d.Automatic = !d.Automatic
			if d.revision(q) == in.Revision {
				return q, errOpeningSetting
			}
		}
		return q, errOpeningChanged
	}
	// What the box showed. If he left it alone, so does this.
	if in.Automatic != d.Automatic {
		if err := setAutomatic(ctx, tx, automaticRepo{Repo: d.Repo, ID: repoID(State(state))}, in.Automatic); err != nil {
			return q, err
		}
	}
	text := openingText{Note: ownersNote(in.Note), Title: strings.TrimSpace(in.Title), Body: plainLines(in.Body)}
	answer := "Open pull request"
	if text.Note == "" {
		answer = "Open without a note"
	}
	q, _, err = recordAnswer(ctx, tx, q, answer, "", map[string]any{"kind": "answered", "question": q.Key, "answer": answer, "opening": text})
	if err != nil {
		return q, err
	}
	return q, tx.Commit()
}

// automaticRepo is a repository of someone else's on which the owner lets fab
// open pull requests without asking. Only his own choice puts one here. ID is
// its forge's, if it has any: another repository can get the same name.
type automaticRepo struct {
	Repo string `json:"repo"`
	ID   string `json:"id"`
}

type rowQuery interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func automaticRepos(ctx context.Context, db rowQuery) ([]automaticRepo, error) {
	repos := []automaticRepo{}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='automaticOpening'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return repos, nil
	} else if err != nil {
		return nil, err
	}
	return repos, json.Unmarshal(raw, &repos)
}

func setAutomatic(ctx context.Context, tx *sql.Tx, repo automaticRepo, on bool) error {
	repos, err := automaticRepos(ctx, tx)
	if err != nil {
		return err
	}
	repos = slices.DeleteFunc(repos, func(r automaticRepo) bool { return strings.EqualFold(r.Repo, repo.Repo) })
	if on {
		repos = append(repos, repo)
	}
	raw, err := json.Marshal(repos)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES('automaticOpening',?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(raw))
	return err
}

// askAgain turns automatic opening off for a repository.
func (s *server) askAgain(w http.ResponseWriter, r *http.Request) {
	if !ownersView(r) {
		storeError(w, errNotAllowed{"only the owner can change where fab opens pull requests without asking, in Settings"})
		return
	}
	var in struct{ Repo string }
	if !readBody(w, r, &in) {
		return
	}
	tx, err := s.st.db.BeginTx(r.Context(), nil)
	if err != nil {
		storeError(w, err)
		return
	}
	defer tx.Rollback()
	if err := setAutomatic(r.Context(), tx, automaticRepo{Repo: in.Repo}, false); err != nil {
		storeError(w, err)
		return
	}
	repos, err := automaticRepos(r.Context(), tx)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"automaticOpening": repos})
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
	case errors.Is(err, errOpeningChanged), errors.Is(err, errOpeningSetting), errors.Is(err, errOpeningQueued):
		httpError(w, http.StatusConflict, err)
		return
	case err != nil:
		storeError(w, fmt.Errorf("open the pull request: %w", err))
		return
	}
	s.r.Kick(q.WS)
	writeJSON(w, http.StatusOK, map[string]any{"question": q})
}
