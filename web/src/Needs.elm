module Needs exposing
    ( Model
    , Msg
    , Out(..)
    , init
    , justReady
    , sync
    , update
    , view
    , viewNoteCard
    , questionNote
    , answeredLabel
    , background
    , dialogOpen
    , dismissAbandon
    , openAbandon
    , dialog
    , optionButtons
    , cardKey
    , receipts
    , inboxCard
    , homeWaitingOn
    , waitingOn
    )

{-| Needs-you cards: the factory's questions, agents' QUESTION notes, and
prompts waiting in workstream sessions, as GET /v1/needs ranks them.

What you type lives in the model, so a live reload never loses it. A card
you answered says so until the next reload drops it; an answered note card
stays (with where the answer went) until you dismiss it.

-}

import Abandon
import Images
import Api exposing (Need, NeedItem(..), Note, Prompt, Question)
import Delete
import Dict exposing (Dict)
import Json.Encode as E
import Html exposing (Html, a, button, div, input, label, p, pre, span, text, textarea)
import Html.Attributes exposing (attribute, checked, class, classList, disabled, href, name, placeholder, rel, rows, target, title, type_, value)
import Html.Events exposing (onClick, onInput)
import Html.Keyed as Keyed
import Icon
import Set exposing (Set)
import Ui exposing (Tone(..))
import When exposing (Clock)


type alias Model =
    { drafts : Dict String String
    , picks : Dict String String
    , notes : Dict String String
    , sending : Set String
    , sent : Dict String String
    , errors : Dict String String
    , answered : List AnsweredNote
    , abandon : Abandon.Model
    , rules : Dict String RuleBox
    , ready : Dict String String
    }


{-| Answered is a note answered here: where the answer went.
-}
type alias AnsweredNote =
    { note : Note
    , answer : String
    , outcome : Api.NoteAnswered
    }


type alias RuleBox =
    { scope : String
    , preview : Maybe Api.AlwaysAllowed
    }


init : Model
init =
    { drafts = Dict.empty
    , picks = Dict.empty
    , notes = Dict.empty
    , sending = Set.empty
    , sent = Dict.empty
    , errors = Dict.empty
    , answered = []
    , abandon = Abandon.init
    , rules = Dict.empty
    , ready = Dict.empty
    }


{-| justReady are the TASKs an answer given here made ready: id → the
question it answered.
-}
justReady : Model -> Dict String String
justReady =
    .ready


type Msg
    = Draft String String
    | Pick String String
    | NoteDraft String String
    | AnswerQuestion Question String
    | OpenAbandon String (Maybe ( Question, String ))
    | DialogMsg Abandon.Msg
    | AnswerNote Note String
    | AnswerPrompt Prompt Api.PromptAnswer String
    | Answered String String (Result Api.Error ())
    | NoteAnswered Note String (Result Api.Error Api.NoteAnswered)
    | Dismiss String
    | ToggleRule Prompt
    | RuleScope Prompt String
    | RulePreview String (Result Api.Error Api.AlwaysAllowed)
    | SaveRule Prompt
    | RuleSaved String (Result Api.Error Api.AlwaysAllowed)
    | OpenAgent String String
    | DeleteNote String


{-| Out is what a page does about a card: reload (an answer went), show an
agent's transcript, or open the deletion dialog for a note.
-}
type Out
    = Reload
    | ShowAgent String String
    | Delete String String


cardKey : Need -> String
cardKey nd =
    case nd.item of
        NeedQuestion q ->
            questionKey q

        NeedNote n ->
            noteKey n

        NeedPrompt _ pr ->
            "p:" ++ pr.ws ++ "/" ++ pr.id


questionKey : Question -> String
questionKey q =
    "q:" ++ q.id ++ "@" ++ String.fromInt q.instance


noteKey : Note -> String
noteKey n =
    "n:" ++ n.id ++ "@" ++ n.createdAtRaw ++ ":" ++ String.fromInt n.rev


{-| sync forgets what was sent for cards no longer waiting, so one asked
again (a reopened question) asks afresh.
-}
sync : List Need -> Model -> Model
sync needs model =
    let
        keys =
            Set.fromList (List.map cardKey needs)

        supersedes receipt need =
            case need.item of
                NeedNote n ->
                    -- Deleting and recreating a path restarts its revisions.
                    n.id == receipt.note.id && (n.createdAtRaw /= receipt.note.createdAtRaw || n.rev > receipt.note.rev)

                _ ->
                    False
    in
    { model
        | sent = Dict.filter (\k _ -> Set.member k keys) model.sent
        , answered = List.filter (\receipt -> not (List.any (supersedes receipt) needs)) model.answered
        , abandon = Abandon.sync needs model.abandon
        , picks = Dict.filter (\k _ -> Set.member k keys) model.picks
    }


draft : String -> Model -> String
draft key model =
    Dict.get key model.drafts |> Maybe.withDefault ""


