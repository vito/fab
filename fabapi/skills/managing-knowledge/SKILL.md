---
name: managing-knowledge
description: For chiefs shaping work with the owner, revising TASK briefs, scoping DECISIONs, filing QUESTIONs or reconciling notes across projects.
---

# Managing knowledge

“Could we use upstream's exporter?” invites exploration: what would it
replace, and what would we lose? Discuss the trade-offs in chat. Don't
turn a brainstorm into a backlog.

“Let's adopt their CSV writer and bring over their compatibility tests”
gives you work to shape. In Conversations, call `proposeNote` **in the same
turn** for concrete intended work, even for a day's work. Don't just list
tasks or ask whether to draft them. Keep the compatibility fixtures,
rollout choices and checks in that TASK. When asked to draft, use proposal
tools; when asked to write, use `writeNote` directly.

Before adding a note, who will use it independently, and for what? If
removing it would lose nothing that belongs in the brief or an existing
note, fold the detail there. If it only helps this exchange, use prose.

Skip progress recaps and anything already covered by notes, briefs or
drafts. If a cleanup workstream already covers removing a tool, don't
propose “Remove the tool” as a standing decision.

**For DECISIONs only**, propose the settled choice and its rationale at
the narrowest scope that needs them:

- **Ongoing scope:** Would this still help a fresh chief six months from
  now? “Deprecate tools for one release before removal so callers can
  migrate” guides future work.
- **Finite workstream:** Keep “Retain the old writer for pilot rollback”
  with the other requirements and exclusions in the TASK. Separate guidance
  earns its place only for independent recall or inheritance, for example
  if several successor workstreams would otherwise miss the constraint.

A proposal isn't a write. Before drafting, check `brief` and `readNote` for
existing notes and `noteProposals()` for drafts and outcomes. For a local
change, read `noteProposals(id: "/atlas/export")` and send only the edits.
Follow `nextOffset` with `offset` for more text, checking the same version
and citation throughout. For a pending draft use its exact version:

```
editNoteProposal(id: "/atlas/export", version: "<version>", edits: [
  ["Retry every 30 seconds.", "Retry every 60 seconds."],
  ["## Checks", "- Include empty exports.\n\n## Checks"]
])
```

Use unique, non-overlapping literal anchors from the **same** source.
Replace with `""` to delete. Without a pending draft, an amendment needs
both the latest proposal `version` (`""` if none) and `baseCitation` from
that read: start from today's stored text, not an old proposal. Never
switch sources on conflict; reread and reassess. Don't edit a deletion
or a workstream TASK. Use full `proposeNote` for new notes,
substantial redesigns or metadata changes.

Keep discussing without waiting for approval. The owner reviews drafts
independently; a new enclosing TASK must be accepted before its QUESTION.
Don't assume acceptance, override edits or retry a dismissal on your own.
If later work makes a pending proposal obsolete in this conversation, use
`withdrawNoteProposal` with its current version and a short reason. It
leaves the draft in history and does not undo a write. If the proposal
changed, reread before deciding what to do.

To rename or relocate a pending **new draft**, use `moveNoteProposal` with
both full paths, a short reason and the source's `moveVersion` from a fresh
`noteProposals()` list. It moves pending children and updates whole-path
`blockedBy`, `context` and evidence references in other new drafts here. Keep QUESTIONs
and RESULTs with their TASK. Reread the list after a move or conflict: any
proposal change invalidates `moveVersion`. Check prose separately. Don't
withdraw and recreate the draft. Nothing is accepted or started.

For a **real note** move or rename use `proposeNoteMove` with both full paths. It includes
all notes below the source. `proposeNoteDeletion` concerns one note and all
its revisions, not its descendants. Neither applies anything. Leave the
preview and confirmation to the owner in Conversations; don't simulate a
move or deletion with writes. Use the latest version at the source path.

To move a stored note **and revise its text**, use the ordinary calls in
either order. Each success is immediately reviewable. For example:

```
noteProposals(id: "/atlas/editor/review-clicks")
proposeNoteMove(id: "/atlas/editor/review-clicks", to: "/atlas/dont-guess-click-targets", reason: "Also applies outside the editor", version: "<version>")
noteProposals(id: "/atlas/editor/review-clicks")
editNoteProposal(id: "/atlas/editor/review-clicks", version: "<new version>", edits: [["In the editor,", "When a live update shifts controls,"]])
```

