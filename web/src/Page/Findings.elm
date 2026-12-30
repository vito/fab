module Page.Findings exposing (Model, Msg, init, inline, link, loaded, review, update, view)

import Api exposing (Finding)
import Browser.Navigation as Nav
import Html exposing (Html, a, details, div, h1, input, label, span, summary, text)
import Html.Attributes exposing (checked, class, disabled, href, placeholder, rows, type_, value)
import Html.Events exposing (onCheck, onClick, onInput, onSubmit)
import Html.Keyed as Keyed
import Set
import Shared exposing (Shared)
import NoteRef
import Ui
import Url.Builder as B


type alias Model =
    { scope : String, words : String, all : Bool, applied : String
    , results : Maybe ( List Finding, List String )
    , reference : String, action : String, task : String, brief : String
    , busy : Bool, error : String, loadError : String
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
    ( Model scope words all applied Nothing "" "" "" "" False "" "", Api.getFindings applied Loaded )


inline : String -> Model
inline scope =
    Model scope "" True (query scope "" True ++ "&exact=1") Nothing "" "" "" "" False "" ""


loaded : Result Api.Error ( List Finding, List String ) -> Model -> Model
loaded response m =
    case response of
        Ok result ->
            { m | results = Just result, loadError = "" }

        Err e ->
            { m | loadError = e.message }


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

        Loaded response ->
            ( loaded response m, Cmd.none )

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
                , div [ class "row" ]
                    [ a [ href (Api.scopeHref m.scope) ] [ text "Notes" ]
                    , a [ href ("/static/dang/findings/" ++ m.applied) ] [ text "Try the Dang version" ]
                    ]
                ]
            , div [ class "muted" ] [ text "Historical observations, including PASS and completed work. Check whether they still reproduce before acting." ]
            , Html.form [ class "filters", onSubmit Search ]
                [ label [] [ text "Scope", input [ class "input mono", placeholder "All scopes", value m.scope, onInput Scope ] [] ]
                , label [ class "grow" ] [ text "Search evidence", input [ class "input", type_ "search", placeholder "Claim, reproduction, path or commit", value m.words, onInput Words ] [] ]
                , label [] [ input [ type_ "checkbox", checked m.all, onCheck IncludeAll ] [], text " Include settled" ]
                , Ui.btn "primary" [ type_ "submit", disabled m.busy ] [ text "Search" ]
                ]
            , review False m
            ]
        ]
    }


review : Bool -> Model -> Html Msg
review embedded m =
    case m.results of
        Nothing ->
            if m.loadError == "" then
                text "Loading review history…"

            else
                Ui.errorBanner m.loadError

        Just ( results, gaps ) ->
            let
                coverage =
                    Ui.when (not (List.isEmpty gaps))
                        (details [ class "small muted compact" ]
                            [ summary [] [ text ("Limited coverage · " ++ Ui.plural (List.length gaps) "incomplete or text-only round") ]
                            , div [ class "prose" ] [ text (String.join "\n" gaps) ]
                            ]
                        )
            in
            div [ class "review-history" ]
                [ Ui.when (m.loadError /= "") (Ui.errorBanner m.loadError)
                , Ui.when (not embedded) coverage
                , if embedded then
                    Ui.when (not (List.isEmpty results))
                        (div [ class "finding-caption" ] [ Html.strong [] [ text "Review findings" ], span [ class "muted small" ] [ text "As observed at review" ] ])

                  else
                    div [ class "finding-count" ] [ text (if List.isEmpty results then "No matching structured findings" else String.fromInt (List.length results) ++ " matching") ]
                , findingList embedded m (List.sortBy priority results)
                , Ui.when embedded coverage
                ]


findingList : Bool -> Model -> List Finding -> Html Msg
findingList embedded m results =
    let
        rowsFor =
            List.map (\f -> ( f.ref, row embedded m f ))

        group label hint items =
            if List.isEmpty items then
                []

            else
                [ ( label
                  , details [ class "finding-group compact" ]
                        [ summary []
                            [ text (label ++ " (" ++ String.fromInt (List.length items) ++ ")")
                            , Ui.when (hint /= "") (span [ class "small muted finding-caution" ] [ text hint ])
                            ]
                        , Keyed.node "div" [] (rowsFor items)
                        ]
                  )
                ]

        list =
            Keyed.node "div" [ class "finding-list" ]
    in
    if not embedded then
        list (rowsFor results)

    else
        let
            ( partial, reviewed ) =
                List.partition (\f -> f.status == "Partial observation") results

            rounds =
                List.map .first partial |> Set.fromList |> Set.toList |> List.map (\n -> "R" ++ String.fromInt n) |> String.join ", "

            ( settled, active ) =
                List.partition collapsed reviewed

            ( dismissed, others ) =
                List.partition (\f -> f.status == "Dismissed") settled

            ( fixed, answered ) =
                List.partition (\f -> f.response == "FIXED") others
        in
        list
            (rowsFor active
                ++ group "Incomplete review observations" (rounds ++ " · Limited coverage. Observations may overlap later findings or be outdated.") partial
                ++ group "Fixed" "" fixed
                ++ group "Resolved or answered" "" answered
                ++ group "Dismissed" "" dismissed
            )


