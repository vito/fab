module Proposals exposing (Model, Msg(..), Starts, detail, document, held, init, invalidate, navigator, reconcile, resume, canSubmit, target, uncertain, update)

import Api exposing (Note, Operation(..), Proposal, revisesText)
import Delete
import Dict exposing (Dict)
import Html exposing (Html, a, div, span, text)
import Html.Attributes exposing (attribute, checked, class, disabled, href, id, rows, selected, type_)
import Html.Events exposing (onCheck, onClick, onInput)
import Html.Keyed as Keyed
import Html.Lazy as Lazy
import Icon
import Images
import NoteIndex
import NoteReader
import NoteRef
import Prose
import Related
import Set exposing (Set)
import Ui


type alias Model =
    { folded : Set Int
    , seen : Dict Int String
    , edits : Dict Int Proposal
    , errors : Dict Int String
    , busy : Dict Int Int -- slot to request, not proposal version
    , previews : Dict String Api.DeletePreview
    , starts : Starts
    , readiness : Dict String String
    , targets : Dict String Api.SteerTarget
    , finished : Dict Int Bool -- the owner has seen that this steer reopens done work
    , cursor : String
    , polling : Maybe Int
    }


type alias Starts =
    Dict Int ( Proposal, Start )


-- Restore only outstanding Accept and start requests here. The parent
-- separately parks unsaved inputs. Never carry deletion confirmations.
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
    Model Set.empty Dict.empty Dict.empty Dict.empty Dict.empty Dict.empty Dict.empty Dict.empty Dict.empty Dict.empty "" Nothing


type Msg
    = Fold Int Bool
    | ReviewUpdate Proposal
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
    | Readiness Int (Result Api.Error (Maybe Api.Readiness))
    | CheckAcceptance


uncertain : Model -> Bool
uncertain m =
    List.any (Tuple.second >> (==) Unconfirmed) (Dict.values m.starts)


-- Settled or not, these still have something to finish here.
held : Model -> List Int
held m =
    Dict.keys m.edits ++ Dict.keys (Dict.filter (\_ ( _, status ) -> status /= Started) m.starts)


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
                        { acc | starts = Dict.remove p.slot acc.starts, errors = Dict.insert p.slot "Draft changed. Start was not sent." acc.errors }

                    else
                        { acc | starts = Dict.insert p.slot ( p, NotAccepted ) acc.starts }

                _ ->
                    acc
    in
    List.foldl resolve m proposals


-- First presentation establishes the baseline for each append-only slot.
-- Neither navigation nor a refresh can acknowledge a live replacement.
reviewed : Model -> Proposal -> Bool
reviewed m p =
    Dict.get p.slot m.seen == Just p.version


-- Finishing changes what an approval means. If that happens in front of the
-- owner, the button under the pointer must not become a reopening one.
finishedSince : Model -> Proposal -> Bool
finishedSince m p =
    isDone m p && Dict.get p.slot m.finished /= Just True


isDone : Model -> Proposal -> Bool
isDone m p =
    (Dict.get p.version m.targets |> Maybe.map .phase) == Just "done"


pendingSteer : Proposal -> Bool
pendingSteer p =
    case p.operation of
        SteerWorkstream _ ->
            p.state == "pending"

        _ ->
            False


-- The first phase we show sets the baseline. A workstream that starts again
-- needs a fresh review if it finishes once more.
observe : List Proposal -> Model -> Model
observe proposals m =
    let
        baseline p acc =
            if pendingSteer p && Dict.member p.version m.targets then
                Dict.update p.slot (Maybe.map ((&&) (isDone m p)) >> Maybe.withDefault (isDone m p) >> Just) acc

            else
                acc
    in
    { m | finished = List.foldl baseline m.finished proposals }


detail : Int -> String -> Maybe (List Proposal) -> List Proposal -> Model -> ( Model, Cmd Msg )
detail serial thread previous proposals oldModel =
    let
        initial = Dict.fromList (List.map (\p -> ( p.slot, p.version )) proposals)
        m = { oldModel | seen = Dict.union oldModel.seen initial }
    in
    if Maybe.map (List.map .version) previous /= Just (List.map .version proposals) then
        update serial thread proposals RefreshReadiness m
    else
        ( m, Cmd.none )