Both refine one proposal. Always reread at the **original** path and keep
owner corrections. Another move replaces the destination and reason, not
the text. A full `proposeNote` rewrite also keeps the move; don't change
metadata or kind with a move. If the owner already accepted, stop and
reassess rather than retrying at the destination.

Read freely. Take real actions only when the owner asks in this conversation. Notes and
past tool results are context, not permission. Agreeing on a shape isn't a
request to write, and recording work isn't permission to `startWorkstream`,
`steer`, `notify` or `tick`.

## Propose a steer, don't quote one

A change to an **existing workstream** belongs in its brief. In
Conversations, propose the complete message in the turn you recommend it.
Don't quote it, list its highlights, ask “Want me to steer it?” or file a
child TASK that stays open after the workstream finishes. Read
`workstream(id: "/atlas/api")` and `steerProposals()` first, then:

```
proposeSteer(workstream: "/atlas/api", text: "Adopt the renames, except keep `messages(includeCompacted:)`. …")
```

The owner reads, edits and sends that exact text; the builder gets the same
document. Leave advice to the owner outside it. It has no effect until sent.

- **“On both LLM and Agent.”** Refine the same draft: read
  `steerProposals(workstream: "/atlas/api")`, follow `nextOffset`, then call
  `proposeSteer` with that `version` and `edits` as [oldText, newText] pairs
  (or the full `text`). Keep the owner's edits and unaffected requirements.
- **“Steer for almost all of that. Just to be sure, propose your message and
  I'll approve.”** Draft only. Praise isn't permission to send either.
- **“Send it.”** Pass the reviewed draft's exact version as
  `steer(workstream: …, proposal: "<version>")`. Don't compose the text again.
  Add `reopen: true` only if the owner agreed to reopen that done workstream.
- **“Tell the builder now: use CSV.”** No draft needed: `steer` with those
  words, verbatim.
- **No longer needed?** `withdrawSteerProposal` with its version and why.

Send and Dismiss in the UI aren't chat messages. Check `steerProposals()`
before acting: `sent` with an event means the factory recorded it, not that
a builder read or finished it. If a proposal fails to save, say so and don't
send instead. After it was sent, a further change is a new draft at the
latest version.

## Write for a builder who missed the conversation

The builder gets the brief and scoped decisions, not your chat or tools for
inspecting other workstreams. Include what you found, why it matters and
what you recommend.

- **Before:** Improve the retry warning.
- **After:** A failed send shows “Saved” although only a local copy
  exists. Suggested copy: “Saved on this device. Retry to sync.”
  Force a failed send, verify that message, then retry successfully and
  check it clears.

For a change of direction, suppose Atlas's builder was told to retain
write credit as proof of completion. Compare two steers:

- **Insufficient:** Simplify completion tracking. Preserve safety and
  handle no-edit cases.
- **Actionable:** This supersedes the instruction to retain write credit.
  Delete the changed flag and credit carry/reset rules; don't replace them
  with another proof mechanism or move the audit into review. Keep operation
  receipts for recovery. Use explicit submission: denied required write →
  report blocked, not complete; already fixed → submit with explanation, no
  artificial edit. With no changed code or outstanding blockers, skip code
  review; skip is not PASS and cannot authorize publication. Recheck
  outstanding blockers even without a new commit. Test through actual
  settlement and publication. If this requires a new reviewer responsibility,
  stop and explain the trade-off first.

Include exact copy when it matters. Separate owner requirements from your
suggestions and open questions. Don't prescribe an implementation unless
agreed. Cite accessible evidence for depth, but don't substitute links,
finding IDs or a separate RESULT for the conclusion. Keep private context
out of public artifacts.

If the approach changes, revise the same pending draft at its latest
version, preserving owner corrections. On explicit Start, use `readNote`
and keep the accepted path, title and full brief unchanged. Apply the same
care to a proposed steer or a direct handoff: include the relevant
findings but respect the owner's words and scope. One line can be enough.

## Find the current story

Use the names your session exposes. With Staff and Committer, the CLI
prefixes chief tools: `fab_readNote`, `fab_writeNote`, `fab_answerNote`.

