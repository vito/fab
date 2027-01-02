---
name: fab-design
description: fab's architecture, contracts and target end state — runner/factory split, workstream sessions, the factory step contract, prompts, provenance, delivery, notes, builder composition, and where the design is headed. Read before changing how fab works, not just what a page shows.
---

# fab design

fab runs workstreams through a fixed lane of phases, with one engine session
per workstream, and asks its owner only what it must. This is the as-built
design (late 2026-12), plus where it is headed. Open questions and decisions
live in notes: `brief()`.

## 1. The split: rules decide, the runner stores

| | `factory/` (Dang module) | runner (`fab serve`, Go) |
|---|---|---|
| Decides | everything: phase transitions, spawning, kick-backs, questions | nothing |
| Stores | nothing (state comes in, state goes out) | everything: fab.db ledger (events, steps, workstreams, agents, questions, notes, prompts, sessions) |
| Talks to | the engine (it runs in the workstream's session) | the engine via plain GraphQL over HTTP to session ports (no SDK); the browser via `/v1` + SSE |

Why Dang for the rules: it reads the engine schema at runtime (new engine
fields need no codegen), and spawning or reading agents is engine work anyway.
Go is the thin host for what Dang can't do: listen on HTTP, own a database that
survives an engine wipe, and hold sessions open.

## 2. The step contract

The runner calls, in the workstream's session:

```graphql
factory(fab: <Host.service tunnel>) {
  step(state: "<json>", event: "<json>", provenance: "<json>")   # observed: for checks
}
```

- **state**: the whole workstream state, owned by the factory's shapes
  (`factory/types.dang`). Its keys include `workstream {id, title, brief, repo,
  base, phase, stages, models}`, `agents`, `prs`, `questions`, `round {build, assignment,
  gate, kickbacks}`, `prs`, `answers`, `resultEvidence` and `lastBuild`. The runner stores it
  verbatim. `workstream.id` is the workstream's **path** (`fab/notes/dogfood`;
  see §8): ids from before paths are one segment and kept as they were.
- **event**: `created` | `agent-settled{handle,state,error?}` | `answered{question,
  answer}` | `steer{text}` | `stages{stages}` | `adopt{pr}` | `tick` |
  `abandon{retired}`.
- **provenance** (optional; an old factory refuses it and the runner falls
  back): `{cloud: {org, url}|null, fabUrl: null, traces: [...], agents:
  [{handle, name, role, traceId, url}]}`. `fabUrl` is always null: fab is
  private.
- **result**: `{state, transitions, waits, questions, reports, notes, agents?,
  again?}`.
  - `waits` is the full set of agent handles to wait on.
  - `again: true` means "persist, then tick immediately".
  - `agents` records additional agents for provenance, including reviewers
    named `r<N>/<name>`. Live reviewers also appear in `waits`. `gateWork`
    checkpoints the run, inputs, handles, outcomes and screened editor input.
    A reviewer needs both IDLE settlement and explicit journal completion.
- `machine` publishes `{phases, transitions}`. The runner refuses a step whose
  transitions aren't listed. Phases: intake → build → gate → deliver → done,
  minus the stages a workstream skips; build → done also takes explicit results. Plus `failed` and terminal `abandoned`. done → build reopens
  on a steer, and failed → build | gate |
  deliver is a retry.
- `preflight(state)` reports what a workstream would need (tools found, the
  GitHub identity builders get as `builderGithub`, branch heads) without a
  model.

How a phase reacts to an event:

- **created** spawns a builder on `fab/<ws>/1-<slug>` off the base, `<ws>`
  being the path (`fab/fab/notes/dogfood/1-<slug>`). Git can't hold both a
  ref and refs under it, so a workstream path may not have a segment like
  `<n>-<slug>`: a child's branches then never clash with a parent's.
