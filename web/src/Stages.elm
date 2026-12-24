module Stages exposing (all, describe, outcome, toggle, view)

{-| The stages a workstream runs, as one control for Start and for the
workstream's page. Build or Gate must run, and Deliver needs both.
-}

import Html exposing (Html, div, input, label, span, text)
import Html.Attributes exposing (attribute, checked, class, classList, disabled, title, type_)
import Html.Events exposing (onClick)
import Icon
import Ui


all : List String
all =
    [ "build", "gate", "deliver" ]


describe : List String -> String
describe =
    List.map Ui.phaseLabel >> String.join " → "


{-| toggle turns a stage on or off, along with those that depend on it.
-}
toggle : String -> List String -> List String
toggle stage stages =
    let
        wanted s =
            if List.member stage stages then
                s /= stage && s /= "deliver" && List.member s stages

            else
                stage == "deliver" || s == stage || List.member s stages
    in
    List.filter wanted all


{-| outcome says when a new workstream with these stages is done.
-}
outcome : List String -> String
outcome stages =
    if List.member "deliver" stages then
        "Done when the PR merges."

    else if List.member "gate" stages && List.member "build" stages then
        "Done when review passes. PRs are left as they are."

    else if List.member "build" stages then
        "Done when the builder finishes. PRs are left as they are, unreviewed."

    else
        "Reviews these PRs and reports. Changes nothing."


{-| view is the control. locked says why a stage can't change, if it can't.
-}
view : { busy : Bool, locked : String -> Maybe String, choose : List String -> msg } -> List String -> Html msg
view { busy, locked, choose } stages =
    let
        -- One of these always runs.
        last stage =
            List.filter ((/=) "deliver") stages == [ stage ]

        choice i stage =
            let
                on =
                    List.member stage stages

                reason =
                    case locked stage of
                        Just why ->
                            Just why

                        Nothing ->
                            if last stage then
                                Just "Build or Gate must run"

                            else
                                Nothing
            in
            [ Ui.when (i > 0) (span [ class "stage-arrow", attribute "aria-hidden" "true" ] [ Ui.icon Icon.arrowRight ])
            , label [ class "stage-choice", class (Ui.toneClass (Ui.toneOfPhase stage)), classList [ ( "on", on ), ( "locked", reason /= Nothing ) ], title (Maybe.withDefault "" reason) ]
                [ input [ type_ "checkbox", checked on, disabled (busy || reason /= Nothing), onClick (choose (toggle stage stages)) ] []
                , Ui.icon (Ui.phaseIcon stage)
                , text (Ui.phaseLabel stage)
                ]
            ]
    in
    div [ class "stages", attribute "role" "group", attribute "aria-label" "Stages" ]
        (List.indexedMap choice all |> List.concat)
