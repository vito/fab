module Watching exposing (archived, card, delegated, counts, event, marks, switch)

{-| A conversation's chief coming back on its own: its watches, the Fab
events that wake it, and the owner's Keep going switch with the record of
what was decided under it.
-}

import Api exposing (Conversation, ConversationDetail, Delegated, Delegation, Outcome, Wake, Watch)
import Html exposing (Html, a, button, div, span, strong, text)
import Html.Attributes exposing (attribute, class, href, target, title, type_)
import Html.Events exposing (onClick)
import Icon
import NoteRef
import Ui
import When exposing (Clock)


{-| In the header, however long the thread: what is still watched and what the
chief decided itself.
-}
counts : Clock -> (Int -> msg) -> (Int -> String) -> ConversationDetail -> List (Html msg)
counts clock cancel turn d =
    let
        waiting =
            List.filter (\w -> w.ended == "") d.watches

        decisions =
            List.concatMap .actions d.delegations |> List.length
    in
    [ Ui.when (not (List.isEmpty waiting))
        (Ui.countPanel Icon.eye "chat-watches" (String.fromInt (List.length waiting) ++ " watching") [] (List.map (row cancel) waiting))
    , Ui.when (decisions > 0)
        (Ui.countPanel Icon.zap "chat-delegated" (Ui.plural decisions "decision") [] (List.concatMap (period clock turn) (List.reverse d.delegations)))
    ]


{-| The owner's switch, beside the message where he sets the goal. It is the
whole conversation's, not that message's.
-}
switch : Bool -> Bool -> msg -> Html msg
switch on busy toggle =
    let
        means =
            "make decisions, answer questions, and start or steer work across Fab without asking you first. Only you can merge."
    in
    button
        [ type_ "button", class "switch", attribute "role" "switch", attribute "aria-checked" (flag on)

        -- Not disabled, which would drop the focus of whoever pressed it.
        , attribute "aria-disabled" (flag busy)
        , onClick toggle
        , title
            (if on then
                "On: this conversation’s chief can " ++ means

             else
                "Off: the chief checks back and recommends what to do. On, it can " ++ means
            )
        ]
        [ span [ class "switch-track" ] [], text "Keep going" ]


flag : Bool -> String
flag yes =
    if yes then "true" else "false"


workstreams : Int -> String
workstreams n =
    Ui.plural n "workstream"


workstream : String -> Html msg
workstream path =
    a [ class "chat-object mono", href (Api.wsHref path) ] [ Ui.icon Icon.gitBranch, text ("/" ++ path) ]


condition : String -> String
condition until =
    if until == "handoff" then
        "until only your merge is left, or it finishes"

    else
        "until it finishes"


cancelButton : (Int -> msg) -> Watch -> Html msg
cancelButton cancel w =
    Ui.btn "ghost" [ class "btn-sm", onClick (cancel w.id), attribute "aria-label" ("Cancel watch on /" ++ w.workstream) ] [ text "Cancel" ]


row : (Int -> msg) -> Watch -> Html msg
row cancel w =
    div [ class "row", title w.title ]
        [ workstream w.workstream
        , span [ class "muted" ] [ text (condition w.until) ]
        , span [] [ text w.reason ]
        , cancelButton cancel w
        ]


{-| In the turn that registered it.
-}
card : (Int -> msg) -> (Int -> String) -> Watch -> Html msg
card cancel turn w =
    let
        settled icon label rest =
            div [ class "chat-watch settled" ] (Ui.icon icon :: text (label ++ " ") :: workstream w.workstream :: rest)
    in
    case w.ended of
        "" ->
            div [ class "chat-watch" ]
                [ div [ class "row" ]
                    [ Ui.icon Icon.eye
                    , strong [] [ text "Watching" ]
                    , workstream w.workstream
                    , span [ class "muted" ] [ text (condition w.until) ]
                    , span [ class "grow" ] []
                    , cancelButton cancel w
                    ]
                , div [] [ text w.reason ]
                ]

        "met" ->
            settled Icon.check "Watched" <|
                if w.delivered > 0 then
                    [ text " · ", a [ href (turn w.delivered) ] [ text "came back ↓" ] ]

                else
                    [ text " · met, waiting for its turn" ]

        "cancelled" ->
            settled Icon.x "Stopped watching" []

        _ ->
            settled Icon.x "Watched" [ text " · the workstream was deleted" ]


{-| What fab told the chief, as facts with links. Not the owner's words.
-}
event : Api.FabEvent -> List (Html msg)
event e =
    List.map wake e.items


