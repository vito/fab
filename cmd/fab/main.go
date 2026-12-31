// Command fab is a Dagger-native software factory's runner: it holds an
// engine session per workstream, steps each through the factory module,
// waits on the agents it spawns, and serves the ledger, the engine's session
// index and a web UI over HTTP.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/vito/fab"
)

const usage = `usage:
  fab serve [--listen 127.0.0.1:7070] [--workspace DIR] [--demo]   run the factory and serve HTTP
  fab index [--once] [--interval 30s]   sync the engine's sessions into the index
  fab probe [--same|--restart]          check agents are addressable across sessions (or outlive fab)
  fab hold --state-dir DIR WS [-- CMD...]   hold a workstream's session (serve starts these)
  fab hold                              report this session's port and token, then hold it

fab talks to the engine with plain GraphQL over HTTP, no SDK. serve and index
read DAGGER_SESSION_PORT and DAGGER_SESSION_TOKEN: run them inside a Dagger
session, e.g. ` + "`dagger api with-session fab serve`" + `; that session is the
runner's control session. Each workstream gets its own session, a
` + "`dagger session --silent --load-workspace-modules --prompt-queue`" + ` run in
--workspace (whose dagger.toml must serve the factory module) by a detached
` + "`fab hold`" + ` process that outlives serve: a restarted serve reattaches to it,
and its agents carry on. The ledger and index live in $FAB_HOME/fab.db (default
~/.local/share/fab), reports in $FAB_HOME/reports, and each held session's
port, token and pid in $FAB_HOME/sessions/<ws>.json, beside its log.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// Signals after the first are ignored, not fatal: under `dagger api
	// with-session` a ^C reaches fab twice (from the terminal, and as the
	// CLI's SIGTERM), and the CLI SIGKILLs it after --cleanup-timeout anyway.
	defer stop()

	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "index":
		err = index(ctx, args)
	case "serve":
		err = serve(ctx, args)
	case "probe":
		err = probe(ctx, args)
	case "hold":
		if len(args) == 0 {
			err = hold(ctx)
			break
		}
		var o fab.HoldOptions
		if o, err = fab.ParseHoldArgs(args); err == nil {
			// Detached, no terminal: nothing should hang it up.
			signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)
			err = fab.RunHold(ctx, o)
		}
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "fab: unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fab:", err)
		os.Exit(1)
	}
}

