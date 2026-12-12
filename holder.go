package fab

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// Scaffold: session holder. One engine session per active workstream, plus
// one control session for the runner itself, each held open by a child
// process speaking the SDK session protocol: it prints
// {"port":N,"session_token":"..."} on stdout and lives until its stdin
// closes. `dagger session` does exactly that; `dagger api with-session fab
// hold` does too. Upstream, a headless agent host (`dagger agent serve`)
// would replace this.

// SessionParams is the first line a session child prints.
type SessionParams struct {
	Port         int    `json:"port"`
	SessionToken string `json:"session_token"`
}

// DefaultSessionCommand opens a session with the workspace's modules
// (dagger.toml in the holder's directory) served at the top level, so
// `factory { step }` is a plain query.
var DefaultSessionCommand = []string{"dagger", "session", "--load-workspace-modules"}

// Held is one live session child.
type Held struct {
	Name   string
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
// The child's stderr (its progress output) goes to logPath, if set.
func HoldSession(ctx context.Context, name string, argv []string, dir, logPath string) (*Held, error) {
	if len(argv) == 0 {
		return nil, errors.New("empty session command")
	}
	// Not CommandContext: the session must outlive the request that opened it.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	// A nested DAGGER_SESSION_PORT would make the child join fab's own
	// session instead of opening a new one.
	cmd.Env = withoutEnv(os.Environ(), "DAGGER_SESSION_PORT", "DAGGER_SESSION_TOKEN")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if logPath != "" {
		if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, err
		}
		defer f.Close() // the child holds its own descriptor
		cmd.Stderr = f
	} else {
		cmd.Stderr = os.Stderr
		logPath = "its stderr above"
	}
	if err := cmd.Start(); err != nil {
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
		close(h.exited)
	}()

	select {
	case line, ok := <-lines:
		if !ok {
			<-h.exited
			return nil, fmt.Errorf("session %s: %v exited before reporting its session: %v (see %s)", name, argv, h.err, logPath)
		}
		var p SessionParams
		if err := json.Unmarshal([]byte(line), &p); err != nil || p.Port == 0 {
			h.Close()
			return nil, fmt.Errorf("session %s: unexpected first line %q", name, truncate(line, 200))
		}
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

func withoutEnv(env []string, names ...string) []string {
	out := env[:0:0]
outer:
	for _, kv := range env {
		for _, n := range names {
			if len(kv) > len(n) && kv[:len(n)+1] == n+"=" {
				continue outer
			}
		}
		out = append(out, kv)
	}
	return out
}

// Sessions gives the runner engine sessions by name: one per workstream, and
// "control" for the runner's own watchers.
type Sessions interface {
	Session(ctx context.Context, name string) (*Client, error)
	Release(name string)
}

// Holder is the Sessions of real child processes, started on first use and
// restarted if they die.
type Holder struct {
	Command []string // default DefaultSessionCommand
	Dir     string   // the workspace whose modules the sessions load
	LogDir  string   // per-session stderr logs, if set
	// StartTimeout bounds how long a child may take to report its session
	// (loading workspace modules can be slow the first time).
	StartTimeout time.Duration

	mu    sync.Mutex
	held  map[string]*Held
	start map[string]*sync.Mutex
}

func (h *Holder) Session(ctx context.Context, name string) (*Client, error) {
	h.mu.Lock()
	if h.held == nil {
		h.held = map[string]*Held{}
		h.start = map[string]*sync.Mutex{}
	}
	lock := h.start[name]
	if lock == nil {
		lock = &sync.Mutex{}
		h.start[name] = lock
	}
	h.mu.Unlock()

	// One start at a time per name.
	lock.Lock()
	defer lock.Unlock()
	h.mu.Lock()
	cur := h.held[name]
	h.mu.Unlock()
	if cur != nil {
		select {
		case <-cur.Done():
			log.Printf("session %s: child exited (%v); restarting", name, cur.err)
		default:
			return cur.Client, nil
		}
	}

	argv := h.Command
	if len(argv) == 0 {
		argv = DefaultSessionCommand
	}
	timeout := h.StartTimeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	startCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	logPath := ""
	if h.LogDir != "" {
		logPath = filepath.Join(h.LogDir, name+".log")
	}
	held, err := HoldSession(startCtx, name, argv, h.Dir, logPath)
	if err != nil {
		return nil, err
	}
	log.Printf("session %s: held at %s", name, held.Client.BaseURL)
	// Best effort: name the session's archive after the workstream.
	if err := held.Client.Query(ctx, `query($t: String!) { setSessionTitle(title: $t) }`,
		map[string]any{"t": "fab: " + name}, nil); err != nil {
		log.Printf("session %s: setSessionTitle: %v", name, err)
	}
	h.mu.Lock()
	h.held[name] = held
	h.mu.Unlock()
	return held.Client, nil
}

// Release ends a held session. Its agents end with it.
func (h *Holder) Release(name string) {
	h.mu.Lock()
	held := h.held[name]
	delete(h.held, name)
	h.mu.Unlock()
	if held != nil {
		held.Close()
	}
}

// Held reports whether name's session is held now: started, not released,
// and its child still running.
func (h *Holder) Held(name string) bool {
	h.mu.Lock()
	held := h.held[name]
	h.mu.Unlock()
	if held == nil {
		return false
	}
	select {
	case <-held.Done():
		return false
	default:
		return true
	}
}

// Close releases every session.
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
