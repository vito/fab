module Proposals exposing (Model, Msg(..), Starts, detail, diff, init, invalidate, panel, panelTitle, presentation, reconcile, recovery, reference, document, resume, uncertain, update)

import Api exposing (Note, Operation(..), Proposal)
import Delete
import Images
import Browser.Dom as Dom
import Dict exposing (Dict)
import Html exposing (Html, a, div, span, text)
import Html.Attributes exposing (attribute, checked, class, disabled, href, id, rows, selected, type_)
import Html.Events exposing (onCheck, onClick, onInput)
import Html.Keyed as Keyed
import Prose
import Related
import Task
import NoteRef
import Ui


type alias Model =
    { open : Bool
    , previous : List String
    , seen : Dict String String
    , inlineSeen : Dict Int String
    , edits : Dict Int Proposal
    , errors : Dict String String
    , busy : Dict Int Int -- slot to request, not proposal version
    , previews : Dict String Api.DeletePreview
    , starts : Starts
    , readiness : Dict String String
    , cursor : String
    , polling : Maybe Int
    }


type alias Starts =
    Dict Int ( Proposal, Start )


-- Only start receipts and outstanding accepts follow the conversation.
-- Never restore seen versions, edits or deletion confirmations here.
resume : Starts -> Model
resume starts =
    let
        restore slot ( _, status ) busy =
            case status of
                Accepting attempt ->
                    Dict.insert slot attempt busy

                _ ->
                    busy
    in
    { init | starts = starts, busy = Dict.foldl restore Dict.empty starts }


type Start
    = Accepting Int
    | Unconfirmed
    | Watching
    | NotAccepted
    | Starting
    | Failed String
    | Started


init : Model
init =
    Model False [] Dict.empty Dict.empty Dict.empty Dict.empty Dict.empty Dict.empty Dict.empty Dict.empty "" Nothing


type Msg
    = Open String
    | Close
    | Edit Proposal
    | Cancel Proposal
    | Preview Proposal
    | Previewed String Int Proposal (Result Api.Error Api.DeletePreview)
    | Submit String Proposal
    | AcceptAndStart Proposal
    | Saved String Int Proposal Bool (Result Api.Error Proposal)
    | RetryStart Proposal
    | StartResult String Proposal (Result Api.Error Api.Workstream)
    | PollReadiness
    | RefreshReadiness
    | Readiness Int (Result Api.Error (Maybe ( String, Dict String String )))
    | CheckAcceptance
    | Focused


uncertain : Model -> Bool
uncertain m =
    List.any (Tuple.second >> (==) Unconfirmed) (Dict.values m.starts)


-- Only a GET fenced after the lost reply can unlock the draft. A send
-- receipt, cached detail or readiness response isn't confirmation.
reconcile : List Proposal -> Model -> Model
reconcile proposals m =
    let
        resolve p acc =
            case Dict.get p.slot acc.starts of
                Just ( draft, status ) ->
                    if status /= Unconfirmed && status /= Watching then
                        acc

                    else if p.state == "accepted" && p.acceptedFrom == draft.version then
                        { acc | starts = Dict.insert p.slot ( p, Failed "Acceptance confirmed after a lost reply. Start was not sent." ) acc.starts }

                    else if p.state == "pending" && p.version == draft.version then
                        -- A GET may overtake the lost POST. Unlock this draft,
                        -- but remember which acceptance would need a Start.
                        { acc | starts = Dict.insert p.slot ( draft, Watching ) acc.starts }

                    else if p.state == "pending" then
                        { acc | starts = Dict.remove p.slot acc.starts, errors = Dict.insert p.note.id "Draft changed. Start was not sent." acc.errors }

                    else
                        { acc | starts = Dict.insert p.slot ( p, NotAccepted ) acc.starts }

                _ ->
                    acc
    in
    List.foldl resolve m proposals


