module ProposalView exposing (Config, panel, reference, state, stateView)

{-| The panel beside a conversation: what it proposes, as a list, and the one
that is open. Everything here is one of the messages of Proposals; what an
answer needs comes from the page.
-}

import Api exposing (Note, Operation(..), Proposal, revisesText)
import Delete
import Dict exposing (Dict)
import Html exposing (Html, a, div, span, strong, text)
import Html.Attributes exposing (attribute, checked, class, classList, disabled, href, id, rows, selected, tabindex, title, type_)
import Html.Events exposing (onCheck, onClick, onInput)
import Html.Keyed as Keyed
import Html.Lazy as Lazy
import Icon
import Images
import Json.Encode as E
import NoteIndex
import NoteReader
import NoteRef
import Prose
import Proposals as P exposing (Compared, Model, Msg(..), Outcome(..), Pane(..), Start(..), Version(..))
import Related
import Ui
import When exposing (Clock)


{-| What the page adds. state is what each comes to, as the conversation says
it too. answer is the form for a question that can be answered
as it is accepted, with what saving it for later sends and whether it can.
-}
type alias Config msg =
    { send : Msg -> msg
    , close : msg
    , clock : Clock
    , state : Proposal -> String
    , watches : Bool -> Bool -> Html msg -> Html msg -- opened, alone, and the close button
    , watching : Bool
    , answer : Proposal -> Maybe { form : Html msg, later : msg, ready : Bool }
    , extra : Proposal -> Html msg
    , unsaved : Bool
    }


panel : Config msg -> Model -> List Proposal -> Html msg
panel config m proposals =
    let
        rows =
            P.rows m proposals

        closer =
            Ui.btn "ghost"
                [ class "btn-sm btn-icon", onClick config.close, attribute "aria-label" "Close panel"
                , title "Close. The button in the conversation brings it back."
                ]
                [ Ui.icon Icon.x ]
    in
    if List.isEmpty rows then
        Html.aside [ id "review-panel", tabindex -1, class "review only", attribute "aria-label" "Watching" ] [ config.watches True True closer ]

    else
        Html.aside
            [ id "review-panel", tabindex -1, class "review", classList [ ( "folded", m.folded ), ( "on-note", m.pane == NotePane ) ], attribute "aria-label" "Proposals" ]
            [ div [ class "review-list" ]
                [ Ui.when config.watching (config.watches m.watching False closer)
                , Html.map config.send (listHead m proposals) |> withCloser config closer
                , Ui.when (not m.folded) (Html.map config.send (list config.state m proposals rows))
                , Html.map config.send (bulkFoot m proposals)
                ]
            , case P.current m proposals of
                Just p ->
                    -- Never let the DOM reuse one proposal's focused form or
                    -- buttons for another.
                    Keyed.node "div" [ class "review-note" ] [ ( P.target p.slot, note config m proposals (P.withReceipt m p) ) ]

                Nothing ->
                    Ui.none
            ]


withCloser : Config msg -> Html msg -> Html msg -> Html msg
withCloser config closer head =
    div [ class "review-head" ] [ head, Ui.when (not config.watching) closer ]



-- THE LIST


listHead : Model -> List Proposal -> Html Msg
listHead m proposals =
    let
        n =
            List.length (P.pending proposals)

        { all, picked } =
            P.bulk m proposals

        some =
            List.length picked

        label =
            if n > 0 then Ui.plural n "proposal" else String.fromInt (List.length (P.rows m proposals)) ++ " reviewed"
    in
    div [ class "review-tools" ]
        [ Html.button
            [ type_ "button", class "review-fold", onClick Fold, attribute "aria-expanded" (yes (not m.folded))
            , title (if m.folded then "Show the list" else "Fold the list, for more room to read")
            ]
            [ Ui.icon Icon.chevronDown, Html.h2 [] [ text label ] ]
        , span [ class "grow" ] []
        , Ui.when (m.run == Nothing && not (List.isEmpty all))
            (Html.label [ class "review-all" ]
                [ Html.input
                    [ type_ "checkbox", checked (some == List.length all), onCheck SelectAll
                    , Html.Attributes.property "indeterminate" (E.bool (some > 0 && some < List.length all))
                    ]
                    []
                , text (if some == 0 then "Select all " ++ String.fromInt (List.length all) else String.fromInt some ++ " of " ++ String.fromInt (List.length all) ++ " selected")
                ]
            )
        ]


{-| Neighbours under one parent share its heading, in the chief's order.
-}
runs : (a -> String) -> List a -> List ( String, List a )
runs parent =
    List.foldr
        (\x groups ->
            case groups of
                ( path, xs ) :: rest ->
                    if path == parent x then ( path, x :: xs ) :: rest else ( parent x, [ x ] ) :: groups

                [] ->
                    [ ( parent x, [ x ] ) ]
        )
        []


list : (Proposal -> String) -> Model -> List Proposal -> List Proposal -> Html Msg
list said m proposals shown =
    let
        group ( path, ps ) =
            ( "in-" ++ (List.head ps |> Maybe.map (.slot >> String.fromInt) |> Maybe.withDefault "")
            , div [ class "review-group" ] [ text (scope path) ]
            )
                :: List.map (\p -> ( String.fromInt p.slot, row (said p) m proposals (P.withReceipt m p) )) ps
    in
    Keyed.node "div" [ class "review-rows" ] (List.concatMap group (runs parentOf shown))


parentOf : Proposal -> String
parentOf =
    Api.proposalPath >> NoteIndex.parent


scope : String -> String
scope path =
    if path == "" then "/" else "/" ++ path ++ "/"


leaf : String -> String
leaf path =
    String.split "/" path |> List.reverse |> List.head |> Maybe.withDefault path


