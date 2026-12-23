module ModelPicker exposing (Search, compact, default, describe, unsupportedEffort, view)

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


selectedModel : List CatalogModel -> ModelChoice -> Maybe CatalogModel
selectedModel models choice =
    let
        exact m =
            m.model == choice.model && m.provider == choice.provider

        -- A resolved route names the provider the catalogue leaves to be
        -- inferred from the model.
        inferred m =
            m.model == choice.model && m.provider == "" && m.group == choice.provider
    in
    List.filter exact models ++ List.filter inferred models |> List.head


unsupportedEffort : List CatalogModel -> ModelChoice -> Bool
unsupportedEffort models choice =
    choice.effort /= "" && choice.model /= ""
        && (selectedModel models choice
                |> Maybe.map (\m -> not (List.member choice.effort m.efforts))
                |> Maybe.withDefault False
           )


{-| While saving, a closed menu stays closed but an open one keeps taking
effort changes, for the owner to queue. canReset offers the engine's default.
-}
type alias Config msg =
    { label : String, busy : Bool, saving : Bool, canReset : Bool, search : Search -> msg, choose : ModelChoice -> msg }


view : Config msg -> List CatalogModel -> Search -> ModelChoice -> Html msg
view config =
    picker False config.choose config


{-| Keep the menu open while adjusting effort: a native select can emit an
input event for each arrow key, not just the final selection.
-}
compact : (ModelChoice -> msg) -> Config msg -> List CatalogModel -> Search -> ModelChoice -> Html msg
compact =
    picker True