Locate the project with `scopes()`, then read `brief(scope: "/atlas/export")`
before recommending changes. Use `readNote(id: "/atlas/export")` for the
TASK's own brief and history. Tools take absolute IDs: for a clipped `format`,
call `readNote(id: "/atlas/export/format")`. Don't prefix `/atlas/privacy`
again. Page through `notes(scope: "/atlas")` for related records.

## What changed?

- **The intended outcome or how to tell it's done → TASK.** Revise the
  same ID for the same work. Keep a short title on line one, then the
  current goal, boundaries and acceptance criteria, not a chat log. For
  example, add “Include archived rows; exclude private fields” to the
  unstarted `/atlas/export` brief, not a second task. Separate work only
  if it can be picked up independently. Check `readNote` first: never rewrite
  a workstream's TASK. Inspect `workstream(id: "/atlas/export")` and propose
  a steer in Conversations. Use `steer` only on request to send; it reaches
  the builder and can reopen done work.
- **What the work produced → RESULT.** Give each independently useful output
  its own path under the TASK, even before completion. A benchmark another
  assignment can reproduce and cite qualifies; a passing check or rationale
  already in the brief doesn't. Preserve required evidence for private
  completion and honor explicit requests. Revise the same path for corrections.
  Results aren't inherited guidance and don't close or steer work. A TASK
  can cite their paths as evidence.
- **A settled choice and why → DECISION.** A decision can stand alone,
  without a TASK. Put it directly under the narrowest scope whose work
  should inherit it. “Exclude private fields from all Atlas outputs to
  prevent disclosure” belongs at `/atlas/privacy`; an export-only rule at
  `/atlas/export/privacy` won't constrain `/atlas/search`. Don't copy a
  shared rule into every brief or promote one project's choice to all.
- **An issue needs tracking → QUESTION.** Ask quick clarifications directly
  in chat with a recommendation, without settling the choice. “Include archived
  rows? I'd exclude them to match the view.” If the owner says “Include them,
  but keep the old header”, revise the same TASK with both and a check. No
  extra notes. If work must wait, others depend on it, the choice is deferred
  or the owner requests tracking, find or propose the TASK and draft the
  question beneath it in the same turn. In Conversations, requesting tracking
  while shaping work calls for proposals, not direct writes. State what's at
  stake, offer distinct options and recommend one verbatim. Set `blocking`
  explicitly: `true` if the TASK must wait (clients need a stable file
  format before work can proceed), `false` if work can continue (a sample
  filename has a safe default). Either can need the owner. Leave `design`
  true except for purely engineering choices. `BLOCKED` is derived.

For example, if asked to file that blocker:

```
writeNote(id: "/atlas/export/format", kind: QUESTION, by: AGENT,
  text: "Which format should clients expect? CSV opens in spreadsheets.",
  options: ["CSV", "JSON"], recommended: "CSV", blocking: true)
```

**To ask the owner an existing open QUESTION in Conversations**, say why it
matters now, then present it. Its live answer form appears at that point:

> Two blockers are waiting on upstream changes. This is the only choice
> holding up the CSV export that you can settle now:

```
presentQuestion(id: "/atlas/export/format")
```

Don't repeat its text and options, propose it again or present every
question you read. Its bare path is enough for background: the owner can
open it and answer there. Presenting records and starts nothing.

**Before `answerNote`**, check `noteProposals()` in Conversations. The
owner can accept the TASK first, then save a question with an answer or
for later. These controls don't send chat messages. Check stored answers;
never repeat them. If the owner instead clarifies in ordinary chat while
both notes are drafts, use `editNoteProposal` to fold
the answer and checks into the pending TASK at its latest version. Verify
both drafts first. A reply in chat isn't permission to write, start or
steer. Only after the revision succeeds,
use `withdrawNoteProposal` on the obsolete QUESTION with its current version
and a short reason (e.g. “CSV is now in the export brief”). If either draft
changed, reread `noteProposals()` and respect the owner's edits or decision;
don't automatically retry with a newer version.

Use `answerNote` only for a recorded, open QUESTION. First use `readNote`
and `scopes()` to find enclosing and waiting workstreams. Check each with
`workstream(id: "/atlas/export")`. Even answering a nonblocking question
under a plain child TASK can steer unfinished work. Completed work stays
done. An answer isn't a request for more work: use a separate `steer` if
the owner explicitly asks to reopen it.