collapsed : Finding -> Bool
collapsed f =
    not f.open || (f.response == "FIXED" && f.status /= "Reopened")


priority : Finding -> ( Int, Int )
priority f =
    ( if collapsed f then 1 else 0
    , if String.startsWith "IMPORTANT" f.severity then 0 else if String.startsWith "CONCERN" f.severity then 1 else 2
    )


row : Bool -> Model -> Finding -> Html Msg
row embedded m f =
    let
        tone =
            if collapsed f then
                Ui.Muted

            else if String.startsWith "IMPORTANT" f.severity then
                Ui.Red

            else if String.startsWith "CONCERN" f.severity then
                Ui.Purple

            else
                Ui.Muted

        fixed =
            f.response == "FIXED" && f.status /= "Dismissed"

        outcome =
            if fixed && f.open then
                "Builder: FIXED · unverified"

            else if f.checked > 0 then
                (if f.response == "" then "" else "Builder: " ++ f.response ++ " · ") ++ f.status ++ " in round " ++ String.fromInt f.checked

            else if f.response /= "" then
                "Builder: " ++ f.response

            else
                ""

        severity =
            Ui.pill tone [] [ text f.severity ]

        heading =
            span [ class "scope-actions small" ]
                [ severity
                , Ui.when (f.open && (not fixed || f.status == "Reopened")) (Html.strong [] [ text f.status ])
                , Ui.when (not f.open && f.checked == 0) (Html.strong [] [ text f.status ])
                , Ui.when (outcome /= "") (span [ class "muted" ] [ text outcome ])
                , span [ class "grow" ] []
                , span [ class "muted" ] [ text ("First found · Round " ++ String.fromInt f.first) ]
                , a [ class "mono", href (Api.wsHref f.ws) ] [ text (f.ws ++ " · " ++ f.phase) ]
                ]

        body =
            [ div [ class "small muted finding-last" ] [ text ("Last observed · " ++ f.last) ]
            , details [ class "finding-evidence" ]
                [ summary [] [ text "Evidence and round history" ]
                , div [ class "prose" ] [ text f.detail ]
                ]
            , actions m f
            ]

        claim =
            span [ class "finding-claim" ] [ text f.claim ]
    in
    if embedded then
        details [ class "finding compact" ]
            (summary []
                [ span [ class "finding-meta" ]
                    [ severity
                    , span [] [ text (shortOutcome f) ]
                    , Ui.when (not (List.isEmpty f.tasks)) (span [] [ text "Linked" ])
                    , span [ class "muted" ] [ text ("From R" ++ String.fromInt f.first) ]
                    ]
                , claim
                ]
                :: Ui.when (outcome /= "") (div [ class "small muted" ] [ text outcome ])
                :: body
            )

    else if collapsed f then
        details [ class "finding card settled" ]
            (summary [] [ heading, claim ] :: body)

    else
        div [ class "finding card" ] (heading :: claim :: body)


shortOutcome : Finding -> String
shortOutcome f =
    if f.response == "FIXED" && collapsed f && f.status /= "Dismissed" then
        if f.checked > 0 then
            "FIXED · checked R" ++ String.fromInt f.checked

        else
            "FIXED · unverified"

    else if f.response /= "" && List.member f.status [ "Open", "Still open" ] then
        f.response

    else
        f.status


actions : Model -> Finding -> Html Msg
actions m f =
    let
        links prefix ids =
            List.map (\id -> NoteRef.read id [] [ text prefix, NoteRef.pair "TASK" id ]) ids
    in
    div []
        [ div [ class "scope-actions" ]
            (links "Linked · " f.tasks
                ++ (if List.isEmpty f.tasks then
                        links "Check deferral · " f.suggested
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
