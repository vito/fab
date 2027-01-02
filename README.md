# fab 💅

Fab is a private, Dagger-native software factory. Give it a repository on
GitHub or [Tangled](https://tangled.org) and a brief. An investigation or
design can finish with saved results and a private report. For code changes,
a builder opens a draft, agents review it, and Fab marks reviewed work ready.
You answer questions, steer the work and decide whether to merge.
**Fab never merges.**

## Build from a checkout

You'll need Git, Docker, Go (see [go.mod](go.mod)), `gh` with access to
this repo and [Dagger v1.0.1 or later](docs/configuration.md#install-dagger).
The web assets require a Linux amd64 engine.

```sh
gh auth login --hostname github.com  # skip if already signed in
gh repo clone vito/fab
cd fab
mkdir -p "$HOME/bin"
export PATH="$HOME/bin:$PATH"
dagger api call fab-dev web-assets export --path web/dist
go build -o "$HOME/bin/fab" ./cmd/fab
```

Build the assets **before** the binary: Go embeds `web/dist`, which isn't
checked in. Run the remaining commands from this checkout.

## Try it without a model

```sh
demo_home=$(mktemp -d) && FAB_HOME="$demo_home" fab serve --demo
```

Open <http://127.0.0.1:7070>. Try answering a question or starting a
workstream. The demo uses fake agents, simulates delivery and merge, and
needs no running engine. Stop it with Ctrl+C before starting the real server.

## Run live

Use the same Dagger installation. As the user who will run Fab, configure
a model provider as for `dagger agent`.

### Connect your forges

Set up the ones you use.

**GitHub:** Fab works as whoever `gh` is signed in as on this machine, with
[access](docs/configuration.md#connect-github) to the repositories you give
it. Before you start Fab, let Git use that login too:

```sh
gh auth setup-git --hostname github.com
```

To contribute where you can't push, [fork the repository](docs/configuration.md#contribute-from-a-fork).

**Tangled:** once [Fab is running](#start-fab), open **Settings**, enter your
handle and an [app password](docs/configuration.md#make-an-app-password), and
choose **Connect**. Fork repositories you don't own; Fab pushes to your fork.
Only public repositories are supported.

### Start Fab

```sh
fab probe
fab probe --prompts
fab probe --factory
```

The probes don't call a model. If you connected GitHub, check that
`builderGithub` shows your login and `baseHead` a commit.
[Troubleshoot failures](docs/operations.md#diagnose-a-failure).

```sh
dagger api with-session fab serve --workspace .
```

Open <http://127.0.0.1:7070>. **Settings** shows who Fab is on GitHub; if you
use Tangled, connect it there. Then start a workstream with a title, a trusted
repo, its base branch and a brief. The repo is `owner/repo` on GitHub, or
`https://tangled.org/<handle>/<name>`. Watch **Needs you** for decisions.
The API has **no authentication**. Keep it private; repository modules run
code and builders can push branches.

## Learn more

- **How it works** in the app explains the model with an interactive example.
- [Configure Dagger, GitHub, Tangled, tools and approvals](docs/configuration.md)
- [Restart, upgrade and troubleshoot Fab](docs/operations.md)
- [Plan work with a chief, organize notes and steer a build](docs/workstreams.md)
- [Interpret the review gate and decide on delivery](docs/review.md)
- [Use the private HTTP API](docs/api.md)
- [Contribute and review changes](AGENTS.md)
