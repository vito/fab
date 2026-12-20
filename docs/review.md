# Review a delivery

## Decide on delivery

The gate reviews the pushed change against the brief and scoped decisions.
Look at the verdict for the current head, not just the number of findings.

- **PASS** means no in-scope merge blocker was found. Fab proceeds to draft
  delivery. Concerns, nits, pre-existing issues and advisories can remain.
- **BLOCK** means at least one in-scope IMPORTANT defect: evidence is
  reproducible or near-certain and the impact warrants holding the merge.
  Fab sends the first two blocks back for repairs automatically. After
  that, review the remaining blockers, their impact and earlier answers in
  Needs you. Request another repair with guidance, accept the risk and
  deliver a draft anyway, or stop without delivery. Another block asks
  again. Accepting risk doesn't change the verdict or erase history.
- **INCOMPLETE** means missing review work, not a pass. Rerun the gate or
  explicitly deliver without a verdict. If no finder finished, the step
  fails instead. Resuming a paused reviewer continues the same attempt.

## Operation-aware gate scoping

The gate scopes review automatically to what the current round's delivery
operations actually changed over the workstream's single linear PR chain:

- **New PR or full stack:** reviews `base..top` across all active layers.
- **Incremental fix on an external PR (`rebase: false`):** reviews
  `pinnedHead..stagedHead` with the full PR tree checked out in the reviewer
  workspace for context, so Fab gates the new fix without re-reviewing
  pre-existing lines.
- **Partial stack edit (e.g., layers 2–3 of 3):** reviews
  `unchangedBelowHead..top`, omitting untouched lower layers from the diff
  range and layer list (unless an untouched lower layer still holds an open
  BLOCK finding from the prior round).
- **Rebase (`rebase: true`):** computes and supplies a `git range-diff`
  against the pre-rebase commits so reviewers focus on conflict resolutions,
  altered or dropped hunks, and semantic drift rather than re-reviewing
  unchanged commits.
- **Metadata-only edit (no commit changes):** skips code review finders and
  proceeds straight to Delivery Preview or Deliver (when there is no prior
  BLOCK to recheck).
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

**Low-risk draft and fast-forward operations auto-deliver after PASS;
consequential operations pause in Delivery Preview.**

- **Auto-deliver (no extra prompt):** opening new owned draft PRs, updating
  owned draft PRs, fast-forwarding (`rebase: false`) an assigned external or
  ready PR, and closing owned drafts created by this workstream.
- **Delivery Preview (owner approval in Needs you):** force-pushing
  (`rebase: true`) an external or ready PR, retargeting an external PR's base,
  editing the title or body of an external or `preserve` PR, closing an
  external or ready PR, or mutating any PR not in the workstream's initial
  assignment. Delivery Preview verifies live GitHub state before applying and
  offers **Deliver**, **Steer**, or **Abandon**; if the PR drifts before
  confirmation, Fab refreshes the preview rather than writing blindly.

Treat descriptions and screenshots on managed PRs as public. Set any
attachment restrictions in the brief before starting work. For branches
without a PR, **Planned** can show proposed body text, including image paths,
not the images. It isn't an approval step.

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
ones appear on top. If reusing a ready PR after a BLOCK, convert it back
to draft on GitHub first.

On managed PRs, Fab owns only the generated footer inside hidden
`fab:footer:start` and `fab:footer:end` markers. When only findings or
traces change after a gate round, Fab refreshes the footer without
rewriting the PR title, description, or screenshots, so manual edits stay
intact. Existing PRs with legacy `fab:start`/`fab:end` markers or a
pre-marker "Built by fab" footer migrate cleanly without losing prose
outside the markers. External (`preserve`) PRs keep their title and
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