-- Keep targets: they belong to a draft version, and sending rechecks the
-- workstream anyway. Clearing them would only make Send flicker.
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

        Fold slot folded ->
            ( { m | folded = (if folded then Set.insert else Set.remove) slot m.folded }, Cmd.none )

        ReviewUpdate p ->
            ( { m
                | seen = Dict.insert p.slot p.version m.seen
                , finished = Dict.insert p.slot (isDone m p) m.finished
                , errors = if pendingSteer p then Dict.remove p.slot m.errors else m.errors -- why this review was needed
              }
            , Cmd.none
            )

        RefreshReadiness ->
            update serial thread proposals PollReadiness (invalidate m)

        PollReadiness ->
            let
                candidates =
                    List.filter .startCandidate proposals

                steers =
                    List.filter pendingSteer proposals

                known values =
                    List.all (\p -> Dict.member p.version values)

                cursor =
                    if known m.readiness candidates && known m.targets steers then m.cursor else ""
            in
            if m.polling == Nothing && not (List.isEmpty candidates && List.isEmpty steers) then
                ( { m | polling = Just serial }, Api.proposalReadiness thread cursor (Readiness serial) )

            else
                ( m, Cmd.none )

        Readiness request result ->
            if m.polling /= Just request then
                ( m, Cmd.none )

            else
                case result of
                    Ok (Just ready) ->
                        ( observe proposals { m | readiness = ready.reasons, targets = ready.targets, cursor = ready.cursor, polling = Nothing }, Cmd.none )

                    Ok Nothing ->
                        ( { m | polling = Nothing }, Cmd.none )

                    Err _ ->
                        ( invalidate m, Cmd.none )

        Edit p ->
            ( { m | edits = Dict.insert p.slot p m.edits }, Cmd.none )

        Cancel p ->
            ( { m | edits = Dict.remove p.slot m.edits, errors = Dict.remove p.slot m.errors }, Cmd.none )

        Preview p ->
            ( { m | busy = Dict.insert p.slot serial m.busy, errors = Dict.remove p.slot m.errors }
            , Api.deletePreview "note" p.note.id (Previewed thread serial p)
            )

        Previewed owner attempt p result ->
            let
                done =
                    { m | busy = Dict.remove p.slot m.busy }

                failed message =
                    ( { done | errors = Dict.insert p.slot message m.errors }, Cmd.none )
            in
            if owner /= thread || Dict.get p.slot m.busy /= Just attempt then
                ( m, Cmd.none )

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
            submit serial thread proposals m False action p

        AcceptAndStart p ->
            submit serial thread proposals m True "accept" p

        RetryStart p ->
            if Dict.get p.slot m.starts == Just ( p, Starting ) then
                ( m, Cmd.none )
            else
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
                        update serial thread proposals (Cancel p) { done | seen = Dict.insert p.slot saved.version done.seen }

                    else
                        -- Only the submitted edit was acknowledged.
                        ( done, Cmd.none )

                Err e ->
                    if current && start && (e.status < 400 || e.status >= 500) then
                        -- Reconcile against the persisted acceptance, not just
                        -- the path. A lost reply must never launch work.
                        ( { done | starts = Dict.insert p.slot ( p, Unconfirmed ) m.starts }, Cmd.none )

                    else if current then
                        let
                            -- The parent fetches detail now. If the send did
                            -- land, its receipt replaces this.
                            message =
                                if pendingSteer p && (e.status < 400 || e.status >= 500) then
                                    "Not confirmed: " ++ e.message ++ ". Checking. Sending this draft again can’t send it twice."

                                else
                                    e.message
                        in
                        ( { done | errors = Dict.insert p.slot message m.errors, previews = Dict.remove p.version m.previews }, Cmd.none )

                    else
                        ( m, Cmd.none )


