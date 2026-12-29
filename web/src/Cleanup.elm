module Cleanup exposing (actions, github, modal, pull)

{-| The shared Delete and Abandon preview. Each operation supplies its own
permanent effects, available cleanup choices and confirmation requirements.
-}

import Api
import Html exposing (Html, a, div, h2, span, text)
import Html.Attributes exposing (attribute, class, href, rel, target)
import Html.Events exposing (on, onClick)
import Icon exposing (Icon)
import Json.Decode as D
import Ui exposing (Tone(..))


{-| boot.js turns a click on the backdrop into cancel.
-}
modal : Icon -> String -> String -> msg -> List (Html msg) -> Html msg
modal icon title root close body =
    Html.node "modal-backdrop"
        [ class "modal-backdrop", on "cancel" (D.succeed close) ]
        [ div
            [ class "modal"
            , attribute "role" "dialog"
            , attribute "aria-label" (String.toLower title ++ " " ++ root)
            ]
            [ div [ class "modal-head" ]
                [ span [ class "modal-icon tone-red" ] [ Ui.icon icon ]
                , div [ class "grow" ]
                    [ h2 [] [ text title ]
                    , div [ class "mono muted" ] [ text root ]
                    ]
                , Ui.btn "ghost" [ class "btn-icon", onClick close, attribute "aria-label" "close" ] [ Ui.icon Icon.x ]
                ]
            , div [ class "modal-body" ] body
            ]
        ]


github : Bool -> List (Html msg) -> Html msg
github checked rows =
    div [ class "delete-sec" ]
        (div [ class "delete-sec-title" ]
            [ Ui.icon Icon.gitPullRequest
            , text (if checked then "On GitHub" else "On GitHub, as fab recorded it")
            ]
            :: rows
        )


pull : Api.DeletePull -> Html msg
pull pr =
    let
        label =
            text (pr.repo ++ "#" ++ String.fromInt pr.number)
    in
    div [ class "row" ]
        [ if pr.url /= "" then a [ href pr.url, target "_blank", rel "noopener" ] [ label ] else label
        , Ui.pill (if pr.state == "MERGED" then Purple else if pr.state == "OPEN" then Green else Muted) []
            [ text (String.toLower pr.state ++ (if pr.draft then " · draft" else "")) ]
        ]


actions : Maybe (Html msg) -> msg -> Html msg -> Html msg
actions field close primary =
    div [ class "modal-actions" ]
        [ Maybe.withDefault (span [ class "grow" ] []) field
        , Ui.btn "ghost" [ onClick close ] [ text "Cancel" ]
        , primary
        ]