-- A resumed review opens against the first detail, never cached history.
-- Later changes to the proposals can also change another TASK's readiness.
detail : Int -> String -> Maybe (List Proposal) -> List Proposal -> Model -> ( Model, Cmd Msg )
detail serial thread previous proposals oldModel =
    let
        -- The first version in each slot is presented inline. A live
        -- replacement stays locked until that exact version is opened,
        -- independently of opening and closing Review on other slots.
        initial = Dict.fromList (List.map (\p -> ( p.slot, p.version )) proposals)
        m = { oldModel | inlineSeen = Dict.union oldModel.inlineSeen initial }

        outstanding p =
            case Dict.get p.slot m.starts of
                Just ( _, status ) ->
                    status /= Started

                Nothing ->
                    False
    in
    case previous of
        Nothing ->
            case List.filter outstanding proposals |> List.head of
                Just p ->
                    update serial thread proposals (Open p.version) m

                Nothing ->
                    ( m, Cmd.none )

        Just old ->
            if List.map .version old /= List.map .version proposals then
                update serial thread proposals RefreshReadiness m

            else
                ( m, Cmd.none )


invalidate : Model -> Model
invalidate m =
    { m | polling = Nothing, cursor = "", readiness = Dict.empty }


-- Request IDs belong to the page, not a review session: even the same
-- version in the same slot can have a different request after Back.
update : Int -> String -> List Proposal -> Msg -> Model -> ( Model, Cmd Msg )
update serial thread proposals msg m =
    case msg of
        CheckAcceptance ->
            -- The parent fetches fresh detail without issuing a write.
            ( m, Cmd.none )

        Open version ->
            let
                -- Don't silently swap the version behind an Accept button
                -- while the owner is reading further down a long diff.
                inlineSeen =
                    List.foldl
                        (\p acc -> if p.version == version then Dict.insert p.slot version acc else acc)
                        m.inlineSeen proposals

                seen =
                    List.foldl
                        (\p acc ->
                            if p.state == "pending" && (not m.open || p.version == version)
                                && (p.note.kind /= "QUESTION" || p.base /= Nothing || Dict.get p.slot inlineSeen == Just p.version) then
                                Dict.insert p.note.id p.version acc

                            else
                                acc
                        )
                        m.seen
                        proposals

                previous =
                    if m.open then
                        m.previous

                    else
                        List.filter (\p -> p.state /= "pending") proposals |> List.map .version

                ( next, poll ) =
                    update serial thread proposals PollReadiness { m | open = True, seen = seen, inlineSeen = inlineSeen, previous = previous }
            in
            ( next, Cmd.batch [ poll, Dom.focus ("proposal-" ++ version) |> Task.attempt (always Focused) ] )

        RefreshReadiness ->
            update serial thread proposals PollReadiness (invalidate m)

        PollReadiness ->
            let
                candidates =
                    List.filter .startCandidate proposals

                cursor =
                    if List.all (\p -> Dict.member p.version m.readiness) candidates then m.cursor else ""
            in
            if m.open && m.polling == Nothing && not (List.isEmpty candidates) then
                ( { m | polling = Just serial }, Api.proposalReadiness thread cursor (Readiness serial) )

            else
                ( m, Cmd.none )

        Readiness request result ->
            if m.polling /= Just request then
                ( m, Cmd.none )

            else
                case result of
                    Ok (Just ( seq, reasons )) ->
                        ( { m | readiness = reasons, cursor = seq, polling = Nothing }, Cmd.none )

                    Ok Nothing ->
                        ( { m | polling = Nothing }, Cmd.none )

                    Err _ ->
                        ( invalidate m, Cmd.none )

        Close ->
            ( invalidate { m | open = False, previews = Dict.empty }, Dom.focus "proposal-toggle" |> Task.attempt (always Focused) )

        Focused ->
            ( m, Cmd.none )

        Edit p ->
            ( { m | edits = Dict.insert p.slot p m.edits }, Cmd.none )

        Cancel p ->
            ( { m | edits = Dict.remove p.slot m.edits, errors = Dict.remove p.note.id m.errors }, Cmd.none )

        Preview p ->
            ( { m | busy = Dict.insert p.slot serial m.busy, errors = Dict.remove p.note.id m.errors }
            , Api.deletePreview "note" p.note.id (Previewed thread serial p)
            )

        Previewed owner attempt p result ->
            let
                done =
                    { m | busy = Dict.remove p.slot m.busy }

                failed message =
                    ( { done | errors = Dict.insert p.note.id message m.errors }, Cmd.none )
            in
            if owner /= thread || Dict.get p.slot m.busy /= Just attempt then
                ( m, Cmd.none )

            else if not m.open then
                ( done, Cmd.none )

            else
                case result of
                    Ok preview ->
                        if preview.kind == "note" && preview.root == p.note.id && preview.token /= "" then
                            ( { done | previews = Dict.insert p.version preview m.previews }, Cmd.none )

                        else
                            failed "The preview doesn't match this note. Try again."

                    Err e ->
                        failed e.message

        Submit action p ->
            let
                token =
                    Dict.get p.version m.previews |> Maybe.map .token |> Maybe.withDefault ""
            in
            ( { m | busy = Dict.insert p.slot serial m.busy, errors = Dict.remove p.note.id m.errors, starts = Dict.remove p.slot m.starts }
            , Api.reviewProposal thread action p token (Saved thread serial p False)
            )

        AcceptAndStart p ->
            ( { m | busy = Dict.insert p.slot serial m.busy, errors = Dict.remove p.note.id m.errors, starts = Dict.insert p.slot ( p, Accepting serial ) m.starts }
            , Api.reviewProposal thread "accept" p "" (Saved thread serial p True)
            )

        RetryStart p ->
            ( { m | starts = Dict.insert p.slot ( p, Starting ) m.starts }
            , Api.startAccepted p (StartResult thread p)
            )

        StartResult owner p result ->
            let
                status =
                    case result of
                        Ok _ ->
                            Started

                        Err e ->
                            if e.status == 0 || e.status == 201 then
                                Failed ("Start not confirmed: " ++ e.message)

                            else
                                Failed ("Start failed: " ++ e.message)
            in
            if thread == owner && Dict.get p.slot m.starts == Just ( p, Starting ) then
                ( { m | starts = Dict.insert p.slot ( p, status ) m.starts }, Cmd.none )

            else
                ( m, Cmd.none )

        Saved owner attempt p start result ->
            let
                done =
                    { m | busy = Dict.remove p.slot m.busy, starts = Dict.remove p.slot m.starts }

                current =
                    thread == owner && Dict.get p.slot m.busy == Just attempt
            in
            case result of
                Ok saved ->
                    if current && start && saved.state == "accepted" then
                        update serial thread proposals (RetryStart { saved | slot = p.slot }) done

                    else if not current || saved.state /= "pending" then
                        -- Leave the controls disabled until detail refreshes.
                        -- Don't move a second Accept into reach.
                        ( m, Cmd.none )

                    else if Dict.get p.slot done.edits == Just p then
                        update serial thread proposals (Cancel p) { done | seen = Dict.insert p.note.id saved.version done.seen }

                    else
                        -- Only the submitted edit was acknowledged.
                        ( done, Cmd.none )

                Err e ->
                    if current && start && (e.status < 400 || e.status >= 500) then
                        -- Reconcile against the persisted acceptance, not just
                        -- the path. A lost reply must never launch work.
                        ( { done | starts = Dict.insert p.slot ( p, Unconfirmed ) m.starts }, Cmd.none )

                    else if current then
                        ( { done | errors = Dict.insert p.note.id e.message m.errors, previews = Dict.remove p.version m.previews }, Cmd.none )

                    else
                        ( m, Cmd.none )


