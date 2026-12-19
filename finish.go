package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// Check the same facts at submission, observation and publication. A race
// at publication rolls back ApplyStep; the next snapshot gives the factory
// the new blocker or terminal state. HTML never leaves the journal on a step.
func checkFinish(ctx context.Context, tx *sql.Tx, ws string, cur deliveryState, f *finishSnapshot) error {
	var planned bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM submissions WHERE ws=? AND slot='plan')`, ws).Scan(&planned); err != nil {
		return err
	}
	if !planned {
		rows, err := tx.QueryContext(ctx, `SELECT payload FROM submissions WHERE ws=? AND slot LIKE 'op:%' ORDER BY seq`, ws)
		if err != nil {
			return err
		}
		defer rows.Close()
		opens := map[string]bool{}
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var op deliveryOp
			if err := json.Unmarshal(raw, &op); err != nil {
				return err
			}
			switch op.Op {
			case "open":
				opens[op.Branch] = true
			case "withdraw":
				delete(opens, op.Branch)
			case "update", "close":
				planned = true
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(opens) > 0 {
			planned = true
		}
	}
	for _, pr := range cur.PRs {
		planned = planned || pr.Number != nil
	}
	if planned || cur.Plan.ByBuilder || cur.Round.Gate != 0 ||
		cur.Round.RepairGate != 0 || cur.LastGate != nil || len(cur.Questions) != 0 {
		f.Problem = "cannot replace a PR plan, review or pending question with results"
		return nil
	}
	// An earlier tick may be in front of the settle event. The latest
	// agent row alone is insufficient: LOST can follow a confirmed Stop.
	var builder string
	for _, a := range cur.Agents {
		if a.Role == "builder" {
			builder = a.Handle
		}
	}
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN type='agent.stopped' THEN 'STOPPED' ELSE json_extract(data,'$.state') END,
		coalesce(json_extract(data,'$.error'),'') AS diagnostic FROM feed WHERE ws=? AND type IN ('agent.state','agent.stopped') AND json_extract(data,'$.handle')=?
		AND json_extract(data,'$.attempt')=? AND (type='agent.stopped' OR json_extract(data,'$.state') IN ('STOPPED','FAILED'))
		ORDER BY type='agent.stopped' DESC, diagnostic<>'' DESC, seq DESC LIMIT 1`, ws, builder, cur.attempt()).Scan(&f.Terminal, &f.Diagnostic)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	x, err := blockingIndex(ctx, tx, nil)
	if err != nil {
		return err
	}
	if task := x.Notes[ws]; task.Kind != "TASK" || !task.open() || x.Blocked(ws) {
		f.Problem = "finish needs an open, unblocked TASK: " + strings.Join(x.Blockers(ws), ", ")
		return nil
	}
	result := false
	for _, item := range f.Evidence {
		seq, link := parseCitation(item)
		if seq == 0 {
			continue
		}
		var id, kind string
		err := tx.QueryRowContext(ctx, `SELECT id,json_extract(record,'$.kind') FROM note_revisions
			WHERE seq=? AND rev=? AND coalesce(json_array_length(record,'$.images'),0)>=?`, seq, link.Rev, link.Image).Scan(&id, &kind)
		if errors.Is(err, sql.ErrNoRows) {
			f.Problem = "missing note revision or image: " + item
			return nil
		}
		if err != nil {
			return err
		}
		if owner, ok := x.EnclosingTask(id); ok && owner.ID == ws && kind == "RESULT" && link.Image == 0 {
			result = true
		}
	}
	if !result {
		f.Problem = "cite a saved RESULT revision under this TASK"
	}
	return nil
}
