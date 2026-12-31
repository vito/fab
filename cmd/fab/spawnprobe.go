package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vito/fab"
)

// probeSpawn checks the factory's real spawn path, model-free: in a
// workstream session opened as `fab serve` opens one (in this directory),
// a `created` step spawns a builder through the factory's own effects, with
// every tool it composes, and the builder runs against a recorded model.
//
// Twice, since the factory's builder task is the replay's first message: a
// session whose model is an empty recording spawns a builder, which loads
// its tools and then fails for want of a reply; its conversation so far,
// plus writeNote, openPullRequest and a final reply, is the recording a
// second workstream names as its Build model (state.workstream.models.build), in a session
// whose default is still the empty one. Only the workstream's model calls
// the real tools. Check the note in the ledger and a scoped tool refusal.
func probeSpawn(ctx context.Context) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	state, _ := json.Marshal(map[string]any{"schema": 1, "workstream": map[string]any{
		"id": spawnWS, "title": "Spawn probe", "repo": "vito/fab", "base": "main",
		"brief": "Nothing to do: fab probe --spawn checks that a builder spawns.", "phase": "intake"}})
	port, store, stop, err := serveProbeFab(ctx)
	if err != nil {
		return err
	}
	defer stop()

	// 1. An empty recording: the builder loads its tools, then fails.
	empty := "recording/" + base64.StdEncoding.EncodeToString([]byte("[]"))
	var seed []json.RawMessage
	var tool, writeNote, write, commit string
	err = withRecordedSession(ctx, dir, empty, func(c *fab.Client) error {
		h, err := spawnBuilder(ctx, c, state, port)
		if err != nil {
			return err
		}
		st, why, err := settle(ctx, c, h)
		if err != nil {
			return err
		}
		if st != "FAILED" || !strings.Contains(why, "no more messages") {
			return fmt.Errorf("builder %s is %s (%q), not failed for want of a recorded reply: its tools did not load?", h, st, why)
		}
		tools, err := builderTools(ctx, c, h)
		if err != nil {
			return err
		}
		for _, want := range []string{"openPullRequest", "push", "updatePullRequest", "closePullRequest", "answerFinding", "submit", "finishWithResults", "writeNote", "brief", "readNote", "noteFile"} {
			if toolNamed(tools, want) == "" {
				return fmt.Errorf("builder %s has no %s tool; its tools: %s", h, want, strings.Join(tools, ", "))
			}
		}
		for _, unwanted := range []string{"planPullRequests", "note", "answerNote"} {
			if name := toolNamed(tools, unwanted); name != "" {
				return fmt.Errorf("builder %s has unexpected tool %s", h, name)
			}
		}
		writeNote = toolNamed(tools, "writeNote")
		tool = toolNamed(tools, "openPullRequest")
		write, commit = toolNamed(tools, "write"), toolNamed(tools, "commit")
		fmt.Printf("✔ builder %s spawned by factory { step(created) }, with %d tools (%s, ...); it stopped at the empty recording\n", h, len(tools), tool)
		seed, err = transcript(ctx, c, h)
		if err != nil {
			return err
		}
		// Its task carries what is decided in its scope, read from fab.
		encoded, _ := json.Marshal(seed)
		composed := string(encoded)
		if !strings.Contains(composed, "Use the scoped push tool") || strings.Contains(composed, "there is no push") || strings.Contains(composed, "whoever harvests your commits") {
			return fmt.Errorf("builder %s has missing or contradictory publication guidance", h)
		}
		task := firstUserText(seed)
		if !strings.Contains(task, "Already decided") || !strings.Contains(task, probeDecision) {
			return fmt.Errorf("builder %s's task lacks its scope's decisions (%q from fab's decisions fold): %s", h, probeDecision, truncate(task, 2000))
		}
		if !strings.Contains(task, `submit(assignment: "1:0"`) {
			return fmt.Errorf("builder %s lacks its review assignment", h)
		}
		if !strings.Contains(task, "File each QUESTION under the TASK") || !strings.Contains(task, "call writeNote(id:") {
			return fmt.Errorf("builder %s lacks task-first note guidance", h)
		}
		fmt.Printf("✔ builder %s's task carries its scope's decisions, read from fab\n", h)
		return nil
	})
	if err != nil {
		return err
	}

	// 2. That conversation, then writeNote, openPullRequest and a reply.
	branch := "fab/" + spawnWS + "/spawn-probe"
	args, _ := json.Marshal(map[string]any{"branch": "main", "base": "main", "title": "probe: nothing", "body": "Nothing changes."})
	message := func(role string, block map[string]any) {
		raw, _ := json.Marshal(map[string]any{"role": role, "content": []map[string]any{block}})
		seed = append(seed, raw)
	}
	call := func(id, name, args string) {
		message("ASSISTANT", map[string]any{"kind": "TOOL_CALL", "callId": id, "toolName": name, "arguments": args})
		message("USER", map[string]any{"kind": "TOOL_RESULT", "callId": id, "text": "(the real tool's result)"})
	}
	call("as-owner", writeNote, `{"id":"check","kind":"DECISION","by":"USER","text":"Not mine"}`)
	call("outside", writeNote, `{"id":"/other/choice","kind":"DECISION","text":"Not here"}`)
	call("probe-note", writeNote, `{"id":"check","kind":"DECISION","text":"Test the builder"}`)
	call("probe-1", tool, string(args))
	call("written", write, `{"filePath":"probe/one.txt","contents":"one\ntwo\n"}`)
	call("committed", commit, `{"message":"probe: a file\n\nNothing else."}`)
	call("pending", write, `{"filePath":"probe/two.txt","contents":"three\n"}`)
	message("ASSISTANT", map[string]any{"kind": "TEXT", "text": "Refused the base branch."})
	recording, _ := json.Marshal(seed)
	// The model chosen for the workstream replays it: the session's
	// default is still the empty recording, under which the builder would
	// fail as the first one did.
	return withRecordedSession(ctx, dir, empty, func(c *fab.Client) error {
		w := fab.Workstream{ID: spawnWS, Title: "Spawn probe", Repo: "vito/fab", Base: "main",
			Brief: "Nothing to do: fab probe --spawn checks that a builder spawns."}
		w.Models.Build.Model, w.Models.Build.Effort = "recording/"+base64.StdEncoding.EncodeToString(recording), "high"
		if _, _, err := store.CreateWorkstream(ctx, w); err != nil {
			return err
		}
		r := fab.Runner{Store: store, Sessions: fab.NoSessions{}, Factory: &fab.EngineFactory{Sessions: single{c}, FabPort: port, FabHost: "127.0.0.1", GitHub: &fab.GitHub{}}}
		if err := r.Drain(ctx, spawnWS); err != nil {
			return err
		}
		_, state, err := store.Workstream(ctx, spawnWS)
		if err != nil || len(fab.State(state).Agents()) != 1 {
			return fmt.Errorf("spawn: %v %s", err, state)
		}
		h := fab.State(state).Agents()[0].Handle
		st, why, err := settle(ctx, c, h)
		if err != nil {
			return err
		}
		if st != "IDLE" {
			return fmt.Errorf("builder %s is %s after its recorded turn (did it get the workstream's model, not the session's default?): %s", h, st, why)
		}
		var route struct {
			Agent struct {
				Seed     struct{ ReasoningEffort string }
				Messages []struct {
					Content []struct {
						CallID, Text string
						Errored      bool
					}
				}
			}
		}
		if err := c.Query(ctx, `query($h:String!){agent(handle:$h){seed{reasoningEffort} messages{content{callId text errored}}}}`, map[string]any{"h": h}, &route); err != nil {
			return err
		}
		if route.Agent.Seed.ReasoningEffort != "high" {
			return fmt.Errorf("builder %s got effort %q, want high", h, route.Agent.Seed.ReasoningEffort)
		}
		fmt.Printf("✔ builder %s converses with the workstream's model and effort, not the session's default\n", h)
		refused := map[string]string{}
		for _, msg := range route.Agent.Messages {
			for _, block := range msg.Content {
				if block.Errored {
					refused[block.CallID] = block.Text
				}
			}
		}
		if !strings.Contains(refused["as-owner"], "never by: USER") || !strings.Contains(refused["outside"], "blocking QUESTION") {
			return fmt.Errorf("builder %s: expected author and scope refusals, got %v", h, refused)
		}
		n, history, err := store.Note(ctx, spawnWS+"/check")
		if err != nil || len(history) != 1 || n.Kind != "DECISION" || n.By != "AGENT" || !slices.Contains(n.Labels, "branch:"+branch) {
			return fmt.Errorf("builder %s: expected one scoped %s on %s, got %+v: %v (%s)", h, writeNote, branch, n, err, refused["probe-note"])
		}
		fmt.Printf("✔ builder %s rejected owner attribution and outside decisions, recorded one local AGENT decision\n", h)
		if !strings.Contains(refused["probe-1"], "cannot deliver on base branch") {
			return fmt.Errorf("builder %s: missing scoped PR refusal: %v", h, refused)
		}
		// One file committed, one pending, as the owner sees them while it works.
		f := &fab.EngineFactory{Sessions: heldOne{name: spawnWS, c: c}, GitHub: &fab.GitHub{}}
		changed, err := f.BuilderChanges(ctx, spawnWS, fab.State(state), h)
		if err != nil {
			return fmt.Errorf("builder %s's changes: %w", h, err)
		}
		if got, _ := json.Marshal(changed); string(got) != `{"files":2,"added":3,"removed":0}` {
			return fmt.Errorf("builder %s changed %s, want two files with three lines (%v)", h, got, refused)
		}
		fmt.Printf("✔ builder %s's changes so far: two files, three lines\n", h)
		return nil
	})
}

