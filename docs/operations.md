# Restart, upgrade and troubleshoot Fab

## Restart without interrupting work

Keep `$FAB_HOME` (default `~/.local/share/fab`) private. It holds `fab.db`
(work, notes, private files, conversations and images), configuration,
reports, PR attachments and `sessions/` (including live tokens). Preserve
the whole home, not just the binary. Use a separate home for the demo.

For a live database use SQLite's `.backup`, not a copy of the main file
without its WAL. Private note files are included; there is no side directory
or engine cache to back up. Allow temporary space for uploads and WAL growth.
Replacing or clearing a file retains history. Deleting the last note whose
history references the bytes frees their pages for reuse, not secure erasure.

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
70s fab serve --grace 1m`. An interrupted step can leave unrecorded agents;
Fab ends that workstream session and replays the pending event in a new
one. A recorded failure still needs attention. A server restart is **not**
an engine restart: losing a session can lose unpushed work.

## Pick up new tools

A held session keeps its factory, settings and session command. Let running
agents finish. To refresh one quiet workstream early, use **Upgrade session**.
Fab checks agents, prompts, workspace and pushed heads before release. If
it refuses, resolve outstanding work or check host `gh` access and try
again; the upgrade isn't queued. If reopening fails, Git and the ledger
remain and the next step can open a session. Upgrading doesn't answer a
pending factory question or retry a failed gate.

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

Some callbacks, including review submissions and builder note writes, can
retry a brief outage for up to ten minutes. This doesn't cover model calls,
GitHub or chief actions like starts and steers. After a lost response or
interrupted turn, check the ledger, transcript and external results before
asking again. A saved transcript may lack the last action.

If a message was accepted but resuming failed, resume the paused agent
without resending. If a waited-on builder was stopped, Retry starts a new
builder from Git, not the old agent's runtime. For a review without a
verdict, see [gate outcomes](review.md#decide-on-delivery).
