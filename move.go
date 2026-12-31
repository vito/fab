package fab

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var errMoveConflict = errors.New("cannot move scope")

// MoveScope changes the path of a whole subtree, not its history. The
// immediate transaction covers discovery and validation too: a concurrent
// steer either leaves a pending event (refusing the move) or finds no such
// workstream. Serialize with deletion, which also acts outside the DB.
func (r *Runner) MoveScope(ctx context.Context, from, to string) error {
	if !r.deleteMu.TryLock() {
		return fmt.Errorf("%w: another move, deletion, preflight or answer is in progress; try again", errMoveConflict)
	}
	defer r.deleteMu.Unlock()
	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	wss, err := r.planMove(ctx, tx, from, to)
	if err != nil {
		return err
	}
	if err := applyMove(ctx, tx, from, to, wss); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, ws := range wss {
		r.forgetWorkstream(ws)
	}
	r.publish()
	return nil
}

func (r *Runner) planMove(ctx context.Context, tx *sql.Tx, from, to string) ([]string, error) {
	if err := ValidPath(from); err != nil {
		return nil, err
	}
	if err := ValidPath(to); err != nil {
		return nil, err
	}
	if InScope(to, from) {
		return nil, fmt.Errorf("%w: %s is at or inside %s", errMoveConflict, to, from)
	}
	// A namespace needn't have a note of its own. GLOB, not LIKE: '_'
	// is literal in paths, and no glob metacharacter is valid in one.
	var exists, taken bool
	if err := tx.QueryRowContext(ctx, `WITH paths AS (SELECT id FROM notes UNION ALL SELECT id FROM workstreams)
		SELECT EXISTS(SELECT 1 FROM paths WHERE id = ?1 OR id GLOB ?1 || '/*'),
		       EXISTS(SELECT 1 FROM paths WHERE id = ?2 OR id GLOB ?2 || '/*')`, from, to).Scan(&exists, &taken); err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("scope %s: %w", from, ErrNotFound)
	}
	if taken {
		return nil, fmt.Errorf("%w: %s already exists", errMoveConflict, to)
	}
	var detached bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM final_reports f JOIN note_revisions n ON n.seq=f.seq WHERE n.id=?)`, from).Scan(&detached); err != nil {
		return nil, err
	}
	if detached {
		return nil, fmt.Errorf("%w: move the final report with its workstream", errMoveConflict)
	}
	wss, err := r.movableWorkstreams(ctx, tx, from, to)
	if err != nil {
		return nil, err
	}
	owners, err := taskOwnership(ctx, tx)
	if err != nil {
		return nil, err
	}
	_, underTask := owners.EnclosingTask(to)
	for id, n := range owners.Notes {
		if !InScope(id, from) {
			continue
		}
		// Even a non-blocking open question may route an answer to a waiting agent.
		if n.NeedsAnswer() {
			return nil, fmt.Errorf("%w: answer open QUESTION %s before moving it", errMoveConflict, id)
		}
		// Without a TASK above the destination, one must move with the result.
		if n.Kind == "RESULT" && !underTask {
			if task, ok := owners.EnclosingTask(id); !ok || !InScope(task.ID, from) {
				return nil, fmt.Errorf("%w: RESULT %s needs a TASK ancestor at its destination", errMoveConflict, id)
			}
		}
	}
	var conflict string
	err = tx.QueryRowContext(ctx, `SELECT old FROM former_paths
		WHERE (old = ?2 OR old GLOB ?2 || '/*') AND id <> ?1 || substr(old,length(?2)+1) LIMIT 1`, from, to).Scan(&conflict)
	if err == nil {
		return nil, fmt.Errorf("%w: %s is reserved by a previous move", errMoveConflict, conflict)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err := validateMoveContext(ctx, tx, from, to); err != nil {
		return nil, err
	}
	return wss, nil
}

// validateMoveContext verifies that moving from -> to neither violates post-move
// context redundancy guardrails nor leaves any surviving note with an emptied
// context namespace.
func validateMoveContext(ctx context.Context, tx *sql.Tx, from, to string) error {
	notes, err := readNotes(ctx, tx, NoteQuery{})
	if err != nil {
		return err
	}
	remap := func(p string) string {
		if InScope(p, from) {
			return to + strings.TrimPrefix(p, from)
		}
		return p
	}
	beforeIDs := make([]string, 0, len(notes))
	afterIDs := make([]string, 0, len(notes))
	for _, n := range notes {
		beforeIDs = append(beforeIDs, n.ID)
		afterIDs = append(afterIDs, remap(n.ID))
	}
	for _, n := range notes {
		if len(n.Context) == 0 {
			continue
		}
		newID := remap(n.ID)
		newBlocked := make([]string, len(n.BlockedBy))
		changed := newID != n.ID
		for i, b := range n.BlockedBy {
			rb := remap(b)
			newBlocked[i] = rb
			if rb != b {
				changed = true
			}
		}
		newContext := make([]string, len(n.Context))
		for i, c := range n.Context {
			rc := remap(c)
			newContext[i] = rc
			if rc != c {
				changed = true
			}
		}
		if changed {
			if err := validateContextRefs(newID, newContext, newBlocked); err != nil {
				return fmt.Errorf("%w: %s", errMoveConflict, err.Error())
			}
		}
		for i, c := range n.Context {
			rc := newContext[i]
			existedBefore := slices.ContainsFunc(beforeIDs, func(id string) bool { return InScope(id, c) })
			existsAfter := slices.ContainsFunc(afterIDs, func(id string) bool { return InScope(id, rc) })
			if existedBefore && !existsAfter {
				return fmt.Errorf("%w: moving %s empties context namespace %s referenced by %s (move %s itself or update %s's context first)",
					errMoveConflict, from, c, newID, c, newID)
			}
		}
	}
	return nil
}

func applyMove(ctx context.Context, tx *sql.Tx, from, to string, wss []string) error {
	if err := moveNotes(ctx, tx, from, to); err != nil {
		return err
	}
	for _, ws := range wss {
		if err := moveWorkstream(ctx, tx, ws, to+strings.TrimPrefix(ws, from)); err != nil {
			return err
		}
	}
	if err := addFeed(ctx, tx, "", "scope.moved", map[string]string{"from": from, "to": to}); err != nil {
		return err
	}
	return nil
}

func (r *Runner) movableWorkstreams(ctx context.Context, tx *sql.Tx, from, to string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, phase = 'done'
		AND EXISTS (SELECT 1 FROM notes WHERE id = w.id AND kind = 'TASK' AND status = 'DONE')
		AND NOT EXISTS (SELECT 1 FROM ws_sessions WHERE ws = w.id AND ended_at IS NULL)
		AND NOT EXISTS (SELECT 1 FROM agents WHERE ws = w.id AND (waiting OR state NOT IN ('RELEASED','LOST','STOPPED')))
		AND NOT EXISTS (SELECT 1 FROM questions WHERE ws = w.id AND answer IS NULL AND closed_at IS NULL)
		AND NOT EXISTS (SELECT 1 FROM prompts WHERE ws = w.id AND resolved_at IS NULL)
		AND NOT EXISTS (SELECT 1 FROM events e WHERE ws = w.id AND NOT EXISTS (SELECT 1 FROM steps WHERE event_seq = e.seq))
		FROM workstreams w WHERE id = ?1 OR id GLOB ?1 || '/*' OR ?1 GLOB id || '/*' OR ?2 GLOB id || '/*'`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var ws string
		var done bool
		if err := rows.Scan(&ws, &done); err != nil {
			return nil, err
		}
		r.mu.Lock()
		busy := r.stepping[ws]
		r.mu.Unlock()
		hs, ok := r.Sessions.(heldSessions)
		if !done || busy || ok && hs.Held(ws) {
			return nil, fmt.Errorf("%w: workstream %s must be done with no pending work or live session", errMoveConflict, ws)
		}
		if InScope(ws, from) {
			dest := to + strings.TrimPrefix(ws, from)
			if dest == "control" || ok && hs.Held(dest) {
				return nil, fmt.Errorf("%w: session name %s is in use", errMoveConflict, dest)
			}
			if err := ValidWorkstreamPath(dest); err != nil {
				return nil, fmt.Errorf("%w: %v", errMoveConflict, err)
			}
			ids = append(ids, ws)
		}
	}
	return ids, rows.Err()
}