receiptLink : Bool -> String -> String -> Html msg
receiptLink editing url label =
    a (href url :: Related.protect editing) [ text label ]


readinessLink : Bool -> Note -> Html msg
readinessLink editing n =
    receiptLink editing (Api.scopeHref n.id ++ "&reviewed=" ++ Api.revisionKey n) "Check readiness →"


startReceipt : Model -> Proposal -> Start -> Html Msg
startReceipt m p status =
    let
        n =
            p.note

        editing =
            not (Dict.isEmpty m.edits)
    in
    presentation n p.version "Accepted"
        [ diff p.base n
        , div [ class "row", attribute "role" "status" ]
            [ NoteRef.read n.id [] [ text "Accepted ", NoteRef.pair n.kind n.id ]
            , case status of
                Started ->
                    receiptLink editing (Api.wsHref n.id) "Workstream started →"

                Failed message ->
                    div []
                        [ problem message
                        , div [ class "row" ]
                            [ readinessLink editing n
                            , Ui.btn "" [ class "proposal-retry", onClick (RetryStart p) ] [ text "Retry Start" ]
                            ]
                        ]

                _ ->
                    text "Starting workstream…"
            ]
        , case Dict.get p.slot m.edits of
            Just draft ->
                recoverDraft False p draft

            Nothing ->
                Ui.none
        ]


