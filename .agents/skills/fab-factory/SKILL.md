---
name: fab-factory
description: How to change fab's factory/, delivery/ and notes/ Dang modules safely — the observe/decide/deliver structure, the machine, canned-observation checks, and the engine traps that have bitten before (self-calls, secrets, Host.service, exec exit codes, gh scripts). Read before editing any .dang file in vito/fab.
---

# Changing the factory

`factory/` is fab's rules, written in Dang. Read the header of
`factory/main.dang` first: it documents every phase and event. The shapes are
in `factory/types.dang`.

## Structure

`step(state, event, provenance?, observed?)` runs in three parts:

1. **Observe** (`main.dang`): effects only. Spawn or read the builder, read
   its write receipts and answers from the runner's delivery snapshot, read branch heads, run the gate,
   publish or read PRs, spawn or read the reporter. The result is an `Observed`.
2. **Decide** (`rules.dang`): pure functions from (state, event, observed) to
   a result. No engine calls.
3. **Deliver:** send the messages the decision asks for (kick-backs, steers,
   retries).

`step(observed:)` skips observing and decides from canned observations. That's
how the `fab-dev/rules` suite checks the rules without a model or GitHub. A
rule change needs a canned case in `fab-dev/factory.dang`, run from
`runRule` in `fab-dev/suites.dang`.

`machine` is derived from `edges` in `factory/rules.dang`. Adding a
transition means adding the Edge there, updating `main.dang`'s header, and
mirroring it in `demoMachine` (`demofactory.go`), so the demo stays truthful.

