# fab

fab is a Dagger-native software factory. You hand it work, and it runs a
builder through intake → build. From there, agreed private results go to
done; repository changes go through gate (review) → deliver (ready pull
requests) → done. The owner can choose fewer stages per workstream. It asks its owner (Alex, @vito) only what it must. fab
builds fab: the agent reading this is probably working on fab from inside
fab.

The owner merges; fab never does. fab is private: it runs on the owner's
machine or tailnet, unauthenticated.

## How it fits together

- **`factory/` (Dang) decides and stores nothing.** `step(state, event)` is
  JSON in, JSON out. It observes (spawns and reads agents, runs the gate,
  opens or reads PRs), then decides with pure functions (`rules.dang`), then
  sends what the decision says. `machine` lists every phase transition; the
  runner refuses any other.
- **The runner (Go, `fab serve`) stores and decides nothing.** It keeps the
  ledger in `$FAB_HOME/fab.db`, serves `/v1` (JSON + SSE) and the web UI
  (`web/`), and calls `factory { step }` with plain GraphQL over HTTP. There
  is no Go SDK.
- **One engine session per workstream**, held by a detached `fab hold`
  process running `dagger session --silent --load-workspace-modules
  --prompt-queue` in a vito/fab checkout. The factory and its agents live
  there, under one Dagger Cloud trace. Holders outlive `fab serve`, so a
  restart is a non-event. Housekeeping stays in fab serve's own trace.
- **If chosen at Start, one workstream's session runs on a Dagger Cloud
  engine** (`cloud_engine.go`), opened by a pinned CLI.
  Everything else stays on the local engine. A lost session is replaced as a
  local one is, but always on Dagger Cloud. Never fall back to the local
  engine, or look its agents up from another session.