sending : String -> String -> Model -> Model
sending key what model =
    { model | sending = Set.insert key model.sending, errors = Dict.remove key model.errors, sent = Dict.insert key what model.sent }


{-| withNote is an option's answer: the option, and on the lines after it
what you wrote, as a note on your choice.
-}
withNote : String -> String -> String
withNote option note =
    if String.trim note == "" then
        option

    else
        option ++ "\n\n" ++ String.trim note


background : Delete.Model -> Model -> Html.Attribute msg
background deletion model =
    Html.Attributes.property "inert" (E.bool (dialogOpen deletion model))


dialogOpen : Delete.Model -> Model -> Bool
dialogOpen deletion model =
    Delete.isOpen deletion || Abandon.active model.abandon /= Nothing


dismissAbandon : Model -> Model
dismissAbandon model =
    { model | abandon = Abandon.dismiss model.abandon }


openAbandon : String -> Msg
openAbandon ws =
    OpenAbandon ws Nothing


dialog : Model -> Html Msg
dialog model =
    Html.map DialogMsg (Abandon.view model.abandon)


update : Msg -> Model -> ( Model, Cmd Msg, List Out )
update msg model =
    case msg of
        Draft key s ->
            ( { model | drafts = Dict.insert key s model.drafts }, Cmd.none, [] )

        Pick key option ->
            ( { model | picks = Dict.insert key option model.picks }, Cmd.none, [] )

        NoteDraft key s ->
            ( { model | notes = Dict.insert key s model.notes }, Cmd.none, [] )

        AnswerQuestion q answer ->
            let
                key =
                    questionKey q
            in
            if String.trim answer == "" then
                ( model, Cmd.none, [] )

            else if retires q answer then
                update (OpenAbandon q.ws (Just ( q, answer ))) model

            else
                ( sending key answer model, Api.answerQuestion q answer (Answered key answer), [] )

        OpenAbandon ws reply ->
            let
                ( abandon, cmd ) =
                    Abandon.open { ws = ws, reply = reply } model.abandon
            in
            ( { model | abandon = abandon }, Cmd.map DialogMsg cmd, [] )

        DialogMsg action ->
            let
                ( abandon, cmd, reload ) =
                    Abandon.update action model.abandon
            in
            ( { model | abandon = abandon }, Cmd.map DialogMsg cmd, if reload then [ Reload ] else [] )

        AnswerNote n answer ->
            if String.trim answer == "" then
                ( model, Cmd.none, [] )

            else
                ( sending (noteKey n) answer model, Api.answerNote n answer (NoteAnswered n answer), [] )

        AnswerPrompt pr answer what ->
            let
                key =
                    "p:" ++ pr.ws ++ "/" ++ pr.id
            in
            ( sending key what model, Api.answerPrompt pr answer (Answered key what), [] )

        Answered key _ (Ok ()) ->
            ( { model
                | sending = Set.remove key model.sending
                , drafts = Dict.remove key model.drafts
                , notes = Dict.remove key model.notes
                , rules = Dict.remove key model.rules
              }
            , Cmd.none
            , [ Reload ]
            )

        Answered key _ (Err e) ->
            ( { model | sending = Set.remove key model.sending, sent = Dict.remove key model.sent, errors = Dict.insert key e.message model.errors }, Cmd.none, [] )

        NoteAnswered n answer (Ok outcome) ->
            let
                key =
                    noteKey n
            in
            ( { model
                | sending = Set.remove key model.sending
                , drafts = Dict.remove key model.drafts
                , answered = { note = n, answer = answer, outcome = outcome } :: List.filter (\x -> x.note.id /= n.id) model.answered
                , ready = List.foldl (\id -> Dict.insert id n.id) model.ready outcome.ready
              }
            , Cmd.none
            , [ Reload ]
            )

        NoteAnswered n _ (Err e) ->
            let
                key =
                    noteKey n
            in
            ( { model | sending = Set.remove key model.sending, sent = Dict.remove key model.sent, errors = Dict.insert key e.message model.errors }, Cmd.none, [] )

        Dismiss id ->
            ( { model | answered = List.filter (\x -> x.note.id /= id) model.answered }, Cmd.none, [] )

        ToggleRule pr ->
            let
                key =
                    "p:" ++ pr.ws ++ "/" ++ pr.id
            in
            if Dict.member key model.rules then
                ( { model | rules = Dict.remove key model.rules }, Cmd.none, [] )

            else
                ( { model | rules = Dict.insert key { scope = "", preview = Nothing } model.rules }
                , Api.alwaysAllow pr "" False (RulePreview key)
                , []
                )

        RuleScope pr scope ->
            let
                key =
                    "p:" ++ pr.ws ++ "/" ++ pr.id
            in
            ( { model | rules = Dict.insert key { scope = scope, preview = Nothing } model.rules }
            , Api.alwaysAllow pr scope False (RulePreview key)
            , []
            )

        RulePreview key (Ok d) ->
            ( { model | rules = Dict.update key (Maybe.map (\_ -> { scope = d.scope, preview = Just d })) model.rules }, Cmd.none, [] )

        RulePreview key (Err e) ->
            ( { model | rules = Dict.remove key model.rules, errors = Dict.insert key e.message model.errors }, Cmd.none, [] )

        SaveRule pr ->
            let
                key =
                    "p:" ++ pr.ws ++ "/" ++ pr.id

                scope =
                    Dict.get key model.rules |> Maybe.map .scope |> Maybe.withDefault ""
            in
            ( sending key "a rule in fab.toml" model, Api.alwaysAllow pr scope True (RuleSaved key), [] )

        RuleSaved key (Ok d) ->
            ( { model
                | sending = Set.remove key model.sending
                , rules = Dict.remove key model.rules
                , sent =
                    Dict.insert key
                        (if d.error == "" then
                            "rule “" ++ d.ruleName ++ "” saved; allowed for the session"

                         else
                            "rule “" ++ d.ruleName ++ "” saved, but: " ++ d.error
                        )
                        model.sent
              }
            , Cmd.none
            , [ Reload ]
            )

        RuleSaved key (Err e) ->
            ( { model | sending = Set.remove key model.sending, sent = Dict.remove key model.sent, errors = Dict.insert key e.message model.errors }, Cmd.none, [] )

        OpenAgent ws handle ->
            ( model, Cmd.none, [ ShowAgent ws handle ] )

        DeleteNote id ->
            ( model, Cmd.none, [ Delete "note" id ] )



