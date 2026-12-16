# Configure a host

## Choose a Dagger engine

**Building Fab**, even for the demo, requires [cross-session agent lookup
and reads](https://github.com/dagger/dagger/pull/15479). Loading `fab-dev`
checks the whole module before exporting assets. If you see `field "agent"
not found in Dagger`, your engine lacks `Query.agent(handle:)`.

For a demo build, start with this Dagger revision:

```sh
git clone -b agent-cross-session-lookup https://github.com/vito/dagger "$HOME/src/dagger"
git -C "$HOME/src/dagger" checkout --detach 7dfa1189dabb36817c164f4550c73881c1f58463
```

**Live work** also needs the [prompt queue](https://github.com/dagger/dagger/pull/15488)
(`dagger session --prompt-queue`) for approvals and questions. The revision
above doesn't include it. For live use, instead put a local Dagger checkout
with **both** changes integrated at `~/src/dagger`.

With Docker and an existing Dagger CLI, build the matching CLI and engine
from your chosen checkout. Don't replace an engine running active sessions.

```sh
(cd "$HOME/src/dagger" && ./hack/dev true)
export PATH="$HOME/src/dagger/bin:$PATH"
export DAGGER_ENGINE=container://dagger-engine.dev
```

Keep both exports in the environment for the [Fab build](../README.md#build-from-a-checkout).
The resulting demo runs without an engine. For live use, keep the same
exports on restart so all sessions reach one engine.

## Connect GitHub

Use a single host account for setup and service. There are three separate
paths to check, even if all three use the same `gh` login:

- **Factory:** `dagger settings --global` in the [live setup](../README.md#run-live)
  stores a command, not a token, in the user's Dagger config keyed by the
  checkout's Git remote. The token needs contents read access (including
  organization SSO for private repos) and permission to open and edit PRs.
  It also supplies agents' read-only `gh` tools. A Git helper or SSH agent
  alone doesn't authenticate a private Dagger checkout.
- **Builder pushes:** configure Git to push to the target's HTTPS origin.
  If you rewrite pushes to SSH, ensure the service user has working SSH
  authentication. Never put credentials in a URL, brief or conversation.
- **Host:** keep `gh` logged in for merge polling, checking pushed heads
  on upgrade and optional GitHub cleanup. `fab serve --gh` selects the
  polling command.

## Select models and repository tools

Configure provider credentials in the service user's Dagger environment.
The model catalogue isn't a list of authorized models. A workstream keeps
its selection for all agents, including reviewers and the reporter. Without
an override, Dagger supplies the default. A chief without an explicit model
uses the current default on each new turn.

Fab creates `$FAB_HOME/fab.toml` (`--config` to override, `fab-demo.toml`
in the demo). Its `[environments]` maps stages to optional environments in
the **target** repo's `dagger.toml`: `build = "dev"`, `gate = "review"`,
`report = "report"`. New agents inherit default modules even if there's no
named environment. A named environment can add or override tools. Dagger's
per-remote user config also applies. Only use trusted repos: modules can
supply prompts and run code. Independent tools with credentials can write
even when the agent's `gh` tools are read-only.

## Decide what needs approval

Check the generated `[[prompts.rules]]` before starting work. By default
Fab answers `git-push` approvals for the committer's `fab/<workstream>/*`
branches in that workstream's repo. This doesn't cover a separate remote
approval (`git-push-remote`) or a force-push prompt. To disable the rule,
remove its block, not the file: a missing file restores defaults at startup.

For workstream prompts, remembered **forever** grants in the database win,
then the first matching rule. Inspect both in Sessions. Forgetting a grant
doesn't remove a matching rule. Changes to the file apply even to waiting
prompts. Only approvals and explicitly configured boolean prompts can be
automated. Strings, secrets, choices and web chief prompts wait for you.
Check the requesting call before granting access. Enter secrets only in
the dedicated prompt, never in chat.

## Serve on a tailnet

Keep the default loopback listener unless everyone with access is trusted.
The API has no authentication. Bind a private address with `--listen
100.x.y.z:7070` and add `--host box.example.ts.net` for each extra name.
Fab accepts localhost, IP literals and the listen host by default. Host
checks aren't access control.

For trace links, sign in with `dagger login` or set `DAGGER_CLOUD_TOKEN`.
Override the link destination with `org` and `url` under `[cloud]` in
`fab.toml`. Keep installation URLs, session handles and logs private.
