package fab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Dagger Cloud engines. A workstream the owner started on one has its own
// session (its builder, reviewers and reporter) there, opened by a pinned
// CLI. Everything else, including its merge polls, stays on the local engine.
//
// Opening one may provision a machine, so each needs a permit: Start gives
// one, and so does fab releasing an idle workstream. Opening uses it up. If
// the engine is then lost or never comes up, nothing opens another until the
// owner says so (openAnotherEngine).

const engineCloud = "cloud"

// cloudEngineConfig is fab.toml's [cloud_engine]. Only the host sets it: a
// workstream chooses Cloud, never a version or a command.
type cloudEngineConfig struct {
	// Version pins the CLI and engine: a stable release (v1.0.1), or a full
	// dagger/dagger main commit whose CLI and engine image are published.
	Version string `toml:"version"`
	// CLI is the dagger executable, a name on PATH or an absolute path.
	// Default "dagger". One of another version downloads the pinned one.
	CLI string `toml:"cli"`
}

var (
	releasePin = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	commitPin  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func checkEnginePin(pin string) error {
	if !releasePin.MatchString(pin) && !commitPin.MatchString(pin) {
		return fmt.Errorf("%q is not a stable release (v1.0.1) or a full 40-character commit", pin)
	}
	return nil
}

func (c *cloudEngineConfig) check() error {
	if *c == (cloudEngineConfig{}) {
		return nil
	}
	if err := checkEnginePin(c.Version); err != nil {
		return fmt.Errorf("[cloud_engine] version: %w", err)
	}
	if c.CLI == "" {
		c.CLI = "dagger"
	}
	// Relative to the holder's directory, it could come from a checkout.
	if strings.ContainsRune(c.CLI, filepath.Separator) && !filepath.IsAbs(c.CLI) || strings.HasPrefix(c.CLI, "-") {
		return fmt.Errorf("[cloud_engine] cli: %q is not a name on PATH or an absolute path", c.CLI)
	}
	return nil
}

var errNoCloudEngine = errors.New("Dagger Cloud engines aren't set up: pin a version under [cloud_engine] in fab.toml")

// cloudEngine is [cloud_engine] as fab.toml has it now.
func (pr *PromptRules) cloudEngine() (cloudEngineConfig, error) {
	cfg, _, err := pr.read()
	if err == nil && cfg.CloudEngine.Version == "" {
		err = errNoCloudEngine
	}
	return cfg.CloudEngine, err
}

// SessionEngine is the engine a holder opened for a workstream on Dagger
// Cloud: the pin asked for, and what the engine says it is.
type SessionEngine struct {
	Pin     string `json:"pin"`
	Version string `json:"version,omitempty"`
	Name    string `json:"name,omitempty"`
}

// cloudSessionCommand is DefaultSessionCommand on a Cloud engine. It never
// adds to a custom --session-cmd, whose flags fab can't know.
func cloudSessionCommand(cli, pin string) []string {
	return []string{cli, "--x-release=" + pin, "session", "--engine=cloud", "--load-workspace-modules", PromptQueueFlag}
}

// engineSelectors choose an engine or a CLI, for the local engine. None may
// decide where a Cloud session goes.
var engineSelectors = []string{
	"DAGGER_ENGINE", "DAGGER_CLOUD_ENGINE", "DAGGER_X_RELEASE", "DAGGER_LEAVE_OLD_ENGINE",
	"_EXPERIMENTAL_DAGGER_RUNNER_HOST", "_EXPERIMENTAL_DAGGER_RUNNER_IMAGESTORE",
	"_EXPERIMENTAL_DAGGER_TAG", "_EXPERIMENTAL_DAGGER_VERSION", "_EXPERIMENTAL_DAGGER_MIN_VERSION",
	"_EXPERIMENTAL_DAGGER_CLI_BIN", "_EXPERIMENTAL_DAGGER_GPU_SUPPORT",
}

// cloudSessionEnv is SessionEnv for a Cloud session. Unless told to leave
// old engines, a CLI of another version removes the local one.
func cloudSessionEnv(env []string) []string {
	env = slices.DeleteFunc(SessionEnv(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(engineSelectors, name)
	})
	return append(env, "DAGGER_LEAVE_OLD_ENGINE=1")
}

// checkCloudCLI has the CLI resolve the pin, before anything is provisioned.
func checkCloudCLI(ctx context.Context, cli, pin string, env []string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute) // it may download it
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "--x-release="+pin, "version")
	cmd.Env = env
	cmd.WaitDelay = 5 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("no Dagger CLI for %s: %w: %s", pin, err, lastLines(stderr.String()))
	}
	field := map[string]string{}
	for line := range strings.Lines(string(out)) {
		if name, value, ok := strings.Cut(line, ":"); ok {
			field[strings.TrimSpace(name)] = strings.TrimSpace(value)
		}
	}
	version := field["version"]
	if c := field["commit"]; commitPin.MatchString(pin) && !strings.Contains(version, "+") {
		version += "+" + c
	}
	if field["dirty"] != "no" || !matchesPin(version, pin) {
		return fmt.Errorf("asked for Dagger %s, but the CLI is %s (commit %s, dirty: %s)", pin, field["version"], field["commit"], field["dirty"])
	}
	return nil
}

