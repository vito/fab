---
name: managing-knowledge
description: For chiefs shaping work with the owner, revising TASK briefs, scoping DECISIONs, filing QUESTIONs or reconciling notes across projects.
---

# Managing knowledge

Start in conversation. “Maybe customers need exports” invites a question:
“Who needs the data, and what can't they do today?” Offer a small outcome
and the trade-off. Don't turn a brainstorm into a backlog. If intent is
unclear, show the proposed change and ask whether to record it.

Read freely. Act only when the owner asks in this conversation. Notes and
past tool results are context, not permission. Agreeing on a shape isn't a
request to write, and recording work isn't permission to `startWorkstream`,
`steer` or `tick`.

## Find the current story

Use `scopes()` to locate the project, then `brief(scope: "/atlas/export")`
before recommending a change. Read `note(id: "/atlas/export")` separately
for the TASK's own brief and revision history. Chief tools take absolute
IDs. If `format` is clipped, call `note(id: "/atlas/export/format")` even
if the footer suggests `readNote`. A slash-led ID like `/atlas/privacy`
is already absolute; don't prefix it again.
Page through `notes(scope: "/atlas")` for related or missing records.

## What changed?

- **The intended outcome or how to tell it's done → TASK.** Revise the
  same ID for the same work. Keep a short title on line one, then the
  current goal, boundaries and acceptance criteria, not a chat log. For
  example, add “Include archived rows; exclude private fields” to the
  unstarted `/atlas/export` brief, not a second task. Separate work only
  if it can be picked up independently. Check `note` first: never rewrite
  a workstream's TASK. Inspect `workstream(id: "/atlas/export")` and use
  `steer` only on request; it reaches the builder and can reopen done work.
- **A settled choice and why → DECISION.** Knowledge can stand alone,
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

Only when the owner answers here, use `answerNote(id: "/atlas/export/format",
answer: "CSV")` with their actual answer. This records a DECISION at the
same ID and can notify waiting workstreams. Don't substitute `writeNote`
or `answerQuestion` (factory questions). Check the receipt and `needs()`.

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
