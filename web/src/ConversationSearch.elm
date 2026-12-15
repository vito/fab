module ConversationSearch exposing (Model, Msg(..), controls, highlight, init, results, update)

import Api exposing (ConversationHit)
import Html exposing (Html, div, span, text)
import Html.Attributes exposing (attribute, checked, class, classList, id, placeholder, type_, value)
import Html.Events exposing (onCheck, onClick, onInput, onSubmit)
import Icon
import Process
import Task
import Ui


-- This snapshot stays in the list while the thread changes. Don't tie its
-- requests to transcript generations, polling or draft URLs.
type alias Model =
    { query : String
    , activity : Bool
    , version : Int
    , loading : Bool
    , error : String
    , hits : List ConversationHit
    , more : Bool
    , selected : Maybe ConversationHit
    }


init : Model
init =
    Model "" False 0 False "" [] False Nothing


type Msg
    = Edit String Bool
    | Fetch Int
    | Received Int (Result Api.Error Api.SearchResults)
    | Open ConversationHit


update : Msg -> Model -> ( Model, Cmd Msg )
update msg m =
    case msg of
        Edit query activity ->
            let
                version =
                    m.version + 1

                loading =
                    String.trim query /= ""
            in
            ( { init | query = query, activity = activity, version = version, loading = loading }
            , if loading then Process.sleep 250 |> Task.perform (always (Fetch version)) else Cmd.none
            )

        Fetch version ->
            if version /= m.version || String.trim m.query == "" then
                ( m, Cmd.none )

            else
                ( { m | loading = True, error = "", version = version + 1 }
                , Api.searchConversations (String.trim m.query) m.activity (List.length m.hits) (Received (version + 1))
                )

        Received version response ->
            if version /= m.version then
                ( m, Cmd.none )

            else
                case response of
                    Ok page ->
                        ( { m | loading = False, hits = m.hits ++ page.hits, more = page.more }, Cmd.none )

                    Err e ->
                        ( { m | loading = False, error = e.message }, Cmd.none )

        Open hit ->
            ( { m | selected = Just hit }, Cmd.none )


controls : Model -> Html Msg
controls m =
    Html.form [ class "chat-search", onSubmit (Edit m.query m.activity) ]
        [ div [ class "chat-query" ]
            [ Ui.icon Icon.search
            , Html.input
                [ type_ "search", class "input-bare", placeholder "Search titles and messages"
                , attribute "aria-label" "Search conversations", value m.query, onInput (\q -> Edit q m.activity)
                ] []
            ]
        , Html.label [ class "row small muted" ]
            [ Html.input [ type_ "checkbox", checked m.activity, onCheck (Edit m.query) ] []
            , text "Include tools and reasoning"
            ]
        ]


results : Model -> Html Msg
results m =
    let
        status =
            if m.loading then
                "Searching…"

            else if m.error /= "" then
                "Search failed: " ++ m.error

            else if List.isEmpty m.hits then
                "No matches."

            else if List.length m.hits == 1 then
                "1 match"

            else
                String.fromInt (List.length m.hits) ++ (if m.more then "+ matches" else " matches")
    in
    div [ class "chat-list chat-results" ]
        (div [ class "small muted", attribute "role" "status" ] [ text status ]
            :: List.map (result m.selected) m.hits
            ++ [ Ui.when (not m.loading && (m.more || m.error /= ""))
                    (Ui.btn "" [ onClick (Fetch m.version) ] [ text (if m.error == "" then "Load more" else "Retry") ])
               ]
        )


result : Maybe ConversationHit -> ConversationHit -> Html Msg
result selected hit =
    let
        label =
            case hit.kind of
                "title" -> "Title"
                "user" -> "You"
                "chief" -> "Chief"
                "tool" -> "Tool call"
                "arguments" -> "Tool call · Arguments"
                "result" -> "Tool result"
                _ -> "Reasoning"

        current =
            selected == Just hit

        excerpt =
            [ text hit.before, Html.mark [] [ text hit.match ], text hit.after ]
    in
    Html.button
        ([ class "chat-link", classList [ ( "current", current ) ], onClick (Open hit) ]
            ++ (if current then [ id "chat-result", attribute "aria-current" "true" ] else [])
        )
        [ span [ class "small muted" ] [ text label ]
        , span [ class "chat-subject" ] (if hit.kind == "title" then excerpt else [ text hit.title ])
        , Ui.when (hit.kind /= "title") (span [ class "small" ] excerpt)
        ]


-- Highlight the original literal (including Markdown syntax) rather than
-- trying to map a source range through the Markdown renderer.
highlight : Maybe ConversationHit -> String -> List (Html msg)
highlight selected body =
    case selected of
        Just hit ->
            case List.head (String.indexes hit.match body) of
                Just start ->
                    [ text (String.left start body)
                    , Html.mark [ id "chat-match", attribute "tabindex" "-1" ] [ text hit.match ]
                    , text (String.dropLeft (start + String.length hit.match) body)
                    ]

                Nothing ->
                    [ text body ]

        Nothing ->
            [ text body ]
