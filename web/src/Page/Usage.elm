module Page.Usage exposing (Model, Msg, init, update, view)

import Api exposing (StreamUsage, UsageGroup, UsageSummary)
import Html exposing (Html, a, button, details, div, h1, span, strong, summary, text)
import Html.Attributes exposing (attribute, class, classList, disabled, href, style, title)
import Html.Events exposing (onClick)
import Html.Keyed as Keyed
import Icon
import Ui


-- A point-in-time report, not a feed subscription: opening or explicitly
-- refreshing it scans the selected archives and checks held sessions.
type alias Model =
    { window : String, ws : String, sort : Metric
    , result : Maybe (Result Api.Error UsageSummary)
    }


type Metric
    = Input
    | Reads
    | Output


type Msg
    = Refresh
    | Loaded (Result Api.Error UsageSummary)
    | Rank Metric


windows : List String
windows =
    [ "24h", "7d", "30d", "all" ]


init : String -> String -> String -> ( Model, Cmd Msg )
init window ws metric =
    let
        period =
            if List.member window windows then window else if ws == "" then "24h" else "all"

        sort =
            case metric of
                "reads" -> Reads
                "output" -> Output
                _ -> Input
    in
    update Refresh (Model period ws sort Nothing)


usageLink : Metric -> String -> String -> String
usageLink metric window ws =
    Api.usageHref window ws
        ++ (case metric of
                Input -> ""
                Reads -> "&metric=reads"
                Output -> "&metric=output"
           )


update : Msg -> Model -> ( Model, Cmd Msg )
update msg m =
    case msg of
        Refresh ->
            ( { m | result = Nothing }, Api.getUsage m.window m.ws Loaded )

        Loaded result ->
            ( { m | result = Just result }, Cmd.none )

        Rank metric ->
            ( { m | sort = metric }, Cmd.none )


view : Model -> { title : String, body : List (Html Msg) }
view m =
    let
        period key =
            a [ href (usageLink m.sort key m.ws), classList [ ( "on", key == m.window ) ] ]
                [ text (if key == "all" then "All time" else key) ]
    in
    { title = "Token usage · fab"
    , body =
        [ div [ class "usage" ]
            [ div [ class "page-title-row" ]
                [ h1 [ class "page-title grow" ] [ text "Factory token usage" ]
                , div [ class "usage-period" ] (List.map period windows)
                , Ui.btn "" [ onClick Refresh, disabled (m.result == Nothing) ] [ Ui.icon Icon.refreshCw, text "Refresh" ]
                ]
            , Ui.when (m.ws /= "")
                (div [ class "page-sub" ]
                    [ a [ href (usageLink m.sort m.window "") ] [ text "All workstreams" ]
                    , a [ class "mono", href (Api.wsHref m.ws) ] [ text m.ws ]
                    ]
                )
            , case m.result of
                Nothing ->
                    Ui.loading

                Just (Err e) ->
                    Ui.errorBanner e.message

                Just (Ok report) ->
                    dashboard m report
            ]
        ]
    }


dashboard : Model -> UsageSummary -> Html Msg
dashboard m report =
    let
        stamp iso =
            String.left 19 iso |> String.replace "T" " "

        start =
            if m.window == "all" then "" else "on or after " ++ stamp report.since ++ " and "

        ranked =
            List.sortBy (\( id, s ) -> ( if s.total.calls == 0 then 1 else 0, negate (amount m.sort s.total), id )) report.streams
    in
    div [ class "usage-body" ]
        [ div [ class "page-sub" ]
            [ text ("Agents first recorded " ++ start ++ "before " ++ stamp report.until ++ " UTC. Whole snapshots, not call times.") ]
        , sources report
        , if report.total.calls > 0 then
            charts m report.total ranked

          else
            Ui.when (not (List.isEmpty ranked))
                (div [ class "card usage-empty" ] [ text "No measured calls to chart. Refresh to check for new counters." ])
        , if List.isEmpty ranked then
            div [ class "card usage-empty" ] [ text "No retained factory agents in this window." ]

          else
            div [ class "card usage-list" ]
                [ div [ class "usage-grid usage-head" ]
                    (div []
                        [ strong [] [ text (Ui.plural (List.length ranked) "workstream") ]
                        , div [ class "small muted" ] [ text ("Ranked by " ++ String.toLower (label m.sort)) ]
                        ]
                        :: List.map (heading m.sort) metrics
                    )
                , Keyed.node "div" [] (List.map (streamRow m) ranked)
                ]
        , Ui.when (not (List.isEmpty ranked))
            (div [ class "small muted" ]
                [ text "Expand a workstream for build and gate rounds. Only measured tokens contribute to the totals." ])
        ]