// matchesPin reports whether version, as a CLI or engine reports it
// (v1.0.1, or v1.0.2+0a1b2c3d between releases), is what pin names.
func matchesPin(version, pin string) bool {
	release, build, _ := strings.Cut(version, "+")
	if strings.HasSuffix(build, "dirty") {
		return false
	}
	if releasePin.MatchString(pin) {
		return release == pin
	}
	return len(build) >= 7 && strings.HasPrefix(pin, build)
}

// checkCloudEngine is what the session's engine says it is, or an error if
// that isn't pin. No agent has been launched by then.
func checkCloudEngine(ctx context.Context, c *Client, pin string) (*SessionEngine, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	e := &SessionEngine{Pin: pin}
	if err := c.Query(ctx, `{ version }`, nil, e); err != nil {
		return nil, fmt.Errorf("the Cloud engine didn't say its version: %w", err)
	}
	if !matchesPin(e.Version, pin) {
		return nil, fmt.Errorf("asked for Dagger %s, but the Cloud engine is %s", pin, e.Version)
	}
	var d struct{ Engine struct{ Name string } }
	if err := c.Query(ctx, `{ engine { name } }`, nil, &d); err == nil { // for display only
		e.Name = d.Engine.Name
	}
	return e, nil
}

// holdCloudSession opens o's session on a Cloud engine that is known to be
// what was asked for, or none.
func holdCloudSession(ctx context.Context, o HoldOptions) (*Held, []string, *SessionEngine, error) {
	env := cloudSessionEnv(os.Environ())
	if err := checkCloudCLI(ctx, o.EngineCLI, o.EnginePin, env); err != nil {
		return nil, nil, nil, err
	}
	argv := cloudSessionCommand(o.EngineCLI, o.EnginePin)
	held, err := holdSessionIn(ctx, o.Name, argv, "", "", env)
	if err != nil {
		var start *SessionStartError
		if errors.As(err, &start) {
			err = fmt.Errorf("%v: %w: %s", argv, start.Err, lastLines(start.Stderr))
		}
		return nil, nil, nil, err
	}
	e, err := checkCloudEngine(ctx, held.Client, o.EnginePin)
	if err != nil {
		held.Close()
		return nil, nil, nil, err
	}
	return held, argv, e, nil
}

// lastLines is the end of a command's output, for an error.
func lastLines(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 600 {
		s = "…" + s[len(s)-600:]
	}
	return s
}

// errEngineHeld keeps a workstream from opening a Cloud engine. Retrying
// can't help: only the owner can allow another.
type errEngineHeld struct{ why string }

func (e errEngineHeld) Error() string {
	return e.why + ". Its work is kept, and Fab won't open another Cloud engine until you do"
}

// errCloudAgentGone is final, as if its engine had answered (GraphQLErrors):
// an agent ends with its session.
var errCloudAgentGone = GraphQLErrors{{Message: "this agent's Dagger Cloud engine session has ended"}}

const engineLost = "The Cloud engine's session ended unexpectedly"

// CloudPlacement says which sessions a Holder opens on Dagger Cloud.
type CloudPlacement struct {
	Store *Store
	Rules *PromptRules
}

// take uses up name's permit to open a Cloud engine, and returns how. It
// returns nil for a session on the default engine. If it can't tell, that is
// an error, not the default.
func (p *CloudPlacement) take(ctx context.Context, name string) (*cloudEngineConfig, error) {
	pin, hold, err := p.Store.engine(ctx, name)
	if err != nil || pin == "" {
		return nil, err
	}
	if hold != "" {
		return nil, errEngineHeld{hold}
	}
	cfg, err := p.Rules.cloudEngine()
	if err != nil {
		p.failed(ctx, name, err.Error())
		return nil, errEngineHeld{err.Error()}
	}
	// Until fab releases it, how it ends is a loss, whatever fab sees of it.
	r, err := p.Store.db.ExecContext(ctx, `UPDATE workstreams SET engine_hold=? WHERE id=? AND engine_hold=''`, engineLost, name)
	if err != nil {
		return nil, err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return nil, errEngineHeld{engineLost}
	}
	return &cloudEngineConfig{Version: pin, CLI: cfg.CLI}, nil
}