row : String -> Model -> List Proposal -> Proposal -> Html Msg
row said m proposals p =
    let
        path =
            Api.proposalPath p

        outcome =
            P.outcomeOf m p

        waits =
            if p.state == "pending" then P.unmet proposals p else []

        pickable =
            p.state == "pending" && P.separate m p == "" && not (P.busySlot m p) && outcome /= Just Checking

        ( tone, why ) =
            case ( outcome, p.state ) of
                ( Just (Refused message _), "pending" ) ->
                    ( "refused", message )

                ( Just (Held slots), "pending" ) ->
                    ( "waiting", "Waits for " ++ names (List.filter (\x -> List.member x.slot slots) proposals) )

                ( Just Checking, "pending" ) ->
                    ( "waiting", "No reply. Checking whether it was accepted…" )

                _ ->
                    ( "", "" )
    in
    div [ class "review-row", class tone, classList [ ( "on", m.open == Just p.slot ), ( "read", Dict.member p.slot m.shown || p.seen == p.version ) ], attribute "data-slot" (String.fromInt p.slot) ]
        [ if pickable then
            Html.input [ type_ "checkbox", checked (P.ticked m p), onCheck (Select p.slot), attribute "aria-label" ("Select /" ++ path) ] []

          else
            span [ class "review-nobox" ] []
        , Html.button
            [ type_ "button", class "review-open", onClick (Open p.slot True), attribute "aria-current" (if m.open == Just p.slot then "true" else "false") ]
            (mark p (leaf path)
                :: span [ class "grow" ] []
                :: (case outcome of
                        Just (Refused _ _) ->
                            if p.state == "pending" then [ bad "Not accepted" ] else rowState said m p waits

                        Just (Held _) ->
                            if p.state == "pending" then [ quiet "Held back" ] else rowState said m p waits

                        Just Checking ->
                            if p.state == "pending" then [ quiet "Checking" ] else rowState said m p waits

                        _ ->
                            rowState said m p waits
                   )
            )
        , Ui.when (why /= "") (div [ class "review-why" ] [ text why ])
        ]


names : List Proposal -> String
names =
    List.map (Api.proposalPath >> leaf) >> String.join ", "


rowState : String -> Model -> Proposal -> List Proposal -> List (Html msg)
rowState said m p waits =
    [ Ui.when (said /= "") (stateView said)
    , tag m p
    , Ui.when (not (List.isEmpty waits))
        (span [ class "review-waits", title ("Waits for " ++ names waits), attribute "aria-label" ("Waits for " ++ names waits) ]
            [ Ui.icon Icon.link2, text (String.fromInt (List.length waits)) ]
        )
    ]


{-| What there is to say of it right now, in a word. Nothing if it's simply
waiting.
-}
state : Model -> Proposal -> String
state m original =
    let
        p =
            P.withReceipt m original
    in
    if Dict.member p.slot m.edits then
        "Unsaved edits"

    else
        case ( p.state, Dict.get p.slot m.starts |> Maybe.map Tuple.second ) of
            ( _, Just (Failed _) ) ->
                "Check start"

            ( _, Just Unconfirmed ) ->
                "Check acceptance"

            ( "accepted", _ ) ->
                "Accepted"

            ( "sent", _ ) ->
                "Sent"

            ( "withdrawn", _ ) ->
                "Withdrawn"

            ( "pending", _ ) ->
                case P.updated m p of
                    Just True ->
                        "Rewritten"

                    Just False ->
                        "Updated"

                    Nothing ->
                        if P.busySlot m p then "Saving…" else ""

            _ ->
                "Dismissed"


stateView : String -> Html msg
stateView word =
    if word == "" then
        quiet "Proposed"

    else if List.member word [ "Accepted", "Sent" ] then
        span [ class "review-ok" ] [ Ui.icon Icon.check, text word ]

    else if List.member word [ "Rewritten", "Updated", "Unanswered" ] then
        span [ class "review-new" ] [ text word ]

    else if List.member word [ "Unsaved edits", "Check start", "Check acceptance" ] then
        bad word

    else
        quiet word


tag : Model -> Proposal -> Html msg
tag _ p =
    case kindWord p of
        "" ->
            Ui.none

        word ->
            span [ class "tag" ] [ text word ]


kindWord : Proposal -> String
kindWord p =
    case p.operation of
        MoveNote to _ _ ->
            if NoteIndex.parent p.note.id == NoteIndex.parent to then "Rename" else "Move"

        DeleteNoteProposal ->
            "Delete"

        SteerWorkstream _ ->
            "Steer"

        Draft ->
            if not (List.isEmpty p.suggested) then
                "Duplicate?"

            else
                Maybe.map (\base -> "Revision of r" ++ String.fromInt base.rev) p.base |> Maybe.withDefault ""


mark : Proposal -> String -> Html msg
mark p label =
    case p.operation of
        SteerWorkstream s ->
            span [ class "note-ref mono", title ("Steer /" ++ s.workstream) ] [ Ui.icon Icon.send, span [ class "note-path" ] [ text label ] ]

        _ ->
            span [ class "note-ref mono", title (p.note.kind ++ " /" ++ p.note.id) ] [ NoteRef.mark p.note.kind, span [ class "note-path" ] [ text label ] ]


bad : String -> Html msg
bad s =
    span [ class "review-bad" ] [ text s ]


quiet : String -> Html msg
quiet s =
    span [ class "review-quiet" ] [ text s ]


yes : Bool -> String
yes on =
    if on then "true" else "false"


{-| In the conversation, where it was proposed. What it says is its state now.
-}
reference : (Int -> msg) -> Maybe Int -> (Int -> Html msg) -> String -> List Proposal -> Html msg
reference open on said verb proposals =
    let
        one p =
            Html.button
                [ type_ "button", class "chat-ref", classList [ ( "on", on == Just p.slot ) ], attribute "data-ref" (Api.proposalPath p), onClick (open p.slot) ]
                [ mark p (leaf (Api.proposalPath p))
                , span [ class "grow" ] []
                , Ui.when (kindWord p /= "") (quiet (kindWord p))
                , said p.slot
                ]

        group ( path, ps ) =
            div [ class "review-group" ] [ text (verb ++ " in " ++ scope path) ] :: List.map one ps
    in
    div [ class "chat-refs" ] (List.concatMap group (runs parentOf proposals))



-- SEVERAL AT ONCE


