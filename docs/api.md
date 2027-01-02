# Use the private HTTP API

The default base is `http://127.0.0.1:7070/v1`. **No authentication**:
keep the service and its responses private. Set `Content-Type: application/json`
on every POST and DELETE, **even without a body** (including previews and
agent controls), or expect 415. The only exception is the [binary note upload](#private-note-files), which requires `application/octet-stream`.
Encode a note or workstream path as **one** URL segment (`atlas%2Fexport`),
unlike the UI route `/ws/atlas/export`. Examples below omit `/v1`.

## Read the final report

In `GET /workstreams/{id}`, select the entry in `reports` with `final: true`.
Check `previous` before treating it as current. `result` is its private RESULT
note, including Markdown, evidence and file metadata. Read the note path for
history or download file 1 using its revision citation. Only the standalone
viewer at `/r/<workstream path>/report.html` serves that attachment inline;
add `?revision=<citation>` to pin a published revision. Older disk reports
have a viewer URL but no note. Use the returned URL for those.

## Find and start work

```sh
api=http://127.0.0.1:7070/v1
curl -fsS "$api/needs"
curl -fsS "$api/ready?scope=fab"
curl -fsS "$api/brief?scope=fab&fold=decisions"
```

- `GET /scopes` lists the tree with counts. `GET /notes?scope=fab` lists
  the subtree with blocking relationships and leverage. `GET /notes/{id}`
  reads one note. `GET /brief` returns plain text. Omit `fold=decisions`
  for the full scoped brief. The decisions lead with the workstream's active
  notifications, for the agents it starts; `fold=notifications` returns only
  those.
- `POST /workstreams` creates work (201, `workstream`), e.g. the following
  body. `base` defaults to `main`. Pick an available path or the TASK to
  adopt. Optional `stages` lists those to run, by default
  `["build","gate","deliver"]` ([valid choices](workstreams.md#choose-the-stages));
  `["gate"]` needs `prs`. Optional `models` overrides the
  [defaults](configuration.md#select-models-and-repository-tools) for any of
  `build`, `gate` and `report`, e.g. `{"gate":{"model":"gpt-5","effort":"high"}}`.
  Each replaces the whole default; `{}` is the engine's.
  Use `GET /models` for routes and supported `efforts`. Send `provider`,
  not the display `group`; empty means infer from the model. Omit `model`
  for the engine default. Omit `effort` to inherit the engine’s setting or
  use `none` to clear it, even with the default model. This doesn’t guarantee
  reasoning is off: for Gemini, Dagger leaves thinking to the provider.
  Optional `engine` is `"default"` or `"cloud"`, a
  [Dagger Cloud engine](configuration.md#offer-dagger-cloud-engines) of the
  pinned version. Without a pin, `"cloud"` is refused.

```json
{"title":"Export CSV","repo":"sample/atlas","path":"atlas/export","brief":"Add CSV export to the CLI."}
```

## Monitor and intervene

- `GET /workstreams` lists work. `GET /workstreams/{ws}` includes `state`.
  Append `/provenance` for trace links or `/events?since=0&kind=steer`
  for up to 50 events. Omit `kind` for all; while `more` is true, pass the
  last sequence as the exclusive `since`. `GET /events?ws=atlas%2Fexport`
  streams new events (SSE); resume with `Last-Event-ID` or `since`.
- An entry of `state.prs` with a `draftKey` and a null `number` is a draft Fab
  keeps. `state.ownerFork` is the fork it comes from on GitHub, empty if the
  owner can push to the repository. On a forge without draft PRs, `shown` is
  the commit an opened one shows, which can be behind `head`. `draftDiff` lists
  the files changed; `GET /workstreams/{ws}/diff` adds the `patch`, empty above
  512 KiB, and is a 404 without a draft. `ownerNote` is the owner's, above
  `body` in the PR, and `ownerEdited` says that he changed the title or `body`
  in the form.
- `GET /workstreams/{ws}/diffstat` reads how many files and lines the builder
  at work has changed so far, pushed or not. `diffstat` is null when none is.
  It is for display only, and can be about 20 seconds old.
- `POST /workstreams/{ws}/model` with `{"expected":…,"choice":…}`: the current
  and desired `models`, each with all of `build`, `gate` and `report` (omitted
  fields within one mean the engine's default). Save changes the retained builder
  and future spawns without starting work. A step in progress, a busy agent of a
  changed stage or a stale selection returns 409, and changes nothing. If `modelUncertain` is true after an
  interrupted save, save again to confirm the settings before continuing.
- `GET /settings` includes the default `models` for new workstreams.
  `POST /settings/models` replaces them; send all three. `cloudEngine` has the
  pinned `version`, or the `error` why Dagger Cloud can't be chosen.
  `tangled` says whose account is `connected`, by its `handle`.
- `GET /settings/github` asks GitHub who the host's `gh` is signed in as:
  `login`, empty if nobody, with an `error` if it can't tell.
- `POST /settings/tangled` with `{"handle":"…","password":"…"}` logs in, then
  saves the [account](configuration.md#connect-tangled). Both are always
  required. A 400 means the handle is unknown or the password refused, and a
  502 that a server can't be reached; the saved account stays. `DELETE` the
  same path to remove it. Only the owner's UI can do either, and no response
  has the password.
- `GET /workstreams/{ws}` gives a workstream on Dagger Cloud its `enginePin`,
  and each of its `sessions` the `engine` it got (`pin`, `version`, `name`).
- `POST /workstreams/{ws}/stages` with e.g. `{"stages":["build"]}` changes
  the remaining stages any time before Done. Send the complete selection. A 202
  acknowledges the event: it applies after the current step, to wherever the
  workstream is by then, and can finish it. Stages it has passed stay fixed.
- `GET /workstreams/{ws}/abandon` previews delivery PRs and questions.
  Confirm with `POST` to the same URL and `{"token":"…","closeDraftPRs":true}`.
  Set `closeDraftPRs` to `false` to leave the listed drafts open. Ready PRs
  still block abandonment. On conflict, check the error for partial closes
  and review a fresh preview. Abandonment is terminal.
  For an Abandon or gate Stop answer, include `question` (the local key)
  and `answer` with any annotation on this confirmation, not `/answer`.
- `POST /workstreams/{ws}/steer` with `{"text":"Also test empty rows"}`
  changes the brief. A 202 acknowledges the event, not agent consumption.
- `POST /notifications` with
  `{"workstreams":["atlas/export"],"text":"Ignore the Cloud check failures"}`
  gives their agents [context](workstreams.md#change-direction), starting
  nothing. The 201 lists the new `notifications` and the finished workstreams
  it `skipped`, with a `reason`. An unknown workstream is a 404 and all
  finished a 409, recording nothing. Add `"replaces":<id>` to supersede an
  active one of a single workstream, or `POST /notifications/{id}/withdraw`.
  `GET /workstreams/{ws}` returns `notifications` newest first; `deliveries`
  are the agents that have it in their context. One that ended with the work
  is `finished`. `notifyRefused` lists agents whose Dagger can't add to a
  turn underway.
- `POST /notes/{id}/answer` or `POST /questions/{id}/answer` with
  `{"answer":"…"}` answers a QUESTION note or factory question respectively.
  For notes, include `expected` with the question's `rev` and `createdAt`
  to reject a stale answer (409). The DECISION resolves dependencies without
  reopening completed work. `steered` lists queued steers, not delivery:
  if work finishes first the steer is skipped. Use `/workstreams/{ws}/steer`
  separately to reopen it. Only a chief deciding under Keep going can opt
  into reopening on the answer itself (`reopen: true`).
  Use `GET /questions?open=1` for factory IDs. `GET /prompts` lists engine
  prompts; use the private UI for secrets.
- A factory question of kind `opening` has the draft it would open in
  `opening`: `note`, `title`, `body`, `automatic` and their `revision`. Only the
  owner's UI can answer it, with `POST /questions/{id}/open`: `{"instance":…,
  "revision":"…","note":"…","title":"…","body":"…","automatic":false}`. A 409
  means one of them has changed or the question was answered, and nothing was
  opened. Anyone else gets a 403, as does `/answer`. `automatic` is whether
  later ones on that repository open without asking, and a submit saves it,
  on or off. `GET /settings` lists where it is on in
  `automaticOpening`, and `DELETE /settings/automatic-opening` with
  `{"repo":"…"}` asks again. That too is only for the owner's UI.
- `GET /agents/{handle}` reads one agent. POST to its `/pause`, `/resume`
  or `/stop` route, or `/send` with `{"text":"…","resume":true}`. Without
  `resume`, a paused agent stays paused. `delivery` can be `QUEUED`,
  `STARTED`, `STEERED` or unavailable. A 200 with `resumeError` means the
  message succeeded: check `resumed` and resume separately, don't resend.

## Private note files

`GET /notes/{id}` (optional `?rev=3`) includes a `citation` and, when
present, ordered `files` metadata. `GET /note-files/note:42@3/1` downloads
file 1 of that exact revision. Use the returned revision citation, not a
filename or digest. Attachments are private, unrelated to PR uploads.

The notes module uses one exception to the JSON write rule:
`POST /note-uploads/{nonce}` with `Content-Type: application/octet-stream`.
Send a compact JSON line (including LF, ≤1 MiB) with `note` (normal fields),
`files` (name, size, optional caption) and `previews` (PNG/JPEG type, size,
caption), then their raw bytes in order, files first. Each list is optional
(omit to preserve, `[]` clears), up to 16 items. Files are ≤64 MiB each,
≤128 MiB combined; names are basenames ≤255 bytes. Previews have the same
limits as conversation images. Captions are ≤512 bytes. Retry the identical
body with the same nonce after a lost receipt; use a fresh nonce for a new
revision.

## Trace a finding

`GET /findings?scope=atlas&q=empty` searches structured findings. Add
`all=1` for resolved, answered and dismissed history. Use `ref` for one
identity, e.g. `GET /findings?ref=atlas%2Fexport%401%3A2` for
`atlas/export@1:2` (first round and number). Text-only reports aren't indexed.

1. Read `state.gates[]` for verdicts and `state.incomplete[]` for attempts
   without one. Join each `review.findings[].number` with `state.answers[]`
   by `(round, finding)`. Historical rounds may have only text and answers.
2. Follow `identities` across rounds. Restatements inherit `firstRound:firstNumber`;
   merges keep all identities. A regression gets a new identity; `regressions`
   names earlier FIXED **occurrences** (`round:number`). `review.verification[]`
   relates the last verdict's numbers to their answers at review time and
   `RESTATED` (`restatedAs`), `RESOLVED_OR_ANSWERED` (not restated in a
   complete review) or `UNCONFIRMED`.
3. `GET /workstreams/{ws}/reviews` includes interrupted journals. Join on
   `review.run`, **not** head or round. During Gate, use `state.gateWork.run`
   and join `state.gateWork.agents[].handle` with the workstream's `agents`
   for current waits, state and controls. `sources` and `rejected[].source`
   index journal entries from 1. `verifiedSources` maps one-based ruling
   inputs to those positions. `rulings` includes grouping, lead (zero for
   dismissal), classification and reasons. A `complete` entry's
   `expectedFindings` counts that finder's distinct new submissions before
   citation checks, or all numbered inputs covered by the editor (including
   dismissals and merges). Older journals lack this field.
4. On a retry of the same head, `carryFrom` names the preceding journal (its
   `base` may be older: the target can advance in between). Its discoveries form
   a prefix of the retry journal: `origin.run`, `origin.round` and
   `origin.position` point to the **original** submission, even across several
   interruptions. `actor` and `at` are the original finder and timestamp.
   Follow the new review's source positions for the current citation checks
   and rulings, not the old editor numbers.

## Continue a conversation

- `POST /conversations` with `{"text":"What needs me?"}` (same optional
  `model`, `provider` and `effort` as workstreams)
  or `POST /conversations/{id}/messages` with `{"text":"…"}` returns 202 on
  acceptance. **Every send is new.** After a lost response, read history.
  A turn opener may include `uploads` with `type` (PNG/JPEG MIME) and
  `data` (base64), up to 16 images, 5 MiB and 24 megapixels each. Fetch
  private images with `GET /images/{id}`.
- `GET /conversations` lists summaries newest activity first. Poll
  `GET /conversations/{id}` for `conversation`, `messages`, `proposals`,
  `related` and optional `error`. While running, waiting or paused, messages
  go to the active turn. Only `confirmed` follow-ups count as dialogue.
  Include `pausedTurn` (`omitted.turns` plus the messages with a
  `turnState`) to target a specific pause; refresh on 409. POST `{}` to
  `/conversations/{id}/pause` or `/resume`. Failed or interrupted doesn't
  mean nothing happened. A failed turn's `error` is the raw launch or engine
  error when available; treat it as private.
- Every response with a detail starts at the last context compaction (a
  `SUMMARY` message, without its text), below the input of the turn it
  happened in. `omitted` counts what came before in the whole conversation:
  `turns`, `messages` (rows), `followups` (rows with a `sendState`),
  `committed` (rows that count toward a live `base`), `related` links and
  `gap` (rows between that input and the compaction). Add `omit=N` to leave
  out at most N `committed` messages: `committed - 1` of the previous
  response goes back one compaction, `omit=0` returns everything. `turn=N`,
  or `message=N` and `followup=N` from a search hit, go back far enough to
  include that place. These work on POST requests too.
- `proposals` always includes `pending` ones. `earlier` marks those drafted
  before the messages returned; settled ones are left out unless requested
  with `slots=0,4`. A `slot` is a proposal's position in the whole
  conversation. `edits` counts its versions after the first and `editedAt`
  says when the latest was made. `seen` is the version the owner last had
  open, with its `seenContent` if that isn't the current one. A tool call that
  wrote a draft names its version in `activity.proposal`, with `revised` if
  the draft was there before. `related` covers the turns returned. Fetch
  every turn's from `GET /conversations/{id}/related`.
- `POST /conversations/{id}/model` with e.g. `{"model":"gpt-5.4","effort":"high"}`
  changes what the next turn runs with and returns the saved choice. Send
  the complete choice: omitting `effort` resets it to the engine's setting.
  A conversation keeps the model and provider its first turn resolved to,
  even if the engine's default changes, so omitting `model` returns 400
  once it has one. Changing anything during a turn returns 409. After a
  failed turn, Retry then starts a new turn instead of resuming.
- `POST /conversations/{id}/retry` with `{"failedAt":"…"}` (the exact
  `conversation.updatedAt` from a failed detail) returns 202, or 409 if
  stale. Retry resumes the same agent at the failed step, keeping completed
  tool results. Failed sessions are held for up to 30 minutes. If the session
  is gone or launch failed, Retry starts a new turn with the saved history
  and images. It reuses the opener only if there is no recorded progress or
  confirmed follow-up. Otherwise it asks to continue under the latest
  instructions without repeating completed actions. Unconfirmed follow-ups
  aren't resent. After a lost response, refresh rather than resending.
- `GET /conversations/{id}/live` is optional SSE (204 if unavailable).
  Replace the preview with each `{base,blocks,tools}` only at exactly `base`
  committed messages: `omitted.committed` plus those returned without a
  `sendState` or with a `confirmed` one. On changed base or `null`, refresh
  detail. Discard previews on disconnect.
- `GET /conversations/{id}/prompts` returns the live prompts the latest
  `turn` waits on, for the owner's UI only. `restoring` means some can't be
  answered until the session supplies them again. Answer each at
  `POST /prompts/{ws}/{id}` with its own `ws` and `id`.
- `POST /conversations/{id}/keep-going` with `{"on":true}` or `{"on":false}`
  is the owner's switch. Add `"keepGoing":true` to the `POST /conversations`
  that starts one to have it on from the first turn; `/messages` refuses the
  field with 400. Chief and builder clients get 403 either way. A detail's
  `grants` list each period it was on, with the `actions` the chief decided.
- `GET /conversations/{id}/watches` lists its watches, as a detail does, each
  with the turns it caused in `returns`. Cancel one by POSTing `{}` to
  `/watches/{watch}/cancel` under that path; 409 means it had already ended or
  its last event was delivered. The active chief registers one with
  `{turn,workstream,reason}`: 201 with the `watch` and what it has stopped at
  `now`, if it has, or 200 with the `outcome` and no watch if the workstream
  has already ended. Again for the same workstream changes the reason. It
  cancels one with `POST /conversations/{id}/unwatch` and `{workstream}`. An
  event starts a turn only when the latest is `idle`. After a `failed` or
  `interrupted` one it waits for a retry or a message to finish well.
- A message with an `event` is from Fab, not the owner. Each item says the
  `phase` its workstream stopped in, why (`label`) and when (`at`). In
  summaries, `automatic` means Fab started the latest turn, `cause` why, and
  `watching` counts active watches. A detail's `workstreams` are those its
  watches, events and `grants` name, in their current phase.
- `GET /conversations/search?q=…` searches literal text, case-insensitive.
  Add `activity=true` for tools and reasoning, or use `path` instead of
  `q` for related turns. Page with `offset`. Chief clients must use
  `recall=true` (owner input, chief prose, and accepted or sent proposal links only).
  Fetch context with `GET /conversations/excerpt?id=…&turn=…&offset=…`;
  follow `next` until zero. Opening messages can include private images.

## Review proposed notes

`GET /conversations/{id}/proposals` returns drafts and outcomes. Only
`pending` entries await review. The active conversation chief can POST
to `/withdraw` under that path with headers `X-Fab-Client: chief` and
`X-Fab-Persistent: 1` and body `{turn,version,note:{id},reason}` (reason:
1–240 characters after trimming). If pending drafts require this TASK as
their parent, the chief cannot withdraw it or change its kind. Both requests
list the dependent drafts to resolve first.
The `withdrawn` entry retains the draft and a separate `withdrawal` reason,
even if the base note has changed.

For owner review, POST under that path to `/edit` with `{version,note}`
(same ID, full new note) or `/accept` or `/dismiss` with the current
version and note ID:

```json
{"version":"…","note":{"id":"atlas/export"}}
```

Only acceptance applies the stored proposal. Accept prerequisite TASKs
first. Check `suggested` matches for findings; only if none fits, send that
exact list as `rejected`. For moves and deletions include the stored
`operation` on acceptance; deletion also requires the preview `token`
below. On 409, read and review again, never substitute a newer version
blindly. If the base note changed, dismiss and propose again.

`GET /conversations/{id}/proposals/{slot}/versions` returns every version of a
note or steer proposal, oldest first: `version`, `author` (`chief` or `owner`),
`at`, and its `note` or `steer`, with `to` and `reason` for moves and deletions.
A draft from before versions were kept starts with what was stored then: the
text it was last compared with, if any, with an empty `author`, and its
current text. Neither has an `at`. The owner's UI records what he has open by
POSTing `{slot,version}` to `/proposals/seen`. It only moves forward, and
doesn't count as activity.

## Review proposed steers

Proposed steers appear among a conversation's `proposals` with a `steer`
object (`workstream`, `text`, `images`, and `event` once sent). They change
nothing in the workstream until sent. POST to `/conversations/{id}/steers/`
plus `edit` (with the full new `text`), `send` or `dismiss`:

```json
{"version":"…","workstream":"atlas/export"}
```

`send` records the draft exactly as stored and returns its `event`, as
`/steer` does. That isn't delivery to a builder. Repeating it for the same
version returns the original receipt, so check a lost response by resending
that version. If the workstream is done, `send` returns 409 unless you add
`"reopen":true`. On other 409s, read and review again.

## Move or delete records

Check [what survives](workstreams.md#reorganize-or-retire-work) first.
`POST /scopes/{path}/move` takes `{"to":"product/export"}` (full path).

For `DELETE /notes/{id}`, `DELETE /workstreams/{ws}` or
`DELETE /scopes/{path}`, first send DELETE with `?preview=1`. Review the
removal set, affected dependencies and remote branches and PRs. Confirm
without the query using `{"token":"…","closeDraftPRs":false,"deleteBranches":false}`.
Missing token returns 428; a changed set returns 409 and a fresh preview.
There is no undo.