-- VIEW


{-| Both sections share answer state so changing urgency isn't a new card.
-}
view : Clock -> Bool -> List Need -> Model -> Html Msg
view clock showWs needs model =
    let
        answeredIds =
            Set.fromList (List.map (.note >> .id) model.answered)

        waiting =
            List.filter
                (\nd ->
                    case nd.item of
                        NeedNote n ->
                            not (Set.member n.id answeredIds)

                        _ ->
                            True
                )
                needs

        ( urgent, other ) =
            List.partition .urgent waiting

        cards entries =
            Keyed.node "div" [ class "needs" ]
                (List.map (\nd -> ( cardKey nd, viewNeed clock showWs model nd )) entries)
    in
    div [ class "question-sections" ]
        [ Ui.when (not (List.isEmpty model.answered)) (receipts model)
        , Ui.section { icon = Icon.inbox, title = "Needs you", count = Just (List.length urgent), aside = [] }
            [ if List.isEmpty urgent then
                div [ class "all-clear" ] [ Ui.icon Icon.sparkles, span [] [ text "Nothing needs you here." ] ]
              else
                cards urgent
            ]
        , Ui.when (not (List.isEmpty other))
            (Ui.section { icon = Icon.messageCircle, title = "Open questions", count = Just (List.length other), aside = [] }
                [ cards other ])
        ]


viewNeed : Clock -> Bool -> Model -> Need -> Html Msg
viewNeed clock showWs model nd =
    case nd.item of
        NeedQuestion q ->
            questionCard clock showWs model nd q

        NeedNote n ->
            noteCard clock model (Just nd) n

        NeedPrompt links pr ->
            promptCard clock showWs model nd links pr


{-| head is a card's first line: what it is, where, and when.
-}
head : Clock -> Html msg -> List (Html msg) -> Int -> Html msg
head clock kind tags at =
    div [ class "need-head" ]
        (kind :: tags ++ [ span [ class "grow" ] [], Ui.timeAgo clock at ])


kindLabel : Icon.Icon -> String -> Tone -> Html msg
kindLabel i s tone =
    span [ class "need-kind", class (toneName tone) ] [ Ui.icon i, text s ]


toneName : Tone -> String
toneName t =
    case t of
        Red ->
            "tone-red"

        Orange ->
            "tone-orange"

        Yellow ->
            "tone-yellow"

        Green ->
            "tone-green"

        Cyan ->
            "tone-cyan"

        Blue ->
            "tone-blue"

        Purple ->
            "tone-purple"

        Muted ->
            "tone-muted"


wsLink : Bool -> String -> Html msg
wsLink show ws =
    if show && ws /= "" then
        a [ class "need-where", href (Api.wsHref ws), title ws ] [ text ws ]

    else
        Ui.none


{-| holds says what answering it unblocks.
-}
holds : Need -> Html msg
holds nd =
    if List.isEmpty nd.blocks then
        Ui.none

    else
        div [ class "need-holds" ]
            [ Ui.icon Icon.layers
            , span [ title (String.join ", " nd.blocks) ]
                [ text "Holds up "
                , a [ href (Api.scopeHref (List.head nd.blocks |> Maybe.withDefault "")) ] [ text (List.head nd.blocks |> Maybe.withDefault "") ]
                , if nd.waiting > 1 then
                    span [ class "muted" ] [ text (" +" ++ String.fromInt (nd.waiting - 1) ++ " more") ]

                  else
                    Ui.none
                ]
            , if List.isEmpty nd.idle then
                Ui.none

              else
                Ui.pill Orange [ title ("an agent sits idle, waiting, in " ++ String.join ", " nd.idle) ] [ Ui.icon Icon.clock, text "agent waiting" ]
            ]