-- The DOM can deliver another activation before the disabled or replaced
-- button paints. Don't supersede an outstanding request (and its receipt).
submit : Int -> String -> List Proposal -> Model -> Bool -> String -> Proposal -> ( Model, Cmd Msg )
submit serial thread proposals m start action p =
    let
        current candidate =
            candidate.slot == p.slot && candidate.state == "pending" && candidate.version == p.version

        starts =
            if start then
                Dict.insert p.slot ( p, Accepting serial ) m.starts
            else
                Dict.remove p.slot m.starts

        token =
            Dict.get p.version m.previews |> Maybe.map .token |> Maybe.withDefault ""

        receive =
            Saved thread serial p start
    in
    if not (canSubmit m p && List.any current proposals) then
        ( m, Cmd.none )
    else
        ( { m | busy = Dict.insert p.slot serial m.busy, errors = Dict.remove p.slot m.errors, starts = starts }
        , case p.operation of
            SteerWorkstream s -> Api.reviewSteer thread action p s receive
            _ -> Api.reviewProposal thread action p token receive
        )


canSubmit : Model -> Proposal -> Bool
canSubmit m p =
    reviewed m p && not (Set.member p.slot m.folded || busySlot m p)


busySlot : Model -> Proposal -> Bool
busySlot m p =
    Dict.member p.slot m.busy || (Dict.get p.slot m.starts |> Maybe.map Tuple.second) == Just Unconfirmed


receiptLink : Bool -> String -> String -> Html msg
receiptLink editing url label =
    a (href url :: Related.protect editing) [ text label ]


readinessLink : Bool -> Note -> Html msg
readinessLink editing n =
    receiptLink editing (Api.scopeHref n.id ++ "&reviewed=" ++ Api.revisionKey n) "Check readiness →"


target : Int -> String
target slot =
    "draft-" ++ String.fromInt slot


proposalLabel : Proposal -> Html msg
proposalLabel p =
    let
        n = p.note
        source = NoteRef.pair n.kind ("/" ++ n.id)
    in
    case p.operation of
        Draft -> source
        MoveNote to _ _ -> span [] [ text (moveVerb n.id to ++ " "), source, text (" → /" ++ to) ]
        DeleteNoteProposal -> span [] [ text "Delete ", source ]
        SteerWorkstream s ->
            span []
                [ text (if p.state == "pending" then "Proposed steer · " else "Steer · ")
                , span [ class "mono" ] [ text ("/" ++ s.workstream) ]
                ]


navigator : (Int -> msg) -> Model -> List Proposal -> Html msg
navigator jump m proposals =
    let
        references p =
            let
                item key style suffix =
                    ( key ++ String.fromInt p.slot
                    , Ui.btn "" [ class style, onClick (jump p.slot) ] [ proposalLabel p, span [] [ text suffix ] ]
                    )

                recovery key suffix =
                    [ item key "proposal-ref recovery" suffix ]
            in
            if p.state == "pending" then
                [ item "pending" "proposal-ref" (if p.operation == Draft then "· Proposed → Review" else "→ Review") ]
            else
                -- A lost reply can leave both an unsaved rewrite and a
                -- failed start at one accepted slot. Keep both reachable.
                (if Dict.member p.slot m.edits then recovery "edit" "· Unsaved edits" else [])
                    ++ (case Dict.get p.slot m.starts |> Maybe.map Tuple.second of
                            Just (Failed _) -> recovery "start" "· Check start"
                            Just Unconfirmed -> recovery "start" "· Check acceptance"
                            _ -> []
                       )
    in
    case List.concatMap (withReceipt m >> references) proposals of
        [] -> Ui.none
        items -> Keyed.node "nav" [ class "proposal-refs", attribute "aria-label" "Review proposals" ] items


state : Proposal -> String
state p =
    case p.state of
        "accepted" -> "Accepted"
        "sent" -> "Sent"
        "withdrawn" -> "Withdrawn by chief"
        "pending" -> "Proposed"
        _ -> "Dismissed"


revision : Proposal -> String
revision p =
    let
        updated changed = if changed || List.length p.turns > 1 then "Updated draft" else "New"
    in
    case p.operation of
        SteerWorkstream s ->
            if p.state == "pending" then updated (s.previous /= Nothing) else ""

        _ ->
            if p.operation /= Draft || p.state == "accepted" then
                "r" ++ String.fromInt p.note.rev
            else
                case p.base of
                    Just b -> "Revision of r" ++ String.fromInt b.rev
                    Nothing -> updated (p.previous /= Nothing)


