module Watching exposing (archived, card, delegated, event, header, keepGoing, marks)

{-| A conversation's chief coming back on its own: its watches, the Fab
events that wake it, and the owner's Keep going switch with the record of
what was decided under it.
-}

import Api exposing (Conversation, ConversationDetail, Delegated, Delegation, Outcome, Wake, Watch)
import Html exposing (Html, a, button, div, span, strong, text)
import Html.Attributes exposing (attribute, class, classList, href, id, target, title, type_)
import Html.Events exposing (onClick)
import Icon
import NoteRef
import Ui
import When exposing (Clock)


type alias Header msg =
    { busy : Bool
    , error : String
    , switch : Bool -> msg
    , cancel : Int -> msg
    , turn : Int -> String -- a link to it
    }


active : List Watch -> List Watch
active =
    List.filter (\w -> w.ended == "")


{-| Always in view, however long the thread: the switch, what is still
watched and what the chief decided itself.
-}
header : Clock -> Header msg -> ConversationDetail -> Html msg
header clock h d =
    let
        on =
            d.conversation.keepGoing

        waiting =
            active d.watches

        decisions =
            List.concatMap .actions d.delegations |> List.length

        disclosure name label content =
            -- One open at a time leaves room for the thread.
            Html.details [ class ("chat-related small " ++ name), attribute "name" "chat-initiative" ] [ Html.summary [] [ text label ], div [] content ]
    in
    div [ class "chat-initiative" ]
        [ keepGoing on (h.switch (not on)) h.busy
        , Ui.when (h.error /= "") (div [ class "chat-warning", attribute "role" "alert" ] [ text h.error ])
        , Ui.when (not (List.isEmpty waiting))
            (disclosure "chat-watches" ("Watching " ++ workstreams (List.length waiting)) (List.map (row h.cancel) waiting))
        , Ui.when (not (List.isEmpty d.delegations))
            (disclosure "chat-delegated" ("Keep going · " ++ Ui.plural decisions "decision") (List.concatMap (period clock h.turn) (List.reverse d.delegations)))
        ]


keepGoing : Bool -> msg -> Bool -> Html msg
keepGoing on toggle busy =
    div [ class "keep-going", classList [ ( "on", on ) ] ]
        [ button
            [ type_ "button", class "switch", attribute "role" "switch", attribute "aria-checked" (flag on)

            -- Not disabled, which would drop the focus of whoever pressed it.
            , attribute "aria-disabled" (flag busy), attribute "aria-describedby" "keep-going-means"
            , onClick toggle
            ]
            [ span [ class "switch-track" ] [], text "Keep going" ]
        , span [ class "muted", id "keep-going-means" ]
            [ text
                (if on then
                    "“I can make decisions, answer questions, and start or steer work across Fab without asking you first. Only you can merge.”"

                 else
                    "“I’ll check back and recommend what to do.”"
                )
            ]
        ]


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

        "recover" ->
            line Icon.refreshCw Ui.Orange [ text ("Turn " ++ String.fromInt item.turn ++ " ended without finishing") ] [ muted "The chief checks what took effect before going on." ]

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