bulkFoot : Model -> List Proposal -> Html Msg
bulkFoot m proposals =
    let
        { all, picked, missing, apart, changed } =
            P.bulk m proposals

        n =
            List.length picked

        questions =
            List.length (List.filter (\p -> p.note.kind == "QUESTION" && p.operation == Draft && p.base == Nothing) picked)

        moves =
            List.length (List.filter (\p -> p.operation /= Draft) picked)

        consequences =
            List.filter ((/=) "")
                [ if questions == 0 then "" else Ui.plural questions "question" ++ (if questions == 1 then " is" else " are") ++ " saved for later, unanswered."
                , if moves == 0 then "" else Ui.plural moves "note" ++ (if moves == 1 then " moves." else " move.")
                , if n > 1 then "Accepted in the order they depend on each other." else ""
                , "Nothing starts."
                ]

        ( addable, blocked ) =
            List.partition (\p -> P.separate m p == "") missing

        link p =
            Html.button [ type_ "button", class "link-btn mono", onClick (Open p.slot True) ] [ text (leaf (Api.proposalPath p)) ]

        needs =
            Ui.when (not (List.isEmpty missing))
                (div [ class "review-needs" ]
                    [ Ui.icon Icon.link2
                    , span []
                        (text ((if n == 1 then "This waits for " else "Some of these wait for "))
                            :: List.intersperse (text ", ") (List.map link missing)
                            ++ [ text (if List.isEmpty blocked then ", not selected." else ". Decide " ++ names blocked ++ " first: it needs its own decision.") ]
                        )
                    , Ui.when (List.isEmpty blocked)
                        (Ui.btn "" [ class "btn-sm", onClick (SelectAlso (List.map .slot addable)) ] [ text (if List.length addable == 1 then "Select it too" else "Select them too") ])
                    ]
                )

        again =
            m.run /= Nothing

        since =
            Ui.when (not (List.isEmpty changed))
                (div [ class "review-needs", attribute "role" "status" ]
                    [ Ui.icon Icon.refreshCw
                    , span []
                        (List.intersperse (text ", ") (List.map link changed)
                            ++ [ text
                                    (if List.length changed == 1 then
                                        " changed after you selected it. Read it, then select it again."

                                     else
                                        " changed after you selected them. Read them, then select them again."
                                    )
                               ]
                        )
                    ]
                )
    in
    case P.run m of
        Just run ->
            if not run.done then
                div [ class "review-bulk", attribute "role" "status" ]
                    [ div [ class "row" ] [ Ui.spinner, text ("Accepting… " ++ String.fromInt run.accepted ++ " done") ] ]

            else
                div [ class "review-bulk" ]
                    [ since
                    , needs
                    , div [ class "review-says", attribute "role" "status" ]
                        [ strong [] [ text (String.fromInt run.accepted ++ " accepted.") ]
                        , text
                            (String.concat
                                [ part run.refused " needs another look." " need another look."
                                , part run.held " waits for another." " wait for another."
                                , part run.checking " is being checked." " are being checked."
                                , " Nothing was started."
                                ]
                            )
                        ]
                    , div [ class "row" ]
                        [ Ui.when (n > 0) (Ui.btn "primary" [ class "btn-sm", disabled (not (List.isEmpty missing)), onClick AcceptSelected ] [ text ("Accept " ++ String.fromInt n ++ (if again then " again" else "")) ])
                        , Ui.btn "ghost" [ class "btn-sm", onClick CloseRun ] [ text "Done" ]
                        ]
                    ]

        Nothing ->
            Ui.when (n > 0 || not (List.isEmpty changed))
                (div [ class "review-bulk" ]
                    [ since
                    , needs
                    , div [ class "review-says" ]
                        [ text (if n == 0 then "Nothing is selected now." else String.join " " consequences)
                        , Ui.when (n > 0 && n == List.length all && not (List.isEmpty apart))
                            (div []
                                [ text ("Left out, each needs its own decision: " ++ String.join ", " (List.map (\( p, why ) -> leaf (Api.proposalPath p) ++ " (" ++ why ++ ")") apart) ++ ".") ]
                            )
                        ]
                    , div [ class "row" ]
                        [ Ui.when (n > 0) (Ui.btn "primary" [ class "btn-sm", disabled (not (List.isEmpty missing)), onClick AcceptSelected ] [ text ("Accept " ++ String.fromInt n) ])
                        , Ui.btn "ghost" [ class "btn-sm", onClick (SelectAll False) ] [ text "Clear" ]
                        ]
                    ]
                )


part : Int -> String -> String -> String
part n one many =
    if n == 0 then "" else " " ++ String.fromInt n ++ (if n == 1 then one else many)



-- THE OPEN ONE


note : Config msg -> Model -> List Proposal -> Proposal -> Html msg
note config m proposals p =
    let
        name =
            case p.operation of
                SteerWorkstream s ->
                    "steer:" ++ s.workstream

                _ ->
                    p.note.id

        send =
            Html.map config.send

        frame kind bar body foot =
            Html.section
                [ class ("draft " ++ kind), attribute "data-draft" name, attribute "data-version" p.version
                , attribute "data-fresh" (yes (Maybe.map Tuple.first m.fresh == Just p.slot))
                , attribute "aria-label" ("Proposal /" ++ Api.proposalPath p)
                ]
                [ Html.header [ class "draft-head" ] [ send (top m proposals p), bar ]
                , Html.node "draft-scroll"
                    [ id (P.target p.slot), class "draft-scroll", tabindex 0, attribute "data-view" (kind ++ "/" ++ p.version ++ (if m.inline then "/edits" else "")), attribute "aria-label" ("/" ++ Api.proposalPath p) ]
                    [ div [ class "draft-body" ] body ]
                , foot
                ]
    in
    case ( P.editing m p, m.viewing ) of
        ( Just edit, _ ) ->
            let
                busy =
                    Dict.member p.slot m.busy
            in
            if p.state /= "pending" then
                frame "editing"
                    (send (div [ class "draft-bar" ] [ strong [] [ text "Unsaved edits" ] ]))
                    [ send (receipt config.unsaved m p), send (recover busy p edit.draft), send (startReceipt config.unsaved m p), config.extra p ]
                    Ui.none

            else
                frame "editing"
                    (send (div [ class "draft-bar" ] [ strong [] [ text "Editing" ], span [ class "small muted" ] [ text "Not saved yet" ] ]))
                    [ send (editor busy edit.draft) ]
                    (send (editFoot m p edit))

        ( _, Just ( version, compared ) ) ->
            frame "viewing" (send (versionBar config.clock m p version)) [ send (versionBody m p version compared) ] Ui.none

        _ ->
            let
                answer =
                    if p.state == "pending" then config.answer p else Nothing
            in
            frame "reading"
                (send (div [ class "draft-bar" ] (chips config.clock m p)))
                [ send (leads m p)
                , send (content m p)
                , Maybe.map .form answer |> Maybe.withDefault Ui.none
                , config.extra p
                , send (about (answer /= Nothing) m p)
                , send (details p)
                ]
                (div [ class "draft-foot" ]
                    [ send (waitsFor m proposals p)
                    , send (Ui.when (p.state == "pending") (Dict.get p.slot m.errors |> Maybe.map problem |> Maybe.withDefault Ui.none))
                    , send (startReceipt config.unsaved m p)
                    , if p.state == "pending" then
                        actions config answer m proposals p

                      else
                        send (div [ class "draft-acts" ] [ receipt config.unsaved m p, next m proposals ])
                    ]
                )