func (p *CloudPlacement) failed(ctx context.Context, name, why string) {
	p.Store.db.ExecContext(context.WithoutCancel(ctx), `UPDATE workstreams SET engine_hold=? WHERE id=?`, why, name)
}

// engine is the pin of ws's Cloud engine, "" on the default engine, and why
// fab may not open one, if so.
func (s *Store) engine(ctx context.Context, ws string) (pin, hold string, err error) {
	w, _, err := s.Workstream(ctx, ws)
	if errors.Is(err, ErrNotFound) {
		return "", "", nil // a chief's, say
	}
	return w.EnginePin, w.engineHold, err
}

// allowEngine gives ws a permit to open a Cloud engine.
func (s *Store) allowEngine(ctx context.Context, ws string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE workstreams SET engine_hold='' WHERE id=? AND engine_hold<>''`, ws)
	return err
}

// engineUnavailable is why w waits for the owner to open another Cloud
// engine, or "".
func (r *Runner) engineUnavailable(ctx context.Context, w Workstream) (string, error) {
	if w.EnginePin == "" || w.engineHold == "" {
		return "", nil
	}
	if hs, ok := r.Sessions.(heldSessioner); ok {
		if _, info, held := hs.HeldSession(w.ID); held && !info.Housekeeping {
			return "", nil
		}
	}
	pending, err := r.Store.PendingEvents(ctx, w.ID)
	if err != nil {
		return "", err
	}
	if len(pending) == 0 {
		_, state, err := r.Store.Workstream(ctx, w.ID)
		if err != nil || len(w.WaitingOn) > 0 || len(State(state).QuestionIDs()) > 0 || idlePhase(w.Phase, State(state)) {
			return "", err // nothing needs one yet
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stepping[w.ID] {
		return "", nil // opening it
	}
	return w.engineHold, nil
}

var errEngineNotHeld = errors.New("this workstream isn't waiting for a Cloud engine")

// openAnotherEngine is the owner's answer to a lost or failed Cloud engine.
func (r *Runner) openAnotherEngine(ctx context.Context, ws string) error {
	use := r.sessionLock(ws)
	if !use.TryLock() {
		return errUpgrading
	}
	defer use.Unlock()
	w, _, err := r.Store.Workstream(ctx, ws)
	if err != nil {
		return err
	}
	why, err := r.engineUnavailable(ctx, w)
	if err != nil {
		return err
	}
	if why == "" {
		return errEngineNotHeld
	}
	if _, err := r.Rules.cloudEngine(); err != nil {
		return err
	}
	if err := r.Store.allowEngine(ctx, ws); err != nil {
		return err
	}
	if err := r.Store.AddFeed(ctx, ws, "engine.reopened", map[string]string{"pin": w.EnginePin, "after": why}); err != nil {
		return err
	}
	if err := r.Store.SetWorkstreamError(ctx, ws, ""); err != nil {
		return err
	}
	if pending, err := r.Store.PendingEvents(ctx, ws); err != nil {
		return err
	} else if len(pending) > 0 {
		r.Kick(ws)
		return nil
	}
	// The step the engine failed is over. A tick finds what it left behind.
	_, err = r.Tick(ctx, ws)
	return err
}

func (s *server) openEngine(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Fab-Persistent") != "" || r.Header.Get("X-Fab-Client") != "" || r.Header.Get("X-Fab-Writer") != "" {
		httpError(w, http.StatusForbidden, errors.New("only the owner can open another Cloud engine, in fab's UI"))
		return
	}
	switch err := s.r.openAnotherEngine(r.Context(), r.PathValue("ws")); {
	case err == nil:
		writeJSON(w, http.StatusAccepted, map[string]any{})
	case errors.Is(err, ErrNotFound):
		storeError(w, err)
	default:
		httpError(w, http.StatusConflict, err)
	}
}

// placeEngine resolves the engine asked for at Start. The pin stays with the
// workstream, whatever fab.toml says later.
func (r *Runner) placeEngine(ctx context.Context, w *Workstream) error {
	w.EnginePin = ""
	switch w.Engine {
	case "", "default":
		w.Engine = ""
		return nil
	case engineCloud:
	default:
		return ErrInvalidWorkstream{fmt.Sprintf("engine is \"default\" or \"cloud\", not %q", w.Engine)}
	}
	if ownDecision(ctx) != "" {
		return errNotAllowed{"a Cloud engine is the owner's to choose. Start it on the default engine, or ask"}
	}
	cfg, err := r.Rules.cloudEngine()
	if err != nil {
		return ErrInvalidWorkstream{err.Error()}
	}
	w.EnginePin = cfg.Version
	return nil
}

func sessionEngineJSON(e *SessionEngine) string {
	if e == nil {
		return ""
	}
	raw, _ := json.Marshal(e)
	return string(raw)
}
