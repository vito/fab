module Page.Results exposing (Model, Msg, init, splitNotes, update, view)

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
-- scope includes them. Leave nested tasks and their notes in the rail.
splitNotes : String -> List Note -> ( List Note, List Note )
splitNotes ws notes =
    let
        children =
            List.filter (\n -> n.kind == "TASK" && n.id /= ws) notes
    in
    List.partition
        (\n -> n.kind == "RESULT" && not (List.any (\child -> String.startsWith (child.id ++ "/") n.id) children))
        notes


toggle : Bool -> Msg -> String -> List (Html Msg) -> Html Msg
toggle open msg css children =
    button
        [ type_ "button", class css, onClick msg
        , attribute "aria-expanded" (if open then "true" else "false")
        ]
        (Ui.icon Icon.chevronRight :: children)


view : Model -> WorkstreamDetail -> String -> List Note -> Html Msg
view model d status results =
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

        -- A direct finish can explicitly reaffirm a pre-steer revision.
        cited =
            Maybe.map .links d.task |> Maybe.withDefault []

        row n =
            let
                stale =
                    n.updatedAt < d.resultsSince && not (List.any (\ref -> ref.image == 0 && ref.id == n.id && ref.rev == n.rev) cited)
            in
            ( n.id, Lazy.lazy3 resultBody (Set.member n.id model.expanded) stale n )

        progress =
            case status of
                "writing" -> Just "The reporter is writing the final report."
                "submitted" -> Just "Private report submitted."
                "failed" -> Just "No final report was published."
                _ -> Nothing
    in
    if notes == [] && final == Nothing && progress == Nothing then
        Ui.none

    else
        Ui.section
            { icon = Icon.packageCheck, title = "Results", count = Nothing
            , aside =
                [ Ui.when (List.length ids > 1)
                    (button [ class "link-btn", type_ "button", onClick (Expand (not allOpen) ids) ]
                        [ text (if allOpen then "Collapse all notes" else "Expand all notes") ]
                    )
                ]
            }
            [ div [ class "card results-card" ]
                [ case progress of
                    Just message -> div [ class "report-status hint" ] [ text message ]
                    Nothing -> Ui.none
                , Maybe.map (reportCard model) final |> Maybe.withDefault Ui.none
                , case List.filter (\r -> r.previous && not r.final) d.reports |> List.head of
                    Just old ->
                        div [ class "report-tools" ]
                            [ staleBadge, a [ href old.url, target "_blank", rel "noopener" ] [ text "Legacy report ↗" ] ]

                    Nothing ->
                        Ui.none
                , Keyed.node "div" [] (List.map row notes)
                ]
            ]


staleBadge : Html msg
staleBadge =
    Ui.pill Ui.Yellow [ title "From an earlier round or before the latest steer" ] [ text "Stale" ]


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
    div [ class "result-report" ]
        [ case report.result of
            Just n ->
                reportNote model report.previous n

            Nothing ->
                Ui.when report.previous (div [ class "report-status" ] [ staleBadge ])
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
        [ Ui.when previous staleBadge
        , droppedBadge n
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


resultBody : Bool -> Bool -> Note -> Html Msg
resultBody open stale n =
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
            , span [ class "muted small" ] [ Ui.when stale staleBadge, droppedBadge n, text ("r" ++ String.fromInt n.rev) ]
            ]
        , if open then
            div [ class "expanded-result" ]
                [ Memory.noteBody 0 False n
                , a [ class "small", href (Api.readHref n.id) ] [ text "Read note & history" ]
                ]

          else
            Ui.none
        ]
