module NoteView exposing (dependencies, inspect, status, readyCard, readyRow, revision, start, waiting)

import Api
import Html exposing (Html, details, div, span, summary, text)
import Html.Attributes exposing (attribute, class, title)
import Html.Events exposing (onClick)
import Icon
import NoteRef
import Prose
import Ui
import When


revision : Int -> { a | rev : Int, updatedAt : Int } -> String
revision now n =
    "rev " ++ String.fromInt n.rev ++ " · " ++ When.ago now n.updatedAt


inspect : String -> Html msg
inspect path =
    NoteRef.read path [ class "link-btn", title "Read note & revision history", attribute "aria-label" "Read note & history" ] [ Ui.icon Icon.history, text "Read note" ]


readyBadge : Html msg
readyBadge =
    Ui.pill Ui.Purple [] [ Ui.icon Icon.rocket, text "Ready" ]


status : { a | kind : String, status : String, ready : Bool, blocked : Bool } -> Html msg
status n =
    if n.ready then
        readyBadge
    else if n.blocked then
        Ui.pill Ui.Red [] [ Ui.icon Icon.ban, text "blocked" ]
    else if n.status == "DROPPED" then
        Ui.pill Ui.Muted [] [ text "dropped" ]
    else if n.kind == "TASK" && n.status == "DONE" then
        Ui.pill Ui.Green [] [ text "done" ]
    else
        Ui.none


waiting : Int -> Html msg
waiting count =
    Ui.when (count > 0) (span [ class "inbox-impact" ] [ Ui.icon Icon.zap, text (String.fromInt count ++ " waiting") ])


readyRow : Api.Ready -> Html msg
readyRow r =
    NoteRef.row "TASK" r.id
        [ Html.strong [ class "ellipsis" ] [ text (Prose.titleText r.title r.brief) ]
        , waiting r.waiting
        ]


start : String -> Api.Ready -> msg -> Html msg
start variant r action =
    Ui.btn variant [ onClick action, attribute "data-start" r.id, title ("Fill the composer to start a workstream at " ++ r.id) ] [ Ui.icon Icon.play, text "Start…" ]


readyCard : Api.Ready -> Html msg -> Html msg -> List (Html msg) -> msg -> Html msg
readyCard r path meta actions launch =
    div [ class "ready-card", attribute "data-ready" r.id ]
        [ div [ class "row" ] [ span [ class "grow" ] [ path ], readyBadge ]
        , Prose.task False r.title (r.briefIndent ++ r.brief)
        , div [ class "ready-meta" ] [ span [ class "grow" ] [ text (String.join ", " r.repos) ], meta ]
        , div [ class "ready-foot" ] (actions ++ [ span [ class "grow" ] [], start "primary" r launch ])
        ]


-- A Ready response names direct edges. While the detail is loading, show
-- those paths without inferring kinds or routes from the transitive count.
dependencies : List String -> Int -> Maybe Api.NoteHistory -> Html msg
dependencies paths total history =
    let
        blockers =
            Maybe.map .blockers history |> Maybe.withDefault []

        ( direct, indirect ) =
            Maybe.map .waiting history |> Maybe.withDefault [] |> List.partition (\d -> d.via == "")

        entry downstream d =
            NoteRef.read d.id [ class "dependency" ]
                [ NoteRef.row d.kind d.id [ Html.strong [] [ Prose.compact d.kind False d.title ] ]
                , Ui.when (downstream && d.blockers > 1)
                    (span [ class "small muted" ] [ text ("+" ++ Ui.plural (d.blockers - 1) "blocker") ])
                , Ui.icon Icon.chevronRight
                ]

        via d =
            [ div [ class "small muted" ] [ text "Via ", NoteRef.link d.viaKind d.via ]
            , entry True d
            ]
    in
    div [ class "dependencies" ]
        [ Ui.when (not (List.isEmpty blockers))
            (div []
                (Html.strong [] [ Ui.icon Icon.lock, text (" Waiting on " ++ String.fromInt (List.length blockers)) ]
                    :: List.map (entry False) blockers
                )
            )
        , Ui.when (total > 0)
            (div []
                [ div [ class "row" ]
                    [ waiting total
                    , Ui.when (total > List.length paths) (span [ class "small muted" ] [ text (String.fromInt (List.length paths) ++ " directly") ])
                    ]
                , div []
                    (if List.isEmpty direct then
                        List.map (\path -> NoteRef.read path [ class "dependency mono" ] [ text path ]) paths
                     else
                        List.map (entry True) direct
                    )
                , Ui.when (not (List.isEmpty indirect))
                    (details [ class "indirect", attribute "data-fold" "indirect" ]
                        (summary [] [ text (String.fromInt (List.length indirect) ++ " more indirectly") ]
                            :: List.concatMap via indirect
                        )
                    )
                ]
            )
        ]
