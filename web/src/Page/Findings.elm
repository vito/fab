module Page.Findings exposing (Model, Msg, init, link, update, view)

import Api exposing (Finding)
import Browser.Navigation as Nav
import Discuss
import Html exposing (Html, a, details, div, h1, input, label, span, summary, text)
import Html.Attributes exposing (checked, class, disabled, href, placeholder, rows, type_, value)
import Html.Events exposing (onCheck, onClick, onInput, onSubmit)
import Html.Keyed as Keyed
import Shared exposing (Shared)
import Ui
import Url.Builder as B


type alias Model =
    { scope : String, words : String, all : Bool, applied : String
    , results : Maybe ( List Finding, List String )
    , reference : String, action : String, task : String, brief : String
    , busy : Bool, error : String
    }


type Msg
    = Scope String
    | Words String
    | IncludeAll Bool
    | Search
    | Loaded (Result Api.Error ( List Finding, List String ))
    | Draft Finding String
    | Path String
    | Brief String
    | Cancel
    | Submit (List String)
    | Saved (Result Api.Error String)


link : String -> Html msg
link scope =
    a [ class "btn btn-ghost btn-sm", href ("/findings" ++ query scope "" False) ] [ text "Findings" ]


query : String -> String -> Bool -> String
query scope words all =
    B.toQuery
        ([ B.string "scope" (String.trim scope), B.string "q" (String.trim words) ]
            ++ (if all then [ B.int "all" 1 ] else [])
        )


init : String -> String -> Bool -> ( Model, Cmd Msg )
init scope words all =
    let
        applied =
            query scope words all
    in
    ( Model scope words all applied Nothing "" "" "" "" False "", Api.getFindings applied Loaded )


update : Shared -> Msg -> Model -> ( Model, Cmd Msg )
update shared msg m =
    case msg of
        Scope path ->
            ( { m | scope = path }, Cmd.none )

        Words words ->
            ( { m | words = words }, Cmd.none )

        IncludeAll all ->
            ( { m | all = all }, Cmd.none )

        Search ->
            ( m, Nav.pushUrl shared.key ("/findings" ++ query m.scope m.words m.all) )

        Loaded (Ok result) ->
            ( { m | results = Just result, error = "" }, Cmd.none )

        Loaded (Err e) ->
            ( { m | error = e.message }, Cmd.none )

        Draft f action ->
            ( { m | reference = f.ref, action = action, error = "", task = if action == "link" then List.head f.suggested |> Maybe.withDefault "" else "", brief = f.claim }, Cmd.none )

        Path path ->
            ( { m | task = path }, Cmd.none )

        Brief brief ->
            ( { m | brief = brief }, Cmd.none )

        Cancel ->
            ( { m | reference = "", error = "" }, Cmd.none )

        Submit rejected ->
            ( { m | busy = True, error = "" }, Api.followUp m.reference m.action m.task m.brief rejected Saved )

        Saved (Err e) ->
            ( { m | busy = False, error = e.message }, Cmd.none )

        Saved (Ok _) ->
            ( { m | reference = "", busy = False }, Api.getFindings m.applied Loaded )