-- A start receipt can arrive before the detail read catches up.
withReceipt : Model -> Proposal -> Proposal
withReceipt m p =
    case Dict.get p.slot m.starts of
        Just ( saved, _ ) ->
            if saved.state == "accepted" then saved else p

        Nothing -> p


document : (Msg -> msg) -> Model -> Proposal -> Maybe (Html msg) -> Html msg -> Html msg
document send m original answer extra =
    let
        p = withReceipt m original
        folded = Set.member p.slot m.folded
        replaced = p.state == "pending" && not (reviewed m p)
        changed = replaced || p.state == "pending" && finishedSince m p
        slotName =
            case p.operation of
                SteerWorkstream s -> "steer:" ++ s.workstream
                _ -> p.note.id
        about = List.filter ((/=) "") [ revision p, if p.ownerEdit then "Edited by owner" else "" ]
        edit = Dict.get p.slot m.edits
        toggle = onClick (send (Fold p.slot (not folded)))
        review =
            case edit of
                Just draft ->
                    Html.map send (editForm m p draft)

                Nothing ->
                    div []
                        [ reviewBody m p
                        , if p.state /= "pending" then
                            Html.map send (receipt m p)
                          else if changed then
                            Ui.btn "" [ onClick (send (ReviewUpdate p)) ] [ text "Review update ↑" ]
                          else
                            div []
                                [ Ui.when (p.operation == Draft && p.note.blockedBy /= [])
                                    (div [ class "small" ] [ text ("Blocked by: " ++ String.join ", " p.note.blockedBy) ])
                                , Maybe.withDefault Ui.none answer
                                , Html.map send (actions (answer /= Nothing) m p)
                                ]
                        ]
    in
    -- Adjacent tool calls can lose their anchors independently. Never let
    -- the DOM reuse one slot's focused form or buttons for another slot.
    Keyed.node "section" [ class "chat-document", attribute "data-draft" slotName, attribute "data-version" p.version ]
        [ ( target p.slot
          , div []
            [ Html.button
                [ class "draft-heading", id (target p.slot), type_ "button", toggle
                , attribute "aria-expanded" (if folded then "false" else "true")
                ]
                [ Ui.icon Icon.chevronRight, proposalLabel p
                , Ui.when (not (pendingSteer p)) (span [ class "small" ] [ text (state p) ])
                , span [ class "small muted" ] [ text (String.join " · " about) ]
                , Ui.when (folded && edit /= Nothing) (span [ class "small" ] [ text "Unsaved edits" ])
                , Ui.when changed (span [ class "draft-changed small" ] [ text (if replaced then "Draft changed" else "Workstream finished") ])
                ]
            , if folded then
                Ui.none
              else
                div [ class "draft-review" ]
                    [ review
                    , Ui.when (p.state == "pending") (Dict.get p.slot m.errors |> Maybe.map problem |> Maybe.withDefault Ui.none)
                    , Html.map send (startReceipt m p)
                    , extra
                    , Ui.btn "ghost" [ class "draft-collapse", toggle ] [ Ui.icon Icon.chevronRight, text "Collapse" ]
                    ]
            ]
          )
        ]


receipt : Model -> Proposal -> Html Msg
receipt m p =
    let
        n = p.note
        saved =
            case p.operation of
                DeleteNoteProposal -> text ("Deleted /" ++ n.id)
                MoveNote to _ _ ->
                    NoteRef.read to []
                        [ text (moveVerb n.id to ++ (if revisesText p then "d and revised /" else "d /") ++ n.id ++ " → ")
                        , NoteRef.pair n.kind ("/" ++ to)
                        ]
                SteerWorkstream _ -> Ui.none
                Draft ->
                    div [ class "row" ]
                        [ NoteRef.read n.id [] [ text "Accepted ", proposalLabel p ]
                        , Ui.when (n.kind == "TASK" && not (Dict.member p.slot m.starts))
                            (readinessLink (not (Dict.isEmpty m.edits)) n)
                        ]
    in
    div [ class "proposal-receipt small", attribute "role" "status" ]
        [ case ( p.state, p.operation ) of
            ( "sent", SteerWorkstream s ) ->
                -- Enqueued is all we know here, not read or acted on.
                div [ class "row" ]
                    [ text ("Sent to the factory · event " ++ String.fromInt s.event)
                    , receiptLink (not (Dict.isEmpty m.edits)) (Api.wsHref s.workstream) "Open workstream →"
                    ]
            ( "withdrawn", _ ) -> text p.withdrawal
            ( _, SteerWorkstream _ ) -> text "Dismissed. Nothing was sent."
            ( "accepted", _ ) -> saved
            _ -> text ("Dismissed /" ++ n.id)
        ]


