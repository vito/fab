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

2. **fab**, from this branch:

   ```sh
   git clone -b runner https://github.com/vito/fab ~/src/fab
   cd ~/src/fab
   go build -o ~/bin/fab ./cmd/fab
   ```

3. **A GitHub token for the factory** (it opens draft PRs and reads
   branches, and builders' read-only `gh` tools use it too; builders push
   with their own committer tools). Without it, delivery fails and the
   workstream asks you to retry, and builders can't read issues or PRs.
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
   base, brief). `--listen 100.x.y.z:7070` serves the tailnet instead;
   the API is unauthenticated, so keep it off public interfaces. fab
   answers only to localhost, IP addresses and the `--listen` host (a guard
   against DNS rebinding); add `--host vito-box.tail2c9e.ts.net` for each
   other name you open it by.

State lives in `$FAB_HOME` (default `~/.local/share/fab`): `fab.db` (ledger,
notes, session index), `reports/<ws>/` (the final `report.html`),
`attachments/<ws>/` (screenshots builders' pull requests show, which fab
attaches with `gh --attach`), and `sessions/`: for each held
workstream session, `<ws>.json` (its port, token and holder pid, mode 600)
and `<ws>.log` (its holder's and `dagger`'s output).

Restarting fab (to upgrade it, say) is a non-event. Each workstream session
is held by a detached `fab hold` process that outlives `fab serve`, so its
agents keep working; the next `fab serve` reattaches to the holders and
resumes waiting on the agents from the ledger. A new serve waits for the
old one to exit (`$FAB_HOME/serve.lock`).

- **Shutdown.** On SIGINT or SIGTERM, `fab serve` stops taking work, gives
  steps in flight `--grace` (8s) to finish, and exits, leaving the holders
  running. `dagger api with-session` kills fab `--cleanup-timeout` (10s)
  after passing on a ^C, so raise both together for a longer grace, e.g.
  `dagger api with-session --cleanup-timeout 70s fab serve --grace 1m`.
  `--stop-holders` ends every workstream session instead, and their agents
  with them.
- **Interrupted steps.** A step cut short (past its grace, or fab killed)
  may have spawned agents it never recorded, so that workstream's session
  ends, and the step runs again in a new one.
- **Holders** exit when their workstream no longer needs a session (done,
  abandoned, waiting on a merge), when their session ends, or on SIGTERM.
  Only if a holder is gone when fab comes back do its waited-on agents
  settle as LOST, for the factory to decide what next. On start, fab
  releases holders of unknown workstreams, and of workstreams that need no
  session.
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
- **Upgrades** reach held sessions late: a held session keeps the factory
  module and session command it started with, so changes to `factory/` or
  `--session-cmd` reach a workstream once its session is released and
  reopened (or after `--stop-holders`), not on restart.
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
delivery fail) drives the UI with a built-in demo factory and fake agents.

## Develop

`dagger check fab-dev/test` runs the Go tests; `fab-dev/factory-*` and
`fab-dev/notes-module` check the modules model-free
(`fab-dev/notes-host-tunnel` the notes tools through a Host.service tunnel,
as builders get them), and
`fab-dev/prompts-api` fab's prompt API over the demo. `crossSessionProbe`,
`holderLoadsFactory`, `holderSpawnsBuilder` (a real builder spawned by
`factory { step }`, under a recorded model, calling its delivery tools),
`restartProbe`, `restartServe` and `provenanceProbe`
build a dev engine
from vito/dagger and check the real thing in a sandbox; `promptQueueProbe`
(`fab probe --prompts`) does so for the prompt queue, on an engine from
dagger/dagger's prompt-queue branch.
