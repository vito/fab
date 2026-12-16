# fab

fab is a Dagger-native software factory. You hand it work, and it runs a
builder agent through intake → build → gate (review) → deliver (draft pull
requests) → done, asking its owner (Alex, @vito) only what it must. fab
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
  process running `dagger session --load-workspace-modules --prompt-queue`
  in a vito/fab checkout. The factory and its agents live there, under one
  Dagger Cloud trace. Holders outlive `fab serve`, so a restart is a
  non-event. Housekeeping stays in fab serve's own trace.
- **Agents:**
  - **Builders** are bound to an engine-side checkout of the target repo.
    Their tools: editor, committer, read-only GitHub (the factory's token),
    notes, and the delivery tools `planPullRequests` / `submitPrivateResult` / `answerFinding`.
  - **The gate** is `reviewer/` (fab's copy), which spawns finders and an
    editor.
  - **A reporter** writes the final report.
- **Prompts** (git-push approvals, agents' questions) wait in the session's
  prompt queue. fab answers them from `[[prompts.rules]]` and remembered
  "forever" grants; anything else becomes a card for the owner.
- **Notes** (`notes/`): agents record QUESTION / DECISION / TASK with
  `writeNote()`, summarize with `brief()` and read a full note with `readNote(id)`.
  Notes hold decisions and open questions: **read `brief()` before deciding
  something that may already be decided.** Ids are paths, and a note's scope is its
  id's parent (`fab/intake/repo-discovery` lives in `fab/intake`). **A
  workstream is the TASK note at its path** (`fab/notes/dogfood`); a
  builder's note ids are relative to it (a leading `/` is absolute), and
  its brief shows its subtree, only DECISIONs from above, and only the
  questions in it or holding it up. Ask with `blocking: true` when your
  work waits on the answer; BLOCKED and leverage are derived by fab.
  Record or update intended work as a TASK first; file each QUESTION
  under its TASK. Decisions can stand alone and cite evidence: they are
  knowledge, not work. Only mark TASKs DONE, with evidence. Never rewrite
  a workstream's own TASK; steer it. Start only at the owner's request.

## Invariants

Don't break these. If a change seems to need it, ask with a QUESTION note.

- Merging is the owner's. fab opens **draft** PRs and never merges.
- **PR descriptions never link to fab**: it's private. They link to Dagger
  Cloud traces only. Never quote the owner's brief in a PR; the builder
  writes the body, and fab appends a deterministic footer (traces, folded
  gate findings with how each was addressed, "Built by fab").
- Builders' GitHub access is **read-only**. fab opens and edits PRs with its
  own token. Builders push their branches with committer, approved through
  the prompt queue.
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
- Don't pass `gh pr edit --base` unless the base really changes. GitHub
  refuses any base edit on a stacked PR.

## Repo map

- `cmd/fab/`: the CLI (`serve`, `hold`, `probe`, `index`).
- `*.go`:
  - runner, ledger and store: `runner.go`, `ledger.go`, `store.go`
  - calling `factory { step, machine }`: `factory.go`
  - API: `server.go`
  - holders: `holder.go`
  - prompts: `prompts*.go`, `promptqueue.go`, and `rules.go` (the
    `[[prompts.rules]]` matcher, not to be confused with
    `factory/rules.dang`)
  - provenance: `provenance.go`, `cloud.go`
  - notes: `notes.go`; scopes, the derived blocking index and leverage:
    `scopes.go`
  - PR polling: `pulls.go`
  - demo: `demo*.go`
- `factory/`: the rules (`main.dang` effects, `rules.dang` pure decisions,
  `types.dang` shapes).
- `delivery/`: builder and reporter tools.
- `notes/`: builders' `brief`, `readNote` and `writeNote` tools.
- `fabapi/`: the owner's chief-of-staff tools over `/v1`, installed as
  `fab` only in dagger.toml's `chief` env (`dagger agent --env chief`), so
  builders don't get them by default. Checked by `fab-dev/chief-tools`.
- `reviewer/`, `jev/`: fab's copies of the vito/agents reviewer (the gate)
  and Jev.
- `fab-dev/`: checks.
- `web/`: the UI, one Elm application (`web/src`), built by
  `fab-dev/webAssets` into `web/dist` (never committed).

## Verify your change

- Go: `dagger check fab-dev/test` (runs `go test`).
- Factory rules, model-free: `dagger check 'fab-dev/factory-*'`. Canned
  observations go through the real `step` via `step(observed:)`, so a rule
  change needs a check here.
- Notes: `fab-dev/notes-module`, `fab-dev/notes-host-tunnel`.
- Prompts API: `fab-dev/prompts-api`. Scopes, leverage and answer
  routing: `fab-dev/scopes-api`.
- The real path on a dev engine: `holder-spawns-builder-check` spawns a real
  builder through `factory { step }` from a held session, under a recorded
  model. Use it whenever you touch how agents or their tools are built.
  Calling tools directly in a check misses session-only failures.
- UI: `fab-dev/web` builds it. `fab serve --demo` runs everything with
  fake agents and needs no engine. Screenshot UI changes, light and dark,
  for the PR.
- **Maintain How it works** (`web/src/Page/HowItWorks.elm`, `/how-it-works`).
  Update the guide alongside foundational changes to fab's model, such as
  a new phase or a change to what blocks work. For links or controls that
  leave the model unchanged, keep the guide as is and explain them in context
  or in the manual. Run `fab-dev/{lifecycle,factory-kick-backs}` and follow
  the README walkthrough. Reviewers: check the model against the rules and
  controls, not just the demo. Flag stale explanations, missing transitions
  and exceptions. Don't write a parallel lifecycle spec.
- Keep `README.md` true: it is the operator's manual.

## Conventions

- Commits: `scope: summary`, at most 50 characters (scopes like `runner:`,
  `factory:`, `ui:`, `notes:`, `fab-dev:`), then a short body that says why
  when it isn't obvious.
- For an agreed private investigation, walkthrough or supported no-change
  conclusion, save evidence (including captioned images) in notes and use
  `submitPrivateResult(assignment, summary, evidence, html)` with your final private HTML report
  instead of pushing or planning PRs. If this changes the deliverable, ask a
  blocking QUESTION first. Never substitute it for a repair or planned PR.
- For changes, push when you're done, not after every commit. Hand fab the
  PR plan with `planPullRequests`. On a kick-back, use `answerFinding` for
  that round, not historical reports. Fix material regressions from this
  work or earlier fixes. Decline errors and noise with reasons. Defer
  independent issues unless essential or explicitly requested: cite the
  reason and TASK id (or notes limitation). Never start the follow-up.
  See README's review gate policy.
- Record decisions and questions as notes, not in code comments or PR
  prose. Questions the owner must answer get options and a recommendation.
- Deeper guides live in `.agents/skills/`.
