package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

var errModelUncertain = errors.New("builder model change not confirmed; save the model again before continuing")

// settingRoles are the ledger's role for the agents of each model setting.
var settingRoles = []struct{ setting, role string }{{"build", "builder"}, {"gate", "gate"}, {"report", "report"}}

func (s *server) changeModels(w http.ResponseWriter, req *http.Request) {
	var in struct{ Expected, Choice *modelSelection }
	if !readBody(w, req, &in) {
		return
	}
	expected, e1 := in.Expected.complete()
	choice, e2 := in.Choice.complete()
	if err := errors.Join(e1, e2); err != nil {
		httpError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.r.changeModels(req.Context(), req.PathValue("ws"), expected, choice); err != nil {
		if errors.Is(err, ErrNotFound) {
			storeError(w, err)
		} else {
			httpError(w, http.StatusConflict, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, choice)
}

// changeModels saves all the settings or none. Each one changed needs its
// own agents quiet, so the gate's can change while the builder works. Only
// a builder outlives its turn: reseed the one retained.
func (r *Runner) changeModels(ctx context.Context, ws string, expected, choice modelSettings) error {
	if !r.deleteMu.TryRLock() {
		return errors.New("move or deletion in progress")
	}
	defer r.deleteMu.RUnlock()
	use := r.sessionLock(ws)
	if !use.TryLock() {
		return errors.New("wait for the current step or session action to finish before changing the model")
	}
	defer use.Unlock()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	w, raw, err := r.Store.Workstream(ctx, ws)
	if err != nil {
		return err
	}
	if w.Phase == "abandoned" {
		return errAbandoned
	}
	if expected != w.Models {
		return errors.New("the saved model or effort changed; cancel and edit the new settings")
	}
	var state struct {
		GateWork *json.RawMessage
		Agents   []StateAgent
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	var roles []string
	for _, s := range settingRoles {
		if *expected.all()[s.setting] != *choice.all()[s.setting] || s.setting == "build" && w.ModelUncertain {
			roles = append(roles, s.role)
		}
	}
	if len(roles) == 0 {
		return nil
	}
	// A review in progress spawns its editor later.
	if slices.Contains(roles, "gate") && state.GateWork != nil {
		return errors.New("wait for the current review to finish before changing the gate's model")
	}
	// The holder can still be executing a dispatched step after serve restarts.
	var started bool
	if err := r.Store.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events e
		WHERE ws=? AND step_started_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM steps WHERE event_seq=e.seq))`, ws).Scan(&started); err != nil {
		return err
	}
	if started {
		return errors.New("wait for the unfinished step before changing the model")
	}
	client, builder, err := r.quietAgents(ctx, ws, roles, state.Agents)
	if err != nil {
		return err
	}
	if builder != "" {
		id, err := client.snapshotWithModel(ctx, builder, choice.Build)
		if err != nil {
			return fmt.Errorf("prepare builder model: %w", err)
		}
		// A lost response, failed commit or serve restart must not let a
		// subsequent step or direct send use an unconfirmed model. Persist
		// only a fence, never a choice to apply later. Another Save repairs it.
		if _, err := r.Store.db.ExecContext(ctx, `UPDATE workstreams SET model_uncertain=1 WHERE id=?`, ws); err != nil {
			return err
		}
		finish, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer stop()
		ctx = finish
		var result struct{ Agent struct{ Reseed string } }
		if err := client.Query(ctx, `query($h:String!, $id:ID!){agent(handle:$h){reseed(conversation:$id)}}`, map[string]any{"h": builder, "id": id}, &result); err != nil {
			return fmt.Errorf("%w: %v", errModelUncertain, err)
		}
		if result.Agent.Reseed == "" {
			return errModelUncertain
		}
	}
	if err := r.Store.saveModels(ctx, ws, choice); err != nil {
		if builder != "" {
			return fmt.Errorf("%w: %v", errModelUncertain, err)
		}
		return err
	}
	r.publish()
	return nil
}

// quietAgents refuses while an agent of one of the roles is at work, and
// returns the builder to reseed, if that is one of them. The ledger discovers
// handles, not activity. An old agent may have been messaged again; only the
// builder still named in state is reused by step.
func (r *Runner) quietAgents(ctx context.Context, ws string, changed []string, current []StateAgent) (*Client, string, error) {
	var client *Client
	var state func(context.Context, string) (string, error)
	if hs, ok := r.Sessions.(heldSessioner); ok {
		c, _, held := hs.HeldSession(ws)
		if !held {
			return nil, "", nil
		}
		if c == nil {
			return nil, "", errors.New("cannot check the held session")
		}
		client, state = c, c.agentState
	} else if demo, ok := r.Agents.(*DemoAgents); ok {
		state = demo.State
	} else {
		return nil, "", nil
	}
	rows, err := r.Store.Agents(ctx, ws)
	if err != nil {
		return nil, "", err
	}
	roles := map[string]string{}
	for _, a := range rows {
		if a.State != "RELEASED" {
			roles[a.Handle] = a.Role
		}
	}
	var builder string
	for _, a := range current {
		roles[a.Handle] = a.Role
		if a.Role == "builder" {
			builder = a.Handle
		}
	}
	var retained string
	for h, role := range roles {
		if !slices.Contains(changed, role) {
			continue
		}
		st, err := state(ctx, h)
		if err != nil {
			var gql GraphQLErrors
			if errors.As(err, &gql) && strings.Contains(err.Error(), fmt.Sprintf("no live agent has handle %q", h)) {
				continue
			}
			return nil, "", fmt.Errorf("cannot check %s %s: %w", role, h, err)
		}
		switch st {
		case "STOPPED":
		case "IDLE", "FAILED":
			if h == builder && client != nil {
				retained = h
			}
		case "PAUSED":
			return nil, "", fmt.Errorf("%s is paused; finish or stop its turn before changing the model", role)
		default:
			return nil, "", fmt.Errorf("Wait for the %s to finish before changing the model (%s).", role, strings.ToLower(st))
		}
	}
	return client, retained, nil
}

// The held factory can predate this endpoint. Use only core fields on its
// own session, and derive from committed history, not seed. Empty strings
// reset overrides on the snapshot, including any explicit provider.
func (c *Client) snapshotWithModel(ctx context.Context, builder string, choice modelChoice) (string, error) {
	const q = `query($h:String!, $model:String!, $provider:String!, $effort:String!) {
		agent(handle:$h) { snapshot { withModel(model:$model, provider:$provider) {
			withReasoningEffort(effort:$effort) { id }
		} } }
	}`
	var d struct {
		Agent struct {
			Snapshot struct {
				WithModel struct{ WithReasoningEffort struct{ ID string } }
			}
		}
	}
	vars := map[string]any{"h": builder, "model": choice.Model, "provider": choice.Provider, "effort": choice.Effort}
	if err := c.Query(ctx, q, vars, &d); err != nil {
		return "", err
	}
	id := d.Agent.Snapshot.WithModel.WithReasoningEffort.ID
	if id == "" {
		return "", errors.New("missing builder snapshot")
	}
	return id, nil
}

func (s *Store) saveModels(ctx context.Context, ws string, choice modelSettings) error {
	raw, err := json.Marshal(choice)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE workstreams SET state=json_set(state,'$.workstream.models',json(?)),
		model_uncertain=0, updated_at=? WHERE id=?`, string(raw), now(), ws); err != nil {
		return err
	}
	if err := addFeed(ctx, tx, ws, "workstream.models", choice); err != nil {
		return err
	}
	return tx.Commit()
}