const spawnWS = "spawn-probe"

// withRecordedSession holds a workstream session in dir whose agents get
// model, and runs f in it.
//
// The model is the default of a dagger config of the session's own
// (XDG_CONFIG_HOME): a provider's *_MODEL variable would pin its provider,
// which a recording is not, and the user's own config stays out of it (its
// user-level settings too). gh keeps its login in the same place, so say
// where that is: the factory's token comes from it.
func withRecordedSession(ctx context.Context, dir, model string, f func(*fab.Client) error) error {
	home, err := os.MkdirTemp("", "fab-probe-spawn-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	if err := os.MkdirAll(filepath.Join(home, "dagger"), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(home, "dagger", "config.toml"), []byte(fmt.Sprintf("[llm]\ndefault_model = %q\n", model)), 0o600); err != nil {
		return err
	}
	env := []string{"XDG_CONFIG_HOME=" + home}
	if config, err := os.UserHomeDir(); err == nil && os.Getenv("GH_CONFIG_DIR") == "" {
		env = append(env, "GH_CONFIG_DIR="+filepath.Join(cmp.Or(os.Getenv("XDG_CONFIG_HOME"), filepath.Join(config, ".config")), "gh"))
	}
	held, argv, _, err := fab.HoldSessionQueuedEnv(ctx, "probe-spawn", fab.DefaultSessionCommand, dir, "", env)
	if err != nil {
		return err
	}
	defer held.Close()
	fmt.Printf("held %v in %s at %s\n", argv, dir, held.Client.BaseURL)
	// The model must be the recording: this spawns a real builder, with
	// push tools. A provider's *_MODEL in the environment would win.
	var m struct{ LLM struct{ Model string } }
	if err := held.Client.Query(ctx, `{ llm { model } }`, nil, &m); err != nil {
		return fmt.Errorf("llm { model }: %w", err)
	}
	if !strings.HasPrefix(m.LLM.Model, "recording/") {
		return fmt.Errorf("this session's agents would get model %q, not the recording: unset the *_MODEL variables in fab probe --spawn's environment", truncate(m.LLM.Model, 80))
	}
	return f(held.Client)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// probeDecision is what serveProbeFab's fab has decided in the probe's
// workstream scope: a builder's task must carry it.
const probeDecision = "Probe builders start from what is decided"

// serveProbeFab serves fab's API on a free port of 127.0.0.1, over a store
// of its own that holds a DECISION in the probe's workstream scope, so the
// factory's real decisions fold (GET /v1/brief?fold=decisions, through the
// Host.service tunnel and fab's Host guard) reaches the builder's task.
func serveProbeFab(ctx context.Context) (int, *fab.Store, func(), error) {
	dir, err := os.MkdirTemp("", "fab-probe-spawn-fab-")
	if err != nil {
		return 0, nil, nil, err
	}
	st, err := fab.OpenStore(filepath.Join(dir, "fab.db"))
	if err != nil {
		os.RemoveAll(dir)
		return 0, nil, nil, err
	}
	cleanup := func() { st.Close(); os.RemoveAll(dir) }
	if _, err := st.PutNote(ctx, fab.NoteInput{ID: spawnWS + "/decided", Kind: "DECISION", By: "USER", Text: probeDecision}); err != nil {
		cleanup()
		return 0, nil, nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		cleanup()
		return 0, nil, nil, err
	}
	srv := &http.Server{Handler: fab.AllowHosts(fab.Handler(st, &fab.Runner{Store: st}), nil)}
	go srv.Serve(ln)
	return ln.Addr().(*net.TCPAddr).Port, st, func() { srv.Close(); cleanup() }, nil
}

// firstUserText is the text of the first USER message of a transcript (a
// builder's task).
func firstUserText(msgs []json.RawMessage) string {
	for _, raw := range msgs {
		var m struct {
			Role    string
			Content []struct{ Kind, Text string }
		}
		if json.Unmarshal(raw, &m) != nil || m.Role != "USER" {
			continue
		}
		var b strings.Builder
		for _, c := range m.Content {
			b.WriteString(c.Text)
		}
		return b.String()
	}
	return ""
}

// spawnBuilder takes a real `created` step: the factory spawns the builder.
// As `fab serve` does, the step gets factory(fab:) a Host.service tunnel to
// fab's port (serveProbeFab's), which the builder's notes and delivery tools
// are made with, and which the factory reads the scope's decisions through.
func spawnBuilder(ctx context.Context, c *fab.Client, state []byte, port int) (string, error) {
	f := &fab.EngineFactory{Sessions: single{c}, FabPort: port, FabHost: "127.0.0.1", GitHub: &fab.GitHub{}}
	m, err := f.Machine(ctx, spawnWS)
	if err != nil {
		return "", err
	}
	raw, err := f.Step(ctx, spawnWS, fab.State(state), json.RawMessage(`{"kind":"created","delivery":{}}`))
	if err != nil {
		return "", fmt.Errorf("factory { step(created) }: %w", err)
	}
	var res fab.StepResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("step result: %w", err)
	}
	if err := fab.Validate(fab.State(state), res, m); err != nil {
		return "", fmt.Errorf("step result refused: %w\n%s", err, raw)
	}
	var s struct {
		Workstream struct{ Phase string }
		Failure    *struct{ Error string }
	}
	json.Unmarshal(res.State, &s)
	if s.Failure != nil {
		return "", fmt.Errorf("factory { step(created) } failed to spawn the builder: %s", s.Failure.Error)
	}
	if s.Workstream.Phase != "build" || len(res.Waits) != 1 {
		return "", fmt.Errorf("factory { step(created) } spawned no builder: %s", raw)
	}
	return res.Waits[0].Agent, nil
}

