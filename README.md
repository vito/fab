# fab 💅

Fab is a private, Dagger-native software factory. Give it a GitHub repo and
a brief. An investigation or design can finish with saved results and a
private report. For code changes, a builder pushes a branch, agents review it,
and Fab opens a draft pull request. You answer questions, steer the work
and decide whether to merge. **Fab never merges.**

## Build from a checkout

You'll need Git, Docker, Go (see [go.mod](go.mod)), `gh` with access to
this repo and [Dagger v1.0.0-beta.33](docs/configuration.md#install-dagger).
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
a model provider as for `dagger agent`. Give the factory
[GitHub access](docs/configuration.md#connect-github) for checkouts and
draft PRs, and Git separate push access:

```sh
dagger settings --global factory githubToken 'cmd://gh auth token --hostname github.com'
gh auth setup-git --hostname github.com
fab probe
fab probe --prompts
fab probe --factory
```

Check that `builderGithub` shows your login and `baseHead` a commit.
The probes don't call a model. [Troubleshoot failures](docs/operations.md).

```sh
dagger api with-session fab serve --workspace .
```

Open <http://127.0.0.1:7070> and start a workstream with a title, a trusted
`owner/repo`, its base branch and a brief. Watch **Needs you** for decisions.
The API has **no authentication**. Keep it private; repository modules run
code and builders can push branches.

## Learn more

- **How it works** in the app explains the model with an interactive example.
- [Configure Dagger, GitHub, tools and approvals](docs/configuration.md)
- [Restart, upgrade and troubleshoot Fab](docs/operations.md)
- [Plan work with a chief, organize notes and steer a build](docs/workstreams.md)
- [Interpret the review gate and decide on delivery](docs/review.md)
- [Use the private HTTP API](docs/api.md)
- [Contribute and review changes](AGENTS.md)
