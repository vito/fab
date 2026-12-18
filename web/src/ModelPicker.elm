module ModelPicker exposing (Search, default, describe, view)

{-| Only the choice belongs to the draft. Focus, filtering and arrow keys
change the transient search without changing the route sent on creation.
-}

import Api exposing (CatalogModel, ModelChoice)
import Html exposing (Html, div, span, text)
import Html.Attributes exposing (attribute, class, disabled, id, placeholder, selected, title, type_, value)
import Html.Events as Events exposing (onBlur, onClick, onFocus, onInput)
import Icon
import Json.Decode as D
import Ui


type alias Search =
    Maybe { query : String, index : Int }


default : ModelChoice
default =
    ModelChoice "" "" ""


describe : ModelChoice -> String
describe choice =
    (if choice.model == "" then "Default model" else choice.model)
        ++ (if choice.provider == "" then "" else " via " ++ choice.provider)
        ++ (if choice.effort == "" then "" else " · effort: " ++ choice.effort)


matches : List String -> CatalogModel -> Bool
matches words m =
    let
        haystack =
            String.toLower (String.join " " [ m.model, m.name, m.groupName, m.group, m.provider ])
    in
    List.all (\word -> String.contains word haystack) words


view :
    { label : String, busy : Bool, search : Search -> msg, choose : ModelChoice -> msg }
    -> List CatalogModel -> Search -> ModelChoice -> Html msg
view config models search choice =
    let
        picked =
            List.filter (\m -> m.model == choice.model && m.provider == choice.provider) models |> List.head

        levels =
            picked |> Maybe.map .efforts |> Maybe.withDefault [ "none", "minimal", "low", "medium", "high", "xhigh", "max" ]

        choose m =
            config.choose (ModelChoice m.model m.provider (if List.member choice.effort m.efforts then choice.effort else ""))

        open =
            search /= Nothing && not config.busy

        { query, index } =
            Maybe.withDefault { query = "", index = 0 } search

        results =
            if open then
                List.filter (matches (String.words (String.toLower query))) models
            else
                []

        filter s =
            config.search (Just { query = s, index = 0 })

        move delta =
            config.search (Just { query = query, index = clamp 0 (max 0 (List.length results - 1)) (index + delta) })

        keydown key =
            let
                handle msg =
                    D.succeed { message = msg, stopPropagation = True, preventDefault = True }
            in
            case key of
                "ArrowDown" -> handle (if open then move 1 else filter "")
                "ArrowUp" -> handle (move -1)
                "Escape" -> if open then handle (config.search Nothing) else D.fail "closed"
                "Enter" -> handle (List.drop index results |> List.head |> Maybe.map choose |> Maybe.withDefault (config.search search))
                _ -> D.fail "typing"

        provider =
            Maybe.map .groupName picked |> Maybe.withDefault choice.provider

        current =
            Maybe.map .name picked |> Maybe.withDefault choice.model

        optionId i =
            "model-option-" ++ String.fromInt i

        -- Commit synchronously, like onInput, so a subsequent effort change
        -- cannot write the previous route back before the next frame.
        commit msg =
            Events.stopPropagationOn "click" (D.succeed ( msg, True ))

        option i m =
            div
                [ id (optionId i), attribute "role" "option"
                , attribute "aria-selected" (if i == index then "true" else "false")
                , title (m.model ++ " · " ++ m.groupName)
                , commit (choose m)
                ]
                [ div [ class "model-name" ]
                    [ span [ class "ellipsis" ] [ text m.name ]
                    , span [ class "model-provider" ] [ text m.groupName ]
                    ]
                , div [ class "model-detail" ] [ text (details m) ]
                ]
    in
    div [ class "model-picker" ]
        [ div [ class "model-field field" ]
            [ Html.label [ class "field-label", Html.Attributes.for "model-input" ]
                [ Ui.icon Icon.bot, text (if provider == "" then "Model" else "Model · " ++ provider) ]
            , Html.input
                ([ id "model-input", class "input", attribute "role" "combobox", attribute "aria-label" config.label
                 , attribute "autocomplete" "off", attribute "aria-autocomplete" "list"
                 , attribute "aria-expanded" (if open then "true" else "false")
                 , disabled config.busy, value query, title (describe choice)
                 , attribute "aria-description" (describe choice)
                 , placeholder (if open then "Filter by name, ID or provider…" else if current == "" then "Default model" else "")
                 , onFocus (filter ""), onInput filter, onBlur (config.search Nothing)
                 , onClick (if open then config.search search else filter "")
                 , Events.custom "keydown"
                    (D.field "isComposing" D.bool |> D.andThen (\composing ->
                        if composing then D.fail "composing" else D.field "key" D.string |> D.andThen keydown))
                 ]
                    ++ (if open then [ attribute "aria-controls" "model-options" ] else [])
                    ++ (if List.isEmpty results then [] else [ attribute "aria-activedescendant" (optionId index) ])
                ) []
            , span [ class "model-current", attribute "aria-hidden" "true" ] [ text current ]
            , if choice.model /= "" then
                Html.button [ class "link-btn model-clear", type_ "button", disabled config.busy
                    , title "Reset model and effort to engine defaults", attribute "aria-label" "Clear model", commit (config.choose default) ] [ Ui.icon Icon.x ]
              else
                span [ class "model-hint" ] [ Ui.icon Icon.search ]
            ]
        , Html.label [ class "field" ]
            [ span [ class "field-label" ] [ text "Effort" ]
            , Html.select [ class "select", attribute "aria-label" "Effort", disabled (config.busy || List.isEmpty levels)
                , title "Default inherits the engine’s reasoning setting. None requests reasoning off."
                , onInput (\s -> config.choose { choice | effort = s }) ]
                (List.map (\level -> Html.option [ value level, selected (choice.effort == level) ] [ text (effortLabel level) ]) ("" :: levels))
            ]
        , if open then
            Html.node "model-options"
                [ id "model-options", attribute "role" "listbox", attribute "aria-label" "Models"
                , attribute "data-index" (String.fromInt index), attribute "data-query" query
                -- Keep focus in the input through a click on a result.
                , Events.preventDefaultOn "mousedown" (D.succeed ( config.search search, True ))
                ]
                (if List.isEmpty results then
                    [ div [ attribute "role" "status" ] [ text (if List.isEmpty models then "No models available" else "No matching models") ] ]
                 else
                    List.indexedMap option results
                )
          else
            Ui.none
        ]


effortLabel : String -> String
effortLabel level =
    case level of
        "" -> "Default"
        "xhigh" -> "X-High"
        _ -> String.toUpper (String.left 1 level) ++ String.dropLeft 1 level


details : CatalogModel -> String
details m =
    String.join " · " <| List.filter ((/=) "")
        [ m.model
        , if m.contextWindow >= 1000000 then
            String.fromFloat (toFloat m.contextWindow / 1000000) ++ "M context"
          else if m.contextWindow > 0 then
            String.fromInt (m.contextWindow // 1000) ++ "K context"
          else
            ""
        , if m.inputPrice > 0 || m.outputPrice > 0 then
            "$" ++ String.fromFloat m.inputPrice ++ " / $" ++ String.fromFloat m.outputPrice ++ " per M"
          else
            ""
        , if m.recommended then "recommended" else ""
        ]
