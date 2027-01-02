---
name: fab-ui
description: fab's web UI — pages, the live SSE feed, the workstream controls (Tick, Message, Notify, Steer) and what each does, Needs-you cards, themes, and how to check UI changes with the demo and the browser tools. Read before changing anything under web/ or the /v1 endpoints the pages use.
---

# fab's web UI

One Elm application in `web/`, written so it can be translated to Dang's
frontend architecture later. `server.go` serves its `index.html` for every
page and its assets at `/static/`, from `web/dist`, embedded. Home,
Conversations, Findings and Usage also have a [version in Dang](#the-app-in-dang).

## Building

- `web/dist` is built, never committed: [export the assets](../../../README.md#build-from-a-checkout)
  before `go build` on a host. `fab-dev/web`
  checks it builds; `fabBinaryWithUi` (`demo`, `live`, the browser tests)
  builds it in, while the API checks' `fabBinary` leaves it out. Both come
  from the official go module's `cmd/fab` build. A fab built without it
  serves a page saying how to build it.
- `web/e2e` is a Playwright Test project, which the official `playwright`
  module runs (one check per spec) in `fab-dev/browserBase`: fab with its
  UI, the seeded ledgers in `/fixtures`, and the factory's machine for the
  lifecycle spec. `fixtures.mjs` gives each spec its own `fab serve --demo`
  (`test.use({ demo: { settle, seed, manual, held } })`) and attaches its
  screenshots (`screens`) to the report. Add a spec under `web/e2e/tests`.
  Screenshots and fab's logs: `dagger api call playwright project
  --path=web/e2e report export --path=tmp/playwright-report`.
- `fab-dev/web.dang` does the build: `elm make --optimize` and esbuild
  (minify, CSS bundling with the Inter and JetBrains Mono fonts), and
  `web/build/themes.mjs` turns tinted-theming/schemes (pinned) into
  `themes.js`.
- Layout of `web/`:
  - `src/Main.elm`: routes, the shell (nav, live indicator, scheme
    picker), ports.
  - `src/Page/*.elm`: Home, Workstream, Notes, Sessions; each has
    `init`, `update`, `view` and `reload` (what a feed entry triggers).
  - `src/Needs.elm` (Needs-you cards), `src/Delete.elm` (the deletion
    dialog), `src/Api.elm` (types, decoders, requests), `src/Ui.elm`
    (pills, buttons, sections), `src/When.elm` (times).
  - `src/Icon.elm`: the Lucide icons used, from `chandru89new/elm-lucide`;
    add one there by its camelCased Lucide name.
  - `static/style.css`, `static/boot.js` (the scheme before first paint,
    and the ports: the SSE feed, the scheme), `static/index.html`.
- Colours are base16 slots only (`--base00`..`--base0F`, mapped to roles at
  the top of `style.css`). The default follows the system: Rosé Pine, or
  Rosé Pine Dawn in light mode; the picker offers every scheme.

## The app in Dang

`web/dang/app` lives at `/static/dang/findings/`: one document, one header,
the same endpoints. `?page=home` is the live floor (`queue` selects a queue),
`?page=conversations` opens the conversation reader (`thread` and `turn`
select a passage), and `?page=usage` is Usage, with the same query as
`/usage` after it. Anything else is Findings. Elm stays the default.
Dang Home has the floor, queues, Start, Notify, factory answers and
session prompts. It links out for note answers and owner-only PR opening.
A note answer must not restart finished work: don't wire that POST until
the server enforces this even if a queued steer races completion.
A change to what `Page/Findings.elm` or `Page/Usage.elm`
shows needs the same change in `web/dang/findings` or `web/dang/usage`, and one to
`Main.elm`'s header in `web/dang/app/header.dang`, or the `dang-*` specs fail.
Links and layout that differ on purpose are not compared.

- The address alone says which page is shown (`Route` in `app/main.dang`), and the
  header, title and content each follow from it. Keep no second record of it.
- Each page is a component with its own messages and commands. Findings saves
  still complete while away. The app wraps child messages (`OfUsage`) and tells
  a page of a new address with its `Visit`. For another page: its module, then a line or so each in
  `Route`, `routeOf`, `titleOf`, `Msg`, `update`, `arriving`, `view` and the header.
- The parent maps the active page's subscriptions: Home and Conversations
  use Kit's global feed and clock for activity and periodic refresh. Leaving
  retires read tags and sources. On Home, a notification asks for fresh
  snapshots, not a new connection; the cursor advances on a successful read,
  not on receipt of an event.
- Conversations also subscribes to the running thread's live tail. The feed
  and tail reconnect independently. The tail previews the next committed
  position; refresh durable detail to catch up. Hidden readers suspend all
  subscriptions. Keep saved messages in the DOM for native Find and selection.
- `update` asks the mounted Findings or Usage for its `holding`: what the reader
  typed or opened is only in the document, and the next view may take it away.
- Links and the search form are plain ones, with real addresses. `fab-following`
  (`app/page.mjs`) hears those to this document and leaves the browser every other,
  a new tab's too. Back and Forward keep what a page has; a link to Usage from
  Findings is a new visit to it. A link to where the page is adds no history.
- Going Back or Forward ends where that entry was left (`toPlace` in `kit`), once
  the view is of it, and a link at the top. Firefox scrolls before the view is
  there, so the page notes each entry's place itself, under an id in
  `history.state`. What the reader does first wins over it. Run what touches this
  in all three of `engines` (`web/e2e/dang.mjs`).
- Usage reads one summary at a time too, then the last one wanted. Coming back to
  one that was read shows it again; one that failed is read again. It shares
  HTTP's three reads with Findings: with two saves being checked and a summary on
  its way, coming back to the list can say HTTP is busy, and **Try again** reads it.
- Views are remade whole for every message, and `embedView` makes the plans the
  compiler has for them of no use. That shows from several hundred rows or columns
  on. Measure on such data before adding to what a view does.
- Usage's counts are Floats, checked by `exact`: a number JS can't hold is an error
  on the page, never a rounded one. An `Int` that large can't be rescued.
- `usage-pointing` (`usage/page.mjs`) hears the pointer over the chart, as Dang has
  no handler for it, and says only what changes something.
- `fab-dev/web.dang` builds the compiler, its browser client and its HTTP and
  history libraries from one pinned commit, beside the colour schemes' pin. The
  web target is experimental: move the pin on purpose, and run the `dang-*` specs.

In Findings:

- Any render sets fields and folds to what the view says. The view therefore
  says what the document has (`typed`, `unfolded` and `drafted` in `page.dang`),
  and typing sends no message, so it doesn't render the list.
- Give whatever an answer can move or remove a `key:` of what it is (a
  finding's `ref`, a TASK's id, a button's part), never its place: without one,
  the keyboard focus passes to another finding, and Enter opens the wrong one,
  or saves.
- When what had the focus goes, the browser goes on from there: Tab is about
  where it was, and Enter does nothing. Don't move the focus, but for **Try
  again**, to the count (`keepFocus`). For the same reason, a control that can't
  be used while it has the focus is `aria-disabled`, not `disabled`, and
  `update` is what refuses it.
- One read of the list at a time: HTTP refuses a page more than three reads, and
  saves need room to be checked. Another search therefore waits for the read on
  its way, however slow, and the page says it is loading. Once that one ends, or
  fails, only the last search made is read. Coming back during a read (`Kept`), or
  a save, reads again after it. Only that last answer counts, and only whole: a
  finding that can't be read is an error, not a shorter list.
- A follow-up is posted once, by a submit, and never again by the page. Only
  fab's own 200 or 4xx says what came of it. After anything else the outcome is
  unknown: the page reads the finding by its `ref`, says what it is linked to,
  and keeps the draft. A browser may deliver one post twice, so "already linked"
  can be about this very save.
- A failed read after a save is not a failed save. Say both, and offer only to
  read again. The page keeps each save (`saves`), whatever is followed up next,
  until a read begun after it says what the finding is linked to.
- A finding that settles is another card, and a folded one. With a draft in it,
  open it (`folds`) and give the focus back (`refocus`), whichever read says so.
  It keeps its place in the list until the draft is done (`rank`), and `steady`
  undoes what a read, or its failure, moved the draft by in the window. Neither is
  for a reader who has gone on, which **Try again** isn't. `toBeVisible` passes
  outside the window: specs measure where it is.
- `web/dang/tests` plays the page without a browser, in the build: for messages
  that no button sends any more by the time they come.
- The draft's fields have no `name`, and its form is `method="dialog"`: nothing
  typed in it may reach an address.
- To take the app out, remove `web/dang`, the links in `Page/Findings.elm` and
  `Page/Usage.elm`, the build stage and the specs. Nothing is stored for it.

## Pages

- **How it works** (`/how-it-works`, `Page/HowItWorks.elm`) explains
  fab’s model. Update it with foundational changes to that model. Review
  what an owner’s choice does, not whether the guide shows every way to
  make it. Follow the [lifecycle walkthrough](#lifecycle-walkthrough).
  Prefer discoverable controls and contextual help. Apply the
  [documentation policy](../../../AGENTS.md#documentation) in review:
  don't require a README entry or docs change for every feature.
- **Home** (`/`): the factory floor (`Page/Home.elm`, `static/inbox.css`).
  Build → Gate → Deliver lanes with counts and a card for every workstream
  in them, newest first (update age, waiting or working, gate round, each
  open PR's current verdict), Intake, one summary each for Done and Failed,
  every Ready row, and a rail with all of Needs you, ranked (fab's retry
  questions folded into one row), and the five Latest updates. The page
  grows and scrolls with the work: don't cap, fold or paginate active work
  or give a list its own scroll area. Only history stays compact. Live
  updates don't scroll the page, and Back returns to the card you opened.
  Phones put Needs you, Open PRs and Ready shortcuts above the stacked
  lanes. Every count opens **All work**, a modal with every queue and phase,
  a scrollable list and the selected item with its answer controls (a nested
  dialog on phones); `#answer-<id>` and `#needs-you` open it too. It gives
  way while a deletion or Abandon preview is open. Latest updates and `/`
  search use workstream update times. New workstream
  opens the composer (title, repo, base, brief and the **path**, prefilled
  as `<repo name>/<slug of the title>`; a suggestion not typed is sent
  `unique`, so fab suffixes it if taken). **Needs you** holds the cards
  for factory questions, pending prompts and QUESTION notes holding up active
  workstreams. **Questions** lists all open QUESTION notes, active blockers
  first. Each group is **ranked by leverage, then age**, as `GET /v1/needs` ranks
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
  - the phase stepper with rounds, the Dagger Cloud trace link, and a
    menu with Tick, its scope, its notes and Delete;
  - Steer and Notify, Notifications if any, Results as they arrive, agents
    (transcript, message box, pause, resume and stop, confirmed in place)
    and Activity (linked entries or raw).
    The side panel holds Needs you (its scope's, by leverage, plus questions
    elsewhere that hold it up), **Blocked by**, TASK evidence in citation
    order, remaining pull requests, gate rounds with their `r<N>/` agents
    and answers, scope notes and folded Details (session, prompt queue,
    sessions and their traces, factory state).
  - **Results** (`Page/Results.elm`): expandable RESULT excerpts and the
    report note. The sandboxed HTML loads only on request; there's also a
    standalone link. Previous reports and notes predating the latest steer
    or return to Build are marked stale. A citation of the whole revision
    (not just an image) in TASK evidence reaffirms a note.
  - On phones the shared stepper puts labels and rounds below the dots to
    keep every phase visible. The rail still follows agents and Activity,
    even on Done. Use **Task & evidence** above Results for quick access
    to the same citations without scrolling through Activity.
- **Notes** (`/notes`, also `/scopes` and `/memory`): expand the branch
  index, focus a folder with `?scope=`, or drill into a count. `NoteIndex.elm`
  groups the current revisions by path; `?q=`, `label`, `kind` and stored
  `status` intersect. Dropped is opt-in. Ready and Questions keep server
  rank, excluding external dependencies from local counts. **Start…** opens
  Home's composer, prefilled. `#note=` and legacy `?note=` open the shared
  reader (`NoteReader.elm`). The scope has a brief; **…** includes Needs
  you, Move and Delete. Move takes a new full path and follows it on success.
  `POST /v1/scopes/{path}/move` with `{to}` is owner-only; `scope.moved`
  refreshes every stream. No merges, active workstreams or open questions.
  `move.go` reserves former ids and keeps files at the original path.
- **Sessions** (`/sessions`), in tabs:
  - held sessions and their prompt queues (and why a session has none);
  - every workstream session and its trace;
  - prompt rules and forever grants (each grant can be forgotten);
  - the engine's session archive, filterable.
- **Report** (`/r/<path>/report.html`): the reporter designs the entire
  document. Native HTML/CSS controls work in an opaque-origin sandbox;
  no scripts, form submissions or remote resources.

**Delete** (`Delete.elm`): on the workstream
page, the selected scope on Notes, Needs-you cards and the Notes
reader (a workstream's TASK note offers to delete the
workstream). The dialog shows `DELETE …?preview=1`, sends its token back,
and shows the new preview if the set changed. Always show the history
notice: messages and copies can survive deletion. A workstream or scope is
confirmed by typing its path; GitHub is touched only if ticked. Pages
reload on the `deleted` feed entry (sent to every stream, `?ws=` too); a
deleted workstream's page says so, and Notes marks a missing scope or note rather
than silently widening a scoped search.

In `/v1` calls a workstream or note id is one segment, slashes escaped
(`Api.escape`, `Url.percentEncode`); pages take the real path.

## Rules for changes

- The pages update live over `GET /v1/events` (SSE): each entry reloads
  the page's data (debounced). Typed input lives in the model, so it
  survives reloads; drop a card once it's answered.
- Show less: secondary detail goes behind a fold, a menu or a tooltip.
- Writes are same-origin JSON POSTs. fab answers only to localhost, IP
  addresses, the `--listen` host and `--host` names (a DNS-rebinding guard).
- Check light and dark (the default schemes) and one other scheme.
- Never render secret answers, and never show fab's own URL in anything that
  leaves fab (PRs).

## Workstream controls

- **Tick:** step the factory now, the same as the background ticker. What it
  does depends on the phase: intake retries the spawn, build re-reads (or
  respawns) the builder, gate runs the gate, deliver marks ready or polls the PRs.
  It does nothing while a question is open.
- **Edit stages…** (in **…**, and **Change stages…** on a parked Gate
  question, `?stages=edit`): `POST /stages` queues the choice, and the factory
  applies it. The editor (`stagesEffect`) says what saving does right now from
  the live detail; `settleStages` mirrors `stagesFrom` in `rules.dang`.
  Shares `Stages.elm` with the composer.
- **Models** (`Models.elm`: Settings, Start and the workstream's header): one
  row each for Build, Gate and Report, over `ModelPicker`. Start sends only
  overrides, and the server fills in the defaults.
- **Message this agent:** goes straight to that agent's mailbox, and the
  factory never sees it. It's safe mid-build; after build, it can produce
  ungated work.
- **Steer this workstream:** goes through the factory. It's added to the
  brief, sent to the builder (or a respawned one), and reopens build.
- **Notify** (beside Steer, and **Notify…** on Home for several at once):
  `POST /v1/notifications` records context for unfinished workstreams. No
  factory event, brief change or new turn. `Notifications.elm` lists them
  with who has each, **Replace** and **Withdraw**. Home's choices stay as
  they were when the dialog opened, and the server skips any that finished.
- **Pause / Resume / Stop** (on each agent's row, by its recorded state):
  `POST /v1/agents/<handle>/pause`, `/resume` and `/stop`. Resume checks
  for live PAUSED and adds no message. **Send & resume** (`/send` with
  `resume: true`) queues one message and resumes the same paused agent,
  including a reporter or gate agent. A plain send leaves pauses alone.
  `delivery` is the engine's receipt (QUEUED, STARTED or STEERED), separate
  from `resumed`. On `resumeError` the send succeeded: clear the draft,
  retry only Resume. Activity logs the send and resume separately.
  Stop asks first; a builder fab waits on then settles STOPPED, and
  the factory fails the workstream with Retry (a new builder) / Abandon.
- **Delete…:** for a workstream that should never have existed (see
  above); Abandon is the way to retire real work.

## Browser specs

On top of [the rules for every test](../../../AGENTS.md#tests-that-fail-only-when-something-broke):

- Assert with `await expect(locator)…`, which retries. `assert` on a
  one-time `count()`, `innerText()` or `inputValue()` races the page's update,
  unless an earlier wait already settled it.
- To see an agent or the chief at work, or finish its turn, use
  `demo: { held: true }` and `clock.settle(id)`. A finished workstream's
  reporter is a turn of its own.
- The page reads everything again every 30 seconds. Call `quiet(page)`
  before `goto` in a spec that counts or holds requests.
- Wait for a menu or dialog to close before clicking what it covered.
- Make each test independent, with its own ledger. Files run in parallel and
  tests within one run in order, so split by file to save time. Conversations
  specs share `web/e2e/chat.mjs`: seeded or mocked threads, their locators and
  `probe`, which opens a thread with the proposals you give it.
- Use Go for what the server decides. Keep the browser for what only it can
  show: focus, layout, history, typing against live updates.

## Lifecycle walkthrough

Review `/how-it-works` against the rules and real controls, not just the
illustration. Can the owner predict what happens next, including exceptions?
Flag stale explanations and missing transitions. Don't write a second spec
or adjust the rules to fit the drawing.

1. Start with the still. Distinguish recorded notes, derived badges and the
   factory phase. Try a counterexample on paper: answer under completed work
   or drop the last dependency. Surface surprising results for design review.
2. Run `dagger check playwright/projects/tests/test
   --playwright-test-file=tests/lifecycle.spec.mjs` and `dagger check
   fab-dev/rules/test --fab-dev-rule=kick-backs`. Chromium
   compares Explore routes (pills, arrows and gate-cap destinations) with
   `factory.machine` and playback with `step` on canned observations.
3. Try the local guide with the keyboard on a narrow screen. Edit and accept
   the proposal, inspect the export brief, answer JSON, choose `sample/atlas`
   and start. Answer the waiting builder and find the same exchange in Notes.
   Check the TASK after merge, steer and a second merge. Try Stop and Abandon,
   and check drafts without PASS. Nothing here should write to the server.
4. Separately follow `atlas/export` in a fresh demo. `web/e2e/tests/lifecycle.spec.mjs`
   creates the six notes with `POST /v1/notes` before comparing them;
   for a manual run, post the same fixtures first. The demo doesn't seed
   `atlas` by default. Check inheritance and sibling exclusion in Brief.
   Compare both blocked tasks before and after CSV, both revisions, a blank
   Repo before selecting `sample/atlas`, adoption at the same path and
   completion evidence. Reload Notes: only the answering revision pairs
   the decision with the question.
   The demo reruns a gate and simulates merge, not an automatic kick-back.
5. Check causes and waits against `factory/rules.dang`, `fab-dev/rules`
   (waiting, steer, kick-backs, closed PRs, retry, abandonment), TASK effects
   in `ledger.go`, routing in `runner.go` and badges in `scopes.go`. Include
   walkthrough results and light/dark and mobile stills for lifecycle UI changes.

## Checking a UI change

- Run `fab serve --demo` (`--demo-no-token` shows delivery failing). On a
  fresh fab.db it seeds one workstream with a prompt of every type, and
  scopes (blocking questions, cross-scope `blockedBy`) for Needs-you's
  ranking and the Notes page, TASKs ready to start (one readied by a
  seeded answer), and decisions (including a legacy DONE one). Create
  workstreams from the composer to walk the phases.
- Builders get the browser tools from `[modules.browser]` in this repo's
  default `dagger.toml` modules. Use `run` with `service: "dag://fab-dev/demo"`
  (builds your workspace), `serviceHostname: "fab"` and `url: "http://fab:7070"`.
  In the script, `await page.goto(baseURL)` and wait for the UI you're
  checking, not network idle: the SSE stream stays open. Set `timeoutMs`.
- Capture light and dark (the default schemes) and one other scheme. Let
  fonts and theme transitions settle before `await screenshot("light.png")`;
  use a distinct name for each view. Inspect each image with
  `viewScreenshot(run: <handle>, path: "light.png")`.
  Check layout, clipping and contrast; fix issues and recapture as needed.
- Then mount the images worth showing with `mountArtifacts(run: <handle>,
  path: "light.png")`. Reference the returned paths in the `openPullRequest`
  or `updatePullRequest` body, e.g. `![Light](tmp/browser/<handle>/light.png)`. Don't commit images.
- The `inbox` spec checks live selection, answering and large queues.
  `fab-dev/api`'s `prompts` case checks the prompt endpoints over the demo,
  `scopes` scopes, Needs-you's ranking and answer routing, `ready` the
  Ready list and starting from it, `delete` deletion, and `web_test.go`
  the pages' server side.
