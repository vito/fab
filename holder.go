package fab

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Session holders. Every active workstream has its own engine session, held
// open by a detached `fab hold` process: it starts in its own process
// session (setsid), owns a child speaking the SDK session protocol (it
// prints {"port":N,"session_token":"..."} on stdout and lives until its
// stdin closes; `dagger session` does exactly that), and writes
// $FAB_HOME/sessions/<ws>.json with the port, token, its pid and start time.
// Holders outlive `fab serve`: a restarted fab reattaches to them (Reattach)
// and the workstreams' agents, which live and die with their sessions, carry
// on. fab's own control session (`dagger api with-session fab serve`) still
// ends with fab; waits are re-established from the ledger.
//
// This is scaffolding for detached sessions upstream, dagger/dagger#14827:
// once the engine keeps a session alive with no client attached and lets a
// new client reattach to it by ID, holders go away and fab keeps session
// IDs instead.

// SessionParams is the first line a session child prints.
type SessionParams struct {
	Port         int    `json:"port"`
	SessionToken string `json:"session_token"`
}

// DefaultSessionCommand opens a session with the workspace's modules
// (dagger.toml in the holder's directory) served at the top level, so
// `factory { step }` is a plain query, and its prompts queued for fab to
// answer (PromptQueueFlag).
//
// --silent, as `dagger session` otherwise keeps every span, log and metric in
// memory for the progress it prints, for as long as the session is held: one
// reached 20 GiB. Its exporters (Dagger Cloud, OTLP) still get them all.
var DefaultSessionCommand = []string{"dagger", "session", "--silent", "--load-workspace-modules", PromptQueueFlag}

// PromptQueueFlag opts a `dagger session` in to the engine's prompt queue
// (see promptqueue.go). Only a session of its own may (DAGGER_SESSION_PORT
// unset), and only as it opens: a session opened without it never queues.
// A holder whose dagger CLI rejects it holds the session without it.
const PromptQueueFlag = "--prompt-queue"

// PromptQueueQueued is HolderInfo.PromptQueue for a session whose prompts
// are queued for fab.
const PromptQueueQueued = "queued"

// Held is one live session child.
type Held struct {
	Name   string
	Params SessionParams
	Client *Client
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	exited chan struct{}
	err    error
}

// Done is closed when the child exits.
func (h *Held) Done() <-chan struct{} { return h.exited }

// Close asks the child to end its session (closing its stdin), then kills
// it if it lingers.
func (h *Held) Close() error {
	h.stdin.Close()
	select {
	case <-h.exited:
	case <-time.After(15 * time.Second):
		h.cmd.Process.Kill()
		<-h.exited
	}
	return h.err
}

// HoldSession starts argv in dir and waits for it to report its session.
// The child's stderr (its errors, and any progress output) goes to logPath,
// if set.
func HoldSession(ctx context.Context, name string, argv []string, dir, logPath string) (*Held, error) {
	return holdSession(ctx, name, argv, dir, logPath, nil)
}

// holdSession is HoldSession, with extraEnv added to the session child's
// environment (after SessionEnv).
func holdSession(ctx context.Context, name string, argv []string, dir, logPath string, extraEnv []string) (*Held, error) {
	return holdSessionIn(ctx, name, argv, dir, logPath, append(SessionEnv(os.Environ()), extraEnv...))
}

// holdSessionIn is HoldSession with the session child's whole environment.
func holdSessionIn(ctx context.Context, name string, argv []string, dir, logPath string, env []string) (*Held, error) {
	if len(argv) == 0 {
		return nil, errors.New("empty session command")
	}
	// Not CommandContext: the session must outlive the request that opened it.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(slices.Clone(env), "FAB_HOLD_NAME="+name)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// The tail of its stderr says why it failed, if it does.
	tail := &tailBuffer{max: 8 << 10}
	var logf *os.File
	if logPath != "" {
		if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, err
		}
		logf = f // closed once the child exits: its stderr is copied there
		cmd.Stderr = io.MultiWriter(f, tail)
	} else {
		cmd.Stderr = io.MultiWriter(os.Stderr, tail)
		logPath = "its stderr above"
	}
	// Its stderr is a pipe now: don't wait forever on a grandchild that
	// inherited it.
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		if logf != nil {
			logf.Close()
		}
		return nil, fmt.Errorf("start %v: %w", argv, err)
	}
	h := &Held{Name: name, cmd: cmd, stdin: stdin, exited: make(chan struct{})}

	lines := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		if sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
		io.Copy(io.Discard, stdout)
	}()
	go func() {
		h.err = cmd.Wait()
		if logf != nil {
			logf.Close()
		}
		close(h.exited)
	}()

	select {
	case line, ok := <-lines:
		if !ok {
			<-h.exited
			return nil, &SessionStartError{Name: name, Argv: argv, Err: h.err, Stderr: tail.String(), Log: logPath}
		}
		var p SessionParams
		if err := json.Unmarshal([]byte(line), &p); err != nil || p.Port == 0 {
			h.Close()
			return nil, fmt.Errorf("session %s: unexpected first line %q", name, truncate(line, 200))
		}
		h.Params = p
		h.Client = &Client{
			BaseURL: fmt.Sprintf("http://127.0.0.1:%d", p.Port),
			Token:   p.SessionToken,
		}
		return h, nil
	case <-ctx.Done():
		h.Close()
		return nil, ctx.Err()
	}
}

