---
name: fab-debugging
description: Diagnose a misbehaving fab workstream — find its session trace, read gh/git stderr and agent transcripts, pause or stop an agent, inspect $FAB_HOME, and recognise known failure signatures. Use when a step failed, an agent looks stuck, or telemetry looks wrong.
---

# Debugging fab

## Where things are

- **`$FAB_HOME`** (default `~/.local/share/fab`):
  - `fab.db`: ledger, notes, prompts, session index.
  - `fab.toml`: prompt rules and `[cloud]` settings.
  - `attachments/<ws>/` holds PR attachments. `reports/<ws>/report.html`
    is legacy only: it may be absent or describe an earlier delivery.
  - `sessions/<ws>.json`: the held session's `port`, `session_token` and
    holder pid.
  - `sessions/<ws>.log`: the holder's messages and `dagger session`'s
    errors, not its progress: that is in the session's trace.
  - On disk, a workstream's path has its slashes as `~`: workstream
    `fab/notes/dogfood` is `sessions/fab~notes~dogfood.json` and
    `reports/fab~notes~dogfood/`. Ids from before paths (one segment) keep
    their names.
- **In the API** a workstream or note id is one path segment, its slashes
  escaped: `GET /v1/workstreams/fab%2Fnotes%2Fdogfood` (`jq -r @uri`, or
  `url.PathEscape`). Pages use the real path: `/ws/fab/notes/dogfood`,
  `/r/fab/notes/dogfood/report.html`.
- **Final report**: in `GET /v1/workstreams/<ws>`, select `reports[]` with
  `final: true` and check `previous` before relying on it. Read `result` for
  the Markdown and evidence; download its HTML attachment with
  `GET /v1/note-files/<result.citation>/1`. For legacy reports without
  `result`, use the returned `url`. See `docs/api.md` → Read the final report.
