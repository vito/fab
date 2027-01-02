module Needs exposing
    ( Model
    , Msg
    , Out(..)
    , init
    , nextVisit
    , justReady
    , sync
    , syncNotes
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
    , choices
    , labeledChoices
    , readerAnswer
    , inlineAnswer
    , showingAnswer
    , sendingAnswer
    , unsentAnswer
    , answerAccepted
    , failedAnswer
    , confirmedAnswer
    , openQuestion
    , deleteNote
    , cardKey
    , receipts
    , inboxCard
    , chiefPrompt
    , promptKey
    , keepPrompts
    , promptResult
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
import Html exposing (Html, a, button, details, div, input, label, p, pre, span, summary, text, textarea)
import Html.Attributes exposing (attribute, checked, class, classList, disabled, href, name, placeholder, rel, rows, target, title, type_, value)
import Html.Events exposing (onClick, onInput)
import Html.Keyed as Keyed
import Icon
import NoteRef
import NoteView
import Opening
import Prose
import Related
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
    , seen : Dict String { created : String, rev : Int, changed : Bool }
    , abandon : Abandon.Model
    , rules : Dict String RuleBox
    , ready : Dict String String
    , openings : Opening.Store
    , automatic : Dict String Bool -- by question, what he changed the box to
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
    , seen = Dict.empty
    , abandon = Abandon.init
    , rules = Dict.empty
    , ready = Dict.empty
    , openings = Dict.empty
    , automatic = Dict.empty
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
    | EditOpening Question Opening.Store Opening.Change
    | OpenAlways Question Bool
    | OpenPull Question Opening.Store
    | OpenedPull Question (Result Api.Error ())
    | OpenAbandon String (Maybe ( Question, String ))
    | DialogMsg Abandon.Msg
    | AnswerContext Bool Note String
    | AnswerNote Bool Note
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
            promptKey pr


promptKey : Prompt -> String
promptKey pr =
    "p:" ++ pr.ws ++ "/" ++ pr.id


questionKey : Question -> String
questionKey q =
    "q:" ++ q.id ++ "@" ++ String.fromInt q.instance


noteKey : Note -> String
noteKey n =
    revisionKey n.id n.createdAtRaw n.rev


revisionKey : String -> String -> Int -> String
revisionKey id created rev =
    "n:" ++ id ++ "@" ++ created ++ ":" ++ String.fromInt rev


-- Carry only unsent saved-question edits across page boundaries. Keep the
-- identity too: a revision seen on return must not silently pick a default.
nextVisit : Model -> Model
nextVisit model =
    let
        keep id latest acc =
            let
                key = revisionKey id latest.created latest.rev
                pick = Dict.get key model.picks
                context = Dict.get key model.drafts
            in
            if Dict.member key model.sent then
                acc
            else if latest.changed || pick /= Nothing || context /= Nothing then
                { acc
                    | picks = Dict.update key (always pick) acc.picks
                    , drafts = Dict.update key (always context) acc.drafts
                    , seen = Dict.insert id latest acc.seen
                }
            else
                acc
    in
    Dict.foldl keep init model.seen


{-| sync forgets what was sent for cards no longer waiting, so one asked
again (a reopened question) asks afresh.
-}
sync : List Need -> Model -> Model
sync needs model =
    let
        keys =
            Set.fromList (List.map cardKey needs)

        -- The reader may show a question outside this rail's scope.
        -- Its revision-specific pick and send guard still apply.
        keep k _ = String.startsWith "n:" k || Set.member k keys

        question need =
            case need.item of
                NeedNote n -> Just n
                _ -> Nothing
    in
    syncNotes (List.filterMap question needs)
        { model
            | sent = Dict.filter keep model.sent
            , abandon = Abandon.sync needs model.abandon
            , picks = Dict.filter keep model.picks
        }


{-| For a model that holds only prompts: forget everything typed into or
sent from the ones that are gone.
-}
keepPrompts : List Prompt -> Model -> Model
keepPrompts prompts model =
    let
        keys =
            Set.fromList (List.map promptKey prompts)

        keep key _ =
            Set.member key keys
    in
    { model
        | drafts = Dict.filter keep model.drafts
        , notes = Dict.filter keep model.notes
        , sending = Set.intersect keys model.sending
        , sent = Dict.filter keep model.sent
        , errors = Dict.filter keep model.errors
    }


-- A replacement question must not inherit permission to send the default
-- answer. Retain only identities, including when a filter hides the card,
-- so late receipts and a reader refresh obey the same revision boundary.
syncNotes : List Note -> Model -> Model
syncNotes notes model =
    let
        observe n seen =
            if not (openQuestion n) then
                seen
            else
                case Dict.get n.id seen of
                    Just old ->
                        if n.createdAtRaw == old.created && n.rev <= old.rev then
                            seen
                        else
                            Dict.insert n.id { created = n.createdAtRaw, rev = n.rev, changed = True } seen

                    Nothing ->
                        Dict.insert n.id { created = n.createdAtRaw, rev = n.rev, changed = False } seen

        next = { model | seen = List.foldl observe model.seen notes }
    in
    { next | answered = List.filter (\x -> current next x.note) model.answered }


current : Model -> Note -> Bool
current model n =
    case Dict.get n.id model.seen of
        Just latest -> latest.created == n.createdAtRaw && latest.rev == n.rev
        Nothing -> True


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


confirmedAnswer : Msg -> Maybe ( Note, String )
confirmedAnswer msg =
    case msg of
        NoteAnswered n answer (Ok _) -> Just ( n, answer )
        _ -> Nothing


{-| The key of a prompt whose answer came back, and whether it was taken.
-}
promptResult : Msg -> Maybe ( String, Bool )
promptResult msg =
    case msg of
        Answered key _ result -> Just ( key, result == Ok () )
        _ -> Nothing


failedAnswer : Msg -> Maybe String
failedAnswer msg =
    case msg of
        NoteAnswered n _ (Err _) -> Just n.id
        _ -> Nothing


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

        EditOpening q kept what ->
            case q.opening of
                Just draft_ ->
                    let
                        edits =
                            Opening.change draft_ what (Opening.entry q.ws kept model.openings)
                    in
                    ( { model | openings = Dict.insert q.ws edits model.openings }, Opening.keep q.ws edits, [] )

                Nothing ->
                    ( model, Cmd.none, [] )

        OpenAlways q on ->
            let
                set =
                    if Maybe.map .automatic q.opening == Just on then
                        Dict.remove (questionKey q)

                    else
                        Dict.insert (questionKey q) on
            in
            ( { model | automatic = set model.automatic }, Cmd.none, [] )

        OpenPull q kept ->
            case q.opening of
                Just draft_ ->
                    let
                        key =
                            questionKey q

                        ( said, edits ) =
                            Opening.submission draft_ (Opening.entry q.ws kept model.openings)

                        next =
                            sending key "Fab is opening the pull request." model
                    in
                    if String.trim said.title == "" || Dict.member key model.sent then
                        ( model, Cmd.none, [] )

                    else
                        ( { next | openings = Dict.insert q.ws edits model.openings }
                        , Cmd.batch [ Opening.keep q.ws edits, Api.openPull q draft_ said (automaticNow draft_ q model) (OpenedPull q) ]
                        , []
                        )

                Nothing ->
                    ( model, Cmd.none, [] )

        -- The draft has his text now, and the next one asks afresh.
        OpenedPull q (Ok ()) ->
            let
                ( next, _, outs ) =
                    update (Answered (questionKey q) "" (Ok ())) model
            in
            ( { next | openings = Dict.insert q.ws Dict.empty next.openings, automatic = Dict.remove (questionKey q) next.automatic }, Opening.keep q.ws Dict.empty, outs )

        -- The draft may have changed: show what it is now.
        OpenedPull q (Err e) ->
            let
                ( next, cmd, _ ) =
                    update (Answered (questionKey q) "" (Err e)) model
            in
            ( next, cmd, [ Reload ] )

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

        AnswerContext explicit n context ->
            -- Freeze the current choice (including no choice) on first
            -- edit. Only an untouched card may use its surface's default.
            let
                key = noteKey n
                pick = (selection explicit model n).pick
            in
            ( { model | drafts = Dict.insert key context model.drafts, picks = Dict.update key (always pick) model.picks }
            , Cmd.none
            , []
            )

        AnswerNote explicit n ->
            let
                answer = (selection explicit model n).answer
            in
            if not (openQuestion n && current model n) || String.trim answer == "" || Dict.member (noteKey n) model.sent then
                ( model, Cmd.none, [] )

            else
                ( sending (noteKey n) answer model, Api.answerNote n answer (NoteAnswered n answer), [] )

        AnswerPrompt pr answer what ->
            let
                key =
                    promptKey pr

                -- Enter reaches here even where the button is disabled.
                blank =
                    case answer of
                        Api.AnswerSecret s ->
                            s == ""

                        Api.AnswerChoice c ->
                            c.id == "" && c.other == ""

                        _ ->
                            False
            in
            if blank || Dict.member key model.sent then
                ( model, Cmd.none, [] )

            else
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
                , answered =
                    if current model n then
                        { note = n, answer = answer, outcome = outcome } :: List.filter (\x -> x.note.id /= n.id) model.answered
                    else
                        model.answered
                , ready = if current model n then List.foldl (\id -> Dict.insert id n.id) model.ready outcome.ready else model.ready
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
view : Clock -> { showWs : Bool, stale : Bool, openings : Opening.Store } -> List Need -> Model -> Html Msg
view clock { showWs, stale, openings } needs model =
    let
        answeredKeys =
            Set.fromList (List.map (.note >> noteKey) model.answered)

        waiting =
            List.filter
                (\nd ->
                    case nd.item of
                        NeedNote n ->
                            not (Set.member (noteKey n) answeredKeys)

                        _ ->
                            True
                )
                needs

        ( urgent, other ) =
            List.partition .urgent waiting

        cards entries =
            Keyed.node "div" [ class "needs" ]
                (List.map (\nd -> ( cardKey nd, viewNeed clock showWs openings model nd )) entries)
    in
    div [ class "question-sections" ]
        [ Ui.when (not (List.isEmpty model.answered)) (receipts model)
        , Ui.section { icon = Icon.inbox, title = "Needs you", count = Just (List.length urgent), aside = [] }
            [ if List.isEmpty urgent && stale then
                div [ class "hint" ] [ text "No urgent items at the last successful refresh." ]
              else if List.isEmpty urgent then
                div [ class "all-clear" ] [ Ui.icon Icon.sparkles, span [] [ text "Nothing needs you here." ] ]
              else
                cards urgent
            ]
        , Ui.when (not (List.isEmpty other))
            (Ui.section { icon = Icon.messageCircle, title = "Open questions", count = Just (List.length other), aside = [] }
                [ cards other ])
        ]


viewNeed : Clock -> Bool -> Opening.Store -> Model -> Need -> Html Msg
viewNeed clock showWs openings model nd =
    case nd.item of
        NeedQuestion q ->
            questionCard clock showWs openings model nd q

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
                , case ( nd.item, nd.blocks ) of
                    ( NeedNote _, path :: _ ) -> NoteRef.read path [ class "mono" ] [ text path ]
                    ( _, path :: _ ) -> a [ href (Api.scopeHref path) ] [ text path ]
                    _ -> Ui.none
                , if nd.waiting > 1 then
                    case nd.item of
                        NeedNote n -> NoteRef.read n.id [] [ text (" · " ++ String.fromInt nd.waiting ++ " waiting →") ]
                        _ -> span [ class "muted" ] [ text (" +" ++ String.fromInt (nd.waiting - 1) ++ " more") ]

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
        "changed" -> option == "abandon"
        "pr-closed" -> List.member option [ "b", "abandon" ]
        "unlinked" -> List.member option [ "c", "abandon" ]
        "gate-cap" ->
            let
                letters =
                    List.indexedMap (\i o -> ( String.toLower o, String.fromChar (Char.fromCode (97 + i)) )) q.options
                        |> List.filter (\( o, _ ) -> List.member o [ "abandon", "stop" ])
                        |> List.map Tuple.second
            in
            List.member option ("abandon" :: "stop" :: letters)
        _ -> False


{-| A parked review can also end by turning Gate off, which isn't an answer:
link to the editor on the workstream's page.
-}
changeStages : Question -> Html msg
changeStages q =
    Ui.when (List.member q.kind [ "gate-cap", "gate-incomplete" ])
        (a [ class "link-btn change-stages", href (Api.wsHref q.ws ++ "?stages=edit") ] [ text "Change stages…" ])


{-| Opening a pull request takes a form, and only the owner's.
-}
openingControls : Opening.Store -> Model -> Question -> Html Msg
openingControls kept model q =
    let
        key =
            questionKey q

        busy =
            Set.member key model.sending
    in
    case ( q.opening, Dict.get key model.sent ) of
        ( _, Just what ) ->
            if busy then
                form kept model q True

            else
                sentView what

        ( Nothing, _ ) ->
            p [ class "hint" ] [ text "Fab has no draft to open here any more. Steer the workstream to go on." ]

        _ ->
            Ui.when (not (Abandon.finished q.ws model.abandon)) (form kept model q False)


{-| What the box shows, and so what a submit saves: the setting as it is now,
unless he changed it here.
-}
automaticNow : Api.Opening -> Question -> Model -> Bool
automaticNow draft_ q model =
    Dict.get (questionKey q) model.automatic |> Maybe.withDefault draft_.automatic


form : Opening.Store -> Model -> Question -> Bool -> Html Msg
form kept model q busy =
    case q.opening of
        Just draft_ ->
            Opening.form { change = EditOpening q kept, open = OpenPull q kept, busy = busy, automatic = automaticNow draft_ q model, always = OpenAlways q } q.ws draft_ (Opening.entry q.ws kept model.openings)

        Nothing ->
            Ui.none


questionCard : Clock -> Bool -> Opening.Store -> Model -> Need -> Question -> Html Msg
questionCard clock showWs openings model nd q =
        let
            key =
                questionKey q

            busy =
                Set.member key model.sending
        in
        div [ class "need", classList [ ( "need-design", q.design ) ], attribute "data-q" q.id, Html.Attributes.id ("answer-" ++ q.id), Html.Attributes.tabindex -1 ]
            [ head clock
                (kindLabel Icon.circleQuestionMark "Question" Orange)
                [ wsLink showWs q.ws, Ui.when (q.design && q.kind /= "opening") (Ui.pill Purple [] [ text "design" ]) ]
                q.askedAt
            , if q.kind == "opening" then Opening.heading q.text else p [ class "need-text" ] [ text q.text ]
            , holds nd
            , if q.kind == "opening" then
                openingControls openings model q

              else
                questionControls model q
                    (div [ class "need-actions" ]
                        -- These options authorize something. Words can't.
                        (if List.member q.kind [ "dispatch-lost", "changed" ] then
                            [ optionButtons key q.options "" (AnswerQuestion q) busy ]

                         else
                            [ optionButtons key q.options q.recommended (\o -> AnswerQuestion q (withNote o (draft key model))) busy
                            , freeText key "Or answer in your own words…" model (AnswerQuestion q)
                            , changeStages q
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


otherLabel : List String -> String
otherLabel options =
    if List.member "Other" options then "Write my own answer" else "Other"


choices : String -> List String -> String -> Maybe String -> (String -> msg) -> Html msg -> msg -> Bool -> Html msg
choices =
    labeledChoices "Send answer"


labeledChoices : String -> String -> List String -> String -> Maybe String -> (String -> msg) -> Html msg -> msg -> Bool -> Html msg
labeledChoices caption group options recommended pick select context send unavailable =
    let
        radio option =
            label []
                [ input [ type_ "radio", name group, value option, checked (pick == Just option), onClick (select option) ] []
                , span [ class "choice-copy" ]
                    [ span [] [ text (if option == "" then otherLabel options else option) ]
                    , Ui.when (option /= "" && option == recommended) (Ui.pill Green [] [ text "Recommended" ])
                    ]
                ]
    in
    div [ class "need-actions" ]
        [ Ui.when (options /= []) (div [ class "inbox-choices" ] (List.map radio options))
        , context
        , div [ class "row" ]
            [ Ui.btn "primary" [ onClick send, disabled unavailable ] [ text caption, Ui.icon Icon.arrowRight ] ]
        ]


answerText : (String -> Msg) -> String -> String -> String -> Html Msg
answerText edit key context hint =
    textarea
        [ class "input", rows 2, value context, onInput edit, attribute "aria-label" "Answer"
        , attribute "data-answer-key" key, placeholder hint
        ] []


openQuestion : Note -> Bool
openQuestion n =
    n.kind == "QUESTION" && List.member n.status [ "OPEN", "BLOCKED" ]


-- Read the final choice from the model at Send, even if the previous
-- animation frame still shows an earlier selection.
selection : Bool -> Model -> Note -> { pick : Maybe String, context : String, answer : String }
selection explicit model n =
    let
        key = noteKey n
        context = draft key model
        changed = Dict.get n.id model.seen |> Maybe.map .changed |> Maybe.withDefault False
        pick =
            -- Conversation cards may be recovering from an unconfirmed
            -- save. Never substitute a recommendation for an earlier choice.
            if changed || explicit || Dict.member key model.drafts then
                Dict.get key model.picks
            else
                Just (Dict.get key model.picks |> Maybe.withDefault (if n.options == [] then "" else n.recommended))

        answer =
            case pick of
                Just option ->
                    if option == "" then String.trim context else withNote option context

                Nothing ->
                    if n.options == [] then String.trim context else ""
    in
    { pick = pick, context = context, answer = answer }


noteControls : String -> Bool -> Model -> Note -> Html Msg
noteControls surface explicit model n =
    let
        key = noteKey n
        changed = Dict.get n.id model.seen |> Maybe.map .changed |> Maybe.withDefault False
        { pick, context, answer } = selection explicit model n
        options = if List.isEmpty n.options then [] else n.options ++ [ "" ]
        hint =
            case pick of
                Nothing -> if options == [] then "Write your answer…" else "Select an answer above…"
                Just "" -> "Write your answer…"
                Just _ -> "Add context (optional)…"

        field = answerText (AnswerContext explicit n) key context hint
    in
    Keyed.node "div" []
        [ ( "change"
          , Ui.when (current model n && changed && pick == Nothing)
                (div [ class "need-warn", attribute "role" "alert" ]
                    [ text (if options == [] then "Question changed. Review it before answering." else "Question changed. Review it and select an answer again.") ])
          )
        , ( key
          , if not (current model n) then
                div [ class "need-warn", attribute "role" "alert" ] [ text "A newer revision is available. Refresh before answering." ]
            else if Dict.member key model.sent then
                Ui.none
            else
                labeledChoices (if surface == "chat:" then "Answer" else "Send answer")
                    (surface ++ key) options n.recommended pick (Pick key) field (AnswerNote explicit n) (String.trim answer == "")
          )
        , ( "status", status key model )
        ]


readerAnswer : Bool -> Bool -> Model -> Note -> Html Msg
readerAnswer =
    answerView "reader:"


-- Continue an explicit Save answer only with the exact accepted question.
-- Use the same in-flight key, retry fields, revision guard and receipts as
-- a direct answer. Never replace a choice already made in the reader.
answerAccepted : Note -> String -> String -> Model -> Maybe ( Model, Cmd Msg )
answerAccepted n pick context model =
    let
        key = noteKey n
        synced = syncNotes [ n ] model
        prepared =
            { synced | drafts = Dict.insert key context synced.drafts, picks = Dict.insert key pick synced.picks }
        ( next, cmd, _ ) = update (AnswerNote True n) prepared
    in
    if Dict.member key model.drafts || Dict.member key model.picks || Dict.member key model.sent || not (Set.member key next.sending) then
        Nothing
    else
        Just ( next, cmd )


sendingAnswer : Model -> Note -> Maybe ( String, String )
sendingAnswer model n =
    if Set.member (noteKey n) model.sending then
        Dict.get (noteKey n) model.sent |> Maybe.map (Tuple.pair n.createdAtRaw)
    else
        Nothing


-- An answer that is only on this page so far: a choice or text, even for a
-- revision since replaced, or one on its way.
unsentAnswer : Model -> Note -> Bool
unsentAnswer model n =
    let
        held key value =
            String.startsWith ("n:" ++ n.id ++ "@" ++ n.createdAtRaw ++ ":") key
                && not (Dict.member key model.sent) && String.trim value /= ""
    in
    Set.member (noteKey n) model.sending
        || List.any (Dict.filter held >> Dict.isEmpty >> not) [ model.picks, model.drafts ]


showingAnswer : Model -> Note -> Bool
showingAnswer model n =
    Set.member (noteKey n) model.sending || List.any (\x -> noteKey x.note == noteKey n) model.answered


inlineAnswer : Bool -> Bool -> Model -> Note -> Html Msg
inlineAnswer editing questionVisible model n =
    let
        -- A new revision needs its own choice. Keep any unsent text on
        -- screen for copying, never silently target the new question.
        stale key _ =
            String.startsWith ("n:" ++ n.id ++ "@" ++ n.createdAtRaw ++ ":") key
                && key /= noteKey n && not (Dict.member key model.sent)

        saved =
            Dict.union model.drafts model.picks
                |> Dict.filter stale
                |> Dict.keys
                |> List.map (\key -> String.trim (withNote (Dict.get key model.picks |> Maybe.withDefault "") (draft key model)))
                |> List.filter ((/=) "")
    in
    div []
        [ Ui.when (saved /= [])
            (div [ class "need-warn" ]
                (text "Question changed. Your earlier text was not applied to this revision:" :: List.map Ui.textLines saved))
        , case List.filter (\x -> questionVisible && noteKey x.note == noteKey n) model.answered of
            receipt :: _ ->
                div []
                    [ div [ class "answer-quote" ] [ Ui.textLines receipt.answer ]
                    , receiptView editing True receipt
                    ]

            [] -> answerView "chat:" True editing model n
        ]


answerView : String -> Bool -> Bool -> Model -> Note -> Html Msg
answerView surface explicit editing model n =
    let
        matches x =
            noteKey x.note == noteKey n ||
                (n.id == x.note.id && n.createdAtRaw == x.note.createdAtRaw && n.rev == x.note.rev + 1 && n.kind == "DECISION")
    in
    case List.filter matches model.answered of
        receipt :: _ -> receiptView editing (n.kind == "DECISION") receipt
        [] -> if openQuestion n then noteControls surface explicit model n else Ui.none


-- Factory answers are actions, not suggestions. An unknown first line
-- can run a default action (e.g. rerun the gate).
inboxCard : { shared | clock : Clock, openings : Opening.Store } -> Html Msg -> String -> Need -> Model -> Html Msg
inboxCard { clock, openings } phaseIcon phase nd model =
    let
        key = cardKey nd

        controls q =
            let
                pick = Dict.get key model.picks |> Maybe.withDefault ""
                guidance =
                    List.head q.options == Just pick
                        && (q.kind == "gate-cap" || (q.kind == "failed" && String.startsWith "build failed:" q.text))
                context = if guidance then draft key model else ""
                answer = if List.member pick q.options then withNote pick context else ""
            in
            choices key q.options q.recommended (Just pick) (Pick key)
                (Ui.when guidance (answerText (Draft key) key context "Guidance for the builder (optional)…"))
                (AnswerQuestion q answer) (String.trim answer == "" || Set.member key model.sending)

        card attrs question body extra =
            div (class "need inbox-question" :: Html.Attributes.id ("answer-" ++ nd.id) :: Html.Attributes.tabindex -1 :: attrs)
                ([ head clock (span [ class "inbox-tag" ] [ phaseIcon, text (if nd.ws == "" then "Question" else phase) ])
                    [ span [ class "mono", title nd.id ] [ text (orDefault nd.id nd.ws) ]
                    , Ui.when (question.design && question.kind /= "opening") (Ui.pill Purple [] [ text "design" ])
                    ] nd.at
                 , div [ class "need-text" ] [ body ]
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
            if q.kind == "opening" then
                card [ attribute "data-q" q.id ] q (Opening.heading q.text) [ openingControls openings model q ]

            else
                card [ attribute "data-q" q.id ] q (text q.text) [ questionControls model q (div [] [ controls q, changeStages q ]) ]

        NeedNote n ->
            questionShell True clock n (NoteRef.pair n.kind n.id)
                [ Ui.when (nd.idle /= []) (Ui.pill Orange [] [ Ui.icon Icon.clock, text ("Agent waiting · " ++ String.join ", " nd.idle) ])
                , noteControls "" False model n
                ]


{-| viewNoteCard is a QUESTION note's card outside Needs-you (Notes).
-}
viewNoteCard : Clock -> Model -> Note -> Html Msg
viewNoteCard clock model n =
    case List.filter (\x -> noteKey x.note == noteKey n) model.answered of
        _ :: _ ->
            Ui.none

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
    questionShell False clock n (NoteRef.link n.kind n.id)
        [ Maybe.map holds nd |> Maybe.withDefault Ui.none
        , noteControls "" False model n
        , div [ class "need-foot" ]
            [ NoteView.inspect n.id
            , Ui.when (n.scope /= "") (a [ class "need-where", href (Api.scopeHref n.scope) ] [ text ("In " ++ n.scope) ])
            , deleteNote n
            ]
        ]


deleteNote : Note -> Html Msg
deleteNote n =
    button [ type_ "button", class "link-btn danger", onClick (DeleteNote n.id), attribute "aria-label" "Delete note…", title "delete this note: a preview first" ] [ Ui.icon Icon.trash2 ]


questionNote : Clock -> Note -> Html msg -> List (Html msg) -> Html msg
questionNote =
    questionShell False


questionShell : Bool -> Clock -> Note -> Html msg -> List (Html msg) -> Html msg
questionShell inbox clock n location controls =
    div [ class "need", classList [ ( "need-design", n.design ), ( "inbox-question", inbox ) ], attribute "data-note" n.id, Html.Attributes.id ("answer-" ++ n.id), Html.Attributes.tabindex -1 ]
        (div [ class "need-head" ]
            [ location
            , span [ class "note-meta" ]
                [ Ui.when n.design (Ui.pill Purple [ title "yours to decide" ] [ text "design" ])
                , Ui.when n.blocking (Ui.pill Red [ title "its scope's work waits on the answer" ] [ text "blocking" ])
                , Ui.timeAgo clock n.createdAt
                ]
            ]
            :: div [ class "need-text" ] [ Prose.markdown n.text ]
            :: Images.gallery n.images
            :: controls
        )


answeredLabel : Html msg
answeredLabel =
    span [ class "need-kind tone-green" ] [ Ui.icon Icon.circleCheck, text "Answered" ]


viewAnswered : AnsweredNote -> Html Msg
viewAnswered =
    receiptView False False


receiptView : Bool -> Bool -> AnsweredNote -> Html Msg
receiptView editing compact x =
    let
        o =
            x.outcome

        others =
            List.filter (\u -> not (List.member u o.ready)) o.unblocked

        links attrs hrefOf ids =
            List.intersperse (text ", ") (List.map (\id -> a (href (hrefOf id) :: class "mono" :: attrs) [ text id ]) ids)

        line i label ids attrs hrefOf =
            if List.isEmpty ids then
                Ui.none

            else
                div [ class "outcome" ] (Ui.icon i :: span [ class "muted" ] [ text label ] :: links attrs hrefOf ids)
    in
    div [ class "need need-done", attribute "data-answered" x.note.id ]
        [ div [ class "need-head" ]
            [ Ui.when (not compact) (NoteRef.link "DECISION" x.note.id)
            , answeredLabel
            , span [ class "grow" ] []
            , button [ type_ "button", class "link-btn", onClick (Dismiss x.note.id), title "dismiss" ] [ Ui.icon Icon.x ]
            ]
        , Ui.when (not compact) (div [ class "need-text muted" ] [ (if editing then Prose.prose True (Related.index []) else Prose.markdown) x.note.text ])
        , Ui.when (not compact) (Images.gallery x.note.images)
        , Ui.when (not compact) (div [ class "answer-quote" ] [ text x.answer ])
        , line Icon.navigation "Steer queued for " o.steered (Related.protect editing) Api.wsHref
        , Ui.when (o.ready /= []) (div [ class "outcome" ] (Ui.icon Icon.rocket :: text "Ready to start: " :: List.map (NoteRef.link "TASK") o.ready))
        , line Icon.zap "Unblocked: " others [] Api.readHref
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


requesterView : Bool -> Maybe Api.Cloud -> Prompt -> Html Msg
requesterView chief links pr =
    let
        r =
            pr.requester

        who =
            if chief then
                -- Its transcript is the conversation itself.
                span [] [ Ui.icon Icon.bot, text (orDefault "the chief" r.agentName) ]

            else if r.agentHandle /= "" then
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
    promptView clock [ wsLink showWs pr.ws ] [ requesterView False links pr, holds nd ] True model pr


{-| A prompt of the chief in its own conversation: no workstream, no Cloud
link, and no rule to write, since its approvals last for the turn only.
-}
chiefPrompt : Clock -> Model -> Prompt -> Html Msg
chiefPrompt clock model pr =
    promptView clock [] [ requesterView True Nothing pr ] False model pr


promptView : Clock -> List (Html Msg) -> List (Html Msg) -> Bool -> Model -> Prompt -> Html Msg
promptView clock tags origin rules model pr =
    let
        key =
            promptKey pr

        busy =
            Set.member key model.sending

        controls =
            case Dict.get key model.sent of
                Just what ->
                    -- Not a receipt until the session took it.
                    Ui.when (not busy) (sentView what)

                Nothing ->
                    promptControls key busy rules model pr
    in
    div [ class "need", classList [ ( "need-danger", pr.danger ) ], attribute "data-prompt" pr.id, attribute "data-type" pr.type_ ]
        ([ head clock (promptKind pr) tags pr.createdAt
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
         ]
            ++ origin
            ++ [ controls, status key model ]
        )


promptControls : String -> Bool -> Bool -> Model -> Prompt -> Html Msg
promptControls key busy rules model pr =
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
                    rules && not pr.danger && pr.requester.module_ /= "" && List.member "session" pr.decisions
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