// HoldSessionQueued is HoldSession, but if argv's dagger CLI rejects
// PromptQueueFlag (it predates the prompt queue), it holds the session
// without it, as before, rather than not at all. It returns the command
// that holds the session and, if the flag was dropped, why the session's
// prompts are not queued.
func HoldSessionQueued(ctx context.Context, name string, argv []string, dir, logPath string) (*Held, []string, string, error) {
	return holdSessionQueued(ctx, name, argv, dir, logPath, nil)
}

// HoldSessionQueuedEnv is HoldSessionQueued with env added to the session
// child's environment, e.g. the model its agents get (fab probe --spawn).
func HoldSessionQueuedEnv(ctx context.Context, name string, argv []string, dir, logPath string, env []string) (*Held, []string, string, error) {
	return holdSessionQueued(ctx, name, argv, dir, logPath, env)
}

func holdSessionQueued(ctx context.Context, name string, argv []string, dir, logPath string, extraEnv []string) (*Held, []string, string, error) {
	held, err := holdSession(ctx, name, argv, dir, logPath, extraEnv)
	if err == nil || !slices.Contains(argv, PromptQueueFlag) || !rejectsPromptQueue(err) {
		return held, argv, "", err
	}
	why := "this dagger CLI has no " + PromptQueueFlag + " (it predates dagger/dagger#15488): the session's prompts fail for want of a terminal"
	log.Printf("session %s: %s; holding the session without it", name, why)
	argv = slices.DeleteFunc(slices.Clone(argv), func(a string) bool { return a == PromptQueueFlag })
	held, err = holdSession(ctx, name, argv, dir, logPath, extraEnv)
	return held, argv, why, err
}

// SessionStartError is a session command that exited before reporting its
// session, with the tail of what it said on stderr.
type SessionStartError struct {
	Name   string
	Argv   []string
	Err    error // how it exited
	Stderr string
	Log    string // where its stderr went
}

func (e *SessionStartError) Error() string {
	return fmt.Sprintf("session %s: %v exited before reporting its session: %v (see %s)", e.Name, e.Argv, e.Err, e.Log)
}