startReceipt : Model -> Proposal -> Html Msg
startReceipt m p =
    let
        check message =
            div [] [ problem message, Ui.btn "" [ onClick CheckAcceptance ] [ text "Refresh status" ] ]
        editingOther = not (Dict.isEmpty m.edits)
    in
    case Dict.get p.slot m.starts |> Maybe.map Tuple.second of
        Just Unconfirmed -> check "Acceptance unconfirmed. Start was not sent."
        Just Watching -> check "Still pending. Start was not sent."
        Just NotAccepted -> problem "The reviewed version was not accepted. Start was not sent."
        Just Starting -> text "Starting workstream…"
        Just Started -> receiptLink editingOther (Api.wsHref p.note.id) "Workstream started →"
        Just (Failed message) ->
            div []
                [ problem message
                , div [ class "row" ]
                    [ readinessLink editingOther p.note
                    , Ui.btn "" [ onClick (RetryStart p) ] [ text "Retry Start" ]
                    ]
                ]
        _ -> Ui.none


moveVerb : String -> String -> String
moveVerb from to =
    if NoteIndex.parent from == NoteIndex.parent to then "Rename" else "Move"


reviewBody : Model -> Proposal -> Html msg
reviewBody m p =
    case p.operation of
        Draft -> Lazy.lazy draftBody p
        SteerWorkstream s ->
            div []
                [ steerTarget (not (Dict.isEmpty m.edits)) (Dict.get p.version m.targets) s
                , Lazy.lazy steerBody s
                ]
        _ -> operationBody m p


-- Name the work, not only its path: two targets can sit side by side.
steerTarget : Bool -> Maybe Api.SteerTarget -> Api.Steer -> Html msg
steerTarget editing current s =
    let
        path =
            Maybe.map .path current |> Maybe.withDefault s.workstream

        title =
            Maybe.map .title current |> Maybe.withDefault ""
    in
    div [ class "row small steer-target" ]
        [ text "To"
        , a (href (Api.wsHref path) :: Related.protect editing) [ Ui.icon Icon.gitBranch, text (if title == "" then "/" ++ path else title) ]
        , Maybe.map .phase current |> Maybe.andThen (\phase -> if phase == "" then Nothing else Just (Ui.phasePill phase)) |> Maybe.withDefault Ui.none
        ]


steerBody : Api.Steer -> Html msg
steerBody s =
    let
        numbered =
            List.indexedMap (\i img -> String.fromInt (i + 1) ++ ". " ++ img.caption ++ " · " ++ img.id)

        changed old =
            div [ class "proposal-diff small" ]
                [ Html.strong [] [ text "Changes from previous draft" ]
                , div [ class "draft-changes" ] (textDiff (String.lines old.text) (String.lines s.text))
                , Ui.when (old.images /= s.images)
                    (div [ class "draft-changes" ] (text "Images\n" :: textDiff (numbered old.images) (numbered s.images)))
                ]

        previous old =
            Html.details [] [ Html.summary [] [ text "Previous draft" ], Ui.textLines old.text, Images.gallery old.images ]
    in
    div []
        [ Maybe.map changed s.previous |> Maybe.withDefault Ui.none
        , div [ class "steer-message proposal-text" ] [ Prose.markdown s.text, Images.gallery s.images ]
        , Html.details [ class "draft-details small" ]
            [ Html.summary [] [ text "Details" ]
            , Maybe.map previous s.previous |> Maybe.withDefault Ui.none
            , Html.details [ class "proposal-source" ] [ Html.summary [] [ text "Source" ], Ui.textLines s.text ]
            ]
        ]


