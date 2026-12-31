package fab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
)

// modelSettings are the models a workstream's agents converse with: its
// builders, the gate's finders and editor, and the reporter. Deliver runs
// none. Each is one whole choice, whose zero value is the engine's default.
type modelSettings struct {
	Build  modelChoice `json:"build"`
	Gate   modelChoice `json:"gate"`
	Report modelChoice `json:"report"`
}

// modelSelection names some of them, e.g. the owner's overrides at Start.
type modelSelection struct{ Build, Gate, Report *modelChoice }

func (m *modelSettings) all() map[string]*modelChoice {
	return map[string]*modelChoice{"build": &m.Build, "gate": &m.Gate, "report": &m.Report}
}

func (m *modelSettings) validate() error {
	for _, setting := range []string{"build", "gate", "report"} {
		if err := m.all()[setting].validate(); err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
	}
	return nil
}

// over replaces the named settings whole: a model from one level never
// meets the effort of another.
func (s modelSelection) over(m modelSettings) modelSettings {
	if s.Build != nil {
		m.Build = *s.Build
	}
	if s.Gate != nil {
		m.Gate = *s.Gate
	}
	if s.Report != nil {
		m.Report = *s.Report
	}
	return m
}

// complete refuses a body that would silently reset what it leaves out.
func (s *modelSelection) complete() (modelSettings, error) {
	if s == nil || s.Build == nil || s.Gate == nil || s.Report == nil {
		return modelSettings{}, errors.New("give build, gate and report; {} is the engine's default")
	}
	m := s.over(modelSettings{})
	return m, m.validate()
}

const settingsSchema = `
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// DefaultModels are fab's defaults, which a new workstream copies.
func (s *Store) DefaultModels(ctx context.Context) (modelSettings, error) {
	var m modelSettings
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key='models'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(raw, &m)
}

func (s *Store) saveDefaultModels(ctx context.Context, m modelSettings) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES('models',?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(raw))
	return err
}

func (s *server) getSettings(w http.ResponseWriter, r *http.Request) {
	m, err := s.st.DefaultModels(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	// The Cloud engine version a workstream can start on, or why it can't.
	engine := map[string]string{}
	if s.r == nil {
		engine["error"] = errNoCloudEngine.Error()
	} else if cfg, err := s.r.Rules.cloudEngine(); err != nil {
		engine["error"] = err.Error()
	} else {
		engine["version"] = cfg.Version
	}
	tangled, err := s.r.tangledStatus()
	if err != nil {
		storeError(w, err)
		return
	}
	automatic, err := automaticRepos(r.Context(), s.st.db)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": m, "cloudEngine": engine, "tangled": tangled, "automaticOpening": automatic})
}

// getGitHub says who gh is logged in as. It asks GitHub, so it is apart from
// the settings, which don't.
func (s *server) getGitHub(w http.ResponseWriter, r *http.Request) {
	var out struct {
		Login string `json:"login"` // "" if not logged in, or for want of an answer
		Error string `json:"error,omitempty"`
	}
	i := slices.IndexFunc(s.r.Forges, func(f Forge) bool { _, ok := f.(hostLogin); return ok })
	if i < 0 {
		out.Error = "fab serve was started without gh (--gh)"
	} else if login, err := s.r.Forges[i].(hostLogin).Login(r.Context()); err != nil {
		out.Error = err.Error()
	} else {
		out.Login = login
	}
	writeJSON(w, http.StatusOK, out)
}

// setDefaultModels affects workstreams started from now on, only.
func (s *server) setDefaultModels(w http.ResponseWriter, r *http.Request) {
	var in modelSelection
	if !readBody(w, r, &in) {
		return
	}
	m, err := in.complete()
	if err != nil {
		httpError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.st.saveDefaultModels(r.Context(), m); err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": m})
}

// migrateModels gives each saved workstream's single choice to all three
// settings, once, along with the activity that recorded a change of it. It
// then drops the columns that repeated it.
func migrateModels(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE workstreams SET state=json_set(
			json_remove(state,'$.workstream.model','$.workstream.provider','$.workstream.effort'),
			'$.workstream.models', json_object('build',json(one),'gate',json(one),'report',json(one)))
		FROM (SELECT id AS ws, json_object(
				'model', coalesce(json_extract(state,'$.workstream.model'),''),
				'provider', coalesce(json_extract(state,'$.workstream.provider'),''),
				'effort', coalesce(json_extract(state,'$.workstream.effort'),'')) AS one FROM workstreams)
		WHERE id=ws AND json_type(state,'$.workstream')='object' AND json_type(state,'$.workstream.models') IS NULL`); err != nil {
		return err
	}
	var single bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('workstreams') WHERE name='model')`).Scan(&single); err != nil {
		return err
	}
	if single {
		if _, err := tx.ExecContext(ctx, `UPDATE feed SET type='workstream.models', data=json_object('build',json(data),'gate',json(data),'report',json(data))
			WHERE type='workstream.model'`); err != nil {
			return err
		}
	}
	for _, column := range []string{"model", "provider", "effort"} {
		var old bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('workstreams') WHERE name=?)`, column).Scan(&old); err != nil {
			return err
		}
		if old {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE workstreams DROP COLUMN `+column); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
