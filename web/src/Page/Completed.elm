module Page.Completed exposing (Model, Msg, evidence, init, outcomes, splitNotes, update)

{-| Presentation state only. Notes come from the scope and the published
report comes from workstream detail, independently of the recent activity log.
-}

import Api exposing (Note, WorkstreamDetail)
import Html exposing (Html, a, button, div, span, text)
import Html.Attributes exposing (attribute, class, href, rel, src, target, title, type_)
import Html.Events exposing (onClick)
import Html.Keyed as Keyed
import Html.Lazy as Lazy
import Icon
import Markdown.Block as Block
import Markdown.Parser
import Page.Memory as Memory
import Prose
import Set exposing (Set)
import Ui


type alias Model =
    { expanded : Set String, report : Maybe String }


init : Model
init =
    { expanded = Set.empty, report = Nothing }


type Msg
    = Expand Bool (List String)
    | ShowReport (Maybe String)


update : Msg -> Model -> Model
update msg model =
    case msg of
        Expand open ids ->
            { model | expanded = List.foldl (if open then Set.insert else Set.remove) model.expanded ids }

        ShowReport url ->
            { model | report = url }


-- Results belong to the nearest enclosing TASK, not every ancestor whose
-- scope includes them. Leave nested tasks and their notes in Context.
splitNotes : String -> List Note -> ( List Note, List Note )
splitNotes ws notes =
    let
        children =
            List.filter (\n -> n.kind == "TASK" && n.id /= ws) notes
    in
    List.partition
        (\n -> n.kind == "RESULT" && not (List.any (\child -> String.startsWith (child.id ++ "/") n.id) children))
        notes


evidence : Maybe Note -> List Api.Pull -> Html msg
evidence task pulls =
    let
        row content =
            div [ class "completion-proof" ] content

        pull pr =
            row [ Ui.prChip pr, span [] [ text (if pr.title == "" then pr.branch else pr.title) ] ]

        extra n =
            n.evidence
                |> List.filter (\ev -> not (List.any (\pr -> pr.url == ev) pulls))
                |> List.map (\ev -> row [ Memory.evidence n ev ])

        items =
            List.map pull pulls ++ (Maybe.map extra task |> Maybe.withDefault [])
    in
    Ui.when (items /= [])
        (Ui.section { icon = Icon.listTodo, title = "Task evidence", count = Nothing, aside = [] }
            [ div [ class "card" ] items ]
        )


toggle : Bool -> Msg -> String -> List (Html Msg) -> Html Msg
toggle open msg css children =
    button
        [ type_ "button", class css, onClick msg
        , attribute "aria-expanded" (if open then "true" else "false")
        ]
        (Ui.icon Icon.chevronRight :: children)


outcomes : Model -> WorkstreamDetail -> { a | prs : List Api.Pull, report : String, resultEvidence : List String } -> List Note -> Html Msg
outcomes model d state results =
    let
        final =
            List.filter .final d.reports |> List.head

        publication =
            final |> Maybe.andThen .result |> Maybe.map .id

        notes =
            List.filter (\n -> Just n.id /= publication) results |> List.sortBy .createdAt

        ids =
            List.map .id notes

        allOpen =
            List.all (\id -> Set.member id model.expanded) ids

        heading =
            if state.resultEvidence /= [] then
                "Private result · no pull request"

            else if state.prs /= [] && List.all (\pr -> String.toUpper pr.state == "MERGED") state.prs then
                if List.length state.prs == 1 then "Merged pull request" else "Merged stack"

            else
                "Completed work"

        current =
            case final of
                Just r ->
                    not r.previous

                Nothing ->
                    False

        status =
            case state.report of
                "writing" -> "The reporter is writing the final report."
                "submitted" -> "Private report submitted."
                _ -> "No final report was published."

        expandAll =
            button [ class "link-btn", type_ "button", onClick (Expand (not allOpen) ids) ]
                [ text (if allOpen then "Collapse all notes" else "Expand all notes") ]
    in
    div [ class "main completion-results" ]
        [ Ui.section { icon = Icon.packageCheck, title = heading, count = Nothing, aside = [] }
            [ div [ class "card" ]
                [ Ui.when (not current) (div [ class "completion-status muted" ] [ text status ])
                , case final of
                    Just report ->
                        reportCard model report

                    Nothing ->
                        Ui.none
                ]
            , case List.filter (\r -> r.previous && not r.final) d.reports |> List.head of
                Just old ->
                    a [ href old.url, target "_blank", rel "noopener" ] [ text "Legacy report" ]

                Nothing ->
                    Ui.none
            ]
        , Ui.when (notes /= [])
            (Ui.section
                { icon = Icon.fileText, title = "Results", count = Just (List.length notes)
                , aside = [ Ui.when (List.length notes > 1) expandAll ]
                }
                [ Keyed.node "div" [ class "card" ] (List.map (resultRow model) notes) ]
            )
        ]


