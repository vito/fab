package fab

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Session is an indexed archive. It outlives the engine's copy: once the
// engine stops listing it, GoneAt records when fab noticed.
type Session struct {
	TraceID   string     `json:"traceID"`
	Title     string     `json:"title"`
	State     string     `json:"state"`
	StartedAt time.Time  `json:"startedAt"`
	ClosedAt  *time.Time `json:"closedAt,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	SizeBytes int64      `json:"sizeBytes"`
	FirstSeen time.Time  `json:"firstSeen"`
	LastSeen  time.Time  `json:"lastSeen"`
	GoneAt    *time.Time `json:"goneAt,omitempty"`
}

// timeFormat is fixed-width UTC, so stored times sort as text.
const timeFormat = "2006-01-02T15:04:05.000000000Z"

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
	trace_id   TEXT PRIMARY KEY,
	title      TEXT NOT NULL DEFAULT '',
	state      TEXT NOT NULL DEFAULT '',
	started_at TEXT,
	closed_at  TEXT,
	expires_at TEXT,
	size_bytes INTEGER NOT NULL DEFAULT 0,
	first_seen TEXT NOT NULL,
	last_seen  TEXT NOT NULL,
	gone_at    TEXT
);
CREATE INDEX IF NOT EXISTS sessions_started_at ON sessions (started_at);
`

// Store is the SQLite index of sessions.
type Store struct {
	db           *sql.DB
	blobs        *privateBlobs
	chiefPrompts sync.Map // private queue payloads, only while pending
}

// OpenStore opens (creating if needed) the index at path.
func OpenStore(path string) (*Store, error) {
	// Immediate transactions take the write lock up front, so concurrent
	// syncs (serve beside index --once) wait on busy_timeout instead of
	// failing to upgrade a read.
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema + ledgerSchema + dispatchSchema + deliverySchema + reviewsSchema + followUpSchema + notificationsSchema + notesSchema + promptsSchema + conversationsSchema + proposalVersionsSchema + watchesSchema + keepGoingSchema + sidebarSchema + settingsSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("init %s: %w", path, err)
	}
	// Columns added since a table was first created: add them to an
	// existing fab.db (CREATE TABLE IF NOT EXISTS leaves it as it was).
	for _, m := range migrations {
		if _, err := db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			db.Close()
			return nil, fmt.Errorf("migrate %s: %s: %w", path, m, err)
		}
	}
	// Data from before scopes: workstreams become TASK notes (scopes.go).
	if err := migrateScopes(context.Background(), db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s to scopes: %w", path, err)
	}
	if err := migrateStages(context.Background(), db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s to stages: %w", path, err)
	}
	if err := migrateModels(context.Background(), db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s to a model per stage: %w", path, err)
	}
	if err := migrateWatches(context.Background(), db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s to lasting watches: %w", path, err)
	}
	if err := migrateUpdates(context.Background(), db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s to conversation updates: %w", path, err)
	}
	blobs, err := openBlobs(filepath.Dir(path))
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, blobs: blobs}, nil
}

func (s *Store) Close() error { return errors.Join(s.db.Close(), s.blobs.bucket.Close()) }

// SyncResult summarizes one Sync.
type SyncResult struct {
	Listed     int // archives the engine listed
	New        int // listed for the first time
	Reappeared int // listed again after being gone
	Gone       int // newly missing from the engine
	Total      int // sessions in the index
	TotalGone  int // sessions in the index the engine no longer lists
}

func (r SyncResult) String() string {
	return fmt.Sprintf("synced %d archives (%d new, %d reappeared, %d gone); %d sessions indexed, %d gone from engine",
		r.Listed, r.New, r.Reappeared, r.Gone, r.Total, r.TotalGone)
}

