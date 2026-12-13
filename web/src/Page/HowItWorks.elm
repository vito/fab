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
            , h2 [] [ text "An example: export orders" ]
            , ol [ class "guide-steps card" ]
                [ step "Record the work"
                    [ text "Ask your chief of staff to write a TASK at ", Ui.mono "atlas/export", text ". First line: “Export orders”. Below it, describe the export. Find the OPEN task under ", Ui.mono "atlas", text " in ", link "/scopes" "Scopes", text "." ]
                , step "Resolve the question"
                    [ text "Ask the chief to file “Which format?” as a blocking QUESTION at ", Ui.mono "atlas/export/format", text ". In ", link "/" "Home", text " → Needs you, answer “CSV”. That same note becomes a DECISION. Find both revisions in ", link "/memory" "Memory", text "." ]
                , step "Start when ready"
                    [ text "With nothing else in the way, Export orders appears in Ready to start. Click Start… to fill the form. Check the repo, base and brief. Press Start to adopt the TASK at ", Ui.mono "atlas/export", text ". Answering never creates a workstream, but it can restart an existing one." ]
                ]
            , h2 [] [ text "Follow the workstream" ]
            , div [ class "guide-track" ] (List.map phase Ui.mainPhases)
            , div [ class "guide-next" ]
                [ Ui.icon Icon.gitPullRequest
                , span [] [ strong [] [ text "Your turn at delivery. " ], text "Open the workstream from Home for activity, review rounds, PR links and the report when available. Review the draft and merge on GitHub. Fab never merges for you." ]
                ]
            , h2 [] [ text "What changes, and who acts next?" ]
            , div [ class "guide-answers card" ]
                [ topic "Where do notes live? Which decisions apply?"
                    [ rule "Scopes" "A path groups everything below it. Its segments use lowercase letters and numbers joined by dots, dashes or underscores. A path without a note is just a folder. A note lives in its parent scope. Builders use relative IDs inside their workstream, or a leading / for absolute paths."
                    , rule "Briefs" "Select a path in Scopes and expand Brief. This short view draws from the subtree, decisions in parent scopes and relevant dependencies elsewhere. For example, a decision at atlas/locale applies to atlas/export; one inside atlas/import doesn’t automatically apply. Builders start with a decisions summary when available. Briefs may omit evidence to fit more notes; see Memory for the full record."
                    , rule "Revisions" "Agents write notes. To request a new note or revision yourself, use the chief of staff (dagger agent --env chief). Reusing an ID adds history. Select the note in Memory for earlier text, labels and evidence. A branch label replaces the previous branch; other labels accumulate."
                    ]
                , topic "What do OPEN, DONE and DROPPED mean?"
                    [ rule "TASK" "Intended work. For a plain task, record completion as DONE with evidence such as a commit, PR, check or trace span. Fab keeps a workstream’s TASK OPEN while work runs and marks it DONE on completion. DROPPED retires a note without claiming completion; use Memory’s status filter to find it."
                    , rule "QUESTION" "Something uncertain about a TASK. Record the task first: even a nonblocking question needs one above it. The nearest TASK owns it, so atlas/export/ui/format can belong to atlas/export. Both design and engineering questions go to you."
                    , rule "Older questions" "You can still answer questions that lack a task. Older tools can also close a question with evidence instead of answering it. That clears its block but records no decision and sends no steer."
                    , rule "DECISION" "Knowledge, not a promise of work. It can stand alone. Your answer is recorded as USER; an agent’s reading is marked AGENT. Evidence can support either. Stored OPEN and older DONE decisions both count. To add evidence, ask the chief to copy the original author, text and earlier evidence. Keep retired decisions DROPPED unless you want to reinstate them. Use OPEN for current ones, including older DONE decisions. If work follows, update or add a TASK."
                    ]
                , topic "Why isn’t a task Ready?"
                    [ rule "BLOCKED" "A blocking question holds up its nearest enclosing TASK if that task is open. A nonblocking question doesn’t do that. A task or follow-up question can also name open questions or tasks anywhere via blockedBy. Each dependency clears when its note no longer needs an answer or work. A dropped task stops blocking too, without delivering anything."
                    , rule "Ready" "Home and Scopes derive this list, not a stored status. Look for an open, unblocked TASK with no workstream at its path and no pr: label. An open task or active workstream below it also keeps it off the list unless that work waits on it. Work that would unblock more comes first, then older tasks."
                    , rule "Starting" "Ready is a suggestion, not a lock. You can also start directly from Home. A new path creates a TASK; an existing TASK can be adopted with the submitted title and brief. Keep its exact path to adopt it. Workstream paths can’t have segments starting with digits followed by a dash."
                    ]
                , topic "Needs you: note, factory question or prompt?"
                    [ rule "Order" "Home ranks by leverage: how much waits on an answer, including indirect dependencies. Idle workstreams can weigh more. Older requests break ties."
                    , rule "Note" "Answering clears that blocker, not others. Reopening at the same ID requires a TASK ancestor and can block it again. If there’s no TASK above the question, create one first. Dismiss an old answer card to see a reopened question. The answer steers the nearest enclosing workstream (even for nonblocking questions) and any runs whose tasks it directly blocked. For example, your answer can make atlas/export Ready and send a completed atlas run back to Build. Without a workstream target it can go to a named agent."
                    , rule "Factory question" "A choice about execution, such as Retry. Pick an offered action. This directs the run; it doesn’t create a DECISION. Tick in the workstream menu asks the factory to step now; it won’t advance past an open factory question."
                    , rule "Prompt" "An engine request for input or permission, such as approval to push. Rules or remembered grants can answer approvals. Respond to pending cards to release the waiting caller. See Sessions for queues and grants."
                    ]
                , topic "The builder is blocked. Should I answer or retry?"
                    [ rule "Answer the note first" "BLOCKED is a badge, not a pause. If the builder stops to ask you without pushing, the run can fail and ask Retry or Abandon too. Answering the note steers the builder and can clear that choice by returning to Build. Check the workstream before retrying."
                    , rule "Already pushed?" "An existing branch with changes can still go to Gate and delivery despite the question. Check what’s under review before merging."
                    ]
                , topic "What if the gate blocks or a PR closes?"
                    [ rule "BLOCK" "A kick-back sends findings to Build for fixes and another review. After two automatic kick-backs, another block asks you: kick back again (optionally with guidance), deliver a draft anyway, or Stop. Stop leaves the run failed and the task DROPPED."
                    , rule "No verdict" "If review returns without a verdict, choose whether to rerun the gate or deliver a draft without one. A review error can instead lead to Failed."
                    , rule "Closed without merging" "Choose Reopen, Open a new PR or Abandon. If the change spans a stack of PRs, Fab checks for every layer to merge. A reporter can finish later; the report isn’t the merge signal."
                    ]
                , topic "Failed: retry, abandon or delete?"
                    [ phase "failed"
                    , rule "Retry" "Return to the failed phase, not necessarily the same operation. If Reopen failed, Retry attempts to open a new PR instead. A builder launch failure retries in Build. Build can take guidance and reuse or replace a builder; gate and delivery retries return to those phases."
                    , rule "Abandon" "Leaves the workstream failed without a pending choice. Its TASK becomes DROPPED, not Ready. The history stays."
                    , rule "Delete" "For mistakes, preview what will be erased before confirming. You can’t delete just a TASK while it owns open questions. Answer them first, or delete the whole scope if it’s all a mistake. During final cleanup, Fab refuses note writes and starts under the path being deleted."
                    ]
                , topic "How do I redirect work or interpret agent status?"
                    [ rule "Steer" "Use Steer on the workstream to add to the factory brief. Before there’s a builder, that’s all. Otherwise it goes to the builder or a replacement and can return Gate, Deliver, Done or Failed to Build, clearing the factory choice on the phase change. The TASK is OPEN again; earlier evidence stays in history. Steering from Deliver or Done resets the kick-back count."
                    , rule "Agent" "Running, waiting for input, paused and idle describe an agent, not a workstream phase. Message goes straight to that agent and doesn’t trigger another review. Pause then steer to redirect a builder. Stopping a builder the factory is waiting for can lead to Failed."
                    , p [] [ link "/sessions" "Sessions", text " shows where agents run and links to traces. A session can be released while a PR waits for merge. The run and its notes survive; later work can open a fresh session." ]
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
            explain "The builder codes the CSV export, checks it and pushes a branch for review."

        "gate" ->
            explain "Reviewers check the change. A pass sends it to delivery."

        "deliver" ->
            explain "Fab opens draft pull requests or updates existing ones. You review and merge."

        "done" ->
            explain "Fab sees the merge and marks the TASK DONE with PR evidence."

        "failed" ->
            explain "A build, review or delivery error can put the run here. While Retry or Abandon is pending, the TASK stays OPEN."

        _ ->
            Ui.none