wake : Wake -> Html msg
wake item =
    let
        line icon tone headline body =
            div [ class "fab-wake" ]
                [ span [ class "event-icon", class (Ui.toneClass tone) ] [ Ui.icon icon ]
                , div [ class "grow" ] (div [] headline :: body)
                ]

        muted s =
            Ui.when (s /= "") (div [ class "muted" ] [ text s ])

        ws =
            workstream item.workstream

        needs =
            [ Html.p [] [ text item.text ]
            , muted (if item.recommended == "" then "" else "Recommended: " ++ item.recommended)
            , muted (if item.last then "Asked several times. Fab won’t wake the chief for it again." else "")
            ]
    in
    case item.kind of
        "watch" ->
            let
                o =
                    Maybe.withDefault (Outcome "done" "" "" [] []) item.outcome

                ( icon, tone, said ) =
                    case o.reached of
                        "stopped" ->
                            ( Icon.circleStop, Ui.Muted, " was abandoned" )

                        "handoff" ->
                            ( Icon.gitPullRequest, Ui.Blue, " is waiting for your merge" )

                        _ ->
                            ( Icon.circleCheck, Ui.Green, " is done" )
            in
            line icon tone [ ws, text said ]
                [ div [] [ text ("The chief came back to: “" ++ item.reason ++ "”") ]
                , muted (if o.reason == "" then "" else sentence o.reason)
                , muted o.review
                , Ui.when (not (List.isEmpty o.prs)) (div [ class "row" ] (List.map pull o.prs))
                , muted item.now
                ]

        "on" ->
            line Icon.zap Ui.Purple [ text "You switched on Keep going" ] [ muted "The chief looks for work that is already blocked, then carries on." ]

        "question" ->
            line Icon.circleQuestionMark Ui.Orange [ ws, text " is waiting on an answer" ] needs

        "note" ->
            line Icon.circleQuestionMark Ui.Orange [ ws, text " is held up by ", NoteRef.link "QUESTION" item.id ] needs

        "error" ->
            line Icon.circleAlert Ui.Red [ text "A step of ", ws, text " can’t run" ] needs

        _ ->
            line Icon.bell Ui.Muted [ text item.text ] []


sentence : String -> String
sentence s =
    String.toUpper (String.left 1 s) ++ String.dropLeft 1 s ++ "."


pull : Api.OutcomePull -> Html msg
pull p =
    let
        name =
            p.url |> String.replace "https://github.com/" "" |> String.replace "/pull/" "#"

        state =
            if p.draft && p.state == "OPEN" then "open draft" else String.toLower p.state
    in
    span []
        [ a [ class "mono", href p.url, target "_blank", title p.title ] [ text name ]
        , span [ class "muted" ] [ text (" · " ++ state ++ (if p.owned then "" else " · not Fab’s")) ]
        ]


period : Clock -> (Int -> String) -> Delegation -> List (Html msg)
period clock turn g =
    div [ class "row muted" ]
        [ text
            ("On "
                ++ When.local clock.zone g.onAt
                ++ (if g.offAt == 0 then " · still on" else " · off " ++ When.local clock.zone g.offAt)
                ++ (if List.isEmpty g.actions then " · nothing decided" else "")
            )
        ]
        :: List.map (decision turn) (List.reverse g.actions)


decision : (Int -> String) -> Delegated -> Html msg
decision turn x =
    div [ class "row" ]
        (delegated x.verb x.target x.workstream
            ++ [ span [] [ text x.reason ], a [ href (turn x.turn) ] [ text ("Turn " ++ String.fromInt x.turn) ] ]
        )


{-| A write a chief decided itself, by the API's name for it.
-}
delegated : String -> String -> String -> List (Html msg)
delegated verb object ws =
    let
        said label link =
            [ span [ class "muted" ] [ text label ], link ]
    in
    case verb of
        "startWorkstream" ->
            said "Started" (workstream object)

        "steer" ->
            said "Steered" (workstream object)

        "notify" ->
            said "Notified" (workstream object)

        "withdrawNotification" ->
            said "Withdrew a notification from" (workstream ws)

        "tick" ->
            said "Ticked" (workstream object)

        "writeNote" ->
            said "Wrote" (NoteRef.link "NOTE" object)

        "answerNote" ->
            said "Decided" (NoteRef.link "DECISION" object)

        "answerQuestion" ->
            said "Answered a factory question of" (workstream ws)

        _ ->
            said verb (text object)


{-| Beside a conversation's state in the list.
-}
marks : Conversation -> List (Html msg)
marks c =
    [ Ui.when c.keepGoing
        (span [ class "pill keep-on", title "This chief can act without asking you first" ] [ Ui.icon Icon.zap, text "Keep going" ])
    , Ui.when (c.automatic && c.state == "idle")
        (Ui.pill Ui.Blue [ title "The latest reply is to a Fab event, not to you" ] [ Ui.icon Icon.bell, text "Checked back" ])
    , Ui.when (c.watching > 0)
        (span [ class "icon-label", title ("Watching " ++ workstreams c.watching), attribute "aria-label" ("Watching " ++ workstreams c.watching) ]
            [ Ui.icon Icon.eye, text (String.fromInt c.watching) ]
        )
    ]


{-| Archiving only files a conversation away. What is still to happen in it.
-}
archived : Conversation -> Maybe String
archived c =
    let
        watches =
            if c.watching > 0 then [ "still watches " ++ workstreams c.watching ++ " and will check back" ] else []

        power =
            if c.keepGoing then [ "still has Keep going on" ] else []
    in
    case watches ++ power of
        [] ->
            Nothing

        parts ->
            Just ("Archived. It " ++ String.join ", and " parts ++ ". Archiving cancels nothing; its replies appear under Archived.")