func index(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("index", flag.ExitOnError)
	once := fs.Bool("once", false, "sync once, print a summary, and exit")
	interval := fs.Duration("interval", 30*time.Second, "time between syncs")
	fs.Parse(args)

	client, err := fab.ClientFromEnv()
	if err != nil {
		return err
	}
	home, err := fabHome()
	if err != nil {
		return err
	}
	st, err := fab.OpenStore(filepath.Join(home, "fab.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	if *once {
		res, err := syncIndex(ctx, client, st)
		if err != nil {
			return err
		}
		fmt.Println(res)
		return nil
	}
	return every(ctx, *interval, func() {
		if res, err := syncIndex(ctx, client, st); err != nil {
			log.Printf("sync: %v", err)
		} else {
			log.Print(res)
		}
	})
}

func serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:7070", "address to serve HTTP on (unauthenticated)")
	interval := fs.Duration("interval", 30*time.Second, "time between session index syncs")
	workspace := fs.String("workspace", ".", "directory the workstream sessions start in; its dagger.toml serves the factory module")
	sessionCmd := fs.String("session-cmd", strings.Join(fab.DefaultSessionCommand, " "), "command that opens a workstream session and prints its port and token")
	module := fs.String("module", "factory", "the factory module's top-level field")
	var hosts stringList
	fs.Var(&hosts, "host", "another hostname fab answers to, e.g. a tailnet name (repeatable); localhost, IP literals and the --listen host always are")
	notesTunnel := fs.Bool("notes", true, "pass the factory factory(fab:), a tunnel to this server, so builders get notes tools (needs a factory that takes fab)")
	tick := fs.Duration("tick", 10*time.Minute, "tick idle active workstreams this often, so the factory re-checks them (0: never, but deliver still ticks per --tick-deliver)")
	tickDeliver := fs.Duration("tick-deliver", 2*time.Minute, "tick workstreams in deliver this often, to see whether their pull requests merged (0: as --tick)")
	ghCmd := fs.String("gh", "gh", "the host's gh, whose login work on GitHub and chiefs use. It also reads delivered pull requests between merge polls, so a poll that finds them all still open opens no workstream session (empty: every poll steps the factory, which needs a githubToken setting of its own)")
	demoMergeAfter := fs.Duration("demo-merge-after", 30*time.Second, "how long after a demo pull request opens the demo owner merges it")
	demo := fs.Bool("demo", false, "use a built-in demo factory and fake agents instead of the engine")
	demoSettle := fs.Duration("demo-settle", 20*time.Second, "how long demo agents run")
	demoHold := fs.Bool("demo-hold", false, "demo agents run until POST /v1/demo settles them or lets time pass (for tests)")
	demoNoToken := fs.Bool("demo-no-token", false, "demo delivery fails as it does when gh isn't logged in")
	demoPrompts := fs.Bool("demo-prompts", true, "the demo starts with a workstream whose session has a prompt of every type waiting (if fab.db has no prompts yet)")
	demoScopes := fs.Bool("demo-scopes", true, "the demo starts with scopes to look at: workstreams at paths, decisions above them, blocking questions and cross-scope blockedBy (if fab.db has no note at \"fab\" yet)")
	config := fs.String("config", "", "fab's settings, with its [[prompts.rules]] (default $FAB_HOME/fab.toml, or fab-demo.toml with --demo; written with the default rules whenever missing)")
	prune := fs.Bool("prune-note-files", false, "remove orphan private note files before serving (back up fab.db and blobs together first)")
	stopHolders := fs.Bool("stop-holders", false, "on shutdown, end every workstream session (their agents end with them) instead of leaving them for the next serve to reattach to")
	grace := fs.Duration("grace", 8*time.Second, "on shutdown, how long steps in flight may take to finish (under `dagger api with-session`, keep it below its --cleanup-timeout, 10s by default, after which it kills fab)")
	fs.Parse(args)

	home, err := fabHome()
	if err != nil {
		return err
	}
	// One serve per $FAB_HOME. Wait before binding too: the previous
	// serve needs the listener for callbacks during its step grace.
	lock, err := lockHome(ctx, home)
	if err != nil || lock == nil {
		return err
	}
	defer lock.Close()
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	st, err := fab.OpenStore(filepath.Join(home, "fab.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	if *prune {
		if err := st.PruneNoteFiles(); err != nil {
			return fmt.Errorf("prune note files: %w", err)
		}
	}

	control, envErr := fab.ClientFromEnv()
	if envErr != nil && !*demo {
		return envErr
	}
	if control != nil {
		// Keep serving what is indexed even if the engine is unreachable.
		go every(ctx, *interval, func() {
			if res, err := syncIndex(ctx, control, st); err != nil {
				log.Printf("sync: %v", err)
			} else {
				log.Print(res)
			}
		})
	}

	r := &fab.Runner{Store: st, ReportsDir: filepath.Join(home, "reports"), AttachmentsDir: filepath.Join(home, "attachments"),
		SessionsDir: filepath.Join(home, "sessions"), TickInterval: *tick, DeliverTickInterval: *tickDeliver}
	if *config == "" {
		*config = filepath.Join(home, "fab.toml")
		if *demo {
			// A rule written from a demo card must not allow anything
			// for a real serve on this $FAB_HOME.
			*config = filepath.Join(home, "fab-demo.toml")
		}
	}
	r.Rules = &fab.PromptRules{Path: *config}
	if err := r.Rules.WriteDefault(); err != nil {
		return err
	}
	if rules, err := r.Rules.Rules(); err != nil {
		log.Printf("%v: no prompt is answered by a rule until it is fixed", err)
	} else {
		log.Printf("%d prompt rules in %s", len(rules), *config)
	}
	var holder *fab.Holder
	if *demo {
		fab.UseDemoModels()
		r.Demo = &fab.DemoClock{}
		r.Demo.Hold(*demoHold)
		agents := &fab.DemoAgents{Settle: *demoSettle, Clock: r.Demo}
		r.Factory = fab.DemoFactory{NoToken: *demoNoToken, MergeAfter: *demoMergeAfter, Reporter: true, Agents: agents}
		r.Agents = agents
		r.Chief = fab.DemoChief{Settle: *demoSettle, Runner: r, Clock: r.Demo}
		// No engine sessions, but released like real ones: the agents of a
		// done workstream show RELEASED, with their transcripts kept.
		r.Sessions = fab.NoSessions{}
		r.Prompts = fab.DemoPrompts{}
		// Its pull requests and branches, as if pushed and opened.
		r.Forges = []fab.Forge{&fab.DemoGitHub{Store: st, SignedOut: *demoNoToken}}
		// Beside a real serve's account on this $FAB_HOME, never in its place.
		if r.Tangled, err = fab.DemoAccount(filepath.Join(home, "tangled-demo")); err != nil {
			return err
		}
	} else {
		dir, err := filepath.Abs(*workspace)
		if err != nil {
			return err
		}
		holder = &fab.Holder{
			Command:  strings.Fields(*sessionCmd),
			Dir:      dir,
			StateDir: filepath.Join(home, "sessions"),
			Cloud:    &fab.CloudPlacement{Store: st, Rules: r.Rules},
		}
		// Sessions an earlier serve left held: their agents are still
		// live, and the waits on them resume from the ledger in Start.
		adopted, err := holder.Reattach(ctx)
		if ctx.Err() != nil {
			return nil // told to stop while reattaching: leave the holders be
		}
		if err != nil {
			return err
		}
		if len(adopted) > 0 {
			log.Printf("reattached to %d held sessions: %s", len(adopted), strings.Join(adopted, ", "))
		}
		sessions := &fab.ControlSessions{Control: control, Sessions: holder}
		r.Sessions = sessions
		r.Tangled = &fab.TangledAccount{Dir: filepath.Join(home, "tangled")}
		ef := &fab.EngineFactory{Sessions: sessions, Module: *module, Tangled: r.Tangled}
		// Builders reach fab's notes API through a Host.service tunnel.
		if host, port, err := net.SplitHostPort(*listen); err == nil && *notesTunnel {
			ef.FabPort, _ = strconv.Atoi(port)
			if host != "" && host != "0.0.0.0" && host != "::" {
				ef.FabHost = host
			}
		}
		// The tunnel is for new turns. Existing holders still need
		// observation, owner controls and cleanup without it.
		r.Chief = fab.EngineChief{Factory: ef, Store: st}
		r.Factory = ef
		r.Agents = &fab.EngineAgents{Sessions: sessions, Store: st}
		r.Forges = []fab.Forge{fab.Tangled{DID: st.TangledDID}}
		if gh := strings.Fields(*ghCmd); len(gh) > 0 {
			ef.GitHub = &fab.GitHub{Command: gh}
			r.Forges = append(r.Forges, *ef.GitHub)
		}
		// Links to Dagger Cloud: fab.toml's [cloud], else as the CLI's.
		r.Cloud = &fab.CloudConfig{Path: *config}
		r.ControlTrace = control.Self
		if l := r.Cloud.Links(); l.Org != "" {
			log.Printf("linking to Dagger Cloud at %s/%s (fab serve's own trace: %s)", l.URL, l.Org, l.Trace(control.Self, ""))
		} else {
			log.Print("no Dagger Cloud org (dagger login, or [cloud] org in fab.toml): no links to traces until a session names one")
		}
	}
	if err := r.Start(ctx); err != nil {
		return err
	}
	if *demo && *demoScopes {
		if err := fab.SeedDemoScopes(ctx, r); err != nil {
			return fmt.Errorf("seed demo scopes: %w", err)
		}
	}
	if *demo && *demoPrompts {
		if err := fab.SeedDemoPrompts(ctx, r); err != nil {
			return fmt.Errorf("seed demo prompts: %w", err)
		}
	}

	if host, _, err := net.SplitHostPort(*listen); err == nil && host != "" {
		hosts = append(hosts, host)
	}
	srv := &http.Server{Addr: *listen, Handler: fab.AllowHosts(fab.Handler(st, r), hosts)}
	cancelled, err := serveHTTP(ctx, srv, ln, r, *grace)
	if err != nil {
		return err
	}
	if holder != nil {
		if *stopHolders {
			log.Print("--stop-holders: ending every workstream session")
			holder.Close()
			return nil
		}
		// Losing a waiter isn't losing its dispatch. Use the same durable
		// retirement test as startup, after Stop (a step may have committed
		// during cancellation). If the read fails leave cleanup to startup.
		interrupted, err := st.InterruptedSteps(context.WithoutCancel(ctx))
		if err != nil {
			return err
		}
		for _, ws := range cancelled {
			if !slices.Contains(interrupted, ws) {
				continue
			}
			log.Printf("%s: its step was cancelled: ending its session", ws)
			holder.Release(ws)
		}
		if held := holder.HeldNames(); len(held) > 0 {
			log.Printf("leaving %d workstream sessions held for the next serve: %s", len(held), strings.Join(held, ", "))
		}
	}
	return nil
}

// Keep the callback listener up until in-flight steps finish or are
// cancelled. Closing it first can turn a registration into a failed gate,
// especially in a holder still running a factory without transport retries.
func serveHTTP(ctx context.Context, srv *http.Server, ln net.Listener, r *fab.Runner, grace time.Duration) ([]string, error) {
	log.Printf("serving on http://%s", ln.Addr())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return nil, err
	case <-ctx.Done():
	}
	log.Printf("shutting down: steps in flight have %s to finish", grace)
	cancelled := r.Stop(grace)
	// Bound the remaining drain (including long-lived event streams)
	// within the CLI's default cleanup window.
	shutdown, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		srv.Close()
	}
	return cancelled, nil
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// probe opens two sessions (or uses fab's own twice, with --same), spawns an
// agent in one and addresses it from the other.
func probe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	same := fs.Bool("same", false, "use this process's session (DAGGER_SESSION_PORT) as both A and B: a same-session baseline")
	sessionCmd := fs.String("session-cmd", "dagger session", "command that opens a session and prints its port and token")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	factory := fs.Bool("factory", false, "instead, open a workstream session as `fab serve` does, in this directory, and call factory { machine } and { preflight } in it")
	restart := fs.Bool("restart", false, "instead, check a held session survives its fab: a child fab holds a session (`fab hold`, in $FAB_HOME/sessions), spawns an agent there and exits; this one reattaches, addresses the agent from a new session, then releases it")
	restartStart := fs.Bool("restart-start", false, "the child half of --restart")
	spawn := fs.Bool("spawn", false, "instead, open a workstream session as `fab serve` does, in this directory, with a recorded model (a recording/ default_model in a dagger config of its own), and have factory { step } spawn a real builder that loads its tools and calls writeNote and openPullRequest; refuses where a *_MODEL variable would win")
	leasedPush := fs.Bool("leased-push", false, "instead, open a prompt-queued session in this directory and exercise real Dagger GitRef.push leased delivery (fast-forward, stale lease rejection, non-FF refusal, rebase force-with-lease) against a local Git HTTP fixture")
	prompts := fs.Bool("prompts", false, "instead, check the prompt queue end to end: hold a `dagger session --prompt-queue` as fab hold does, follow its queue with a runner, ask Query.prompt questions through its port, and answer and cancel them through fab")
	fs.Parse(args)

	if *factory {
		return probeFactory(ctx)
	}
	if *spawn {
		return probeSpawn(ctx)
	}
	if *leasedPush {
		return probeLeasedPush(ctx)
	}
	if *prompts {
		return probePrompts(ctx)
	}
	if *restart || *restartStart {
		return probeRestart(ctx, *sessionCmd, *restartStart)
	}

	var a, b *fab.Client
	if *same {
		c, err := fab.ClientFromEnv()
		if err != nil {
			return err
		}
		a, b = c, c
	} else {
		argv := strings.Fields(*sessionCmd)
		var wg sync.WaitGroup
		var ha, hb *fab.Held
		var ea, eb error
		wg.Add(2)
		go func() { defer wg.Done(); ha, ea = fab.HoldSession(ctx, "probe-a", argv, "", "") }()
		go func() { defer wg.Done(); hb, eb = fab.HoldSession(ctx, "probe-b", argv, "", "") }()
		wg.Wait()
		for _, h := range []*fab.Held{ha, hb} {
			if h != nil {
				defer h.Close()
			}
		}
		if err := errors.Join(ea, eb); err != nil {
			return err
		}
		a, b = ha.Client, hb.Client
		fmt.Printf("session A at %s, session B at %s\n", a.BaseURL, b.BaseURL)
	}
	rep, err := fab.Probe(ctx, a, b)
	if *asJSON {
		json.NewEncoder(os.Stdout).Encode(rep)
	} else {
		fmt.Print(rep)
	}
	return err
}

