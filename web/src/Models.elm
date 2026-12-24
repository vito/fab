module Models exposing (Search, closed, describe, get, label, set, settings, unsupported, view)

{-| The model of each stage's agents, as one control for Start, Settings and
the workstream's page. Deliver runs none; the reporter's stands apart, since
a report follows every route.
-}

import Api exposing (CatalogModel, ModelChoice, Models)
import Html exposing (Html, div, span, text)
import Html.Attributes exposing (attribute, class, title)
import Icon exposing (Icon)
import ModelPicker
import Ui


settings : List String
settings =
    [ "build", "gate", "report" ]


label : String -> String
label setting =
    if setting == "report" then
        "Report"

    else
        Ui.phaseLabel setting


icon : String -> Icon
icon setting =
    if setting == "report" then
        Icon.scrollText

    else
        Ui.phaseIcon setting


agents : String -> String
agents setting =
    case setting of
        "build" ->
            "The builder and any replacement"

        "gate" ->
            "Every finder and the editor"

        _ ->
            "The reporter. A builder’s own private report uses Build’s."


get : String -> Models -> ModelChoice
get setting models =
    case setting of
        "build" ->
            models.build

        "gate" ->
            models.gate

        _ ->
            models.report


set : String -> ModelChoice -> Models -> Models
set setting choice models =
    case setting of
        "build" ->
            { models | build = choice }

        "gate" ->
            { models | gate = choice }

        _ ->
            { models | report = choice }


describe : Models -> String
describe models =
    let
        short choice =
            if choice == ModelPicker.default then
                "engine default"

            else
                ModelPicker.describe choice
    in
    if models.build == models.gate && models.gate == models.report then
        if models.build == ModelPicker.default then
            "Engine default"

        else
            ModelPicker.describe models.build

    else
        List.map (\s -> label s ++ ": " ++ short (get s models)) settings |> String.join ", "


unsupported : List CatalogModel -> Models -> Bool
unsupported catalog models =
    List.any (\s -> ModelPicker.unsupportedEffort catalog (get s models)) settings


{-| The one open menu, by its setting.
-}
type alias Search =
    ( String, ModelPicker.Search )


closed : Search
closed =
    ( "", Nothing )


{-| view is a row for each setting. saved is the choice before editing: it
stays on offer even if the catalogue lacks it. choose also says which menu
stays open, since adjusting effort doesn't close it.
-}
view :
    { busy : Bool, search : Search, toSearch : Search -> msg, choose : Search -> String -> ModelChoice -> msg }
    -> List CatalogModel
    -> List { setting : String, saved : ModelChoice, choice : ModelChoice, note : Html msg }
    -> Html msg
view config catalog rows =
    let
        row { setting, saved, choice, note } =
            div [ class "model-row", attribute "data-setting" setting ]
                [ span [ class "model-setting", title (agents setting) ] [ Ui.icon (icon setting), text (label setting) ]
                , span [ class "model-note" ] [ note ]
                , ModelPicker.view (config.choose config.search setting)
                    { label = label setting ++ " model"
                    , busy = config.busy
                    , saving = False
                    , canReset = True
                    , search = \search -> config.toSearch ( setting, search )
                    , choose = config.choose closed setting
                    }
                    (offering saved catalog)
                    (if Tuple.first config.search == setting then Tuple.second config.search else Nothing)
                    choice
                ]
    in
    div [ class "model-rows", attribute "role" "group", attribute "aria-label" "Models" ] (List.map row rows)


{-| A saved explicit route need not be in the catalogue. Keep it selectable
for effort-only edits without turning it into an inferred one.
-}
offering : ModelChoice -> List CatalogModel -> List CatalogModel
offering saved models =
    let
        same m =
            m.model == saved.model && m.provider == saved.provider

        explicit =
            models
                |> List.filter (\m -> m.group == saved.provider && m.model == saved.model)
                |> List.head
    in
    if saved.model == "" || List.any same models then
        models

    else
        case explicit of
            Just m ->
                { m | provider = saved.provider, groupName = m.groupName ++ " (explicit)" } :: models

            Nothing ->
                let
                    group =
                        if saved.provider == "" then "Inferred" else saved.provider

                    levels =
                        [ "none", "minimal", "low", "medium", "high", "xhigh", "max" ]
                in
                CatalogModel saved.model saved.provider saved.provider group saved.model 0 0 0 False levels :: models