- **The workstream page** links its session trace in Dagger Cloud ("View in
  Dagger Cloud"), and every event-log entry links where it happened. In the
  Cloud UI, step out of the "Conversation" view to see spans and logs.
- **`GET /v1/workstreams/<ws>/provenance`** gives every trace a workstream
  has had.

## Find the error behind a terse message

1. Get the workstream's session trace: the UI link,
   `GET /v1/workstreams/<ws>/provenance` on fab, or from any client on the
   engine,
   ```sh
   curl -su "$DAGGER_SESSION_TOKEN:" http://127.0.0.1:$DAGGER_SESSION_PORT/v1/telemetry/archives
   ```
   It's the entry titled `fab: <ws>` (the path: `fab: fab/notes/dogfood`),
   with `state: active` while held. The listing is paged (up to 100; follow
   `next` with `?after=`).
2. Load it from Cloud (`LoadTrace <traceID>`), then search its logs for the
   tool's stderr, e.g. `ReadLogs(span: <root>, grep: "GraphQL|error|fatal")`.
   An exec's stderr is in its span's logs, even when the engine error says
   only "exit code: N".
3. For a failed call, inspect the span. If several fail together, look for
   the one that isn't flagged `canceled`: the others are siblings cancelled
   by the real failure.

## Agents

- **What an agent is doing:** `agent(handle: "<H>") { state transcript }` from
  any session on the engine. `messages` gives structured tool calls; the
  workstream page shows the transcript too.
- **Interrupt it** (it parks PAUSED, and fab keeps waiting): the
  workstream page's **Pause**
  button, `POST /v1/agents/<H>/pause` (**stop**: `/stop`), or straight to
  the engine:
  ```sh
  curl -su "$TOKEN:" -H 'content-type: application/json' http://127.0.0.1:$PORT/query \
    -d '{"query":"{ agent(handle: \"<H>\") { pause(interrupt: true) } }"}'
  ```
  (Agent verbs return an ID over plain GraphQL, so there's no subselection.)
  `{ agent(handle: "<H>") { stop(kill: true) } }` ends it instead. fab then fails the workstream with "the
  builder is stopped": Retry respawns a builder on the branch, or Steer
  respawns one carrying the steer. `$PORT`/`$TOKEN` can come from
  `sessions/<ws>.json`, or from any session, since lookup is engine-wide.
- **Resume** (`POST /v1/agents/<H>/resume`) continues a paused agent.
  For new guidance use **Send & resume** in its transcript. `QUEUED` is
  not consumption. If the message went through but resume failed, use
  Resume alone to avoid duplicates. Don't use raw engine `resume` on a
  failed or stopped agent: that retries or relaunches it.
- **Message vs Steer:** a message goes straight to one agent's mailbox, and
  the factory never sees it. Outside build, work it triggers isn't gated. A
  steer goes through the factory: it's added to the brief, reopens build, and
  respawns a gone builder.

## Known failure signatures

| Symptom | Cause | Fix |
|---|---|---|
| `failed to compute cache key for Query.factory: load workspace arg "ws"` | the factory calls its own `Query.factory` from inside the module | construct types directly, and keep tool types in their own module |
| `failed to get service ports: service … is not running` | reading a Host.service's `ports` while it isn't running | use the named TCP endpoint as in [callback.request](../../../callback/main.dang) |
| `owning client cannot prompt` | a session opened without `--prompt-queue`, or a CLI without the flag | release and reopen the session; check the Sessions page |
| `gh could not edit the pull request …` + `Cannot change the base branch because the pull request is part of a stack` | a base edit on a stacked PR | send `--base` only when it changes |
| "branch not pushed" with a token set | a bad token hidden behind a pipe (fixed: errors now say so) | check `gh auth status` on fab's machine |
| `engine closed session "…"` | the engine crashed or dropped the session; its `dagger session` process lives on | on a workstream, nothing: a step that meets it replaces the holder (`retireClosed`), and a tick recovers a review. Restart `fab serve` to renew its own session (`sync: … engine closed session`), and resend a steer Activity shows as refused. If it repeats, look for the tool call that crashes the engine |
| Agents' spans inside fab serve's trace; duplicated telemetry | the session inherited `TRACEPARENT`/`OTEL_*` | the holder must strip them (`SessionEnv`) |
| Many tiny Cloud traces titled `fab: <ws>` | a step opened a fresh session for housekeeping | housekeeping joins fab serve's trace, or uses the host's `gh` |
| A fix doesn't take effect on a running workstream | the held session kept the old factory | release the session, or restart with `--stop-holders` |
| A builder stuck in one long DangEval (e.g. headless Chromium) | an open connection keeps it from finishing (SSE) | pause it, then use Send & resume to suggest a bounded approach (e.g. the browser tools) |
| An agent's first turn failed, and the agent is now unknown | the engine seems to forget agents whose first turn fails | respawn |
| A workstream (or note) shows BLOCKED and you can't see why | BLOCKED is derived: an open `blocking` question in its scope, or an unresolved `blockedBy` | `GET /v1/notes/<id escaped>` gives `blockedOn`; the workstream page lists "Blocked by" |
| `invalid note: … is a workstream's TASK, which fab keeps` | an agent wrote the note at its workstream's own path | write inside it (`<ws>/<slug>`), or steer the workstream |
| `409 … already exists` starting a workstream | the path belongs to a workstream or a non-TASK note | pick another path (the composer's own suggestion is suffixed for you) |

## The demo

`fab serve --demo` (no engine) uses a demo factory and fake agents. On a fresh
fab.db it seeds one workstream (`fab/demo/prompts`) holding a prompt of every
type, and scopes to look at (two roots, workstreams at paths, blocking
questions, cross-scope `blockedBy`; `--demo-scopes=false` leaves them out). Create
workstreams from the composer to walk the phases (stacks, gate rounds, a
report).

To screenshot it from a sandbox, use `fab-dev`'s `demo(source)` service (or
`demoNoToken`). It builds **your current workspace** and serves
`http://fab:7070` under the service binding name `fab`. Point the browser
tools at it.
