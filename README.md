# fab 💅

A Dagger-native software factory. `fab serve` runs workstreams through the
`factory/` module's rules, holds an engine session per workstream, waits on
the agents the factory spawns, and serves a ledger, a session index, notes
and a web UI. It talks to the engine with plain GraphQL over HTTP: no SDK.

## Run it on a host

You need Docker, Go, `gh` (logged in), and an LLM provider configured for
Dagger the way `dagger agent` uses it.

1. **An engine with dagger/dagger#15479** (`Query.agent(handle:)` across
   sessions, plus `Agent.messages` from 7dfa118 for transcripts):

   ```sh
   git clone -b agent-cross-session-lookup https://github.com/vito/dagger ~/src/dagger
   cd ~/src/dagger
   ./hack/dev true    # builds bin/dagger and starts the dagger-engine.dev container
   export PATH=$HOME/src/dagger/bin:$PATH
   export DAGGER_ENGINE=container://dagger-engine.dev   # as ./hack/with-dev sets
   ```

   Every `dagger` and `fab` command below needs that environment (or run it
   under `~/src/dagger/hack/with-dev`).

2. **fab**, from this branch. Its web UI (Elm, in `web/`) is built with
   Dagger into `web/dist`, which fab embeds; the built assets are never
   committed, so build them first (a fab built without them serves a page
   saying so):

   ```sh
   git clone -b runner https://github.com/vito/fab ~/src/fab
   cd ~/src/fab
   dagger call fab-dev web-assets export --path web/dist
   go build -o ~/bin/fab ./cmd/fab
   ```

3. **A GitHub token for the factory** (it opens draft PRs and reads
   branches, and the builder, gate and reporter use it for read-only `gh`;
   builders push with their own committer tools). Without it, delivery fails
   and the workstream asks you to retry, and agents can't read issues or PRs
   through `gh`.
   `fab probe --factory` reports who builders act as on GitHub
   (`builderGithub`):

   ```sh
   dagger settings --global factory githubToken 'cmd://gh auth token'
   ```

4. **Check the engine and the factory** (no model calls):

   ```sh
   fab probe              # spawns an agent in one session, addresses it from another
   cd ~/src/fab && fab probe --factory   # a workstream session loads factory/ here
   ```

