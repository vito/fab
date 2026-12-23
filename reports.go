package fab

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const finalName = "report.html"

// Both workstream detail and private reports flag results predating the
// latest steer (even during Build) or return to Build, beyond the feed window.
const resultsSinceSQL = `SELECT coalesce((SELECT at FROM feed WHERE ws = ? AND (
	(type = 'step' AND json_extract(data, '$.kind') = 'steer') OR
	(type = 'transition' AND json_extract(data, '$.to') = 'build' AND json_extract(data, '$.from') != 'intake')
) ORDER BY seq DESC LIMIT 1), '')`

type reportSubmission struct {
	HTML, Description string
	Evidence          []string
}

// A settlement selects a journal entry, not a second editable document.
// Check it against the pre-step grant and attempt under the step's lock.
func selectedReport(ctx context.Context, tx *sql.Tx, ev Event, before, after deliveryState, state State, spec ReportSpec) (reportSubmission, error) {
	var doc reportSubmission
	stale := errors.New("stale or mismatched final report publication")
	if spec.Name != finalName || after.Report == nil || after.Report.Status != "done" || after.Report.Round != after.Round.Gate || before.attempt() != after.attempt() || (after.Workstream.Phase != "deliver" && after.Workstream.Phase != "done") {
		return doc, stale
	}
	if ev.Kind == finishEvent && spec.Submission == finishEvent && spec.HTML == "" && before.Workstream.Phase == "gate" && after.Workstream.Phase == "done" {
		return finishReport(ctx, tx, ev, state)
	}
	var event struct{ Handle string }
	settled := ev.Kind == "agent-settled" && json.Unmarshal(ev.Body, &event) == nil && before.allows(event.Handle, "report", nil) && before.Workstream.Phase == after.Workstream.Phase
	if spec.Submission == "demo" {
		// DemoFactory may also simulate an immediate report on delivery or review-only gate completion.
		instant := (ev.Kind == "tick" && before.Workstream.Phase == "deliver" && (before.Report == nil || before.Report.Round < before.Round.Gate)) ||
			(ev.Kind == "agent-settled" && before.Workstream.Phase == "gate" && after.Workstream.Phase == "done" && (before.Report == nil || before.Report.Round < after.Round.Gate))
		if (!settled && !instant) || len(before.Agents) == 0 || !strings.HasPrefix(before.Agents[0].Handle, "DEMO-") {
			return doc, stale
		}
		var demo demoState
		if err := json.Unmarshal(state, &demo); err != nil {
			return doc, err
		}
		return reportSubmission{demoReport(demo), "Simulated delivery: " + demo.Workstream.Title, workstreamEvidence(ev.WS, state)}, nil
	}
	slot := "report"
	if before.Workstream.Phase == "build" && after.Workstream.Phase == "done" {
		slot = "finish"
		if ev.Kind != "tick" && (ev.Kind != "agent-settled" || !before.allows(event.Handle, "builder", nil)) {
			return doc, stale
		}
	} else if !settled {
		return doc, stale
	}
	var nonce, handle, attempt string
	var payload []byte
	err := tx.QueryRowContext(ctx, `SELECT nonce,handle,attempt,payload FROM submissions WHERE ws=? AND slot=? ORDER BY seq DESC LIMIT 1`, ev.WS, slot).Scan(&nonce, &handle, &attempt, &payload)
	if err != nil {
		return doc, err
	}
	if attempt != before.attempt() || (slot == "report" && handle != event.Handle) || (slot == "finish" && !before.allows(handle, "builder", nil)) {
		return doc, stale
	}
	if len(payload) > 0 && payload[0] == '"' {
		// Already-held sessions submitted just HTML, and older factories
		// echo those bytes rather than the submission id.
		if err := json.Unmarshal(payload, &doc.HTML); err != nil {
			return doc, err
		}
		doc.Description = fmt.Sprintf("Final report for %s, gate round %d", ev.WS, after.Round.Gate)
		doc.Evidence = workstreamEvidence(ev.WS, state)
		if spec.Submission == "" && spec.HTML == doc.HTML {
			return doc, nil
		}
	} else if err := json.Unmarshal(payload, &doc); err != nil {
		return doc, err
	}
	if spec.Submission != nonce || spec.HTML != "" {
		return doc, stale
	}
	if slot == "finish" {
		f := &finishSnapshot{Evidence: doc.Evidence}
		if err := checkFinish(ctx, tx, ev.WS, before, f); err != nil {
			return doc, err
		}
		if f.Terminal != "" || f.Problem != "" || !slices.Equal(doc.Evidence, after.ResultEvidence) {
			return doc, stale
		}
	}
	return doc, nil
}