status : String -> Model -> Html msg
status key model =
    case ( Set.member key model.sending, Dict.get key model.errors ) of
        ( True, _ ) ->
            div [ class "need-status" ] [ Ui.spinner, text "Sending…" ]

        ( _, Just e ) ->
            div [ class "need-status need-error" ] [ Ui.icon Icon.circleAlert, text e ]

        _ ->
            Ui.none


sentView : String -> Html msg
sentView what =
    div [ class "need-sent" ] [ Ui.icon Icon.check, span [] [ text what ] ]


optionButtons : String -> List String -> String -> (String -> msg) -> Bool -> Html msg
optionButtons key options recommended answer busy =
    div [ class "options" ]
        (List.map
            (\o ->
                Ui.btn
                    (if o == recommended then
                        "primary"

                     else
                        ""
                    )
                    [ onClick (answer o), disabled busy, title (if o == recommended then "recommended" else "") ]
                    [ if o == recommended then
                        Ui.icon Icon.sparkles

                      else
                        Ui.none
                    , text o
                    ]
            )
            options
        )


freeText : String -> String -> Model -> (String -> Msg) -> Html Msg
freeText key hint model send =
    let
        v =
            draft key model
    in
    div [ class "reply" ]
        [ input
            [ class "input"
            , placeholder hint
            , attribute "data-answer-key" key
            , value v
            , onInput (Draft key)
            , Ui.onEnter (send v)
            , attribute "aria-label" hint
            ]
            []
        , button [ type_ "button", class "reply-send", onClick (send v), disabled (String.trim v == ""), title "Send" ] [ Ui.icon Icon.cornerDownLeft ]
        ]


retires : Question -> String -> Bool
retires q answer =
    let
        option = String.trim answer |> String.lines |> List.head |> Maybe.withDefault "" |> String.trim |> String.toLower
    in
    case q.kind of
        "failed" -> List.member option [ "b", "abandon" ]
        "dispatch-lost" -> option == "abandon"
        "pr-closed" -> List.member option [ "c", "abandon" ]
        "gate-cap" -> List.member option [ "c", "stop" ]
        _ -> False


questionCard : Clock -> Bool -> Model -> Need -> Question -> Html Msg
questionCard clock showWs model nd q =
    let
        key =
            questionKey q

        busy =
            Set.member key model.sending
    in
    div [ class "need", classList [ ( "need-design", q.design ) ], attribute "data-q" q.id, Html.Attributes.id ("answer-" ++ q.id), Html.Attributes.tabindex -1 ]
        [ head clock
            (kindLabel Icon.circleQuestionMark "Question" Orange)
            [ wsLink showWs q.ws, Ui.when q.design (Ui.pill Purple [] [ text "design" ]) ]
            q.askedAt
        , p [ class "need-text" ] [ text q.text ]
        , holds nd
        , questionControls model q
            (div [ class "need-actions" ]
                (if q.kind == "dispatch-lost" then
                    [ optionButtons key q.options "" (AnswerQuestion q) busy ]

                 else
                    [ optionButtons key q.options q.recommended (\o -> AnswerQuestion q (withNote o (draft key model))) busy
                    , freeText key "Or answer in your own words…" model (AnswerQuestion q)
                    ]
                )
            )
        , status key model
        ]


questionControls : Model -> Question -> Html Msg -> Html Msg
questionControls model q controls =
    let
        key = questionKey q
        busy = Set.member key model.sending
    in
    case Dict.get key model.sent of
        Just what ->
            sentView ("You answered “" ++ what ++ "”")

        Nothing ->
            if busy || Abandon.finished q.ws model.abandon then
                Ui.none

            else
                controls


receipts : Model -> Html Msg
receipts model =
    div [] (List.map viewAnswered model.answered)


