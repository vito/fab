package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
)

var taskRepo = regexp.MustCompile(`^[a-zA-Z0-9-]+/[a-zA-Z0-9_.-]+$`)

// Don't guess a repository or offer a path that can't name a workstream.
func startRepo(n Note) string {
	repos := repoLabels(n.Labels)
	if n.Kind != "TASK" || !n.open() || ValidWorkstreamPath(n.ID) != nil || len(repos) != 1 || !taskRepo.MatchString(repos[0]) {
		return ""
	}
	return repos[0]
}

// Project each draft independently, including replacements of an existing
// TASK's blockedBy. A different pending proposal isn't a recorded note.
func (s *Store) previewStarts(ctx context.Context, ps []proposal) error {
	var notes []Note
	var wss []Workstream
	for i, p := range ps {
		if p.State != "pending" || p.Operation != "" || startRepo(p.Note) == "" {
			continue
		}
		if notes == nil {
			var err error
			notes, err = s.Notes(ctx, NoteQuery{})
			if err != nil {
				return err
			}
			wss, err = s.Workstreams(ctx)
			if err != nil {
				return err
			}
		}
		projected := slices.DeleteFunc(slices.Clone(notes), func(n Note) bool { return n.ID == p.Note.ID })
		x := BuildNoteIndex(append(projected, p.Note), wss, nil)
		ps[i].CanStart = x.Ready(p.Note.ID) && dependenciesExist(x, p.Note)
	}
	return nil
}

func dependenciesExist(x *NoteIndex, n Note) bool {
	for _, b := range n.BlockedBy {
		if _, ok := x.Notes[b]; !ok || b == n.ID {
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
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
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
	if w.Repo == "" || !x.Ready(task.ID) || !dependenciesExist(x, task) {
		return ErrInvalidWorkstream{"TASK is not ready to start; check its dependencies and repository"}
	}
	w.Title, w.Brief = firstLine(task.Text), taskBrief(task.Text)
	return nil
}