- **stages** (the owner's) sets `workstream.stages`, read at each decision,
  never cached in an assignment. Stages it has passed are fixed. In build it
  changes nothing else; turning off the current stage goes to done, a running
  review kept as an incomplete round. It is a pure step: the runner never marks
  it started, so a restart can't end the builder's session over it.
- **Routes without Deliver** end in done with `report.status: "due"`: the next
  tick spawns the reporter. `publication: "Not reviewed"` marks a build Gate
  never looked at. A verdict's `build` is the round it reviewed; 0 (no builder
  ran) is history, never a repair, baseline or permission to publish.
- **agent-settled** (builder, in build) requires a current `submit`
  report and checks the real PR chain before going to gate. A mutation is
  neither necessary nor sufficient. Without new code or unresolved Build
  blockers, finish publishing a PASS that Deliver hadn't yet; otherwise
  verify the PRs in Deliver without launching reviewers, recording
  a verdict or promoting a draft. For an agreed outcome without a PR, the
  builder can instead call `finishWithResults` with the assignment ID from
  its instructions, pinned RESULT evidence and a private final report.
  On settlement an unblocked, valid finish goes directly to done. A steer
  or Retry supersedes the submission. A note or reply alone never suffices.
- **tick in gate** runs the reviewer gate on base..head (later rounds review
  only the delta unless the merge base changed or the stack was rewritten),
  refreshing the same scoped decisions fold as the builder. IMPORTANT means
  advise against merging: reproduced or near-certain from code **and**
  material in realistic use. Explain what breaks, for whom and why repair
  can't wait. Keep lesser findings advisory. On incremental reviews new
  blockers also need delta attribution and a verified citation in a changed
  file. IMPORTANT outside the delta is an owner advisory, not a kick-back.
  - PASS → verify the review snapshot and mark eligible drafts ready.
    Open the PR of a draft fab holds, and without drafts on the forge, give
    an open one the reviewed commit (`publishNext`).
  - BLOCK → two automatic repairs, then Keep fixing, Mark ready anyway,
    Leave as draft (when applicable), or Abandon through the preview.
    `choicesOnBlock` words them for a forge without drafts.
  - Incomplete → retry; no completed finder → failed.
- **tick in deliver** checks the entire chain once (`publicationDrift`), then
  publishes one effect a step (`state.publishing`), each checking its own PR
  and the heads below it. Then it polls for merge. It never pushes, and
  opens a PR only from a draft fab holds, journaled like a builder's write.
  The outside target's tip is recorded, never compared.
  - Something the review can't cover: known work (a retarget because the
    parent merged, an adopted PR) goes back to gate; anyone else's change
    asks the owner to accept what it shows (`askChange`).
  - Merged → done.
  - Closed unmerged → a question.
- **steer** appends to the brief (the gate and the reporter read it), sends
  it to the builder (or respawns one on the branch head with the brief,
  steers and last gate report), and reopens build unless abandoned.
- **Notify** (`notify.go`) isn't a factory event: no step, transition, wait or
  kick-back sees it. The runner stores the owner's text per workstream until
  withdrawn, replaced or the work is done; reopened work starts without it.
  `GET /v1/brief`'s `decisions` and `notifications` folds lead with the
  active ones, so the factory puts them in every opening task (builder, gate,
  reporter); a passive send offers them to agents mid-turn. Send a correction
  at once, not after what it corrects is delivered: both join the same step.
  A delivery row means the text is in that agent's context. Never wait on
  one, or wake an agent for it.
- **abandon** drops the TASK after owner confirmation. `retired` carries the
  verified outcomes of recorded delivery PRs. Nothing reopens this phase.
- **Errors** in any effect → failed, with a question: Retry or Abandon.
- **Ticks**: the runner ticks idle active workstreams (`--tick` 10m), and
  deliver more often (`--tick-deliver` 2m), using the host's `gh` so open PRs
  cost no session.

## 3. Sessions, holders, restarts