// rejectsPromptQueue reports whether err is a session command (a dagger CLI
// predating dagger/dagger#15488) refusing PromptQueueFlag.
func rejectsPromptQueue(err error) bool {
	var se *SessionStartError
	return errors.As(err, &se) && strings.Contains(se.Stderr, "unknown flag: "+PromptQueueFlag)
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append(t.b[:0], t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// SessionEnv is env without what ties a process to the Dagger session and
// trace of fab's own: holders and their session children get it, so each
// workstream session is a session and a trace of its own.
//
// `dagger api with-session fab serve` hands fab its session
// (DAGGER_SESSION_PORT/TOKEN, _DAGGER_NESTED_CLIENT_ID), its trace context
// (TRACEPARENT, TRACESTATE, BAGGAGE) and an OTLP proxy back into its own
// telemetry (OTEL_EXPORTER_OTLP_*). Inherited, a session port would make
// `dagger session` join fab's session instead of opening one; the trace
// context would make the workstream session's root span a child of fab's
// command span, in fab's trace; and the exporters would make that `dagger
// session`, not being a nested client, forward its own spans and every
// span and log the engine streams it for its session into fab's CLI, which
// shows them, publishes them, and records them in fab's own session: a
// second copy of every agent's telemetry under the same trace ID.
//
// Every OTEL_* variable goes, not only the exporter endpoints: fab only
// ever runs in a session it was handed (with-session, or a nested exec),
// whose OTEL_* lead back into that parent, so holders never inherit OTel
// configuration. The engine records each workstream session's telemetry
// in its own trace either way.
//
// A housekeeping session (see WithHousekeeping) is the exception: its
// holder is given fab's TRACEPARENT (`fab hold --traceparent`) and hands it,
// alone, to its session child, so the session is a span in fab's trace
// rather than a trace of its own. Its exporters still don't follow: the
// session's telemetry reaches Cloud once, from its own CLI.
func SessionEnv(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		switch {
		case name == "DAGGER_SESSION_PORT", name == "DAGGER_SESSION_TOKEN", name == "_DAGGER_NESTED_CLIENT_ID":
		case name == "TRACEPARENT", name == "TRACESTATE", name == "BAGGAGE":
		case strings.HasPrefix(name, "OTEL_"):
		default:
			out = append(out, kv)
		}
	}
	return out
}

// HolderInfo is what a holder writes to <state dir>/<name>.json (mode 600:
// the token opens the session): its pid as it starts, then its session's
// port and token once the session is up.
type HolderInfo struct {
	DispatchPort int       `json:"dispatchPort,omitempty"`
	Name         string    `json:"name"`
	Port         int       `json:"port"` // 0 while the session starts
	SessionToken string    `json:"session_token"`
	DisplayPort  int       `json:"displayPort,omitempty"`
	DisplayKey   string    `json:"displayKey,omitempty"`
	PID          int       `json:"pid"` // the holder's, not its session child's
	Started      time.Time `json:"started"`
	// PromptQueue is PromptQueueQueued if the session's prompts are queued
	// for fab to answer, or else why not; "" from a holder that predates
	// the prompt queue (its session was opened without the flag).
	PromptQueue string `json:"promptQueue,omitempty"`
	// Housekeeping marks a short-lived session opened for a step that
	// needs no agents (a merge poll, a preflight): it lives in fab's trace,
	// and is released after its step.
	Housekeeping bool `json:"housekeeping,omitempty"`
	// TraceID is the session's trace, as the engine names it in
	// cloud.traceUrl (fab's own, for a housekeeping session); "" if the
	// engine could not say (no Dagger Cloud org).
	TraceID string `json:"traceId,omitempty"`
	// CloudURL is the engine's cloud.traceUrl for the session, if any.
	CloudURL string `json:"cloudUrl,omitempty"`
	// Engine is the Dagger Cloud engine the session is on, nil for the
	// default engine. Error is why one didn't open: the holder is exiting.
	Engine *SessionEngine `json:"engine,omitempty"`
	Error  string         `json:"error,omitempty"`
}

// Client addresses the held session.
func (i HolderInfo) Client() *Client {
	return &Client{BaseURL: fmt.Sprintf("http://127.0.0.1:%d", i.Port), Token: i.SessionToken}
}

// holderInfoPath is a holder's json: <name>.json, a workstream path's
// slashes as "~" (wsFile).
func holderInfoPath(stateDir, name string) string {
	return filepath.Join(stateDir, wsFile(name)+".json")
}

// ReadHolderInfo reads a holder's json.
func ReadHolderInfo(stateDir, name string) (HolderInfo, error) {
	var info HolderInfo
	raw, err := os.ReadFile(holderInfoPath(stateDir, name))
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return info, fmt.Errorf("%s: %w", holderInfoPath(stateDir, name), err)
	}
	return info, nil
}

// writeHolderInfo writes info atomically, mode 600.
func writeHolderInfo(stateDir string, info HolderInfo) error {
	f, err := os.CreateTemp(stateDir, "."+wsFile(info.Name)+".json.*") // mode 600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := json.NewEncoder(f).Encode(info); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), holderInfoPath(stateDir, info.Name))
}

// removeHolderInfo removes name's json if it is still pid's.
func removeHolderInfo(stateDir, name string, pid int) {
	if info, err := ReadHolderInfo(stateDir, name); err == nil && info.PID != pid {
		return // another holder's now
	}
	os.Remove(holderInfoPath(stateDir, name))
}

// HoldOptions configure one holder process (`fab hold`).
type HoldOptions struct {
	Name     string   // the session's name: a workstream ID
	StateDir string   // where <Name>.json goes
	Command  []string // the session command, default DefaultSessionCommand
	// Housekeeping marks a short-lived session (see WithHousekeeping).
	Housekeeping bool
	// TraceParent, for a housekeeping session, is fab's trace context: the
	// session child joins it instead of starting a trace of its own.
	TraceParent string
	// EnginePin, instead of Command, opens the session on a Dagger Cloud
	// engine of that version, with EngineCLI (cloud_engine.go).
	EnginePin, EngineCLI string
}

// HoldArgs are the arguments ParseHoldArgs reads back.
func (o HoldOptions) HoldArgs() []string {
	args := []string{"--state-dir", o.StateDir}
	if o.Housekeeping {
		args = append(args, "--housekeeping")
	}
	if o.TraceParent != "" {
		args = append(args, "--traceparent", o.TraceParent)
	}
	if o.EnginePin != "" {
		return append(args, "--cloud-engine", o.EnginePin, "--cloud-cli", o.EngineCLI, o.Name)
	}
	return append(append(args, o.Name, "--"), o.Command...)
}

