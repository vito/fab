package fab

import (
	"database/sql"
	"net/http"
)

const activityLimit = 20

type activityEntry struct {
	Key      string `json:"key"`
	At       string `json:"at"`
	ID       string `json:"id"` // workstream path, conversation id or exact Needs-you id
	Title    string `json:"title"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	State    string `json:"state,omitempty"`
	Question string `json:"question,omitempty"` // note, builder, factory or gate-cap
}

// One snapshot, using current titles and paths but immutable arrival keys.
// questions.n is the row that emitted question.asked. For an urgent note,
// go back to the first revision in its current run with the same blocking flag:
// edits don't move the arrival, but asking again after an answer does.
// Retrying a failed turn in place can produce a new completion on the same turn.
func (s *server) activity(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, err := s.st.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		storeError(w, err)
		return
	}
	defer tx.Rollback()
	wss, err := readWorkstreams(ctx, tx)
	if err != nil {
		storeError(w, err)
		return
	}
	x, err := blockingIndex(ctx, tx, wss)
	if err != nil {
		storeError(w, err)
		return
	}
	var urgent []string
	for id := range x.urgentQuestions() {
		urgent = append(urgent, id)
	}
	rows, err := tx.QueryContext(ctx, `WITH stages AS (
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
	), blocking AS (
		SELECT r.seq, r.at, r.id, r.record
		FROM notes n JOIN note_revisions r ON r.id=n.id AND r.rev=1+coalesce((
			SELECT prev.rev FROM note_revisions prev WHERE prev.id=n.id AND prev.rev<n.rev
			AND (coalesce(json_extract(prev.record,'$.blocking'),0) <> n.blocking
				OR json_extract(prev.record,'$.kind') <> 'QUESTION'
				OR json_extract(prev.record,'$.status') NOT IN ('OPEN','BLOCKED'))
			ORDER BY prev.rev DESC LIMIT 1
		),0)
		WHERE n.id IN (SELECT value FROM json_each(?4))
	), asks AS (
		-- Match EnclosingTask, not the closest ancestor with a workstream.
		SELECT 'note:' || b.seq, b.at, b.id,
			coalesce(w.title, nullif(trim(substr(t.text,1,instr(t.text || char(10),char(10))-1)),''), t.id, b.id),
			'', '', '',
			-- Builders write with a branch label. Use the arrival revision,
			-- not the last editor, and don't infer authorship from path alone.
			CASE WHEN w.id IS NOT NULL AND (
				json_extract(b.record,'$.askSource')='branch' OR
				(json_extract(b.record,'$.askSource')='agent' AND EXISTS (
					SELECT 1 FROM agents WHERE handle=json_extract(b.record,'$.agent') AND ws=w.id AND role='builder'
				))
			) THEN 'builder' ELSE 'note' END, b.seq
		FROM blocking b LEFT JOIN notes t ON t.id=(
			SELECT id FROM notes WHERE kind='TASK' AND b.id GLOB id || '/*' ORDER BY length(id) DESC LIMIT 1
		) LEFT JOIN workstreams w ON w.id=t.id
	)
	SELECT key,at,id,title,src,dst,state,question FROM (
		SELECT * FROM stages UNION ALL SELECT * FROM turns
		UNION ALL SELECT * FROM factory UNION ALL SELECT * FROM asks
	) ORDER BY at DESC, n DESC, key`, activityLimit, demoPrefix+"*", s.r.demoChief(), jsonList(urgent))
	if err != nil {
		storeError(w, err)
		return
	}
	defer rows.Close()
	// Keep history bounded, but let Live compare the complete set of note
	// waits between polls. A new dependency needn't revise the question.
	live := r.URL.Query().Get("live") == "1"
	entries := []activityEntry{}
	for rows.Next() {
		var e activityEntry
		if err := rows.Scan(&e.Key, &e.At, &e.ID, &e.Title, &e.From, &e.To, &e.State, &e.Question); err != nil {
			storeError(w, err)
			return
		}
		if len(entries) < activityLimit || live && (e.Question == "note" || e.Question == "builder") {
			entries = append(entries, e)
		}
	}
	if err := rows.Err(); err != nil {
		storeError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, entries)
}
