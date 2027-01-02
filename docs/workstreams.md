# From a conversation to a draft PR

## Plan with a chief

If the brief isn't clear yet, ask a chief in Conversations. No repo or
workstream is required. Give it an explicit Git ref to inspect code. To
pick up an old discussion, name the topic or note path and ask the chief
to look it up. Past chat is context, not permission to act. A new builder
gets scoped decisions, not your chat history.

Ask for proposals if you want to review changes first. They open in a panel
beside the conversation, always at their latest version, with a mark beside
what changed since you last read them. Accepting a TASK records work; it
**doesn't start it**. Accept the TASK before its questions. You can also select
several and accept them at once. Steers, deletions and possible duplicates each
need their own decision.

The chief can withdraw a superseded draft in the same conversation. The
draft and reason stay there; nothing changes in Notes. You can also dismiss a
stale proposal and ask for a new one, or explicitly ask the chief to write or
start directly.

To change work already under way, ask the chief to propose a steer. Review
or edit the complete message there, then **Send steer**. Fab
records exactly that text and its images; the chief doesn't rewrite it, and
nothing reaches the workstream before you send.

Treat conversations, including tool inputs and results, as durable. Don't
paste secrets. Attach images at the start of a turn, not as follow-ups.
Review which images a proposal carries: an adopted TASK passes them to the
builder. These private images are distinct from screenshots a builder
explicitly attaches to a PR.

A chief can read pages you link. Ask it to look at Fab's UI and it opens
this Fab in a disposable browser through a read-only proxy: it can click
through pages but can't change anything, and it keeps that session apart
from public sites. Its screenshots stay in the conversation.

### Let the chief come back

Say what you're waiting for, and the chief can **watch** a workstream. It can
also decide to watch one itself. Whenever the work can't go on by itself, Fab
starts a turn in the same conversation, whether or not the page is open, and
says where it stopped and why: a question, a review at its repair limit or
without a verdict, a failure, or pull requests waiting for your merge. One
watch lasts through all of that until the workstream is done or abandoned.
Cancel it under **Watching**, at the top of the panel beside the conversation.
Archiving doesn't cancel it.

What happened meanwhile grows the conversation's entry in the list, oldest
first: a dot for each turn Fab started, with what had happened by then, among
the proposals waiting for you and the work still under way. A line opens that
turn, and the name in it the workstream. Reading it clears nothing. Your next
turn there does, and so does **Dismiss**, up to what was listed. Dismissing
decides nothing: proposals stay listed until you settle each, and its
questions, watches and Keep going stay as they are.

Fab only wakes an idle conversation. If its last turn failed or was
interrupted, events wait until you Retry or write and that turn finishes.
That holds with Keep going on too: Fab never repeats a failed turn itself.