sources : UsageSummary -> Html msg
sources r =
    details [ class "usage-sources" ]
        [ summary []
            [ text ("Coverage · " ++ coverage r.total ++ " · snapshots may be partial or stale") ]
        , div []
            [ text ("Archives: " ++ number r.archives ++ " usable, " ++ number r.invalid ++ " invalid, " ++ number (r.total.agents - r.archives - r.invalid) ++ " absent. Held sessions: " ++ number r.live ++ " snapshots used instead of archives, " ++ number r.unavailable ++ " unavailable or shorter.") ]
        , div []
            [ text ("Only retained factory agents. Excludes chiefs, untracked children and other roles (" ++ number r.omitted ++ " rows skipped). Dashes mean no measured calls. Token counts are not quota usage.") ]
        ]


coverage : UsageGroup -> String
coverage g =
    number g.covered ++ "/" ++ Ui.plural g.agents "agent" ++ " with counters · " ++ Ui.plural g.calls "measured call"
        ++ (if g.missing == 0 then "" else " · " ++ Ui.plural g.missing "message" ++ " without counters")


metrics : List Metric
metrics =
    [ Input, Reads, Output ]


label : Metric -> String
label metric =
    case metric of
        Input -> "Uncached input"
        Reads -> "Cached reads"
        Output -> "Output"


amount : Metric -> UsageGroup -> Int
amount metric =
    case metric of
        Input -> .uncached
        Reads -> .reads
        Output -> .output


number : Int -> String
number n =
    let
        group digits =
            if String.length digits <= 3 then
                digits

            else
                group (String.dropRight 3 digits) ++ "," ++ String.right 3 digits
    in
    group (String.fromInt n)


tokens : Metric -> UsageGroup -> String
tokens metric group =
    if group.calls == 0 then "—" else number (amount metric group)


metricButton : Metric -> Metric -> List (Html Msg) -> Html Msg
metricButton sort metric =
    button
        [ classList [ ( "on", sort == metric ) ], onClick (Rank metric)
        , attribute "aria-pressed" (if sort == metric then "true" else "false")
        , title ("Chart and rank by " ++ String.toLower (label metric))
        ]


heading : Metric -> Metric -> Html Msg
heading sort metric =
    metricButton sort metric
        [ span [] [ text (label metric), Ui.when (sort == metric) (Ui.icon Icon.chevronDown) ] ]


type alias Segment =
    { name : String, count : Int, measured : Bool }


-- Build and report are single groups. Keep every gate round (including
-- unknown rounds) in the same colour, even on the round-by-round chart.
byStage : Metric -> List ( String, UsageGroup ) -> List Segment
byStage metric parts =
    let
        stage key =
            case key of
                "builder" -> "Build"
                "report" -> "Report"
                _ -> "Gate"

        segment name =
            let
                groups =
                    List.filter (\( key, _ ) -> stage key == name) parts |> List.map Tuple.second
            in
            Segment name (List.sum (List.map (amount metric) groups)) (List.any (\g -> g.calls > 0) groups)
    in
    List.map segment [ "Build", "Gate", "Report" ]


colour : Segment -> String
colour s =
    "var(--usage-" ++ String.toLower s.name ++ ")"


percent : Int -> Int -> String
percent n total =
    String.fromFloat (100 * toFloat n / toFloat (max 1 total)) ++ "%"


segmentValue : Segment -> String
segmentValue s =
    if s.measured then number s.count else "—"


charts : Model -> UsageGroup -> List ( String, StreamUsage ) -> Html Msg
charts m total ranked =
    let
        card metric =
            metricButton m.sort metric
                [ span [] [ text (label metric) ]
                , strong [] [ text (tokens metric total) ]
                ]

        parts =
            List.concatMap (Tuple.second >> .parts) ranked

        bars =
            if m.ws == "" then
                ranked
                    |> List.filter (\( _, s ) -> s.total.calls > 0)
                    |> List.take 6
                    |> List.map (\( id, s ) -> ( id, s.total, s.parts ))

            else
                parts
                    |> List.sortBy (partOrder << Tuple.first)
                    |> List.map (\( key, g ) -> ( partLabel key, g, [ ( key, g ) ] ))

        peak =
            List.map (\( _, g, _ ) -> amount m.sort g) bars |> List.maximum |> Maybe.withDefault 0

        chartTitle =
            if m.ws == "" then "Top workstreams" else "Build & gate rounds"
    in
    div [ class "usage-charts" ]
        [ div [ class "usage-metrics" ] (List.map card metrics)
        , div [ class "card usage-bars" ]
            [ Html.h2 [] [ text chartTitle, span [ class "small muted" ] [ text (label m.sort) ] ]
            , div [ class "usage-plot" ] (List.map (bar m peak) bars)
            ]
        , stageChart m (amount m.sort total) (byStage m.sort parts)
        ]


