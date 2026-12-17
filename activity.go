package fab

import "net/http"

const activityLimit = 20

type activityEntry struct {
	Key   string `json:"key"`
	At    string `json:"at"`
	ID    string `json:"id"`
	Title string `json:"title"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
	State string `json:"state,omitempty"`
}

// One snapshot across both histories. Limit each indexed scan before merging;
// read current titles and paths, but identify changes by immutable feed seq
// or turn completion so a move or rename isn't a new notification. Retrying
// a failed turn in place can produce a new completion on the same turn.
func (s *server) activity(w http.ResponseWriter, r *http.Request) {
	rows, err := s.st.db.QueryContext(r.Context(), `WITH stages AS (
		SELECT 'step:' || f.seq AS key, f.at, f.ws AS id, w.title,
			json_extract(f.data,'$.from') AS src, json_extract(f.data,'$.to') AS dst, '' AS state, f.seq AS n
		FROM feed f JOIN workstreams w ON w.id=f.ws
		WHERE f.type='transition' AND src <> dst
		ORDER BY f.at DESC, f.seq DESC LIMIT ?1
	), turns AS (
		SELECT t.id || ':' || t.turn || ':' || t.completed_at, t.completed_at, t.id,
			(SELECT title FROM conversation_turns WHERE id=t.id ORDER BY turn DESC LIMIT 1),
			'', '', t.state, t.turn
		FROM conversation_turns t
		WHERE t.completed_at IS NOT NULL AND (t.id GLOB ?2) = ?3
		ORDER BY t.completed_at DESC, t.id, t.turn DESC LIMIT ?1
	)
	SELECT key,at,id,title,src,dst,state FROM (
		SELECT * FROM stages UNION ALL SELECT * FROM turns
	) ORDER BY at DESC, n DESC, key LIMIT ?1`, activityLimit, demoPrefix+"*", s.r.demoChief())
	if err != nil {
		storeError(w, err)
		return
	}
	defer rows.Close()
	entries := []activityEntry{}
	for rows.Next() {
		var e activityEntry
		if err := rows.Scan(&e.Key, &e.At, &e.ID, &e.Title, &e.From, &e.To, &e.State); err != nil {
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
