package fab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Dagger Cloud engines. A workstream the owner started on one has its own
// session (its builder, reviewers and reporter) there, opened by a pinned
// CLI. Everything else, including its merge polls, stays on the local engine.
// A lost session is replaced like a local one, but always on Dagger Cloud.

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
	return []string{cli, "--x-release=" + pin, "session", "--silent", "--engine=cloud", "--load-workspace-modules", PromptQueueFlag}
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

// matchesPin reports whether version, as an engine reports it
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
	argv := cloudSessionCommand(o.EngineCLI, o.EnginePin)
	held, err := holdSessionIn(ctx, o.Name, argv, "", "", cloudSessionEnv(os.Environ()))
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

// errCloudAgentGone is final, as if its engine had answered (GraphQLErrors):
// an agent ends with its session.
var errCloudAgentGone = GraphQLErrors{{Message: "this agent's Dagger Cloud engine session has ended"}}

// CloudPlacement says which sessions a Holder opens on Dagger Cloud.
type CloudPlacement struct {
	Store *Store
	Rules *PromptRules
}

// engine is how to open name's session on a Cloud engine, nil for the default
// engine. If it can't tell, that is an error, not the default.
func (p *CloudPlacement) engine(ctx context.Context, name string) (*cloudEngineConfig, error) {
	pin, err := p.Store.enginePin(ctx, name)
	if err != nil || pin == "" {
		return nil, err
	}
	cfg, err := p.Rules.cloudEngine()
	if err != nil {
		return nil, err
	}
	return &cloudEngineConfig{Version: pin, CLI: cfg.CLI}, nil
}

// enginePin is the version of ws's Cloud engine, "" on the default engine.
func (s *Store) enginePin(ctx context.Context, ws string) (string, error) {
	w, _, err := s.Workstream(ctx, ws)
	if errors.Is(err, ErrNotFound) {
		return "", nil // a chief's, say
	}
	return w.EnginePin, err
}

// placeEngine resolves the engine asked for at Start. The pin stays with the
// workstream, whatever fab.toml says later.
func (r *Runner) placeEngine(w *Workstream) error {
	w.EnginePin = ""
	switch w.Engine {
	case "", "default":
		w.Engine = ""
		return nil
	case engineCloud:
	default:
		return ErrInvalidWorkstream{fmt.Sprintf("engine is \"default\" or \"cloud\", not %q", w.Engine)}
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