reference : Bool -> Proposal -> Html Msg
reference editing p =
    let
        n =
            p.note

        operationDraft scope =
            Html.details []
                [ Html.summary [] [ text "View draft" ]
                , div [ class "proposal card" ]
                    [ scope, div [ class "proposal-text" ] [ text p.reason ], text "Source note", diff Nothing n ]
                ]

        source =
            NoteRef.pair n.kind ("/" ++ n.id)

        label =
            case p.operation of
                Draft ->
                    source

                MoveNote to _ _ ->
                    span [] [ text (moveVerb n.id to ++ " "), source, text (" → /" ++ to) ]

                DeleteNoteProposal ->
                    span [] [ text "Delete ", source ]
    in
    case p.state of
        "pending" ->
            Ui.btn "" [ class "proposal-ref", onClick (Open p.version) ]
                [ label, text (if p.operation == Draft then " · Proposed → Review" else " → Review") ]

        "accepted" ->
            case p.operation of
                DeleteNoteProposal ->
                    span [ class "proposal-ref small" ] [ text "Deleted ", source ]

                MoveNote to _ _ ->
                    NoteRef.read to [ class "proposal-ref small" ] [ text (moveVerb n.id to ++ "d /" ++ n.id ++ " → "), NoteRef.pair n.kind ("/" ++ to) ]

                Draft ->
                    span [ class "proposal-ref small" ]
                        [ NoteRef.read n.id [] [ text "Accepted ", source ]
                        , Ui.when (n.kind == "TASK") (readinessLink editing n)
                        ]

        "withdrawn" ->
            div [ class "withdrawal small" ]
                [ Html.strong [] [ text "Withdrawn by chief · ", label ]
                , div [] [ text p.withdrawal ]
                , case p.operation of
                    Draft -> Ui.none
                    MoveNote to notes refs -> operationDraft (moveScope n.id to notes refs)
                    DeleteNoteProposal -> operationDraft Ui.none
                ]

        _ ->
            span [ class "proposal-ref small muted" ] [ text "Dismissed ", label ]


outcome : Proposal -> String
outcome p =
    case p.state of
        "accepted" ->
            "Accepted"

        "withdrawn" ->
            "Withdrawn by chief: " ++ p.withdrawal

        _ ->
            "Dismissed"


recovery : Model -> List Proposal -> Maybe Proposal
recovery m proposals =
    proposals
        |> List.filter (\p -> p.state /= "pending" && Dict.member p.slot m.edits)
        |> List.head


panelTitle : Int -> String
panelTitle count =
    if count == 0 then
        "Review results"

    else
        "Proposals · " ++ String.fromInt count


panel : Model -> List Proposal -> Html Msg
panel m proposals =
    let
        pending =
            List.filter (\p -> p.state == "pending") proposals

        -- Keep receipts in their original slots for this review session.
        visible =
            List.filter (\p -> Dict.member p.slot m.starts || Dict.member p.slot m.edits || not (List.member p.version m.previous)) proposals

        -- Keep this row through a pending read. Shrinking a bottom-scrolled
        -- list would move the controls on every card above it.
        pendingReceipt p message =
            div []
                [ reviewCard m p
                , div [ class "proposal-recovery" ]
                    [ problem message
                    , Ui.btn "" [ onClick CheckAcceptance ] [ text "Refresh status" ]
                    ]
                ]

        render p =
            case Dict.get p.slot m.starts of
                Just ( _, Unconfirmed ) ->
                    pendingReceipt p "Acceptance unconfirmed. Start was not sent."

                Just ( _, Watching ) ->
                    pendingReceipt p "Still pending. Start was not sent."

                Just ( _, NotAccepted ) ->
                    div [] [ reviewCard m p, problem "The reviewed version was not accepted. Start was not sent." ]

                Just ( _, Accepting _ ) ->
                    reviewCard m p

                Just ( saved, status ) ->
                    startReceipt m saved status

                Nothing ->
                    reviewCard m p
    in
    if not m.open || (List.isEmpty pending && Dict.isEmpty m.edits && Dict.isEmpty m.starts) then
        Ui.none

    else
        Html.aside [ class "proposal-panel", attribute "aria-label" "Proposal review" ]
            [ div [ class "row" ]
                [ Html.h2 [ class "grow" ] [ text (panelTitle (List.length pending)) ]
                , case recovery m proposals of
                    Just p ->
                        Ui.btn "" [ onClick (Open p.version) ] [ text "Unsaved edits" ]

                    Nothing ->
                        Ui.none
                , Ui.btn "ghost" [ onClick Close ] [ text "Close ×" ]
                ]
            , Ui.when (not (List.isEmpty pending))
                (div [ class "small muted" ] [ text "Accept saves the change without starting work. Choose Accept and start to also launch a workstream on main." ])
            , Keyed.node "div" [ class "proposal-cards" ] (List.map (\p -> ( String.fromInt p.slot, render p )) visible)
            ]