Update **How it works** (`web/src/Page/HowItWorks.elm`) alongside foundational
changes to the model, such as a new transition or a different rule for
resuming work. Review the guide against the rules, not a list of controls.
Follow the [lifecycle walkthrough](../fab-ui/SKILL.md#lifecycle-walkthrough).
Use the [documentation policy](../../../AGENTS.md#documentation): correct
stale guidance or cover new operator needs in `docs/`, not every feature
in the README. Explain shortcuts in context.

## Traps that have bitten before

- **No self-calls through the API.** `factory.someFunction(...)` from inside
  the factory re-constructs `Query.factory`. Its optional `ws: Workspace`
  can't be filled in from inside a module runtime, so it fails with `failed to
  compute cache key for Query.factory: load workspace arg "ws"`. A `Workspace
  .resolve("cmd://…")` span right next to it is just a cancelled sibling.
  Put agent-facing tool objects in **their own module**, one without a
  Workspace constructor argument, and call that module's constructor
  (`delivery(workstream:, fab:)`, `notes(fab:, scope:, labels:)`). Their IDs then
  chain through `Query.delivery` / `Query.notes`, never `Query.factory`.
- **Test the real path.** Calling a tool function directly in a check misses
  failures that only happen when an agent spawned from a plain-GraphQL session
  loads its tools. Use the `holder-spawns-builder` probe (`fab probe --spawn`),
  which uses a recorded model, no real one.
- **Accounts and secrets.** The runner passes the factory the account of the
  forge the work is on, wherever it builds one (`EngineFactory.account`):
  `gh`'s token as a `cmd://` address (chiefs get it too), Tangled's password
  as a `file://` one. A new call to the factory that reads a repository needs
  it as well. Pass it on explicitly (`Dagger.forge(githubToken: token)`): user
  config matches a workspace by its git origin, and synthetic ones have none.
  Checks that pass a literal miss how it gets there; the probe
  `tangled-setup` checks that path for both.
- **Host.service ports.** Use `callback.request` for calls back to fab. It
  resolves the named TCP endpoint and handles dynamic ports before
  `withServiceBinding` starts the service. The engine caches a Host.service
  per session and module, so checks use random ports.
- **Exec exit codes ≥128 fail even with `expect: ANY`.** Git's fatal errors
  exit 128. Run scripts through `scriptOutput`, which normalises the exit code
  and puts the tail of stderr into the error. Never surface "exit code: 1"
  alone.
- **gh against stacks:** pass `gh pr edit --base` only when the base actually
  changes. Use `pipefail` where a pipe would hide a git failure (`ls-remote`).
- **Held sessions keep the old factory.** Your change reaches a running
  workstream only after its session is released and reopened. Say so in the
  PR.
- **Optional, not required, Workspace args.** The engine injects an
  *optional* Workspace into plain GraphQL calls, but not a required one. That
  is why the factory has `ws: Workspace = null`. Module callers must pass
  their own.

## Agents the factory makes

- **Builder** (`spawnBuilder`): bound to `git(repo).ref(head).asWorkspace`.
  - Expertise from the tools workspace: `dag://editor/agent`,
    `dag://committer/readonly` (scoped `push` comes from delivery).
  - Read-only tools for the repository's forge, from `forge.agentTools`.
  - `notes(fab:, scope: <ws path>, labels: ["branch:…"])` (note ids
    relative to the workstream's path) and `delivery(workstream:, fab:)`
    tools.
  - Spawned with `name: "builder-<ws>"`. Address it by handle afterwards;
    re-evaluating the spawn chain mints another agent.
- **Workstream ids are paths** (`fab/notes/dogfood`): branches are
  `fab/<ws>/<n>-<slug>`, and an id in a fab URL is escaped
  (`wsid.replace("/", "%2F")`, as the attachments calls do).
- **Reporter** (`spawnReporter`): read-only tools plus `submitReport`.
- **Delivery** (`delivery.go`): the runner supplies a private `event.writer`
  for a new agent and `event.delivery` with accepted submissions. Bind the
  grant in the delivery constructor, never in the prompt or state. Tools
  use callback.request with an invocation nonce. Inspect transcripts for
  context only. Check the `drafts` api case, the `delivery` browser spec
  and the Go tests (see [Checks](#checks)).
- **Gate:** `reviewer/`'s gate, which reports its finder and editor handles,
  which the step returns as `agents` with `r<N>/` names.
- **Reading agents:** `Dagger.agent(handle:)` gives state, messages
  (structured, incl. tool calls), lastReply and transcript. An unknown or dead
  handle errors: treat it as "gone" and respawn on the branch head.

## Review contract

Read the [gate policy](../../../AGENTS.md#review-gate-policy) and
[private review API](../../../docs/api.md#trace-a-finding). Preserve the
boundary: the runner journals and seals; the reviewer screens and tallies;
the factory decides what happens next.

- `reviewer.gateRun` binds a run to the exact head and attempt. Finders
  use `recordFinding` and `completeReview` from their own seats. A clean
  reply alone isn't completion. Empty ranges can skip agents only without
  prior findings to recheck and outside full stack reviews: layers can
  cancel out. The quick `review` tool isn't a gate.
- Freeze writes and verify quotations at head. Require a verified citation.
  Jev checks evidence and impact separately at 70%; one member must pass
  both to lead an IMPORTANT merge. Without Jev the editor can classify,
  merge or dismiss with reasons. An incomplete editor can't discard claims.
- Refresh scoped decisions each attempt. Incomplete attempts don't advance
  the baseline. On incremental review recheck previous findings by number;
  after triage a new blocker requires `causedByChange` **by the delta**
  and a verified citation in a changed file. A link to a fix isn't enough.
  Report serious out-of-scope discoveries as IMPORTANT for owner advisory.
- Replay sealed journals with `reviewer.tally(source:, journal:, head:,
  base:, since:)` using recorded SHAs (omit empty `since`). Use the original
  reviewer for unversioned incremental journals: ruling indices depend on
  screening order. Never publish writer tokens, nonces or journal contents.

## Answering a kick-back

Answer each assigned finding with `answerFinding`, even as a replacement
builder. Call `submit` after the answers and verification, even
for a no-code repair. Don't answer historical rounds. Compare against the merge base:
fix regressions from this work or an earlier fix (`FIXED`, pushed SHA),
decline incorrect findings or noise (`DECLINED`, reason, no TASK), and
defer worthwhile independent issues unless essential or explicitly requested.

For a deferral, check prior answers and `brief` in the affected scope and
its parent (a brief hides its own TASK). Reuse a matching TASK even when
numbers change. Check a new absolute path before writing: existing IDs
are revisions, and DROPPED notes count but aren't listed. Never overwrite
retired notes. Record one OPEN AGENT TASK with `repo:owner/name`, evidence,
reproduction and source workstream, round and finding. Answer `DEFERRED`
with reason and plain TASK id. If lookup or writing is uncertain, explain
that limitation and report the details instead. Don't start the follow-up.

## Checks

```sh
dagger check fab-dev/rules                    # rules on canned state, model-free
dagger check fab-dev/rules/test --fab-dev-rule=kick-backs
dagger check fab-dev/probes/test --fab-dev-probe=holder-spawns-builder   # real spawn, isolated engine, recorded model
dagger check fab-dev/api/test --fab-dev-api-case=notes-module --fab-dev-api-case=scopes
dagger check fab-dev/api/test --fab-dev-api-case=drafts
dagger check playwright/projects/tests/test --playwright-test-file=tests/delivery.spec.mjs
```

Add a canned case for every new rule, a fake-`gh` case (`Factory.deliverWith`)
for every new gh behaviour, and a real-path case whenever agent composition
changes. A change to `forge/`'s interface needs the `forges` api case, which
runs `forge/`, `delivery/` and the whole lifecycle with a second forge. A case is a name in a
suite's list and an arm in its run function (`fab-dev/suites.dang`).
