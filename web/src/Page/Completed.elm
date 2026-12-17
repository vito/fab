module Page.Completed exposing (Model, Msg, evidence, init, outcomes, pullHistory, splitNotes, update)

{-| Presentation state only. Notes come from the scope and the published
report comes from workstream detail, independently of the recent activity log.
-}

import Api exposing (Note, WorkstreamDetail)
import Dict
import Html exposing (Html, a, button, div, span, text)
import Html.Attributes exposing (attribute, class, href, rel, src, target, title, type_)
import Html.Events exposing (onClick)
import Html.Keyed as Keyed
import Html.Lazy as Lazy
import Icon
import Json.Decode as D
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


pullRow : Api.Pull -> List (Html msg)
pullRow pr =
    [ Ui.prChip pr, span [] [ text (if pr.title == "" then pr.branch else pr.title) ] ]


evidence : Maybe Note -> List Api.Pull -> Html msg
evidence task pulls =
    let
        item n ref =
            div [ class "completion-proof" ] <|
                case List.filter (\pr -> pr.url == ref) pulls |> List.head of
                    Just pr ->
                        pullRow pr

                    Nothing ->
                        [ Memory.evidence n ref ]

        items =
            Maybe.map (\n -> List.map (item n) n.evidence) task |> Maybe.withDefault []
    in
    Ui.when (items /= [])
        (Ui.section { icon = Icon.listTodo, title = "Task evidence", count = Nothing, aside = [] }
            [ div [ class "card" ] items ]
        )


pullHistory : Maybe Note -> List Api.Pull -> Html msg
pullHistory task pulls =
    let
        cited =
            Maybe.map .evidence task |> Maybe.withDefault []

        other =
            List.filter (\pr -> not (List.member pr.url cited)) pulls
    in
    Ui.when (other /= [])
        (Ui.section { icon = Icon.gitPullRequest, title = "Other pull requests", count = Nothing, aside = [] }
            [ div [ class "card" ] (List.map (div [ class "completion-pull" ] << pullRow) other) ]
        )


-- A branch can have several PRs after a replacement or a steer. Only
-- its last PR represents the layer in the delivered plan.
mergedLayers : D.Value -> List Api.Pull -> Int
mergedLayers state pulls =
    let
        merged pr =
            String.toUpper pr.state == "MERGED"

        latest key =
            List.foldl (\pr -> Dict.insert (key pr) pr) Dict.empty pulls

        branches =
            D.decodeValue (D.at [ "plan", "layers" ] (D.list (D.field "branch" D.string))) state
                |> Result.withDefault []
    in
    if List.isEmpty branches then
        Dict.values (latest .layer) |> List.filter merged |> List.length

    else
        let
            byBranch =
                latest .branch
        in
        branches |> List.filterMap (\branch -> Dict.get branch byBranch) |> List.filter merged |> List.length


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

            else
                case mergedLayers d.state state.prs of
                    0 -> "Completed work"
                    1 -> "Merged pull request"
                    _ -> "Merged stack"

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


droppedBadge : Note -> Html msg
droppedBadge n =
    Ui.when (n.status == "DROPPED")
        (Ui.pill Ui.Red [] [ Ui.icon Icon.circleX, text "Dropped" ])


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
        [ droppedBadge n
        , if open then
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


-- A hash heading ends on the first line. If it takes two lines to
-- parse a heading, the second is its underline, not part of the excerpt.
headingBody : String -> List String -> Maybe (List String)
headingBody first rest =
    case Markdown.Parser.parse (String.join "\n" (first :: List.take 1 rest)) of
        Ok (Block.Heading _ _ :: _) ->
            case Markdown.Parser.parse first of
                Ok (Block.Heading _ _ :: _) ->
                    Just rest

                _ ->
                    Just (List.drop 1 rest)

        _ ->
            Nothing


resultRow : Model -> Note -> ( String, Html Msg )
resultRow model n =
    ( n.id, Lazy.lazy2 resultBody (Set.member n.id model.expanded) n )


resultBody : Bool -> Note -> Html Msg
resultBody open n =
    let
        ( heading, excerpt ) =
            case String.lines (String.trim n.text) of
                first :: rest ->
                    let
                        body =
                            headingBody first rest
                    in
                    if String.trim first == "" || (String.length first > 150 && body == Nothing) then
                        ( n.id, preview (String.left 400 n.text) )

                    else
                        ( preview first, Maybe.withDefault rest body |> String.join "\n" |> String.trim |> String.left 400 |> preview )

                _ ->
                    ( n.id, "" )
    in
    div [ class "result-row" ]
        [ toggle open (Expand (not open) [ n.id ]) "result-toggle"
            [ span [ class "grow" ]
                [ Html.strong [] [ text (if open then n.id else heading) ]
                , Ui.when (not open && String.trim excerpt /= "") (span [ class "result-excerpt" ] [ text excerpt ])
                ]
            , droppedBadge n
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