- **Holder.** `fab hold` is a detached (setsid) process per workstream that
  runs `dagger session --silent --load-workspace-modules --prompt-queue` in a
  vito/fab checkout, so the workspace's `factory` module is served. It writes
  `$FAB_HOME/sessions/<ws>.json` (port, token, pid) and `<ws>.log`, the
  path's slashes as `~` (`fab~notes~dogfood.json`), and sets the session
  title `fab: <ws>` (`fab: fab/notes/dogfood`).
- **Restarts.** `fab serve` reattaches to live holders on start, resumes its
  waits from the ledger, and drops dead holders (their agents settle LOST).
  It releases holders of done, idle or unknown workstreams.
- **Interrupted steps.** Gate and delivery dispatches on new holders rejoin
  one receipt by event sequence; pure Gate settlements recompute. A lost
  waiter never resumes a paused agent. Other interrupted steps retire the
  session because they may hold agents the runner never recorded.
- **Traces.**
  - A held session is one Dagger Cloud trace per workstream session. Holders
    strip `TRACEPARENT`/`TRACESTATE`/`BAGGAGE`, every `OTEL_*`, and the
    session variables. Inheriting them nests the session in fab serve's trace
    and duplicates its telemetry.
  - Short-lived housekeeping sessions (`--housekeeping --traceparent`) join
    fab serve's trace on purpose.
  - Resuming from a trace (`dagger agent -r <trace>`) restores every agent in
    it, so one trace per workstream is enough.
- **Upgrades.** A held session keeps the factory it loaded. Factory changes
  reach a workstream after its session is released and reopened (or
  `--stop-holders`). Open: an "upgrade at the next quiet point" action.
- **Engine restarts** still end every session. The planned fallback is
  restoring agents from the archived trace by handle.

## 4. Agents

**Builder** (`spawnBuilder`):

- **Bound to** `git(<repo>).ref(<head or base>).asWorkspace`, a detached
  engine-side checkout. A push must name its branch.
- **Generic tools** come from the harness, a synthetic workspace with its own
  dagger.toml: editor and committer, both unpinned.
  - Why synthetic: installing the tools into the checkout would leave a
    dagger.toml change the builder could commit.
  - The catch: user-level settings match workspaces by git origin, and the
    synthetic workspace has none. So tools that need personal settings get
    them from the factory instead. The GitHub tools are contributor's
    **read-only** role, built by `forge/` with the factory's `githubToken`.
- **Also:** notes (scoped to the workstream's path, labelled with the
  branch) and `delivery/` (`openPullRequest`, `push`,
  `updatePullRequest`, `closePullRequest`, `answerFinding`, `submit`, `finishWithResults`).
- **Built-in engine tools,** for every agent: DangEval/DangCheck,
  FindArtifacts, trace readers, skills (any `**/SKILL.md` in the bound
  checkout), Timeout.
- **Repo tools** (`factory/repo-tools.dang`): builders get the target
  checkout's project-specific `@agent` tools. Its default `[modules.*]`
  in `dagger.toml` are the development environment (e.g. `browser` here).
  The factory applies the caller's workspace config, then selects the
  stage's optional environment (`fab.toml` defaults: build → `dev`, gate →
  `review`, report → `report`). Named environments inherit the defaults
  and can add or override tools. Without one, the defaults alone apply.

