module Page.HowItWorks exposing (view)

{-| Owner's guide. Keep the stills and the map in step with the product.
See fab-dev/lifecycle and the review walkthrough in README.
-}

import Html exposing (Html, a, div, h1, h2, h3, li, p, span, strong, text, ul)
import Html.Attributes exposing (attribute, class, classList, disabled, href)
import Html.Events exposing (onClick)
import Icon
import Ui


-- A strip of stills, not a second factory. The only message is a frame number.


type alias Frame =
    { phase : String, title : String, caption : String, next : String }


first : Frame
first =
    Frame "" "Which format: CSV or JSON?"
        "Your chief recorded the task, then a blocking question below it. You answer in Home → Needs you."
        "Answer CSV"


frames : List Frame
frames =
    [ first
    , Frame "" "One answer, no workstream"
        "CSV replaces the question at the same ID. That clears the last blocker. Nothing starts. Use Start… to fill the form."
        "Prefill Start…"
    , Frame "" "Check the path before starting"
        "You can still edit: sample/atlas · main · Export orders · Include totals. Keep atlas/export to adopt the task."
        "Start"
    , Frame "intake" "Same task, now a workstream"
        "You pressed Start. Fab adopts the TASK with your submitted brief. Here it records a USER revision and keeps the task OPEN."
        "Launch builder"
    , Frame "build" "The builder adds CSV export"
        "The builder codes, tests, pushes a branch and submits a PR plan. A plan isn’t a pull request. Fab checks the push when the turn ends."
        "Check push"
    , Frame "gate" "Review · round 1"
        "Reviewers check the whole change. An order with a comma in its name breaks the CSV. The gate flags this as IMPORTANT."
        "BLOCK · kick back"
    , Frame "build" "Back to the builder"
        "The first kick-back is automatic. The builder quotes fields, adds a test, pushes and answers the finding. No owner action."
        "Check fix"
    , Frame "gate" "Review · round 2"
        "Reviewers recheck the finding and the changes since the last verdict. The new test passes and the gate clears the fix."
        "PASS"
    , Frame "deliver" "Approved for delivery, not merged"
        "Fab can now open draft PR #42. It includes review findings and trace links. Even a PASS can carry advisories."
        "Open draft"
    , Frame "deliver" "Draft #42 waits for you"
        "Still in Deliver. You review the draft, mark it ready and merge on GitHub. Fab never merges for you."
        "Merge on GitHub"
    , Frame "deliver" "Merged, but not yet observed"
        "GitHub shows #42 merged. The task is still OPEN until Fab sees the merge. For a stack it checks every layer."
        "Check merge"
    , Frame "done" "The task now has proof"
        "Fab records the merged PR as evidence. The docs task is Ready, not started. You can stop here or Steer: “Add refunds too.”"
        "Steer · add refunds"
    , Frame "build" "Reopened, not a new task"
        "The steer extends the brief and starts another build round. The old merge stays in history. Docs waits again."
        "Replay"
    ]


view : Int -> { title : String, body : List (Html Int) }
view index =
    let
        frame =
            List.drop index frames |> List.head |> Maybe.withDefault first
    in
    { title = "How it works · fab"
    , body =
        [ div [ class "guide narrow" ]
            [ div []
                [ h1 [] [ text "How it works" ]
                , p [] [ text "Notes describe the work. A workstream carries out one task. You choose when to start and what to merge." ]
                ]
            , Ui.card [ class "example" ]
                [ controls index frame
                , div [ class "views" ]
                    [ tree (index == 0)
                    , record index frame
                    , snapshot index frame
                    ]
                , div [ class "routing" ]
                    [ Ui.icon Icon.navigation
                    , p []
                        [ strong [] [ text "What if a workstream already exists? " ]
                        , text "An answer also steers the nearest enclosing workstream and those whose tasks it directly blocked. Even answering a nonblocking question under a new child task can send a Done export back to Build."
                        ]
                    ]
                ]
            , mapView frame.phase
            , operations
            ]
        ]
    }


controls : Int -> Frame -> Html Int
controls index frame =
    let
        count =
            List.length frames

        previous =
            List.take index frames |> List.reverse |> List.head |> Maybe.withDefault first

        cursor =
            if frame.phase == "" then
                [ Ui.mono "atlas/export", text "· No workstream" ]

            else
                [ Ui.mono "atlas/export"
                , Ui.when (previous.phase /= "") (Ui.phasePill previous.phase)
                , text previous.next
                , Ui.icon Icon.arrowRight
                , Ui.phasePill frame.phase
                ]
    in
    div [ class "story" ]
        [ div [ class "row" ]
            [ h2 [ class "grow" ] [ Ui.mono "atlas/export", text " · Export orders" ]
            , span [] [ text "Local example · no live changes" ]
            ]
        , div [ class "scene" ]
            [ div [ attribute "role" "status", attribute "aria-atomic" "true" ]
                [ h3 [] [ text (String.fromInt (index + 1) ++ " / " ++ String.fromInt count ++ "  ·  " ++ frame.title) ]
                , p [] [ text frame.caption ]
                , div [ class "row current" ] cursor
                ]
            , div [ class "row" ]
                [ Ui.btn "ghost" [ onClick 0, disabled (index == 0), attribute "aria-label" "Reset example" ] [ Ui.icon Icon.refreshCw ]
                , Ui.btn "" [ onClick (index - 1), disabled (index == 0) ] [ text "Back" ]
                , Ui.btn "primary" [ onClick (modBy count (index + 1)), class "advance" ] [ text frame.next, Ui.icon Icon.arrowRight ]
                ]
            ]
        ]


