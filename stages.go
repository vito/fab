package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// allStages are the stages a workstream can run, in order. Its own list is
// part of the factory's state: the factory decides what each means.
var allStages = []string{"build", "gate", "deliver"}

// checkStages validates an owner's selection and puts it in order; none
// given is all three.
func checkStages(in []string) ([]string, error) {
	if len(in) == 0 {
		return slices.Clone(allStages), nil
	}
	var out []string
	for _, stage := range allStages {
		if slices.Contains(in, stage) {
			out = append(out, stage)
		}
	}
	for _, stage := range in {
		if !slices.Contains(allStages, stage) {
			return nil, fmt.Errorf("unknown stage %q: choose from %s", stage, strings.Join(allStages, ", "))
		}
	}
	build, gate, deliver := slices.Contains(out, "build"), slices.Contains(out, "gate"), slices.Contains(out, "deliver")
	switch {
	case deliver && !(build && gate):
		return nil, errors.New("deliver needs both build and gate")
	case !build && !gate:
		return nil, errors.New("choose at least one of build or gate")
	}
	return out, nil
}

// ChangeStages queues the owner's choice in order with the steps that
// rewrite the state, so it never waits for a quiet workstream. The factory
// applies it to wherever the workstream is by then.
func (r *Runner) ChangeStages(ctx context.Context, ws string, stages []string) (Event, error) {
	ev, err := r.Store.AppendEvent(ctx, ws, map[string]any{"kind": "stages", "stages": stages})
	if err != nil {
		return ev, err
	}
	r.Kick(ws)
	return ev, nil
}

func (s *server) changeStages(w http.ResponseWriter, r *http.Request) {
	var in struct{ Stages []string }
	if !readBody(w, r, &in) {
		return
	}
	if len(in.Stages) == 0 {
		httpError(w, http.StatusBadRequest, errors.New("stages is required"))
		return
	}
	stages, err := checkStages(in.Stages)
	if err != nil {
		httpError(w, http.StatusBadRequest, err)
		return
	}
	ev, err := s.r.ChangeStages(r.Context(), r.PathValue("ws"), stages)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"event": ev})
}

// withReviewJournal gives a stage change what a running review recorded so
// far, in case the factory stops it.
func (s *Store) withReviewJournal(ctx context.Context, ws string, state State, body json.RawMessage) (json.RawMessage, error) {
	var cur struct{ GateWork *struct{ Run string } }
	if err := json.Unmarshal(state, &cur); err != nil {
		return nil, err
	}
	if cur.GateWork == nil || cur.GateWork.Run == "" {
		return body, nil
	}
	var journal []byte
	err := s.db.QueryRowContext(ctx, `SELECT journal FROM reviews WHERE ws=? AND run=?`, ws, cur.GateWork.Run).Scan(&journal)
	if errors.Is(err, sql.ErrNoRows) {
		return body, nil
	}
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	fields["journal"] = journal
	return json.Marshal(fields)
}

// migrateStages converts records from before stages, once each: a record
// with stages is already converted. reviewOnly was one selection, Gate
// alone, and also marked verdicts reached without a builder.
func migrateStages(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id, state FROM workstreams
		WHERE json_type(state,'$.workstream')='object' AND json_type(state,'$.workstream.stages') IS NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		states[id] = raw
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, raw := range states {
		next, err := stagedState(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workstreams SET state=? WHERE id=?`, next, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func stagedState(raw string) (string, error) {
	var state map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return "", err
	}
	var ws map[string]json.RawMessage
	if err := json.Unmarshal(state["workstream"], &ws); err != nil {
		return "", err
	}
	var old struct {
		Workstream struct {
			ReviewOnly bool
			Phase      string
		}
		Round           struct{ Build, Gate int }
		Failure         *struct{ Phase string }
		Questions       []struct{ Kind string }
		Publication     string
		PendingKickback bool
	}
	if err := json.Unmarshal([]byte(raw), &old); err != nil {
		return "", err
	}
	reviewOnly := old.Workstream.ReviewOnly
	stages := allStages
	if reviewOnly {
		stages = []string{"gate"}
	}
	delete(ws, "reviewOnly")
	ws["stages"], _ = json.Marshal(stages)

	at := old.Workstream.Phase
	if at == "failed" && old.Failure != nil {
		at = old.Failure.Phase
	}
	asked := slices.ContainsFunc(old.Questions, func(q struct{ Kind string }) bool { return strings.HasPrefix(q.Kind, "gate-") })
	// The build each attempt reviewed was never recorded, only whether a
	// builder ran. The latest attempt's is known from where the work is.
	reviewed := func(attempt map[string]json.RawMessage, verdict bool) int {
		var g struct {
			Round      int
			ReviewOnly bool
		}
		b, _ := json.Marshal(attempt)
		json.Unmarshal(b, &g)
		if reviewOnly || g.ReviewOnly {
			return 0 // older private verdicts can lack their own marker
		}
		if g.Round < old.Round.Gate {
			return max(1, min(g.Round, old.Round.Build))
		}
		superseded := at == "build" || verdict && (old.Publication == "No code changes" || at == "gate" && !asked && !old.PendingKickback)
		if superseded {
			return max(1, old.Round.Build-1)
		}
		return max(1, old.Round.Build)
	}
	convert := func(attempt map[string]json.RawMessage, verdict bool) {
		attempt["build"], _ = json.Marshal(reviewed(attempt, verdict))
		delete(attempt, "reviewOnly")
	}
	for _, key := range []string{"gates", "incomplete"} {
		var list []map[string]json.RawMessage
		if state[key] == nil {
			continue
		}
		if err := json.Unmarshal(state[key], &list); err != nil {
			return "", err
		}
		for _, attempt := range list {
			convert(attempt, key == "gates")
		}
		if list != nil {
			state[key], _ = json.Marshal(list)
		}
	}
	var last map[string]json.RawMessage
	if state["lastGate"] != nil {
		if err := json.Unmarshal(state["lastGate"], &last); err != nil {
			return "", err
		}
	}
	if last != nil {
		convert(last, true)
		state["lastGate"], _ = json.Marshal(last)
	}
	// A review's identity is compared as text, so cut the old field out of
	// it: a parked retry still finds the findings it carries.
	var retry map[string]json.RawMessage
	if state["retryReview"] != nil {
		if err := json.Unmarshal(state["retryReview"], &retry); err != nil {
			return "", err
		}
	}
	if retry != nil {
		var key string
		if err := json.Unmarshal(retry["key"], &key); err != nil {
			return "", err
		}
		key = strings.NewReplacer(`"private":true,`, "", `"private":false,`, "").Replace(key)
		retry["key"], _ = json.Marshal(key)
		state["retryReview"], _ = json.Marshal(retry)
	}
	state["workstream"], _ = json.Marshal(ws)
	out, err := json.Marshal(state)
	return string(out), err
}
