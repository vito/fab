package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"
)

const (
	finishEvent  = "finish-without-review"
	finishChoice = "Finish without review"
	finishReason = "Owner chose Finish without review. Delivery skipped; PRs left unchanged."
)

var errConfirmFinish = errors.New("confirm Finish without review on the current Gate question")

// Unlike a free-text answer, this owner action always names the exact
// question instance. It is not an option a retry or an agent can select.
func (s *server) finishReview(w http.ResponseWriter, req *http.Request) {
	if req.Header.Get("X-Fab-Persistent") != "" || req.Header.Get("X-Fab-Client") == "chief" {
		httpError(w, http.StatusForbidden, errors.New("only the owner can finish without review"))
		return
	}
	var in struct{ Expected int64 }
	if !readBody(w, req, &in) {
		return
	}
	ws, key, ok := parseQuestionID(req.PathValue("id"))
	if !ok || in.Expected <= 0 {
		httpError(w, http.StatusBadRequest, errConfirmFinish)
		return
	}
	if err := s.r.finishReview(req.Context(), ws, key, in.Expected); err != nil {
		httpError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"done": true})
}

// As with Abandon, run the decision synchronously under exclusive use.
// Nothing is queued for replay: answer, event, step, report and TASK commit
// together, or the parked question remains open.
func (r *Runner) finishReview(ctx context.Context, ws, key string, expected int64) error {
	r.deleteMu.RLock()
	defer r.deleteMu.RUnlock()
	use := r.sessionLock(ws)
	if !use.TryLock() {
		return errors.New("workstream busy; try again when idle")
	}
	defer use.Unlock()
	w, raw, err := r.Store.Workstream(ctx, ws)
	if err != nil {
		return err
	}
	if w.Phase != "gate" || w.ModelUncertain {
		return errQuestionChanged
	}
	qs, err := r.Store.Questions(ctx, ws, true)
	if err != nil {
		return err
	}
	if len(qs) != 1 || qs[0].Key != key || qs[0].Instance != expected {
		return errQuestionChanged
	}
	if hs, ok := r.Sessions.(heldSessioner); ok {
		if c, info, held := hs.HeldSession(ws); held {
			if _, err := r.idleTarget(ctx, ws, c, info, State(raw).Agents()); err != nil {
				return err
			}
		}
	}
	// A parked holder may know only Rerun. Ask the installed factory in
	// isolation, without replacing the holder or running its old rules.
	ctx = WithHousekeeping(ctx)
	session := ws
	if r.Sessions != nil {
		session = "0-finish/" + ws
		defer r.Sessions.Release(session)
	}
	m, err := r.Factory.Machine(ctx, session)
	if err != nil {
		return err
	}
	body := map[string]any{"kind": finishEvent, "question": key, "answer": finishChoice}
	event, _ := json.Marshal(body)
	result, err := r.Factory.Step(ctx, session, State(raw), event)
	if err != nil {
		return err
	}
	var res StepResult
	if err := json.Unmarshal(result, &res); err != nil {
		return err
	}
	if err := Validate(State(raw), res, m); err != nil {
		return err
	}
	if res.State.Phase() != "done" || len(res.Transitions) != 1 || res.Again || len(res.Waits)+len(res.Sends)+len(res.Agents)+len(res.Questions)+len(res.State.QuestionIDs()) != 0 || len(res.Reports) != 1 {
		return errors.New("factory did not finish this Gate question; check the installed factory and refresh")
	}
	tx, err := r.Store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM events e WHERE ws=?1 AND NOT EXISTS (SELECT 1 FROM steps s WHERE s.event_seq=e.seq)
		UNION ALL SELECT 1 FROM agents WHERE ws=?1 AND waiting
		UNION ALL SELECT 1 FROM prompts WHERE ws=?1 AND resolved_at IS NULL
		UNION ALL SELECT 1 FROM workstreams WHERE id=?1 AND state<>?2
		UNION ALL SELECT 1 FROM submissions WHERE ws=?1 AND slot LIKE 'receipt:%' AND seq>COALESCE(json_extract(?2,'$.receiptSeq'),0)
	)`, ws, string(raw)).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return errors.New("workstream changed or still busy; refresh before finishing")
	}
	_, ev, err := answerQuestion(ctx, tx, ws, key, finishChoice, &expected, body)
	if err != nil {
		return err
	}
	if err := r.Store.applyStep(ctx, tx, ev, result, res, nil); err != nil {
		return err
	}
	r.Kick(ws) // ordinary idle session release
	return nil
}

// One projection for the decision card and the private completion record.
// An incomplete attempt never replaces the last verdict.
type finishRecord struct {
	reviewHistory
	Workstream struct {
		Title      string
		ReviewOnly bool
	}
	Round       struct{ Gate int }
	LastBuild   struct{ Reply string }
	PRs         []trackedPull
	Publication string
}

func (f finishRecord) Summary() string {
	var b strings.Builder
	g := f.LastGate
	if g == nil || g.Round != f.Round.Gate {
		fmt.Fprintf(&b, "Round %d incomplete · no verdict. ", f.Round.Gate)
	}
	if g != nil {
		fmt.Fprintf(&b, "Round %d: %s. ", g.Round, g.Verdict)
		if g.Verdict == "BLOCK" {
			b.WriteString("Blockers remain unresolved. ")
			// A cap question already lists its blockers, but a later
			// incomplete question only mentions the new observations.
			if g.Round != f.Round.Gate && g.Review != nil {
				for _, p := range g.Review.Findings {
					if p.Section == "IMPORTANT" {
						fmt.Fprintf(&b, "See #%d at %s:%d. ", p.Number, p.Path, p.Line)
					}
				}
			}
		} else if g.Round != f.Round.Gate {
			b.WriteString("That verdict does not cover this attempt. ")
		}
	}
	for _, a := range f.Incomplete {
		if a.Round == f.Round.Gate && a.Review != nil {
			fmt.Fprintf(&b, "Observations: %d. ", len(a.Review.Findings))
		}
	}
	return strings.TrimSpace(b.String())
}

// Render the saved handoff rather than launching a reporter or requiring
// another submission. Keep the report's evidence pinned to the saved results.
func finishReport(ctx context.Context, tx *sql.Tx, ev Event, state State) (reportSubmission, error) {
	var f finishRecord
	var doc reportSubmission
	if err := json.Unmarshal(state, &f); err != nil {
		return doc, err
	}
	if f.Publication != finishChoice || f.Workstream.ReviewOnly {
		return doc, errConfirmFinish
	}
	doc.Description = finishReason + " " + f.Summary()
	doc.Evidence = workstreamEvidence(ev.WS, state)
	rows, err := tx.QueryContext(ctx, `SELECT r.seq,n.rev,n.id,n.text,n.updated_at < (`+resultsSinceSQL+`)
		FROM notes n JOIN note_revisions r ON r.id=n.id AND r.rev=n.rev
		WHERE n.kind='RESULT' AND n.status!='DROPPED' AND n.id GLOB ?1||'/*'
		AND NOT EXISTS (SELECT 1 FROM final_reports WHERE seq=r.seq)
		AND NOT EXISTS (SELECT 1 FROM notes child WHERE child.kind='TASK' AND child.id GLOB ?1||'/*' AND n.id GLOB child.id||'/*')
		ORDER BY r.seq`, ev.WS)
	if err != nil {
		return doc, err
	}
	defer rows.Close()
	type result struct {
		Note
		Stale bool
	}
	var results []result
	for rows.Next() {
		var seq int64
		var n result
		if err := rows.Scan(&seq, &n.Rev, &n.ID, &n.Text, &n.Stale); err != nil {
			return doc, err
		}
		n.Citation = citation(seq, n.Rev)
		doc.Evidence = append(doc.Evidence, n.Citation)
		results = append(results, n)
	}
	if err := rows.Err(); err != nil {
		return doc, err
	}
	var html strings.Builder
	err = finishTemplate.Execute(&html, struct {
		finishRecord
		Reason  string
		Results []result
	}{f, doc.Description, results})
	doc.HTML = html.String()
	return doc, err
}

var finishTemplate = template.Must(template.New("completion").Parse(`<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Workstream.Title}} · Finished without review</title>
<style>:root{color-scheme:light dark}body{font:1rem/1.55 system-ui;max-width:48rem;margin:auto;padding:1.4rem;overflow-wrap:anywhere}aside{border-left:.3rem solid #c78132;padding:.8rem}pre{white-space:pre-wrap;font:inherit}details{padding:.6rem 0;border-top:1px solid #8886}summary{cursor:pointer}code{font-size:.9em}</style>
<h1>{{.Workstream.Title}}</h1><aside><strong>{{.Reason}}</strong><br>This accepts the assignment, not the code. No approval or merge is implied.</aside>
{{with .LastBuild.Reply}}<h2>Builder handoff</h2><pre>{{.}}</pre>{{end}}
{{with .Results}}<h2>Saved results</h2>{{range .}}<details><summary>{{.ID}} · {{.Citation}}{{if .Stale}} · Stale — from an earlier round or before the latest steer{{end}}</summary><pre>{{.Text}}</pre></details>{{end}}{{end}}
<h2>Recorded PRs</h2>{{range .PRs}}<p>{{.Repo}}#{{.Number}} · {{.State}}{{if .Draft}} · draft{{end}} · {{.Ownership}}<br>{{.Branch}} → {{.Base}}<br><code>{{.Head}}</code></p>{{end}}
<h2>Review history</h2>
{{range .Gates}}<h3>Round {{.Round}} · {{.Verdict}}</h3>{{template "attempt" .}}{{end}}
{{range .Incomplete}}<h3>Round {{.Round}} · No verdict</h3>{{template "attempt" .}}{{end}}
{{define "attempt"}}<code>{{.Head}}</code>{{with .Review}}{{range .Findings}}<p><strong>{{.Section}} #{{.Number}}</strong> · {{.Path}}:{{.Line}} — {{.Claim}}</p>{{end}}{{end}}{{end}}
</html>`))