// probeFactory checks the session holder's view of the factory: a session
// opened with DefaultSessionCommand in the current directory serves the
// factory module, its machine parses, and preflight runs on a sample state.
func probeFactory(ctx context.Context) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	held, argv, _, err := fab.HoldSessionQueued(ctx, "probe-factory", fab.DefaultSessionCommand, dir, "")
	if err != nil {
		return err
	}
	defer held.Close()
	fmt.Printf("held %v in %s at %s\n", argv, dir, held.Client.BaseURL)
	f := &fab.EngineFactory{Sessions: single{held.Client}, GitHub: &fab.GitHub{}}
	m, err := f.Machine(ctx, "probe")
	if err != nil {
		return err
	}
	edges := 0
	for _, tos := range m.Next {
		edges += len(tos)
	}
	fmt.Printf("✔ factory { machine }: %d phases %v, %d transitions\n", len(m.Phases), m.Phases, edges)
	state, _ := json.Marshal(map[string]any{"schema": 1, "workstream": map[string]any{
		"id": "probe", "title": "probe", "repo": "vito/fab", "base": "main", "phase": "intake"}})
	pf, err := f.Preflight(ctx, "probe", fab.State(state))
	if err != nil {
		fmt.Printf("✘ factory { preflight }: %v\n", err)
		return err
	}
	fmt.Printf("✔ factory { preflight }: %s\n", pf)

	// One step as the runner takes it, but with canned observations (no
	// spawn): the result must parse and pass the runner's validation.
	var data map[string]map[string]string
	if err := held.Client.Query(ctx, `query($s: String!, $e: String!, $o: String!) { factory { step(state: $s, event: $e, observed: $o) } }`,
		map[string]any{"s": string(state), "e": `{"kind":"created"}`, "o": `{"spawned":"probe-builder"}`}, &data); err != nil {
		return fmt.Errorf("factory { step(observed:) }: %w", err)
	}
	raw := data["factory"]["step"]
	var res fab.StepResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return fmt.Errorf("step result: %w", err)
	}
	if err := fab.Validate(fab.State(state), res, m); err != nil {
		return fmt.Errorf("step result refused: %w\n%s", err, raw)
	}
	fmt.Printf("✔ factory { step(created, observed) }: %v, waits %v, again %v\n", res.Transitions, res.Waits, res.Again)

	// The fab tunnel the runner passes step: a Host.service ID the factory
	// constructor takes (lazy: nothing needs to listen for this).
	var tun struct{ Host struct{ Service struct{ ID string } } }
	if err := held.Client.Query(ctx, `{ host { service(host: "localhost", ports: [{frontend: 7070, backend: 7070}]) { id } } }`, nil, &tun); err != nil {
		return fmt.Errorf("host { service }: %w", err)
	}
	var withFab map[string]map[string]string
	if err := held.Client.Query(ctx, `query($fab: ID!) { factory(fab: $fab) { machine } }`, map[string]any{"fab": tun.Host.Service.ID}, &withFab); err != nil {
		return fmt.Errorf("factory(fab:): %w", err)
	}
	fmt.Println("✔ factory(fab: <host service>) { machine }")
	return nil
}

