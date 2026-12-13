---
name: fab-ui
description: fab's web UI — pages, the live SSE feed, the workstream controls (Tick, Message, Steer) and what each does, Needs-you cards, themes, and how to check UI changes with the demo and the browser tools. Read before changing anything under web/ or the /v1 endpoints the pages use.
---

# fab's web UI

Plain HTML, CSS and JS in `web/`, served by `server.go`. There's no build step.

## Pages

- **Home** (`/`): the composer (title, repo, base, brief and the **path**,
  prefilled as `<repo name>/<slug of the title>`; a suggestion not typed is
  sent `unique`, so fab suffixes it if taken), phase columns (cards show
  the path and a derived **blocked** badge), Running now, and **Needs
  you**. Needs you holds the cards for factory questions, QUESTION notes
  and prompts, **ranked by leverage, then age**, as `GET /v1/needs` ranks
  them (`NoteIndex` in `scopes.go`): each card says what it blocks, how
  much waits on it, and which workstream has an agent idle on it. An
  answered note card stays a while, saying what the answer steered and
  what it made ready. **Ready to start** lists the TASKs `GET /v1/ready`
  ranks (open, not blocked, no workstream at the path, no open work under
  it, no `pr:` label; by what they unblock, then age); a card's
  **Start…** fills the composer (path = the TASK's id, its single `repo:`
  label or the owner picks, base main) and never starts anything itself.
- **Workstream** (`/ws/<path>`, real slashes: `/ws/fab/notes/dogfood`;
  link with `wsHref`):
  - breadcrumbs of its scopes, a blocked badge, the workstream it is part
    of;
  - the phase strip, rounds and the "View in Dagger Cloud" link;
  - the agents table, with transcripts and Cloud links;
  - the event log, readable with a raw toggle; entries link where they
    happened;
  - gate rounds with their `r<N>/` agents;
  - a side panel: Needs you (its scope's, by leverage, plus questions
    elsewhere that hold it up), **Blocked by**, **Tasks inside**, the notes
    in its scope plus a brief link, the final report, answered questions,
    where it is, and the factory state.
- **Scopes** (`/scopes?scope=<path>`): the tree of paths (workstreams with
  their phase, notes by kind, namespaces) with counts over each subtree
  (open and blocking questions, max leverage, tasks and blocked tasks,
  done, decisions, workstreams; a ready badge); the selected scope's
  Needs-you, its Ready list (Start links to Home's composer, prefilled
  through `/?start=<id>&title=…`), and its brief as an agent there gets it.
- **Memory** (`/memory?scope=` or `?label=`): notes, with derived badges.
- **Sessions** (`/sessions`):
  - every session and trace, with which workstream it belongs to;
  - prompt queues (and why a session has none);
  - prompt rules and forever grants (each grant can be forgotten).
- **Report** (`/r/<path>/report.html`): the reporter's HTML, served with a
  policy that blocks scripts.

**Delete** (`deleteDialog`/`deleteLink` in `app.js`): on the workstream
page, the selected scope on Scopes, note cards (Needs-you, Memory) and a
note's history on Memory (a workstream's TASK note offers to delete the
workstream). The dialog shows `DELETE …?preview=1`, sends its token back,
and shows the new preview if the set changed. A workstream or scope is
confirmed by typing its path; GitHub is touched only if ticked. Pages
reload on the `deleted` feed entry (sent to every stream, `?ws=` too); a
deleted workstream's page says so, and Scopes and Memory drop a selection
that is gone.

In `/v1` calls a workstream or note id is one segment, slashes escaped
(`encodeURIComponent(id)`); pages take the real path.

## Rules for changes

- The pages update live over `GET /v1/events` (SSE). Keep typed input across
  live reloads, and drop a card once it's answered.
- Writes are same-origin JSON POSTs. fab answers only to localhost, IP
  addresses, the `--listen` host and `--host` names (a DNS-rebinding guard).
- There are two themes, Inkstained light and dark (`theme.js`, `app.css`).
  Check both, along with the pixel-art logo and favicon that match the
  palette.
- Never render secret answers, and never show fab's own URL in anything that
  leaves fab (PRs).

## Workstream controls

- **Tick:** step the factory now, the same as the background ticker. What it
  does depends on the phase: intake retries the spawn, build re-reads (or
  respawns) the builder, gate runs the gate, deliver opens or polls the PRs.
  It does nothing while a question is open.
- **Message this agent:** goes straight to that agent's mailbox, and the
  factory never sees it. It's safe mid-build; after build, it can produce
  ungated work.
- **Steer this workstream:** goes through the factory. It's added to the
  brief, sent to the builder (or a respawned one), and reopens build.
- **pause / stop** (on each agent's row, by its recorded state): `POST
  /v1/agents/<handle>/pause` and `/stop`, the engine's `agent(handle:) {
  pause(interrupt: true) }` and `{ stop(kill: true) }` (`EngineAgents`; over
  plain GraphQL they return IDs, so there's no subselection). Each is logged
  as yours (`agent.paused`, `agent.stopped`). Pause + Steer is interrupt and
  redirect: the steer's send resumes the builder. Stop asks first; a
  builder fab waits on then settles STOPPED, and the factory fails the
  workstream with Retry (a new builder) / Abandon.
- **Delete…:** for a workstream that should never have existed (see
  above); Abandon is the way to retire real work.

## Checking a UI change

- Run `fab serve --demo` (`--demo-no-token` shows delivery failing). On a
  fresh fab.db it seeds one workstream with a prompt of every type, and
  scopes (blocking questions, cross-scope `blockedBy`) for Needs-you's
  ranking and the Scopes page, and TASKs ready to start (one readied by
  a seeded answer). Create
  workstreams from the composer to walk the phases. From a sandbox, bind
  `fab-dev`'s `demo(source)` service (it builds your workspace) as `fab`,
  and open `http://fab:7070`.
- Screenshot both themes. Bound every attempt: a page holding the SSE stream
  open never "finishes loading", so don't wait on network idle. If the repo
  has no browser tools, `install("github.com/vito/agents/browser")` and use
  its `run`/`viewScreenshot`. Then `mountArtifacts`, and reference the images
  in the PR body by their `tmp/browser/...` paths through `planPullRequests`.
  Restore `dagger.toml` before committing, so the install isn't committed.
- `fab-dev/prompts-api` checks the prompt endpoints over the demo,
  `fab-dev/scopes-api` scopes, Needs-you's ranking and answer routing,
  `fab-dev/ready-api` the Ready list and starting at a ready TASK,
  `fab-dev/delete-api` deletion, and
  `web_test.go` the pages' server side.