top : Model -> List Proposal -> Proposal -> Html Msg
top m proposals p =
    let
        waiting =
            P.pending proposals

        count =
            String.fromInt (List.length waiting)

        position =
            List.indexedMap Tuple.pair waiting
                |> List.filter (\( _, x ) -> x.slot == p.slot)
                |> List.head
                |> Maybe.map (\( i, _ ) -> String.fromInt (i + 1) ++ " of " ++ count)
                |> Maybe.withDefault (count ++ " left")

        turn by label icon =
            Ui.btn "" [ class "btn-sm btn-icon", attribute "aria-label" label, title label, disabled (List.isEmpty waiting), onClick (Step by) ] [ Ui.icon icon ]
    in
    div [ class "draft-top" ]
        [ Ui.btn "ghost" [ class "btn-sm btn-icon phone-only", attribute "aria-label" "All proposals", onClick Back ] [ Ui.icon Icon.arrowLeft ]
        , mark p ("/" ++ Api.proposalPath p)
        , span [ class "grow" ] []
        , span [ class "draft-pager" ]
            [ turn -1 "Previous proposal" Icon.arrowLeft
            , span [ class "small muted" ] [ text position ]
            , turn 1 "Next proposal" Icon.arrowRight
            ]
        ]


chips : Clock -> Model -> Proposal -> List (Html Msg)
chips clock m p =
    [ if p.base /= Nothing && (p.operation == Draft || revisesText p) then
        Html.button [ type_ "button", class "tag", onClick (View Recorded) ]
            [ text (Maybe.map (\base -> "Revision of r" ++ String.fromInt base.rev ++ ": compare") p.base |> Maybe.withDefault "") ]

      else
        tag m p
    , history clock m p
    , changes clock m p
    ]


edits : Proposal -> String
edits p =
    case p.edits of
        0 ->
            "Not edited"

        1 ->
            "Edited once"

        n ->
            "Edited " ++ String.fromInt n ++ " times"


history : Clock -> Model -> Proposal -> Html Msg
history clock m p =
    let
        item count i v =
            Html.button [ type_ "button", class "menu-item draft-version", onClick (View (At i)) ]
                [ face v.author
                , strong [] [ text (P.author v.author) ]
                , span [ class "muted" ] [ text (if i == 0 then "proposed " else "edited "), when clock v.at ]
                , span [ class "grow" ] []
                , if i == count - 1 then
                    span [ class "tag" ] [ text "Latest" ]

                  else if Maybe.andThen .baseline (sessionOf m p) |> Maybe.map (Tuple.first >> (==) v.version) |> Maybe.withDefault False then
                    span [ class "small muted" ] [ text "you last saw this" ]

                  else
                    Ui.none
                ]
    in
    if p.edits == 0 then
        span [ class "small muted" ] [ text (edits p) ]

    else
        span [ class "menu-wrap" ]
            [ Html.button [ type_ "button", class "link-btn draft-history", onClick ToggleMenu, attribute "aria-expanded" (yes m.menu) ] [ text (edits p), Ui.icon Icon.chevronDown ]
            , Ui.when m.menu
                (div [ class "menu draft-versions" ]
                    (case P.versionsOf m p of
                        Just (Ok versions) ->
                            List.indexedMap (item (List.length versions)) versions |> List.reverse

                        Just (Err e) ->
                            [ problem ("Can’t load its history: " ++ e.message) ]

                        Nothing ->
                            [ Ui.loading ]
                    )
                )
            ]


sessionOf : Model -> Proposal -> Maybe P.Session
sessionOf m p =
    m.session |> Maybe.andThen (\s -> if s.slot == p.slot then Just s else Nothing)


face : String -> Html msg
face who =
    span [ class "draft-face", classList [ ( "you", who == "owner" ) ], attribute "aria-hidden" "true" ]
        [ Ui.icon (if who == "owner" then Icon.user else Icon.bot) ]


when : Clock -> Int -> Html msg
when clock at =
    if at == 0 then text "at an unknown time" else Ui.timeAgo clock at


changes : Clock -> Model -> Proposal -> Html Msg
changes clock m p =
    case ( p.state, sessionOf m p |> Maybe.andThen (\s -> Maybe.map (Tuple.pair s.live) s.compared) ) of
        ( "pending", Just ( live, c ) ) ->
            let
                -- Its passing isn't news to a screen reader.
                edited =
                    span [ attribute "aria-live" "off" ] [ when clock p.editedAt ]
            in
            Html.button [ type_ "button", class "draft-changed", onClick ToggleInline, attribute "aria-pressed" (yes m.inline) ]
                [ span [ attribute "role" "status" ]
                    (if c.rewritten then
                        [ text "Rewritten ", edited ]

                     else if live then
                        [ text "Updated ", edited, text (": " ++ Ui.plural c.count "change") ]

                     else
                        [ text (Ui.plural c.count "change" ++ " since you last opened this") ]
                    )
                , span [ class "draft-toggle" ] [ text (if m.inline then "Hide edits" else "Show edits") ]
                ]

        _ ->
            Ui.none


{-| The text he reads, with a bar beside what changed since he last did.
-}
content : Model -> Proposal -> Html msg
content m p =
    let
        images =
            case p.operation of
                SteerWorkstream s ->
                    s.images

                _ ->
                    p.note.images

        compared =
            if p.state == "pending" then sessionOf m p |> Maybe.andThen .compared else Nothing

        written =
            case ( compared, m.inline ) of
                ( Just c, True ) ->
                    Lazy.lazy2 Prose.changed c.kind c.diff.edits

                ( Just c, False ) ->
                    if c.rewritten || c.diff.count == 0 then plain p else Lazy.lazy2 Prose.changed c.kind c.diff.marked

                ( Nothing, _ ) ->
                    plain p

        shown =
            [ Maybe.map fieldChanges compared |> Maybe.withDefault Ui.none, written, Images.gallery images ]
    in
    case p.operation of
        SteerWorkstream _ ->
            div [ class "steer-message" ] shown

        Draft ->
            div [] shown

        _ ->
            if revisesText p then
                div [] shown

            else
                div []
                    [ Maybe.map fieldChanges compared |> Maybe.withDefault Ui.none
                    , Html.details [ class "small" ]
                        [ Html.summary [] [ text "Source note" ]
                        , if p.note.kind == "DECISION" && p.note.by == "USER" && p.note.rev > 1 then
                            -- A move/delete snapshot may be a recorded answer.
                            div [] [ Ui.textLines p.note.text, Images.gallery images ]

                          else
                            div [ class "note-body" ] (NoteReader.fullContent True 0 p.note)
                        ]
                    ]