// probeRestart checks the holder's promise: a workstream session, and the
// agents in it, outlive the fab that started its holder. As child, it holds
// a session, spawns an idle agent in it, prints the agent's handle and
// exits, leaving the holder running. As parent, it runs that child, then
// reattaches as a restarted `fab serve` does and checks the agent is still
// there from a new session, then releases the session.
func probeRestart(ctx context.Context, sessionCmd string, child bool) error {
	const name = "probe-restart"
	home, err := fabHome()
	if err != nil {
		return err
	}
	newHolder := func() *fab.Holder {
		return &fab.Holder{Command: strings.Fields(sessionCmd), StateDir: filepath.Join(home, "sessions")}
	}
	if child {
		c, err := newHolder().Session(ctx, name)
		if err != nil {
			return err
		}
		h, err := fab.SpawnIdle(ctx, c)
		if err != nil {
			return err
		}
		fmt.Println(h)
		return nil // and leave the holder be
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, exe, "probe", "--restart-start", "--session-cmd", sessionCmd)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("first fab: %w", err)
	}
	handle := strings.TrimSpace(string(out))
	info, err := fab.ReadHolderInfo(filepath.Join(home, "sessions"), name)
	if err != nil {
		return err
	}
	fmt.Printf("✔ first fab (pid %d) exited; holder pid %d holds %s at port %d, agent %s spawned there\n", cmd.Process.Pid, info.PID, name, info.Port, handle)

	holder := newHolder()
	adopted, err := holder.Reattach(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(adopted, name) {
		return fmt.Errorf("✘ reattached %v, not %s", adopted, name)
	}
	fmt.Printf("✔ reattached: %v\n", adopted)

	// A new control session, as the restarted serve's own.
	control, err := fab.HoldSession(ctx, "probe-control", strings.Fields(sessionCmd), "", "")
	if err != nil {
		return err
	}
	defer control.Close()
	agents := &fab.EngineAgents{Sessions: single{control.Client}}
	state, err := agents.State(ctx, handle)
	if err != nil || state != "IDLE" {
		holder.Release(name)
		return fmt.Errorf("✘ agent %s from a new session: %q, %v", handle, state, err)
	}
	fmt.Printf("✔ agent %s is %s, seen from a new session\n", handle, state)
	if err := control.Client.Query(ctx, `query($h: String!) { agent(handle: $h) { wait } }`, map[string]any{"h": handle}, nil); err != nil {
		holder.Release(name)
		return fmt.Errorf("✘ wait on %s: %w", handle, err)
	}
	fmt.Printf("✔ wait on %s resumed and returned\n", handle)

	holder.Release(name)
	if _, err := fab.ReadHolderInfo(filepath.Join(home, "sessions"), name); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("✘ %s.json after release: %v", name, err)
	}
	if holder.Held(name) {
		return fmt.Errorf("✘ holder alive after release")
	}
	fmt.Printf("✔ released: holder pid %d gone, %s.json removed\n", info.PID, name)
	// Observed, not asserted: the agent ended with its session.
	if state, err := agents.State(ctx, handle); err != nil {
		fmt.Printf("✔ after release, agent lookup fails: %v\n", err)
	} else {
		fmt.Printf("· after release, agent is %s\n", state)
	}
	return nil
}

