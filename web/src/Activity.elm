module Activity exposing (Model, Msg(..), history, init, notice, subscriptions, update)

import Api exposing (Activity)
import Html exposing (Html, a, div, span, text)
import Html.Attributes exposing (attribute, class, href, id, title)
import Html.Events exposing (on, onBlur, onFocus)
import Html.Keyed as Keyed
import Icon
import Json.Decode as D
import Time
import Ui
import When


type alias Model =
    { entries : Maybe (List Activity)
    , generation : Int
    , fetching : Bool
    , baseline : Bool
    , notice : Maybe String
    , focused : Bool
    }


init : Model
init =
    { entries = Nothing, generation = 0, fetching = False, baseline = True, notice = Nothing, focused = False }


type Msg
    = Connection Bool
    | Poll
    | Received Int (Result Api.Error (List Activity))
    | Focused Bool
    | Faded String


subscriptions : Bool -> Sub Msg
subscriptions live =
    if live then
        Time.every 3000 (always Poll)

    else
        Sub.none


update : Msg -> Model -> ( Model, Cmd Msg )
update msg model =
    case msg of
        Connection False ->
            -- Also sent when the tab hides. Ignore outstanding reads, and
            -- treat the first snapshot on return as history, not news.
            ( { model | generation = model.generation + 1, fetching = False, baseline = True, notice = Nothing, focused = False }, Cmd.none )

        Connection True ->
            update Poll model

        Poll ->
            if model.fetching then
                ( model, Cmd.none )

            else
                ( { model | fetching = True }, Api.getActivity (Received model.generation) )

        Received generation result ->
            if generation /= model.generation then
                ( model, Cmd.none )

            else
                case result of
                    Err _ ->
                        ( { model | fetching = False, baseline = True }, Cmd.none )

                    Ok entries ->
                        let
                            -- Don't replace a link under keyboard focus. A burst
                            -- still goes into history in full, newest first.
                            fresh e =
                                not model.baseline && not (List.any (\old -> old.key == e.key) (Maybe.withDefault [] model.entries))

                            show =
                                case entries of
                                    e :: _ ->
                                        if not model.focused && fresh e then
                                            Just e.key

                                        else if List.any (\entry -> Just entry.key == model.notice) entries then
                                            model.notice

                                        else
                                            Nothing

                                    [] ->
                                        Nothing
                        in
                        ( { model | entries = Just entries, fetching = False, baseline = False, notice = show, focused = model.focused && show /= Nothing }, Cmd.none )

        Focused focused ->
            ( { model | focused = focused }, Cmd.none )

        Faded key ->
            if model.notice == Just key then
                ( { model | notice = Nothing, focused = False }, Cmd.none )

            else
                ( model, Cmd.none )


link : Activity -> String
link entry =
    if entry.state == "" then
        Api.wsHref entry.id

    else
        "/conversations/" ++ Api.escape entry.id


change : Activity -> String
change entry =
    case entry.state of
        "" ->
            Ui.phaseLabel entry.from ++ " → " ++ Ui.phaseLabel entry.to

        "idle" ->
            "Reply ready"

        "failed" ->
            "Turn failed"

        "interrupted" ->
            "Turn interrupted"

        other ->
            other


notice : Model -> Html Msg
notice model =
    let
        item e =
            ( e.key
            , a
                [ class "activity-notice"
                , href (link e)
                , title (e.title ++ " · " ++ change e)
                , onFocus (Focused True)
                , onBlur (Focused False)
                , on "animationend" (D.succeed (Faded e.key))
                ]
                [ span [ class "ellipsis" ] [ text e.title ], text (" · " ++ change e) ]
            )
    in
    Keyed.node "div" [ class "activity-slot" ]
        (Maybe.withDefault [] model.entries
            |> List.filter (\e -> model.notice == Just e.key)
            |> List.map item
        )


history : When.Clock -> Model -> Html msg
history clock model =
    let
        row e =
            ( e.key
            , a [ class "activity-row", href (link e), title e.title ]
                [ Ui.icon (if e.state == "" then Ui.phaseIcon e.to else Icon.messageCircle)
                , div [ class "grow" ]
                    [ div [ class "ellipsis" ] [ text e.title ]
                    , div [ class "muted small" ] [ text (change e) ]
                    ]
                , Ui.timeAgo clock e.at
                ]
            )
    in
    Html.section [ id "recent-activity", attribute "popover" "auto", attribute "aria-label" "Recent activity" ]
        [ Html.h2 [ class "section-title" ] [ Ui.icon Icon.history, text "Recent activity" ]
        , case model.entries of
            Nothing ->
                div [ class "muted small" ] [ text (if model.fetching then "Loading…" else "Activity unavailable") ]

            Just [] ->
                div [ class "muted small" ] [ text "No recent activity" ]

            Just entries ->
                Keyed.node "div" [ class "activity-list" ] (List.map row entries)
        ]