plain : Proposal -> Html msg
plain p =
    case p.operation of
        SteerWorkstream s ->
            Prose.prose True (Related.index []) s.text

        _ ->
            Prose.note True p.note


fieldChanges : Compared -> Html msg
fieldChanges c =
    let
        items values =
            if List.isEmpty values then [ text "None" ] else List.map (\s -> div [ class "proposal-item" ] [ text s ]) values

        change f =
            div [ class "proposal-field" ]
                [ span [ class "muted" ] [ text f.name ]
                , case f.images of
                    Just ( before, after ) ->
                        div []
                            [ Html.del [ class "diff" ] (items f.before), Images.gallery before
                            , Html.ins [ class "diff" ] (items f.after), Images.gallery after
                            ]

                    Nothing ->
                        div [] [ Html.del [ class "diff" ] (items f.before), Html.ins [ class "diff" ] (items f.after) ]
                ]
    in
    Ui.when (not (List.isEmpty c.fields)) (div [ class "draft-fields" ] (List.map change c.fields))


versionBar : Clock -> Model -> Proposal -> Version -> Html Msg
versionBar clock m p version =
    let
        latest =
            Ui.btn "" [ class "btn-sm", onClick Latest ] [ text "Back to latest" ]

        go i known label icon after =
            Ui.btn "" [ class "btn-sm", disabled (not known), onClick (View (At i)) ]
                (if after then [ text label, Ui.icon icon ] else [ Ui.icon icon, text label ])
    in
    div [ class "draft-bar draft-viewing" ]
        (case ( version, P.versionsOf m p ) of
            ( Recorded, _ ) ->
                [ text ("What accepting changes in saved r" ++ String.fromInt (Maybe.map .rev p.base |> Maybe.withDefault 0)), span [ class "grow" ] [], latest ]

            ( At i, Just (Ok versions) ) ->
                case List.drop i versions |> List.head of
                    Just v ->
                        [ face v.author
                        , span []
                            [ strong [] [ text (P.author v.author) ]
                            , text (if i == 0 then " proposed " else " edited ")
                            , when clock v.at
                            , Ui.when (v.at > 0) (span [ class "muted" ] [ text (" · " ++ When.local clock.zone v.at) ])
                            ]
                        , span [ class "grow" ] []
                        , go (i - 1) (i > 0) "Older" Icon.arrowLeft False
                        , go (i + 1) (i + 1 < List.length versions) "Newer" Icon.arrowRight True
                        , latest
                        ]

                    Nothing ->
                        [ span [ class "grow" ] [], latest ]

            ( _, Just (Err e) ) ->
                [ problem ("Can’t load its history: " ++ e.message), span [ class "grow" ] [], latest ]

            _ ->
                [ Ui.spinner, span [ class "grow" ] [], latest ]
        )


versionBody : Model -> Proposal -> Version -> Maybe Compared -> Html msg
versionBody m p version compared =
    let
        images c =
            Maybe.map .images c.steer |> Maybe.withDefault c.note.images

        gallery =
            case ( version, P.versionsOf m p ) of
                ( At i, Just (Ok versions) ) ->
                    List.drop i versions |> List.head |> Maybe.map (.content >> images) |> Maybe.withDefault []

                _ ->
                    images (Api.proposalContent p)
    in
    case ( compared, version, P.versionsOf m p ) of
        ( Just c, _, _ ) ->
            div []
                [ Ui.when (c.count == 0) (div [ class "muted" ] [ text "Nothing you can read here changed." ])
                , fieldChanges c
                , Lazy.lazy2 Prose.changed c.kind c.diff.edits
                , Images.gallery gallery
                ]

        ( Nothing, At i, Just (Ok versions) ) ->
            case List.drop i versions |> List.head of
                Just v ->
                    div []
                        [ case v.content.steer of
                            Just s ->
                                Prose.prose True (Related.index []) s.text

                            Nothing ->
                                Prose.note True v.content.note
                        , Images.gallery gallery
                        ]

                Nothing ->
                    Ui.none

        _ ->
            Ui.none


{-| What accepting does besides saving the text, before the text.
-}
leads : Model -> Proposal -> Html Msg
leads m p =
    let
        n =
            p.note

        moved =
            List.map (\( from, why ) -> div [ class "small muted" ] [ text ("Draft moved from /" ++ from ++ ": " ++ why) ]) p.draftMoves
    in
    div [ class "draft-leads" ]
        (moved
            ++ (case p.operation of
                    SteerWorkstream s ->
                        [ steerTarget (not (Dict.isEmpty m.edits)) (Dict.get p.version m.targets) s
                        , Ui.when (p.state == "pending") (div [ class "small steer-effect" ] [ text (Tuple.second (consequence (Dict.get p.version m.targets))) ])
                        ]

                    MoveNote to notes refs ->
                        [ div [] [ text (moveVerb n.id to ++ " to "), span [ class "mono" ] [ text ("/" ++ to) ] ]
                        , Ui.when (p.reason /= "") (div [ class "proposal-text" ] [ text p.reason ])
                        , Ui.when (n.kind == "DECISION" && n.status /= "DROPPED" && NoteIndex.parent n.id /= NoteIndex.parent to)
                            (div []
                                [ text "Inherited by briefs under ", Ui.mono ("/" ++ NoteIndex.parent to)
                                , text " instead of ", Ui.mono ("/" ++ NoteIndex.parent n.id), text "."
                                ]
                            )
                        , moveScope n.id to notes refs
                        , Ui.moveHint
                        ]

                    DeleteNoteProposal ->
                        [ Ui.when (p.reason /= "") (div [ class "proposal-text" ] [ text p.reason ])
                        , case Dict.get p.version m.previews of
                            Just preview ->
                                div []
                                    [ Delete.impact preview
                                    , div [] [ text (Ui.plural (Dict.get "revisions" preview.counts |> Maybe.withDefault 0) "revision" ++ ". Descendants stay.") ]
                                    , Delete.references preview
                                    ]

                            Nothing ->
                                div [] [ text "Deletes this note and all its revisions. Descendants stay." ]
                        ]

                    Draft ->
                        [ Ui.when (p.state == "pending" && not (List.isEmpty p.suggested))
                            (div [ class "draft-duplicate" ]
                                (text "Check possible follow-ups first. Only accept if none covers this finding: "
                                    :: List.map (NoteRef.link "TASK") p.suggested
                                )
                            )
                        ]
               )
        )