{-| The Inbox separates choosing from sending. Keep the same answer
messages, previews, prompt safeguards and receipts as the smaller cards.
-}
inboxCard : Clock -> Html Msg -> String -> Need -> Model -> Html Msg
inboxCard clock phaseIcon phase nd model =
    let
        key = cardKey nd

        controls question send =
            let
                options = question.options
                -- Factory answers are actions, not suggestions. An unknown
                -- first line can run a default action (e.g. rerun the gate).
                free =
                    case nd.item of
                        NeedNote _ -> True
                        _ -> False

                pick = Dict.get key model.picks |> Maybe.withDefault (if free then question.recommended else "")

                guidance =
                    case nd.item of
                        NeedQuestion q ->
                            List.head options == Just pick
                                && (q.kind == "gate-cap" || (q.kind == "failed" && String.startsWith "build failed:" q.text))

                        _ -> False

                context = if free || guidance then draft key model else ""
                answer =
                    if List.member pick options then withNote pick context
                    else if free then String.trim context
                    else ""
                radio option =
                    label []
                        [ input [ type_ "radio", name key, checked (pick == option), onClick (Pick key option) ] []
                        , text (if option == "" then "Other" else option)
                        , Ui.when (option /= "" && option == question.recommended) (Ui.pill Green [] [ text "Recommended" ])
                        ]
            in
            div [ class "need-actions" ]
                [ Ui.when (not (List.isEmpty options)) (div [ class "inbox-choices" ] (List.map radio (if free then options ++ [ "" ] else options)))
                , Ui.when (free || guidance)
                    (textarea
                        [ class "input", rows 2, value context, onInput (Draft key), attribute "aria-label" "Answer"
                        , placeholder (if guidance then "Guidance for the builder (optional)…" else if pick == "" then "Write your answer…" else "Add context, or select Other to write a different answer…")
                        ] []
                    )
                , div [ class "row" ]
                    [ Ui.btn "primary" [ onClick (send answer), disabled (String.trim answer == "" || Set.member key model.sending) ] [ text "Send answer", Ui.icon Icon.arrowRight ] ]
                ]

        card attrs question extra =
            let
                lines = String.lines (String.trim question.text)
            in
            div (class "need inbox-question" :: Html.Attributes.id ("answer-" ++ nd.id) :: Html.Attributes.tabindex -1 :: attrs)
                ([ head clock (span [ class "inbox-tag" ] [ phaseIcon, text (if nd.ws == "" then "Question" else phase) ])
                    [ span [ class "mono", title nd.id ] [ text (orDefault nd.id nd.ws) ]
                    , Ui.when question.design (Ui.pill Purple [] [ text "design" ])
                    ] nd.at
                 , Html.h2 [ class "need-text" ] [ text (List.head lines |> Maybe.withDefault "") ]
                 , Ui.textLines (String.trim (String.join "\n" (List.drop 1 lines)))
                 , Ui.when (nd.waiting > 0)
                    (div [ class "need-holds", title (String.join ", " nd.blocks) ]
                        [ Ui.icon Icon.zap, Html.strong [] [ text ("Unblocks " ++ String.fromInt nd.waiting) ]
                        , Ui.when (not (List.isEmpty nd.idle)) (span [ title (String.join ", " nd.idle) ] [ text "· Agent waiting" ])
                        , case nd.blocks of
                            first :: _ -> a [ href (Api.scopeHref first) ] [ text first ]
                            [] -> Ui.none
                        ]
                    )
                 ] ++ extra ++ [ status key model ])
    in
    case nd.item of
        NeedPrompt links pr ->
            promptCard clock True model nd links pr

        NeedQuestion q ->
            card [ attribute "data-q" q.id ] q [ questionControls model q (controls q (AnswerQuestion q)) ]

        NeedNote n ->
            card [ attribute "data-note" n.id ] n
                [ Images.gallery n.images
                , if Dict.member key model.sent then Ui.none else controls n (AnswerNote n)
                , div [ class "need-foot" ]
                    [ a [ class "mono", href (Api.readHref n.id) ] [ text (n.id ++ " · Read note") ]
                    , Ui.when n.blocking (Ui.pill Red [] [ text "blocking" ])
                    , span [ class "grow" ] []
                    , button [ type_ "button", class "link-btn", onClick (DeleteNote n.id), title "delete this note: a preview first" ] [ Ui.icon Icon.trash2 ]
                    ]
                ]


{-| viewNoteCard is a QUESTION note's card outside Needs-you (Memory).
-}
viewNoteCard : Clock -> Model -> Note -> Html Msg
viewNoteCard clock model n =
    case List.filter (\x -> x.note.id == n.id) model.answered of
        x :: _ ->
            viewAnswered x

        [] ->
            noteCard clock model Nothing n


{-| Jump directly to the answer controls on this page. Use native fragment
navigation rather than routing through the application again.
-}
waitingOn : Api.Workstream -> Html msg
waitingOn =
    waitingLinks [ Html.Attributes.target "_self" ] ""


homeWaitingOn : Api.Workstream -> Html msg
homeWaitingOn =
    waitingLinks [] "/"


waitingLinks : List (Html.Attribute msg) -> String -> Api.Workstream -> Html msg
waitingLinks attrs root w =
    let
        link q =
            a (href (root ++ "#answer-" ++ q) :: title ("Answer " ++ q) :: attrs)
                [ text (String.dropLeft (String.length w.id + 1) q) ]
    in
    Ui.when (not (List.isEmpty w.waitingOn))
        (div [ class "waiting-on" ]
            (Ui.pill Orange [] [ Ui.icon Icon.clock, text "waiting on you" ] :: List.map link w.waitingOn)
        )


