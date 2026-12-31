# Restart, upgrade and troubleshoot Fab

## Restart without interrupting work

Keep `$FAB_HOME` (default `~/.local/share/fab`) private. It holds `fab.db`
(work, notes, conversations and images), `blobs/` (private note files),
configuration, reports, PR attachments and `sessions/` (including live
tokens). Preserve the whole home, not just the binary. Use a separate
home for the demo.

1. Leave the Dagger engine and detached `fab hold` processes running.
   Stop `fab serve` with Ctrl+C or SIGTERM. Don't use `--stop-holders`
   unless you mean to end workstream sessions and their agents.
2. For an upgrade, rebuild [assets and binary](../README.md#build-from-a-checkout)
   in the updated checkout. Restart the server before upgrading sessions.
3. Run `dagger api with-session fab serve --workspace .` from the checkout
   with the same home, user and engine. It waits for the previous server's
   home lock, reattaches to holders and continues from the ledger.

During shutdown, in-flight steps have 8 seconds to finish. For more time
raise the wrapper timeout too, e.g. `dagger api with-session --cleanup-timeout
70s fab serve --grace 1m`. For holders started with this version, Gate
records reviewers as they start. With the same listener and surviving
session, serve resumes the waits, not the reviewers. Pause and Stop are
not undone. Gate and delivery dispatches rejoin the holder's last request;
if the session is lost mid-dispatch or the holder reports an uncertain
outcome, the event becomes a failure question naming its sequence and
holder fingerprint. Inspect the agent transcripts, journal and GitHub
before answering. **Retry authorizes a new attempt**, which may repeat a
send or write. Only use it after ruling out or reconciling the first effect.
Otherwise steer with the confirmed result or use Abandon after checking
remote state. Only the explicit Retry option authorizes replay; free text is not accepted.
While serve runs, a disconnected dispatch port is retried against the same
holder. Startup keeps a live holder whose session is slow to answer, and
stops one whose session is closed or refuses connections. Other interrupted
steps (and older holders) can leave unrecorded agents; Fab ends that workstream
session and replays the pending event in a new one. A server restart is **not**
an engine restart: losing a session can lose unpushed work.

If the engine crashes, its sessions close but their holders live on
(`engine closed session "…"`). Fab replaces such a holder when a step next
uses it. A review that lost every reviewer fails with **Retry**, which reviews
the same head with new ones; one that lost some keeps what the others found.
Reviewers aren't restarted for you, as one of them may have caused the crash.
A lost builder is replaced on a later tick, or by your next steer or answer.
Two things are left to you:

- Restart `fab serve`. Its own session closed too, and isn't replaced:
  archive sync, for one, fails until then.
- Look for a refused steer in Activity. One that was already being delivered
  when the engine crashed isn't repeated. Send it again if it's still needed.

## Dagger Cloud engines

A workstream [started on Dagger Cloud](workstreams.md#choose-the-engine) keeps
its engine until Fab releases the session: when the work is done, abandoned or
deleted, or waits only for your merge. Later work, such as a steer, opens
another of the same version. Reading it or polling for a merge doesn't.

The engine lives as long as its connection from this machine. A dropped
network, a sleeping laptop or the end of its `fab hold` process ends its
agents, and any unpushed work. Fab then opens another and replaces the
builder, as [on the local one](#restart-without-interrupting-work).

If an engine doesn't open, the workstream shows why and Fab keeps trying. Fix
a version or login problem in `fab.toml` or with `dagger login`. The
workstream keeps its version, so to use another, start a new one.

## Back up and restore private note files

Keep `fab.db` and `blobs/` together. The ledger holds revision references
and upload receipts, not the file contents. Stop serve as above and pause
other writers (including `index`). Take the serve lock for the entire copy
so a restart or prune cannot race it. For example, with a fresh absolute
backup path outside the home, using `flock` and `sqlite3`:

```sh
(
  set -eu
  umask 077
  cd "$FAB_HOME"
  flock -n 9 || exit 1
  mkdir "$BACKUP"
  sqlite3 fab.db ".backup '$BACKUP/fab.db'"
  cp -a blobs "$BACKUP/"
) 9>>"$FAB_HOME/serve.lock"
```

Use only a completed backup. `.backup` includes WAL changes; a plain copy
requires a closed, checkpointed database with no pending WAL. With services
stopped, restore both into an empty private home (preserve permissions,
`blobs/` mode 0700), never mixing generations or reusing old WAL files.
Restore the rest of the home as appropriate. Restart and verify a pinned
download against its `files[].sha256`. No engine state is needed.

Allow room for temporary uploads and immutable blobs. Clearing or replacing
files keeps older revisions. After deleting notes, or after interrupted
writes, pass `--prune-note-files` once to `fab serve` on a verified home
to reclaim orphan blobs and abandoned upload temps. It checks all history
before serving; this isn't secure erasure and doesn't affect backups.

## Pick up new tools

A held session keeps its factory, settings and session command. Let running
agents finish. To refresh one quiet workstream early, use **Upgrade session**.
Fab checks agents, prompts, workspace and pushed heads before release. If
it refuses, resolve outstanding work or check host `gh` access and try
again; the upgrade isn't queued. If reopening fails, Git and the ledger
remain and the next step can open a session. Upgrading doesn't answer a
pending factory question or retry a failed gate.

### Upgrade review completion

Let active reviews finish before upgrading the runner. Older held sessions
can't supply the finding count now required to finish a review, and older
runners reject the new completion operation. After restarting the server,
use **Upgrade session** on quiet workstreams still using the old recorder.
If a version mismatch left a review incomplete or failed, rerun the gate
or retry the failed step **after** refreshing the session.

### Upgrade Dagger

Fab itself needs v1.0.1 or later. If yours already is, restarting serve is
enough, and held sessions can stay open. Replacing the engine ends every held
session, so finish on the old one first:

1. Start nothing new. Let builders submit and reviews finish, and answer any
   pending prompt. **If a builder can't finish, stop here**: ending its
   session loses its unpushed work. Fab saved each agent's transcript and
   usage when it last settled.
2. Stop serve. End the remaining `fab hold` processes: verify each as
   [below](#finish-a-parked-investigation-or-design) and send it SIGTERM.
3. [Install Dagger](configuration.md#install-dagger) and start serve. The next
   event opens a session on the new engine.

An agent that already failed because its conversation outgrew the model isn't
repaired. Once its work is pushed and its session has ended, use **Retry** to
start a new builder.

### Upgrade to other forges

The version that added Tangled saves a few more fields, which GitHub work
leaves empty. When you restart serve on it:

- Sessions opened by a version that already had per-workstream stages and
  models can stay open, with their builders at work. They finish on the old
  factory. New sessions get the new one.
- End older sessions first, as [below](#upgrade-to-per-workstream-stages-and-models).
- Work on Tangled needs a new session. If a held one is too old for what its
  workstream has saved, the workstream shows an error and its events wait.

### Upgrade to per-workstream stages and models

This converts saved records once, when the new server first opens `fab.db`.
Each workstream's single model becomes its choice for Build, Gate and Report.
A session held from before runs the old factory, which would drop the new
fields. The new runner never steps one: the workstream shows an error, its
events wait and nothing is lost. End those sessions before upgrading, so
none is left with unpushed work:

1. On the old version, start nothing new. Let builders submit and reviews
   finish. Home should show no working agent in Build or Gate. Answer any
   pending prompt. **If a builder can't finish, stop here**: ending its
   session loses its unpushed work.
2. Stop serve. End the remaining `fab hold` processes, which now only wait on
   questions or merges: verify each as [below](#finish-a-parked-investigation-or-design)
   and send it SIGTERM. The ledger keeps their questions.
3. [Back up](#back-up-and-restore-private-note-files) `fab.db`: an older
   version can't read converted records.
4. Update the checkout, rebuild and start serve. Parked questions are as they
   were; the next event opens a session with the new factory.

If an old holder was missed, its workstream reports that the session's
factory predates the saved state. Save its work, then end that holder.

### Upgrade to draft-first delivery

Deploy runner and factory together. First drain active agents and steps on
the old version and preserve outstanding local work. Release old holders
before resuming (see the single-holder procedure below). The runner refuses
to dispatch steps to a factory without the draft-first machine capability.
Older queued writes stay in history, not instructions for the new tools.
Check actual PRs, branches and any unsubmitted work. Old drafts may lack
proof of creation or assignment. Verify the author, number, head repository
and branch on GitHub. For **each** verified surviving draft, explicitly
assign it with `POST /v1/workstreams/{encoded-workstream}/adopt`, e.g.
`{"pr":"#42"}`. Wait for the adoption to appear in workstream history.
This doesn't grant branch cleanup rights or waive confirmation for closes
or edits to another author's PR. Don't use bulk adoption for this recovery.
Then **Steer** to request a fresh handoff, including for a parked old
delivery decision.
Never treat an earlier gate verdict as approval for new heads or targets.

If a draft creation is **unresolved**, Retry looks up the original receipt;
it doesn't create another PR. Check GitHub for the exact repository, author,
branch and commit. If someone replaced the original body, restore the
receipt marker shown in the failure only on that verified original PR.
Don't copy it onto another PR. An empty listing isn't proof of failure.

On a forge without drafts, a PR Fab opened names its draft in an invisible
comment in the description. If the response to opening it is lost, Fab looks
for that comment instead of opening another. If the forge can't be read either,
or doesn't list the PR yet, the workstream stops; **Retry** looks again.

Git confirms pushes. Review uses the open PR's repository and branch
names, but resolves the commits from the branch refs themselves. A cached
PR head or base SHA needs no intervention, and neither does the target
branch moving. If a head moved or the PR was retargeted after review, see
[what Fab does about it](review.md#decide-on-delivery).
Don't repeat a push just because its receipt wasn't acknowledged.

Deliver reads the chain once, then makes one change per step and checks only
the PR it is changing and the heads below it. If the response to a footer or
ready write is lost, it reads the PR to see whether the write happened. Only
if that fails too does it stop; **Retry** looks again and doesn't repeat a
change that is already there.

If a session from before this policy failed with "PR identity, head or base
moved since Gate handoff", restart serve on the updated checkout, use
**Upgrade session** when the workstream is quiet, then **Retry**. If only the
target branch had moved, the recorded PASS is published without a builder or
another review.

Deploy the updated runner before reopening held sessions: it stores the
Git result separately from PR readbacks. Existing receipts remain valid.

For any unresolved write, first allow time for GitHub to catch up. **Retry**
reads the outcome again, including the branch ref for a push. If inspection
establishes the change did not happen, choose **I verified no change** on
the failed-build question for that receipt. This releases only that receipt,
without a repeat write; the builder can then correct the problem.
Opening a PR on a forge without drafts is the exception: Fab looks for it once
more, takes it if it is there by then, and otherwise opens it. If you steered
the work back to Build meanwhile, the builder continues first, and Fab does
this after the next PASS.
If still unsure, don't confirm. Keep the workstream parked for inspection.

A **partial** write is different: for example, GitHub may have changed
the title but skipped the body after an upload failed. Retry lets the
builder inspect the live PR, keep successful fields and hosted images,
and correct only what is missing. No absence confirmation is needed.

### Finish a parked investigation or design

A held builder won’t gain `finishWithResults` on a server restart. **Upgrade
session** deliberately refuses parked builds and unpushed work. Before
turnover, use Message if needed to have the old builder save session-only
outputs as RESULT notes with attachments. Check the notes, workspace and
history. If anything is running, queued or only in the checkout, leave the
holder alone until the work is safe.

If the old holder is still present and safe to retire, stop serve as above.
Verify the name, PID and start time in its private session JSON against the
running `fab hold` process (`sessions/atlas~export.json` for `atlas/export`).
Send SIGTERM only to that verified holder and wait for it to exit. Don’t
use `--stop-holders` or restart the engine. Restart serve on the updated
checkout. The next builder will have the new tools, not the old workspace.

Answer remaining blocking questions, including your choice and where to
stop. Otherwise **Steer** the builder (or **Retry** a failed
build with guidance), for example: “The walkthrough is enough. Save the
chosen design, cite the result and my decision, and use finishWithResults.
No PR.” A message alone doesn’t reopen a build.

Only a fresh submission can finish this way. Saving a note or upgrading
won’t close a task, reinterpret a failure or restart abandoned work. An
existing PR plan or review repair still follows the PR path.

## Renew Tangled's password

A held session remembers the password it read from 1Password, even after you
change it there. Nor does it see settings you make or correct after it opened.
Either takes a new session, and ending a session loses whatever its builder
hasn't pushed.

1. Put the new app password where the setting reads it, or make the missing
   settings, and [check them](configuration.md#connect-tangled) with
   `factory login`.
2. If everything is pushed, for example when only opening the pull request
   was refused, use **Upgrade session**, then **Retry**. Upgrade refuses in
   Build, and if the builder has anything that isn't pushed. Then go on here.
3. Once the build has failed or waits for an answer, **Message** the builder:
   “Commit everything. Make a Git bundle of the commits the base branch
   doesn't have, up to HEAD, and attach it to a RESULT note that says which
   commit it ends at. Don't push.”
4. Download the bundle from the note. In an up-to-date clone of the target:

   ```sh
   git bundle verify unpushed.bundle
   git fetch unpushed.bundle HEAD
   git log origin/main..FETCH_HEAD  # with your base branch
   ```

   **Stop here unless it lists every commit**, ending at the one in the note.
5. End the session as [above](#finish-a-parked-investigation-or-design): stop
   serve, send the verified holder SIGTERM, and start serve again.
6. **Retry** the failed build, or answer its question, adding: “Fetch the
   commits from the bundle on that RESULT note and keep them as they are.
   Then push and submit.”

## Resume a partially merged stack

A merged lower PR stays in history even if GitHub deleted its branch.
Keep the original upper branches and PRs. Review starts at the workstream
base again. Change only the surviving PRs. When revising text from a fresh
checkout, retain published screenshot URLs instead of referencing missing
temporary files. Don't recreate a merged branch. After full merger, use new
branch names for new work. Retry and Steer refresh tracked PRs.

1. Deploy the runner and factory together. Check the lower PR is merged and
   the upper PR is open on the expected base and pushed commit.
2. Before answering anything, use **Upgrade session** if an old session is
   held. If the last poll says open or closed, Upgrade checks the numbered
   lower PR for merger even when a pre-merge SHA is recorded. It doesn't
   rewrite the ledger; the factory refreshes the PR on resumption. If the
   *entire* stack merged and the tip is gone, Upgrade needs the numbered
   tip PR to confirm the exact saved push and a clean builder at that SHA.
   Confirm the new session loaded. A failure or refusal is a stop
   signal: check pending messages, dirty files, local commits and remote
   heads. Don't force release. A released session already opens fresh.
3. If a delivery QUESTION note is pending, answer it with the intended
   recovery. Otherwise use **Retry** on the failed build. Verify the
   surviving branches contain the intended work before continuing.
4. Verify Gate sees the pushed tip and only the remaining range. Check the
   original PR numbers, images and review footer after delivery. Completion
   still waits for the owner to merge the remaining PRs.

## Diagnose a failure

Run the [probes](../README.md#run-live) from the Fab checkout as the service
user. Check Activity and the session trace for the first failed operation.
Holder logs are in `$FAB_HOME/sessions/`; `atlas/export` uses
`atlas~export.log`. Don't publish logs or the adjacent JSON token file.

| Symptom | What to check |
| --- | --- |
| UI asks for a build | Export `web/dist` on an amd64 engine, rebuild Go and restart the new binary. |
| `fab probe` can't find the agent | Check `dagger version` against the [required version](configuration.md#install-dagger). Both sessions must reach the same engine. |
| No approval prompt | Check `fab probe --prompts`, Sessions and [automatic approvals](configuration.md#decide-what-needs-approval). Older CLIs can open sessions without a queue; reopening is required to enable it. |
| Factory won't load | Check the working directory and its `dagger.toml`. Run `fab probe --factory`; inspect `baseHead` and `builderGithub` even if the command succeeded. The probe uses `vito/fab`, not your target repo. |
| Checkout, push or delivery fails | Check the corresponding [GitHub access](configuration.md#connect-github) for the target. `GET /v1/workstreams/{ws}/preflight` checks the actual repo (encode slashes as `%2F`). Retry rechecks visibility after a repo goes private. Refresh held settings if needed. |
| Tangled's app password can't be read | Unlock 1Password, then **Retry**. If the [setting](configuration.md#connect-tangled) itself was wrong, correct it and [change sessions](#renew-tangleds-password) as for a new password. |
| Tangled refuses the app password, or its settings are missing | [Renew it, or make them, and change sessions](#renew-tangleds-password). Don't end the session before its commits are safe. |
| A model fails after successful probes | The probes don't test inference. Verify the provider and model credentials in the service environment. |
| A draft merged but work is still in delivery | Check all layers and the host's `gh` login. The default delivery poll interval is two minutes. |

## Avoid repeating a write

Review journal submissions and Gate's initial decisions read retry transport
outages for the life of the held session. Other replay-safe callbacks, such
as builder note writes, retry for up to ten minutes. This doesn't cover model calls,
GitHub or chief actions like starts and steers. After a lost response or
interrupted turn, check the ledger, transcript and external results before
asking again. A saved transcript may lack the last action.

If a message was accepted but resuming failed, resume the paused agent
without resending. If a waited-on builder was stopped, Retry starts a new
builder from Git, not the old agent's runtime. For a review without a
verdict, see [gate outcomes](review.md#decide-on-delivery).
