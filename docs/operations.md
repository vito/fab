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

Keep the same listen address and port for callbacks. With updated holders,
Gate and delivery steps run in the holder: restarting serve disconnects
only the waiter. The next server joins the same step, including a paused
review or an outstanding handoff. Check **Agents** for `r<N>/finder-…`
and `r<N>/editor`; expand a row for the handle. Reviewers report through
the journal while they work. A partial journal isn't a verdict.

Older holders keep the old behavior until released and reopened.
During shutdown, other in-flight steps have 8 seconds to finish. For more time
raise the wrapper timeout too, e.g. `dagger api with-session --cleanup-timeout
70s fab serve --grace 1m`. An interrupted step can leave unrecorded agents;
Fab ends that workstream session and replays the pending event in a new
one. A recorded failure still needs attention. A server restart is **not**
an engine restart: losing a session can lose unpushed work.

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

## Resume a partially merged stack

A merged lower PR stays in history even if GitHub deleted its branch.
Keep the original upper branches and PRs. Review starts at the workstream
base again, with the remaining branches in order. A builder can reuse the
previous plan (including its screenshots) or revise just the surviving PRs
without renumbering. For verification alone, don't resubmit the plan. If
revising text from a fresh checkout, retain published screenshot URLs rather
than referencing missing temporary files. Never push the merged branch to
satisfy an old failure. Once the entire stack merges, a new steer can start
a fresh plan at layer 1 with new branch names. Steer and failed-build
Retry check tracked PRs before choosing branches, so there's no need to
wait for a merge poll or restore a deleted tip. If the builder asks a
blocking question before starting the new plan, answer it to resume.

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
   recovery: use the existing upper push and plan, preserve screenshots,
   verify and report without a replacement PR. **This sends a steer.** Wait
   for it to run; leaving Failed clears the old Retry. Don't click both.
   Without a note to answer, or if Build is still failed after checking the
   event and resolving the cause, use the current failed-build **Retry**.
   If a merge invalidated a replacement plan during Build, Retry uses the
   last settled plan and its screenshots. Verify the original surviving
   branches contain the intended work before continuing.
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
| `fab probe` can't find the agent | Check `PATH`, `DAGGER_ENGINE` and [cross-session support](configuration.md#choose-a-dagger-engine). Both sessions must reach the same engine. |
| No approval prompt | Check `fab probe --prompts`, Sessions and [automatic approvals](configuration.md#decide-what-needs-approval). Older CLIs can open sessions without a queue; reopening is required to enable it. |
| Factory won't load | Check the working directory and its `dagger.toml`. Run `fab probe --factory`; inspect `baseHead` and `builderGithub` even if the command succeeded. The probe uses `vito/fab`, not your target repo. |
| Checkout, push or delivery fails | Check the corresponding [GitHub access](configuration.md#connect-github) for the target. `GET /v1/workstreams/{ws}/preflight` checks the actual repo (encode slashes as `%2F`). Retry rechecks visibility after a repo goes private. Refresh held settings if needed. |
| A model fails after successful probes | The probes don't test inference. Verify the provider and model credentials in the service environment. |
| A draft merged but work is still in delivery | Check all layers and the host's `gh` login. The default delivery poll interval is two minutes. |

## Avoid repeating a write

Ordinary replay-safe callbacks, including builder note writes and non-held
review submissions, retry outages for up to ten minutes. Held Gate decision
reads and journal writes retry transport outages until success, a nonretryable
failure or cancellation. Restore the same listener to let them finish.
This doesn't cover model calls,
GitHub or chief actions like starts and steers. After a lost response or
interrupted turn, check the ledger, transcript and external results before
asking again. A saved transcript may lack the last action.

If the holder itself loses the engine reply, the event and later work stay
paused, even across restarts. Check for completed effects before choosing
**Retry original step**: this explicitly authorizes repeating the operation.
An unanswered retry keeps the queue paused. A disconnected server alone
does not require a retry.

If a message was accepted but resuming failed, resume the paused agent
without resending. If a waited-on builder was stopped, Retry starts a new
builder from Git, not the old agent's runtime. For a review without a
verdict, see [gate outcomes](review.md#decide-on-delivery).
