module Notifications exposing (Model, Msg, init, update, view)

{-| What you told a workstream's agents, who has it, and taking it back. The
page's own composer sends the first one; Replace edits one in place.
-}

import Api exposing (Notification)
import Html exposing (Html, div, span, text)
import Html.Attributes exposing (attribute, class, disabled, rows, type_)
import Html.Events exposing (onClick, onInput, onSubmit)
import Html.Keyed as Keyed
import Icon
import Ui
import When exposing (Clock)


type alias Model =
    { edit : Maybe ( Int, String )
    , busy : Bool
    , error : String
    }


type Msg
    = Edit Int String
    | Cancel
    | Replace String
    | Withdraw Int
    | Finished (Result Api.Error ())


init : Model
init =
    { edit = Nothing, busy = False, error = "" }


{-| update says whether the workstream should be read again.
-}
update : String -> Msg -> Model -> ( Model, Cmd Msg, Bool )
update ws msg model =
    if model.busy && not (isResult msg) then
        ( model, Cmd.none, False )

    else
        case msg of
            Edit id s ->
                ( { model | edit = Just ( id, s ), error = "" }, Cmd.none, False )

            Cancel ->
                ( init, Cmd.none, False )

            Replace was ->
                case model.edit of
                    Just ( id, s ) ->
                        if String.trim s == "" || String.trim s == String.trim was then
                            ( model, Cmd.none, False )

                        else
                            ( { model | busy = True, error = "" }
                            , Api.notify { workstreams = [ ws ], text = String.trim s, replaces = id } (Result.map (always ()) >> Finished)
                            , False
                            )

                    Nothing ->
                        ( model, Cmd.none, False )

            Withdraw id ->
                ( { model | busy = True, error = "" }, Api.withdrawNotification id Finished, False )

            Finished (Ok ()) ->
                ( init, Cmd.none, True )

            Finished (Err e) ->
                -- Another page may have withdrawn it first.
                ( { model | busy = False, error = e.message }, Cmd.none, True )


isResult : Msg -> Bool
isResult msg =
    case msg of
        Finished _ ->
            True

        _ ->
            False


{-| refused are the agents whose engine can't add to a turn underway.
-}
view : { clock : Clock, agents : List Api.Agent, refused : List String } -> List Notification -> Model -> Html Msg
view { clock, agents, refused } all model =
    let
        ( active, past ) =
            List.partition (\n -> n.withdrawnAt == Nothing) all

        name handle fallback =
            List.filter (\ag -> ag.handle == handle) agents |> List.head |> Maybe.map Api.role |> Maybe.withDefault fallback

        -- Two gate rounds can have a finder of the same name.
        list names =
            List.foldr (\x xs -> if List.member x xs then xs else x :: xs) [] names |> String.join ", "

        status n =
            let
                got =
                    List.map .handle n.deliveries

                working =
                    List.filter (\ag -> List.member ag.state [ "RUNNING", "WAITING_INPUT" ] && not (List.member ag.handle got)) agents

                ( unreachable, waiting ) =
                    List.partition (\ag -> List.member ag.handle refused) working
            in
            [ if List.isEmpty got then
                ""

              else
                "In context: " ++ list (List.map (\d -> name d.handle (Api.role d)) n.deliveries)
            , if List.isEmpty waiting || n.withdrawnAt /= Nothing then
                ""

              else
                "Waiting for a model step: " ++ list (List.map Api.role waiting)
            , if List.isEmpty unreachable || n.withdrawnAt /= Nothing then
                ""

              else
                "Can’t reach while running on this Dagger: " ++ list (List.map Api.role unreachable)
            , if n.withdrawnAt /= Nothing then
                if List.isEmpty got then "No agent had it" else ""

              else if not (List.isEmpty got && List.isEmpty working) then
                ""

              else
                "Agents get it when they next run"
            ]
                |> List.filter ((/=) "")
                |> String.join " · "

        ended n =
            if n.withdrawnAt == Nothing then
                ""

            else if n.replacedBy /= 0 then
                "Replaced · "

            else if n.finished then
                "Ended with the work · "

            else
                "Withdrawn · "

        body n controls =
            ( String.fromInt n.id
            , div [ class "notice", attribute "data-notification" (String.fromInt n.id) ]
                [ Ui.icon Icon.bell
                , div [ class "grow" ]
                    [ div [ class "prose" ] [ text n.text ]
                    , div [ class "hint" ] [ text (ended n ++ status n) ]
                    ]
                , Ui.timeAgo clock n.createdAt
                , div [ class "notice-actions" ] controls
                ]
            )

        row n =
            case model.edit of
                Just ( id, s ) ->
                    if id == n.id then
                        ( String.fromInt n.id
                        , Html.form [ class "notice", onSubmit (Replace n.text) ]
                            [ Html.textarea [ class "input grow", rows 3, Html.Attributes.value s, onInput (Edit id), disabled model.busy, attribute "aria-label" "Replacement notification" ] []
                            , div [ class "notice-actions" ]
                                [ Ui.btn "ghost" [ onClick Cancel, disabled model.busy ] [ text "Cancel" ]
                                , Ui.btn "primary" [ type_ "submit", disabled (model.busy || String.trim s == "" || String.trim s == String.trim n.text) ] [ text "Replace" ]
                                ]
                            ]
                        )

                    else
                        settled n

                Nothing ->
                    settled n

        settled n =
            body n
                [ Ui.btn "ghost" [ class "btn-sm", onClick (Edit n.id n.text), disabled model.busy ] [ text "Replace" ]
                , Ui.btn "ghost" [ class "btn-sm", onClick (Withdraw n.id), disabled model.busy ] [ text "Withdraw" ]
                ]
    in
    Ui.when (not (List.isEmpty all))
        (Ui.section { icon = Icon.bell, title = "Notifications", count = Just (List.length active), aside = [] }
            [ Ui.when (model.error /= "") (Ui.errorBanner model.error)
            , div [ class "notices card" ]
                [ Ui.when (List.isEmpty active) (div [ class "notice muted" ] [ text "None active." ])
                , Keyed.node "div" [] (List.map row active)
                , Ui.when (not (List.isEmpty past))
                    (Html.details []
                        [ Html.summary [ class "notice muted" ] [ span [] [ text (String.fromInt (List.length past) ++ " no longer active") ] ]
                        , Keyed.node "div" [] (List.map (\n -> body n []) past)
                        ]
                    )
                ]
            ]
        )
