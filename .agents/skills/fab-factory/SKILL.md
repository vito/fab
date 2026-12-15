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
   its plan and answers from the runner's delivery snapshot, read branch heads, run the gate,
   open or read PRs, spawn or read the reporter. The result is an `Observed`.
2. **Decide** (`rules.dang`): pure functions from (state, event, observed) to
   a result. No engine calls, except the plan rules shared with `delivery/`.
3. **Deliver:** send the messages the decision asks for (kick-backs, steers,
   retries).

`step(observed:)` skips observing and decides from canned observations. That's
how `fab-dev/factory-*` checks the rules without a model or GitHub. A rule
change needs a canned case in `fab-dev/factory.dang`.

`machine` is derived from `edges` in `factory/rules.dang`. Adding a
transition means adding the Edge there, updating `main.dang`'s header, and
mirroring it in `demoMachine` (`demofactory.go`), so the demo stays truthful.

Update **How it works** (`web/src/Page/HowItWorks.elm`) alongside foundational
changes to the model, such as a new transition or a different rule for
resuming work. Review the guide against the rules, not a list of controls.
A shortcut to an existing action belongs in the manual or in context.
Follow the README walkthrough and run `fab-dev/{lifecycle,factory-kick-backs}`.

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
  loads its tools. Use `holder-spawns-builder-check` (`fab probe --spawn`),
  which uses a recorded model, no real one.
- **Settings and secrets.** `githubToken` comes from user config, and user
  config matches a workspace by its git origin. Synthetic workspaces have none.
  Pass the factory's own token on explicitly (`contributor(githubToken:
  token)`). The check must configure the token the way the owner does (a
  `cmd://` setting), not as a literal.
- **Host.service ports.** A Host.service's `ports` only resolve while it runs.
  Read the port from `endpoint`, and let `withServiceBinding` start it. The
  engine also caches a Host.service per session and module, so checks use
  random ports.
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
    `dag://committer/agent`.
  - Read-only GitHub, from `builderGithub`.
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
  context only. Check `fab-dev/{factory-handoff,delivery-web,test}`.
- **Gate:** `reviewer/`'s gate, which reports its finder and editor handles,
  which the step returns as `agents` with `r<N>/` names.
- **Reading agents:** `Dagger.agent(handle:)` gives state, messages
  (structured, incl. tool calls), lastReply and transcript. An unknown or dead
  handle errors: treat it as "gone" and respawn on the branch head.

## Checks

```sh
dagger check 'fab-dev/factory-*'          # rules on canned state, model-free
dagger check fab-dev/holder-spawns-builder-check   # real spawn, dev engine, recorded model
dagger check fab-dev/notes-module fab-dev/notes-host-tunnel fab-dev/scopes-api
```

Add a canned case for every new rule, a fake-`gh` case (`Factory.pullWith`)
for every new gh behaviour, and a real-path case whenever agent composition
changes.