tree : Bool -> Html msg
tree asking =
    let
        node icon name label children =
            li []
                [ div [ class "row", classList [ ( "focus-note", name == "format" ) ] ] [ Ui.icon icon, Ui.mono name, text label ]
                , Ui.when (not (List.isEmpty children)) (ul [] children)
                ]
    in
    div []
        [ h3 [] [ Ui.iconLabel Icon.folderTree "Scopes" ]
        , ul [ class "paths" ]
            [ node Icon.folderOpen "atlas" ""
                [ node Icon.lightbulb "locale" "Use UTC" []
                , node Icon.listTodo "export" "TASK"
                    [ if asking then
                        node Icon.circleQuestionMark "format" "QUESTION" []

                      else
                        node Icon.lightbulb "format" "DECISION" []
                    ]
                , node Icon.folder "import" "" [ node Icon.lightbulb "dates" "Skip blanks" [] ]
                ]
            ]
        , p [] [ strong [] [ text "Inherited. " ], text "A note lives in its parent scope. Export gets decisions from above (locale), not inside a sibling (import/dates)." ]
        ]


record : Int -> Frame -> Html msg
record index frame =
    let
        field label value =
            div [ class "row" ] [ span [ class "grow" ] [ text label ], Ui.mono value ]

        asking =
            index == 0

        done =
            frame.phase == "done"
    in
    div [ class "record" ]
        [ h3 [] [ Ui.iconLabel Icon.brain "Recorded in Memory" ]
        , Ui.mono "atlas/export/format"
        , if asking then
            div []
                [ field "Kind" "QUESTION"
                , field "Author · status" "AGENT · OPEN"
                , field "Revision 1" "Which format?"
                , field "Blocking" "true"
                ]

          else
            div []
                [ field "Kind" "DECISION"
                , field "Author · status" "USER · OPEN"
                , field "Revision 2" "CSV"
                , p [] [ Ui.icon Icon.history, text " 1 · QUESTION by AGENT · Which format?" ]
                ]
        , div [ class "task-note" ]
            [ Ui.mono "atlas/export"
            , field
                (if frame.phase == "" then
                    "TASK · AGENT"

                 else
                    "TASK · USER"
                )
                (if done then "DONE" else "OPEN")
            , field "Evidence" (if done then "sample/atlas#42" else "None")
            , Ui.when (index == List.length frames - 1) (p [] [ Ui.icon Icon.history, text " DONE · sample/atlas#42" ])
            ]
        ]


snapshot : Int -> Frame -> Html msg
snapshot index frame =
    let
        blocked =
            Ui.pill Ui.Red [] [ Ui.icon Icon.lock, text "Blocked" ]

        ready =
            Ui.pill Ui.Green [] [ Ui.icon Icon.play, text "Ready" ]
    in
    div []
        [ h3 [] [ Ui.iconLabel Icon.zap "Derived, not stored" ]
        , div [ class "row export-state" ]
            [ Ui.mono "atlas/export"
            , if index == 0 then
                blocked

              else if frame.phase == "" then
                ready

              else
                text "Off Ready list"
            ]
        , p []
            [ text
                (if index == 0 then
                    "A blocking question holds up its nearest TASK above, if open. A nonblocking one doesn’t."

                 else if frame.phase == "" then
                    "No more blockers. Ready is a suggestion, not a lock."

                 else
                    "There’s already a workstream at this path."
                )
            ]
        , div [ class "dependency" ]
            [ div [ class "row" ] [ Ui.mono "docs/help", if frame.phase == "done" then ready else blocked ]
            , p [] [ strong [] [ text "Recorded link: " ], Ui.mono "blockedBy → atlas/export" ]
            , p []
                [ text
                    (if frame.phase == "done" then
                        "The link stays, but the task it names is DONE. Nothing starts in docs."

                     else
                        "This TASK waits on the open export task, not just its question."
                    )
                ]
            ]
        , p [] [ text "Tasks and follow-up questions can name open tasks or questions across scopes this way." ]
        ]