-- What Send does now, and whether it can.
consequence : Maybe Api.SteerTarget -> ( Bool, String )
consequence current =
    case Maybe.map (\t -> ( t.phase, t.waiting )) current of
        Nothing -> ( False, "Checking workstream…" )
        Just ( "", _ ) -> ( False, "This workstream no longer exists. This can’t be sent." )
        Just ( "abandoned", _ ) -> ( False, "This workstream was abandoned and can’t be restarted. This can’t be sent." )
        Just ( "intake", _ ) -> ( True, "Send adds this to the brief before the builder starts." )
        Just ( "build", True ) -> ( True, "Send adds this to the brief. The builder is waiting on a blocking question and gets it when work resumes." )
        Just ( "build", False ) -> ( True, "Send adds this to the brief and passes it to the builder." )
        Just ( "failed", _ ) -> ( True, "Send adds this to the brief and resumes Build." )
        Just ( "done", _ ) -> ( True, "This workstream is done. Sending adds this to the brief and reopens it in Build." )
        Just ( phase, _ ) -> ( True, "Send adds this to the brief and returns the work from " ++ Ui.phaseLabel phase ++ " to Build." )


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


operationBody : Model -> Proposal -> Html msg
operationBody m p =
    let
        n = p.note
        impact =
            case p.operation of
                MoveNote to notes refs ->
                    div []
                        [ Ui.when (n.kind == "DECISION" && n.status /= "DROPPED" && NoteIndex.parent n.id /= NoteIndex.parent to)
                            (div [] [ text "Inherited by briefs under ", Ui.mono ("/" ++ NoteIndex.parent to)
                                    , text " instead of ", Ui.mono ("/" ++ NoteIndex.parent n.id), text "." ])
                        , moveScope n.id to notes refs
                        , Ui.moveHint
                        ]

                DeleteNoteProposal ->
                    case Dict.get p.version m.previews of
                        Just preview ->
                            div []
                                [ Delete.impact preview
                                , div [] [ text (Ui.plural (Dict.get "revisions" preview.counts |> Maybe.withDefault 0) "revision" ++ ". Descendants stay.") ]
                                , Delete.references preview
                                ]

                        Nothing -> Html.del [] [ text "Delete this note and all revisions. Descendants stay." ]

                _ -> Ui.none
    in
    div []
        [ div [ class "proposal-text" ] [ text p.reason ]
        , div [ class "proposal-diff" ] [ impact ]
        , if revisesText p then
            Lazy.lazy draftBody { p | previous = Nothing }
          else
            Html.details [ class "small" ]
                [ Html.summary [] [ text "Source note" ]
                , if n.kind == "DECISION" && n.by == "USER" && n.rev > 1 then
                    -- A move/delete snapshot may be a recorded answer.
                    div [] [ Ui.textLines n.text, Images.gallery n.images ]
                  else
                    fullBody n
                , metadata n
                ]
        ]


fullBody : Note -> Html msg
fullBody n =
    div [ class "note-body proposal-text" ] (NoteReader.fullContent True 0 n)


metadata : Note -> Html msg
metadata n =
    div [ class "note-body small" ]
        [ comparison Nothing n
        , NoteReader.extras 0 True n
        ]


changes : String -> Note -> Note -> Html msg
changes heading before n =
    div [ class "proposal-diff small" ]
        [ Html.strong [] [ text heading ]
        , div [ class "draft-changes" ] (textDiff (String.lines before.text) (String.lines n.text))
        , comparison (Just before) n
        ]


draftBody : Proposal -> Html msg
draftBody p =
    let
        n = p.note
        previous old =
            Html.details []
                [ Html.summary [] [ text "Previous draft" ]
                , Ui.textLines old.text, Images.gallery old.images, metadata old
                ]
    in
    div []
        [ div [ class "small muted" ]
            (List.map (\( from, why ) -> div [] [ text ("Draft moved from /" ++ from ++ ": " ++ why) ]) p.draftMoves)
        , case p.previous of
            Just old -> changes "Changes from previous draft" old n
            Nothing -> Ui.none
        , fullBody n
        , case p.base of
            Just base -> changes ("Changes from recorded note · r" ++ String.fromInt base.rev) base n
            Nothing -> Ui.none
        , Html.details [ class "draft-details small" ]
            [ Html.summary [] [ text "Details" ]
            , metadata n
            , Maybe.map previous p.previous |> Maybe.withDefault Ui.none
            , sourceText n
            ]
        ]


