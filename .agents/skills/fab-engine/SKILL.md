---
name: fab-engine
description: Dagger engine behaviour fab depends on — cross-session agent lookup, the Agent API, sessions and traces, telemetry archives, the prompt queue, user config and settings, workspace injection, Host.service, nested sessions, skills — plus the upstream PRs and known gaps. Read when fab's engine calls misbehave or before relying on a new engine feature.
---

# The engine under fab

fab runs on a Dagger engine with features still in review upstream. It's the
owner's local build, a merge of the PRs below. Assume nothing about a feature
until you've probed it.

## Upstream PRs fab relies on

- **dagger/dagger#15479:** cross-session `Query.agent(handle:)` and Agent
  reads (messages, transcript, lastReply, tokenUsage).
- **#15488:** the opt-in prompt queue (`dagger session --prompt-queue`,
  `/v1/prompts`). It sits on top of the prompting stack (#15172 … #15297,
  #15480) and needs #15479 alongside it.
- **#15474:** `dagger agent -m <module>` loads extra modules into the owner's
  own sessions.
- **#14827** (draft, stale): detached sessions. It could replace fab's
  holders.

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
    checks instead build a dev engine as a service (`devClient`).
  - A default nested exec joins the caller's session instead.
  - A sandbox can't reach the host's network; services must be bound
    explicitly.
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

- **Host.service:** `ports` only resolve while the service runs, so read the
  port from `endpoint`. The engine caches a Host.service per session and
  module.
- **Exec exit codes ≥128** (git's fatal errors) fail even with `expect: ANY`.
- **An engine error's message** drops the exec's stderr; it lives only in the
  exec span's logs.
- **Skills:** the engine discovers `**/SKILL.md` in an agent's bound
  workspace, plus `LLM.withSkills(directory:)` and its embedded skills. They're
  served through ListSkills/ReadSkill; no index goes in the system prompt yet.
- **Project context:** AGENTS.md / CLAUDE.md is put in the system prompt by
  vito/editor (root only), not by the engine, for now.
