module Page.HowItWorks exposing (view)

{-| Owner's guide. Change with the behavior, not after it. See fab-dev/lifecycle.
-}

import Html exposing (Html, a, details, div, h1, h2, h3, li, ol, p, span, strong, summary, text)
import Html.Attributes exposing (attribute, class, href)
import Icon
import Ui


view : { title : String, body : List (Html msg) }
view =
    { title = "How it works · fab"
    , body =
        [ div [ class "guide narrow" ]
            [ div []
                [ h1 [] [ text "How it works" ]
                , p [ class "guide-lead" ] [ text "A scope groups related knowledge and work. Notes record both. A workstream carries out one task. You choose when to start and what to merge." ]
                ]
            , h2 [] [ text "Start with a conversation or go straight to work" ]
            , p [] [ link "/conversations" "Conversations", text " → New opens a draft. Ask a quick question, request an investigation or explore a design. Send starts a fresh chief, without a repo or task. Pick an existing thread to continue it instead. To start a workstream directly, use Start on Home." ]
            , p [] [ text "A chief can propose notes as you talk. The conversation list counts pending proposals. Click Review beside a reply to compare, edit, accept or dismiss each one. Save draft keeps your changes for review; only Accept records a note. You can still ask the chief to write directly. Accepting a TASK never starts work. Accept the TASK before questions that belong to it. Check readiness takes you to Scopes; if the task is ready but its brief has changed, Review history replaces the Start link. For other notes, the Accepted link opens history." ]
            , h2 [] [ text "An example: export orders" ]
            , ol [ class "guide-steps card" ]
                [ step "Record the work"
                    [ text "Ask your chief of staff to write a TASK at ", Ui.mono "atlas/export", text ". First line: “Export orders”. Below it, describe the export. Find the OPEN task under ", Ui.mono "atlas", text " in ", link "/scopes" "Scopes", text "." ]
                , step "Resolve the question"
                    [ text "Ask the chief to file “Which format?” (CSV or JSON) as a blocking QUESTION at ", Ui.mono "atlas/export/format", text ". The task now shows BLOCKED. In ", link "/" "Home", text " → Needs you, answer “CSV”. The same note becomes a DECISION. See both revisions in ", link "/memory" "Memory", text "." ]
                , step "Start when ready"
                    [ text "With nothing else in the way, Export orders appears in Ready to start. Click Start… to fill the form. Check the repo, base and brief. Press Start to adopt the TASK at ", Ui.mono "atlas/export", text ". Nothing starts just because you answered." ]
                ]
            , h2 [] [ text "Follow the workstream" ]
            , div [ class "guide-track" ] (List.map phase Ui.mainPhases)
            , div [ class "guide-next" ]
                [ Ui.icon Icon.gitPullRequest
                , span [] [ strong [] [ text "Your turn at delivery. " ], text "Open the workstream from Home. Check review advisories even on PASS. Use Steer if you want more work. Follow the PR links to review the draft, mark it ready and merge on GitHub. Fab never merges for you." ]
                ]
            , h2 [] [ text "What changes, and who acts next?" ]
            , div [ class "guide-answers card" ]
                [ topic "How do I continue a conversation?"
                    [ rule "Drafts" "Discuss opens an editable reference for a new chief to inspect. Enter adds a line. Click Send or press Ctrl+Enter to send a new message or reply. Drafts normally survive reload in this tab, separately for each thread or Discuss link."
                    , rule "History" "Choose a thread or bookmark its page. Read from the top or jump to Latest. Expand the tool count, then a call to see its arguments and result. Open Reasoning where the provider supplied it. A dot in the navigation marks running or waiting activity."
                    , rule "While busy" "You can read along as the chief replies, leave the page or draft your next message. Pause takes effect after the current step. Resume continues without sending your draft. For pending prompts, check Needs you on Home. Never put credentials in a conversation."
                    , rule "After a failure or interruption" "Look for partial work. If a send had an unknown outcome, check the list and transcript before sending again. Refreshing won’t resend."
                    ]
                , topic "Where do notes live? Which decisions apply?"
                    [ rule "Scopes" "A path groups everything below it. Its segments use lowercase letters and numbers joined by dots, dashes or underscores. A path without a note is just a folder. A note lives in its parent scope. Builders use relative IDs inside their workstream, or a leading / for absolute paths."
                    , rule "Briefs" "Select a path in Scopes and expand Brief. It draws on notes below that path, decisions in parent scopes and dependencies elsewhere. For example, a decision at atlas/locale applies to atlas/export; one inside atlas/import doesn’t automatically apply. Builders and reviewers get a decisions summary when available. Both views are short: decision text takes priority over evidence, but notes can still be cut off. Check Memory for details."
                    , rule "Revisions" "Agents write notes. To request a new note or revision yourself, ask a chief in Conversations or use dagger --env chief agent. Reusing an ID adds history. Select the note in Memory for earlier text, labels and evidence. A branch label replaces the previous branch; other labels accumulate."
                    ]
                , topic "How do I move a scope?"
                    [ rule "Move…" "In Scopes, select a note, folder or completed workstream. Choose Move…, enter the full new path (for example, atlas/archive/export) and confirm with Move scope. Everything below it moves too. Missing folders appear automatically. You can’t move Everything, merge into an existing path or move a scope inside itself."
                    , rule "Before moving" "Answer every open question in the subtree, even nonblocking ones, to keep each answer with its task. Workstreams in the subtree or above either path must be Done, with no live session, active agents or pending work. A refusal changes nothing."
                    , rule "After moving" "Use the new paths for notes, workstreams and reports. Revisions, dependencies in both directions, completion evidence, activity and session traces follow the move. Git branches and references in prose stay as written. Former IDs are reserved, not redirects."
                    ]
                , topic "What do OPEN, DONE and DROPPED mean?"
                    [ rule "TASK" "Intended work. For a plain task, record completion as DONE with evidence such as a commit, PR, check or trace span. Fab keeps a workstream’s TASK OPEN while work runs and marks it DONE on completion. DROPPED retires a note without claiming completion; use Memory’s status filter to find it."
                    , rule "QUESTION" "Uncertainty about a TASK. Ask below an existing task or record one first. The nearest TASK above owns it, even across folders. Answer open questions before removing that task or inserting a closer one. You can still answer older questions without a task."
                    , rule "DECISION" "Knowledge, not a promise of work. It can stand alone. Your answer is recorded as USER; an agent’s reading is marked AGENT. Evidence can support either. Stored OPEN and older DONE decisions both count until revised or dropped. If work follows, update or add a TASK."
                    ]
                , topic "Why isn’t a task Ready?"
                    [ rule "BLOCKED" "A blocking question holds up its nearest enclosing TASK if that task is open. A nonblocking question doesn’t do that. A task or follow-up question can also name open questions or tasks anywhere via blockedBy. For example, docs/help can wait on atlas/export/format. Answering “CSV” clears that dependency. The open task’s brief can still show the answer. A dropped task stops blocking too, without delivering anything."
                    , rule "Ready" "Home and Scopes derive this list, not a stored status. Look for an open, unblocked TASK with no workstream at its path and no pr: label. An open task or active workstream below it also keeps it off the list unless that work waits on it. Work that would unblock more comes first, then older tasks."
                    , rule "Starting" "Ready is a suggestion, not a lock. You can also start directly from Home. A new path creates a TASK; an existing TASK can be adopted with the submitted title and brief. Keep its exact path to adopt it. Workstream paths can’t have segments starting with digits followed by a dash."
                    ]
                , topic "Needs you: note, factory question or prompt?"
                    [ rule "Order" "Home ranks by leverage: how much waits on an answer, including indirect dependencies. Idle workstreams can weigh more. Older requests break ties."
                    , rule "Note" "You answer both design and engineering questions. Answering clears that blocker, not others. The answer goes as a steer to the enclosing workstream (even for nonblocking questions) and those whose tasks it directly blocked. With no such destination it can go to a named agent. A BLOCKED badge is derived from notes, not a command to pause a running builder."
                    , rule "Waiting on you" "If a builder ends its turn normally without pushing and its own TASK has blocking questions, it stays in Build, even after a kick-back. Follow the question links on Home or the workstream to answer in Needs you. Tick won’t restart it. Steers are saved until the last answer. Fab keeps the session for unpushed work; if it’s gone, a replacement starts from the branch (or base) with the brief and answers."
                    , rule "Planned" "Delivery shows the latest PR plan as soon as Fab saves it, even while the builder is working. Expand a dotted card to read the proposed body. These are not GitHub PRs or requests for approval. Draft links replace them after delivery."
                    , rule "Missing PR plan" "Unless the builder is waiting on you, Fab asks it once per Build round for missing PR details. This doesn’t count as a review kick-back. If there’s still no plan, look for a note in the history: Fab uses the work branch, the workstream title and a placeholder instead of the builder’s private report."
                    , rule "Factory question" "A choice about execution, such as Retry. Pick an offered action. This directs the run; it doesn’t create a DECISION. Tick in the workstream menu asks the factory to step now; it won’t advance past an open factory question."
                    , rule "Prompt" "An engine request for input or permission, such as approval to push. Rules or remembered grants can answer approvals. Respond to pending cards to release the waiting caller. See Sessions for queues and grants."
                    ]
                , topic "What does the gate check? What if it blocks or a PR closes?"
                    [ rule "Review" "The first review covers the whole change. Follow-ups usually recheck earlier findings and review only what changed since the last verdict. A serious new finding outside that difference can surface as an advisory even on PASS."
                    , rule "PASS" "The gate found no in-scope merge blockers. The same standard applies to drafts. Repository checks and approval rules still apply, and only you decide whether to merge. The final report explains what changed and what was verified without issuing a second recommendation."
                    , rule "BLOCK" "An in-scope IMPORTANT finding sends the work back to Build for fixes or explanations, then another review. After two automatic kick-backs, another BLOCK waits in Gate. In Needs you, review the impact and the builder’s replies."
                    , rule "Your choice" "Kick back once more with optional guidance (another BLOCK asks again), Accept risk and deliver a draft (the BLOCK stands), or Stop (Failed, TASK DROPPED, no retry question). To reuse a PR already marked ready after a BLOCK, convert it back to draft on GitHub."
                    , rule "No verdict" "If review returns without a verdict, choose whether to rerun the gate or deliver a draft without one. A review error can instead lead to Failed."
                    , rule "Submissions" "Expand a gate round to see the builder’s answers as Fab accepts them. Activity records submissions, including the private report; open the final report from Delivery once the reporter settles. Fab uses saved submissions, not the transcript, even after a restart."
                    , rule "PR stacks" "One gate reviews the stack from base to top. Each draft shows all trace links but only its own findings and how the builder addressed them. Look on the top PR for a separate list of findings with no clear layer. If a later plan drops a branch, Fab closes its open PR."
                    , rule "Closed without merging" "Choose Reopen, Open a new PR or Abandon. If the change spans a stack of PRs, Fab checks for every layer to merge. A reporter can finish later; the report isn’t the merge signal."
                    ]
                , topic "Failed: retry, abandon or delete?"
                    [ phase "failed"
                    , rule "Retry" "Try the failed step again. A builder launch failure retries in Build. Build can take guidance and reuse or replace a builder; gate and delivery retries return to those phases."
                    , rule "Abandon" "Leaves the workstream failed without a pending choice. Its TASK becomes DROPPED, not Ready. The history stays. For mistakes, Delete previews which records will be erased before you confirm. Messages and copies in other workstreams and conversations can remain. If the set changes, review the new preview and confirm again, including any GitHub choices."
                    ]
                , topic "How do I redirect work or interpret agent status?"
                    [ rule "Steer" "Use Steer on the workstream to add to the factory brief. Before there’s a builder, that’s all. When delivered, a steer (including a routed note answer) resumes a paused builder. If the builder is gone or stopped, a replacement takes over. Steering can return Gate, Deliver, Done or Failed to Build, clearing the factory choice on the phase change. The TASK is OPEN again; earlier evidence stays in history. Steering from Deliver or Done resets the kick-back count."
                    , rule "Upgrade session" "Open More on the workstream to check whether its held session can be replaced now. Finish turns, messages, prompts and builds first. The builder must be idle and clean at the pushed head. Upgrade session loads the deployed tools and factory, ends the old agents and keeps their transcripts and traces. It doesn’t answer questions or start work. For a failed gate, choose Retry separately to resume review. A later steer or kick-back starts a new builder on the branch if needed."
                    , rule "Agents" "Running, waiting for input, paused and idle describe an agent, not a workstream phase. Pause interrupts one agent. If the factory was waiting for it, it keeps waiting. Stopping an awaited builder can lead to Failed."
                    , rule "Resume" "In the workstream’s Agents list, click Resume on a paused agent to continue with any queued messages. This sends nothing new. To add guidance, open its transcript and use Send & resume. This sends one direct message, then resumes that same agent. Neither action changes the brief or requests another review."
                    , rule "Check Activity" "“Steered the running turn” on a direct message isn’t a workstream Steer. “Queued” means accepted, not necessarily read. A plain send doesn’t resume a paused agent. If the message was accepted but resuming failed and the agent is still paused, click Resume. Don’t resend the message."
                    , p [] [ link "/sessions" "Sessions", text " shows where agents run and links to traces. An active session hosts agents; it can end while a PR waits for merge. The run and its notes survive; later work can open a fresh session." ]
                    ]
                ]
            ]
        ]
    }


