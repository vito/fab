package fab

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
)

var taskRepo = regexp.MustCompile(`^[a-zA-Z0-9-]+/[a-zA-Z0-9_.-]+$`)

// startable reports whether a label names one repository, just as fab
// stores it.
func startable(repo string) bool {
	return taskRepo.MatchString(repo) || namesHost(repo) && forgeOf(repo) != nil && repoName(repo) == repo
}

// Don't guess a repository or offer a path that can't name a workstream.
func startRepo(n Note) string {
	repos := repoLabels(n.Labels)
	if n.Kind != "TASK" || !n.open() || ValidWorkstreamPath(n.ID) != nil || len(repos) != 1 || !startable(repos[0]) {
		return ""
	}
	return repos[0]
}

func (p proposal) startCandidate() bool {
	return p.State == "pending" && p.Operation == "" && startRepo(p.Note) != ""
}

// Only poll this projection while reviewing candidates. A new proposal
// version needs a fresh projection even when the ledger hasn't changed.
func (s *server) proposalReadiness(w http.ResponseWriter, r *http.Request, id string) {
	ctx := r.Context()
	seq, err := s.st.LastFeedSeq(ctx)
	if err != nil {
		storeError(w, err)
		return
	}
	cursor := strconv.FormatInt(seq, 10)
	if r.URL.Query().Get("readiness") == cursor {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	ps, err := s.st.proposals(ctx, id)
	if err != nil {
		storeError(w, err)
		return
	}
	notes, err := s.st.Notes(ctx, NoteQuery{})
	if err != nil {
		storeError(w, err)
		return
	}
	wss, err := s.st.Workstreams(ctx)
	if err != nil {
		storeError(w, err)
		return
	}
	paths, err := s.st.formerPaths(ctx)
	if err != nil {
		storeError(w, err)
		return
	}
	// Project drafts independently, replacing any existing TASK's blockedBy.
	reasons := map[string]string{}
	targets := map[string]steerReadiness{}
	for _, p := range ps {
		if p.Steer != nil && p.State == "pending" {
			targets[p.Version] = p.Steer.readiness(paths, wss)
		}
		if !p.startCandidate() {
			continue
		}
		projected := slices.DeleteFunc(slices.Clone(notes), func(n Note) bool { return n.ID == p.Note.ID })
		x := BuildNoteIndex(append(projected, p.Note), wss, nil)
		_, exists := x.WS[p.Note.ID]
		switch {
		case exists:
			reasons[p.Version] = "Workstream already exists"
		case !dependenciesExist(x, p.Note) || x.Blocked(p.Note.ID):
			reasons[p.Version] = "Blocked by dependencies"
		case !contextTargetsExist(x, p.Note):
			reasons[p.Version] = "Missing context target"
		case !x.Ready(p.Note.ID):
			reasons[p.Version] = "Work already underway"
		default:
			reasons[p.Version] = ""
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"cursor": cursor, "reasons": reasons, "targets": targets})
}

func dependenciesExist(x *NoteIndex, n Note) bool {
	for _, b := range n.BlockedBy {
		if _, ok := x.Notes[b]; !ok || b == n.ID {
			return false
		}
	}
	return true
}

func contextTargetsExist(x *NoteIndex, n Note) bool {
	for _, c := range n.Context {
		found := false
		for id := range x.Notes {
			if id != n.ID && InScope(id, c) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

var errAcceptedTask = errors.New("accepted TASK changed or is no longer available; check its history")

// Accept and Start are separate writes. Recheck both the accepted revision
// and readiness inside creation, including on a late retry. Never replace
// the note with composer fields (which would also lose its evidence).
func (w *Workstream) adoptAccepted(ctx context.Context, tx *sql.Tx, task Note) error {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT record FROM conversation_proposals
		WHERE target=? AND NOT pending AND json_extract(record,'$.version')=?`, w.ID, w.acceptedVersion).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return errAcceptedTask
	}
	if err != nil {
		return err
	}
	var p proposal
	if err := unmarshalProposal([]byte(raw), &p); err != nil {
		return err
	}
	if p.State != "accepted" || p.Operation != "" || p.Note.ID != task.ID || p.Note.Rev != task.Rev || !p.Note.UpdatedAt.Equal(task.UpdatedAt) {
		return errAcceptedTask
	}
	notes, err := readNotes(ctx, tx, NoteQuery{})
	if err != nil {
		return err
	}
	wss, err := readWorkstreams(ctx, tx)
	if err != nil {
		return err
	}
	x := BuildNoteIndex(notes, wss, nil)
	w.Repo = startRepo(task)
	if w.Repo == "" || !x.Ready(task.ID) || !dependenciesExist(x, task) || !contextTargetsExist(x, task) {
		return ErrInvalidWorkstream{"TASK is not ready to start; check its dependencies, context and repository"}
	}
	w.Title, w.Brief = firstLine(task.Text), taskBrief(task.Text)
	return nil
}