noteCard : Clock -> Model -> Maybe Need -> Note -> Html Msg
noteCard clock model nd n =
    let
        key =
            noteKey n

        busy =
            Set.member key model.sending
    in
    questionNote clock n
        (a [ class "need-where", href (Api.scopeHref n.scope), title ("asked in " ++ n.scope) ] [ text n.scope ])
        [ Maybe.map holds nd |> Maybe.withDefault Ui.none
        , div [ class "need-actions" ]
            [ optionButtons key n.options n.recommended (\o -> AnswerNote n (withNote o (draft key model))) busy
            , freeText key "Or answer in your own words…" model (AnswerNote n)
            ]
        , status key model
        , div [ class "need-foot" ]
            [ a [ class "mono", title n.id, href (Api.readHref n.id) ] [ text (lastSeg n.id ++ " · Read note") ]
            , span [ class "grow" ] []
            , button [ type_ "button", class "link-btn", onClick (DeleteNote n.id), title "delete this note: a preview first" ] [ Ui.icon Icon.trash2 ]
            ]
        ]


questionNote : Clock -> Note -> Html msg -> List (Html msg) -> Html msg
questionNote clock n location controls =
    div [ class "need", classList [ ( "need-design", n.design ) ], attribute "data-note" n.id, Html.Attributes.id ("answer-" ++ n.id), Html.Attributes.tabindex -1 ]
        (head clock
            (kindLabel Icon.messageCircle "Question" Orange)
            [ Ui.when (n.scope /= "") location
            , Ui.when n.design (Ui.pill Purple [ title "yours to decide" ] [ text "design" ])
            , Ui.when n.blocking (Ui.pill Red [ title "its scope's work waits on the answer" ] [ text "blocking" ])
            ]
            n.createdAt
            :: p [ class "need-text" ] [ text n.text ]
            :: Images.gallery n.images
            :: controls
        )


lastSeg : String -> String
lastSeg id =
    String.split "/" id |> List.reverse |> List.head |> Maybe.withDefault id


answeredLabel : Html msg
answeredLabel =
    span [ class "need-kind tone-green" ] [ Ui.icon Icon.circleCheck, text "Answered" ]


viewAnswered : AnsweredNote -> Html Msg
viewAnswered x =
    let
        o =
            x.outcome

        others =
            List.filter (\u -> not (List.member u o.ready)) o.unblocked

        links hrefOf ids =
            List.intersperse (text ", ") (List.map (\id -> a [ href (hrefOf id), class "mono" ] [ text id ]) ids)

        line i label ids hrefOf =
            if List.isEmpty ids then
                Ui.none

            else
                div [ class "outcome" ] (Ui.icon i :: span [ class "muted" ] [ text label ] :: links hrefOf ids)
    in
    div [ class "need need-done", attribute "data-answered" x.note.id ]
        [ div [ class "need-head" ]
            [ answeredLabel
            , span [ class "grow" ] []
            , button [ type_ "button", class "link-btn", onClick (Dismiss x.note.id), title "dismiss" ] [ Ui.icon Icon.x ]
            ]
        , p [ class "need-text muted" ] [ text x.note.text ]
        , Images.gallery x.note.images
        , div [ class "answer-quote" ] [ text x.answer ]
        , line Icon.navigation "Steered into " o.steered Api.wsHref
        , line Icon.rocket "Ready to start: " o.ready Api.scopeHref
        , line Icon.zap "Unblocked: " others Api.scopeHref
        , if List.isEmpty o.sentTo then
            Ui.none

          else
            div [ class "outcome" ] [ Ui.icon Icon.send, span [ class "muted" ] [ text "Sent to " ], text (String.join ", " (List.map Api.short o.sentTo)) ]
        ]



-- PROMPTS


decisionLabel : String -> String
decisionLabel d =
    case d of
        "deny" ->
            "Deny"

        "once" ->
            "Allow once"

        "session" ->
            "Allow for session"

        "forever" ->
            "Always allow"

        _ ->
            d


promptKind : Prompt -> Html msg
promptKind pr =
    case pr.type_ of
        "approval" ->
            if pr.danger then
                kindLabel Icon.shieldAlert (orDefault "approval" pr.kind) Red

            else
                kindLabel Icon.shieldCheck (orDefault "approval" pr.kind) Yellow

        "secret" ->
            kindLabel Icon.keyRound "Secret" Orange

        "choice" ->
            kindLabel Icon.listTodo "Choice" Orange

        "boolean" ->
            kindLabel Icon.circleQuestionMark "Yes or no" Orange

        _ ->
            kindLabel Icon.messageSquareText "Prompt" Orange


orDefault : String -> String -> String
orDefault d s =
    if s == "" then
        d

    else
        s


requesterView : Maybe Api.Cloud -> Prompt -> Html Msg
requesterView links pr =
    let
        r =
            pr.requester

        who =
            if r.agentHandle /= "" then
                button [ type_ "button", class "link-btn", onClick (OpenAgent pr.ws r.agentHandle), title ("its transcript: " ++ r.agentHandle) ]
                    [ Ui.icon Icon.bot, text (orDefault (Api.short r.agentHandle) r.agentName) ]

            else
                span [] [ Ui.icon Icon.terminal, text "the session" ]

        parts =
            List.filter ((/=) "") [ r.module_, r.function ]

        inspect =
            case Api.conversationUrl links pr.traceId pr.spanId of
                Just link ->
                    a [ class "link-btn", href link.url, target "_blank", rel "noopener noreferrer", title "Inspect the request in Dagger Cloud" ]
                        [ Ui.icon Icon.cloud, text (if link.anchored then "View call" else "View trace") ]

                Nothing ->
                    Ui.none
    in
    div [ class "requester" ]
        ([ who ] ++ List.map (\s -> span [ class "mono faint", title r.moduleRef ] [ text s ]) parts ++ [ inspect ])