link : String -> String -> Html msg
link path label =
    a [ href path ] [ text label ]


step : String -> List (Html msg) -> Html msg
step name body =
    li [] [ h3 [] [ text name ], p [] body ]


topic : String -> List (Html msg) -> Html msg
topic question answers =
    details [] (summary [] [ text question ] :: answers)


rule : String -> String -> Html msg
rule label explanation =
    p [] [ strong [] [ text (label ++ ". ") ], text explanation ]


phase : String -> Html msg
phase key =
    let
        explain description =
            div [ class "guide-phase", attribute "data-explains" key ]
                [ Ui.phasePill key, p [] [ text description ] ]
    in
    case key of
        "intake" ->
            explain "Fab takes your brief and starts a builder."

        "build" ->
            explain "The builder codes and checks the CSV export. When its turn ends, Fab checks for a pushed change."

        "gate" ->
            explain "Reviewers check the change. A pass sends it to delivery."

        "deliver" ->
            explain "Fab opens draft pull requests or updates existing ones. You review and merge."

        "done" ->
            explain "Fab sees the merge and marks the TASK DONE with PR evidence."

        "failed" ->
            explain "A launch, build, review or delivery error can put the run here. While Retry or Abandon is pending in Needs you, the TASK stays OPEN."

        _ ->
            Ui.none