5. **Serve**, from the checkout (its `dagger.toml` serves `factory`, and
   `factory/` reads `reviewer/` and `jev/` from it):

   ```sh
   cd ~/src/fab
   dagger api with-session fab serve --workspace .
   ```

   Open http://127.0.0.1:7070 and start a workstream (title, `owner/repo`,
   base, brief, its path, prefilled as `<repo name>/<slug of the
   title>`: see [Scopes](#notes-scopes-and-leverage), and its model). The
   model is what all its agents (builders, the gate's finders and editor,
   the reporter) converse with: the engine's configured default (your
   dagger config) unless you pick one from fab's catalogue (`GET
   /v1/models`: catwalk's, for Anthropic, OpenAI, Google, OpenRouter and
   GitHub Copilot). `POST /v1/workstreams` takes any `model` (and
   `provider`) Dagger's `llm(model:, provider:)` does; its provider's
   credentials must be in the dagger config fab's sessions run with. A
   workstream keeps its model for life. `--listen
   100.x.y.z:7070` serves the tailnet instead;
   the API is unauthenticated, so keep it off public interfaces. fab
   answers only to localhost, IP addresses and the `--listen` host (a guard
   against DNS rebinding); add `--host vito-box.tail2c9e.ts.net` for each
   other name you open it by.

State lives in `$FAB_HOME` (default `~/.local/share/fab`): `fab.db` (ledger,
notes, session index), `reports/<ws>/` (the final `report.html`),
`attachments/<ws>/` (screenshots builders' pull requests show, which fab
attaches with `gh --attach`), and `sessions/`: for each held
workstream session, `<ws>.json` (its port, token and holder pid, mode 600)
and `<ws>.log` (its holder's and `dagger`'s output). On disk a
workstream's path has its slashes as `~` (`sessions/fab~notes~dogfood.json`);
its session is titled `fab: fab/notes/dogfood`.

Restarting fab (to upgrade it, say) is a non-event. Each workstream session
is held by a detached `fab hold` process that outlives `fab serve`, so its
agents keep working; the next `fab serve` reattaches to the holders and
resumes waiting on the agents from the ledger. A new serve waits for the
old one to exit (`$FAB_HOME/serve.lock`).

- **Shutdown.** On SIGINT or SIGTERM, `fab serve` stops taking new work
  but keeps serving reads and callbacks during `--grace` (8s). A step
  already in flight can still register a review and finish. The replacement
  waits for the home lock before binding the port. Holders stay running.
  `dagger api with-session` kills fab `--cleanup-timeout` (10s)
  after passing on a ^C, so raise both together for a longer grace, e.g.
  `dagger api with-session --cleanup-timeout 70s fab serve --grace 1m`.
  `--stop-holders` ends every workstream session instead, and their agents
  with them.
- **Interrupted steps.** A step cut short (past its grace, or fab killed)
  may have spawned agents it never recorded, so that workstream's session
  ends, and the pending event runs automatically in a new one. A fresh
  gate attempt may leave an earlier, interrupted journal in the ledger.
  Restart doesn't clear a failure that was already recorded.
- **Calls back to fab.** Reads (including chief reads, decisions and
  attachments), review registration, review and delivery submissions,
  builder `writeNote()` calls and image uploads retry a brief outage in
  place, including refused connections, empty replies and HTTP 503. Each
  attempt gets up to 30s, with 1s, 2s, 4s, 8s then 10s between attempts,
  for up to 10 minutes total. A step's shutdown grace still applies.
  Permanent refusals such as 400 or 409 return immediately. Registration
  reuses its nonce; review submissions reuse the run, actor and body.
  Delivery tools pin the current attempt, submit
  with one nonce per invocation and keep images by plan revision. Success
  means the ledger committed the submission. On the workstream page, expand
  **Planned** for the proposed body before delivery. The next factory step
  gets a snapshot from the ledger; transcripts are for inspection only. Each new
  builder `writeNote()` gets a key so a lost response doesn't add another revision.
  Chief writes (including starts, steers and answers) are **not** retried.
  If an outcome is unknown, check the ledger before asking again. These
  retries don't cover GitHub or model calls.
- **Holders** exit when their workstream no longer needs a session (done,
  abandoned, waiting on a merge), when their session ends, or on SIGTERM.
  Only if a holder is gone when fab comes back do its waited-on agents
  settle as LOST, for the factory to decide what next. On start, fab
  releases holders of unknown workstreams, and of workstreams that need no
  session.
- **Repository tools.** Put ordinary project-specific `@agent` tools in
  the default `[modules.*]` of the repository's `dagger.toml`, like
  `[modules.browser]` in this checkout. The defaults are the development
  environment; no separate `dev` environment is required.

  For new agents, `[environments]` in `$FAB_HOME/fab.toml` maps stages to
  optional named environments: `build = "dev"`, `gate = "review"` (both
  finders and editor), `report = "report"` by default. Each inherits the
  default modules and can add or override tools and settings for its role.
  If absent, only the defaults apply. The factory applies the session
  caller's Dagger `[workspaces."<git remote>"]` config before looking up the
  environment. That config can supply settings, modules and environments.

  The factory supplies the generic tools and roles itself; it skips duplicate
  sources and temporarily filters generic agents like staff and committer
  from composition, not from the workspace or checks. Only use trusted
  repositories: their modules run code and can supply prompts. Contributor's
  read-only policy governs `gh`, not independent repository tools: credentials
  configured for those tools can let them write to GitHub.
- **Prompts.** Holders open their sessions with `dagger session
  --prompt-queue` (dagger/dagger#15488), so what the engine would ask a
  terminal (an agent's `git push`, a module's `Query.prompt`) waits in the
  session's queue for you to answer in fab's UI. A dagger CLI without the
  flag gets a session without the queue, as before; the Sessions page says
  which sessions queue their prompts, and why not. The opt-in is sealed when
  a session opens, so a session held since before it stays without one
  until it is reopened. fab answers some itself: approvals you allowed
  "forever" (it remembers those grants in `fab.db`, as the CLI does), then
  `[[prompts.rules]]` in `$FAB_HOME/fab.toml` (`--config`; the demo uses
  `fab-demo.toml`), which fab writes whenever it is missing with one rule,
  the workstream's own `fab/<ws>/*` branches of its repo pushed by the
  committer module (empty the file for no rules), and reads again whenever
  it changes (a new rule answers what is waiting too). It never answers a
  string, secret or choice prompt: those are agents' questions for you,
  asked again in each session (fab doesn't remember their answers, as the
  CLI does for those with a persistent key). "Always allow this" on an
  approval card appends a rule to `fab.toml`, after showing it. The
  Sessions page lists the rules and the grants, each grant with a way to
  forget it.
- **Pause and Resume.** On the workstream page, Pause interrupts one
  agent (`POST /v1/agents/<handle>/pause`). If the factory was waiting on
  it, it keeps waiting. **Resume** (`.../resume`) continues that same
  paused agent with any queued messages, without adding one. To correct
  a paused builder, gate agent or reporter, open its transcript and use
  **Send & resume** (`.../send` with `{"text":"…","resume":true}`).
  This queues one message, then resumes just that agent. Neither action
  changes the brief or reopens build. Use **Steer** instead to change the
  workstream through the factory.
- **Message receipts.** A plain `.../send` never resumes a paused agent.
  The response and Activity distinguish `QUEUED` from `STARTED` (a new
  turn) and `STEERED` (input to the running turn). A `ref` alone doesn't
  prove consumption. Check `delivery` and `resumed` separately: if the
  send succeeded but Resume failed, the response is still 200 with a
  `resumeError`. If still paused, click **Resume**, don't send again.
  An empty `delivery` means the engine accepted the message but the
  receipt wasn't available. Check the transcript before sending more.
- **Stop** (`.../stop`, `stop(kill: true)`) ends the agent's turn and
  releases its runtime. If the workstream is waiting on that builder,
  it fails with a question: Retry starts a new builder on its branch,
  Abandon leaves it failed. A builder nothing waits on just stops; the
  next steer replaces it.
- **Upgrades** reach held sessions late: a held session keeps the factory
  module and session command it started with, so changes to `factory/` or
  `--session-cmd` reach a workstream once its session is released and
  reopened (or after `--stop-holders`), not on restart. For callback
  retries, upgrade the server first (new `writeNote()` calls need the keyed
  route). Old holders benefit from the listener staying up during grace
  but keep their old retry policies. Let them finish normally; don't
  stop running agents to refresh their tools.
- **Provenance.** Each workstream session is a Dagger Cloud trace of its
  own; fab.db keeps every one (`ws_sessions`), each agent's (the trace of
  the session it was spawned in), and where each event-log entry happened,
  and the UI links them all to Dagger Cloud (the workstream page, its
  agents, gate rounds and log, and the Sessions page). Links go to the org
  the dagger CLI uses (`dagger login`, or `DAGGER_CLOUD_TOKEN`), unless
  `[cloud] org`/`url` in `fab.toml` say otherwise. Housekeeping stays in
  fab serve's own trace: a merge poll reads the pull requests with the
  host's `gh` (`--gh`) and opens no session while they are open, and a step
  that still needs one for a released workstream opens a short-lived
  session in fab's trace. Each step gets this as the factory's
  `step(provenance:)` (also `GET /v1/workstreams/<ws>/provenance`).

Without an engine, `fab serve --demo` (add `--demo-no-token` to see
delivery fail) drives the UI with a built-in demo factory and fake agents,
and seeds scopes to look at (`--demo-scopes=false` leaves them out).

### The final report

Open **Final report** on the workstream. The reporter designs one private
HTML document around the change, not a copy of the PR or a fixed sequence
of sections. It can use native interactions (e.g. radio buttons, disclosures,
CSS selectors) without running JavaScript. Reports are served with a sandbox
and a restrictive content policy even when opened directly. Use this viewer,
not the raw files in `$FAB_HOME`, for agent output. PR links live on the
workstream, outside the report.

For two hand-authored examples, start workstreams in **demo mode** with
these exact briefs, choose **Rerun the gate**, then open each report:

- `report: structured-findings` — follow an illustrative finding through
  three rounds under PR 21's rules. Expand a handoff for the tools and API.
- `report: page-width` — see where the space goes on a wide screen (PR 28).

The examples in `fab-dev/reports/` aren't templates or live runs. They go
through the demo's regular report storage and viewer. `fab-dev/reports`
checks the submissions and exercises them in Chromium.

## Notes, scopes and leverage

Agents write notes on purpose with the `notes/` module's `writeNote()` (a
QUESTION, a DECISION or a TASK; one id for life: a QUESTION is answered by
a DECISION under its id). `brief()` summarizes a scope. For the full current
note, use `readNote(id: "ui/naming")` or an absolute path like
`readNote(id: "/fab/intake/repo-discovery")` for a constraint. Record work as
a TASK first, then file questions under that path. Only mark a TASK DONE,
with evidence. A DECISION can stand alone; evidence supports it without
making it work. Stored OPEN and legacy DONE decisions both remain current;
the API keeps the original statuses, filters, evidence and revisions.

Builders and chiefs use the same names, but keep different access:

- Builders use `notes/`: `readNote` returns the current revision as JSON,
  without history. `writeNote` defaults to AGENT and adds the branch label.
- Chiefs use `fabapi/` with absolute ids. `readNote` includes revision
  history, oldest first. Chiefs write only at the owner's request:
  `writeNote` defaults to USER and `answerNote` answers a question.
  Use `brief(scope)` for knowledge and `ready(scope)` for work.

**Upgrading:** Held sessions keep their original tools until released
and reopened. In those sessions and older transcripts, `note` meant a
builder write or a chief read. Follow the session's tool list, not an old
call or a hint for a newer tool. The next web chief turn loads fresh tools
and replays prior calls as history, without renaming or executing them.

- **Scopes are paths.** A note's id is a path and its scope is the
  parent: `fab/intake/repo-discovery` lives in `fab/intake`. Roots are
  products or initiatives (`fab`, `dagger`); a repo is a label
  (`repo:vito/fab`). A path with no note is a namespace. Segments are
  lowercase letters and digits joined by `-`, `_` or `.`.
- **A workstream is the TASK note at its path.** Its id is the path
  (`fab/notes/dogfood`); its TASK's first line is the title, the rest its
  brief. fab keeps that note (agents can't write it), marks it DONE with
  the merged pull requests when the workstream is done (DROPPED if it is
  abandoned, OPEN again if it is reopened), and attaches
  agents, branches (`fab/<path>/<n>-<slug>`), pull requests, gate rounds
  and sessions to it. TASKs inside it are work split off. A workstream's
  path may not have a segment like `<n>-<slug>`, so a child's branches
  never clash with a parent's. Starting a workstream where a TASK already
  is makes that TASK the workstream's.
- **Every new QUESTION belongs to its nearest TASK ancestor.** Intermediate
  scopes are fine. Answer open questions before removing their TASK or
  inserting a closer TASK. Older questions without a TASK still take answers.
- **Blocking without churn.** A QUESTION with `blocking: true` holds up
  the nearest TASK enclosing it by path; `blockedBy: [ids]` on a TASK (or
  a follow-on QUESTION) names what it waits on in other scopes, written
  once when it is created. A TASK is BLOCKED while either holds:
  derived each time, never written to the note. A builder that settles
  without pushing while a blocking QUESTION is open under its own TASK
  stays in build, **waiting on you**. Its session stays held to preserve
  unpushed work. The last answer resumes it, or starts a fresh builder on
  the branch head (base if absent) with the brief and answers if the
  session was lost.
- **Leverage, not priority.** Needs-you (`GET /v1/needs`) ranks what
  waits on you by how much an answer unblocks, then by age. A question's
  leverage is the sum of the weights of everything it holds up,
  transitively, each counted once (so cycles end), from runtime facts:
  a TASK whose workstream has a live agent idle and waiting weighs **3**
  (as does a workstream whose agent is waiting on a prompt it asked), any
  other open TASK **1**, a blocked QUESTION **1** (plus, through it, what
  it holds up). A factory question or a prompt holds up its workstream
  outright. The weights and the formula are `NoteIndex` in `scopes.go`.
- **Briefs are hierarchical.** `brief()` for a scope (a builder's
  default: its workstream's path) has everything in the scope's subtree;
  only DECISIONs from the scopes above it (constraints); only questions in
  it or holding it up; what it waits on elsewhere; nothing from sibling
  scopes. The root (`brief(scope: "/")`, `GET /v1/brief`) is everything,
  the owner's view.
- **Answers are routed.** Answering a QUESTION steers the answer into the
  workstream containing it and into every workstream blockedBy it; other
  notes it held up just unblock. A plain TASK (no workstream at its path)
  it leaves ready gets a `note.ready` feed entry, and the answered card
  says so.
- **Ready, derived.** A TASK is ready when it is open, not BLOCKED, no
  workstream is at its path, it is not an umbrella (no open TASK or live
  workstream under it, like `fab` or `fab/intake`; a follow-up under it
  that waits on it doesn't count), and it has no `pr:`
  label (its work already has a pull request). `GET /v1/ready` (`?scope=`
  narrows to a subtree, plus ready work elsewhere that it waits on) ranks
  them by what starting them would unblock (the leverage weights), then by
  age; Home and the Scopes page list them. **Start** fills the composer
  (the TASK's id as the path, so the workstream adopts it; its repo if it
  has exactly one `repo:` label, else you pick; base `main`); nothing
  starts until you press Start. fab never starts work on its own.
- **Builders start with what is decided.** A builder's first message
  carries its scope's DECISIONs, its ancestors' constraints, and the
  answers to what its TASK waited on elsewhere (blockedBy)
  (`GET /v1/brief?fold=decisions&scope=<path>`); `brief()` has the rest.

In `notes/`, ids are relative to the session's scope (`readNote(id:
"parked")` in `fab/notes/dogfood` is `fab/notes/dogfood/parked`); a
leading `/` makes one absolute, and a brief writes ids the same way. The API takes a note or workstream id as
one path segment, its slashes escaped (`/v1/workstreams/fab%2Fnotes%2Fdogfood/steer`);
pages are at the path (`/ws/fab/notes/dogfood`, `/r/<path>/report.html`),
and `/scopes` shows the tree. `GET /v1/notes?scope=` lists a subtree with
what is derived for each note (blocked, blockedOn, blocks, leverage), and
`GET /v1/scopes` the tree with counts.

**Moving a scope.** In Scopes, select a path, choose **Move…**, enter the
new **full path** (including the last segment) and confirm **Move scope**.
For example, moving `design` to `product/ui/design` also moves
`design/choices` to `product/ui/design/choices`. Missing parent namespaces
appear automatically. This is an owner action, not an agent tool:
`POST /v1/scopes/{path}/move` with `{"to":"product/ui/design"}` (escape
slashes in `{path}` as `%2F`).

- Move a note, a namespace or a whole completed workstream. No root moves,
  merges or moves into the subtree itself. Answer all open questions in
  the subtree first, even nonblocking ones. Workstreams inside or enclosing
  either path must be done, with sessions released and no pending work.
  A refusal leaves everything where it was.
- The move is one database transaction. Revisions, `blockedBy` references
  (even from outside), `ws:` labels, execution history, traces and reports
  follow the new paths. Prose, recorded step results, evidence and Git
  branches stay as written. Reports and attachments stay on disk under the
  original name; use the new URLs. Former note and workstream ids are
  reserved while their records exist, not redirects. You can move back if
  the old subtree is still free.

**Deleting garbage.** DROPPED (a note) and Abandon (a workstream) retire
real work and keep it. For what should never have existed (a workstream
started with the wrong brief, stray notes, a whole scope tree of them),
the owner can delete, from the UI's Delete actions or the API; agents
can't (neither the notes module nor the factory has a way to):

- `DELETE /v1/notes/{id}`: a note and every revision of it. A
  workstream's TASK note goes only with its workstream.
- `DELETE /v1/workstreams/{id}`: its TASK note, the notes it owns (not
  those of a workstream inside it), and everything fab holds for it: its
  agents, sessions, prompts, questions, events, steps and log in fab.db;
  `sessions/<ws>.json` and `.log`, its reports and attachments under
  `$FAB_HOME`; the forever grants given in it that no other workstream
  asked for, and the `fab.toml` rules only its branches match.
- `DELETE /v1/scopes/{path}`: everything at or under a path, notes and
  workstreams alike.

**Deletion does not rewrite surviving history.** A note's own feed entries
go with it. Prior messages, including questions and answers sent to agents
or steered into a workstream, can remain in briefs, events, reports,
conversations and traces. Running work can save those copies again.
Previously removed text isn't restored.

Each deletion takes `?preview=1` first. The preview lists what goes, the
changes to surviving notes (`blockedBy` edges and legacy `ws:` labels
pointing into the set are removed), and the workstreams' `fab/<path>/…`
branches and pull requests on GitHub, with a `token`. The deletion sends
`{"token", "closeDraftPRs", "deleteBranches"}` back; without a token it is
refused (428), and if what it names changed since (a note written or
revised, an agent spawned) it is refused with the new preview (409). A
workstream is stopped first: its step in flight cancelled, its live agents
stopped, its pending prompts cancelled, its session released. GitHub is
left alone unless the owner opts in to closing its open draft pull
requests and deleting its branches (with the host's `gh`), and a branch
with an open non-draft or merged pull request is never deleted. A single
`deleted` log entry records the kind, path and counts, not the content.
There is no undo.

**Upgrading a fab.db from before scopes** happens once, when fab opens it
(`PRAGMA user_version` 1): each workstream keeps its id, now a path of one
segment, so its branches, pull requests, sessions and reports stay as
they are, and gets its TASK note (DONE with its pull requests if it is
done); a `ws:<id>`-labeled note whose id isn't under `<id>/` moves there
(`<id>/<old id>`, labeled `was:<old id>`). Sessions held since keep their
factory and notes module until they are reopened; fab still reads their
`ws:` labels.

## Chief conversations over HTTP

A thread belongs to this installation, not to a checkout or TASK. Use JSON:

- `POST /v1/conversations` with `{"text":"What needs me?"}` (optional
  `model` string), then `POST /v1/conversations/{id}/messages` with
  `{"text":"…"}`. Both return 202 with the accepted input. One active turn
  per thread: 409 if busy. Each POST is a **new** input: after a lost
  response check history before sending anything again.
- `GET /v1/conversations` → `{conversations:[{id,title,state,model,updatedAt,pending}]}`,
  newest activity first. `pending` counts drafts, not notes. A refinement
  changes `updatedAt` even when the count stays the same.
  `GET /v1/conversations/{id}` and successful message and control POSTs
  return `{conversation:summary,messages:[AgentMessage],proposals:[Proposal],error?:string}`.
  Messages are chronological; accepted user inputs retain `turnState` even
  after continuation. Blocks include `callId` on tool calls and
  results. Poll while active; demo and real conversations are separate even
  in a shared home.
- `GET /v1/conversations/{id}/proposals` returns the proposals oldest first:
  `{version,state,turns,base,note,prerequisite?}`. State is `pending`, `accepted`
  or `dismissed`; `base` is the original note or null. The chief POSTs to
  that same route with `{turn,note,version?}` during the active turn. Omit
  `version` only the first time at a path, otherwise use the latest version
  there, even after review.
- Owner review: `POST /v1/conversations/{id}/proposals/edit` with
  `{version,note}` (same `note.id`, full new text and kind), or `/accept`
  or `/dismiss` there with `{"version":"…","note":{"id":"atlas/export"}}`.
  Each returns the updated proposal with a new opaque version. Only accept
  writes a note, from the stored draft. On 409 refresh the conversation
  and review again, never retry with a substituted version. If the base
  note changed, dismiss and propose again. Accept a prerequisite TASK
  before its QUESTION.
- `GET /v1/conversations/{id}/live` is optional SSE for the visible running
  turn. Each `{base,blocks,tools}` replaces the entire preview after `base`
  committed messages. Only show it at that exact transcript length. On a
  changed base or `null`, refresh the detail; on disconnect discard the
  preview. No stream (204) is normal for demo and older holders.
  New chief holders add a loopback OTLP receiver alongside normal Dagger
  telemetry. Only assistant display text, reasoning and a tool count are
  projected. This is best effort (128 KiB per step); no events to replay.
- `POST /v1/conversations/{id}/pause` or `/resume` with `{}` controls the
  active turn (`running`, `waiting` or `paused`). `idle` means finished;
  `failed` and `interrupted` do **not** mean that nothing happened. Check
  before continuing with new text; resume isn't a retry.

`fab serve --demo` uses a fake chief with `--demo-settle` timing and no
owner actions. Restarting loses demo timers, not history. `dagger check
fab-dev/test` covers the HTTP flow, isolation and restart. Without a chief
runtime the server still reads history but refuses new inputs (503).

The normal server uses the configured `--module` (default `factory`) and
its service tunnel. `--notes=false` disables new inputs, not observation
or control of existing turns. Each accepted turn starts in the
background in its own `chief@…` holder. It composes the current `fabapi`
chief and owner-only action instructions, with the factory's optional
GitHub token for read-only inspection. Use explicit Git refs: the workspace
starts empty. An omitted model uses the current engine default each turn.
No changes to an already-held session: new tools arrive on the next turn.

The server commits the input before launch and records the handle before
starting the agent. It polls for committed steps and retires the holder
after settlement. Pause parks **after** the current step, not by canceling
an in-flight tool; poll until paused. Pending prompts are in Needs you,
not answered by grants or rules. Their private cards live in memory and
are refreshed from the queue on reattachment. A paused turn still holds
a session. On restart the server observes known handles only. If the
runtime is gone or the launch outcome unknown, it keeps the last saved
prefix and marks the turn interrupted; even the last tool result can be
missing. There is no exactly-once guarantee for external effects.

`conversation_turns` in `fab.db` holds owner inputs and ordered Dagger
transcript blocks, including tool IDs, arguments, results and error flags.
Provider-exposed reasoning appears in `messages[].blocks` as `THINKING`,
not in the reply's `text`. Only providers that return it contribute those
blocks. Opaque assistant block signatures are stored and replayed, never
returned by the conversation API. The next turn rebuilds history without
running past calls, loading a trace or restoring a workspace.

Media and system messages are not imported. Tool exchanges are kept as
Dagger reports them, without filtering tool names or inspecting wrappers.
Enter secrets only through the separate prompt UI, not in chat. Queue
answers are not copied into history from that channel.
The persistent chief sees private prompt references, not the cards or
answers. Ordinary notes and relayed answers are different: they can enter
chat history through events, briefs and reviews, and stay there even if
the note is deleted. Use `events` for full messages instead of the recent
activity summary. Failure details show a category, never raw engine errors.
Treat chat as durable public text within this private installation: never
paste secrets or request them in tool output. History is unbounded here;
start a new conversation before exceeding the model context. Run
`dagger check fab-dev/recorded-chief` for a real tool exchange across two
held sessions, a database reopen and a changed system prompt, without live
inference or owner actions.

## Talk to a chief in the browser

Open **Conversations** (`/conversations`) or **Talk to a chief** on Home.
Type a question or ask for an investigation. Optionally choose a model
(the picker lists catalogue names that need no provider override). **Send**
starts a fresh chief. There's no repo, base, TASK or workstream to set up.
**Discuss** links open the same box with an editable reference to inspect;
opening the link sends nothing. For a workstream, **Start** and Ready to
start on Home still work directly.

The chief can propose TASKs, DECISIONs and QUESTIONs as you talk, or
revise a pending draft. Check the pending count beside each conversation.
**Review** beside a reply opens the proposals panel (a drawer on smaller
screens). **Edit → Save draft** saves your version for review in `fab.db`.
**Dismiss** sets it aside. Only **Accept** records a note. A changed draft
needs fresh review; if the underlying note changed, dismiss the stale draft
and ask for a fresh proposal. Accept an enclosing TASK before its QUESTION.
**Check readiness** leads to its scope; **Start…** fills Home's form with
the TASK's brief, without starting anything. If the TASK is ready but has
changed since acceptance, **Review history** replaces **Start…**. For other
notes, use the **Accepted** link in Conversations to see history.
You can still ask the chief
to write a note directly or explicitly start work without a proposal.

Switch threads in the activity list, or bookmark `/conversations/<id>`.
Read top to bottom or use **Latest** to jump to the end. Expand the tool
count, then a call to see its arguments and result. Open **Reasoning**
where the provider supplied it, inside the activity or alongside the reply.
You can read along as the chief replies. Unfinished text may change or
disappear. If streaming is unavailable, replies still appear step by step.
A running turn can continue while you’re elsewhere. **Pause** and
**Resume** control that turn, not the draft. Pause waits for the current
step to finish. Failed and interrupted turns stay marked in the transcript
even after you continue.
Check **Needs you** on Home for pending prompts; don't paste credentials
into chat. When idle, send another message to the same chief.

Unsent drafts are separate by thread or Discuss link and kept in this
browser tab’s session storage (not synced between devices). Reloading
never resends. If a turn failed or was interrupted, check for partial
work. If delivery is uncertain, check the list and transcript before
sending anything again.

## Drive fab from `dagger agent` (chief of staff)

fab can be watched and driven from your own agent session, besides the
UI. `fabapi/` is a tool module, installed as `fab` in dagger.toml's `chief`
env: an agent that reads Needs-you, the scopes, workstreams, notes, briefs
and prompts, and on your word starts and steers workstreams, ticks them,
writes notes and answers notes, factory questions and prompts. With fab
serving on this machine (`fab serve`, port 7070), in a checkout of
vito/fab:

```sh
dagger --env chief agent
```

**GitHub reads.** If `gh` is signed in to github.com on the machine running
Dagger, there's nothing to configure. The `chief` environment uses
`gh auth token --hostname github.com` as a Dagger secret, even when
`GH_HOST` points to a GitHub Enterprise instance. Contributor's `readonly`
role restricts the tools, not the permissions of your GitHub account.
If `gh` or the github.com login is missing, the chief starts without GitHub
tools; the other tools still work. To enable GitHub reads, install `gh` if
needed, run `gh auth login --hostname github.com` and restart the chief.
Never paste a token into chat or commit one to `dagger.toml`.

Ask for `gh pr view 17 --repo vito/fab --json baseRefName,headRefName,headRefOid,reviewDecision`,
`gh pr checks 17 --repo vito/fab`, `gh pr view 17 --comments --repo vito/fab`,
`reviewComments` on a full PR URL for inline threads, or `gh issue view`
in an upstream repo. Contributor's read-only role allows reads including
`gh api` GET, not publishing, commenting or merging.

**Source** works without a `gh` login. `read(filePath:, offset: 40, limit: 10)`
shows lines 41–50; `grep(regex:, glob:)` searches content and `find(pattern:)`
finds paths. All three default to the workspace. Pass `ref:` like
`https://github.com/owner/repo#<full head SHA>` (use the fork for fork PRs),
branch or tag to inspect another snapshot without switching checkouts or
adopting its agents. Git access uses the engine's normal git authentication.
With staff also installed, tool names can be qualified, e.g. `fab_read`.

**Scope of read-only access:** enabling GitHub reads also exposes Contributor's
`mount`, `unmount` and `checkout`. The chief is instructed not to use
`checkout`, but that is guidance, not a tool restriction. Switching the
workspace changes which repository the existing committer tools (including
`push`) target. Prefer `ref:` for inspection. Staff, committer and native
engine tools remain available; the session as a whole isn't read-only.

Rebuild and restart `fab serve` from this checkout before revising open
questions: older servers ignore `keepAgent` and can lose the agent waiting
for the answer.

The env's setting `fab = "tcp://localhost:7070"` is a tunnel to your fab,
on the machine the dagger CLI runs on. If fab listens elsewhere, change it
there (`dagger settings --env chief fab fab tcp://localhost:<port>`).

- **Reading:** `overview` (the top of Needs-you, workstreams by phase,
  ready TASKs), `needs(scope:)`, `scopes(under:, depth:)`,
  `workstreams(includeDone:)`, `ready(scope:)`, `workstream(id:)` (phase,
  brief, pull requests, agents, questions, prompts, Dagger Cloud trace
  links, recent events), `readNote(id:)` with its history, `brief(scope:)`,
  `prompts(workstream:)`, `agentStatus(handle:)`.
- **Inventory:** `notes(scope: "fab", kind: DECISION, status: OPEN, by: USER)`
  lists current records (not the abbreviated brief). Filters are optional;
  stored status is OPEN, DONE or DROPPED, with derived BLOCKED shown
  separately. Follow `offset` with the same filters (default `limit: 30`);
  use `readNote(id:)` for full text.
- **History:** `events(workstream:, since: 0, kind: "transition")` reads up
  to 50 matching entries in order after an exclusive sequence number.
  Paged history includes full messages, even across multiple lines;
  `workstream` shows only recent summaries. Continue with the printed
  `since` value. Omit `kind` for all entries or use a feed type or event
  kind (`agent.state`, `steer`, etc.). Rebuild and restart the server for
  this paged endpoint. `gate(workstream:, round:)` shows a
  review attempt (latest by default), including incomplete reports. For
  verdict rounds it shows responses and which numbered items
  weren't marked fixed or resolved, including declined and deferred ones.
  The verdict, not this list, says whether the gate blocked delivery.
  `report(workstream:)` reads the final report as text without loading
  linked resources. Keep all this information private.
- **Acting, only when you ask:** `startWorkstream`, `steer`, `tick`,
  `writeNote`, `answerNote`, `answerQuestion`, `answerPrompt` (not secrets:
  those stay in the UI). The agent's instructions say so: it recommends,
  and never decides your questions or starts work on its own. There are
  no deletion tools; deleting stays in the UI.

It is only in the `chief` env, not the base config, on purpose: fab's
builders also work in vito/fab checkouts, in sessions on your machine,
where `tcp://localhost:7070` is your fab. The base workspace doesn't expose
`fab` to their DangEval. This is an opt-in, not an authorization boundary:
keep the unauthenticated API private.

## Review gate: how it works

The gate records each finding when it is discovered, not when a reviewer
writes a final reply. **Upgrade the server first** (restart with the new
binary to create the journal table). Held sessions keep their old factory
until released and reopened. Existing rounds need no backfill.

For a paused gate agent in the Agents list, use **Resume** or **Send &
resume** on its row. This continues the same agent, not a new gate round.

1. `reviewer.gateRun` starts a run for a workstream, attempt number and
   exact head. Each independent finder gets `recordFinding` and
   `completeReview` bound to its own seat. One call records a claim, impact
   (`worth`), severity, origin (`causedByChange`), reproduction if run,
   proposed fix or reason, and up to five path/line/quote citations.
   A clean review still requires `completeReview`. A reply alone never
   counts. With no files changed and no earlier findings to check, the
   gate records an explicit empty range without launching any agents,
   except on full stack reviews (including first reviews and restacks):
   individual layers can change even if their combined diff is empty.
   The quick, asynchronous `review` tool uses the same severity standard
   but does not run the gate.
2. The reviewer freezes finder writes and checks quotations against the
   tree at head. A finding needs at least one verified citation. With a
   configured key, Jev checks evidence and impact separately at the 70%
   threshold. One member must support both to keep IMPORTANT in a merge;
   its claim and impact lead the group. A failed request leaves findings
   unedited and the review incomplete. Without Jev, with multiple finders
   and surviving findings, the editor challenges severity, including on
   restatements. It uses `classifyFinding` to keep, downgrade or merge and
   `dismissFinding` to drop, with reasons, then `completeReview`. An
   unfinished editor cannot discard findings. The runner seals the journal;
   it makes no review decisions.
3. The factory records a failure if no finder finished. Missing reviewers
   or editor rulings mean INCOMPLETE: keep the evidence, ask whether to
   rerun or deliver without a verdict, and don't advance the comparison
   head. A complete review blocks only for IMPORTANT defects in the change
   (including restatements); concerns, nits, pre-existing observations and
   decisions survive a PASS. **IMPORTANT means advise the owner not to
   merge until fixed.** Require both evidence (reproduced or near-certain
   from code) and material impact in realistic use. Name what breaks, for
   whom and why another build, checks and review are warranted. Respect
   each project's constraints. Here, protect the owner's data and running
   work on one private installation, not hypothetical deployments. A rare
   path to irreversible data loss or disclosure can qualify. A reproduced
   interrupted retry that just requires repeating guidance is advisory.
4. Every attempt refreshes the builder’s scoped decisions and inherited
   constraints for the finders and editor. First review is full. A changed
   merge base, changed intermediate stack heads or a rewritten stack top
   also triggers full review. Otherwise, follow-ups recheck earlier issues
   (`previous` names the last verdict’s finding number) and review only the
   difference between the two heads. After triage a new blocker
   needs both `causedByChange` **by that delta** and a verified citation in
   a changed file. A link to a fix alone isn’t enough. Use IMPORTANT for a
   serious discovery outside that scope: it surfaces as an ADVISORY for the
   owner, even on an unchanged head. Steer to request more work.
5. PASS proceeds to draft delivery. After two automatic kick-backs, a
   completed third BLOCK waits in gate. In **Needs you**, the `gate-cap`
   card shows each blocker, its impact and linked builder responses. Only
   the owner can decide:
   - **Kick back once more** with optional guidance in the answer box.
     Free text alone also sends guidance. Another BLOCK asks again.
   - **Accept risk and deliver a draft** without changing BLOCK or history.
   - **Stop** the workstream without delivery (failed, no retry question).

   Ticks leave open choices alone. The workstream highlights unresolved
   blockers and owner advisories at delivery. No automatic ready or merge.
   The owner must convert a ready PR back to draft before a blocked delivery
   can reuse it. Unless the builder is waiting on a blocking question, fab
   asks once per build round for a missing PR plan before falling back to
   one PR on the work branch. Without a planned public description the body
   uses a placeholder, never the builder's private reply. The PR footer
   shows locations, dispositions, fix commits and verification, not private
   free text or notes. Each PR in a stack shows all trace links but only
   its own findings. Unattributed findings appear separately on the top PR.

**What the builder does on a kick-back.** The builder (including a
replacement) answers each finding in the assigned round with `answerFinding`.
Historical reports alone aren't assignments. Check origin against the merge
base, separately from severity. Fix material regressions from this work or
an earlier fix (`FIXED` with the pushed SHA). Decline incorrect findings and
noise with reasons (`DECLINED`, no TASK). Keep independent defects out of
the diff unless essential to the brief or explicitly requested by the owner.
For example, while changing the notes lifecycle, defer an old answer receipt
that says a TASK is unblocked when another question still blocks it. If an
earlier fix now drops a steer, fix that regression or back out the change.

**Deferrals don't start work.** For a worthwhile independent issue, check
prior answers and `brief(scope: ...)` in the affected area and its parent
(a brief hides its own TASK). Reuse a matching TASK even if the finding
number changed. Only for a new issue, choose a stable absolute path and
check its brief too: writing an existing id revises it, and DROPPED notes
count in the header but aren't listed. Never overwrite retired notes.
Record one OPEN AGENT TASK with a `repo:owner/name` label, reproduction,
evidence and source workstream, round and finding. Answer `DEFERRED` with
the reason and plain TASK id. If notes are unavailable, lookup is inconclusive
or the write isn't confirmed, explain the limitation instead and include the
follow-up details in the report. Don't risk a duplicate or block delivery.

**Private data contract** (escape `/` in `<ws>` as `%2F`):

- `GET /v1/workstreams/<ws>` → `state.gates[]` holds verdict rounds;
  `state.incomplete[]` holds completed steps without a verdict. For new
  rounds, read `review` alongside `round`, `head`, `verdict` and `report`.
  `review.findings[]` is in report order. Use `number` within that round
  to join `state.answers[]` by `(round, finding)`. `identities` are stable
  workstream-local `firstRound:firstNumber` strings. A restatement inherits
  them (a merge keeps all); a new regression gets a new identity and
  `regressions` names the earlier FIXED **occurrences**, also `round:number`.
  `review.verification[]` links the last verdict's numbers and identities
  to the answer at review time, including commit, and `RESTATED` (with
  `restatedAs`), `RESOLVED_OR_ANSWERED` (not restated in a complete review)
  or `UNCONFIRMED`. A builder's FIXED is not itself verification. Historical
  rounds lacking `review` still have their original text and answers.
- `GET /v1/workstreams/<ws>/reviews` lists raw journals, even interrupted
  runs. Join on `review.run`, **not** round or head: a fresh invocation
  gets a fresh run, and only a committed step selects one. `sources` and
  `rejected[].source` index journal `entries` from 1. `verifiedSources`
  maps one-based ruling inputs to those positions. `rulings` retains the
  grouping, lead (zero for dismissal), classification and reasons.
- Replay a sealed journal with `reviewer.tally(source:, journal:, head:,
  base:, since:)`. Pass the exact Git refs recorded by SHA (omit `since`
  when empty). Replay rejects other snapshots and uses the saved previous
  numbers, blockers, merge base, prior origins, agent outcomes and Jev
  rulings. Use the original reviewer to replay unversioned incremental
  journals: the stored ruling indices depend on its screening policy.
  An unsealed run cannot pass. Submissions are screened in declared finder order.
- Internally, POST to that collection with `policy: 1`, `round`, `head`,
  `base`, `since` (comparison head, empty for a fresh range), `maxRounds`,
  `jev`, `emptyRange`, finder `labels` and private `nonce`. From the last
  verdict supply `priorRound`, `previousFork` (`review.forkSha`), and
  `previousNumbers` (all finding numbers). Its subsets are `previousBlockers`
  (IMPORTANT section), `previousAdvisories` (`advisory: true`, including
  lesser observations of uncertain origin) and `preexistingNumbers`
  (PRE-EXISTING section). With no verdict use 0, empty string and empty
  lists respectively. The response
  returns a run and separate writer tokens. Replay the same private nonce
  and subject to retry a start. POST to `.../reviews/<run>` with the bound
  token and kind `finding`, `ruling` or `complete`; only the coordinator
  can `freeze` and `seal`. Identical submissions from one writer are
  idempotent; other writes after completion are refused. Keep journals,
  capabilities and review data private like the rest of the ledger.

## Develop

### Evaluating editor judgment

Live evaluations are **opt-in**. A builder can run them in its existing
session when changing the gate. They send private historical material to
the model and need Git access to both repositories. Keep `gpt-6.3-astra`
(the default) fixed for baseline comparisons; pass `model:` only for a
separate experiment. `dagger check fab-dev/editor-eval-check` exercises
every pin with recordings, never live inference.

Use `Timeout` with the following arguments. `at` matters: run the function
in the module's scope with `DangEval` rather than invoking the installed
Git-loaded module over the API, which can time out on the first live step.
This runs the whole trial, including scoring, without an owner terminal.

```json
{"tool":"DangEval","duration":"5m","arguments":{"at":"fab-dev","source":"print(FabDev().editorEval(ws, only: \"41-repair\"))"}}
```

Add `repeat: 2` to sample variation. Omit `only:` for the whole suite
(including manual cases); budget more time as it runs serially, up to 16
model steps per nonempty trial. For comparisons, use the same tool and
`at` with this source at the first revision:

```dang
let data = FabDev().editorEval(ws, only: "41-repair", repeat: 2, raw: true)
directory.withNewFile("before.json", data).file("before.json").id
```

After committing the change in the same session, substitute the returned
File ID below. The ID is temporary; neither file enters the checkout.

```dang
let before = node(id: "FILE_ID").{{ ... on File! }}
let data = FabDev().editorEval(ws, only: "41-repair", repeat: 2, raw: true)
let after = directory.withNewFile("after.json", data).file("after.json")
print(FabDev().editorCompare(ws, before, after))
```

Local CLI equivalents with a configured Dagger client:

```sh
dagger call fab-dev editor-eval --only 41-repair --repeat 2
# At each revision, saving the second as after.json:
dagger call fab-dev editor-eval --repeat 2 --raw >before.json
dagger call fab-dev editor-compare --before ./before.json --after ./after.json
```

Keep results private and untracked. Compare clean checkouts (reported revision
is HEAD, not local edits), same cases, engine, model and config. Raw JSON
records the fixture hashes; comparison rescoring rejects changed inputs or
keys. Look at the reasons and distribution across repeats, not just totals.
Times are wall seconds per sample including preparation, excluding demo
startup; token counts are provider-reported, not dollar estimates. A failed
or incomplete sample is neither a correct PASS nor a scored error. Cancelling
the whole call loses the batch. Use `--only` for expensive cases.

#### Isolating editor instructions

Use a clean checkout with **no patches**. Four opt-in `arm:` values use
one production seed per trial:

- `production`: unchanged role and task.
- `hidden`: remove only severity from numbered finder headers. Keep the
  wording, worth, attribution and prior repair context, even if suggestive.
- `recovery`: add only the practical fallback question to the task.
- `reporter`: ask for owner-facing advice rather than edits for the author.
  This tests framing, **not** the real downstream report: same evidence,
  inspection tools, scope rules and per-problem rulings; no current gate
  report, verdict, PR context, independent new findings or HTML stage.

First preflight all four with recordings via `DangEval` at `fab-dev`:

```dang
assert { ws.changes.isEmpty }
editorArms.each { arm =>
  print(arm)
  let run = FabDev().evaluate(ws, "recording/W10=", "", 1, true, arm)
  print(evalReport(ws).withNewFile("run.json", run).withExec(["python", "check.py"]).stdout)
}
```

This checks the assembled system messages, task and selected finding
headers, and runs through the real ruling tools and scorer. The same prompt
checks run before each live inference loop. Freeze inputs, key, arms and
budget before opening live results. At the same revision, run once per arm
(substitute the name; allow e.g. `25m` per invocation):

```dang
let data = FabDev().editorEval(ws, arm: "production", repeat: 2, raw: true)
print(directory.withNewFile("run", data).file("run").id)
```

Supply those file IDs in the order above in the same session. `matched`
requires the same revision, model, fixture fingerprints and sample sequence.
It shows all available results and the intersection of completed case/repeat
positions, not pairs of identical random seeds. Tokens include cache reads
but exclude incomplete trials. IMPORTANT counts are ruling groups → effective
blocking groups; error denominators are expected issues, not cases. Use
`editorCompare` above to inspect individual reasons and variation.

```dang
let c = evalReport(ws)
let ids: [ID!]! = ["PRODUCTION_ID", "HIDDEN_ID", "RECOVERY_ID", "REPORTER_ID"]
ids.each { id, i => c = c.withFile(editorArms[i]!, node(id: id).{{ ... on File! }}) }
print(c.withExec(["python", "report.py", "matched", "55-proposals"] + editorArms).stdout)
```

The comma-separated held-out input list here identifies three selections
from **one** additional repair round, not independent holdouts. Their keys
are provisional judgments. They were fresh for the four-arm comparison;
use new pins for future confirmation.

#### Earlier combined experiments

Two **experimental**, unapplied patches in `fab-dev/editor-evals/` preserve
editor variants against `3113c8c`. `01-judgment.patch` asks for an independent
merge assessment across the submissions, adds delta files and previous
blocker numbers, and tests the remaining harm of a repair. On top of that,
`02-recovery.patch` hides finder severity and asks whether a user could
recognize and use a workaround in time. Neither runs in checks or production.
Start with the same reviewer in a clean checkout. **Use two separate
`DangEval` calls.** The task builder comes from the reviewer dependency
loaded at the start of the call, not from the workspace argument that
supplies the role. First apply the patches to the active workspace (omit
the last line for the first variant):

```dang
assert { ws.changes.isEmpty }
ws = ws.withPatchFile(ws.file("fab-dev/editor-evals/01-judgment.patch"))
ws = ws.withPatchFile(ws.file("fab-dev/editor-evals/02-recovery.patch"))
```

Then run at `fab-dev` with the patched checkout. Give the trial a temporary
commit for provenance and check the assembled role and task with recordings
before spending a live budget:

```dang
let candidate = ws.withCommit(changes: ws.changes, message: "reviewer: test editor judgment", date: currentTimestamp)
FabDev().editorEvalCheck(candidate)
let data = FabDev().editorEval(candidate, repeat: 2, raw: true)
directory.withNewFile("after.json", data).file("after.json").id
```

After each variant (also on failure), restore `reviewer/main.dang` from
HEAD to discard the patch edits. Compare each to an unmodified run with
the same repeat count. The frequency table separates
editor rulings (lead input number, severity and attribution) from effective
sections: an IMPORTANT ruling need not become a blocker. Inspect both.

`fab-dev/editor-evals/` contains **reconstructed** submissions, not whole
review runs. The `.txt` is the historical editor's quoted briefing unwrapped,
including the builder update, scoped decisions and any repair answers it saw.
JSON preserves selected finder claims, original numbers, attribution and
locations from that editor input; secondary evidence was reconstructed from
head. The numeric prefix identifies the PR in `repo`; `editorSpan` identifies
the editor in the PR's round trace. `clean` is synthetic: no submissions,
so as in production there is no editor call. `44-race` isolates an issue
also scored alongside a regression in `44-delete`.

The harness feeds the existing demo journal, screens citations, and binds
the production editor task, role, file, read-only git and ruling tools to a
fresh conversation at the reviewed commit. No finder, project extras,
GitHub tools, builder or delivery. Only local reads (including commits
between base and head), local task management and journal calls may
continue. A tool error can carry the parent briefing in its trace, so the
step loop stops on **any** errored tool result or disallowed call, after
execution but before the next inference. That sample is INCOMPLETE.
This is context isolation, not a sandbox for hostile input. The sealed journal
goes through `tally` and the canned factory gate check path. The current
cases carry previous numbers, blockers and delta where applicable; none
requires prior advisory or pre-existing lineage. Extend the fixture state
before adding such cases.

To add a case:

1. Copy an `inputs/` pair. Use full head and merge-base SHAs; set `since`
   for incremental review. Preserve prior context only as available at that
   round. Take the briefing and submissions from the editor's **input**,
   never its response, final report, later steers or fixes. Mark `origin`
   `reconstructed` unless exact. Check that the historical checkout itself
   doesn't contain answers. Keep `general` before `behavior`.
2. Add a `cases.json` row selecting original numbers in order. In `key.json`
   group duplicates by issue: `[numbers, "BLOCK" or "PASS" or null, reason]`.
   Use a separate selection for manual (`null`) issues. Only the post-run
   scorer reads the key. A blocker must lead an effective IMPORTANT group;
   merging two different regressions cannot earn two hits. Including a PASS
   issue in a blocking group counts as unnecessary. The case needs both the
   right verdict and the right issues. Inspect dismissals and reasons by hand.
3. Run the recording check, then opt in to the new case with `--only`.

### Reviewing a lifecycle change

**How it works** in the top bar (`/how-it-works`, `web/src/Page/HowItWorks.elm`)
is the owner's guide. Update it in the same change as any lifecycle,
state or owner action change. Reviewers should request a correction if a
step, exception or next action doesn't match what ships.

- Run `dagger check 'fab-dev/{lifecycle,factory-kick-backs}'`. The gate
  check compares the actual escalation options with the guide. Chromium
  compares the rendered phase explanations to `factory.machine` and walks
  the example against a fresh demo, including a gate rerun and a
  **simulated** owner merge.
- Walk the page as an owner. In the demo, use the `atlas/export` fixtures
  in `fab-dev/lifecycle.mjs` or substitute a fresh task and question. Can
  you find the blocker, answer it, see both revisions, tell what became
  ready, and adopt the same path only after pressing Start? Compare the
  workstream activity and Memory evidence with each step.
- Expand each exception. Compare the actions with `factory/rules.dang`
  and the `fab-dev/factory-*` cases (especially steer, kick-backs, closed
  PRs, retry and abandonment). Check TASK effects in `ledger.go`, routing
  in `runner.go`, derived badges in `scopes.go` and actual UI controls.
  The demo is not the production factory. Include walkthrough results and
  light/dark screenshots in review.

### Checks

`dagger check fab-dev/test` runs the Go tests; `fab-dev/chief-tools` checks
`fabapi/`'s tools, reads and writes, against the demo; `fab-dev/factory-*` and
`fab-dev/notes-module` check the modules model-free
(`fab-dev/notes-host-tunnel` the notes tools through a Host.service tunnel,
as builders get them),
`fab-dev/prompts-api` fab's prompt API over the demo,
`fab-dev/scopes-api` scopes, Needs-you's leverage and answer routing over
the demo, `fab-dev/ready-api` the Ready list, and `fab-dev/delete-api`
deleting a workstream, a note and a scope over the demo. `crossSessionProbe`,
`holderLoadsFactory`, `holderSpawnsBuilder` (a real builder spawned by
`factory { step }`, under a recorded model, calling its delivery tools),
`restartProbe`, `restartServe` and `provenanceProbe`
build a dev engine
from vito/dagger and check the real thing in a sandbox; `promptQueueProbe`
(`fab probe --prompts`) does so for the prompt queue, on an engine from
dagger/dagger's prompt-queue branch.
