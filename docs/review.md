# Review a delivery

## Decide on delivery

The gate reviews the pushed change against the brief and scoped decisions.
Look at the verdict for the current head, not just the number of findings.

- **PASS** means no in-scope merge blocker was found. Deliver checks the
  reviewed PR numbers, head repositories, branches, bases and SHAs before
  updating managed footers and marking eligible drafts ready. This does not
  wait for GitHub CI. If the base advances before publication, steer for
  re-review without another push. Once delivery has completed, a later
  base advance alone doesn't trigger review on a metadata-only handoff.
  A replaced or reverted head needs inspection, not a readiness override.
- **BLOCK** means at least one in-scope IMPORTANT defect: evidence is
  reproducible or near-certain and the impact warrants holding the merge.
  Fab sends the first two blocks back for repairs automatically. After
  that, review the remaining blockers, their impact and earlier answers in
  Needs you. **Keep fixing** requests another repair, with optional guidance.
  For eligible drafts, **Mark ready anyway** explicitly accepts the risk;
  **Leave as draft** ends repairs but still waits in Deliver for your merge.
  Neither changes BLOCK or its evidence. **Abandon** opens the cleanup preview.
- **INCOMPLETE** isn't a pass. You can rerun the gate. If no finder finished, the step
  fails instead. Resuming a paused reviewer continues the same attempt.
  Retrying the same assignment, stack and range brings forward all recorded
  findings, even from stopped reviewers. A model change doesn't clear them.
  The gate checks the evidence and rules on it again alongside fresh findings;
  it doesn't reuse reviewer completion or spend a repair on an interruption.
  A new assignment or changed snapshot leaves the older evidence in history.

If the assignment itself is complete, expand **Finish without review** in
Needs you at an incomplete PR review or the BLOCK repair cap. Confirming
marks the TASK and workstream Done, skipping Deliver. It leaves PRs exactly
as they are, without waiting for merges. It isn't approval: a BLOCK stands
and partial findings remain observations. The private report records the
handoff, saved results and review history. Steer to reopen normally.

This is a separate owner action, not a free-text answer or a way to stop
running agents. Even for a question saved with only **Rerun the gate**,
the updated server uses the installed factory in isolation. No manual
holder upgrade, rerun or new handoff is needed to finish.

## Operation-aware gate scoping

Gate reviews code, not PR metadata. After an explicit handoff with no new
code or outstanding Build blockers, Deliver verifies the live PRs without
launching reviewers. This is not a PASS and does not mark drafts ready,
even if you adopt a PR. An unresolved Build blocker still gets rechecked
without new commits. A private review-only finding is not a Build blocker.

Gate reviews the actual PRs as one chain, not one run per PR:

- **New PR or full stack:** reviews `base..top` across all active layers.
- **Incremental fix on an external PR:** reviews
  `pinnedHead..currentHead` with the full PR tree checked out in the reviewer
  workspace for context, so Fab gates the new fix without re-reviewing
  pre-existing lines. Rechecking the same fix after the base advances
  repeats that range, not the whole external PR.
- **Partial stack edit (e.g., layers 2–3 of 3):** reviews
  `unchangedBelowHead..top`, omitting untouched lower layers from the diff
  range and layer list unless needed to recheck a blocker or cover a draft
  before publication. With the same blocked snapshot, Gate rechecks the
  original range. An assigned blocker follows the remaining stack even if
  its original layer merges.
- **Rebase:** computes and supplies a `git range-diff`
  against the pre-rebase commits so reviewers focus on conflict resolutions,
  altered or dropped hunks, and semantic drift rather than re-reviewing
  unchanged commits.
- **Review-only run (`reviewOnly: true`):** reviews the full PR or stack diff
  (`pr.base..pr.head`) without spawning a builder, writes the private final
  report, and transitions directly to Done with zero GitHub writes (on PASS or
  BLOCK). Steer the workstream later to enter Build and implement fixes.

On follow-up rounds after a verdict, Fab rechecks prior findings and reviews
the delta since the last verdict when stack boundaries and branches match. A
changed merge base, changed intermediate stack heads or rewritten stack top
resets the delta baseline. On a delta review, a serious new discovery outside
the delta is an owner advisory, not an automatic repair request. Steer for
more work if needed.

## Know what gets published

Build publishes a draft when there's a coherent change, before checks
necessarily finish. Treat PR text and screenshots as public from that point.
Set restrictions before starting. GitHub is the record; there's no batch to
confirm later. An interrupted write is checked against GitHub, never a list
of edits to run on Retry. Already-ready PRs stay ready during re-review.

The footer includes trace links, then the latest verdict with every open
finding: an identifier like `R4-F1` (round 4, finding 1), its location at
the reviewed commit and its status. Earlier rounds are folded below. A
finding shows a plain-language claim, impact and observed vs expected
behavior only when its reviewer wrote that summary for publication and it
passes Fab's screen: no links, note citations or text repeated from the
brief, steers, builder reports or answers. Otherwise only its location
and status appear. Statuses never call a finding fixed: "reported fixed"
is the builder's claim, and "not restated" means a later round didn't
raise it again. Each layer of a stack gets its own findings; unattributed
ones appear on top.

On managed PRs, Fab owns only the generated footer inside hidden
`fab:footer:start` and `fab:footer:end` markers. When only findings or
traces change after a gate round, Fab refreshes the footer without
rewriting the PR title, description, or screenshots, so manual edits stay
intact. External (`preserve`) PRs keep their title and
description with no injected footer.

Under **Results**, **Final report note** opens the private summary, evidence
and revision history. **Show final report** expands the sandboxed viewer in
place; **Open in new tab** opens the report on its own. After a steer,
**Previous report note** describes the earlier delivery and is marked
**Stale** until a new report is published. A missing report doesn't hold up
a merge. Compare evidence and limitations with the actual diff, gate and
repository checks. **Only you decide to merge.** A draft isn't approval.
Fab waits for every layer to merge; closing without merging prompts a choice.

## Follow up on a finding

Check the observed commit and later rounds. A builder's FIXED is a claim,
not verification. DECLINED isn't a reviewer dismissal. Partial evidence
can be newer than the verdict. Use [the review API](api.md#trace-a-finding)
for the exact relationship between rounds.

Search Findings in the relevant scope, including resolved and dismissed
history when useful. Check existing TASKs and deferrals before creating
another. A TASK mentioned in a deferral is a suggestion, not an explicit
link. Link an existing TASK or promote the finding to a new one. Neither
changes the gate or starts work.