moveVerb : String -> String -> String
moveVerb from to =
    if NoteIndex.parent from == NoteIndex.parent to then "Rename" else "Move"


moveScope : String -> String -> List String -> List String -> Html msg
moveScope from to notes refs =
    let
        path source =
            div [ class "mono" ] [ text ("/" ++ source ++ " → /" ++ to ++ String.dropLeft (String.length from) source) ]
    in
    div []
        [ Ui.when (List.length notes > 1)
            (div [] (text "Also moves:" :: List.map path (List.drop 1 notes)))
        , Ui.when (refs /= [])
            (div [] [ text "Updates references in ", Ui.mono (String.join ", " (List.map ((++) "/") refs)) ])
        ]


{-| Name the work, not only its path: two targets can sit side by side.
-}
steerTarget : Bool -> Maybe Api.SteerTarget -> Api.Steer -> Html msg
steerTarget editing now s =
    let
        path =
            Maybe.map .path now |> Maybe.withDefault s.workstream

        label =
            Maybe.map .title now |> Maybe.withDefault ""
    in
    div [ class "row steer-target" ]
        [ text "To"
        , a (href (Api.wsHref path) :: Related.protect editing) [ text (if label == "" then "/" ++ path else label) ]
        , Maybe.map .phase now |> Maybe.andThen (\phase -> if phase == "" then Nothing else Just (Ui.phasePill phase)) |> Maybe.withDefault Ui.none
        ]


{-| What Send does now, and whether it can.
-}
consequence : Maybe Api.SteerTarget -> ( Bool, String )
consequence now =
    case Maybe.map (\t -> ( t.phase, t.waiting )) now of
        Nothing ->
            ( False, "Checking workstream…" )

        Just ( "", _ ) ->
            ( False, "This workstream no longer exists. This can’t be sent." )

        Just ( "abandoned", _ ) ->
            ( False, "This workstream was abandoned and can’t be restarted. This can’t be sent." )

        Just ( "intake", _ ) ->
            ( True, "Send adds this to the brief before the builder starts." )

        Just ( "build", True ) ->
            ( True, "Send adds this to the brief. The builder is waiting on a blocking question and gets it when work resumes." )

        Just ( "build", False ) ->
            ( True, "Send adds this to the brief and passes it to the builder." )

        Just ( "failed", _ ) ->
            ( True, "Send adds this to the brief and resumes Build." )

        Just ( "done", _ ) ->
            ( True, "This workstream is done. Sending adds this to the brief and reopens it in Build." )

        Just ( phase, _ ) ->
            ( True, "Send adds this to the brief and returns the work from " ++ Ui.phaseLabel phase ++ " to Build." )


{-| Its fields that decide something, after the text.
-}
about : Bool -> Model -> Proposal -> Html Msg
about answering m p =
    let
        n =
            p.note

        reason =
            readiness m p
    in
    Ui.when (p.operation == Draft && p.state == "pending")
        (div [ class "draft-about small" ]
            [ Ui.when (n.status /= "OPEN") (strong [] [ text n.status ])
            , Ui.when (n.kind == "QUESTION" && not answering)
                (div []
                    [ text (if n.blocking then "Blocking question" else "Nonblocking question")
                    , text (if n.options == [] then "" else " · " ++ String.join " / " n.options)
                    , text (if n.recommended == "" then "" else " · recommends " ++ n.recommended)
                    ]
                )
            , Ui.when (n.blockedBy /= []) (div [] [ text ("Blocked by: " ++ String.join ", " n.blockedBy) ])
            , Ui.when p.startCandidate (div [] [ text ("Accept saves only. Start launches on main · " ++ String.join ", " (List.filter (String.startsWith "repo:") n.labels)) ])
            , Ui.when p.startCandidate (div [ class "muted" ] [ text (if reason == "" then "Ready on main" else reason) ])
            ]
        )


readiness : Model -> Proposal -> String
readiness m p =
    Dict.get p.version m.readiness |> Maybe.withDefault "Checking readiness…"


{-| The reader already renders options, labels and evidence.
-}
details : Proposal -> Html msg
details p =
    let
        n =
            p.note

        field name value =
            Ui.when (value /= "") (div [ class "proposal-field" ] [ span [ class "muted" ] [ text name ], div [] [ text value ] ])

        flag value =
            if n.kind /= "QUESTION" then "" else if value then "Yes" else "No"

        source body =
            Html.details [ class "proposal-source" ] [ Html.summary [] [ text "Source" ], Ui.textLines body ]
    in
    Html.details [ class "draft-details small" ]
        [ Html.summary [] [ text "Details" ]
        , case p.operation of
            SteerWorkstream s ->
                source s.text

            _ ->
                div []
                    [ div [ class "note-body small" ]
                        [ field "By" n.by
                        , field "Status" (if Api.isKnowledge n && n.status == "OPEN" then "Active" else n.status)
                        , field "Blocked by" (String.join ", " n.blockedBy)
                        , field "Context" (String.join ", " n.context)
                        , field "Blocking" (flag n.blocking)
                        , field "Design" (flag n.design)
                        , field "Recipient" n.agent
                        , Ui.when (List.isEmpty n.options) (field "Recommend" n.recommended)
                        , NoteReader.extras 0 True n
                        ]
                    , source n.text
                    ]
        ]



-- DECIDING


waitsFor : Model -> List Proposal -> Proposal -> Html Msg
waitsFor m proposals p =
    let
        waits =
            if p.state == "pending" then P.unmet proposals p else []

        bulkable =
            P.separate m p == "" && List.all (P.separate m >> (==) "") waits

        link x =
            Html.button [ type_ "button", class "link-btn mono", onClick (Open x.slot True) ] [ text (leaf x.note.id) ]
    in
    if List.isEmpty waits then
        Ui.when (p.state == "pending" && p.prerequisite /= "") (div [ class "hint" ] [ text ("Accept TASK /" ++ p.prerequisite ++ " first.") ])

    else
        div [ class "review-needs" ]
            [ Ui.icon Icon.link2
            , span [] (text "Accept " :: List.intersperse (text " and ") (List.map link waits) ++ [ text " first." ])
            , Ui.when bulkable (Ui.btn "" [ class "btn-sm", onClick (SelectAlso [ p.slot ]) ] [ text "Select them together" ])
            ]


next : Model -> List Proposal -> Html Msg
next m proposals =
    case P.step m proposals 1 of
        Just _ ->
            Ui.btn "" [ class "draft-next", onClick (Step 1) ] [ text "Next", Ui.icon Icon.arrowRight ]

        Nothing ->
            Ui.none