// ParseHoldArgs parses `fab hold --state-dir DIR [--housekeeping]
// [--traceparent TP] NAME [-- COMMAND...]`, or with --cloud-engine PIN
// [--cloud-cli DAGGER] instead of a command.
func ParseHoldArgs(args []string) (HoldOptions, error) {
	fs := flag.NewFlagSet("hold", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "where NAME.json (port, token, pid) goes")
	housekeeping := fs.Bool("housekeeping", false, "a short-lived session for a step that needs no agents, released after it")
	traceParent := fs.String("traceparent", "", "with --housekeeping: the session joins this W3C trace context (fab's) instead of starting a trace of its own")
	pin := fs.String("cloud-engine", "", "open the session on a Dagger Cloud engine of this version, instead of with COMMAND")
	cli := fs.String("cloud-cli", "dagger", "with --cloud-engine: the dagger CLI that opens it")
	if err := fs.Parse(args); err != nil {
		return HoldOptions{}, err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return HoldOptions{}, errors.New("hold: no session name")
	}
	if *traceParent != "" && traceID(*traceParent) == "" {
		return HoldOptions{}, fmt.Errorf("hold: bad --traceparent %q", *traceParent)
	}
	o := HoldOptions{Name: rest[0], StateDir: *stateDir, Housekeeping: *housekeeping || *traceParent != "", TraceParent: *traceParent}
	rest = rest[1:]
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	o.Command = rest
	if *pin != "" {
		o.EnginePin, o.EngineCLI = *pin, *cli
		if err := checkEnginePin(o.EnginePin); err != nil {
			return o, fmt.Errorf("hold: --cloud-engine: %w", err)
		}
		if o.Housekeeping || len(o.Command) > 0 {
			return o, errors.New("hold: --cloud-engine takes no command, and isn't for housekeeping")
		}
	} else if len(o.Command) == 0 {
		o.Command = DefaultSessionCommand
	}
	if o.StateDir == "" {
		return o, errors.New("hold: --state-dir is required")
	}
	// A workstream's path, slashes and all: its files' names are made safe
	// by wsFile; no segment may be "..", hidden, or hold a "~" or "\".
	if !validWSName(o.Name) {
		return o, fmt.Errorf("hold: bad session name %q", o.Name)
	}
	return o, nil
}

// RunHold is a holder process: it opens o.Command's session in the current
// directory, writes its json, and holds the session until ctx is done (fab
// sent SIGTERM: a release) or the session ends. It removes its json first
// thing on the way out, so nothing reattaches to a session that is ending.
// Its stderr is the session's log.
func RunHold(ctx context.Context, o HoldOptions) error {
	if err := os.MkdirAll(o.StateDir, 0o755); err != nil {
		return err
	}
	// Findable while its session starts (port 0), so a fab that dies
	// meanwhile doesn't leave it orphaned: the next one stops it.
	pid := os.Getpid()
	if err := writeHolderInfo(o.StateDir, HolderInfo{Name: o.Name, PID: pid, Started: time.Now().UTC()}); err != nil {
		return err
	}
	info := HolderInfo{Name: o.Name, PID: pid}
	extraEnv, stopDisplay := receiveChief(o, &info)
	defer stopDisplay()
	if o.TraceParent != "" {
		// Only the trace context: never fab's exporters (see SessionEnv).
		extraEnv = []string{"TRACEPARENT=" + o.TraceParent}
	}
	var held *Held
	var command []string
	var queue string
	var err error
	if o.EnginePin != "" {
		held, command, info.Engine, err = holdCloudSession(ctx, o)
		if err != nil {
			// For the fab waiting on us, which removes it (or the next does).
			writeHolderInfo(o.StateDir, HolderInfo{Name: o.Name, PID: pid, Error: err.Error()})
			return err
		}
		log.Printf("hold %s: on Dagger Cloud engine %+v", o.Name, *info.Engine)
	} else if held, command, queue, err = holdSessionQueued(ctx, o.Name, o.Command, "", "", extraEnv); err != nil {
		removeHolderInfo(o.StateDir, o.Name, pid)
		return err
	}
	log.Printf("hold %s: pid %d holds %v at %s", o.Name, pid, command, held.Client.BaseURL)
	if queue == "" {
		queue = probePromptQueue(ctx, held.Client, slices.Contains(command, PromptQueueFlag))
	}
	log.Printf("hold %s: prompt queue: %s", o.Name, queue)
	info.Port, info.SessionToken, info.PromptQueue = held.Params.Port, held.Params.SessionToken, queue
	tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	info.Housekeeping = o.Housekeeping
	if o.TraceParent != "" {
		// A span of fab's trace: its title is fab serve's, not ours.
		info.TraceID = traceID(o.TraceParent)
	} else if err := held.Client.Query(tctx, `query($t: String!) { setSessionTitle(title: $t) }`,
		map[string]any{"t": "fab: " + o.Name}, nil); err != nil {
		// Best effort: name the session's archive after the workstream.
		log.Printf("hold %s: setSessionTitle: %v", o.Name, err)
	}
	// Where the session's telemetry is, for links to it (best effort).
	if u, err := SessionTraceURL(tctx, held.Client); err != nil {
		log.Printf("hold %s: cloud.traceUrl: %v", o.Name, err)
	} else if base, org, id, ok := parseTraceURL(u); ok {
		if info.TraceID == "" {
			info.TraceID = id
		}
		info.CloudURL = CloudLinks{URL: base, Org: org}.Trace(info.TraceID, "")
	}
	cancel()
	log.Printf("hold %s: trace %q (%s)", o.Name, info.TraceID, info.CloudURL)
	if o.Name != "control" && !strings.HasPrefix(o.Name, chiefPrefix) {
		stop, err := serveDispatch(ctx, held.Client, &info)
		if err != nil {
			removeHolderInfo(o.StateDir, o.Name, pid)
			held.Close()
			return err
		}
		defer stop()
	}
	info.Started = time.Now().UTC()
	if err := writeHolderInfo(o.StateDir, info); err != nil {
		removeHolderInfo(o.StateDir, o.Name, pid)
		held.Close()
		return err
	}
	select {
	case <-held.Done():
		removeHolderInfo(o.StateDir, o.Name, pid)
		log.Printf("hold %s: session ended: %v", o.Name, held.err)
		return fmt.Errorf("session ended: %v", held.err)
	case <-ctx.Done():
	}
	removeHolderInfo(o.StateDir, o.Name, pid)
	log.Printf("hold %s: told to stop; ending the session", o.Name)
	return held.Close()
}

