# Review a delivery

## Decide on delivery

The gate reviews the pushed change against the brief and scoped decisions.
Look at the verdict for the current head, not just the number of findings.

- **PASS** means no in-scope merge blocker was found. Deliver updates
  managed footers and marks eligible drafts ready if the PRs are still the
  reviewed ones: same repository, branch, head commit and target branch, and
  the same commits in the PRs below. It doesn't wait for GitHub CI, and it
  doesn't matter that the target branch moved on, even if that overlaps the
  change or conflicts with it. PASS is about the submitted commits; GitHub
  and you handle integration. The verdict keeps the base commit it was given
  at.
- **BLOCK** means at least one in-scope IMPORTANT defect: evidence is
  reproducible or near-certain and the impact warrants holding the merge.
  Fab sends the first two blocks back for repairs automatically. After
  that, review the remaining blockers, their impact and earlier answers in
  Needs you. **Keep fixing** requests another repair, with optional guidance.
  For eligible drafts, **Mark ready anyway** explicitly accepts the risk;
  **Leave as draft** ends repairs but still waits in Deliver for your merge.
  Neither changes BLOCK or its evidence. **Abandon** opens the cleanup preview.
  For a [draft in Fab](workstreams.md#choose-a-path-and-start-work) the choices
  are **Open anyway** or **Leave as draft**, which opens nothing; for an open PR
  on a forge without drafts, **Submit anyway** or **Keep the last version**.
  After a PASS or **Open anyway**,
  [someone else's project](workstreams.md#open-a-pr-on-someone-elses-project)
  still waits for you to open the PR.
  If [Deliver is off](workstreams.md#choose-the-stages), there is no draft to
  decide on: **Finish with findings** ends the workstream instead.
- **INCOMPLETE** isn't a pass. Rerun the gate. With Deliver off you can also
  **Finish without a verdict**. If no finder finished, the step fails instead. Resuming a paused reviewer continues the same attempt.
  Retrying the same assignment, stack and range brings forward all recorded
  findings, even from stopped reviewers. A model change doesn't clear them.
  The gate checks the evidence and rules on it again alongside fresh findings;
  it doesn't reuse reviewer completion or spend a repair on an interruption.
  The target branch advancing meanwhile changes nothing. A new assignment,
  head or target leaves the older evidence in history.

If the PRs change after review, Fab publishes nothing on the old verdict:

- **The PR below merged and GitHub retargeted yours**, whichever workstream
  it was in, or you adopted a draft nobody reviewed: Fab reviews what remains
  again, unasked.
- **The branch of a draft in Fab moved**, or of any PR on a forge without
  drafts: nobody has been shown the new commit, so Fab reviews it unasked
  before opening or updating the PR.
- **Someone pushed, or chose another target:** Needs you names every PR that
  moved, from which commit to which. **Review the current change** accepts
  what it shows into the work and reviews it. Only that option does, so to
  refuse the change or have the builder look first, steer. A further change
  asks again.
- **You steered before a PASS was published, and nothing changed:** that
  PASS is still the review of these PRs, and Deliver finishes with it.

## Stacks across workstreams

When a PR targets the branch of another PR, Deliver has GitHub list them all
as one native stack and reads that back before it publishes anything. It
doesn't matter whether the PRs share a workstream or were opened or adopted
there. A target Fab knows no PR for is taken as the stack's base. Each PR
keeps its own workstream, review and merge: linking never adopts, retargets,
pushes to or describes one. A PR by another author still needs your approval,
and one no live workstream created or was assigned to edit is never touched.
A third PR delivered later extends the same stack.

If the PRs can't be linked, Needs you names them, in order, and why: the PR
below already merged or closed, its branch has several open PRs, GitHub
already stacks them differently, or linking needs authority Fab doesn't have.

- **Check again** once you've fixed the link or target on GitHub.
- **Deliver without a stack** goes on, and the workstream shows **Not a
  GitHub stack**, as it does on repositories without stacks. A managed PR
  says `Depends on #N` if Fab knows the open PR directly below it. Before
  merging one of these, check what it targets: commits merged into a branch
  that already merged stay there, though the PR says Merged.

If GitHub can't be read, Deliver retries, then fails with Retry. Fab never
takes that for "no stack". Workstreams without Deliver, or only reviewing
someone else's PRs, don't check or link.

## Operation-aware gate scoping

Gate reviews code, not PR metadata. After a delivery, on an explicit handoff
with no new code or outstanding Build blockers, Deliver verifies the live
PRs without launching reviewers. This is not a PASS and does not mark drafts ready,
even if you adopt a PR. An unresolved Build blocker still gets rechecked
without new commits. A finding from before any build is not a Build blocker.

Gate reviews the actual PRs as one chain, not one run per PR:

- **New PR or full stack:** reviews `base..top` across all active layers.
- **Incremental fix on an external PR:** reviews
  `pinnedHead..currentHead` with the full PR tree checked out in the reviewer
  workspace for context, so Fab gates the new fix without re-reviewing
  pre-existing lines. Rechecking the same fix repeats that range, not the
  whole external PR.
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
- **Gate alone:** reviews the full PR or stack diff (`pr.base..pr.head`), then
  is Done on PASS or BLOCK without a GitHub write. Steer it later to have a
  builder implement fixes; that review covers only the new commits.

Older commits only narrow a review. If one can't be read any more, say after
a rewrite, Gate reviews the whole current change and rechecks prior findings
there.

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

The footer links each agent's transcript (its URL includes the agent's
handle) and each session's trace in Dagger Cloud. Then it gives the latest
verdict with every open finding: an identifier like `R4-F1` (round 4,
finding 1), its location at the reviewed commit and its status. Earlier
rounds are folded below. A finding shows a plain-language claim, impact
and observed vs expected behavior only when its reviewer wrote that summary
for publication and it passes Fab's screen: no links, note citations or text
repeated from the brief, steers, builder reports or answers. Otherwise only
its location and status appear. Statuses never call a finding fixed: "reported fixed"
is the builder's claim, and "not restated" means a later round didn't
raise it again. Each layer of a stack gets its own findings; unattributed
ones appear on top.

On managed PRs, Fab owns only the generated footer inside hidden
`fab:footer:start` and `fab:footer:end` markers. When only findings or
traces change after a gate round, Fab refreshes the footer without
rewriting the PR title, description, or screenshots, so manual edits stay
intact. It starts from the description as it is at that moment, and editing
the text doesn't hold up marking a reviewed draft ready. If the markers no
longer form one pair, Fab writes nothing: fix them on GitHub, then Retry.
External (`preserve`) PRs keep their title and description with no injected
footer.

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
