---
name: fab-engine
description: Dagger engine behaviour fab depends on — cross-session agent lookup, the Agent API, sessions and traces, telemetry archives, the prompt queue, user config and settings, workspace injection, Host.service, nested sessions, skills — plus known gaps. Read when fab's engine calls misbehave or before relying on a new engine feature.
---

# The engine under fab

Use the [released Dagger CLI and engine](../../../docs/configuration.md#install-dagger)
for both builds and live work. Run `fab probe` for cross-session agent
lookup and reads, and `fab probe --prompts` for the prompt queue. All
sessions must reach the same engine, except a workstream's on Dagger Cloud.

## Agents

- **Lookup.** `Query.agent(handle:)` first searches the caller's session,
  then an engine-wide index. It fails on an unknown, dead or ambiguous handle
  ("no live agent has handle …").
  - Across sessions you can use state, error, send, pause, resume, wait,
    stop, message, parent, messages, transcript, lastReply and tokenUsage.
  - Refused across sessions: snapshot and seed (they carry objects bound to
    the owner's session), reseed, edit verbs, and notify.
- **Liveness.** An agent lives and dies with the session that spawned it. A
  loop runs in its owner's context, and its spans go to the owner's trace.
- **IDs.** spawn, pause, send, wait and stop return IDs. Read state with a
  fresh `agent(handle:) { state }`, and a message with `node(id:)`.
- **Handles are capabilities,** and they show up in telemetry: anyone on the
  engine holding one can message the agent.
- **`messages` / `tokenUsage`** are cached by the conversation's digest;
  `transcript` / `lastReply` aren't.
- **Passive sends** (dagger/dagger#15633, after v1.0.0): `send(passive: true)`
  joins the turn's next model step if there is one, and otherwise expires. It
  never wakes an agent, extends a turn or waits out a pause. `delivery` blocks
  until `STEERED` (in the model's context) or `EXPIRED`; read it with
  `agent(handle:) { message(ref:) }`, which works after a fab restart. Only
  `notify.go` uses it. v1.0.0 refuses the argument, so only agents spawned
  later get a notification there. Check with `fab-dev/probes`' `notify` and
  `notify-unsupported` cases.
- **Compaction** (v1.0.1): before a request gets too large, Dagger replaces
  older messages with a summary. `messages` then returns only the active
  ones. Read `messages(includeCompacted: true)` instead: every original once,
  in order, with a `SUMMARY` at each compaction whose `tokenUsage` is the
  cost of writing it. In Go, use `queryMessages`, which falls back to plain
  `messages` on v1.0.0. A summary Dagger paid for but discarded is only in
  the agent's `tokenUsage`. Check with `fab-dev/probes`' `compaction` and
  `no-compaction` cases.
- **`engineVersion`** in a `dagger-module.toml` is a minimum: any later engine
  loads it, dev builds included, and an older base version refuses it. It
  also picks the API that module's own code sees, and its defaults: a
  conversation compacts by default only if the module that called `llm` is at
  v1.0.1 or later. So `factory/` and `reviewer/`, which create fab's agents,
  say `"latest"`, the running engine's own version. Keep that, and use it in
  any other module that calls `llm`.
- **Gaps:** `Agent` has no trace or span field, and there's no `Query.agents`
  listing. An agent's loop span (`agent: <name>`, `gen_ai.agent.id = handle`)
  can only be found by streaming the whole trace. So fab links agents at
  trace level, and sub-agents must be reported by whoever spawned them.

## Sessions and traces

- **A session is a client connection.** `dagger session` prints `{port,
  session_token}` and lives until stdin closes. `--load-workspace-modules`
  serves the workspace's modules.
- **Every session path proxies to the engine** (`/query`, `/v1/traces`,
  `/v1/logs`, `/v1/telemetry/archives`, `/v1/prompts`, …). The port's
  namespace is the engine's, so never invent paths on it.
- **A CLI joins whatever trace its environment says.** With `TRACEPARENT`
  set, it nests there. With `OTEL_EXPORTER_OTLP_*` pointing at a parent's
  proxy, it forwards everything it receives there, which shows up as
  duplicates. Strip both for a session that should have its own trace.
- **Nested sessions:**
  - `withExec(daggerInDaggerNewSession: true)` (also on `asService`) gives the
    command its own new session on the same engine. `fab-dev`'s `live`
    service uses it to run `fab serve` against the real engine. fab-dev's
    session probes instead run the release image as an isolated service
    (`devClient`).
  - A default nested exec joins the caller's session instead.
  - A sandbox can't reach the host's network; services must be bound
    explicitly.
- **Another engine** (`cloud_engine.go`; `fab-dev/probes`' `cloud-engine`
  case, with a second local engine for Dagger Cloud's):
  - The agent index, archives, prompt queue and Service IDs are the engine's.
    Reach an agent there only through its own session's loopback port; its
    `Host.service` still reaches this machine, through that session.
  - `--engine=cloud` asks for the image of the CLI's own version.
    `--x-release=<version|sha>` re-execs that CLI, downloading it if needed.
    Without `DAGGER_LEAVE_OLD_ENGINE=1` that can remove the local engine of
    another version.
  - Cut off, the engine closes the session and the `dagger session` process
    lives on, answering `engine closed session "…"` within seconds.
- **Telemetry archives:** `GET /v1/telemetry/archives` (basic auth: the
  session token as username, empty password) lists the session archives on
  the engine, paged (up to 100 a page; follow `next` with `?after=`). Active ones appear with `state: active`, except the caller's
  own. Each has a traceID, title, state, start and close times, an expiry
  (~7 days) and a size. Per trace there's a manifest, plus `/search` (a log
  search) and `/traces` and `/logs` streams.
- **`cloud { traceUrl }`** gives the session's Cloud URL. It fails without a
  Cloud org, so without an org a session can't cheaply learn its own trace ID.

## Prompts

- **Where prompts go.** A prompt goes to its *owning* client: the last client
  before the first module boundary. If that client has no handler, the prompt
  fails with "owning client cannot prompt".
- **The queue** (`--prompt-queue`) is sealed at connect, so a session opened
  without it can't opt in later. A non-opted-in client gets 403 from
  `/v1/prompts`; an engine without the queue answers 404.
- **Answer shapes:** `{"boolean"}`, `{"string"}`, `{"secret"}`, `{"choice":
  {id, other, notes}}`, or `{"approval": "deny|once|session|forever"}`. The
  engine treats "forever" as "session".
- **Push approvals** ask once per remote (`git-push-remote`). They ask per
  branch only for the default branch, tags, and force pushes without a lease.

## Config, settings, workspaces

- **User settings** live in `[workspaces."<git remote>"].modules.<name>.settings`.
  They apply only to modules **installed by a workspace whose origin
  matches**. There's no remote-independent section, and an entry for a
  module that isn't installed is skipped. `dagger settings --global` writes
  there too.
- **Workspace arguments.**
  - An *optional* `Workspace` constructor argument is filled from the current
    workspace for plain GraphQL calls, but not for calls made inside a module
    runtime: "load workspace arg … not inherited by module runtime calls".
  - A *required* one is never injected.
  - A known papercut: an optional one should probably stay null instead of
    failing.
- **Env overlays** (`[env.<name>]`) can add modules and override settings,
  but can't remove base modules. A workspace selects one env at a time.
  `[[include]]` pulls in another config by git ref.

## Services, execs, misc

- **Host.service:** use the named TCP endpoint, as in
  [callback.request](../../../callback/main.dang). A dynamic binding can
  report port 0; `withTcpPort` pins the client-facing port without changing
  the listener. The engine caches a Host.service per session and module.
- **Exec exit codes ≥128** (git's fatal errors) fail even with `expect: ANY`.
- **An engine error's message** drops the exec's stderr; it lives only in the
  exec span's logs.
- **Skills:** the engine discovers `**/SKILL.md` in an agent's bound
  workspace, plus `LLM.withSkills(directory:)` and its embedded skills. They're
  served through ListSkills/ReadSkill; no index goes in the system prompt yet.
- **Project context:** AGENTS.md / CLAUDE.md is put in the system prompt by
  vito/editor (root only), not by the engine, for now.