// probePromptQueue is HolderInfo.PromptQueue for a session just opened, with
// or without PromptQueueFlag.
func probePromptQueue(ctx context.Context, c *Client, flagged bool) string {
	if !flagged {
		return "the session command has no " + PromptQueueFlag + ": the session's prompts fail for want of a terminal"
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	switch _, err := c.Prompts(pctx); {
	case err == nil:
		return PromptQueueQueued
	case errors.Is(err, ErrNoPromptQueue), errors.Is(err, ErrPromptQueueRefused):
		return err.Error()
	default:
		// Not known yet: fab asks again when it follows the queue.
		return ""
	}
}

// Sessions gives the runner engine sessions by name: one per workstream, and
// "control" for the runner's own watchers.
type Sessions interface {
	Session(ctx context.Context, name string) (*Client, error)
	Release(name string)
}

type housekeepingKey struct{}

// WithHousekeeping marks ctx's session use as housekeeping: a step that
// needs no agents (a merge poll, a preflight) of a workstream whose session
// was released. If it has to open the session, that session is short-lived
// and joins fab's own trace rather than starting one of its own: a
// workstream's long-lived session, where its agents live, is a trace of its
// own; housekeeping stays in fab serve's.
func WithHousekeeping(ctx context.Context) context.Context {
	return context.WithValue(ctx, housekeepingKey{}, true)
}

// Housekeeping reports whether ctx is marked WithHousekeeping.
func Housekeeping(ctx context.Context) bool {
	hk, _ := ctx.Value(housekeepingKey{}).(bool)
	return hk
}

// housekeeper is Sessions that can say whether a held session was opened
// for housekeeping.
type housekeeper interface {
	Housekeeping(name string) bool
}

// Housekeeping reports whether name's held session was opened for
// housekeeping (see WithHousekeeping).
func (h *Holder) Housekeeping(name string) bool {
	p := h.get(name)
	return p != nil && p.alive() && p.info.Housekeeping
}

// Holder is the Sessions of detached holder processes (`fab hold`), started
// on first use, restarted if they die, and adopted from an earlier fab by
// Reattach. It never stops a holder but on Release or Close.
type Holder struct {
	Command []string // the session command, default DefaultSessionCommand
	// HoldCommand runs a holder; HoldOptions.HoldArgs follow it. Default:
	// this executable's `hold`.
	HoldCommand []string
	Dir         string // the workspace whose modules the sessions load
	StateDir    string // holders' <name>.json and <name>.log
	// Cloud, if set, says which sessions open on a Dagger Cloud engine
	// instead of with Command.
	Cloud *CloudPlacement
	// StartTimeout bounds how long a holder may take to report its session
	// (loading workspace modules can be slow the first time).
	StartTimeout time.Duration
	// StopTimeout bounds how long a released holder may take to exit before
	// it is killed. Default 20s.
	StopTimeout time.Duration
	// ProbeTimeout bounds how long adopting a holder waits for its session
	// to answer. Default 10s.
	ProbeTimeout time.Duration

	mu    sync.Mutex
	held  map[string]*holderProc
	start map[string]*sync.Mutex
}

// holderProc is a holder process: one this fab started (exited is closed
// when it exits), or one adopted from an earlier fab (exited is nil).
type holderProc struct {
	info   HolderInfo
	client *Client
	exited chan struct{}
}

func (p *holderProc) alive() bool {
	if p.exited != nil {
		select {
		case <-p.exited:
			return false
		default:
			return true
		}
	}
	return holderAlive(p.info.PID, p.info.Name)
}

// lock serializes starts, adoptions and stops of name.
func (h *Holder) lock(name string) func() {
	h.mu.Lock()
	if h.held == nil {
		h.held = map[string]*holderProc{}
		h.start = map[string]*sync.Mutex{}
	}
	l := h.start[name]
	if l == nil {
		l = &sync.Mutex{}
		h.start[name] = l
	}
	h.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (h *Holder) get(name string) *holderProc {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.held[name]
}

func (h *Holder) set(name string, p *holderProc) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p == nil {
		delete(h.held, name)
	} else {
		h.held[name] = p
	}
}

func (h *Holder) Session(ctx context.Context, name string) (*Client, error) {
	unlock := h.lock(name)
	defer unlock()
	cur := h.get(name)
	if cur != nil && !cur.alive() {
		log.Printf("session %s: holder (pid %d) exited; starting another", name, cur.info.PID)
		removeHolderInfo(h.StateDir, name, cur.info.PID)
		h.set(name, nil)
		cur = nil
	}
	// One an earlier fab left running?
	if cur == nil {
		if cur = h.adopt(ctx, name); cur != nil {
			h.set(name, cur)
		}
	}
	if cur != nil && !(cur.info.Housekeeping && !Housekeeping(ctx) && h.Cloud != nil) {
		return cur.client, nil
	}
	// Housekeeping is always local.
	var engine *cloudEngineConfig
	if h.Cloud != nil && !Housekeeping(ctx) {
		var err error
		if engine, err = h.Cloud.engine(ctx, name); err != nil {
			return nil, err
		}
	}
	if cur != nil {
		if engine == nil {
			return cur.client, nil
		}
		// Its own work, but a local housekeeping session is in the way.
		h.stop(cur)
		h.set(name, nil)
	}
	p, err := h.spawn(ctx, name, engine)
	if err != nil {
		return nil, err
	}
	h.set(name, p)
	return p.client, nil
}

// spawn starts a detached holder for name, on a Cloud engine if given one,
// and waits for its json.
func (h *Holder) spawn(ctx context.Context, name string, engine *cloudEngineConfig) (*holderProc, error) {
	argv := h.HoldCommand
	if len(argv) == 0 {
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		argv = []string{exe, "hold"}
	}
	session := h.Command
	if len(session) == 0 {
		session = DefaultSessionCommand
	}
	if err := os.MkdirAll(h.StateDir, 0o755); err != nil {
		return nil, err
	}
	path := holderInfoPath(h.StateDir, name)
	os.Remove(path) // stale: adopt found no live holder behind it
	logPath := filepath.Join(h.StateDir, wsFile(name)+".log")
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	defer logf.Close() // the holder has its own descriptor

	o := HoldOptions{Name: name, StateDir: h.StateDir, Command: session, Housekeeping: Housekeeping(ctx)}
	if engine != nil {
		o.Command, o.EnginePin, o.EngineCLI = nil, engine.Version, engine.CLI
		log.Printf("session %s: opening a Dagger Cloud engine, version %s", name, engine.Version)
	}
	if o.Housekeeping {
		// fab's own trace context, as `dagger api with-session` gave it.
		if tp := os.Getenv("TRACEPARENT"); traceID(tp) != "" {
			o.TraceParent = tp
		}
		log.Printf("session %s: opening a housekeeping session, in fab's trace", name)
	}
	args := append(slices.Clone(argv[1:]), o.HoldArgs()...)
	// Not CommandContext: the holder outlives fab, let alone a request.
	cmd := exec.Command(argv[0], args...)
	cmd.Dir = h.Dir
	cmd.Env = SessionEnv(os.Environ())
	cmd.Stdout, cmd.Stderr = logf, logf
	// Its own process session: a ^C to fab's terminal doesn't reach it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start holder %v: %w", argv, err)
	}
	pid := cmd.Process.Pid
	p := &holderProc{exited: make(chan struct{})}
	go func() {
		cmd.Wait() // reaps it while this fab lives
		close(p.exited)
	}()

	timeout := h.StartTimeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	deadline := time.After(timeout)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if info, err := ReadHolderInfo(h.StateDir, name); err == nil && info.PID == pid && info.Port != 0 {
			p.info, p.client = info, info.Client()
			log.Printf("session %s: holder pid %d holds it at %s", name, pid, p.client.BaseURL)
			return p, nil
		}
		var why error
		select {
		case <-p.exited:
			if info, err := ReadHolderInfo(h.StateDir, name); err == nil && info.PID == pid && info.Error != "" {
				removeHolderInfo(h.StateDir, name, pid)
				return nil, fmt.Errorf("The Cloud engine didn't open: %s (see %s)", info.Error, logPath)
			}
			return nil, fmt.Errorf("session %s: holder exited before reporting its session (see %s)", name, logPath)
		case <-ctx.Done():
			why = ctx.Err()
		case <-deadline:
			why = fmt.Errorf("session %s: no session after %s (see %s)", name, timeout, logPath)
		case <-tick.C:
			continue
		}
		p.info = HolderInfo{Name: name, PID: pid}
		h.stop(p)
		return nil, why
	}
}