- **Agents:**
  - **Builders** are bound to an engine-side checkout of the target repo
    (or fork `headRepo` when working on cross-fork PRs).
    Their tools: editor, committer, read-only GitHub (the factory's token),
    notes, and the immediate delivery tools `openPullRequest`,
    `updatePullRequest`, `closePullRequest`, and
    `answerFinding`. Submit completed PR work with `submit`,
    explaining the outcome, verification and any no-edit rationale. Don't
    submit if a required write was denied. An idle reply is not a handoff.
    For agreed outcomes without a PR, builders use `finishWithResults`
    with pinned RESULT citations and the private final report (Build → Done).
    Ask before changing the deliverable. Recording a RESULT alone never finishes work.
  - **The gate** is `reviewer/` (fab's copy), which spawns finders and an
    editor.
  - **A reporter** writes the final report for PR delivery.
- **Prompts** (git-push approvals, agents' questions) wait in the session's
  prompt queue. fab answers them from `[[prompts.rules]]` and remembered
  "forever" grants; anything else becomes a card for the owner.
- **Notes** (`notes/`): agents record QUESTION / DECISION / TASK / RESULT with
  `writeNote()`, summarize with `brief()` and read a full note with `readNote(id)`.
  Fetch a private file with `noteFile(citation, index)` (one-based).
  Back up `$FAB_HOME/blobs` with `fab.db`; see `docs/operations.md`.
  Notes hold decisions and open questions: **read `brief()` before deciding
  something that may already be decided.** Ids are paths, and a note's scope is its
  id's parent (`fab/intake/repo-discovery` lives in `fab/intake`). **A
  workstream is the TASK note at its path** (`fab/notes/dogfood`); a
  builder's note ids are relative to it (a leading `/` is absolute), and
  its brief shows its subtree, only DECISIONs from above, and only the
  questions in it or holding it up. Ask with `blocking: true` when your
  work waits on the answer; BLOCKED and leverage are derived by fab.
  Record or update intended work as a TASK first; file each QUESTION
  under its TASK. Decisions can stand alone. Give each useful output a
  RESULT path under the TASK; revise it for corrections. Results are
  knowledge, not guidance or work. Only mark TASKs DONE, with evidence. Never rewrite
  a workstream's own TASK; steer it. Start only at the owner's request.

## Invariants

Don't break these. If a change seems to need it, ask with a QUESTION note.

- Merging is the owner's. Build opens **draft** PRs. Deliver marks reviewed drafts ready; fab never merges.
  On a forge without drafts the draft stays in fab (`InHouse`/`DraftKey` in
  `pulls.go`, `held` in the factory): Deliver opens the PR, and gives an
  open one later commits, only after PASS or the owner's word, with exactly
  the reviewed commit. A push alone never changes such a PR.
- On GitHub the draft also stays in fab if the owner can't push to the target
  (`keepsDraft` in `delivery/remote.dang`). Deliver opens the PR ready for
  review, and from then on pushes show at once. An answer about permission
  that can't be read is an error, never a no.
- Fab doesn't open a held draft on **someone else's project**, on any forge,
  until the owner does it with the form in the UI, after PASS or Open anyway.
  `othersProject` in `factory/graph.dang` is the one place that says whose
  project a held draft is for. His note (`ownerNote`) is apart from `body`: no
  agent writes, changes or suggests it. Once the description of such a PR isn't
  what fab last wrote (`written`), no agent replaces it. fab knows this only of
  PRs it first kept as its own draft: on any other, builders read the live
  description before replacing it. Only he can turn the question off, per
  repository (`automaticOpening`), and only for PRs fab hasn't asked about yet
  (`ownerAsked`). fab never infers that from earlier PRs.
- **PR descriptions never link to fab**: it's private. They link to Dagger
  Cloud traces only. Never quote the owner's brief in a PR; the builder
  writes the body, and fab appends a deterministic footer (traces, gate
  findings with how each was addressed, earlier rounds folded, "Built by
  fab"). Only structured audit fields and reviewers' screened public
  summaries reach it, never private review prose.
- Builders' GitHub access is **read-only**. fab opens and edits PRs with its
  own token. Builders use the scoped `push` tool on assigned PRs or fresh
  workstream branches. Only use `expectedRemoteSha` for a leased rewrite.
- The factory decides, the runner stores. Don't move decisions into Go or
  state into Dang.
- **Inside a module, never call your own module's top-level constructor**
  through the API (e.g. `factory.deliveryTools(...)`). The engine won't fill
  in a Workspace argument from inside a module runtime, so it fails with
  "load workspace arg". Put agent-facing tool types in their own module
  (like `delivery/` and `notes/`) and construct them directly.
- A long-lived workstream session gets its own trace; short-lived sessions
  join fab serve's. Holders strip `TRACEPARENT`, `OTEL_*` and the session
  variables, so telemetry isn't duplicated.
- A held session keeps the `factory/` it started with. Changes reach a
  workstream only once its session is released and reopened. Say so when a
  change needs it.
- gh/git failures must carry their stderr into errors (`scriptOutput`).
  "exit code: 1" alone is a bug.
- **Forge-specific code has two homes**: `forge/` for what runs in an engine
  session, and `forge.go`'s `Forge` (GitHub's is `github.go`) for the host's
  own reads and cleanup. Nothing else builds or parses a forge's URLs, runs
  `gh` for fab, or picks a credential; the UI shows links it is given. Ask a
  repository's forge by the repository's name. A stored `owner/name` is
  GitHub's.
  - A credential goes only to its own forge's hosts. Take the URL and the
    credential from the same adapter. An unknown host is an error, never a
    GitHub URL.
  - Adapters only read and write. Whether a write is allowed or already
    happened (receipts, leases, authorization, reviewed heads, recovery)
    is decided once, in `delivery/` and the runner.
  - Drafts, stacks and image attachments are optional abilities. Refuse
    what a forge lacks by name, except drafts, which fab then keeps itself.
    `fab-dev/testdata/forge` has a second forge that lacks them all: extend
    it with the interface.
- Don't pass `gh pr edit --base` unless the base really changes. GitHub
  refuses any base edit on a stacked PR.

## Repo map

- `cmd/fab/`: the CLI (`serve`, `hold`, `probe`, `index`).
- `*.go`:
  - runner, ledger and store: `runner.go`, `ledger.go`, `store.go`
  - calling `factory { step, machine }`: `factory.go`
  - API: `server.go`
  - holders: `holder.go`; Dagger Cloud engines: `cloud_engine.go`
  - prompts: `prompts*.go`, `promptqueue.go`, and `rules.go` (the
    `[[prompts.rules]]` matcher, not to be confused with
    `factory/rules.dang`)
  - provenance: `provenance.go`, `cloud.go`
  - notes: `notes.go`; scopes, the derived blocking index and leverage:
    `scopes.go`
  - forges: `forge.go` (the interface, names and links), `github.go`,
    `tangled.go`, and the account Settings connects, `tangled_account.go`
  - PR polling: `pulls.go`
  - demo: `demo*.go`
- `factory/`: the rules (`main.dang` effects, `rules.dang` pure decisions,
  `types.dang` shapes).
- `delivery/`: builder and reporter tools.
- `forge/`: where repositories and PRs live. `host.dang` is the interface,
  `github.dang` and `gh.dang` GitHub's side of it, `tangled.dang` and the
  Rust helper in `tangled/` Tangled's, which `fab-dev tangled-live` tries on
  tangled.org.
- `notes/`: builders' `brief`, `readNote`, `noteFile` and `writeNote` tools.
- `fabapi/`: the owner's chief-of-staff tools over `/v1`, installed as
  `fab` only in dagger.toml's `chief` env (`dagger agent --env chief`), so
  builders don't get them by default. Checked by the `fab-dev/chief` suite.
- `reviewer/`, `jev/`: fab's copies of the vito/agents reviewer (the gate)
  and Jev.
- `fab-dev/`: fab's own check suites (`suites.dang`) and dev services.
- `web/`: the UI, one Elm application (`web/src`), built by
  `fab-dev/webAssets` into `web/dist` (never committed). `web/dang`: an
  opt-in app in Dang with Findings and Usage, a document of its own.
  `web/e2e`: Playwright tests of both.

## Verify your change

`dagger check` runs everything. Each case is its own check, so list them
and run what your change touches:

```sh
dagger check -l --all                                  # every case
dagger check go/modules/packages/tests/test --go-test=TestUIEmbedsDist
dagger check fab-dev/rules                             # one suite
dagger check fab-dev/rules/test --fab-dev-rule=happy-path   # one case
dagger check playwright/projects/tests/test --playwright-test-file=tests/inbox.spec.mjs
```

- Go: the official `go` module, one check per test (`--go-test=TestX`).
  `TestUpgradeFactory` and `TestRecordedChief` skip there; they run in
  `fab-dev/probes` (`upgrade-session`) and `fab-dev/chief` (`recorded`).
- Tests and `fab serve --demo` use a fixed model catalogue
  (`demo_models.go`), so catwalk bumps don't change them. Add a model a test
  needs there; `TestCatwalkModels` alone reads catwalk's.
- Factory rules, model-free: `fab-dev/rules`. Canned observations go
  through the real `step` via `step(observed:)`, so a rule change needs a
  case here.
- API, notes and the factory's effects against a real fab: `fab-dev/api`
  (`prompts`, `scopes`, `notes-module`, `notes-host-tunnel`, …).
- Chief: `fab-dev/chief`. Engine and session probes: `fab-dev/probes`.
- `fab-dev/probes/test --fab-dev-probe=holder-spawns-builder` uses an
  isolated engine of the [required release](docs/configuration.md#install-dagger)
  to spawn a builder through `factory { step }` from a held session, under a
  recorded model. Use it whenever you touch how agents or
  their tools are built. Calling tools directly in a check misses
  session-only failures.
- UI: `fab-dev/web` builds it; the official `playwright` module runs
  `web/e2e`, one check per spec, each against its own `fab serve --demo`.
  `fab serve --demo` runs everything with fake agents and needs no engine.
  Screenshot UI changes, light and dark, for the PR.
- Add a case to a suite in `fab-dev/suites.dang` (its name in the list, an
  arm in its run function), or a spec under `web/e2e/tests`; never a new
  top-level `@check`.

### Tests that fail only when something broke

CI runs every suite at once on 8 CPUs, so any step can take many times
longer than on your machine. A red check must still mean a bug:

- Wait for a fact that stays true once it is: `>= 1`, not `== 1`; the stored
  end time, not the call that leads to it. Then assert everything else.
- Don't race a timer. Hold what it drives: `--demo-hold` and `POST /v1/demo`
  for the demo's agents and chief, a barrier or an injected clock in Go. A
  fixed `sleep` is right only to show that nothing happens.
- Start a service a check calls more than once, and stop it at the end
  (`demoServer(...).start`). Otherwise it can shut down between calls and
  come back with an empty ledger.
- Never retry a red test into a green one, or raise a timeout without having
  measured that the wait is slow. Reproduce the failure under load (busy loops
  beside the test, pinned to 8 CPUs) or with an injected delay, and find out
  why. It may be a bug in fab.
- Prefer several short tests to one long walk: a failure hides what follows.

Browser specs have a few more, in the
[fab-ui skill](.agents/skills/fab-ui/SKILL.md#browser-specs).

### Documentation

Keep the README a concise introduction and getting-started guide. Update
documentation when a change makes existing guidance inaccurate or introduces
something an operator needs to know. Prefer discoverable UI and contextual
help over documenting individual controls. Not every feature needs a
documentation change.

Keep operator tasks in [docs/](docs/), linked from the README. Keep
implementation conventions and review procedures here or in the skills.
Reviewers: flag misleading guidance or missing operational steps, not the
absence of a docs diff. **How it works** (`web/src/Page/HowItWorks.elm`)
explains the conceptual model. Update it for changes like a new phase or a
new rule for unblocking work, not a shortcut to an existing action. Follow
the [lifecycle walkthrough](.agents/skills/fab-ui/SKILL.md#lifecycle-walkthrough)
for those reviews.

### Review gate policy

IMPORTANT means advise against merging until fixed. Require reproduced or
near-certain evidence **and** material impact in realistic use. Name what
breaks, for whom and why another build and review are warranted. Protect
this installation's data and running work, not hypothetical deployments.
Rare irreversible loss or disclosure can qualify; having to repeat guidance
on an interrupted retry is usually advisory. Check origin separately from
severity. See [gate outcomes](docs/review.md) and the
[review contract](.agents/skills/fab-factory/SKILL.md#review-contract).

## Conventions

- Commits: `scope: summary`, at most 50 characters (scopes like `runner:`,
  `factory:`, `ui:`, `notes:`, `fab-dev:`), then a short body that says why
  when it isn't obvious.
- For PR delivery, push and open a draft with `openPullRequest` as soon as
  a coherent change is worth sharing, even if you are still testing.
  Keep testing and repairing on that PR. Avoid placeholders and pushing
  after every commit. Use `updatePullRequest` to patch metadata. Only `closePullRequest`
  retires a PR; omission leaves it alone. On a kick-back, use `answerFinding` for
  that round, not historical reports. Fix material regressions from this
  work or earlier fixes. Decline errors and noise with reasons. Defer
  independent issues unless essential or explicitly requested: cite the
  reason and TASK id (or notes limitation). Never start the follow-up.
  See [review gate policy](#review-gate-policy) and
  [answering a kick-back](.agents/skills/fab-factory/SKILL.md#answering-a-kick-back).
- Record decisions and questions as notes, not in code comments or PR
  prose. Questions the owner must answer get options and a recommendation.
- Deeper guides live in `.agents/skills/`.