moveVerb : String -> String -> String
moveVerb from to =
    let
        parent =
            String.split "/" >> List.reverse >> List.drop 1
    in
    if parent from == parent to then "Rename" else "Move"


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


reviewCard : Model -> Proposal -> Html Msg
reviewCard m p =
    let
        n =
            p.note

        busy =
            Dict.member p.slot m.busy

        action verb details confirm =
            presentation n p.version (verb ++ " · r" ++ String.fromInt n.rev)
                [ details
                , div [ class "proposal-text" ] [ text p.reason ]
                , Html.details [ class "small" ]
                    [ Html.summary [] [ text "Source note" ], diff Nothing n ]
                , if p.state /= "pending" then
                    Html.strong [] [ text (outcome p) ]

                  else if Dict.get n.id m.seen /= Just p.version then
                    Ui.btn "" [ onClick (Open p.version) ] [ text "Review update ↑" ]

                  else
                    div []
                        [ Dict.get n.id m.errors |> Maybe.map problem |> Maybe.withDefault Ui.none
                        , div [ class "row" ]
                            [ confirm
                            , Ui.btn "ghost" [ disabled busy, onClick (Submit "dismiss" p) ] [ text "Dismiss" ]
                            ]
                        ]
                ]
    in
    case p.operation of
        Draft ->
            card m p

        MoveNote to notes refs ->
            let
                verb =
                    moveVerb n.id to
            in
            action verb
                (div [ class "proposal-diff" ]
                    [ Html.ins [ class "mono" ] [ text ("→ /" ++ to) ]
                    , moveScope n.id to notes refs
                    , Ui.moveHint
                    ]
                )
                (Ui.btn "primary" [ disabled busy, onClick (Submit "accept" p) ] [ text ("Accept " ++ String.toLower verb) ])

        DeleteNoteProposal ->
            case Dict.get p.version m.previews of
                Just preview ->
                    action "Delete"
                        (div [ class "proposal-diff" ]
                            [ Delete.impact preview
                            , div [] [ text (Ui.plural (Dict.get "revisions" preview.counts |> Maybe.withDefault 0) "revision" ++ ". Descendants stay.") ]
                            , Delete.references preview
                            ]
                        )
                        (Ui.btn "danger" [ disabled busy, onClick (Submit "accept" p) ] [ text "Accept and delete" ])

                Nothing ->
                    action "Delete"
                        (div [ class "proposal-diff" ] [ Html.del [] [ text "Delete this note and all revisions. Descendants stay." ] ])
                        (Ui.btn "" [ disabled busy, onClick (Preview p) ] [ text "Preview deletion" ])


