module Watching exposing (archived, card, cause, counts, delegated, event, live, marks, panel, switch)

{-| A conversation's chief coming back on its own: its watches, the Fab
events that wake it, and the owner's Keep going switch with the record of
what was decided under it.

A `link` shows a workstream in the phase it is in now. What the words beside
it say of a phase is as it was then.
-}

import Api exposing (Conversation, ConversationDetail, Delegated, Delegation, Outcome, Wake, Watch)
import Html exposing (Html, a, button, div, span, strong, text)
import Html.Attributes exposing (attribute, class, href, target, title, type_)
import Html.Events exposing (onClick)
import Icon
import NoteRef
import Ui
import When exposing (Clock)


{-| In the header, however long the thread: what the chief decided itself.
-}
counts : Clock -> (String -> Html msg) -> (Int -> String) -> ConversationDetail -> Html msg
counts clock link turn d =
    let
        decisions =
            List.concatMap .actions d.delegations |> List.length
    in
    Ui.when (decisions > 0)
        (Ui.countPanel Icon.zap "chat-delegated" (Ui.plural decisions "decision") [] (List.concatMap (period clock link turn) (List.reverse d.delegations)))


{-| The workstreams the chief still waits on.
-}
live : ConversationDetail -> List Watch
live d =
    List.filter (\w -> w.ended == "") d.watches