// settle waits for an agent to stop running: its state, and its error.
func settle(ctx context.Context, c *fab.Client, h string) (string, string, error) {
	deadline := time.Now().Add(5 * time.Minute)
	for {
		var d struct {
			Agent struct {
				State string
				Error string
			}
		}
		if err := c.Query(ctx, `query($h: String!) { agent(handle: $h) { state error } }`, map[string]any{"h": h}, &d); err != nil {
			return "", "", fmt.Errorf("agent %s: %w", h, err)
		}
		switch d.Agent.State {
		case "RUNNING", "":
		default:
			return d.Agent.State, d.Agent.Error, nil
		}
		if time.Now().After(deadline) {
			return "", "", fmt.Errorf("agent %s still %s after 5m", h, d.Agent.State)
		}
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// builderTools are the names of the tools an agent's model is offered.
func builderTools(ctx context.Context, c *fab.Client, h string) ([]string, error) {
	var d struct {
		Agent struct{ Snapshot struct{ Tools string } }
	}
	if err := c.Query(ctx, `query($h: String!) { agent(handle: $h) { snapshot { tools } } }`, map[string]any{"h": h}, &d); err != nil {
		return nil, fmt.Errorf("agent %s's tools: %w", h, err)
	}
	var names []string
	for _, l := range strings.Split(d.Agent.Snapshot.Tools, "\n") {
		if name, ok := strings.CutPrefix(l, "## "); ok {
			names = append(names, strings.TrimSpace(name))
		}
	}
	return names, nil
}

// Allow an object prefix, but don't match readNote when looking for note.
func toolNamed(tools []string, want string) string {
	for _, t := range tools {
		if t == want || strings.HasSuffix(t, "_"+want) {
			return t
		}
	}
	return ""
}

// transcript is an agent's conversation in the recording format of the
// engine's recording/ models (the messages export).
func transcript(ctx context.Context, c *fab.Client, h string) ([]json.RawMessage, error) {
	var d struct {
		Agent struct{ Messages []json.RawMessage }
	}
	if err := c.Query(ctx, `query($h: String!) { agent(handle: $h) { messages { role origin { kind agentName ref replyTo } content { kind text callId toolName errored } } } }`,
		map[string]any{"h": h}, &d); err != nil {
		return nil, fmt.Errorf("agent %s's messages: %w", h, err)
	}
	if len(d.Agent.Messages) == 0 {
		return nil, fmt.Errorf("agent %s has no messages", h)
	}
	return d.Agent.Messages, nil
}
