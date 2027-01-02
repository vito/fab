# Configure a host

## Install Dagger

Follow the [standard installation instructions](https://docs.dagger.io/getting-started/install/)
for **Dagger v1.0.1** or later. Check `dagger version` and have Docker
running. The CLI starts the matching engine; keep the two on the same
version, or Fab can miss what Dagger summarized in a long conversation.
[Building the assets](../README.md#build-from-a-checkout) requires a Linux
amd64 engine even for the demo. Once built, the demo runs without Dagger.

To run Fab's checks (`dagger check`), also put [ripgrep](https://github.com/BurntSushi/ripgrep)
(`rg`) on the PATH. The Playwright module finds the browser tests with a
workspace search, which Dagger runs with the client's `rg`; without
it, `dagger check -l --all` lists no `PlaywrightTestFile.test` items and the
browser tests don't run.

Fab finds agents, approvals and questions in other sessions, but only on the
same engine. Keep all live sessions on **one engine**, including across server
restarts. Don't replace an engine holding active sessions;
[restarting the server](operations.md#restart-without-interrupting-work)
leaves them running. The one exception is a workstream you start on
[Dagger Cloud](#offer-dagger-cloud-engines).

## Connect GitHub

Sign in with `gh auth login` as the user who runs Fab. There is nothing to
enter in Fab: **Settings** shows who `gh` is signed in as. Work on GitHub and
chiefs use that login, and an open session picks up a new one at its next step.

- **Access:** the login needs to read the repositories (including organization
  SSO for private ones), push to them or to your forks, and open and edit pull
  requests. Agents get read-only `gh` tools with it. Never put credentials in
  a URL, brief or conversation.
- **Git:** `gh auth setup-git` in the [live setup](../README.md#connect-your-forges)
  lets Dagger fetch private modules. It doesn't replace the login: a Git
  helper or SSH agent alone doesn't authenticate a private checkout.
- **Host:** Fab also runs `gh` itself, for merge polling, checking pushed
  heads on upgrade and optional GitHub cleanup. `fab serve --gh` selects
  another `gh`.

Fab gives Dagger the command `gh auth token`, not the token. That wins over a
`githubToken` you set with `dagger settings` for an earlier Fab, which is only
used while `gh` is signed out. You can remove it.

### Contribute from a fork

If you can't push to a repository, Fab works from your fork of it, and
[you open the pull request](workstreams.md#open-a-pr-on-someone-elses-project)
after review. Make the fork first at `https://github.com/OWNER/NAME/fork`: Fab
doesn't, and doesn't keep its default branch up to date either. It can have any
name, but has to belong to the account `gh` is signed in as.

Before a builder starts, Fab asks GitHub whether you can push, and looks for
the fork. If you have none or several, or GitHub doesn't answer, the
workstream stops there and says what to do, then **Retry**. Where you can
push, Fab uses the repository itself, even if you also have a fork.

## Connect Tangled

Fab works on public repositories on [Tangled](https://tangled.org), your own
or someone else's. Private ones aren't supported.

1. If you don't own the repository, fork it on the site, even if you are a
   collaborator. Fab doesn't make the fork. It pushes to your fork and opens
   the pull request from there. A repository you own needs no fork: Fab pushes
   the branch straight to it. If you do have a fork of it, Fab uses that.
2. [Make an app password](#make-an-app-password).
3. In Fab, open **Settings**, enter your handle and the password, and choose
   **Connect**. Fab logs in to check them before it saves anything.
4. Start a workstream with `https://tangled.org/<handle>/<name>` as the repo.
   The first one compiles a helper, which takes several minutes.

Before a builder starts, Fab logs in and looks for the place to push. If
either fails, the workstream stops there and says what to do. A review of an
existing pull request writes nothing, so it needs no login.

If Tangled ever refuses the password, connect again with a new one, then
**Retry**. Open sessions and builders at work use it from then on. If you
connect another account instead, a builder already at work can't push: it
still works as the old one.

Fab keeps the password in `$FAB_HOME/tangled/`, in a file only its user can
read, and never shows it again. It isn't in `fab.db` or its backups.

- The reviewed draft [stays in Fab until PASS](workstreams.md#choose-a-path-and-start-work).
  Fab adds no footer to a description there.
- On a repository that isn't yours, [you open the pull request](workstreams.md#open-a-pr-on-someone-elses-project),
  with a note of your own if you like.
- Cleanup can't close a pull request or delete a branch on Tangled. It links
  to the page where you can.

### Make an app password

A Tangled account is an AT Protocol account, the kind Bluesky has, and app
passwords belong to that account. An app password isn't the account's main
password, which Fab doesn't need, and you can revoke it without affecting
anything else.

1. Sign in at [bsky.app](https://bsky.app) with your full handle, whoever
   hosts the account. That includes `*.tngl.sh` accounts, made on Tangled:
   Bluesky finds the host from the handle and asks you to confirm it.
2. Open **Settings → Privacy and security →
   [App passwords](https://bsky.app/settings/app-passwords)** and add one.
3. Name it, for example `fab-tangled`: names have at least four characters.
   Leave access to your direct messages off.
4. Copy the password. It is shown only once.

To revoke it, delete it on the same page. **Remove** in Fab's Settings only
deletes Fab's copy.

## Select models and repository tools

Configure provider credentials in the service user's Dagger environment.
The model catalogue isn't a list of authorized models.

**Settings** holds the default model and effort for each kind of agent:

| Setting | Agents |
| --- | --- |
| Build | The builder and any replacement, including a private report it writes |
| Gate | Every finder and the editor |
| Report | The reporter, also on routes without Deliver |

Start shows what each stage will use, and you can override any of them. An
override replaces the whole choice: model, provider and effort. Anything unset
is Dagger's default. A workstream keeps what it started with; changing a
default only affects new ones. Edit a workstream's models from its header. A
change needs that stage's agents idle, so Gate can change while the builder works.

**Settings** also lists the repositories where you let Fab [open PRs on someone
else's project](workstreams.md#open-a-pr-on-someone-elses-project) without
asking. **Ask again** removes one. You add them from the form that opens a PR.

A chief without an explicit model uses Dagger's current default on each new
turn, not these settings.

Fab creates `$FAB_HOME/fab.toml` (`--config` to override, `fab-demo.toml`
in the demo). Its `[environments]` maps stages to optional environments in
the **target** repo's `dagger.toml`: `build = "dev"`, `gate = "review"`,
`report = "report"`. New agents inherit default modules even if there's no
named environment. A named environment can add or override tools. Dagger's
per-remote user config also applies. Only use trusted repos: modules can
supply prompts and run code. Independent tools with credentials can write
even when the agent's `gh` tools are read-only.

## Offer Dagger Cloud engines

A workstream can run on an engine of its own in Dagger Cloud, away from this
machine. It's off until `fab.toml` pins a version:

```toml
[cloud_engine]
version = "v1.0.1"
# cli = "/opt/dagger/v1.0.1/dagger"
```

- **`version`** is a stable release, or the full commit SHA of a
  `dagger/dagger` main build whose CLI and engine image are both published.
  Many commits have neither. A workstream keeps the version it started with.
- **`cli`** is a `dagger` on the PATH or an absolute path, by default `dagger`.
  One of another version downloads the pinned CLI and runs that. Your local
  CLI and engine stay as they are, whatever version they are.

The service account needs a Dagger Cloud login (`dagger login` or
`DAGGER_CLOUD_TOKEN`) whose organization can use Cloud engines. Fab stores no
credentials for it. `--session-cmd` doesn't apply to these sessions.

**What goes there.** The workstream's whole session: its builder, reviewers
and reporter, everything they run, the target repo, and the Fab checkout whose
modules they use. That session has the same access as a local one: your model
provider keys, Dagger user config and Git credentials. Work on GitHub has
`gh`'s token and work on Tangled your app password, each read from this
machine for each use. The session reaches Fab's API through its own
connection, so Fab isn't exposed. The ledger, chiefs, merge polls and other
workstreams stay here. A model endpoint only this machine can reach won't work
from there.

A separate engine isn't a promise of a dedicated CPU. For when it ends, see
[Dagger Cloud engines](operations.md#dagger-cloud-engines).

## Decide what needs approval

Check the generated `[[prompts.rules]]` before starting work. By default
Fab answers `git-push` approvals for the builder's `fab/<workstream>/*`
branches in that workstream's repo. This doesn't cover a separate remote
approval (`git-push-remote`) or a force-push prompt. Nor does it cover
[your fork](#contribute-from-a-fork), which is another repository, or Tangled,
where a push goes to the server that has the repository, such as
`https://knot1.tangled.sh/<handle>/<name>`: approve the push when Fab asks.
To disable the rule, remove its block, not the file: a missing file restores
defaults at startup.

Before approving a delayed remote or force push, check that the PR is still
open on the intended branches. Deny the push if it has closed, merged or
been retargeted. Dagger asks for this approval inside the Git operation,
after Fab's last PR check. The lease still protects the branch tip, but
approval can update an unchanged branch even if the PR has changed.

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