promptCard : Clock -> Bool -> Model -> Need -> Maybe Api.Cloud -> Prompt -> Html Msg
promptCard clock showWs model nd links pr =
    let
        key =
            "p:" ++ pr.ws ++ "/" ++ pr.id

        busy =
            Set.member key model.sending

        controls =
            case Dict.get key model.sent of
                Just what ->
                    sentView what

                Nothing ->
                    promptControls key busy model pr
    in
    div [ class "need", classList [ ( "need-danger", pr.danger ) ], attribute "data-prompt" pr.id, attribute "data-type" pr.type_ ]
        [ head clock (promptKind pr) [ wsLink showWs pr.ws ] pr.createdAt
        , if pr.type_ == "approval" then
            let
                q =
                    orDefault pr.message pr.question

                -- "Push to <subject>?": the verb, then the subject on its own.
                lead =
                    if pr.subject /= "" && String.contains pr.subject q then
                        String.split pr.subject q |> List.head |> Maybe.withDefault q |> String.trim

                    else
                        q
            in
            div []
                [ p [ class "need-text" ] [ text (orDefault q lead) ]
                , Ui.when (pr.subject /= "") (div [ class "subject mono" ] [ text pr.subject ])
                , Ui.when pr.danger (div [ class "need-warn" ] [ Ui.icon Icon.triangleAlert, text "Destructive: fab never offers to remember this." ])
                ]

          else
            div []
                [ Ui.when (pr.title /= "") (p [ class "need-title" ] [ text pr.title ])
                , p [ class "need-text" ] [ text pr.message ]
                ]
        , requesterView links pr
        , holds nd
        , controls
        , status key model
        ]


promptControls : String -> Bool -> Model -> Prompt -> Html Msg
promptControls key busy model pr =
    case pr.type_ of
        "boolean" ->
            div [ class "options" ]
                [ Ui.btn (if pr.boolDefault == Just True then "primary" else "") [ onClick (AnswerPrompt pr (Api.AnswerBool True) "Yes"), disabled busy ] [ Ui.icon Icon.check, text "Yes" ]
                , Ui.btn (if pr.boolDefault == Just False then "primary" else "") [ onClick (AnswerPrompt pr (Api.AnswerBool False) "No"), disabled busy ] [ Ui.icon Icon.x, text "No" ]
                ]

        "string" ->
            let
                v =
                    Dict.get key model.drafts |> Maybe.withDefault pr.stringDefault

                send =
                    AnswerPrompt pr (Api.AnswerString v) ("You answered “" ++ v ++ "”")
            in
            div [ class "reply" ]
                [ if pr.multiline then
                    textarea [ class "input", rows 3, value v, onInput (Draft key), attribute "aria-label" "answer" ] []

                  else
                    input [ class "input", value v, onInput (Draft key), Ui.onEnter send, placeholder "Write…", attribute "aria-label" "answer" ] []
                , button [ type_ "button", class "reply-send", onClick send, disabled busy, title "Send" ] [ Ui.icon Icon.send ]
                ]

        "secret" ->
            let
                v =
                    draft key model

                send =
                    AnswerPrompt pr (Api.AnswerSecret v) "Sent, not kept"
            in
            div []
                [ div [ class "reply" ]
                    [ if pr.multiline then
                        textarea [ class "input mono secret", rows 3, value v, onInput (Draft key), attribute "aria-label" "secret", attribute "autocomplete" "off", attribute "spellcheck" "false" ] []

                      else
                        input [ class "input", type_ "password", value v, onInput (Draft key), Ui.onEnter send, placeholder "Secret…", attribute "autocomplete" "new-password", attribute "aria-label" "secret" ] []
                    , button [ type_ "button", class "reply-send", onClick send, disabled (busy || v == ""), title "Send" ] [ Ui.icon Icon.send ]
                    ]
                , div [ class "hint" ] [ Ui.icon Icon.lock, text "Goes to the session only; fab never stores or logs it." ]
                ]

        "choice" ->
            let
                c =
                    pr.choice

                notes =
                    Dict.get key model.notes |> Maybe.withDefault ""

                other =
                    draft key model

                pick id what =
                    AnswerPrompt pr (Api.AnswerChoice { id = id, other = "", notes = String.trim notes }) what
            in
            div [ class "choice" ]
                [ div [ class "choice-list" ]
                    (List.map
                        (\o ->
                            button
                                [ type_ "button"
                                , class "choice-item"
                                , classList [ ( "recommended", o.id == c.recommended ) ]
                                , onClick (pick o.id (orDefault o.id o.label))
                                , disabled busy
                                ]
                                [ span [ class "choice-label" ]
                                    [ text (orDefault o.id o.label)
                                    , Ui.when (o.id == c.recommended) (Ui.pill Purple [] [ Ui.icon Icon.sparkles, text "recommended" ])
                                    , Ui.when (o.id == c.default && o.id /= c.recommended) (Ui.pill Muted [] [ text "default" ])
                                    ]
                                , Ui.when (o.description /= "") (span [ class "choice-desc" ] [ text o.description ])
                                ]
                        )
                        c.choices
                    )
                , Ui.when c.allowOther
                    (div [ class "reply" ]
                        [ input [ class "input", value other, onInput (Draft key), placeholder "Something else…", attribute "aria-label" "other answer", Ui.onEnter (AnswerPrompt pr (Api.AnswerChoice { id = "", other = String.trim other, notes = String.trim notes }) other) ] []
                        , button [ type_ "button", class "reply-send", disabled (busy || String.trim other == ""), onClick (AnswerPrompt pr (Api.AnswerChoice { id = "", other = String.trim other, notes = String.trim notes }) other), title "Answer" ] [ Ui.icon Icon.cornerDownLeft ]
                        ]
                    )
                , Ui.when c.allowNotes
                    (input [ class "input input-quiet", value notes, onInput (NoteDraft key), placeholder "Notes for the agent (optional)", attribute "aria-label" "notes" ] [])
                ]

        "approval" ->
            let
                ruleable =
                    not pr.danger && pr.requester.module_ /= "" && List.member "session" pr.decisions
            in
            div []
                [ div [ class "options" ]
                    (List.map
                        (\d ->
                            Ui.btn
                                (if d == "deny" then
                                    "ghost"

                                 else if pr.danger then
                                    "danger"

                                 else if d == "session" then
                                    "primary"

                                 else
                                    ""
                                )
                                [ onClick (AnswerPrompt pr (Api.AnswerApproval d) (decisionLabel d))
                                , disabled busy
                                , attribute "data-decision" d
                                , title
                                    (if d == "forever" then
                                        "fab remembers this grant and allows the same request by this module in every session from now on"

                                     else
                                        ""
                                    )
                                ]
                                [ text (decisionLabel d) ]
                        )
                        pr.decisions
                    )
                , Ui.when ruleable (ruleBox key busy model pr)
                ]

        other ->
            div [ class "hint" ] [ text ("fab can't answer a " ++ other ++ " prompt.") ]