actions : Config msg -> Maybe { form : Html msg, later : msg, ready : Bool } -> Model -> List Proposal -> Proposal -> Html msg
actions config answer m proposals p =
    let
        n =
            p.note

        busy =
            P.busySlot m p || Maybe.map (.queue >> List.any (\x -> x.slot == p.slot)) m.run == Just True

        waits =
            p.prerequisite /= "" || not (List.isEmpty (P.unmet proposals p))

        ( sendable, _ ) =
            consequence (Dict.get p.version m.targets)

        button style off msg label =
            Ui.btn style [ disabled (busy || off), onClick (config.send msg) ] [ text label ]

        acceptLabel =
            if n.kind == "QUESTION" && p.base == Nothing then
                "Save question for later"

            else if List.isEmpty p.suggested then
                "Accept"

            else
                "Reject matches and accept separate TASK"

        main =
            case p.operation of
                MoveNote to _ _ ->
                    let
                        verb =
                            moveVerb n.id to
                    in
                    [ button "primary" False (Submit "accept" p) (if revisesText p then verb ++ " and revise" else "Accept " ++ String.toLower verb) ]

                DeleteNoteProposal ->
                    if Dict.member p.version m.previews then
                        -- Out from under the click that requested the preview.
                        [ span [ class "grow" ] []
                        , Ui.btn "danger" [ class "confirm-delete", disabled busy, onClick (config.send (Submit "accept" p)) ] [ Ui.icon Icon.trash2, text "Accept and delete" ]
                        ]

                    else
                        [ button "" False (Preview p) "Preview deletion" ]

                SteerWorkstream _ ->
                    if P.finishedSince m p then
                        [ div [ class "draft-finished" ] [ text "Workstream finished" ]
                        , button "" False (ReviewUpdate p) "Review update"
                        ]

                    else
                        -- The request carries what this button said, never the
                        -- phase as it is by the time of the click.
                        [ button "primary" (not sendable) (Submit (if P.isDone m p then "reopen" else "send") p) (if P.isDone m p then "Reopen and steer" else "Send steer") ]

                Draft ->
                    [ case answer of
                        Just form ->
                            Ui.btn "" [ disabled (busy || waits || not form.ready), onClick form.later ] [ text acceptLabel ]

                        Nothing ->
                            button "primary" waits (Submit "accept" p) acceptLabel
                    , Ui.when p.startCandidate
                        (button "" (waits || readiness m p /= "") (AcceptAndStart p) (if List.isEmpty p.suggested then "Accept and start" else "Reject matches, accept and start separate TASK"))
                    ]

        editable =
            p.operation /= DeleteNoteProposal

        rest attrs =
            [ Ui.when editable (Ui.btn "" (disabled busy :: onClick (config.send (StartEdit p)) :: attrs) [ text "Edit" ])
            , Ui.btn "ghost" (disabled busy :: onClick (config.send (Submit "dismiss" p)) :: attrs) [ text "Dismiss" ]
            ]
    in
    div [ class "draft-acts" ]
        (main
            ++ rest [ class "wide-only" ]
            ++ [ Html.details [ class "draft-more phone-only" ]
                    [ Html.summary [ class "btn btn-icon", attribute "aria-label" (if editable then "Edit or dismiss" else "Dismiss") ] [ Ui.icon Icon.ellipsis ]
                    , div [ class "menu" ] (rest [])
                    ]
               ]
        )


receiptLink : Bool -> String -> String -> Html msg
receiptLink unsaved url label =
    a (href url :: Related.protect unsaved) [ text label ]


readinessLink : Bool -> Note -> Html msg
readinessLink unsaved n =
    receiptLink unsaved (Api.scopeHref n.id ++ "&reviewed=" ++ Api.revisionKey n) "Check readiness →"


receipt : Bool -> Model -> Proposal -> Html Msg
receipt unsaved m p =
    let
        n =
            p.note

        ok label =
            span [ class "review-ok" ] [ Ui.icon Icon.check, text label ]

        open path =
            NoteRef.read path [] [ text "Open note →" ]
    in
    div [ class "proposal-receipt small", attribute "role" "status" ]
        (case ( p.state, p.operation ) of
            ( "sent", SteerWorkstream s ) ->
                -- Enqueued is all we know here, not read or acted on.
                [ ok ("Sent to the factory · event " ++ String.fromInt s.event)
                , receiptLink unsaved (Api.wsHref s.workstream) "Open workstream →"
                ]

            ( "withdrawn", _ ) ->
                [ text ("Withdrawn by chief. " ++ p.withdrawal) ]

            ( _, SteerWorkstream _ ) ->
                [ text "Dismissed. Nothing was sent." ]

            ( "accepted", DeleteNoteProposal ) ->
                [ ok ("Deleted /" ++ n.id) ]

            ( "accepted", MoveNote to _ _ ) ->
                [ ok (moveVerb n.id to ++ (if revisesText p then "d and revised to /" else "d to /") ++ to), open to ]

            ( "accepted", Draft ) ->
                [ ok ("Accepted as r" ++ String.fromInt n.rev)
                , open n.id
                , Ui.when (n.kind == "TASK" && not (Dict.member p.slot m.starts)) (readinessLink unsaved n)
                ]

            _ ->
                [ text ("Dismissed /" ++ n.id) ]
        )


startReceipt : Bool -> Model -> Proposal -> Html Msg
startReceipt unsaved m p =
    let
        check message =
            div [] [ problem message, Ui.btn "" [ class "btn-sm", onClick CheckAcceptance ] [ text "Refresh status" ] ]
    in
    case Dict.get p.slot m.starts |> Maybe.map Tuple.second of
        Just Unconfirmed ->
            check "Acceptance unconfirmed. Start was not sent."

        Just Watching ->
            check "Still pending. Start was not sent."

        Just NotAccepted ->
            problem "The reviewed version was not accepted. Start was not sent."

        Just Starting ->
            div [ class "small" ] [ text "Starting workstream…" ]

        Just Started ->
            div [ class "small proposal-receipt" ] [ receiptLink unsaved (Api.wsHref p.note.id) "Workstream started →" ]

        Just (Failed message) ->
            div []
                [ problem message
                , div [ class "row" ]
                    [ readinessLink unsaved p.note
                    , Ui.btn "" [ class "btn-sm", onClick (RetryStart p) ] [ text "Retry Start" ]
                    ]
                ]

        _ ->
            Ui.none