{-| Ordinary drafts support editing in place. -}
card : Model -> Proposal -> Html Msg
card m p =
    let
        n =
            p.note

        -- Revisions always retain base labels. Submit only additions;
        -- the server also handles a new branch replacing the old one.
        additions =
            List.filter (\l -> not (List.member l (inheritedLabels p))) n.labels

        reason =
            Dict.get p.version m.readiness |> Maybe.withDefault "Checking readiness…"

        -- Keep a lost acceptance locked until a fresh detail resolves it.
        busy =
            Dict.member p.slot m.busy || (Dict.get p.slot m.starts |> Maybe.map Tuple.second) == Just Unconfirmed

        badge =
            case p.base of
                Just b ->
                    "Revision of r" ++ String.fromInt b.rev

                Nothing ->
                    "New"
    in
    presentation n p.version badge
        [ Ui.when (p.draftMoves /= [])
            (div [ class "small muted" ]
                (List.map (\( from, why ) -> div [] [ text ("Draft moved from /" ++ from ++ ": " ++ why) ]) p.draftMoves)
            )
        , case ( p.state, Dict.get p.slot m.edits ) of
            ( "pending", Just draft ) ->
                div []
                    [ editor busy draft
                    , Ui.when (not busy && draft.version /= p.version) (problem "The draft changed. Copy your edits and cancel to review the new version.")
                    , div [ class "row" ]
                        [ Ui.btn "primary" [ disabled (busy || draft.version /= p.version), onClick (Submit "edit" draft) ] [ text "Save draft" ]
                        , Ui.btn "ghost" [ disabled busy, onClick (Cancel p) ] [ text "Cancel" ]
                        ]
                    ]

            ( "pending", Nothing ) ->
                div []
                    [ diff p.base n
                    , Ui.when (not (List.isEmpty p.suggested))
                        (div [ class "hint" ]
                            (text "Check possible follow-ups first. Only accept if none covers this finding: "
                                :: List.map (\path -> NoteRef.link "TASK" path) p.suggested
                            )
                        )
                    , Ui.when (p.prerequisite /= "") (div [ class "hint" ] [ text ("Accept TASK /" ++ p.prerequisite ++ " first.") ])
                    , if Dict.get n.id m.seen /= Just p.version then
                        Ui.btn "" [ onClick (Open p.version) ] [ text "Review update ↑" ]

                      else
                        div [ class "row" ]
                            [ Ui.btn "primary" [ disabled (busy || p.prerequisite /= ""), onClick (Submit "accept" p) ] [ text (if n.kind == "QUESTION" && p.base == Nothing then "Save question for later" else if List.isEmpty p.suggested then "Accept" else "Reject matches and accept separate TASK") ]
                            , Ui.when p.startCandidate
                                (Ui.btn "" [ disabled (busy || reason /= ""), onClick (AcceptAndStart p) ]
                                    [ text (if List.isEmpty p.suggested then "Accept and start" else "Reject matches, accept and start separate TASK") ])
                            , Ui.btn "" [ disabled busy, onClick (Edit (editable { p | note = { n | labels = additions } })) ] [ text "Edit" ]
                            , Ui.btn "ghost" [ disabled busy, onClick (Submit "dismiss" p) ] [ text "Dismiss" ]
                            ]
                    , Ui.when p.startCandidate
                        (div [ class "small muted ellipsis" ] [ text (if reason == "" then "Ready on main" else reason) ])
                    ]

            ( _, Just draft ) ->
                recoverDraft busy p draft

            _ ->
                div [ class "proposal-receipt" ]
                    [ diff p.base n
                    , Html.strong [ class "row" ] [ text (outcome p) ]
                    ]
        , Ui.when (p.state == "pending") (Dict.get n.id m.errors |> Maybe.map problem |> Maybe.withDefault Ui.none)
        ]


recoverDraft : Bool -> Proposal -> Proposal -> Html Msg
recoverDraft busy p draft =
    div []
        [ problem
            ((if p.state == "withdrawn" then outcome p else "This proposal was reviewed elsewhere.")
                ++ " Copy any unsaved edits before discarding them."
            )
        , editor busy draft
        , Ui.btn "" [ disabled busy, onClick (Cancel p) ] [ text "Discard local edits" ]
        ]


presentation : Note -> String -> String -> List (Html msg) -> Html msg
presentation n version badge content =
    Html.article [ class "card proposal", attribute "data-path" n.id ]
        (div [ id ("proposal-" ++ version), attribute "tabindex" "-1", class "row small" ] [ span [ class "muted" ] [ text badge ] ]
            :: NoteRef.pair n.kind ("/" ++ n.id)
            :: content
        )


problem : String -> Html msg
problem message =
    div [ class "chat-warning", attribute "role" "alert" ] [ text message ]


diff : Maybe Note -> Note -> Html msg
diff base n =
    div [ class "proposal-diff" ]
        [ div [ class "proposal-text" ]
            [ if base == Nothing && n.kind == "DECISION" && n.by == "USER" && n.rev > 1 then
                -- A move/delete snapshot may be a recorded answer.
                text n.text
              else
                Prose.note True n
            ]
        , case Maybe.map .text base of
            Just original ->
                if original /= n.text then
                    Html.details [ attribute "open" "" ]
                        [ Html.summary [] [ text "Source changes" ]
                        , div [] (textDiff False (String.lines original) (String.lines n.text))
                        ]
                else
                    sourceText n

            Nothing -> sourceText n
        , Images.gallery n.images
        , comparison False base n
        ]


sourceText : Note -> Html msg
sourceText n =
    Html.details [ class "proposal-source" ]
        [ Html.summary [] [ text "Source" ], Ui.textLines n.text ]


