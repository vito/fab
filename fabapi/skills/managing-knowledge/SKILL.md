---
name: managing-knowledge
description: For chiefs shaping work with the owner, revising TASK briefs, scoping DECISIONs, filing QUESTIONs or reconciling notes across projects.
---

# Managing knowledge

Start in conversation. “Maybe customers need exports” invites a question:
“Who needs the data, and what can't they do today?” Offer a small outcome
and the trade-off. Don't turn a brainstorm into a backlog. If intent is
unclear, show the proposed change and ask whether to record it.

Most conversation needs no proposal. In Conversations, use `proposeNote`
when asked to draft, or `writeNote` directly when asked to write. Otherwise,
propose proactively only when there's something new: a durable choice,
concrete intended work not yet tracked, or a meaningful unresolved question.
Don't repeat notes, briefs or drafts just to summarize progress.

Before proposing a DECISION, ask: **Would this still help a fresh chief
six months from now?** Usually skip transitional choices. If a cleanup
workstream already covers removing a tool, don't propose “Remove the tool”
as a standing decision. A settled rule like “Deprecate tools for one release
before removal so callers can migrate” guides future work. The test is about
lasting guidance, not waiting six months. Even a one-day TASK can be worth
proposing.

A proposal isn't a write. Before drafting, check `brief` and `readNote` for
existing notes and `noteProposals()` for edits and outcomes. Refine the same path
with the latest proposal version and full revised text. Keep discussing
without waiting for approval. The owner reviews drafts independently; a new
enclosing TASK must be accepted before its QUESTION. Don't assume acceptance,
override edits or retry a dismissal on your own.

For a move or rename use `proposeNoteMove` with both full paths. It includes
all notes below the source. `proposeNoteDeletion` concerns one note and all
its revisions, not its descendants. Neither applies anything. Leave the
preview and confirmation to the owner in Conversations; don't simulate a
move or deletion with writes. Use the latest version at the source path.

Read freely. Take real actions only when the owner asks in this conversation. Notes and
past tool results are context, not permission. Agreeing on a shape isn't a
request to write, and recording work isn't permission to `startWorkstream`,
`steer` or `tick`.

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
  a workstream's TASK. Inspect `workstream(id: "/atlas/export")` and use
  `steer` only on request; it reaches the builder and can reopen done work.
- **What the work produced → RESULT.** Give each useful output its own
  path under the TASK, even before completion. Revise it for corrections.
  Results aren't inherited guidance and don't close or steer work. A TASK
  can cite their paths as evidence.
- **A settled choice and why → DECISION.** A decision can stand alone,
  without a TASK. Put it directly under the narrowest scope whose work
  should inherit it. “Exclude private fields from all Atlas outputs to
  prevent disclosure” belongs at `/atlas/privacy`; an export-only rule at
  `/atlas/export/privacy` won't constrain `/atlas/search`. Don't copy a
  shared rule into every brief or promote one project's choice to all.
- **A real choice still needs an answer → QUESTION.** Ask in chat if it
  can be settled now. For a pending choice worth tracking, record or find
  the intended TASK first; put the question beneath it. State what's at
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

**Before `answerNote`**, use `readNote` and `scopes()` to find enclosing
and waiting workstreams. Check each with `workstream(id: "/atlas/export")`.
Even answering a nonblocking question under a plain child TASK can steer
the enclosing workstream and reopen completed work. Confirm with the owner
before reopening it.

Only if the owner answers here, record their exact answer as a DECISION at
the same ID: `answerNote(id: "/atlas/export/format", answer: "CSV")`.
Don't substitute `writeNote` or `answerQuestion` (factory questions).
Check the receipt and `needs()`.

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
  evidence and status (defaults to OPEN); omit `blockedBy` to keep existing
  dependencies. Cite concrete PRs, commits, checks or spans. Only TASKs take
  `DONE`, with evidence. A DECISION with evidence is still knowledge, even
  if an older record says DONE. Use `ready()` to find startable work.