func moveWorkstream(ctx context.Context, tx *sql.Tx, from, to string) error {
	// Only the current state's identity changes. Step results, PR branches,
	// event bodies, transcripts and evidence remain as originally recorded.
	for _, q := range []string{
		`UPDATE workstreams SET id = ?2, state = json_set(state, '$.workstream.id', ?2) WHERE id = ?1`,
		`UPDATE ws_sessions SET original = coalesce(nullif(original,''),ws), ws = ?2 WHERE ws = ?1`,
		`UPDATE feed SET data = json_set(data, '$.ws', ?2) WHERE ws = ?1 AND type IN ('event','report.added')`,
		`UPDATE feed SET data = json_set(data, '$.url', '/r/' || ?2 || substr(json_extract(data, '$.url'), length(?1)+4)) WHERE ws = ?1 AND type = 'report.added'`,
		`UPDATE feed SET data = json_set(data, '$.id', ?2 || ':' || json_extract(data, '$.key')) WHERE ws = ?1 AND type GLOB 'question.*'`,
	} {
		if _, err := tx.ExecContext(ctx, q, from, to); err != nil {
			return err
		}
	}
	for _, table := range []string{"events", "steps", "agents", "questions", "reports", "feed", "prompts", "prompt_grants", "reviews", "finding_links", "delivery_grants", "draft_diffs", "submissions", "final_reports", "notifications"} {
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET ws = ? WHERE ws = ?`, to, from); err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
	}
	return nil
}

// moveNotes rewrites only structured paths, including in revisions and
// entries belonging to notes outside the subtree. Former ids remain bound
// to the same record for historical mentions and files.
func moveNotes(ctx context.Context, tx *sql.Tx, from, to string) error {
	for _, q := range []string{
		`INSERT INTO former_paths (old, id, files)
		 SELECT id, id, EXISTS(SELECT 1 FROM workstreams WHERE workstreams.id = paths.id)
		    AND NOT EXISTS(SELECT 1 FROM former_paths f WHERE f.id = paths.id AND f.files)
		 FROM (SELECT id FROM notes UNION SELECT id FROM workstreams) paths
		 WHERE id = ?1 OR id GLOB ?1 || '/*'`,
		`UPDATE former_paths SET id = ?2 || substr(id,length(?1)+1) WHERE id = ?1 OR id GLOB ?1 || '/*'`,
		`DELETE FROM former_paths WHERE old = id`,
		`UPDATE finding_links SET task = ?2 || substr(task,length(?1)+1) WHERE task = ?1 OR task GLOB ?1 || '/*'`,
		`UPDATE notes SET id = ?2 || substr(id,length(?1)+1) WHERE id = ?1 OR id GLOB ?1 || '/*'`,
		`UPDATE note_revisions SET id = ?2 || substr(id,length(?1)+1), record = json_set(record,'$.id',?2 || substr(id,length(?1)+1))
		 WHERE id = ?1 OR id GLOB ?1 || '/*'`,
	} {
		if _, err := tx.ExecContext(ctx, q, from, to); err != nil {
			return err
		}
	}
	for field, types := range map[string]string{
		"id":   "'note.recorded','note.answered','note.ready','workstream.created'",
		"note": "'note.relay-failed'",
		"by":   "'note.ready'",
	} {
		path := `json_extract(data,'$.` + field + `')`
		if _, err := tx.ExecContext(ctx, `UPDATE feed SET data = json_set(data,'$.`+field+`',?2 || substr(`+path+`,length(?1)+1))
			WHERE type IN (`+types+`) AND (`+path+` = ?1 OR `+path+` GLOB ?1 || '/*')`, from, to); err != nil {
			return err
		}
	}
	for _, ref := range []struct{ column, field, prefix string }{{"blocked_by", "blockedBy", ""}, {"context", "context", ""}, {"labels", "labels", "ws:"}} {
		for _, target := range []struct{ table, column string }{{"notes", ref.column}, {"note_revisions", "record"}, {"feed", "data"}} {
			array := target.column
			if target.table != "notes" {
				array = `json_extract(` + array + `,'$.` + ref.field + `')`
			}
			const matches = `value = ?1 OR value GLOB ?1 || '/*'`
			updated := `(SELECT json_group_array(CASE WHEN ` + matches + ` THEN ?2 || substr(value,length(?1)+1) ELSE value END) FROM json_each(` + array + `))`
			if target.table != "notes" {
				updated = `json_set(` + target.column + `,'$.` + ref.field + `',json(` + updated + `))`
			}
			q := `UPDATE ` + target.table + ` SET ` + target.column + ` = ` + updated + ` WHERE `
			if target.table == "feed" {
				q += `type IN ('note.recorded','note.answered','workstream.created') AND `
			}
			if _, err := tx.ExecContext(ctx, q+`EXISTS (SELECT 1 FROM json_each(`+array+`) WHERE `+matches+`)`, ref.prefix+from, ref.prefix+to); err != nil {
				return err
			}
		}
	}
	return nil
}