// adopt takes over name's holder from an earlier fab, if its json names a
// live holder. A holder that is gone has its json removed; one that is
// alive but whose session is closed or can't be reached is stopped, as is
// one still starting its session (its fab died before it was used, so no
// agent can be in it). One merely slow to answer may hold live agents: it is
// adopted. If ctx ends first, it leaves the holder be.
func (h *Holder) adopt(ctx context.Context, name string) *holderProc {
	if ctx.Err() != nil {
		return nil
	}
	info, err := ReadHolderInfo(h.StateDir, name)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("session %s: %v; dropping it", name, err)
			os.Remove(holderInfoPath(h.StateDir, name))
		}
		return nil
	}
	p := &holderProc{info: info, client: info.Client()}
	if !holderAlive(info.PID, name) {
		log.Printf("session %s: holder pid %d is gone; dropping its session", name, info.PID)
		removeHolderInfo(h.StateDir, name, info.PID)
		return nil
	}
	if info.Port == 0 {
		log.Printf("session %s: holder pid %d was still starting its session when its fab went; stopping it", name, info.PID)
		h.stop(p)
		return nil
	}
	timeout := h.ProbeTimeout
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	qctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Any other answer will do: an error from the engine is an answer too.
	var gqlErr GraphQLErrors
	err = p.client.Query(qctx, `{ version }`, nil, nil)
	switch {
	case ctx.Err() != nil:
		return nil // shutting down: not the holder's fault
	case errors.Is(err, context.DeadlineExceeded):
		log.Printf("session %s: holder pid %d's session hasn't answered in %s; keeping it", name, info.PID, timeout)
	case sessionClosed(err) || err != nil && !errors.As(err, &gqlErr):
		log.Printf("session %s: holder pid %d is alive but its session is gone (%v); stopping it", name, info.PID, err)
		h.stop(p)
		return nil
	}
	log.Printf("session %s: reattached to holder pid %d at %s (held since %s)", name, info.PID, p.client.BaseURL, info.Started.Format(time.RFC3339))
	return p
}