// probePrompts checks fab's side of the prompt queue against a real
// engine: a session held as `fab hold` holds it, followed by a runner as
// `fab serve` follows it, with questions asked through its port (as a
// module's or agent's would be) answered, refused and canceled through the
// runner.
func probePrompts(ctx context.Context) error {
	const ws = "probe-prompts"
	held, argv, why, err := fab.HoldSessionQueued(ctx, ws, []string{"dagger", "session", fab.PromptQueueFlag}, "", "")
	if err != nil {
		return err
	}
	defer held.Close()
	if why != "" {
		return fmt.Errorf("✘ %s", why)
	}
	fmt.Printf("✔ held %v at %s\n", argv, held.Client.BaseURL)
	if _, err := held.Client.Prompts(ctx); err != nil {
		return fmt.Errorf("✘ GET /v1/prompts: %w", err)
	}
	fmt.Println("✔ GET /v1/prompts: the session's prompts are queued")

	dir, err := os.MkdirTemp("", "fab-probe-prompts")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	st, err := fab.OpenStore(filepath.Join(dir, "fab.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sessions := heldOne{name: ws, c: held.Client, info: fab.HolderInfo{Name: ws, PromptQueue: fab.PromptQueueQueued}}
	r := &fab.Runner{Store: st, Sessions: sessions, PollInterval: -1, PromptSyncInterval: 200 * time.Millisecond}
	if err := r.Start(rctx); err != nil {
		return err
	}
	await := func(what string, cond func([]fab.PromptRecord) (fab.PromptRecord, bool), resolved bool) (fab.PromptRecord, error) {
		deadline := time.Now().Add(2 * time.Minute)
		for time.Now().Before(deadline) {
			ps, err := st.Prompts(ctx, fab.PromptQuery{WS: ws, Pending: !resolved, Resolved: resolved})
			if err == nil {
				if p, ok := cond(ps); ok {
					return p, nil
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		return fab.PromptRecord{}, fmt.Errorf("✘ timed out waiting for %s", what)
	}
	byMessage := func(msg string) func([]fab.PromptRecord) (fab.PromptRecord, bool) {
		return func(ps []fab.PromptRecord) (fab.PromptRecord, bool) {
			for _, p := range ps {
				if p.Message == msg {
					return p, true
				}
			}
			return fab.PromptRecord{}, false
		}
	}
	ask := func(ctx context.Context, q string, dest any) chan error {
		done := make(chan error, 1)
		go func() { done <- held.Client.Query(ctx, q, nil, dest) }()
		return done
	}

	// A choice, with notes: a bad answer is refused (it stays pending),
	// then answered.
	var choice struct {
		Prompt struct {
			WithChoice struct {
				WithChoice struct {
					Choice struct{ Choice, Notes string }
				}
			}
		}
	}
	asked := ask(ctx, `{ prompt(message: "Which database?") { withChoice(id: "pg", label: "Postgres") {
		withChoice(id: "sqlite", label: "SQLite", recommended: true) { choice(allowNotes: true) { choice notes } } } } }`, &choice)
	p, err := await("the choice prompt", byMessage("Which database?"), false)
	if err != nil {
		return err
	}
	fmt.Printf("✔ recorded %s prompt %s (%d choices, recommended %s) via the queue's events\n", p.Type, p.ID, len(p.Choice.Choices), p.Choice.Recommended)
	if _, err := r.AnswerPrompt(ctx, ws, p.ID, fab.PromptAnswer{Choice: &fab.ChoiceAnswer{ID: "mysql"}}); !errors.Is(err, fab.ErrBadAnswer) {
		return fmt.Errorf("✘ a choice not offered: %v", err)
	}
	rec, err := r.AnswerPrompt(ctx, ws, p.ID, fab.PromptAnswer{Choice: &fab.ChoiceAnswer{ID: "pg", Notes: "we run it"}})
	if err != nil {
		return fmt.Errorf("✘ answer: %w", err)
	}
	if err := <-asked; err != nil {
		return fmt.Errorf("✘ the asker: %w", err)
	}
	if got := choice.Prompt.WithChoice.WithChoice.Choice; got.Choice != "pg" || got.Notes != "we run it" {
		return fmt.Errorf("✘ the asker got %+v", got)
	}
	fmt.Printf("✔ answered through fab (%s: %q); the asker got %q with notes %q\n", rec.Resolution, rec.Answer, "pg", "we run it")
	if _, err := r.AnswerPrompt(ctx, ws, p.ID, fab.PromptAnswer{Choice: &fab.ChoiceAnswer{ID: "sqlite"}}); !errors.Is(err, fab.ErrPromptResolved) {
		return fmt.Errorf("✘ answering again: %v", err)
	}
	fmt.Println("✔ answering again is refused: it is no longer pending")

	// A secret: sent, and recorded as "(secret)" only.
	var secret struct {
		Prompt struct{ Secret struct{ Plaintext string } }
	}
	asked = ask(ctx, `{ prompt(message: "Token?") { secret { plaintext } } }`, &secret)
	if p, err = await("the secret prompt", byMessage("Token?"), false); err != nil {
		return err
	}
	if rec, err = r.AnswerPrompt(ctx, ws, p.ID, fab.PromptAnswer{Secret: ptr("probe-secret")}); err != nil || rec.Answer != "(secret)" {
		return fmt.Errorf("✘ secret: %+v, %v", rec, err)
	}
	if err := <-asked; err != nil {
		return fmt.Errorf("✘ the secret's asker: %w", err)
	}
	if secret.Prompt.Secret.Plaintext != "probe-secret" {
		return fmt.Errorf("✘ the secret's asker got another secret")
	}
	fmt.Println("✔ secret answered: the asker got it; fab recorded it as (secret)")

	// A yes/no whose asker gives up: canceled, and so recorded.
	actx, stop := context.WithCancel(ctx)
	asked = ask(actx, `{ prompt(message: "Proceed?") { boolean(default: false) } }`, nil)
	if p, err = await("the boolean prompt", byMessage("Proceed?"), false); err != nil {
		return err
	}
	stop()
	<-asked
	if p, err = await("the boolean prompt canceled", byMessage("Proceed?"), true); err != nil {
		return err
	}
	fmt.Printf("✔ its asker gave up: the prompt was %s (%s)\n", p.Resolution, p.Why)

	feed, _ := st.Feed(ctx, ws, 0, 100)
	n := 0
	for _, f := range feed {
		if strings.HasPrefix(f.Type, "prompt.") {
			n++
			if strings.Contains(string(f.Data), "probe-secret") {
				return fmt.Errorf("✘ the secret is in the feed: %s", f.Data)
			}
		}
	}
	fmt.Printf("✔ %d prompt entries in the feed, no secret among them\n", n)
	return nil
}

func ptr[T any](v T) *T { return &v }

// heldOne is Sessions holding one session, whose prompt queue a runner
// follows.
type heldOne struct {
	name string
	c    *fab.Client
	info fab.HolderInfo
}

func (h heldOne) Session(context.Context, string) (*fab.Client, error) { return h.c, nil }
func (h heldOne) Release(string)                                        {}
func (h heldOne) HeldSessions() []fab.HeldRef {
	return []fab.HeldRef{{Name: h.name, Client: h.c, Info: h.info}}
}
func (h heldOne) HeldSession(name string) (*fab.Client, fab.HolderInfo, bool) {
	return h.c, h.info, name == h.name
}

// single is Sessions with one session for every name.
type single struct{ c *fab.Client }

func (s single) Session(context.Context, string) (*fab.Client, error) { return s.c, nil }
func (s single) Release(string)                                        {}

// hold reports the session fab runs in, as `dagger session` does, and holds
// it until stdin closes: `dagger api with-session fab hold` is a session
// child for the holder.
func hold(ctx context.Context) error {
	c, err := fab.ClientFromEnv()
	if err != nil {
		return err
	}
	var port int
	fmt.Sscanf(strings.TrimPrefix(c.BaseURL, "http://127.0.0.1:"), "%d", &port)
	if err := json.NewEncoder(os.Stdout).Encode(fab.SessionParams{Port: port, SessionToken: c.Token}); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		io.Copy(io.Discard, os.Stdin)
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return nil
}

// lockHome takes $FAB_HOME/serve.lock for this process's life (the caller
// closes it), waiting while another serve holds it. It returns nil, nil if
// ctx ends first.
func lockHome(ctx context.Context, home string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(home, "serve.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	for waited := false; ; waited = true {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", f.Name(), err)
		}
		if !waited {
			log.Printf("another fab serve is using %s; waiting for it to exit", home)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, nil
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func fabHome() (string, error) {
	home := os.Getenv("FAB_HOME")
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("FAB_HOME not set and no home directory: %w", err)
		}
		home = filepath.Join(dir, ".local", "share", "fab")
	}
	return home, os.MkdirAll(home, 0o755)
}

// sync records one complete listing. A failed listing changes nothing, so
// an unreachable engine never marks sessions gone.
func syncIndex(ctx context.Context, client *fab.Client, st *fab.Store) (fab.SyncResult, error) {
	archives, err := client.Archives(ctx)
	if err != nil {
		return fab.SyncResult{}, err
	}
	res, err := st.Sync(ctx, archives, client.Self, time.Now())
	if err != nil {
		return res, err
	}
	// Workstream sessions whose engine couldn't name their trace (no Cloud
	// org) are found by their archives, once listed.
	if n, err := st.FillSessionTraces(ctx); err != nil {
		log.Printf("sync: name workstream sessions' traces: %v", err)
	} else if n > 0 {
		log.Printf("sync: named the traces of %d workstream sessions from their archives", n)
	}
	return res, nil
}

// every runs f now and then every interval until ctx is done.
func every(ctx context.Context, interval time.Duration, f func()) error {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		f()
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