editForm : Model -> Proposal -> Proposal -> Html Msg
editForm m p draft =
    let
        busy = Dict.member p.slot m.busy
        stale = not busy && draft.version /= p.version
        ( steering, blank ) =
            case draft.operation of
                SteerWorkstream s -> ( True, String.trim s.text == "" )
                _ -> ( False, False )
    in
    if p.state /= "pending" then
        div [] [ reviewBody m p, receipt m p, recoverDraft busy p draft ]
    else
        div []
            [ Ui.when steering (div [ class "small muted" ] [ text "Your edits aren’t saved yet. Save, then review and send." ])
            , editor busy draft
            , Ui.when stale (problem "The draft changed. Copy your edits and cancel to review the new version.")
            , Ui.when (stale && steering) (div [] [ Html.strong [ class "small" ] [ text "Latest saved draft" ], reviewBody m p ])
            , div [ class "row" ]
                [ Ui.btn "primary" [ disabled (busy || blank || draft.version /= p.version), onClick (Submit "edit" draft) ] [ text "Save draft" ]
                , Ui.btn "ghost" [ disabled busy, onClick (Cancel p) ] [ text "Cancel" ]
                ]
            ]


actions : Bool -> Model -> Proposal -> Html Msg
actions answering m p =
    let
        n = p.note
        additions = List.filter (\l -> not (List.member l (inheritedLabels p))) n.labels
        reason = Dict.get p.version m.readiness |> Maybe.withDefault "Checking readiness…"
        ( sendable, effect ) = consequence (Dict.get p.version m.targets)
        busy = busySlot m p
        confirm style msg name = Ui.btn style [ disabled busy, onClick msg ] [ text name ]
        acceptLabel =
            if n.kind == "QUESTION" && p.base == Nothing then "Save question for later"
            else if List.isEmpty p.suggested then "Accept"
            else "Reject matches and accept separate TASK"
        controls =
            case p.operation of
                MoveNote to _ _ ->
                    let
                        verb = moveVerb n.id to
                    in
                    [ confirm "primary" (Submit "accept" p)
                        (if revisesText p then verb ++ " and revise" else "Accept " ++ String.toLower verb)
                    , confirm "" (Edit p) "Edit"
                    ]
                DeleteNoteProposal ->
                    if Dict.member p.version m.previews then
                        [ Ui.btn "danger" [ class "confirm-delete", disabled busy, onClick (Submit "accept" p) ]
                            [ Ui.icon Icon.trash2, text "Accept and delete" ]
                        ]
                    else
                        [ confirm "" (Preview p) "Preview deletion" ]
                SteerWorkstream _ ->
                    -- The request carries what this button said, never the
                    -- phase as it is by the time of the click.
                    [ Ui.btn "primary" [ disabled (busy || not sendable), onClick (Submit (if isDone m p then "reopen" else "send") p) ]
                        [ text (if isDone m p then "Reopen and steer" else "Send steer") ]
                    , confirm "" (Edit p) "Edit"
                    ]
                Draft ->
                    [ Ui.when (not answering)
                        (Ui.btn "primary" [ disabled (busy || p.prerequisite /= ""), onClick (Submit "accept" p) ] [ text acceptLabel ])
                    , Ui.when p.startCandidate
                        (Ui.btn "" [ disabled (busy || reason /= ""), onClick (AcceptAndStart p) ]
                            [ text (if List.isEmpty p.suggested then "Accept and start" else "Reject matches, accept and start separate TASK") ])
                    , confirm "" (Edit (editable { p | note = { n | labels = additions } })) "Edit"
                    ]
    in
    div []
        [ if p.operation == Draft && not answering then
            div [ class "small" ]
                [ Ui.when (n.status /= "OPEN") (Html.strong [] [ text n.status ])
                , Ui.when (n.kind == "QUESTION")
                    (div [] [ text (if n.blocking then "Blocking question" else "Nonblocking question")
                            , text (if n.options == [] then "" else " · " ++ String.join " / " n.options)
                            , text (if n.recommended == "" then "" else " · recommends " ++ n.recommended)
                            ])
                , Ui.when p.startCandidate (div [] [ text ("Accept saves only. Start launches on main · " ++ String.join ", " (List.filter (String.startsWith "repo:") n.labels)) ])
                ]
          else if pendingSteer p then
            div [ class "small steer-effect" ] [ text effect ]
          else Ui.none
        , Ui.when (p.suggested /= [])
            (div [ class "hint" ]
                (text "Check possible follow-ups first. Only accept if none covers this finding: "
                    :: List.map (\path -> NoteRef.link "TASK" path) p.suggested
                )
            )
        , Ui.when (p.prerequisite /= "") (div [ class "hint" ] [ text ("Accept TASK /" ++ p.prerequisite ++ " first.") ])
        , div [ class "row" ] (controls ++ [ confirm "ghost" (Submit "dismiss" p) "Dismiss" ])
        , Ui.when p.startCandidate (div [ class "small muted" ] [ text (if reason == "" then "Ready on main" else reason) ])
        ]