mapView : String -> Html msg
mapView current =
    let
        edge to cause =
            div [ class "route", attribute "data-to" to ]
                [ span [] [ text cause ], Ui.icon Icon.arrowRight, Ui.phasePill to ]

        phase key description routes stay =
            div [ class "source", classList [ ( "here", key == current ) ], attribute "data-from" key ]
                [ div []
                    [ Ui.phasePill key
                    , Ui.when (key == current) (strong [] [ text " Now" ])
                    , p [] [ text description ]
                    ]
                , div [ class "routes" ] routes
                , div [ class "hold" ] [ strong [] [ text "Stays here · " ], text stay ]
                ]
    in
    div []
        [ h2 [] [ Ui.iconLabel Icon.factory "Factory map", text " · ", Ui.mono "atlas/export" ]
        , p [] [ text "Start enters Intake. Read each row from the current phase through the action to the next phase." ]
        , div [ class "guide-map card" ]
            [ phase "intake" "Fab takes your brief."
                [ edge "build" "Fab launches builder"
                , edge "failed" "Launch fails"
                ]
                "Before a builder exists, Steer only adds to the brief."
            , phase "build" "The builder implements, checks and pushes."
                [ edge "gate" "Turn ends with valid pushed work, even if Blocked"
                , edge "failed" "Builder fails, plan is invalid or a required push is missing without a wait"
                ]
                "Blocked doesn’t pause work. After a normal turn with no new push, Fab waits for this TASK’s own blocking questions, not cross-scope links. Tick won’t restart it. Steers queue until the last answer."
            , phase "gate" "Reviewers check the stack. An in-scope IMPORTANT finding means BLOCK."
                [ edge "deliver" "PASS · Accept risk and deliver a draft (BLOCK stands) · Deliver anyway as a draft (no verdict)"
                , edge "build" "Automatic kick-back · Kick back once more · Steer"
                , edge "failed" "Review fails · Stop drops task"
                ]
                "After two automatic kick-backs, each further BLOCK waits for you. Choose another repair with optional guidance, accept risk or stop. Incomplete? Rerun the gate or deliver without a verdict."
            , phase "deliver" "Fab opens drafts or updates existing PRs. You merge on GitHub."
                [ edge "done" "Fab sees every layer merged at its head"
                , edge "build" "Steer"
                , edge "failed" "Delivery fails · Abandon after PR closure (task dropped)"
                ]
                "Waiting for merges. Closed without merging? You choose Reopen or Open a new PR to continue, or Abandon to retire the work."
            , phase "done" "Fab marks the TASK DONE with PR evidence."
                [ edge "build" "Steer reopens task" ]
                "The reporter can still finish. Its report isn’t the merge signal."
            , phase "failed" "After an error the TASK stays OPEN while you choose Retry or Abandon."
                [ edge "build" "Retry launch or build · Steer with a builder on record"
                , edge "gate" "Retry review"
                , edge "deliver" "Retry delivery"
                ]
                "Abandon drops the task but keeps history. No retry question after abandonment or gate Stop. DROPPED releases docs/help just like DONE, even though nothing shipped."
            ]
        ]


operations : Html msg
operations =
    let
        link path label =
            a [ href path ] [ text label ]
    in
    div [ class "context" ]
        [ div []
            [ h2 [] [ link "/conversations" "Conversations", text " → ", link "/scopes" "Scopes" ]
            , p [] [ text "Ask a chief to write notes or review proposals. Accept records a note; Save draft doesn’t. Record the TASK before its questions. Decisions can stand alone. Check Brief for inherited constraints and dependencies, ", link "/memory" "Memory", text " for full revisions." ]
            ]
        , div []
            [ h2 [] [ link "/" "Home", text " · Ready to start" ]
            , p [] [ text "Look for an OPEN, unblocked TASK without a workstream or pr: label. Open tasks or active workstreams below it exclude it unless they wait on it. You can also start directly: a fresh path creates a TASK." ]
            ]
        , div []
            [ h2 [] [ text "Needs you · three different waits" ]
            , p [] [ text "Answer a note to record a decision. Choose a factory action to direct the run (Tick waits too). Answer a prompt to release an engine call, like permission to push. Pause and Resume affect one agent, not the phase." ]
            ]
        , div []
            [ h2 [] [ text "Workstream · Steer vs message" ]
            , p [] [ text "Steer changes the brief, resumes or replaces the builder and clears factory choices on phase change. From Deliver or Done it resets the kick-back count. Messaging one agent doesn’t request another review." ]
            ]
        , div []
            [ h2 [] [ text "Build · missing PR plan" ]
            , p [] [ text "Unless waiting on your answers, Fab asks the builder once per round. Still missing? It tries the work branch with a placeholder description. This reminder doesn’t count as a kick-back." ]
            ]
        , div []
            [ h2 [] [ text "Scopes · Move…" ]
            , p [] [ text "Move a whole subtree to an unused path. Answer all open questions there first. Workstreams in it or above either path must be Done and quiet. History and dependencies follow; branches and references in prose don’t." ]
            ]
        ]