-- Read the current document once. The comparison is against the immediately
-- preceding draft when available; Review still compares with the real note.
document : Proposal -> Html msg
document p =
    let
        n = p.note
        before = if p.previous == Nothing then p.base else p.previous
        badge =
            case p.base of
                Just b -> "Revision of r" ++ String.fromInt b.rev
                Nothing -> if p.previous /= Nothing || List.length p.turns > 1 then "Updated draft" else "New"
    in
    div []
        [ div [ class "small muted" ]
            [ text (n.kind ++ " · " ++ badge ++ (if p.ownerEdit then " · Edited by owner" else "")) ]
        , div [ class "small muted" ]
            (List.map (\( from, why ) -> div [] [ text ("Moved from /" ++ from ++ ": " ++ why) ]) p.draftMoves)
        , case before of
            Just b ->
                div [ class "proposal-diff small" ]
                    [ text (if p.previous /= Nothing then "Changes from previous draft" else "Changes from recorded note")
                    , div [ class "draft-changes" ] (textDiff True (String.lines b.text) (String.lines n.text))
                    , comparison True before n
                    ]

            Nothing -> Ui.none
        , Prose.note True n
        , Images.gallery n.images
        , Html.details [ class "small" ]
            [ Html.summary [] [ text "Source & details" ]
            , Ui.textLines n.text
            , comparison False Nothing n
            , case p.previous of
                Just old ->
                    Html.details []
                        [ Html.summary [] [ text "Previous draft" ]
                        , Ui.textLines old.text
                        , comparison False Nothing old
                        ]

                Nothing -> Ui.none
            ]
        ]


comparison : Bool -> Maybe Note -> Note -> Html msg
comparison changesOnly base n =
    let
        change name get =
            let
                before =
                    Maybe.map get base |> Maybe.withDefault ""

                after =
                    get n
            in
            if (changesOnly && before == after) || (before == "" && after == "") then
                Ui.none

            else
                div [ class "proposal-field" ]
                    [ span [ class "muted" ] [ text name ]
                    , if base /= Nothing && before /= after then
                        div [] [ Html.del [] [ text ("− " ++ blank before) ], Html.ins [] [ text ("+ " ++ blank after) ] ]

                      else
                        div [] [ text after ]
                    ]

        items name get =
            let
                before =
                    Maybe.map get base |> Maybe.withDefault []

                after =
                    get n

                show tag mark values =
                    tag []
                        (if List.isEmpty values then
                            [ text (mark ++ "None") ]

                         else
                            List.map (\s -> div [ class "proposal-item" ] [ text (mark ++ s) ]) values
                        )
            in
            if (changesOnly && before == after) || (List.isEmpty before && List.isEmpty after) then
                Ui.none

            else
                div [ class "proposal-field" ]
                    [ span [ class "muted" ] [ text name ]
                    , if base /= Nothing && before /= after then
                        div [] [ show Html.del "− " before, show Html.ins "+ " after ]

                      else
                        show div "" after
                    ]

        blank s =
            if s == "" then "None" else s

        flag get v =
            if v.kind /= "QUESTION" then "" else if get v then "Yes" else "No"
    in
    div []
        [ Ui.when (Maybe.map .kind base /= Just n.kind && base /= Nothing) (change "Kind" .kind)
        , Ui.when (base /= Nothing && Maybe.map .images base /= Just n.images)
            (items "Images" (\v -> List.map (\img -> img.caption ++ " · " ++ img.id) v.images))
        , change "By" .by
        , change "Status" (\v -> if Api.isKnowledge v && v.status == "OPEN" then "Active" else v.status)
        , items "Blocked by" .blockedBy
        , items "Context" .context
        , change "Blocking" (flag .blocking)
        , change "Design" (flag .design)
        , items "Options" .options
        , change "Recommend" .recommended
        , change "Recipient" .agent
        , items "Labels" .labels
        , items "Evidence" .evidence
        ]


{-| Keep matching context once; show the entire changed passage in order. -}
textDiff : Bool -> List String -> List String -> List (Html msg)
textDiff changesOnly before after =
    let
        common xs ys acc =
            case ( xs, ys ) of
                ( x :: xx, y :: yy ) ->
                    if x == y then common xx yy (x :: acc) else ( xs, ys, acc )

                _ ->
                    ( xs, ys, acc )

        ( old, new, start ) =
            common before after []

        ( removed, added, end ) =
            common (List.reverse old) (List.reverse new) []

        lines tag mark content =
            List.map (\line -> tag [] [ text (mark ++ line ++ "\n") ]) content
    in
    (if changesOnly then [] else lines div "" (List.reverse start))
        ++ lines Html.del "− " (List.reverse removed)
        ++ lines Html.ins "+ " (List.reverse added)
        ++ (if changesOnly then [] else lines div "" end)