// Sync records a complete listing of the engine's archives as of now.
// Listed sessions are upserted and un-gone; sessions it lacks are marked
// gone, never deleted. Pass only a complete listing: a partial one would
// mark the rest gone. self is the listing caller's own trace ID, which the
// engine omits while retaining it, so it is never marked gone.
func (s *Store) Sync(ctx context.Context, archives []Manifest, self string, now time.Time) (SyncResult, error) {
	res := SyncResult{Listed: len(archives)}
	seen := now.UTC().Format(timeFormat)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()

	known := map[string]bool{} // trace ID -> gone
	rows, err := tx.QueryContext(ctx, `SELECT trace_id, gone_at IS NOT NULL FROM sessions`)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var id string
		var gone bool
		if err := rows.Scan(&id, &gone); err != nil {
			rows.Close()
			return res, err
		}
		known[id] = gone
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}

	upsert, err := tx.PrepareContext(ctx, `
		INSERT INTO sessions (trace_id, title, state, started_at, closed_at, expires_at, size_bytes, first_seen, last_seen, gone_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
		ON CONFLICT (trace_id) DO UPDATE SET
			title = CASE WHEN excluded.title = '' THEN sessions.title ELSE excluded.title END,
			state = excluded.state,
			started_at = excluded.started_at,
			closed_at = excluded.closed_at,
			expires_at = excluded.expires_at,
			size_bytes = excluded.size_bytes,
			last_seen = excluded.last_seen,
			gone_at = NULL`)
	if err != nil {
		return res, err
	}
	defer upsert.Close()

	for _, a := range archives {
		gone, ok := known[a.TraceID]
		switch {
		case !ok:
			res.New++
		case gone:
			res.Reappeared++
		}
		_, err := upsert.ExecContext(ctx, a.TraceID, a.Title, a.State,
			fmtTime(&a.StartedAt), fmtTime(a.ClosedAt), fmtTime(a.ExpiresAt),
			a.SizeBytes, seen, seen)
		if err != nil {
			return res, fmt.Errorf("upsert %s: %w", a.TraceID, err)
		}
		known[a.TraceID] = false
	}

	r, err := tx.ExecContext(ctx, `UPDATE sessions SET gone_at = ?1 WHERE gone_at IS NULL AND last_seen <> ?1 AND trace_id <> ?2`, seen, self)
	if err != nil {
		return res, err
	}
	gone, err := r.RowsAffected()
	if err != nil {
		return res, err
	}
	res.Gone = int(gone)

	err = tx.QueryRowContext(ctx, `SELECT count(*), count(gone_at) FROM sessions`).Scan(&res.Total, &res.TotalGone)
	if err != nil {
		return res, err
	}
	return res, tx.Commit()
}

// Query filters List.
type Query struct {
	State string // exact state, if set
	Q     string // case-insensitive title substring, if set
}

// List returns sessions matching q, newest first.
func (s *Store) List(ctx context.Context, q Query) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT trace_id, title, state, started_at, closed_at, expires_at, size_bytes, first_seen, last_seen, gone_at
		FROM sessions
		WHERE (?1 = '' OR state = ?1)
		ORDER BY started_at DESC, trace_id DESC`, q.State)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// Match titles in Go: SQLite's lower() only folds ASCII.
	needle := strings.ToLower(q.Q)
	sessions := []Session{}
	for rows.Next() {
		var s Session
		var started, closed, expires, gone sql.NullString
		var first, last string
		if err := rows.Scan(&s.TraceID, &s.Title, &s.State, &started, &closed, &expires,
			&s.SizeBytes, &first, &last, &gone); err != nil {
			return nil, err
		}
		if !strings.Contains(strings.ToLower(s.Title), needle) {
			continue
		}
		s.StartedAt, _ = time.Parse(timeFormat, started.String)
		s.ClosedAt = parseTime(closed)
		s.ExpiresAt = parseTime(expires)
		s.FirstSeen, _ = time.Parse(timeFormat, first)
		s.LastSeen, _ = time.Parse(timeFormat, last)
		s.GoneAt = parseTime(gone)
		sessions = append(sessions, s)
	}
	return sessions, rows.Err()
}

func fmtTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().Format(timeFormat)
}

func parseTime(s sql.NullString) *time.Time {
	if !s.Valid {
		return nil
	}
	t, err := time.Parse(timeFormat, s.String)
	if err != nil {
		return nil
	}
	return &t
}