picker : Bool -> (ModelChoice -> msg) -> Config msg -> List CatalogModel -> Search -> ModelChoice -> Html msg
picker inMenu adjust config models search choice =
    let
        picked =
            selectedModel models choice

        -- Nothing is known about a route outside the loaded catalogue, so
        -- offer what the server accepts for it.
        levels =
            case picked of
                Just m ->
                    m.efforts

                Nothing ->
                    if choice.model /= "" && List.isEmpty models then
                        []
                    else
                        [ "none", "minimal", "low", "medium", "high", "xhigh", "max" ]

        -- Show a restored value even while the catalog loads. If it is no
        -- longer offered, let the owner change it back to Default.
        savedLevel =
            if choice.effort /= "" && not (List.member choice.effort levels) then
                [ Html.option [ value choice.effort, selected True, disabled True ] [ text (effortLabel choice.effort) ] ]
            else
                []

        choose m =
            config.choose (ModelChoice m.model (if picked == Just m then choice.provider else m.provider) (if List.member choice.effort m.efforts then choice.effort else ""))

        open =
            search /= Nothing && not config.busy

        { query, index } =
            Maybe.withDefault { query = "", index = 0 } search

        results =
            if not open then
                []

            else if query == "" then
                case picked of
                    Just m ->
                        if inMenu then m :: List.filter ((/=) m) models else models

                    Nothing ->
                        models

            else
                List.filter (matches (String.words (String.toLower query))) models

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
                "Enter" ->
                    D.field "ctrlKey" D.bool
                        |> D.andThen (\ctrl ->
                            if inMenu && ctrl then
                                -- The conversation form handles Send. Don't select
                                -- the highlighted result or submit implicitly.
                                D.succeed { message = config.search search, stopPropagation = False, preventDefault = True }
                            else
                                handle (List.drop index results |> List.head |> Maybe.map choose |> Maybe.withDefault (config.search search))
                           )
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
                    , span [ class "model-provider" ]
                        [ Ui.when (inMenu && picked == Just m) (Ui.icon Icon.check), text m.groupName ]
                    ]
                , div [ class "model-detail" ] [ text (details m) ]
                ]

        input =
            Html.input
                ([ id "model-input", class "input", attribute "role" "combobox", attribute "aria-label" config.label
                 , attribute "autocomplete" "off", attribute "aria-autocomplete" "list"
                 , attribute "aria-expanded" (if open then "true" else "false")
                 , disabled config.busy, value query, title (describe choice)
                 , attribute "aria-description" (describe choice)
                 , placeholder (if open then "Filter by name, ID or provider…" else if current == "" then "Default model" else "")
                 , onInput filter
                 , Events.custom "keydown"
                    (D.field "isComposing" D.bool |> D.andThen (\composing ->
                        if composing then D.fail "composing" else D.field "key" D.string |> D.andThen keydown))
                 ]
                    ++ (if inMenu then [] else
                            [ onFocus (filter ""), onBlur (config.search Nothing)
                            , onClick (if open then config.search search else filter "")
                            ]
                       )
                    ++ (if open then [ attribute "aria-controls" "model-options" ] else [])
                    ++ (if List.isEmpty results then [] else [ attribute "aria-activedescendant" (optionId index) ])
                ) []

        clear =
            Html.button
                [ class (if inMenu then "link-btn" else "link-btn model-clear"), type_ "button", disabled config.busy
                , title "Reset model and effort to engine defaults"
                , attribute "aria-label" (if inMenu then "Reset model and effort" else "Clear model")
                , commit (config.choose default) ]
                [ if inMenu then text "Reset" else Ui.icon Icon.x ]

        effort =
            Html.label [ class (if inMenu then "model-effort" else "field") ]
                [ span [ class "field-label" ] [ text "Effort" ]
                , Html.select [ class "select", attribute "aria-label" "Effort"
                    , disabled (config.busy || (List.isEmpty levels && (picked == Nothing || List.isEmpty savedLevel)))
                    , title "Default inherits the engine’s reasoning setting. None clears it, but the provider may still enable reasoning."
                    , onInput (\s -> adjust { choice | effort = s }) ]
                    (List.map (\level -> Html.option [ value level, selected (choice.effort == level) ] [ text (effortLabel level) ]) ("" :: levels)
                        ++ savedLevel
                    )
                ]

        options =
            Html.node "model-options"
                [ id "model-options", attribute "role" "listbox", attribute "aria-label" "Models", Html.Attributes.tabindex -1
                , attribute "data-index" (String.fromInt index), attribute "data-query" query
                -- Keep focus in the input through a click on a result.
                , Events.preventDefaultOn "mousedown" (D.succeed ( config.search search, True ))
                ]
                (if List.isEmpty results then
                    [ div [ attribute "role" "status" ] [ text (if List.isEmpty models then "No models available" else "No matching models") ] ]
                 else
                    List.indexedMap option results
                )
    in
    if inMenu then
        div [ class "model-compact" ]
            [ Html.button
                [ type_ "button", class "model-trigger", disabled config.busy, title (describe choice)
                , attribute "aria-label" (config.label ++ " and effort: " ++ describe choice)
                , attribute "aria-haspopup" "dialog", attribute "aria-expanded" (if open then "true" else "false")
                -- Unlike disabled, this keeps the focus a selection returns.
                , attribute "aria-disabled" (if config.saving && not open then "true" else "false")
                , commit (if open || config.saving then config.search Nothing else filter "")
                ]
                [ span [ class "ellipsis" ] [ text (if current == "" then "Default model" else current) ]
                , Ui.when (choice.provider /= "") (span [ class "muted ellipsis" ] [ text provider ])
                , span [ class "muted" ] [ text (if choice.effort == "" then "Default effort" else effortLabel choice.effort) ]
                , Ui.icon Icon.chevronDown
                ]
            , if open then
                Html.node "model-menu"
                    [ attribute "role" "dialog", attribute "aria-label" (config.label ++ " and effort")
                    , Events.on "dismiss" (D.succeed (config.search Nothing))
                    ]
                    [ input, options, div [ class "model-settings" ] [ effort, Ui.when (config.canReset && choice /= default) clear ] ]
              else
                Ui.none
            ]

    else
        div [ class "model-picker" ]
            [ div [ class "model-field field" ]
                [ Html.label [ class "field-label", Html.Attributes.for "model-input" ]
                    [ Ui.icon Icon.bot, text (if provider == "" then "Model" else "Model · " ++ provider) ]
                , input
                , span [ class "model-current", attribute "aria-hidden" "true" ] [ text current ]
                , if config.canReset && choice.model /= "" then
                    clear
                  else
                    span [ class "model-hint" ] [ Ui.icon Icon.search ]
                ]
            , effort
            , Ui.when open options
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