// Allocate a direct child once. A user's existing note (even a RESULT
// called final-report with an HTML attachment) is never claimed.
func reportPath(ctx context.Context, tx *sql.Tx, ws string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT n.id FROM final_reports f JOIN note_revisions n ON n.seq=f.seq WHERE f.ws=?`, ws).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	for i := 1; ; i++ {
		id = ws + "/final-report"
		if i > 1 {
			id += fmt.Sprintf("-%d", i)
		}
		var taken bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM notes WHERE id=?1 UNION ALL SELECT 1 FROM former_paths WHERE old=?1)`, id).Scan(&taken)
		if err != nil || !taken {
			return id, err
		}
	}
}

func (s *Store) publishReport(ctx context.Context, tx *sql.Tx, ev Event, prev string, res StepResult) error {
	var before, after deliveryState
	if err := json.Unmarshal([]byte(prev), &before); err != nil {
		return err
	}
	if err := json.Unmarshal(res.State, &after); err != nil {
		return err
	}
	if len(res.Reports) != 1 {
		return errors.New("expected one final report")
	}
	doc, err := selectedReport(ctx, tx, ev, before, after, res.State, res.Reports[0])
	if err != nil {
		return err
	}
	id, err := reportPath(ctx, tx, ev.WS)
	if err != nil {
		return err
	}
	files := []FileRef{{Name: finalName, Size: int64(len(doc.HTML)), Type: "text/html; charset=utf-8", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(doc.HTML)))}}
	n, err := putNote(ctx, tx, Note{ID: id, Kind: "RESULT", Status: "OPEN", By: "AGENT", Text: doc.Description, Evidence: doc.Evidence, Files: files}, "note.recorded")
	if err != nil {
		return err
	}
	if err := s.blobs.publish(ctx, &fileBatch{data: strings.NewReader(doc.HTML), refs: files}); err != nil {
		return err
	}
	var seq int64
	err = tx.QueryRowContext(ctx, `INSERT INTO final_reports(ws,seq,build,gate) VALUES(?,(SELECT seq FROM note_revisions WHERE id=? AND rev=?),?,?)
		ON CONFLICT(ws) DO UPDATE SET seq=excluded.seq,build=excluded.build,gate=excluded.gate RETURNING seq`, ev.WS, id, n.Rev, after.Round.Build, after.Round.Gate).Scan(&seq)
	if err != nil {
		return err
	}
	return addFeed(ctx, tx, ev.WS, "report.added", Report{
		WS: ev.WS, Name: finalName, At: n.UpdatedAt, Final: true,
		URL: reportURL(ev.WS, finalName) + "?revision=" + citation(seq, n.Rev),
	})
}

// Old states may lack report progress. A steer also clears it, so check
// for a successful steer since the disk publication even after a gate pass
// returns the workstream to delivery without a new reporter yet.
func (s *Store) legacyReportPrevious(ctx context.Context, r Report) (bool, error) {
	var state []byte
	var steered bool
	err := s.db.QueryRowContext(ctx, `SELECT state, EXISTS (
		SELECT 1 FROM events e JOIN steps s ON s.event_seq = e.seq
		WHERE e.ws = ?1 AND e.kind = 'steer' AND s.error = '' AND s.at > ?2
	) FROM workstreams WHERE id = ?1`, r.WS, r.At.Format(timeFormat)).Scan(&state, &steered)
	if err != nil {
		return false, err
	}
	var cur deliveryState
	if err := json.Unmarshal(state, &cur); err != nil {
		return false, err
	}
	return steered || (cur.Workstream.Phase != "done" && cur.Workstream.Phase != "deliver") ||
		cur.Report != nil && (cur.Report.Status != "done" || cur.Report.Round != cur.Round.Gate), nil
}

// Resolve only the factory-owned revision (or its own history). Never
// promote arbitrary private files by name, media type or caller-supplied id.
func (s *Store) finalReport(ctx context.Context, ws, revision string) (*Report, error) {
	var seq int64
	var record, state []byte
	var build, gate int
	err := s.db.QueryRowContext(ctx, `SELECT n.seq,n.record,w.state,f.build,f.gate FROM final_reports f
		JOIN workstreams w ON w.id=f.ws JOIN note_revisions head ON head.seq=f.seq
		JOIN note_revisions n ON n.id=head.id AND (CASE WHEN ?2='' THEN n.seq=head.seq ELSE 'note:'||n.seq||'@'||n.rev=?2 END)
		WHERE f.ws=?1`, ws, revision).Scan(&seq, &record, &state, &build, &gate)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var n Note
	var cur deliveryState
	if err := json.Unmarshal(record, &n); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(state, &cur); err != nil {
		return nil, err
	}
	if len(n.Files) != 1 || n.Kind != "RESULT" {
		return nil, errors.New("invalid final report revision")
	}
	n.Citation = citation(seq, n.Rev)
	current := revision == "" && cur.Report != nil && cur.Report.Status == "done" && cur.Report.Round == gate && cur.Round.Gate == gate && cur.Round.Build == build && (cur.Workstream.Phase == "deliver" || cur.Workstream.Phase == "done")
	return &Report{WS: ws, Name: finalName, URL: reportURL(ws, finalName), At: n.UpdatedAt, Final: true, Previous: !current, Result: &n}, nil
}