{-| Beside the thread: one line, which opens to why it waits on each. With no
proposals under it there is room to show that always.
-}
panel : { link : String -> Html msg, mark : String -> Html msg, turn : Int -> String, cancel : Int -> msg, toggle : msg } -> List Watch -> Bool -> Bool -> Html msg -> Html msg
panel c watches opened alone closer =
    let
        name =
            [ Ui.icon Icon.eye, strong [] [ text ("Watching " ++ String.fromInt (List.length watches)) ] ]

        open =
            opened || alone
    in
    Html.section [ class "watches", attribute "aria-label" "Watching" ]
        [ div [ class "watches-head" ]
            [ if alone then
                div [ class "watches-line" ] name

              else
                button [ type_ "button", class "watches-line", onClick c.toggle, attribute "aria-expanded" (flag open) ]
                    (name
                        ++ [ span [ class "watches-names" ] (if open then [] else List.map (.workstream >> c.mark) watches)
                           , Ui.icon Icon.chevronDown
                           ]
                    )
            , closer
            ]
        , Ui.when open (div [ class "watches-rows" ] (List.map (row c.link c.cancel c.turn) watches))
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


{-| Where and why a workstream stopped: "Gate · repair limit reached".
-}
stopped : String -> String -> String
stopped phase label =
    List.filter ((/=) "") [ if phase == "" then "" else Ui.phaseLabel phase, label ] |> String.join " · "


cancelButton : (Int -> msg) -> Watch -> Html msg
cancelButton cancel w =
    Ui.btn "ghost" [ class "btn-sm", onClick (cancel w.id), attribute "aria-label" ("Cancel watch on /" ++ w.workstream) ] [ text "Cancel" ]


row : (String -> Html msg) -> (Int -> msg) -> (Int -> String) -> Watch -> Html msg
row link cancel turn w =
    div [ class "watches-row", title w.title ]
        [ div [ class "row" ] [ link w.workstream, span [ class "grow" ] [], cancelButton cancel w ]
        , div [] [ text w.reason ]
        , case List.reverse w.returns of
            [] ->
                Ui.none

            last :: _ ->
                div [ class "muted" ] [ text "Last back in ", turnLink turn last.turn, text (" · " ++ stopped last.phase last.label) ]
        ]


turnLink : (Int -> String) -> Int -> Html msg
turnLink turn n =
    a [ href (turn n) ] [ text ("Turn " ++ String.fromInt n) ]


{-| One line in the turn that registered it, with each turn it has caused
since. The panel has the rest while it lasts.
-}
card : (String -> Html msg) -> (Int -> String) -> Watch -> Html msg
card link turn w =
    let
        settled icon label rest =
            div [ class "chat-watch" ] (Ui.icon icon :: text (label ++ " ") :: link w.workstream :: text rest :: returns)

        returns =
            if List.isEmpty w.returns then
                []

            else
                span [ class "muted" ] [ text " · Back in " ]
                    :: List.intersperse (text ", ") (List.map (.turn >> turnLink turn) w.returns)
    in
    case w.ended of
        "" ->
            settled Icon.eye "Watching" ""

        "met" ->
            settled Icon.check "Watched" <|
                (case Maybe.map .reached w.outcome of
                    Just "stopped" ->
                        " · Abandoned"

                    Just "done" ->
                        " · Done"

                    _ ->
                        ""
                )
                    ++ (if w.delivered > 0 then "" else " · the chief hears next")

        "cancelled" ->
            settled Icon.x "Stopped watching" ""

        _ ->
            settled Icon.x "Watched" " · the workstream was deleted"


{-| What fab told the chief, as facts with links. Not the owner's words.
-}
event : (String -> Html msg) -> (Int -> String) -> List Watch -> Int -> String -> Api.FabEvent -> List (Html msg)
event link turn watches number state e =
    div [ class "row" ]
        [ strong [] [ text ("Fab" ++ state) ]
        , a [ class "small muted", href (turn number), title ("Turn " ++ String.fromInt number) ]
            [ if e.at == 0 then text ("Turn " ++ String.fromInt number) else Ui.localTime e.at ]
        ]
        :: List.map (wake link turn watches e.at) e.items


wake : (String -> Html msg) -> (Int -> String) -> List Watch -> Int -> Wake -> Html msg
wake link turn watches began item =
    let
        line icon tone headline body =
            div [ class "fab-wake" ]
                [ span [ class "event-icon", class (Ui.toneClass tone) ] [ Ui.icon icon ]
                , div [ class "grow" ] (div [] headline :: body)
                ]

        muted s =
            Ui.when (s /= "") (div [ class "muted" ] [ text s ])

        happened =
            [ link item.workstream
            , text (List.map ((++) " · ") (List.filter ((/=) "") [ stopped item.phase item.label ]) |> String.concat)

            -- The turn waited for an earlier one, a pause or a restart.
            , Ui.when (item.at > 0 && began - item.at >= 60000)
                (span [ class "muted" ] [ text " · since ", Ui.localTime item.at ])
            ]

        purpose =
            Ui.when (item.reason /= "") <|
                div []
                    (text ("Watched to: “" ++ item.reason ++ "”")
                        :: (List.filter (\w -> w.id == item.watch) watches
                                |> List.concatMap (\w -> [ text " · ", turnLink turn w.turn ])
                           )
                    )

        needs =
            [ purpose
            , Html.p []
                (if item.kind == "note" then
                    [ NoteRef.link "QUESTION" item.id, text (" " ++ item.text) ]

                 else
                    [ text item.text ]
                )
            , muted (if List.isEmpty item.options then "" else "Options: " ++ String.join " · " item.options)
            , muted (if item.recommended == "" then "" else "Recommended: " ++ item.recommended)
            , muted (if item.last then "Asked several times. Fab won’t wake the chief for it again until you step in." else "")
            , muted item.now
            ]
    in
    case item.kind of
        "watch" ->
            let
                o =
                    Maybe.withDefault (Outcome "done" "" "" [] []) item.outcome

                ( icon, tone ) =
                    case o.reached of
                        "stopped" ->
                            ( Icon.circleStop, Ui.Muted )

                        "handoff" ->
                            ( Icon.gitPullRequest, Ui.Blue )

                        _ ->
                            ( Icon.circleCheck, Ui.Green )
            in
            line icon tone happened
                [ purpose
                , muted (if o.reason == "" then "" else sentence o.reason)
                , muted o.review
                , Ui.when (not (List.isEmpty o.prs)) (div [ class "row" ] (List.map pull o.prs))
                , Ui.when (not (List.isEmpty o.evidence)) (div [ class "row" ] (span [ class "muted" ] [ text "Evidence:" ] :: List.map evidence o.evidence))
                , muted item.now
                ]

        "on" ->
            line Icon.zap Ui.Purple [ text "You switched on Keep going" ] [ muted "The chief looks for work that is already blocked, then carries on." ]

        "question" ->
            line Icon.circleQuestionMark Ui.Orange happened needs

        "note" ->
            line Icon.circleQuestionMark Ui.Orange happened needs

        "error" ->
            line Icon.circleAlert Ui.Red happened needs

        _ ->
            line Icon.bell Ui.Muted [ text item.text ] []


sentence : String -> String
sentence s =
    String.toUpper (String.left 1 s) ++ String.dropLeft 1 s ++ "."


evidence : String -> Html msg
evidence ref =
    if String.startsWith "note:" ref then
        NoteRef.read ref [ class "mono" ] [ text ref ]

    else if String.startsWith "https://" ref then
        a [ class "mono", href ref, target "_blank" ] [ text ref ]

    else
        span [] [ text ref ]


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


period : Clock -> (String -> Html msg) -> (Int -> String) -> Delegation -> List (Html msg)
period clock link turn g =
    div [ class "row muted" ]
        [ text
            ("On "
                ++ When.local clock.zone g.onAt
                ++ (if g.offAt == 0 then " · still on" else " · off " ++ When.local clock.zone g.offAt)
                ++ (if List.isEmpty g.actions then " · nothing decided" else "")
            )
        ]
        :: List.map (decision link turn) (List.reverse g.actions)


decision : (String -> Html msg) -> (Int -> String) -> Delegated -> Html msg
decision link turn x =
    div [ class "row" ]
        (delegated link x.verb x.target x.workstream ++ [ span [] [ text x.reason ], turnLink turn x.turn ])


{-| A write a chief decided itself, by the API's name for it.
-}
delegated : (String -> Html msg) -> String -> String -> String -> List (Html msg)
delegated workstream verb object ws =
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
    , Ui.when (c.watching > 0)
        (span [ class "icon-label", title ("Watching " ++ workstreams c.watching), attribute "aria-label" ("Watching " ++ workstreams c.watching) ]
            [ Ui.icon Icon.eye, text (String.fromInt c.watching) ]
        )
    ]


{-| Under it, why fab started its latest turn. In a link already, so none here.
-}
cause : Conversation -> Html msg
cause c =
    case ( c.automatic, c.cause ) of
        ( True, Just x ) ->
            let
                parts =
                    String.split "/" x.workstream

                -- Its scope matters less than why, and there's little room.
                name =
                    if List.length parts > 2 then List.drop (List.length parts - 1) parts |> String.concat else x.workstream
            in
            span [ class "chat-cause small muted" ]
                [ Ui.when (name /= "") (span [ class "mono", title ("/" ++ x.workstream) ] [ text name ])
                , text
                    ((if name == "" then "" else " · ")
                        ++ stopped x.phase x.label
                        ++ (if x.more > 0 then " · +" ++ String.fromInt x.more ++ " more" else "")
                    )
                ]

        _ ->
            Ui.none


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
