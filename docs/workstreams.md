# From a conversation to a draft PR

## Plan with a chief

If the brief isn't clear yet, ask a chief in Conversations. No repo or
workstream is required. Give it an explicit Git ref to inspect code. To
pick up an old discussion, name the topic or note path and ask the chief
to look it up. Past chat is context, not permission to act. A new builder
gets scoped decisions, not your chat history.

Ask for proposals if you want to review changes first. Accepting a TASK
records work; it **doesn't start it**. Accept the TASK before its questions.
The chief can withdraw a superseded draft in the same conversation. The
draft and reason stay in the chat; nothing changes in Notes. You can
also dismiss a stale proposal and ask for a new one, or explicitly ask
the chief to write or start directly.

Treat conversations, including tool inputs and results, as durable. Don't
paste secrets. Attach images at the start of a turn, not as follow-ups.
Review which images a proposal carries: an adopted TASK passes them to the
builder. These private images are distinct from screenshots a builder
explicitly attaches to a PR.

A chief can read pages you link. Ask it to look at Fab's UI and it opens
this Fab in a disposable browser through a read-only proxy: it can click
through pages but can't change anything, and it keeps that session apart
from public sites. Its screenshots stay in the conversation.

**From a terminal:** with Fab serving locally, run `dagger --env chief agent`
from the Fab checkout. Try “What needs me under atlas?” or “Show me the
latest gate for atlas/export.” The `chief` environment tunnels to
`tcp://localhost:7070`; for a different port use `dagger settings --global
--env chief fab fab tcp://localhost:8080`. GitHub inspection uses the
host's `gh` login if available. The `gh` role is read-only, **not** the
session: other tools can write and push. Use a Git ref rather than switching
checkouts to inspect another repo.

## Choose a path and start work

Use a path like `atlas/export` under the scope whose decisions apply.
The brief includes decisions from ancestors and the subtree, and answers
to dependencies elsewhere, not unrelated siblings. Use lowercase letters
and digits joined by `-`, `_` or `.` within segments. Avoid segments like
`1-export`: those are reserved for branch names.

Start directly with a repo, base and brief, or start from a ready TASK to
adopt it at the same path. Check the repo and model before starting. The
workstream owns that TASK until completion. Abandoning marks it DROPPED.
Steer can reopen completed work, but not abandoned work.

- **New PR or linear stack:** Each workstream targets one repository and
  delivers at most one PR or one linear stack (independent parallel PRs belong
  in separate sibling workstreams under the same scope). Builders declare only
  intended changes with patch-style operations (`openPullRequest`,
  `updatePullRequest`, `closePullRequest`); omitting a tracked PR leaves it
  untouched and never closes it. All owned PRs must merge before the TASK is
  DONE. If the builder submits no delivery action on a fresh build, Fab asks
  once, then checks the default work branch for a single PR. A missing push
  isn't a successful outcome.
- **Existing & cross-fork PRs:** You can seed a workstream on an existing open
  PR or linear stack (`prs` / `adopt` on `POST /v1/workstreams` or
  `startWorkstream`; `repo` and `base` are inferred when omitted, and
  cross-fork PRs with `headRepo != repo` are supported). External PRs stay
  untouched through Build and Gate via staging branches (`fab/<ws>/stage-*`)
  and leased pushes (`--force-with-lease` against `pinnedHead`). Workstreams
  that only update external PRs finish in Done once all updates are pushed and
  verified; Abandon and Delete never close external PRs or delete branches Fab
  did not create. Consequential edits (rebases on external or ready PRs,
  external base retargets, editing title/body on external or `preserve` PRs,
  closing external or ready PRs, or mutating unassigned PRs) pause in
  **Delivery Preview** for owner approval before touching GitHub.
- **Review-only runs:** Pass `reviewOnly: true` alongside `prs` on
  `startWorkstream` or `POST /v1/workstreams` to start directly at Gate
  without spawning a builder. Fab runs the gate over the PR or stack diff
  (`pr.base..pr.head`), writes the private final report, and transitions
  directly to Done with **zero GitHub writes**. Steering the workstream later
  transitions it into Build normally to implement fixes on the PR or stack.
- **Private results without a PR:** If the agreed deliverable is an
  investigation, design or supported no-change conclusion, the builder can
  explicitly finish with a private report and pinned RESULT revisions as
  evidence. An unblocked build then goes straight to Done, without review or
  a PR. Saving a RESULT alone doesn't finish the TASK or unblock dependents.
  The builder must ask before switching deliverables.

**Why isn't a TASK ready?** It must be open, unblocked, without a workstream
or `pr:` label, and not an umbrella for other open work. A follow-up waiting
on it doesn't count against it. Check blocking questions under the TASK and
`blockedBy` dependencies elsewhere. **Needs you** ranks active workstream
blockers, factory questions and pending prompts by how much they unblock,
then age. Questions that only block starting work stay open. Browse and
answer them in **Notes → Questions** or in their scope. Answering can
resume a waiting builder and steer other dependent workstreams. An unblocked
TASK doesn't start automatically.

## Change direction

- **Steer** updates the factory brief and can return the workstream to build.
  Use it for changes the next builder, reviewers and reporter should see.
- **Message an agent** for a correction to that agent alone. Pausing doesn't
  undo actions. A paused agent can queue messages; resume it to continue.
  Stopping releases its runtime. Check [recovery steps](operations.md#avoid-repeating-a-write)
  before sending the same instruction twice.
- In a chief conversation, a follow-up is confirmed only when it appears in
  the dialogue. Interrupting can discard unread messages. Check the saved
  history before resuming or starting another turn.

When a build finishes, [check the gate and report](review.md) before merging.

## Reorganize or retire work

In **Notes**, open the scope and choose **… → Move**. Enter the full
destination including the final name.
Moving `atlas/export` to `product/export` includes descendants. Answer all
open questions in the subtree first. Workstreams inside or enclosing either
path must be done with no held sessions or pending work. You can't merge
scopes or move into the source subtree. History, dependencies and explicit
finding links follow the move. Explicit note citations in evidence still
open the same revision and optional image, even from another scope. Prose,
bare paths, other evidence and Git branches aren't rewritten. Update path
bookmarks: former IDs are reserved, not redirects.

**Failed** waits for a retry decision. **Abandoned** is permanent and hidden
from the board. The workstream, findings and results stay accessible at the
same path. Use **Abandon…** on the workstream during delivery, at a failure
or final gate stop, or in Build while waiting for a blocking question.

If a steer left a draft open and the builder waiting, don't answer the
question to retire the work. Review the listed questions and delivery PRs.
**Abandon** closes the listed drafts by default. Uncheck the box to leave
them open. Either way, it drops the TASK and its listed questions without
sending a steer. Subtasks and their questions stay. Questions needed by
other work stay open, and appear in Needs you if active work depends on them.
Save session-only work first: abandonment ends the session. No branches
are deleted. Cancel to keep working. If delivery failed without recording a
PR number, check any ambiguous open PR on GitHub; it won’t be auto-closed.
If a PR is ready for review, close it separately first. If the preview
changes or a close fails, the workstream isn't abandoned. Earlier closes
stand. Preview again to choose what to do with any remaining drafts.

**Drop** a note or **abandon** a workstream to keep its history. Reserve
deletion for mistakes. Preview dependencies and the entire removal set:
a scope includes descendants; a workstream includes its TASK, owned notes,
sessions, reports and attachments. Deleting stops affected work. GitHub
cleanup is opt-in and can't delete branches with open non-draft or merged
PRs. There is no undo. Copies can survive in conversations, agent messages,
reports and traces; deletion isn't redaction.