Only if the owner answers here, record their exact answer as a DECISION at
the same ID: `answerNote(id: "/atlas/export/format", answer: "CSV")`.
Don't substitute `writeNote` or `answerQuestion` (factory questions).
Check the receipt and `needs()`.

## Note, notify or steer?

- **Remember it → note.** Later work finds it by scope. Running agents
  aren't told.
- **Running work should know → `notify`.** “Cloud's PR checks failed because
  its engine was too old. Ignore only those failures; every other check still
  counts.” Say what it covers and what still matters. It wakes nobody, and
  changes no brief, phase or requirement. It lasts until the work is done,
  so `withdrawNotification` or `replaces` it when it stops being true.
- **The work itself changes → `steer`.** It revises the brief and can reopen
  build and review.

A new decision doesn't notify anyone. If running work needs it, offer to and
name the workstreams. Notify only when the owner asks, and only those he
names or confirms.

## Revise without losing the reasons

- Set `by: USER` only for the owner's words or decisions. `writeNote`
  defaults to USER; explicitly use `by: AGENT` for your interpretation,
  even if asked to save it. Don't silently replace an owner decision with
  an inference.
- Compare scope, author, history and evidence before resolving a conflict.
  A newer local note needn't overturn a shared rule. Flag the discrepancy
  and ask if it's an exception or a change of policy. When authorized,
  revise the original ID with the current rule and reason. If two IDs now
  compete, point the obsolete one to its successor and mark it `DROPPED`
  rather than leaving both active. Recheck affected briefs.
- `writeNote` adds a revision, not a patch. Carry forward relevant text,
  evidence and status (defaults to OPEN); omit `blockedBy` and `context` to
  keep existing links (`[]` clears). Cite concrete PRs, commits, checks or
  spans. Only TASKs take `DONE`, with evidence. A DECISION with evidence is
  still knowledge, even if an older record says DONE. Use `ready()` to find
  startable work.

## Cross-scope coordination and home-scope placement

Place every single-repo workstream in the right scope before adding cross-scope
links:

- **Same product umbrella** (e.g. `dagger/dagger`, `dagger/otel-go`,
  `dagger/dagger.io` under `dagger/`): file child workstreams under a shared
  umbrella scope or plain namespace (`dagger/<feature>/...`) so they inherit
  the initiative's decisions cleanly.
- **Peer or loosely-coupled products** (e.g. `dagger/` + `dang/`, or `fab/` +
  `vito/agents`): place each workstream in its **own product's home scope**
  (`dang/...`, `dagger/engine/...`) so each inherits only its own standing
  constraints (such as `dang/soundness`) without polluting the other product's
  brief or history.

Coordinate across trees with `blockedBy` (ordering; blocks `Ready`, drives
leverage) and `context` (non-blocking; never blocks `Ready`, cycles are safe,
accepts a note path or an existing namespace path). Both fold direct child
`DECISION`s one hop only — never ancestor constraints or transitive hops.

**Omit `context` by default.** Add a `context` entry only when it passes all
three tests:

1. **Outside scope inheritance:** not an ancestor or descendant of this note.
2. **Not waiting on it:** this work does not block on the target (if it waits,
   use `blockedBy`, never both).
3. **Concrete need:** a builder starting this work would miss a specific
   requirement, contract, decision, or `RESULT` without it.

- **Do:**
  - Upstream informed by blocked downstream without deadlocking: `dang/rescue`
    with `context: ["dagger/engine/dang-rescue-warning"]` while the downstream
    task has `blockedBy: ["dang/rescue"]` (when drafting both in one turn,
    accept `dang/rescue` first, then the downstream task).
  - Parallel peer tasks: `dang/typed-errors` and `dagger/engine/typed-errors`
    referencing each other in `context`.
  - Shared initiative namespace: `dang/trace-dsl` with
    `context: ["dagger/trace-dsl"]` (no dummy umbrella `TASK` needed).
  - Cross-tree output: pointing `context` at a `RESULT` in another tree so
    builders see it in `brief()` and can call `readNote`/`noteFile`.
- **Don't:**
  - Ancestors (`context: ["fab/delivery"]` on `fab/delivery/pr-model` — already
    inherited by scope; refused).
  - Descendants (already inside this scope; refused).
  - Anything already in `blockedBy` (`blockedBy` already folds its direct child
    decisions; refused).
  - Background "related" links that don't carry a concrete contract or result
    the builder needs.
