package fab

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var errMoveConflict = errors.New("cannot move scope")

// MoveScope changes the path of a whole subtree, not its history. The
// immediate transaction covers discovery and validation too: a concurrent
// steer either leaves a pending event (refusing the move) or finds no such
// workstream. Serialize with deletion, which also acts outside the DB.
func (r *Runner) MoveScope(ctx context.Context, from, to string) error {
	if err := ValidPath(from); err != nil {
		return err
	}
	if err := ValidPath(to); err != nil {
		return err
	}
	if InScope(to, from) {
		return fmt.Errorf("%w: %s is at or inside %s", errMoveConflict, to, from)
	}
	r.deleteMu.Lock()
	defer r.deleteMu.Unlock()
	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// A namespace needn't have a note of its own. GLOB, not LIKE: '_'
	// is literal in paths, and no glob metacharacter is valid in one.
	var exists, taken bool
	if err := tx.QueryRowContext(ctx, `WITH paths AS (SELECT id FROM notes UNION ALL SELECT id FROM workstreams)
		SELECT EXISTS(SELECT 1 FROM paths WHERE id = ?1 OR id GLOB ?1 || '/*'),
		       EXISTS(SELECT 1 FROM paths WHERE id = ?2 OR id GLOB ?2 || '/*')`, from, to).Scan(&exists, &taken); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("scope %s: %w", from, ErrNotFound)
	}
	if taken {
		return fmt.Errorf("%w: %s already exists", errMoveConflict, to)
	}
	wss, err := r.movableWorkstreams(ctx, tx, from, to)
	if err != nil {
		return err
	}
	if err := checkBlocking(ctx, tx, from, to); err != nil {
		return err
	}
	if err := moveNotes(ctx, tx, from, to); err != nil {
		return err
	}
	for _, ws := range wss {
		if err := moveWorkstream(ctx, tx, ws, to+strings.TrimPrefix(ws, from)); err != nil {
			return err
		}
	}
	// Match noteFeedWS at the destination: activity belongs with the note,
	// even if only the note moved and its former workstream is deleted later.
	if _, err := tx.ExecContext(ctx, `UPDATE feed SET ws = coalesce(
		(SELECT w.id FROM workstreams w WHERE instr(n.id || '/', w.id || '/') = 1 ORDER BY length(w.id) DESC LIMIT 1),
		(SELECT substr(value,4) FROM json_each(n.labels) WHERE value GLOB 'ws:*' LIMIT 1), '')
		FROM notes n JOIN moving_activity m ON m.dest = n.id
		WHERE feed.seq = m.entry`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE temp.moving_activity; DROP TABLE temp.moving`); err != nil {
		return err
	}
	if err := addFeed(ctx, tx, "", "scope.moved", map[string]string{"from": from, "to": to}); err != nil {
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

// An open blocking question's implicit dependency is its nearest TASK.
// Don't silently drop that edge or introduce a new one (possibly a cycle).
func checkBlocking(ctx context.Context, tx *sql.Tx, from, to string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, kind FROM notes WHERE kind = 'TASK'
		OR (kind = 'QUESTION' AND blocking AND status IN ('OPEN','BLOCKED') AND (id = ?1 OR id GLOB ?1 || '/*'))`, from)
	if err != nil {
		return err
	}
	defer rows.Close()
	x := NoteIndex{Notes: map[string]Note{}}
	var questions []string
	for rows.Next() {
		var n Note
		if err := rows.Scan(&n.ID, &n.Kind); err != nil {
			return err
		}
		if n.Kind == "TASK" {
			x.Notes[n.ID] = n
		} else {
			questions = append(questions, n.ID)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	parent, _ := x.EnclosingTask(to)
	for _, q := range questions {
		task, _ := x.EnclosingTask(q)
		if !InScope(task.ID, from) && task.ID != parent.ID {
			return fmt.Errorf("%w: this would change which task %s blocks", errMoveConflict, q)
		}
	}
	return nil
}

func (r *Runner) movableWorkstreams(ctx context.Context, tx *sql.Tx, from, to string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, phase = 'done'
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
		`UPDATE workstreams SET id = ?2, state = json_set(state, '$.workstream.id', ?2,
			'$.workstream.branchScope', coalesce((SELECT old FROM former_paths WHERE id = ?2 AND files), ?2)) WHERE id = ?1`,
		`UPDATE ws_sessions SET original = coalesce(nullif(original,''),ws), ws = ?2 WHERE ws = ?1`,
		`UPDATE feed SET data = json_set(data, '$.ws', ?2) WHERE ws = ?1 AND type IN ('event','report.added')`,
		`UPDATE feed SET data = json_set(data, '$.url', '/r/' || ?2 || '/' || json_extract(data, '$.name')) WHERE ws = ?1 AND type = 'report.added'`,
		`UPDATE feed SET data = json_set(data, '$.id', ?2 || ':' || json_extract(data, '$.key')) WHERE ws = ?1 AND type GLOB 'question.*'`,
	} {
		if _, err := tx.ExecContext(ctx, q, from, to); err != nil {
			return err
		}
	}
	for _, table := range []string{"events", "steps", "agents", "questions", "reports", "feed", "prompts", "prompt_grants", "answer_redactions"} {
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET ws = ? WHERE ws = ?`, to, from); err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
	}
	return nil
}

// moveNotes rewrites only structured paths, including in revisions and
// entries belonging to notes outside the subtree. Former ids remain bound
// to the same record for historical mentions, answer quotes and files.
func moveNotes(ctx context.Context, tx *sql.Tx, from, to string) error {
	var conflict string
	err := tx.QueryRowContext(ctx, `SELECT old FROM former_paths
		WHERE (old = ?2 OR old GLOB ?2 || '/*') AND id <> ?1 || substr(old,length(?2)+1) LIMIT 1`, from, to).Scan(&conflict)
	if err == nil {
		return fmt.Errorf("%w: %s is reserved by a previous move", errMoveConflict, conflict)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// Snapshot exact ids before rekeying. A dependency in an old revision
	// may point at a deleted note; a matching prefix alone isn't enough.
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE moving (
		src TEXT PRIMARY KEY, dest TEXT UNIQUE, stream INTEGER, born TEXT NOT NULL)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO moving
		SELECT paths.id, ?2 || substr(paths.id,length(?1)+1), w.id IS NOT NULL, coalesce(n.created_at,w.created_at)
		FROM (SELECT id FROM notes UNION SELECT id FROM workstreams) paths
		LEFT JOIN notes n USING(id) LEFT JOIN workstreams w USING(id)
		WHERE paths.id = ?1 OR paths.id GLOB ?1 || '/*'`, from, to); err != nil {
		return err
	}
	for _, q := range []string{
		// migrateScopes rekeyed revisions but not their feed entries. Reconcile
		// those ids before matching either end of this move. A was: label alone
		// isn't proof: require the original owner and the recorded revision.
		`UPDATE feed AS f SET data = json_set(f.data,'$.id',n.id)
		 FROM notes n JOIN note_revisions r ON r.id = n.id
		 WHERE f.type IN ('note.recorded','note.answered')
		 AND n.id = f.ws || '/' || json_extract(f.data,'$.id')
		 AND EXISTS (SELECT 1 FROM json_each(n.labels) WHERE value = 'was:' || json_extract(f.data,'$.id'))
		 AND r.rev = json_extract(f.data,'$.rev')
		 AND json_extract(r.record,'$.createdAt') = json_extract(f.data,'$.createdAt')
		 AND (n.id IN (SELECT src FROM moving) OR json_extract(f.data,'$.id') IN (SELECT src FROM moving UNION ALL SELECT dest FROM moving))`,
		// Capture the entries before changing any ids; matching on destination
		// afterwards could pick up unrelated activity with the same spelling.
		`CREATE TEMP TABLE moving_activity AS
		 SELECT f.seq AS entry, m.dest FROM feed f JOIN moving m
		 ON m.src = CASE f.type WHEN 'note.relay-failed' THEN json_extract(f.data,'$.note') ELSE json_extract(f.data,'$.id') END
		 WHERE f.type IN ('note.recorded','note.answered','note.ready','note.relay-failed') AND f.at >= m.born`,
		`UPDATE feed SET data = json_set(data, CASE type WHEN 'note.relay-failed' THEN '$.note' ELSE '$.id' END, dest)
		 FROM moving_activity WHERE seq = entry`,
		`UPDATE feed SET data = json_set(data,'$.by',dest) FROM moving
		 WHERE type = 'note.ready' AND json_extract(data,'$.by') = src AND at >= born`,
		`UPDATE feed SET data = json_set(data,'$.id',dest) FROM moving
		 WHERE type = 'workstream.created' AND stream AND json_extract(data,'$.id') = src`,
		`INSERT INTO former_paths (old, id, was_workstream, files)
		 SELECT src, src, stream, stream AND NOT EXISTS(SELECT 1 FROM former_paths f WHERE f.id = src AND f.files) FROM moving`,
		`UPDATE former_paths SET id = dest FROM moving WHERE id = src`,
		`DELETE FROM former_paths WHERE old = id`,
		`UPDATE notes SET id = dest FROM moving WHERE id = src`,
		`UPDATE note_revisions SET id = dest, record = json_set(record,'$.id',dest) FROM moving WHERE id = src`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	for _, ref := range []struct{ column, field, prefix string }{{"blocked_by", "blockedBy", ""}, {"labels", "labels", "ws:"}} {
		for _, target := range []struct{ table, column string }{{"notes", ref.column}, {"note_revisions", "record"}, {"feed", "data"}} {
			array := target.column
			if target.table != "notes" {
				array = `json_extract(` + array + `,'$.` + ref.field + `')`
			}
			matches := `src = substr(value,length(?1)+1) AND (?1 = '' OR (stream AND substr(value,1,3) = ?1))`
			if target.table != "notes" && ref.field == "blockedBy" {
				// An older reference can belong to a deleted predecessor of src.
				matches += ` AND born <= ` + target.table + `.at`
			}
			updated := `(SELECT json_group_array(coalesce(?1 || dest, value) ORDER BY key) FROM json_each(` + array + `) LEFT JOIN moving ON ` + matches + `)`
			if target.table != "notes" {
				updated = `json_set(` + target.column + `,'$.` + ref.field + `',json(` + updated + `))`
			}
			q := `UPDATE ` + target.table + ` SET ` + target.column + ` = ` + updated + ` WHERE `
			if target.table == "feed" {
				q += `type IN ('note.recorded','note.answered','workstream.created') AND `
			}
			if _, err := tx.ExecContext(ctx, q+`EXISTS (SELECT 1 FROM json_each(`+array+`) JOIN moving ON `+matches+`)`, ref.prefix); err != nil {
				return err
			}
		}
	}
	return nil
}