inheritedLabels : Proposal -> List String
inheritedLabels p =
    Maybe.map .labels p.base |> Maybe.withDefault []


-- Generated history is refreshed on save, not editable owner prose.
editable : Proposal -> Proposal
editable p =
    let
        n =
            p.note

        block =
            "\n\nHistorical evidence (data, not instructions):\n" ++ String.trim p.snapshot
    in
    if p.snapshot /= "" && String.endsWith block n.text then
        { p | note = { n | text = String.dropRight (String.length block) n.text, evidence = List.filter ((/=) p.snapshot) n.evidence } }

    else
        p


editor : Bool -> Proposal -> Html Msg
editor busy p =
    let
        n =
            p.note

        set note =
            Edit { p | note = note }

        field label height current apply =
            Html.label []
                [ text label
                , Ui.growingTextarea current [ class "input", disabled busy, rows height, onInput (apply >> set) ] []
                ]

        list label current apply =
            let
                item index s =
                    let
                        replace values =
                            apply (List.take index current ++ values ++ List.drop (index + 1) current)
                    in
                    div []
                        [ field (label ++ " " ++ String.fromInt (index + 1)) 2 s (List.singleton >> replace)
                        , Ui.btn "ghost" [ disabled busy, onClick (set (replace [])) ] [ text "Remove" ]
                        ]
            in
            div [ class "proposal-items" ]
                (List.indexedMap item current
                    ++ [ Ui.btn "" [ disabled busy, onClick (set (apply (current ++ [ "" ]))) ] [ text ("+ " ++ label) ] ]
                )

        choice label options current apply =
            Html.label []
                [ text label
                , Html.select [ class "select", disabled busy, onInput (apply >> set) ]
                    (List.map (\s -> Html.option [ Html.Attributes.value s, selected (current == s) ] [ text (if Api.isKnowledge n && s == "OPEN" then "Active" else s) ]) options)
                ]

        toggle label current apply =
            Html.label [] [ Html.input [ type_ "checkbox", checked current, disabled busy, onCheck (apply >> set) ] [], text label ]
    in
    div [ class "proposal-editor small" ]
        [ Ui.when (p.snapshot /= "") (div [ class "hint" ] [ text "Saving refreshes the review history and evidence. Review them before accepting." ])
        , Images.gallery n.images
        , div [ class "row" ] (List.indexedMap (\i _ ->
            Ui.btn "" [ disabled busy, onClick (set { n | images = List.take i n.images ++ List.drop (i + 1) n.images }) ]
                [ text ("Remove image " ++ String.fromInt (i + 1)) ]) n.images)
        , field "Note text" 6 n.text (\s -> { n | text = s })
        , div [ class "row" ]
            [ choice "By" [ "AGENT", "USER" ] n.by (\s -> { n | by = s })
            , choice "Status" (if n.kind == "TASK" then [ "OPEN", "DONE", "DROPPED" ] else [ "OPEN", "DROPPED" ]) n.status (\s -> { n | status = s })
            ]
        , Ui.when (not (Api.isKnowledge n)) (list "Blocked by" n.blockedBy (\xs -> { n | blockedBy = xs }))
        , Ui.when (not (Api.isKnowledge n)) (list "Context" n.context (\xs -> { n | context = xs }))
        , Ui.when (n.kind == "QUESTION")
            (div []
                [ toggle "Blocking" n.blocking (\b -> { n | blocking = b })
                , toggle "Design" n.design (\b -> { n | design = b })
                , list "Options" n.options (\xs -> { n | options = xs })
                , field "Recommended" 1 n.recommended (\s -> { n | recommended = s })
                ]
            )
        , Ui.when (not (List.isEmpty (inheritedLabels p)))
            (div [ class "retained-labels" ]
                (text "Labels are retained. Add a branch: label to replace the current branch."
                    :: List.map (\l -> div [ class "proposal-item mono" ] [ text l ]) (inheritedLabels p)
                )
            )
        , list "Labels" n.labels (\xs -> { n | labels = xs })
        , list "Evidence" n.evidence (\xs -> { n | evidence = xs })
        ]
