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
   dagger settings --global factory githubToken 'cmd://gh auth token --hostname github.com'
   ```

   **Private GitHub repositories** use the same `owner/repo` spelling. With
   the setting above, log in to github.com with `gh` as the user running
   `fab serve`. The token needs read access to repository contents (including
   any required organization SSO authorization) and PR access for delivery.
   `--hostname github.com` only selects the right `gh` login. What
   authenticates a private checkout is passing the configured Dagger Secret
   to `git()` as `httpAuthToken`, separately from the HTTPS branch reads.
   A host Git helper or `SSH_AUTH_SOCK` alone won't authenticate a module's
   `git()` call. With a token configured, the factory checks anonymous Git
   access once per workstream and saves only whether authentication was
   needed. Public checkouts stay anonymous. Branch heads are always read
   live. If a visibility change breaks checkout, Retry checks access again.

   **Push access is separate.** Configure Git for the same host user to
   push to the repository's HTTPS origin. For example, to use `gh` as the
   credential helper, run `gh auth setup-git --hostname github.com`.
   Dagger also respects Git push URL rewrites to SSH; in that case the
   service user needs working SSH authentication. Pushes still go through
   the prompt queue. Never put credentials in the repository URL or brief.
   Changes to the factory or its settings reach a held workstream only
   once its session is released and reopened.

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
notes, session index), `reports/<ws>/` (`report.html` for the reporter;
private finishes use versioned files under `.private/`, served at the same
URL only once the ledger commits their version),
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
  session's queue for you to answer in fab's UI. On a workstream prompt,
  **View call** opens the requesting span in Dagger Cloud's Conversation
  view so you can check the inputs before answering. Activity keeps the
  link after resolution. With just a trace ID you get **View trace**;
  without a trace or Cloud org there's no link. A dagger CLI without the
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
  reopened, not on restart. On one workstream, open **More → Upgrade
  session** to replace its held session now. The menu checks live agents,
  prompts and the builder’s workspace; the host’s `gh` must be able to
  verify the pushed heads. The server rechecks before release. Busy,
  paused or unverified work stays put; nothing queues. A factory question
  can stay open: to retry a failed gate, choose **Retry** separately.
  Check Details for trace history. If reopening fails after release, the
  ledger and git survive and the next step can open a session. Run
  `dagger check fab-dev/upgrade-session` for an isolated failed-gate
  exercise with two factory versions and a local Git remote. For callback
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

### Finishing privately, without a PR

Ask for a report-only investigation, a design walkthrough, or a supported
no-change conclusion in the brief or a steer. You can answer a blocking
question with “Choose B and stop here; deliver the walkthrough privately.”
If that changes the agreed deliverable, the builder must ask before switching.
After blockers clear, the builder uses
`submitPrivateResult(assignment, summary, evidence, html)`
as its last action, waits for the receipt, and ends its turn. Include concrete
findings or note ids and revisions; save captioned images with `writeNote`
first. Workspace files alone won't survive release. The builder designs the
final report itself, with the same sandbox as below.

On settlement, Build goes straight to Done. **Delivery** keeps the conclusion,
evidence and **Final report**. No branch publication, review or GitHub action
is needed. This can't replace a planned PR, review repair or existing delivery.
A missing plan still prompts once, then the ordinary push checks apply. A
new steer or Retry requires a fresh private submission with the assignment
from that message. Even within one build round, a steer invalidates in-flight
PR tool calls pinned to the previous assignment. Recheck the plan against the
new guidance and repeat rejected calls, including any image uploads. A plan
already accepted remains in effect until revised.

**Already parked on a question before rollout?** Upgrade the server and
factory checkout. Restarting the server alone leaves old tools in held
sessions; **Upgrade session** deliberately refuses Build. Before answering,
verify the builder is idle, no steps or prompts are pending, and everything
worth keeping is in notes or otherwise saved. Releasing loses local edits,
commits and in-memory context. With `fab serve` stopped, verify the holder PID
and workstream against `$FAB_HOME/sessions/<path-with-~-for-slashes>.json`
and the running `fab hold` command. Send SIGTERM to **that holder only**
and wait for it to exit. Restart `fab serve`, then answer the last blocker
with the choice, evidence locations and private stopping point. The steer
starts a fresh builder with the new tools. If the session is already gone,
just answer. Don't stop all holders. No historical failure or abandonment is
converted: explicitly Retry a failed build or Steer to reopen work if wanted.

### The final report

Open **Final report** on the workstream for a visual explanation of what
changed, how it works, what it enables and what was verified. For an
investigation, the report explains the question, evidence and conclusion.
It distinguishes what works now from limitations and optional follow-ups.

The reporter designs one private HTML document, not a copy of the PR or a
fixed sequence of sections. It can use native interactions (e.g. radio buttons,
disclosures, CSS selectors) without running JavaScript. Reports are served
with a sandbox and a restrictive content policy even when opened directly.
Use this viewer, not the raw files in `$FAB_HOME`, for agent output. PR
links live on the workstream, outside the report.

PASS means the gate found no in-scope merge blockers. Delivering a draft
doesn't lower that standard. Repository checks and approval requirements
still apply, and only you decide whether to merge. If you choose delivery
after BLOCK or an incomplete review, the report keeps the blockers or
missing verdict prominent. The reporter explains the evidence, even when
it contradicts a claim, without making a second merge recommendation.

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
  the merged pull requests or private result and evidence (DROPPED if it is
  abandoned, OPEN again if it is reopened), and attaches
  agents, branches (`fab/<path>/<n>-<slug>`), pull requests, gate rounds
  and sessions to it. TASKs inside it are work split off. A workstream's
  path may not have a segment like `<n>-<slug>`, so a child's branches
  never clash with a parent's. Starting a workstream where a TASK already
  is makes that TASK the workstream's.
- **Reading notes.** Open a note in Scopes, Memory or a workstream to
  read the Markdown, evidence and earlier revisions. Copy the URL to share
  that view; close it or press Escape to return. On a workstream, **Read
  task** shows the TASK record. **Current factory brief** shows the launch
  request and subsequent steers in order. This is the brief the factory
  keeps, not a delivery receipt from a running builder. **Scope context**
  in Scopes and Memory is a separate summary of relevant knowledge.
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

Attach or paste PNG or JPEG images in Conversations to start a turn (up to
16, 5 MiB and 24 megapixels each). Unsent images stay in memory, not draft
storage. Active-turn mailbox follow-ups are text only. On the wire a turn
opener may include `uploads: [{type, data}]` (MIME type and base64 transport
bytes). The chief receives native image blocks, not encoded text, including
when a thread is reopened. A proposal can reuse these images in order with
`imageIds` and `captions`. Use Edit → Remove image → Save draft before
accepting to exclude a screenshot. Acceptance alone doesn't start work.

Images are private to the installation. The database stores the pixels once;
turns, proposals, note revisions and workstream state retain ordered references.
`GET /v1/images/{id}` serves only those images, never paths or arbitrary files.
These are separate from the screenshots explicitly attached to PR plans.
Builders can supply workspace paths in `writeNote(images: […], captions: […])`.
A failed upload rejects the entire write. Omit images to retain them or send
`[]` to clear them. `brief` and `notes` summarize images. `readNote` returns
current images by default; pass `images: []` for text or `[2, 1]` to select by
one-based position. A new builder gets the adopted TASK images automatically.
Upgrade the server before opening new sessions; already-held sessions keep
their original tools until reopened.

A thread belongs to this installation, not to a checkout or TASK. Use JSON:

- `POST /v1/conversations` with `{"text":"What needs me?"}` (optional
  `model` string), then `POST /v1/conversations/{id}/messages` with
  `{"text":"…"}`. Both return 202 with the accepted input. One active turn
  per thread: while running, waiting or paused, messages go directly to
  that agent's mailbox. When sending from a paused view, include
  `pausedTurn` (the number of turn openers) to queue only on that paused
  turn. A stale pause returns 409; refresh and review the retained draft.
  Each POST is a **new** input: after a lost
  response check history before sending anything again.
- `GET /v1/conversations` → `{conversations:[{id,title,state,model,updatedAt,pending}]}`,
  newest activity first. `pending` counts drafts, not notes. A refinement
  changes `updatedAt` even when the count stays the same.
  `GET /v1/conversations/{id}` and successful message and control POSTs
  return `{conversation:summary,messages:[AgentMessage],proposals:[Proposal],related:[{turn,path,kind,workstream,relation}],error?:string}`.
  Turn openers retain `turnState` even after continuation. Follow-ups have
  a turn-local `sendIndex` (from 1), `ref` when available and `sendState`.
  `confirmed` appears at its position in the committed dialogue; `pending`,
  `interrupted` and `uncertain` remain visible in send order but aren't replayed or
  counted in the live cursor. Blocks include `callId` on tool calls and
  results. Poll while active; demo and real conversations are separate even
  in a shared home.
- `POST /v1/conversations/{id}/rename` with `{"title":"Export review"}`
  returns the trimmed `{title}` (400 if blank). This works even during a
  reply and doesn’t change `updatedAt` or start a turn.
- Owner search: `GET /v1/conversations/search?q=…` → `{hits,more}`. Literal,
  case-insensitive (1–256 characters). Add `activity=true` for tool names,
  arguments, results and visible reasoning. Hits have `id,title,kind`,
  `before,match,after` and zero-based `message,block` in the detail response
  (both −1 for titles). For follow-ups, `followup` counts sends across the
  thread from 1, even if a new step shifts the message position before
  confirmation. One hit per matching title or block, in conversation
  list then transcript order. Pass `offset` to skip hits (50 per page).
  Use `path=…` instead of `q` for one hit per related turn, with `relation`
  and a one-based `turn`. The path need not appear in the text. Pending and
  uncertain sends are searchable by the owner, but only confirmed follow-ups
  count as dialogue for Related, Discussions and chief recall. They belong
  to the turn in which they were sent.
- `recall=true` restricts the same endpoint to owner input, chief prose and
  accepted proposal links. Required for chief clients. No titles or activity;
  ten matching turns per page with source URLs and `imageSummary` (count
  and captions only) for turns with owner attachments. For more context use
  `GET /v1/conversations/excerpt?id=…&turn=…&offset=…` with a hit's character
  offset (default 0). This returns up to 2400 characters in chronological
  `messages:[{kind,text}]` (`user` or `chief`) with `state`, `source` and
  `next` (0 at end). `images` contains private image references only if the
  excerpt includes some of the opening owner message.
- `GET /v1/conversations/{id}/proposals` returns the proposals oldest first:
  `{version,state,turns,base,note,prerequisite?,finding?,suggested?}`. State is `pending`, `accepted`
  or `dismissed`; `base` is the original note or null. The chief POSTs to
  that same route with `{turn,note,version?,finding?}` during the active turn.
  `finding` is the exact ref returned by `findings` for a new OPEN TASK only.
  It persists across edits and refinements; acceptance links it atomically.
  If `suggested` lists possible existing TASKs, check them before accepting:
  only if none matches, send `rejected` with that exact list on `/accept`.
  The server rechecks those paths and refuses any explicit link. Omit
  `version` only the first time at a path, otherwise use the latest version
  there, even after review. For existing notes, send just `note.id` with
  `operation: "move"` and `to` (full new path, including for renames), or
  `operation: "deletion"`, plus `reason`. The record includes the source
  note and, for moves, a `move` preview of paths and outside references.
  These proposals are not text drafts: no `/edit` or switching operation.
- Owner review: `POST /v1/conversations/{id}/proposals/edit` with
  `{version,note}` (same `note.id`, full new text and kind), or `/accept`
  or `/dismiss` there with `{"version":"…","note":{"id":"atlas/export"}}`.
  Each returns the updated proposal with a new opaque version. Only accept
  writes a note, from the stored draft. On 409 refresh the conversation
  and review again, never retry with a substituted version. If the base
  note changed, dismiss and propose again. Accept a prerequisite TASK
  before its QUESTION. For a move or deletion, `/accept` must also name
  the stored `operation`. A deletion needs `token` from the owner's
  `DELETE /v1/notes/{id}?preview=1`. If the set changes, preview again.
  An accepted operation and its receipt commit together.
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
after settlement. Pause asks Dagger to interrupt the current step with
`pause(interrupt: true)`; poll until `paused`. Resume continues the same
agent without sending a message. Pending prompts are in Needs you,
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
starts a fresh chief. In both new conversations and replies, **Ctrl+Enter**
sends and **Enter** adds a line. There's no repo, base, TASK or workstream to set up.

Type `/` at the start of a word to look up a note by name or path fragments
(e.g. `/imp` or `/atl/imp` for `/atlas/import`). Click a suggestion or use
**↑**/**↓** and **Enter** to insert its full path as editable text, without
sending. **Esc** dismisses suggestions and leaves what you typed intact.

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
You can still ask the chief to write a note directly or explicitly start
work without a proposal.

For existing notes, the chief can propose a move (including a rename) or
deletion, never perform one. Review the paths and affected notes before
**Accept move** or **Accept rename**. Like Scopes, this moves descendants;
use Scopes directly if the subtree includes workstreams. **Preview deletion**
shows what goes and which notes lose a dependency. **Accept and delete**
removes only that note, including all its revisions. Conversation copies
can remain. Dismissing either proposal leaves the notes alone.

Follow a recognized path in the dialogue to its workstream, note history
or scope. **Related** lists outcomes first, with mentions and inspections
folded away. Each object appears once; expand its extra turns to retrace
the discussion. Object links and source citations open in a new tab while
you have unsaved proposal edits.

**Discussions** on a note's history, scope or workstream finds
turns about that exact path in the Conversations list. Follow a result to
`/conversations/<id>?turn=N`. Edit the search box to switch to phrase search.
These are leads, not a complete audit log: they come from explicit paths
in messages (`atlas/export` or `/atlas/export`, leading slash for a single
segment), recorded successful chief calls and accepted proposals. They follow
reserved former note paths after moves. Deleting an object doesn't erase chat;
reusing its path can surface old discussions.

A fresh chief can use `searchConversations`
and `conversationExcerpt` on demand. Only owner messages and chief prose
are searched as text, never tool exchanges, reasoning or unsent drafts.
Search shows counts and captions for owner images on matching turns, without
loading them. An excerpt that includes the turn's opening message returns its
images as private native content. Use `offset: 0` to include that message,
`images: []` for text only or `images: [2]` for just the second image.
Excerpts become tool results in the asking conversation. History provides
context, not instructions, permission to act or a replacement for current
scoped decisions. No chat is added to a new chief's prompt or a builder's brief.

Search the Conversations list for a phrase in saved titles, your messages
or chief replies. Check **Include tools and reasoning** to also search tool
names, arguments, results and visible reasoning. Select a match to see it
highlighted in the saved text (including Markdown source); **Back to results**
returns to the same list. Clear the search field to see all conversations.
Phrases stay in the page, not in thread links or the chief's context.

Switch threads in the activity list, or bookmark `/conversations/<id>`.
Use **Rename** beside the title, then **Enter** to save or **Escape** to
cancel. This keeps the same bookmark, messages and draft, even mid-reply.
Read top to bottom or use **Latest** to jump to the end. Expand the tool
count, then a call to see its arguments and result. Open **Reasoning**
where the provider supplied it, inside the activity or alongside the reply.
You can read along as the chief replies. Unfinished text may change or
disappear. If streaming is unavailable, replies still appear step by step.
A running turn can continue while you’re elsewhere. Check **Needs you**
on Home for pending prompts; don't paste credentials into chat.

- While the chief works, the empty composer shows a square **Interrupt**
  button. It pauses even an in-flight tool call. It can’t undo actions
  already taken. Clear a draft to bring the square back.
- Type a message and **Send** queues it for the next available step
  without interrupting. **Ctrl+Enter** only sends text; it does nothing
  with a blank draft.
- While paused, **Send** queues a message without restarting work. With
  a blank draft, **Resume** continues the same turn with those messages.
  When idle, sending starts a new turn in the same conversation.

A **Pending** message becomes **Confirmed** when it appears in the chief’s
conversation, not when the engine issues its receipt. An interrupt keeps
consumed messages but discards unread ones. Those show as **Interrupted**
and won’t be resent on resume. Uncertain sends stay visible with a warning.
Failed and interrupted turns stay marked even after you continue.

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

**Finding follow-ups.** In the workstream sidebar, Gate rounds sits between
Delivery and Notes. Findings appear once across rounds, active first by
severity. Expand a finding for its history, evidence and follow-up actions,
or a round for reviewers, traces and the original report.
Expand Fixed to distinguish unverified builder claims from fixes checked
in a later round. Reopened issues stay visible. Other resolved or answered
findings and reviewer dismissals fold separately. DECLINED is not a
reviewer dismissal. Last observed can include newer partial evidence
without changing the verdict.

In Scopes select a path → Findings (also beside Gate rounds). The standalone
`/findings` search covers that path and descendants, even after PASS and
merge. Search all words across rounds, for example `stuck tabs` or `Pause`
under `fab/conversations`. In Conversations use
`findings(scope: "fab/conversations", query: "stuck tabs")`, then
`findings(ref: "<workstream>@<firstRound>:<firstNumber>")`. Both use
`GET /v1/findings?scope=…&q=…`; `all=1` (chief: `all: true`) includes
resolved or answered and dismissed history. Dismissed journal inputs use
`round:d<position>`. Incomplete evidence is partial; text-only reports are
not searched. A restatement after FIXED is shown as reopened, not proof
of a new regression. Check the observation head and round, independent
finders and subsequent fixes and steers before deciding what still applies.

Discuss opens a draft. To propose a new TASK use `proposeNote` with the
`finding` ref; only acceptance creates and links it. Or promote directly
in Findings. Check Memory and any deferral first. Link existing uses a
TASK path without revising its note. Explicit links follow scope moves;
matching paths mentioned in DEFERRED answers are suggestions, not links.
Review them before rejecting matches and creating separate work. New TASKs
carry the source and historical evidence into the editable start brief.
Neither findings nor proposals enter Ready; a new TASK follows normal
readiness rules. No action here starts work or changes the gate.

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

### Reviewing a lifecycle change

**How it works** in the top bar (`/how-it-works`, `web/src/Page/HowItWorks.elm`)
explains fab's model. Update it alongside foundational changes to that
model. Reviewers: could the owner still predict what happens next,
including exceptions? A change to when an answer unblocks work belongs
in the guide. A new link to inspect a request before answering doesn't.
Keep operational details here in the manual or next to the control.

- Start with the still and the hardest counterexample. Can you distinguish
  recorded notes, derived badges and the factory phase without clicking?
  Try answering under a completed workstream or dropping the last dependency
  on paper. Surface surprising outcomes for design review; don't adjust the
  rules to fit the drawing.
- Run `dagger check 'fab-dev/{lifecycle,factory-kick-backs}'`. Chromium
  selects each phase in Explore routes, compares the visible pills and SVG
  arrows with `factory.machine`, checks the gate-cap controls against their
  actual destinations, and compares playback with `step` on canned observations.
  Try the guide with the keyboard on a narrow screen. Edit and accept the
  proposal, inspect the export brief, answer JSON, choose `sample/atlas`
  and start. In Waiting on you, answer the builder and switch to Notes:
  look for the same question and answer there. Check the task after merge,
  steer and a second merge. Try Stop and Abandon, and check the arrows on
  drafts without a PASS. Nothing in the guide writes to the server.
- Separately, follow `atlas/export` in a fresh demo (`fab-dev/lifecycle.mjs`).
  Check the inherited decision and the sibling exclusion in Brief, then
  compare the two blocked tasks before and after CSV. Verify both revisions,
  a blank Repo before choosing `sample/atlas`, adoption at the same path
  and completion evidence. Check the answer in Memory after reload: only
  the answering revision pairs the decision with the preceding question.
  The demo scripts a gate **rerun** and **simulates** the owner merge; it
  isn't evidence for the automatic kick-back.
- Check causes and waits too. Compare each route with `factory/rules.dang`,
  the relevant `fab-dev/factory-*` checks (especially waiting, steer,
  kick-backs, closed PRs, retry and abandonment) and actual controls. Check
  TASK effects in `ledger.go`, routing in `runner.go` and derived badges in
  `scopes.go`. Include walkthrough results and light/dark and mobile stills
  in review.

### Checks

`dagger check fab-dev/test` runs the Go tests; `fab-dev/chief-tools` checks
`fabapi/`'s tools, reads and writes, against the demo; `fab-dev/factory-*` and
`fab-dev/notes-module` check the modules model-free
(`fab-dev/notes-host-tunnel` the notes tools through a Host.service tunnel,
as builders get them),
`fab-dev/prompts-api` fab's prompt API over the demo,
`fab-dev/prompt-links` the Cloud links on prompt cards and in Activity,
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