recoverDraft : Bool -> Proposal -> Proposal -> Html Msg
recoverDraft busy p draft =
    div []
        [ problem
            ((case p.state of
                "withdrawn" -> state p ++ "."
                "sent" -> "This steer was sent without your unsaved edits."
                _ -> "This proposal was reviewed elsewhere."
             )
                ++ " Copy any unsaved edits before discarding them."
            )
        , editor busy draft
        , Ui.btn "" [ disabled busy, onClick (Cancel p) ] [ text "Discard local edits" ]
        ]


problem : String -> Html msg
problem message =
    div [ class "chat-warning", attribute "role" "alert" ] [ text message ]


sourceText : Note -> Html msg
sourceText n =
    Html.details [ class "proposal-source" ]
        [ Html.summary [] [ text "Source" ], Ui.textLines n.text ]


-- The reader already renders options, labels and evidence. Include those
-- fields here only for a comparison, where removals matter too.
comparison : Maybe Note -> Note -> Html msg
comparison base n =
    let
        change name get =
            let
                before =
                    Maybe.map get base |> Maybe.withDefault ""

                after =
                    get n
            in
            if before == after then
                Ui.none

            else
                div [ class "proposal-field" ]
                    [ span [ class "muted" ] [ text name ]
                    , if base /= Nothing then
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
            if before == after then
                Ui.none

            else
                div [ class "proposal-field" ]
                    [ span [ class "muted" ] [ text name ]
                    , if base /= Nothing then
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
        , change "Recipient" .agent
        , Ui.when (base /= Nothing || List.isEmpty n.options) (change "Recommend" .recommended)
        , Ui.when (base /= Nothing)
            (div []
                [ items "Options" .options
                , items "Labels" .labels
                , items "Evidence" .evidence
                ]
            )
        ]


-- Show the whole changed passage, without repeating the surrounding document.
textDiff : List String -> List String -> List (Html msg)
textDiff before after =
    let
        trim xs ys =
            case ( xs, ys ) of
                ( x :: xx, y :: yy ) ->
                    if x == y then trim xx yy else ( xs, ys )

                _ -> ( xs, ys )

        ( old, new ) = trim before after
        ( removed, added ) = trim (List.reverse old) (List.reverse new)

        lines tag mark content =
            List.map (\line -> tag [] [ text (mark ++ line ++ "\n") ]) (List.reverse content)
    in
    lines Html.del "− " removed ++ lines Html.ins "+ " added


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

        body = field "Note text" 6 n.text (\s -> { n | text = s })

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
            steer next =
                Edit { p | operation = SteerWorkstream next }
        in
        div [ class "proposal-editor small" ]
            [ Html.label []
                [ text "Message"
                , Ui.growingTextarea s.text [ class "input", disabled busy, rows 8, onInput (\body_ -> steer { s | text = body_ }) ] []
                ]
            , Images.gallery s.images
            , removals s.images (\images -> steer { s | images = images })
            ]

      MoveNote _ _ _ ->
        div [ class "proposal-editor small" ] [ Images.gallery n.images, body ]

      DeleteNoteProposal ->
        div [ class "proposal-editor small" ] [ Images.gallery n.images, body ]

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
