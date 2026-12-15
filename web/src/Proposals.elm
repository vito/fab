module Proposals exposing (Model, Msg(..), init, panel, reference, update)

import Api exposing (Note, Proposal)
import Browser.Dom as Dom
import Dict exposing (Dict)
import Html exposing (Html, a, div, span, text)
import Html.Attributes exposing (attribute, checked, class, disabled, href, id, rows, selected, type_, value)
import Html.Events exposing (onCheck, onClick, onInput)
import Html.Keyed as Keyed
import Task
import Ui


type alias Model =
    { open : Bool
    , seen : Dict String String
    , edits : Dict String Proposal
    , errors : Dict String String
    , busy : List String
    }


init : Model
init =
    Model False Dict.empty Dict.empty Dict.empty []


type Msg
    = Open String
    | Close
    | Edit Proposal
    | Cancel String
    | Submit String Proposal
    | Saved String Proposal (Result Api.Error Proposal)
    | Focused


update : String -> List Proposal -> Msg -> Model -> ( Model, Cmd Msg )
update thread proposals msg m =
    case msg of
        Open version ->
            let
                -- Don't silently swap the version behind an Accept button
                -- while the owner is reading further down a long diff.
                seen =
                    List.foldl
                        (\p acc ->
                            if p.state == "pending" && (not m.open || p.version == version) then
                                Dict.insert p.note.id p.version acc

                            else
                                acc
                        )
                        m.seen
                        proposals
            in
            ( { m | open = True, seen = seen }, Dom.focus ("proposal-" ++ version) |> Task.attempt (always Focused) )

        Close ->
            ( { m | open = False }, Dom.focus "proposal-toggle" |> Task.attempt (always Focused) )

        Focused ->
            ( m, Cmd.none )

        Edit p ->
            ( { m | edits = Dict.insert p.note.id p m.edits }, Cmd.none )

        Cancel path ->
            ( { m | edits = Dict.remove path m.edits, errors = Dict.remove path m.errors }, Cmd.none )

        Submit action p ->
            ( { m | busy = p.version :: m.busy, errors = Dict.remove p.note.id m.errors }
            , Api.reviewProposal thread action p (Saved thread p)
            )

        Saved owner p result ->
            let
                done =
                    { m | busy = List.filter ((/=) p.version) m.busy }
            in
            if thread /= owner then
                ( m, Cmd.none )

            else
                case result of
                    Ok saved ->
                        update thread proposals (Cancel p.note.id) { done | seen = Dict.insert p.note.id saved.version done.seen }

                    Err e ->
                        ( { done | errors = Dict.insert p.note.id e.message m.errors }, Cmd.none )


reference : Proposal -> Html Msg
reference p =
    let
        n =
            p.note

        label =
            n.kind ++ " · /" ++ n.id
    in
    case p.state of
        "pending" ->
            Ui.btn "" [ class "proposal-ref", onClick (Open p.version) ] [ text (label ++ " → Review") ]

        "accepted" ->
            span [ class "proposal-ref small" ]
                [ a [ href (Api.memoryHref [ ( "note", n.id ) ]) ] [ text ("Accepted " ++ label) ]
                , Ui.when (n.kind == "TASK") (a [ href (Api.scopeHref n.id) ] [ text "Check readiness →" ])
                ]

        _ ->
            span [ class "proposal-ref small muted" ] [ text ("Dismissed " ++ label) ]


panel : Model -> List Proposal -> Html Msg
panel m proposals =
    let
        pending =
            List.filter (\p -> p.state == "pending") proposals
    in
    if not m.open || List.isEmpty pending then
        Ui.none

    else
        Html.aside [ class "proposal-panel", attribute "aria-label" "Pending proposals" ]
            [ div [ class "row" ]
                [ Html.h2 [ class "grow" ] [ text ("Proposals · " ++ String.fromInt (List.length pending)) ]
                , Ui.btn "ghost" [ onClick Close ] [ text "Close ×" ]
                ]
            , div [ class "small muted" ] [ text "Accept saves a note. Start is separate." ]
            , Keyed.node "div" [ class "proposal-cards" ] (List.map (\p -> ( p.version, card m p )) pending)
            ]