{-| How "Always allow this" may scope its rule, beyond the kind and subject
(RuleScopes in rules.go).
-}
ruleScopes : Prompt -> List ( String, String )
ruleScopes pr =
    let
        r =
            pr.requester
    in
    List.filterMap identity
        [ if r.moduleRef /= "" then
            Just ( "source", "module " ++ r.module_ ++ " from its source, any version" )

          else
            Nothing
        , if r.function /= "" then
            Just ( "function", "… and only its function " ++ r.function )

          else
            Nothing
        , if r.moduleRef /= "" then
            Just ( "moduleRef", "… and only this exact version of it" )

          else
            Nothing
        , Just ( "name", "any module named " ++ r.module_ ++ ", from any source" )
        ]


ruleBox : String -> Bool -> Model -> Prompt -> Html Msg
ruleBox key busy model pr =
    case Dict.get key model.rules of
        Nothing ->
            button [ type_ "button", class "link-btn always", onClick (ToggleRule pr), attribute "data-always-allow" "" ]
                [ Ui.icon Icon.wandSparkles, text "Always allow requests like this…" ]

        Just box ->
            div [ class "rulebox" ]
                [ div [ class "rulebox-head" ]
                    [ Ui.icon Icon.wandSparkles
                    , text "Write a rule, and allow this for the session"
                    , span [ class "grow" ] []
                    , button [ type_ "button", class "link-btn", onClick (ToggleRule pr), title "cancel" ] [ Ui.icon Icon.x ]
                    ]
                , div [ class "radios" ]
                    (List.map
                        (\( s, l ) ->
                            label [ class "radio" ]
                                [ input [ type_ "radio", name ("scope-" ++ key), checked (s == box.scope), onClick (RuleScope pr s) ] []
                                , text l
                                ]
                        )
                        (ruleScopes pr)
                    )
                , case box.preview of
                    Just d ->
                        div []
                            [ div [ class "hint" ] [ text "Appends to ", Ui.mono (orDefault "fab.toml" d.path), text ":" ]
                            , pre [ class "code" ] [ text d.toml ]
                            , div [ class "options" ]
                                [ Ui.btn "primary" [ onClick (SaveRule pr), disabled busy, attribute "data-save-rule" "" ] [ Ui.icon Icon.check, text "Save rule and allow" ] ]
                            ]

                    Nothing ->
                        Ui.loading
                ]
