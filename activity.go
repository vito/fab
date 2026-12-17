package fab

import "net/http"

const activityLimit = 20

type activityEntry struct {
	Key      string `json:"key"`
	At       string `json:"at"`
	ID       string `json:"id"` // workstream path, conversation id or exact Needs-you id
	Title    string `json:"title"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	State    string `json:"state,omitempty"`
	Question string `json:"question,omitempty"` // builder, factory or gate-cap
}

// One snapshot, using current titles and paths but immutable arrival keys.
// questions.n is the row that emitted question.asked. For a blocking note,
// go back to the first revision in its current run of open, blocking revisions:
// edits don't move the arrival, but asking again after an answer does.
// Retrying a failed turn in place can produce a new completion on the same turn.
func (s *server) activity(w http.ResponseWriter, r *http.Request) {
	rows, err := s.st.db.QueryContext(r.Context(), `WITH stages AS (
		SELECT 'step:' || f.seq AS key, f.at, f.ws AS id, w.title,
			json_extract(f.data,'$.from') AS src, json_extract(f.data,'$.to') AS dst, '' AS state, '' AS question, f.seq AS n
		FROM feed f JOIN workstreams w ON w.id=f.ws
		WHERE f.type='transition' AND src <> dst
		ORDER BY f.at DESC, f.seq DESC LIMIT ?1
	), turns AS (
		SELECT t.id || ':' || t.turn || ':' || t.completed_at, t.completed_at, t.id,
			(SELECT title FROM conversation_turns WHERE id=t.id ORDER BY turn DESC LIMIT 1),
			'', '', t.state, '', t.turn
		FROM conversation_turns t
		WHERE t.completed_at IS NOT NULL AND (t.id GLOB ?2) = ?3
		ORDER BY t.completed_at DESC, t.id, t.turn DESC LIMIT ?1
	), factory AS (
		SELECT 'question:' || q.n, q.asked_at, q.ws || ':' || q.key, w.title,
			'', '', '', CASE q.kind WHEN 'gate-cap' THEN 'gate-cap' ELSE 'factory' END, q.n
		FROM questions q JOIN workstreams w ON w.id=q.ws
		WHERE q.answer IS NULL AND q.closed_at IS NULL
		ORDER BY q.asked_at DESC, q.n DESC LIMIT ?1
	), builder AS (
		SELECT 'note:' || r.seq, r.at, n.id,
			coalesce((SELECT title FROM workstreams WHERE n.id GLOB id || '/*' ORDER BY length(id) DESC LIMIT 1), n.id),
			'', '', '', 'builder', r.seq
		FROM notes n JOIN note_revisions r ON r.id=n.id AND r.rev=1+coalesce((
			SELECT prev.rev FROM note_revisions prev WHERE prev.id=n.id AND prev.rev<n.rev
			AND (json_extract(prev.record,'$.blocking') IS NOT 1
				OR json_extract(prev.record,'$.kind') <> 'QUESTION'
				OR json_extract(prev.record,'$.status') NOT IN ('OPEN','BLOCKED'))
			ORDER BY prev.rev DESC LIMIT 1
		),0)
		WHERE n.kind='QUESTION' AND n.status IN ('OPEN','BLOCKED') AND n.blocking=1
		ORDER BY r.at DESC, r.seq DESC LIMIT ?1
	)
	SELECT key,at,id,title,src,dst,state,question FROM (
		SELECT * FROM stages UNION ALL SELECT * FROM turns
		UNION ALL SELECT * FROM factory UNION ALL SELECT * FROM builder
	) ORDER BY at DESC, n DESC, key LIMIT ?1`, activityLimit, demoPrefix+"*", s.r.demoChief())
	if err != nil {
		storeError(w, err)
		return
	}
	defer rows.Close()
	entries := []activityEntry{}
	for rows.Next() {
		var e activityEntry
		if err := rows.Scan(&e.Key, &e.At, &e.ID, &e.Title, &e.From, &e.To, &e.State, &e.Question); err != nil {
			storeError(w, err)
			return
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, entries)
}