card : Model -> Proposal -> Html Msg
card m p =
    let
        n =
            p.note

        busy =
            List.member p.version m.busy

        badge =
            case p.base of
                Just b ->
                    "Revision of r" ++ String.fromInt b.rev

                Nothing ->
                    "New"
    in
    Html.article [ id ("proposal-" ++ p.version), class "card proposal", attribute "tabindex" "-1", attribute "data-path" n.id ]
        [ div [ class "row small" ] [ Ui.pill Ui.Green [] [ text n.kind ], span [ class "muted" ] [ text badge ] ]
        , Html.strong [ class "mono" ] [ text ("/" ++ n.id) ]
        , case Dict.get n.id m.edits of
            Just draft ->
                div []
                    [ editor busy draft
                    , Ui.when (draft.version /= p.version) (problem "The draft changed. Copy your edits and cancel to review the new version.")
                    , div [ class "row" ]
                        [ Ui.btn "primary" [ disabled (busy || draft.version /= p.version), onClick (Submit "edit" draft) ] [ text "Save draft" ]
                        , Ui.btn "ghost" [ disabled busy, onClick (Cancel n.id) ] [ text "Cancel" ]
                        ]
                    ]

            Nothing ->
                div []
                    [ diff p.base n
                    , Ui.when (p.prerequisite /= "") (div [ class "hint" ] [ text ("Accept TASK /" ++ p.prerequisite ++ " first.") ])
                    , if Dict.get n.id m.seen /= Just p.version then
                        Ui.btn "" [ onClick (Open p.version) ] [ text "Review update ↑" ]

                      else
                        div [ class "row" ]
                            [ Ui.btn "primary" [ disabled (busy || p.prerequisite /= ""), onClick (Submit "accept" p) ] [ text "Accept" ]
                            , Ui.btn "" [ disabled busy, onClick (Edit p) ] [ text "Edit" ]
                            , Ui.btn "ghost" [ disabled busy, onClick (Submit "dismiss" p) ] [ text "Dismiss" ]
                            ]
                    ]
        , Dict.get n.id m.errors |> Maybe.map problem |> Maybe.withDefault Ui.none
        ]


problem : String -> Html msg
problem message =
    div [ class "chat-warning", attribute "role" "alert" ] [ text message ]


diff : Maybe Note -> Note -> Html msg
diff base n =
    let
        change name get =
            let
                before =
                    Maybe.map get base |> Maybe.withDefault ""

                after =
                    get n
            in
            if before == "" && after == "" then
                Ui.none

            else
                div [ class "proposal-field" ]
                    [ span [ class "muted" ] [ text name ]
                    , if base /= Nothing && before /= after then
                        div [] [ Html.del [] [ text ("− " ++ blank before) ], Html.ins [] [ text ("+ " ++ blank after) ] ]

                      else
                        div [] [ text after ]
                    ]

        blank s =
            if s == "" then "None" else s

        flag get v =
            if v.kind /= "QUESTION" then "" else if get v then "Yes" else "No"
    in
    div [ class "proposal-diff" ]
        [ div [ class "proposal-text" ]
            (case base of
                Just b ->
                    textDiff (String.lines b.text) (String.lines n.text)

                Nothing ->
                    [ text n.text ]
            )
        , Ui.when (Maybe.map .kind base /= Just n.kind && base /= Nothing) (change "Kind" .kind)
        , change "By" .by
        , change "Status" .status
        , change "Blocked by" (.blockedBy >> String.join "\n")
        , change "Blocking" (flag .blocking)
        , change "Design" (flag .design)
        , change "Options" (.options >> String.join "\n")
        , change "Recommend" .recommended
        , change "Recipient" .agent
        , change "Labels" (.labels >> String.join "\n")
        , change "Evidence" (.evidence >> String.join "\n")
        ]


{-| Keep matching context once; show the entire changed passage in order. -}
textDiff : List String -> List String -> List (Html msg)
textDiff before after =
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
    lines div "" (List.reverse start)
        ++ lines Html.del "− " (List.reverse removed)
        ++ lines Html.ins "+ " (List.reverse added)
        ++ lines div "" end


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
                , Html.textarea [ class "input", disabled busy, rows height, value current, onInput (apply >> set) ] []
                ]

        list label current apply =
            field (label ++ " · one per line") 2 (String.join "\n" current)
                (String.lines >> apply)

        choice label options current apply =
            Html.label []
                [ text label
                , Html.select [ class "select", disabled busy, onInput (apply >> set) ]
                    (List.map (\s -> Html.option [ selected (current == s) ] [ text s ]) options)
                ]

        toggle label current apply =
            Html.label [] [ Html.input [ type_ "checkbox", checked current, disabled busy, onCheck (apply >> set) ] [], text label ]
    in
    div [ class "proposal-editor small" ]
        [ field "Note text" 6 n.text (\s -> { n | text = s })
        , div [ class "row" ]
            [ choice "By" [ "AGENT", "USER" ] n.by (\s -> { n | by = s })
            , choice "Status" (if n.kind == "TASK" then [ "OPEN", "DONE", "DROPPED" ] else [ "OPEN", "DROPPED" ]) n.status (\s -> { n | status = s })
            ]
        , Ui.when (n.kind /= "DECISION") (list "Blocked by" n.blockedBy (\xs -> { n | blockedBy = xs }))
        , Ui.when (n.kind == "QUESTION")
            (div []
                [ toggle "Blocking" n.blocking (\b -> { n | blocking = b })
                , toggle "Design" n.design (\b -> { n | design = b })
                , list "Options" n.options (\xs -> { n | options = xs })
                , field "Recommended" 1 n.recommended (\s -> { n | recommended = s })
                ]
            )
        , list "Labels" n.labels (\xs -> { n | labels = xs })
        , list "Evidence" n.evidence (\xs -> { n | evidence = xs })
        ]