view : Model -> { title : String, body : List (Html Msg) }
view m =
    { title = "Review findings · fab"
    , body =
        [ div [ class "page findings" ]
            [ div [ class "page-head" ]
                [ h1 [ class "page-title" ] [ text "Review findings" ]
                , a [ href (Api.scopeHref m.scope) ] [ text "Scopes" ]
                ]
            , div [ class "muted" ] [ text "Historical observations, including PASS and completed work. Check whether they still reproduce before acting." ]
            , Html.form [ class "filters", onSubmit Search ]
                [ label [] [ text "Scope", input [ class "input mono", placeholder "All scopes", value m.scope, onInput Scope ] [] ]
                , label [ class "grow" ] [ text "Search evidence", input [ class "input", type_ "search", placeholder "Claim, reproduction, path or commit", value m.words, onInput Words ] [] ]
                , label [] [ input [ type_ "checkbox", checked m.all, onCheck IncludeAll ] [], text " Include settled" ]
                , Ui.btn "primary" [ type_ "submit", disabled m.busy ] [ text "Search" ]
                ]
            , Ui.when (m.error /= "" && m.reference == "") (Ui.errorBanner m.error)
            , case m.results of
                Nothing ->
                    Ui.when (m.error == "") (text "Searching…")

                Just ( results, gaps ) ->
                    div []
                        [ Ui.when (not (List.isEmpty gaps))
                            (details [ class "small muted" ]
                                [ summary [] [ text ("Limited coverage · " ++ String.fromInt (List.length gaps) ++ " incomplete or text-only rounds in scope") ]
                                , div [ class "prose" ] [ text (String.join "\n" gaps) ]
                                ]
                            )
                        , div [ class "finding-count" ] [ text (if List.isEmpty results then "No matching structured findings" else String.fromInt (List.length results) ++ " matching") ]
                        , Keyed.node "div" [] (List.map (\f -> ( f.ref, row m f )) results)
                        ]
            ]
        ]
    }


row : Model -> Finding -> Html Msg
row m f =
    let
        links prefix ids =
            List.map (\id -> a [ href (Api.memoryHref [ ( "note", id ) ]) ] [ text (prefix ++ id) ]) ids
    in
    div [ class "finding card" ]
        [ div [ class "scope-actions small" ]
            [ span [ class "finding-state" ] [ text f.status ]
            , span [ class "mono" ] [ text f.severity ]
            , span [ class "grow" ] []
            , a [ class "mono", href (Api.wsHref f.ws) ] [ text f.ws ]
            , span [ class "muted" ] [ text f.phase ]
            ]
        , div [ class "finding-claim" ] [ text f.claim ]
        , div [ class "small muted" ] [ text ("Last observed · " ++ f.last) ]
        , details []
            [ summary [] [ text "Evidence and round history" ]
            , div [ class "prose" ] [ text f.detail ]
            ]
        , div [ class "scope-actions" ]
            ([ Discuss.link "finding" f.ref ]
                ++ links "Linked TASK · /" f.tasks
                ++ (if List.isEmpty f.tasks then
                        links "Check deferral · /" f.suggested
                            ++ [ Ui.btn "ghost" [ class "btn-sm", disabled m.busy, onClick (Draft f "link") ] [ text "Link existing" ]
                               , Ui.btn "ghost" [ class "btn-sm", disabled m.busy, onClick (Draft f "create") ] [ text "Promote to TASK" ]
                               ]

                    else
                        []
                   )
            )
        , Ui.when (f.ref == m.reference) (editor m f.suggested)
        ]


editor : Model -> List String -> Html Msg
editor m suggested =
    let
        creating =
            m.action == "create"
    in
    Html.form [ class "field", onSubmit (Submit suggested) ]
        [ label [] [ text (if creating then "New TASK path" else "Existing TASK path"), input [ class "input mono", placeholder "scope/short-slug", onInput Path, value m.task, disabled m.busy ] [] ]
        , Ui.when creating (label [] [ text "Title and brief", Html.textarea [ class "input", rows 3, value m.brief, onInput Brief, disabled m.busy ] [] ])
        , div [ class "hint" ] [ text (if creating then "Includes review evidence. Creates an open TASK without starting work." else "Links this finding without changing the TASK.") ]
        , Ui.when (m.error /= "") (Ui.errorBanner m.error)
        , div [ class "scope-actions" ]
            [ Ui.btn "primary" [ type_ "submit", disabled (m.busy || String.trim m.task == "" || (creating && String.trim m.brief == "")) ] [ text (if not creating then "Link TASK" else if List.isEmpty suggested then "Create TASK" else "Reject matches and create separate TASK") ]
            , Ui.btn "ghost" [ type_ "button", disabled m.busy, onClick Cancel ] [ text "Cancel" ]
            ]
        ]