problem : String -> Html msg
problem message =
    div [ class "chat-warning", attribute "role" "alert" ] [ text message ]



-- EDITING


editFoot : Model -> Proposal -> P.Edited -> Html Msg
editFoot m p edit =
    let
        busy =
            P.busySlot m p

        stale =
            not busy && P.stale p edit

        blank =
            case edit.draft.operation of
                SteerWorkstream s ->
                    String.trim s.text == ""

                _ ->
                    False
    in
    div [ class "draft-foot" ]
        [ Ui.when stale
            (div [ class "review-needs", attribute "role" "status" ]
                [ Ui.icon Icon.triangleAlert
                , span []
                    [ text
                        ((if p.ownerEdit then "This was edited elsewhere while you were editing." else "The chief changed this while you were editing.")
                            ++ " Your text is untouched. Saving puts yours on top, and theirs stays in the history."
                        )
                    ]
                , Ui.btn "" [ class "btn-sm", onClick ToggleTheirs ] [ text (if m.theirs == Nothing then "Show their change" else "Hide their change") ]
                ]
            )
        , case m.theirs of
            Just c ->
                Ui.when stale (div [ class "draft-theirs" ] [ fieldChanges c, Lazy.lazy2 Prose.changed c.kind c.diff.edits ])

            Nothing ->
                Ui.none
        , Dict.get p.slot m.errors |> Maybe.map problem |> Maybe.withDefault Ui.none
        , div [ class "draft-acts" ]
            [ Ui.btn "primary" [ disabled (busy || blank), onClick (Submit "edit" edit.draft) ] [ text (if stale then "Save mine on top" else "Save draft") ]
            , Ui.btn "ghost" [ disabled busy, onClick (Cancel p) ] [ text "Discard edits" ]
            ]
        ]


recover : Bool -> Proposal -> Proposal -> Html Msg
recover busy p draft =
    div []
        [ problem
            ((case p.state of
                "withdrawn" ->
                    "Withdrawn by chief."

                "sent" ->
                    "This steer was sent without your unsaved edits."

                _ ->
                    "This proposal was reviewed elsewhere."
             )
                ++ " Copy any unsaved edits before discarding them."
            )
        , editor busy draft
        , Ui.btn "" [ disabled busy, onClick (Cancel p) ] [ text "Discard local edits" ]
        ]


editor : Bool -> Proposal -> Html Msg
editor busy p =
    let
        n =
            p.note

        set changed =
            Edit { p | note = changed }

        field label height now apply =
            Html.label []
                [ text label
                , Ui.growingTextarea now [ class "input", disabled busy, rows height, onInput (apply >> set) ] []
                ]

        many label now apply =
            let
                item index s =
                    let
                        replace values =
                            apply (List.take index now ++ values ++ List.drop (index + 1) now)
                    in
                    div []
                        [ field (label ++ " " ++ String.fromInt (index + 1)) 2 s (List.singleton >> replace)
                        , Ui.btn "ghost" [ disabled busy, onClick (set (replace [])) ] [ text "Remove" ]
                        ]
            in
            div [ class "proposal-items" ]
                (List.indexedMap item now
                    ++ [ Ui.btn "" [ disabled busy, onClick (set (apply (now ++ [ "" ]))) ] [ text ("+ " ++ label) ] ]
                )

        choice label options now apply =
            Html.label []
                [ text label
                , Html.select [ class "select", disabled busy, onInput (apply >> set) ]
                    (List.map (\s -> Html.option [ Html.Attributes.value s, selected (now == s) ] [ text (if Api.isKnowledge n && s == "OPEN" then "Active" else s) ]) options)
                ]

        toggle label now apply =
            Html.label [] [ Html.input [ type_ "checkbox", checked now, disabled busy, onCheck (apply >> set) ] [], text label ]

        body =
            field "Note text" 6 n.text (\s -> { n | text = s })

        inherited =
            Maybe.map .labels p.base |> Maybe.withDefault []

        removals images apply =
            div [ class "row" ]
                (List.indexedMap
                    (\i _ ->
                        Ui.btn "" [ disabled busy, onClick (apply (List.take i images ++ List.drop (i + 1) images)) ]
                            [ text ("Remove image " ++ String.fromInt (i + 1)) ]
                    )
                    images
                )
    in
    case p.operation of
        SteerWorkstream s ->
            let
                steer changed =
                    Edit { p | operation = SteerWorkstream changed }
            in
            div [ class "proposal-editor small" ]
                [ Html.label []
                    [ text "Message"
                    , Ui.growingTextarea s.text [ class "input", disabled busy, rows 8, onInput (\written -> steer { s | text = written }) ] []
                    ]
                , Images.gallery s.images
                , removals s.images (\images -> steer { s | images = images })
                ]

        Draft ->
            div [ class "proposal-editor small" ]
                [ Ui.when (p.snapshot /= "") (div [ class "hint" ] [ text "Saving refreshes the review history and evidence. Review them before accepting." ])
                , Images.gallery n.images
                , removals n.images (\images -> set { n | images = images })
                , body
                , div [ class "row" ]
                    [ choice "By" [ "AGENT", "USER" ] n.by (\s -> { n | by = s })
                    , choice "Status" (if n.kind == "TASK" then [ "OPEN", "DONE", "DROPPED" ] else [ "OPEN", "DROPPED" ]) n.status (\s -> { n | status = s })
                    ]
                , Ui.when (not (Api.isKnowledge n)) (many "Blocked by" n.blockedBy (\xs -> { n | blockedBy = xs }))
                , Ui.when (not (Api.isKnowledge n)) (many "Context" n.context (\xs -> { n | context = xs }))
                , Ui.when (n.kind == "QUESTION")
                    (div []
                        [ toggle "Blocking" n.blocking (\b -> { n | blocking = b })
                        , toggle "Design" n.design (\b -> { n | design = b })
                        , many "Options" n.options (\xs -> { n | options = xs })
                        , field "Recommended" 1 n.recommended (\s -> { n | recommended = s })
                        ]
                    )
                , Ui.when (not (List.isEmpty inherited))
                    (div [ class "retained-labels" ]
                        (text "Labels are retained. Add a branch: label to replace the current branch."
                            :: List.map (\l -> div [ class "proposal-item mono" ] [ text l ]) inherited
                        )
                    )
                , many "Labels" n.labels (\xs -> { n | labels = xs })
                , many "Evidence" n.evidence (\xs -> { n | evidence = xs })
                ]

        _ ->
            div [ class "proposal-editor small" ] [ Images.gallery n.images, body ]