// Reattach adopts every live holder an earlier fab left in StateDir (see
// adopt) and returns their names.
func (h *Holder) Reattach(ctx context.Context) ([]string, error) {
	entries, err := os.ReadDir(h.StateDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		name = wsFromFile(name)
		unlock := h.lock(name)
		if h.get(name) == nil {
			if p := h.adopt(ctx, name); p != nil {
				h.set(name, p)
				names = append(names, name)
			}
		}
		unlock()
		if err := ctx.Err(); err != nil {
			return names, err
		}
	}
	return names, nil
}

// stop tells p's holder to end its session (SIGTERM), kills its process
// group if it lingers, and removes its json.
func (h *Holder) stop(p *holderProc) {
	pid := p.info.PID
	if pid > 0 && p.alive() {
		syscall.Kill(pid, syscall.SIGTERM)
		timeout := h.StopTimeout
		if timeout == 0 {
			timeout = 20 * time.Second
		}
		deadline := time.Now().Add(timeout)
		for p.alive() && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if p.alive() {
			log.Printf("session %s: holder pid %d lingers; killing it", p.info.Name, pid)
			syscall.Kill(-pid, syscall.SIGKILL) // setsid: its group is its pid
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	removeHolderInfo(h.StateDir, p.info.Name, pid)
}

// Release ends name's session: its holder exits and its agents end with
// it. A holder this fab never adopted is stopped too.
func (h *Holder) Release(name string) {
	unlock := h.lock(name)
	defer unlock()
	p := h.get(name)
	h.set(name, nil)
	if p == nil {
		info, err := ReadHolderInfo(h.StateDir, name)
		if err != nil {
			return
		}
		p = &holderProc{info: info}
	}
	h.stop(p)
}

// Held reports whether name's session is held now: started or adopted, not
// released, and its holder still running.
func (h *Holder) Held(name string) bool {
	p := h.get(name)
	return p != nil && p.alive()
}

// HeldSession is name's session if it is held now (see Held), and what its
// holder wrote; it never starts one.
func (h *Holder) HeldSession(name string) (*Client, HolderInfo, bool) {
	p := h.get(name)
	if p == nil || !p.alive() {
		return nil, HolderInfo{}, false
	}
	return p.client, p.info, true
}

// HeldRef is a session held now, as HeldSessions lists it.
type HeldRef struct {
	Name   string
	Client *Client
	Info   HolderInfo
}

// HeldSessions lists the sessions held now, sorted, checking each holder
// is alive once, outside the lock that starts and adopts them.
func (h *Holder) HeldSessions() []HeldRef {
	h.mu.Lock()
	procs := make(map[string]*holderProc, len(h.held))
	for n, p := range h.held {
		procs[n] = p
	}
	h.mu.Unlock()
	var out []HeldRef
	for n, p := range procs {
		if p.alive() {
			out = append(out, HeldRef{Name: n, Client: p.client, Info: p.info})
		}
	}
	slices.SortFunc(out, func(a, b HeldRef) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// HeldNames lists the sessions held now, sorted.
func (h *Holder) HeldNames() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var names []string
	for n, p := range h.held {
		if p.alive() {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names
}

// Close releases every session (`fab serve --stop-holders`).
func (h *Holder) Close() {
	h.mu.Lock()
	names := make([]string, 0, len(h.held))
	for n := range h.held {
		names = append(names, n)
	}
	h.mu.Unlock()
	for _, n := range names {
		h.Release(n)
	}
}

// holderAlive reports whether pid is alive and, where that can be told (by
// /proc or ps), is `fab hold ... name`: a pid reused since must not be
// adopted or signalled.
func holderAlive(pid int, name string) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	args, ok := processArgs(pid)
	if !ok {
		return true // can't tell; the session check decides
	}
	return slices.Contains(args, "hold") && slices.Contains(args, name)
}

// processArgs is pid's command line; ok is false if it can't be read
// (neither /proc nor ps), and args nil if pid is gone or a zombie.
func processArgs(pid int) (args []string, ok bool) {
	if raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil {
		return strings.FieldsFunc(string(raw), func(r rune) bool { return r == 0 }), true
	} else if _, err := os.Stat("/proc/self"); err == nil {
		return nil, true // /proc works; pid is gone
	}
	out, err := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return strings.Fields(string(out)), true
	case errors.As(err, &exit):
		return nil, true // no such process
	default:
		return nil, false
	}
}

// ControlSessions serves the "control" session from Control (the session
// fab itself runs in, `dagger api with-session fab serve`) and every other
// from Sessions.
type ControlSessions struct {
	Control *Client
	Sessions
}

func (s *ControlSessions) Session(ctx context.Context, name string) (*Client, error) {
	if name == "control" && s.Control != nil {
		return s.Control, nil
	}
	return s.Sessions.Session(ctx, name)
}

// Held passes through to Sessions, if it can tell.
func (s *ControlSessions) Held(name string) bool {
	hs, ok := s.Sessions.(heldSessions)
	return ok && hs.Held(name)
}

// Housekeeping passes through to Sessions, if it can tell.
func (s *ControlSessions) Housekeeping(name string) bool {
	hk, ok := s.Sessions.(housekeeper)
	return ok && hk.Housekeeping(name)
}

// HeldSession passes through to Sessions, if it can tell.
func (s *ControlSessions) HeldSession(name string) (*Client, HolderInfo, bool) {
	if hs, ok := s.Sessions.(heldSessioner); ok {
		return hs.HeldSession(name)
	}
	return nil, HolderInfo{}, false
}

// HeldSessions passes through to Sessions, if it can tell.
func (s *ControlSessions) HeldSessions() []HeldRef {
	if hs, ok := s.Sessions.(heldSessionLister); ok {
		return hs.HeldSessions()
	}
	return nil
}

// HeldNames passes through to Sessions, if it can tell.
func (s *ControlSessions) HeldNames() []string {
	if hn, ok := s.Sessions.(heldNamer); ok {
		return hn.HeldNames()
	}
	return nil
}
