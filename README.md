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
   branches; builders push with their own committer tools). Without it,
   delivery fails and the workstream asks you to retry:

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
notes, session index), `reports/<ws>/`, and `sessions/<ws>.log` (each
workstream session's `dagger` output). Restarting fab ends its sessions;
waited-on agents then settle as LOST and the factory decides what next.

Without an engine, `fab serve --demo` (add `--demo-no-token` to see
delivery fail) drives the UI with a built-in demo factory and fake agents.

## Develop

`dagger check fab-dev/test` runs the Go tests; `fab-dev/factory-*` and
`fab-dev/notes-module` check the modules model-free. `crossSessionProbe` and
`holderLoadsFactory` build a dev engine from vito/dagger and check the real
thing in a sandbox.