A watch gives no permission to act: the chief reports and recommends. To
delegate, switch on **Keep going** in the message box, before the first message
or at any time after. It applies to that whole conversation. Its chief can then
make decisions, answer questions, and start, steer or notify work across
Fab without asking you first. The switch doesn't change when the chief comes
back, only what it may do then. Give the goal and any limits in chat, such as
“stop if either blocks”. Merging, permission prompts, secrets, abandoning work, accepting a
final BLOCK (**Mark ready anyway**, **Open anyway**, **Submit anyway** or
**Finish with findings**), confirming that a write didn't happen (**I
verified no change**) and [opening a PR on someone else's
project](#open-a-pr-on-someone-elses-project) stay yours.
What it decides is recorded as the chief's, with its reason, under the
header's **decisions** count and in the workstream's Activity. Switching off
stops further decisions at once. Watches and work already started carry on.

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
Steer can reopen completed work, but not abandoned work. A proposed steer
asks you to **Reopen and steer** if the work is done by the time you send it.

- **New PR or linear stack:** Each workstream targets one repository and
  delivers at most one PR or one linear stack (independent parallel PRs belong
  in separate sibling workstreams). The builder pushes and opens drafts as
  it works. It can add a prerequisite and retarget a dependent PR before
  handoff. Omission never closes a PR. The builder calls `submit`
  with what it accomplished and verified, including why no edit was needed
  if applicable. Neither a push nor an idle reply submits the assignment.
  Without a submission or a blocking question, Build fails.
- **Existing & cross-fork PRs:** You can seed a workstream on an existing open
  PR or linear stack (**Existing PRs** at Start, or `prs` / `adopt` on
  `POST /v1/workstreams` or `startWorkstream`; `repo` and `base` are inferred
  when omitted, and cross-fork PRs are supported). The builder pushes directly to assigned
  branches, using a SHA lease for rewrites. Fab checks the GitHub actor
  against the PR author, even on forks and adopted PRs. For other or unknown
  authors, approve the individual change in Needs you. Closing anything but
  this workstream's own draft also needs confirmation.
  External-only assignments finish after verification without promoting
  drafts. Adopt to wait for your merge. A draft can become ready after
  code review, but not from a metadata-only handoff. Adoption alone doesn't
  opt into description management or branch cleanup.
- **GitHub repositories you can't push to:** The builder pushes to
  [your fork](configuration.md#contribute-from-a-fork), and Fab keeps the
  draft: the workstream shows **Draft in fab** with its description, branch and
  diff, and no PR link. The branch is public, but nothing is on the project
  until review passes and [you open the PR](#open-a-pr-on-someone-elses-project),
  ready for review. From then on it is an ordinary PR: a push shows there at
  once, and Fab still reviews it. One PR per workstream, with no stacks and no
  images in the draft. Fab adds no footer.
- **Forges without draft PRs, such as Tangled:** The builder pushes to your
  fork, or to the repository itself if you own it and have no fork of it. Fab
  keeps the draft in the same way. It opens the PR itself after PASS, with the
  reviewed commit, unless [the project isn't yours](#open-a-pr-on-someone-elses-project).
  Later commits stay in Fab until they pass too, so the PR can show an older
  version than the branch. Edits to an open PR's title or description show
  at once. The builder can't change an open PR's target, which would show
  the new one unreviewed; it asks you if the target must change. One PR per
  workstream, with no stacks or images.
- **Private results without a PR:** If the agreed deliverable is an
  investigation, design or supported no-change conclusion, the builder can
  explicitly finish with a private report and pinned RESULT revisions as
  evidence. An unblocked build then goes straight to Done, without review or
  a PR. Saving a RESULT alone doesn't finish the TASK or unblock dependents.
  The builder must ask before switching deliverables. Where you can't push,
  a builder needs your fork before it starts, even if no PR follows.

### Open a PR on someone else's project

When a draft from your fork passes review and the project is someone else's,
Fab doesn't open the PR. It asks in **Needs you**, also after **Open anyway**,
so that you can add a few words of your own. On GitHub, a project is someone
else's if you can't push to it. On Tangled it is if another account owns it,
even if you're a collaborator.

Your note goes at the top of the description, exactly as you write it. You can
also edit the title and description. **Open pull request** publishes the
reviewed commit with the text in the preview; leave the note empty to open
without one. Only you can do this, not a chief or a builder.

Until then nothing is on the project, and you can still steer or abandon. After
a steer, or if the branch moves, review comes first and Fab asks again, with
your note kept. If Fab stops or fails before it could act on the form, what you
wrote is still in it when Fab asks again. If the draft changed since you loaded
the form, nothing opens and the form shows what changed.

Later versions of the open PR go out without asking: on GitHub as soon as the
builder pushes them, on Tangled after review. The note stays yours: builders can
change only the description under it, and are told if you edited that or the
title in the form. If you edit the description on the site,
anywhere in it and with or without a note, Fab leaves it to you: builders can
then change only the title, also from another workstream you start on the PR.
Fab still updates its own section at the end, if the forge has one. All this
goes for PRs opened without asking too, but not for PRs that didn't start as a
draft in Fab, such as one you assigned. On those, and on your own repositories,
builders can still replace a description you edited.

To skip the question on a project from now on, such as one where you're a
collaborator, tick **Next time, open pull requests on … without asking**. Later
PRs to that repository then open after review. One that Fab has already asked
you about still waits for you, even if it goes back to review. The box shows the
current setting: untick it to be asked again, or use **Ask again** in
**Settings**. Fab never turns this on itself. On Tangled, a different repository
created under the same name asks again. On GitHub the setting goes by name
alone, so use **Ask again** if the name ever passes to another project.

On GitHub, the builder of an assigned PR from a fork can open another from there
only if you can push to the project.

### Choose the stages

A workstream runs Build, Gate and Deliver unless you choose fewer at Start.
At least one of Build or Gate runs, and Deliver needs both.

| Stages | Use it to | Done when |
| --- | --- | --- |
| Build → Gate → Deliver | Implement a change | You merge its PRs |
| Build → Gate | Change something and have it reviewed | Review passes |
| Build | Restack, or do other mechanical work | The builder submits |
| Gate | Review existing PRs | The gate reaches a verdict |

Without Deliver, Fab leaves the PRs exactly as the builder did: drafts stay
drafts, with no footer, stack link or merge polling. A draft kept in Fab
isn't opened. Done completes the TASK
and unblocks its dependents while the PRs are open. The final report follows.
Without Gate, the workstream and its report say **Not reviewed**. Skipping a
stage relaxes nothing else: push leases, approvals, blocking questions and
the builder's submission still apply.

Change your mind with **… → Edit stages…**, or **Change stages…** on a parked
Gate question, any time before Done. The editor says what saving does.
A working builder isn't interrupted: its submission follows the saved
stages. Turning off Gate during a review stops it and keeps the findings
so far as an incomplete review. Stages already passed are fixed. Steering a
finished workstream follows its saved stages; steering one that only ran Gate
adds a build, then reviews it, and leaves Deliver off.

### Choose the engine

Work runs on Fab's own engine unless you pick **Dagger Cloud** at Start, for
work that shouldn't share this machine. The choice can't be changed later. It
needs [a pinned version](configuration.md#offer-dagger-cloud-engines), which
the workstream's header shows; **Details** shows what its engine says it runs.
If that engine is lost, Fab [opens another](operations.md#dagger-cloud-engines).
It never moves to the local one.

**Why isn't a TASK ready?** It must be open, unblocked, without a workstream
or `pr:` label, and not an umbrella for other open work. A follow-up waiting
on it doesn't count against it. Check blocking questions under the TASK and
`blockedBy` dependencies elsewhere. **Needs you** ranks active workstream
blockers, factory questions and pending prompts by how much they unblock,
then age. Questions that only block starting work stay open. Browse and
answer them in **Notes → Questions** or in their scope. Answering records a
decision and can steer the enclosing workstream and others waiting on it,
even if the question is nonblocking. Completed work stays done, including
when you answer under a new child TASK. Use **Steer** separately to reopen
it. An unblocked TASK doesn't start automatically.

## Change direction

- **Steer** updates the factory brief and can return the workstream to build.
  Use it for changes the next builder, reviewers and reporter should see.
- **Notify** gives context to work already underway: “Cloud's PR checks
  failed because its engine was too old. Ignore only those failures.” It
  changes no brief, phase or review, and wakes nobody. Running agents get it
  with their next model step; reviewers, reporters and replacement builders
  start with it. It lasts until the work is done, so withdraw or replace it
  once it stops being true: agents that have it are told. Reopening finished
  work doesn't bring it back. The workstream lists which agents have it.
  Nothing waits for that, so an agent on its last step may finish without
  it. To tell several workstreams at once, use **Notify…** on the factory
  floor.
- **A note** is for later work. Agents already running aren't told.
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