**Gate:** `reviewer/recorder` gives each finder or editor a write-only
seat in a runner journal (`reviews.go`). Reviewers explicitly complete;
Jev can triage instead of an editor. The factory decides from records
(`factory/review.dang`), returns agent handles for provenance and keeps
numbered findings, verification and incomplete attempts in state. See the
[gate policy](../../../AGENTS.md#review-gate-policy) and
[review contract](../fab-factory/SKILL.md#review-contract); only historical
rounds need text readers.

**Reporter:** spawned when the PRs open (and after later rounds). It writes one
self-contained HTML report through `submitReport`, served by fab at
`/r/<ws path>/report.html`. The reporter designs a bird's-eye view around
what the owner needs to understand about this deliverable. No template:
use the full document, including native HTML/CSS interactions if useful.
Ground visuals in code, label examples and keep limitations in proportion.
The sandbox permits inline styles and data images, not scripts or requests.

## 5. Delivery

- For a direct finish the builder supplies the same private report instead
  of a reporter. Publication and TASK completion commit together.
- `push`, `openPullRequest`, `updatePullRequest`, `closePullRequest` act in
  Build. Keep the generic committer read-only on remotes. Bind PR numbers,
  repositories and branches to actual assignments; verify actor and author
  live. A receipt holds observations for recovery, not executable arguments.
- Validate a single chain at handoff. `prs` holds the observed inventory;
  layers are a read-only projection. Preserve each verdict's snapshot.
  External-only assignments finish after verification. Created and adopted
  drafts become ready on PASS; only the owner merges.
- **Stacks:** only GitHub's Stacks API proves a link, never a branch chain
  or a write's response. Read it before and after linking. Link with its
  create and add endpoints, not `gh stack link`, which also retargets PRs.
  PRs get the same treatment in one workstream or several. The factory asks
  fab for the PRs recorded on one branch (`/neighbors?branch=`) only to walk
  below a chain or explain a changed target. Their own
  `createdHere`/`assigned` decide what linking may touch; a merged one is
  evidence, never tracked. A chain that can't be linked asks (`unlinked`)
  before anything is published.
- **Footer:** On managed PRs only, isolated inside `fab:footer:start..end`:
  Cloud trace links, then each gate round's findings folded, each with how
  it was handled (`answerFinding`: fixed in commit X, declined, deferred),
  then "Built by fab". External (`preserve`) PRs get no footer.
- **Images:** a Markdown image whose path is in the builder's workspace is
  attached directly with `gh … --attach`. Never copy private review prose.

## 6. Prompts

- **The engine side** (dagger/dagger#15488): a client opened with
  `--prompt-queue` gets its prompts queued instead of failing "cannot
  prompt". `GET /v1/prompts` lists them (SSE with `added`/`removed` events),
  and `POST /v1/prompts/{id}` answers. The first answer wins. "forever" acts
  as "session" in the engine; the consumer remembers it.
- **fab** follows every held session's queue and records prompts in fab.db.
  It answers from, in order:
  1. remembered forever grants;
  2. `[[prompts.rules]]` in `$FAB_HOME/fab.toml`, matching type/kind, subject
     glob (with `{ws}`) and requester module.
  Anything else becomes a Needs-you card anchored to the requesting agent.
  String, secret and choice prompts are never auto-answered. "Always allow
  this" on a card appends a rule.
- **The default rule is mostly inert.** Ordinary branch pushes ask once per
  *remote* (`git-push-remote`, the subject is the remote URL). Only
  default-branch, tag and lease-less force pushes ask per branch
  (`git-push`). The default `fab-branches` rule matches only `git-push` to
  `fab/{ws}/*`, so a builder's routine push becomes a card. The owner
  answers it once per session, or "forever" per remote. How to fix this is
  an open question in notes.

## 7. Provenance

- Every workstream session's trace is kept (`ws_sessions`), along with each
  agent's trace and where each event happened. The UI links them all to Dagger
  Cloud: `<url>/<org>/traces/<trace>[?span=]`, with the org from fab.toml, the
  Cloud token or the CLI's config.
- Agents link to their transcripts, in the UI and PR footers:
  `…/traces/<its own trace>?agent=<handle>`. Don't use a span: an agent's
  loop span can lead to its parent's spawn call.
- PRs link to Cloud traces and transcripts, never to fab.

## 8. Notes, scopes and leverage

- **Kinds:** QUESTION (options plus a recommendation; the owner's unless
  marked engineering), DECISION (by USER, or AGENT as a reading), TASK
  (its first line is its title), RESULT (an output, not guidance). Give
  each independent result a path under its TASK, even before completion.
- **Ids:** one id for a note's whole life. A QUESTION is answered by a
  DECISION revision under the same id. File questions under their TASK;
  record intended work first. DONE is for TASKs and needs evidence (a
  commit, PR, check, span or RESULT path). Decisions are knowledge, not work, even
  legacy DONE decisions. DROPPED retires a note; BLOCKED is derived.
- **Scopes are paths.** A note's id is a path, and its scope is the parent:
  `fab/intake/repo-discovery` lives in `fab/intake`. Roots are products or
  initiatives (`fab`, `dagger`); a repo is a label (`repo:vito/fab`). A
  path with no note is a namespace. Segments are lowercase letters and
  digits joined by `-`, `_` or `.` (`ValidPath`, `scopes.go`).
- **A workstream is the TASK note at its path.** Creating one (`POST
  /v1/workstreams {path}`, the composer prefilling `<repo name>/<slug>`)
  writes its TASK (title, then brief; `repo:` label) or adopts a TASK
  already there. fab keeps it: agents can't write it. It is DONE with the
  merged PRs when the workstream is done, DROPPED if abandoned, OPEN again
  if reopened. TASKs inside it are work split off; sizes come from nesting.
- **Blocking without churn.** `blocking: true` on a QUESTION (set by the
  asker, the waiting side) holds up the nearest TASK enclosing it by path.
  `blockedBy: [ids]` on a TASK or follow-on QUESTION names what it waits on
  in other scopes, written once at creation; never on a DECISION or RESULT. The edges
  are derived per request (`NoteIndex`); nothing rewrites a workstream's
  TASK for them.
- **Leverage, not priority.** Needs-you (`GET /v1/needs`) ranks by leverage,
  then age. Leverage = the sum of the weights of everything a note holds
  up, transitively, each counted once (cycle-safe). Weights are runtime
  facts: a TASK whose workstream has a live agent idle and waiting
  (IDLE/WAITING_INPUT, nothing of it running) 3, any other open TASK 1, a
  blocked QUESTION 1. A factory question or prompt holds its workstream up
  outright; a prompt an agent asked counts that workstream as 3.
- **`brief(scope)`** folds ~1.5k tokens for a scope: everything in its
  subtree; only DECISIONs from its ancestors (constraints); only questions
  in it or holding it up; what it waits on elsewhere; nothing from
  siblings. The root is the owner's view. Ids print as the module reads
  them: relative inside the scope, `/`-led outside it.
- **The module:** `notes(scope:)` is the builder's workstream path; ids are
  relative to it unless they start with `/`; `brief()` defaults to it,
  `brief(scope: "/")` is the root.
- **Answering** steers the answer, through the factory, into the workstream
  containing the question and every workstream blockedBy it, so an idle
  builder publishes work in progress; other notes it held up just unblock.
  Skip finished recipients, even if they finish while the steer is queued.
  Reopening takes a separate steer or an explicit Keep going opt-in.
- **Compat:** a fab.db from before migrates once (`user_version` 1):
  workstreams keep their ids and get TASK notes; `ws:`-labeled notes move
  into their workstream's scope. A notes module in a session held since
  still posts topic ids with `ws:` labels: they land in the scope too.

## 9. Where it's headed

- **Intake:** one box for anything. fab decides whether it's a quick answer,
  a steer to an existing workstream, or new work, with repos and bases
  discovered rather than typed. Shape and Plan cut big work into child
  workstreams, which may span repos.
- **Interrogation:** asking a running workstream a question without
  disturbing its builder (a side agent replaying its messages with read-only
  tools).
- **Self-improvement loop:** something reads transcripts, gate reports,
  rounds and costs, and proposes tooling changes (new modules, prompt and tool
  edits, better validation). It must weigh removing and merging tools, not
  just adding them.
- **Engine:** project context (AGENTS.md) and a skill index move from
  vito/editor into the engine. Agents get trace/span fields. Sessions may
  become detachable upstream (dagger/dagger#14827).