reportCard : Model -> Api.Report -> Html Msg
reportCard model report =
    let
        -- Pin the frame to the same publication as its description. Never
        -- render report bytes in the application, even for legacy reports.
        url =
            case report.result of
                Just n ->
                    if n.citation /= "" then report.url ++ "?revision=" ++ n.citation else report.url

                Nothing ->
                    report.url

        open =
            model.report == Just url

        label =
            if report.previous then "Previous report" else "Final report"
    in
    div [ class "completion-report" ]
        [ case report.result of
            Just n ->
                reportNote model report.previous n

            Nothing ->
                Ui.none
        , div [ class "report-tools" ]
            [ toggle open (ShowReport (if open then Nothing else Just url)) "link-btn"
                [ text ((if open then "Hide " else "Show ") ++ String.toLower label) ]
            , a [ href url, target "_blank", rel "noopener", attribute "aria-label" (label ++ " · open in new tab") ]
                [ text "Open in new tab ↗" ]
            ]
        , if open then
            Html.iframe [ title label, attribute "sandbox" "", attribute "referrerpolicy" "no-referrer", src url ] []

          else
            Ui.none
        ]


reportNote : Model -> Bool -> Note -> Html Msg
reportNote model previous n =
    let
        open =
            Set.member n.id model.expanded

        lead =
            String.split "\n\n" (String.trim n.text) |> List.head |> Maybe.withDefault ""

        label =
            if previous then "Previous report note" else "Final report note"
    in
    div [ class "report-note" ]
        [ if open then
            Memory.noteBody 0 False n

          else if previous then
            Ui.none

          else if String.length lead > 340 then
            Prose.markdown (String.left 340 lead ++ "…")

          else
            Prose.markdown lead
        , div [ class "report-note-tools" ]
            [ toggle open (Expand (not open) [ n.id ]) "link-btn"
                [ text (if open then "Less" else "Read full note") ]
            , a [ href (Api.readHref n.id) ] [ text (label ++ " · r" ++ String.fromInt n.rev) ]
            ]
        ]


-- A button may contain neither links nor block Markdown. Use the first
-- paragraph's text for scanning; the reader still gets the original source.
preview : String -> String
preview source =
    case Markdown.Parser.parse source of
        Ok (Block.Paragraph inline :: _) ->
            Block.extractInlineText inline

        Ok (Block.Heading _ inline :: _) ->
            Block.extractInlineText inline

        _ ->
            source


resultRow : Model -> Note -> ( String, Html Msg )
resultRow model n =
    ( n.id, Lazy.lazy2 resultBody (Set.member n.id model.expanded) n )


resultBody : Bool -> Note -> Html Msg
resultBody open n =
    let
        ( heading, excerpt ) =
            case String.lines (String.trim n.text) of
                first :: rest ->
                    if (List.isEmpty rest && String.length first > 150) || String.trim first == "" then
                        ( n.id, preview (String.left 400 n.text) )

                    else
                        ( preview first, String.join "\n" rest |> String.trim |> String.left 400 |> preview )

                _ ->
                    ( n.id, "" )
    in
    div [ class "result-row" ]
        [ toggle open (Expand (not open) [ n.id ]) "result-toggle"
            [ span [ class "grow" ]
                [ Html.strong [] [ text (if open then n.id else heading) ]
                , Ui.when (not open && String.trim excerpt /= "") (span [ class "result-excerpt" ] [ text excerpt ])
                ]
            , span [ class "muted small" ] [ text ("r" ++ String.fromInt n.rev) ]
            ]
        , if open then
            div [ class "expanded-result" ]
                [ Memory.noteBody 0 False n
                , a [ class "small", href (Api.readHref n.id) ] [ text "Read note & history" ]
                ]

          else
            Ui.none
        ]