bar : Model -> Int -> ( String, UsageGroup, List ( String, UsageGroup ) ) -> Html Msg
bar m peak ( name, group, parts ) =
    let
        segments =
            byStage m.sort parts

        tip =
            name ++ " · " ++ label m.sort ++ " " ++ tokens m.sort group ++ " · " ++ coverage group
                ++ (if m.ws == "" then
                        "\n" ++ String.join " · " (List.map (\s -> s.name ++ " " ++ segmentValue s) segments)

                    else
                        ""
                   )

        segment s =
            span [ style "width" (percent s.count peak), style "background" (colour s) ] []

        row =
            if m.ws == "" then
                a [ class "usage-bar", href (usageLink m.sort m.window name), title tip, attribute "aria-label" tip ]

            else
                div [ class "usage-bar", title tip ]
    in
    row
        [ span [ class (if m.ws == "" then "ellipsis mono" else "") ] [ text name ]
        , span [ class "usage-stack" ] (List.map segment segments)
        , strong [] [ text (tokens m.sort group) ]
        ]


stageChart : Model -> Int -> List Segment -> Html msg
stageChart m total segments =
    let
        stops offset remaining =
            case remaining of
                [] -> []
                s :: rest ->
                    (colour s ++ " " ++ percent offset total ++ " " ++ percent (offset + s.count) total)
                        :: stops (offset + s.count) rest

        fill =
            if total == 0 then
                "var(--border-soft)"

            else
                "conic-gradient(" ++ String.join "," (stops 0 segments) ++ ")"

        key s =
            div []
                [ span [ class "usage-swatch", style "background" (colour s) ] []
                , text s.name
                , strong [] [ text (segmentValue s) ]
                ]
    in
    div [ class "card usage-stages" ]
        [ Html.h2 [] [ text (if m.ws == "" then "All workstreams by stage" else "By stage") ]
        , div [ class "usage-split" ]
            [ div [ class "usage-ring", style "background" fill ] [ span [] [ text (label m.sort) ] ]
            , div [ class "usage-key" ] (List.map key segments)
            ]
        ]


streamRow : Model -> ( String, StreamUsage ) -> ( String, Html Msg )
streamRow m ( id, stream ) =
    let
        cell metric =
            span [ class "usage-value", classList [ ( "on", m.sort == metric ) ] ]
                [ value metric stream.total ]

        part ( key, group ) =
            div [ class "usage-grid usage-part" ]
                (div [] [ text (partLabel key), div [ class "small muted" ] [ text (coverage group) ] ]
                    :: List.map (\metric -> value metric group) metrics
                )
    in
    ( id
    , details (class "usage-stream" :: (if m.ws == id then [ attribute "open" "" ] else []))
        [ summary [ class "usage-grid" ]
            (span [ class "usage-id" ]
                [ Ui.icon Icon.chevronRight
                , span [] [ strong [ class "mono" ] [ text id ], span [ class "small muted" ] [ text (coverage stream.total) ] ]
                ]
                :: List.map cell metrics
            )
        , div [] (List.map part (List.sortBy (partOrder << Tuple.first) stream.parts))
        , div [ class "page-sub" ]
            [ a [ href (Api.wsHref id) ] [ text "Open workstream", Ui.icon Icon.arrowRight ]
            , Ui.when (m.window /= "all") (a [ href (usageLink m.sort "all" id) ] [ text "All-time usage" ])
            , text "Build combines builder snapshots, including repairs."
            ]
        ]
    )


value : Metric -> UsageGroup -> Html msg
value metric group =
    span [ class "usage-number" ]
        [ span [ class "usage-label small muted" ] [ text (label metric) ]
        , text (tokens metric group)
        ]


partLabel : String -> String
partLabel key =
    case key of
        "builder" -> "Build"
        "report" -> "Report"
        "r?" -> "Gate · unknown round"
        _ -> "Gate round " ++ String.dropLeft 1 key


partOrder : String -> ( Int, Int )
partOrder key =
    case key of
        "builder" -> ( 0, 0 )
        "report" -> ( 3, 0 )
        "r?" -> ( 2, 0 )
        _ -> ( 1, String.toInt (String.dropLeft 1 key) |> Maybe.withDefault 0 )
