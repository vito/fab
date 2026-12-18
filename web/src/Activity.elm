module Activity exposing (Model, Msg(..), history, init, notice, subscriptions, update)

import Api exposing (Activity)
import Html exposing (Html, a, div, span, text)
import Html.Attributes exposing (attribute, class, href, id, title)
import Html.Events exposing (on, onBlur, onFocus)
import Html.Keyed as Keyed
import Icon
import Json.Decode as D
import NoteRef
import Prose
import Time
import Ui
import When


type alias Model =
    { entries : Maybe (List Activity)
    , generation : Int
    , fetching : Bool
    , baseline : Bool
    , latest : String
    , notices : List String -- current key, then any waiting questions
    , validating : Bool -- hide the next link until its refresh completes
    , focused : Bool
    }


init : Model
init =
    { entries = Nothing, generation = 0, fetching = False, baseline = True, latest = "", notices = [], validating = False, focused = False }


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
            ( { model | generation = model.generation + 1, fetching = False, baseline = True, notices = [], validating = False, focused = False }, Cmd.none )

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
                        ( { model | fetching = False, baseline = True, notices = [], validating = False, focused = False }, Cmd.none )

                    Ok entries ->
                        let
                            -- Answers can bring older items back into the bounded
                            -- history. Keep the high-water mark at server precision.
                            latest =
                                List.foldl (\e -> max e.at) model.latest entries

                            queue =
                                noticesFor model entries
                        in
                        ( { model
                            | entries = Just (List.map displayTitle entries)
                            , fetching = False
                            , baseline = False
                            , latest = latest
                            , notices = queue
                            , validating = False
                            , focused = model.focused && List.head queue == List.head model.notices
                          }
                        , Cmd.none
                        )

        Focused focused ->
            ( { model | focused = focused }, Cmd.none )

        Faded key ->
            if List.head model.notices /= Just key then
                ( model, Cmd.none )

            else if model.notices == [ key ] then
                ( { model | notices = [], focused = False }, Cmd.none )

            else
                -- Even an in-flight poll may predate an answer. Require a
                -- new snapshot before exposing the next question.
                update Poll
                    { model
                        | notices = List.drop 1 model.notices
                        , focused = False
                        , generation = model.generation + 1
                        , fetching = False
                        , validating = True
                    }


{-| Keep questions until their fade ends or they leave history. A routine
notice can be replaced unless it has keyboard focus. Never queue routine
updates behind questions.
-}
noticesFor : Model -> List Activity -> List String
noticesFor model entries =
    let
        seen =
            List.map .key (Maybe.withDefault [] model.entries)

        -- Live includes all urgent notes, even outside the history window.
        -- A new wait can promote a much older question. For everything
        -- else keep the high-water check against history backfill.
        fresh =
            entries
                |> List.filter (\e -> e.question == "note" || e.question == "builder" || e.at >= model.latest)
                |> List.filter (\e -> not (List.member e.key seen))

        keep key =
            List.any (\e -> e.key == key && (model.focused || e.question /= "" || List.isEmpty fresh)) entries

        queue =
            List.filter keep model.notices ++ List.map .key (List.filter (\e -> e.question /= "") fresh)
    in
    if model.baseline then
        []

    else if List.isEmpty queue then
        List.map .key (List.take 1 fresh)

    else
        queue


-- Only workstream transitions and questions carry TASK titles.
displayTitle : Activity -> Activity
displayTitle entry =
    if entry.state == "" then
        { entry | title = Prose.titleText entry.title "" }

    else
        entry


link : Activity -> String
link entry =
    if entry.question /= "" then
        "/#answer-" ++ Api.escape entry.id

    else if entry.state == "" then
        Api.wsHref entry.id

    else
        "/conversations/" ++ Api.escape entry.id


change : Activity -> { label : String, icon : Icon.Icon, tone : Ui.Tone }
change entry =
    case ( entry.question, entry.state ) of
        ( "note", _ ) ->
            { label = "Blocking question", icon = Icon.circleQuestionMark, tone = Ui.Orange }

        ( "builder", _ ) ->
            { label = "Builder asked a question", icon = Icon.circleQuestionMark, tone = Ui.Orange }

        ( "gate-cap", _ ) ->
            { label = "Fab reached the gate cap", icon = Icon.circleQuestionMark, tone = Ui.Orange }

        ( "factory", _ ) ->
            { label = "Fab asked a question", icon = Icon.circleQuestionMark, tone = Ui.Orange }

        ( _, "" ) ->
            { label = Ui.phaseLabel entry.from ++ " → " ++ Ui.phaseLabel entry.to
            , icon = Ui.phaseIcon entry.to
            , tone = Ui.toneOfPhase entry.to
            }

        ( _, "idle" ) ->
            { label = "Reply ready", icon = Icon.messageCircle, tone = Ui.Green }

        ( _, "failed" ) ->
            { label = "Turn failed", icon = Icon.circleAlert, tone = Ui.Red }

        ( _, "interrupted" ) ->
            { label = "Turn interrupted", icon = Icon.circleStop, tone = Ui.Orange }

        ( _, other ) ->
            { label = other, icon = Icon.messageCircle, tone = Ui.Muted }


notice : Model -> Html Msg
notice model =
    let
        item e =
            let
                outcome =
                    change e
            in
            ( e.key
            , a
                [ class "activity-notice"
                , class (Ui.toneClass outcome.tone)
                , href (link e)
                , title (e.title ++ " · " ++ outcome.label)
                , onFocus (Focused True)
                , onBlur (Focused False)
                , on "animationend" (D.succeed (Faded e.key))
                ]
                [ Ui.icon outcome.icon
                , span [ class "ellipsis" ] [ text e.title ]
                , text (" · " ++ outcome.label)
                ]
            )
    in
    Keyed.node "div" [ class "activity-slot" ]
        (Maybe.withDefault [] model.entries
            |> List.filter (\e -> not model.validating && List.head model.notices == Just e.key)
            |> List.map item
        )


history : When.Clock -> Model -> Html msg
history clock model =
    let
        row e =
            let
                outcome =
                    change e
            in
            ( e.key
            , a [ class "activity-row", href (link e), title e.title ]
                [ span [ class "event-icon", class (Ui.toneClass outcome.tone) ] [ Ui.icon outcome.icon ]
                , div [ class "grow" ]
                    [ if e.question == "note" || e.question == "builder" then NoteRef.pair "QUESTION" e.id else Ui.none
                    , div [ class "ellipsis" ] [ text e.title ]
                    , div [ class "muted small" ] [ text outcome.label ]
                    ]
                , Ui.timeAgo clock (When.parse e.at)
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
                -- /activity?live=1 appends older urgent notes for notices only.
                Keyed.node "div" [ class "activity-list" ] (List.map row (List.take 20 entries))
        ]
