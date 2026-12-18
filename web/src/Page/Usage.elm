module Page.Usage exposing (Model, Msg, follow, init, update, view)

import Api exposing (AgentUsage, StreamUsage, UsageCall, UsageGroup, UsageSummary)
import Browser.Dom as Dom
import Dict
import Html exposing (Html, a, button, details, div, h1, span, strong, summary, text)
import Html.Attributes exposing (attribute, class, classList, disabled, href, style, tabindex, title)
import Html.Events exposing (on, onBlur, onClick, onFocus, onMouseEnter, onMouseLeave)
import Html.Keyed as Keyed
import Html.Lazy as Lazy
import Icon
import Json.Decode as D
import Task
import Ui


-- Keep a snapshot across changes in granularity. A direct workstream link
-- only needs that workstream's archives, even for an all-time view.
type alias Model =
    { selection : Selection, scope : String, sort : Metric
    , result : Maybe (Result Api.Error UsageSummary)
    , offsets : Dict.Dict String Float
    , inspecting : Maybe Point
    }


type alias Selection =
    { window : String, ws : String, agent : String, streams : Bool, share : Bool }


type Metric
    = Input
    | Reads
    | Writes
    | Output


type Msg
    = Refresh
    | Loaded (Result Api.Error UsageSummary)
    | Rank Metric
    | Inspect (Maybe Point)
    | Remember String Float
    | Scrolled


windows : List String
windows =
    [ "24h", "7d", "30d", "all" ]


selection : (String -> String) -> Selection
selection q =
    let
        window =
            if List.member (q "window") windows then q "window" else if q "ws" == "" then "24h" else "all"
    in
    Selection window (q "ws") (q "agent") (q "by" == "streams") (q "scale" == "share")


link : Selection -> String
link s =
    Api.usageHref s.window s.ws
        ++ (if s.agent == "" then "" else "&agent=" ++ Api.escape s.agent)
        ++ (if s.streams then "&by=streams" else "")
        ++ (if s.share then "&scale=share" else "")


init : (String -> String) -> ( Model, Cmd Msg )
init q =
    let
        s =
            selection q
    in
    update Refresh (Model s s.ws Input Nothing Dict.empty Nothing)


plotKey : Selection -> String
plotKey s =
    link { s | share = False }


follow : (String -> String) -> Model -> Maybe ( Model, Cmd Msg )
follow q m =
    let
        s =
            selection q
    in
    if s.window == m.selection.window && (m.scope == "" || m.scope == s.ws) then
        Just
            ( { m | selection = s, inspecting = Nothing }
            , if plotKey s == plotKey m.selection then
                Cmd.none

              else
                Cmd.batch
                    [ Task.perform (always Scrolled) (Dom.setViewport 0 0)
                    , Task.attempt (always Scrolled)
                        (Dom.setViewportOf "usage-scroll" (Dict.get (plotKey s) m.offsets |> Maybe.withDefault 0) 0)
                    ]
            )

    else
        Nothing


update : Msg -> Model -> ( Model, Cmd Msg )
update msg m =
    case msg of
        Refresh ->
            ( { m | result = Nothing, inspecting = Nothing }, Api.getUsage m.selection.window m.scope Loaded )

        Loaded result ->
            ( { m | result = Just result }, Cmd.none )

        Rank metric ->
            ( { m | sort = metric }, Cmd.none )

        Inspect point ->
            ( { m | inspecting = point }, Cmd.none )

        Remember key offset ->
            ( { m | offsets = Dict.insert key offset m.offsets }, Cmd.none )

        Scrolled ->
            ( m, Cmd.none )


option : Bool -> Selection -> String -> Html msg
option active s name =
    a [ href (link s), classList [ ( "on", active ) ] ] [ text name ]


view : Model -> { title : String, body : List (Html Msg) }
view m =
    let
        s =
            m.selection

        period key =
            option (s.window == key) { s | window = key } (if key == "all" then "All time" else key)
    in
    { title = "Token usage · fab"
    , body =
        [ div [ class "usage" ]
            [ div [ class "page-title-row" ]
                [ h1 [ class "page-title grow" ] [ text "Factory token usage" ]
                , div [ class "usage-period" ] (List.map period windows)
                , Ui.btn "" [ onClick Refresh, disabled (m.result == Nothing) ] [ Ui.icon Icon.refreshCw, text "Refresh" ]
                ]
            , Ui.when (s.ws /= "")
                (div [ class "row usage-path" ]
                    [ a [ href (link { s | ws = "", agent = "" }) ] [ text "All workstreams" ]
                    , Ui.icon Icon.chevronRight
                    , if s.agent == "" then
                        strong [ class "mono" ] [ text s.ws ]

                      else
                        a [ class "mono", href (link { s | agent = "" }) ] [ text s.ws ]
                    , Ui.when (s.agent /= "") (span [] [ Ui.icon Icon.chevronRight, text " API calls" ])
                    ]
                )
            , case m.result of
                Nothing -> Ui.loading
                Just (Err e) -> Ui.errorBanner e.message
                Just (Ok report) -> dashboard m report
            ]
        ]
    }


stamp : String -> String
stamp iso =
    String.left 19 iso |> String.replace "T" " "


dashboard : Model -> UsageSummary -> Html Msg
dashboard m report =
    let
        s =
            m.selection

        start =
            if s.window == "all" then "before " else "from " ++ stamp report.since ++ " to "

        streams =
            selectedStreams s report

        agent =
            selectedAgent s report

        total =
            case agent of
                Just item ->
                    item.total

                Nothing ->
                    if s.ws == "" then
                        report.total

                    else
                        List.head streams |> Maybe.map (Tuple.second >> .total) |> Maybe.withDefault empty
    in
    div [ class "usage-body" ]
        [ div [ class "page-sub" ]
            [ text ("Agents first recorded " ++ start ++ stamp report.until ++ " UTC · Whole snapshots, not call times") ]
        , if s.agent /= "" && agent == Nothing then
            div [ class "card usage-empty" ] [ text "Agent unavailable in this window." ]

          else if List.isEmpty streams then
            div [ class "card usage-empty" ] [ text "No retained factory agents in this window." ]

          else
            div [ class "card usage-chart" ]
                [ controls s agent total (List.length streams)
                , readout total m.inspecting
                , if s.agent /= "" && total.calls + total.missing == 0 then
                    div [ class "usage-empty" ] [ text "No recorded calls available for this agent." ]

                  else
                    Lazy.lazy2 plot s report
                , div [ class "usage-caption small muted" ]
                    [ text "Uncached input includes new material, not just cache misses. Warm calls read from cache. Dashes mean unavailable." ]
                ]
        , sources m.scope report
        , Lazy.lazy3 rankings s m.sort report
        ]


sources : String -> UsageSummary -> Html msg
sources scope r =
    details [ class "usage-sources" ]
        [ summary []
            [ text ((if scope == "" then "Factory coverage" else "Workstream coverage") ++ " · " ++ coverage r.total ++ " · snapshots may be partial or stale") ]
        , div []
            [ text ("Archives: " ++ number r.archives ++ " usable, " ++ number r.invalid ++ " invalid, " ++ number (r.total.agents - r.archives - r.invalid) ++ " absent. Held sessions: " ++ number r.live ++ " snapshots used instead of archives, " ++ number r.unavailable ++ " unavailable or shorter.") ]
        , div []
            [ text ("Only retained factory agents. Excludes chiefs, untracked children and other roles (" ++ number r.omitted ++ " rows skipped). Only measured calls contribute. Token counts and shares are not quota usage.") ]
        ]


coverage : UsageGroup -> String
coverage g =
    number g.covered ++ "/" ++ Ui.plural g.agents "agent" ++ " with counters · " ++ Ui.plural g.calls "measured call"
        ++ (if g.missing == 0 then "" else " · " ++ Ui.plural g.missing "message" ++ " without counters")


metrics : List Metric
metrics =
    [ Input, Reads, Writes, Output ]


label : Metric -> String
label metric =
    case metric of
        Input -> "Uncached input"
        Reads -> "Cached reads"
        Writes -> "Cache writes"
        Output -> "Output"


colour : Metric -> String
colour metric =
    case metric of
        Input -> "var(--usage-input)"
        Reads -> "var(--usage-reads)"
        Writes -> "var(--usage-writes)"
        Output -> "var(--usage-output)"


amount : Metric -> UsageGroup -> Int
amount metric =
    case metric of
        Input -> .uncached
        Reads -> .reads
        Writes -> .writes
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


-- ACTIVITY


type alias Point =
    { name : String, tick : String, group : UsageGroup, target : Maybe Selection }


empty : UsageGroup
empty =
    UsageGroup 0 0 0 0 0 0 0 0 0 0


callPoint : Maybe UsageCall -> Point
callPoint call =
    case call of
        Nothing ->
            Point "Counters unavailable" "" { empty | missing = 1 } Nothing

        Just c ->
            let
                warm =
                    c.reads > 0

                group =
                    { empty | uncached = c.uncached, reads = c.reads, writes = c.writes, output = c.output, calls = 1
                    , warm = if warm then 1 else 0, warmInput = if warm then c.uncached else 0
                    }
            in
            Point (if warm then "Warm call" else "No cache reads") "" group Nothing


agentName : AgentUsage -> String
agentName item =
    (if item.round == "" then partLabel item.role else partLabel item.round ++ " · " ++ item.role)
        ++ " · " ++ stamp item.created ++ " UTC"


selectedAgent : Selection -> UsageSummary -> Maybe AgentUsage
selectedAgent s report =
    if s.agent == "" then
        Nothing

    else
        List.filter (\item -> item.key == s.agent && item.ws == s.ws) report.agents |> List.head


selectedStreams : Selection -> UsageSummary -> List ( String, StreamUsage )
selectedStreams s report =
    if s.ws == "" then
        report.streams

    else
        List.filter (\( id, _ ) -> id == s.ws) report.streams


points : Selection -> UsageSummary -> List Point
points s report =
    let
        agentPoint item =
            Point ((if s.ws == "" then item.ws ++ " · " else "") ++ agentName item)
                (if s.ws == "" then item.ws else if item.round == "" then partLabel item.role else item.round ++ " " ++ item.role)
                item.total
                (Just { s | ws = item.ws, agent = item.key })
    in
    if s.agent /= "" then
        selectedAgent s report
            |> Maybe.map .series
            |> Maybe.withDefault []
            |> List.map callPoint

    else if s.streams && s.ws == "" then
        let
            -- Order by first agent in the window, not the ranking or path.
            first =
                List.indexedMap (\i item -> ( item.ws, i )) report.agents |> List.reverse |> Dict.fromList
        in
        report.streams
            |> List.sortBy (\( id, _ ) -> Dict.get id first |> Maybe.withDefault 0)
            |> List.map (\( id, stream ) -> Point id id stream.total (Just { s | ws = id }))

    else
        List.filter (\item -> s.ws == "" || s.ws == item.ws) report.agents |> List.map agentPoint


controls : Selection -> Maybe AgentUsage -> UsageGroup -> Int -> Html msg
controls s agent total count =
    let
        heading =
            case agent of
                Just item -> Ui.plural (List.length item.series) "API call" ++ " · " ++ agentName item
                Nothing -> if s.streams && s.ws == "" then Ui.plural count "workstream" else Ui.plural total.agents "agent"
    in
    div [ class "row usage-controls" ]
        [ Html.h2 [ class "grow" ] [ text heading ]
        , Ui.when (s.ws == "")
            (div [ class "usage-period" ]
                [ option s.streams { s | streams = True } "Workstreams"
                , option (not s.streams) { s | streams = False } "Agents"
                ]
            )
        , div [ class "usage-period" ]
            [ option (not s.share) { s | share = False } "Tokens"
            , option s.share { s | share = True } "100%"
            ]
        ]


warmMean : UsageGroup -> Float
warmMean g =
    toFloat g.warmInput / toFloat (max 1 g.warm)


warmText : UsageGroup -> String
warmText g =
    if g.warm == 0 then "—" else number (round (warmMean g))


readout : UsageGroup -> Maybe Point -> Html msg
readout total inspecting =
    let
        g =
            Maybe.map .group inspecting |> Maybe.withDefault total

        description =
            case inspecting of
                Nothing -> "Total · " ++ coverage total
                Just point -> point.name ++ (if g.agents == 0 then "" else " · " ++ coverage g)

        key name color count =
            div []
                [ span [ class "usage-swatch", style "background" color ] []
                , text name
                , strong [] [ text count ]
                ]
    in
    div [ class "usage-readout" ]
        [ div [ class "usage-context ellipsis", title description ] [ text description ]
        , div [ class "usage-metrics" ]
            (List.map (\metric -> key (label metric) (colour metric) (tokens metric g)) metrics
                ++ [ key "Uncached / warm call" "transparent" (warmText g) ]
            )
        ]


stackSize : UsageGroup -> Int
stackSize g =
    g.uncached + g.reads + g.writes + g.output


-- Round up in decimal steps, keeping both plots on a zero baseline.
ceilingFor : Float -> Float
ceilingFor peak =
    let
        step n =
            if n * 10 < peak then step (n * 10) else n

        unit =
            step 1 / 2
    in
    toFloat (ceiling (max 1 peak / unit)) * unit


abbreviate : Float -> String
abbreviate n =
    let
        short divisor suffix =
            String.fromFloat (toFloat (round (n * 100 / divisor)) / 100) ++ suffix
    in
    if n >= 1000000000 then short 1000000000 "B"
    else if n >= 1000000 then short 1000000 "M"
    else if n >= 1000 then short 1000 "k"
    else short 1 ""


plot : Selection -> UsageSummary -> Html Msg
plot s report =
    let
        items =
            points s report

        peak f =
            List.foldl (\p n -> max n (f p.group)) 0 items |> ceilingFor

        scale =
            peak (toFloat << stackSize)

        warmScale =
            peak warmMean

        ticks top share steps =
            List.range 0 steps
                |> List.reverse
                |> List.map (\i -> span [] [ text (if share then String.fromInt (i * 100 // steps) ++ "%" else abbreviate (top * toFloat i / toFloat steps)) ])

        order =
            if s.agent /= "" then "Recorded call order"
            else if s.streams && s.ws == "" then "First agent in window · Select a workstream"
            else "First recorded · Select an agent for calls"
    in
    div [ class "usage-plot" ]
        [ div [ class "usage-axis" ] (ticks scale s.share 4)
        , div [ class "usage-axis usage-lower" ] (ticks warmScale False 2)
        , div [ class "usage-warm-title" ]
            [ strong [] [ text "Uncached input per warm call" ], span [ class "small muted" ] [ text "Mean · tokens" ] ]
        , div
            [ class "usage-scroll", Html.Attributes.id "usage-scroll"
            , on "scroll" (D.map (Remember (plotKey s)) (D.at [ "target", "scrollLeft" ] D.float))
            ]
            [ div [ class "usage-columns" ] (List.indexedMap (column s.share scale warmScale (List.length items)) items) ]
        , div [ class "usage-order small muted" ] [ text order, span [] [ text "Oldest → Newest" ] ]
        ]


column : Bool -> Float -> Float -> Int -> Int -> Point -> Html Msg
column share scale warmScale count index point =
    let
        g =
            point.group

        position =
            index + 1

        name =
            "#" ++ String.fromInt position ++ " · " ++ point.name

        tip =
            name ++ " · " ++ String.join " · " (List.map (\metric -> label metric ++ " " ++ tokens metric g) metrics)
                ++ " · Uncached per warm call " ++ warmText g

        focus =
            Inspect (Just { point | name = name })

        attrs =
            [ class "usage-column", attribute "aria-label" tip
            , onMouseEnter focus, onMouseLeave (Inspect Nothing), onFocus focus, onBlur (Inspect Nothing)
            ]

        node =
            case point.target of
                Just target -> a (href (link target) :: attrs)
                Nothing -> span (tabindex 0 :: attribute "role" "img" :: attrs)

        height n top =
            style "height" (String.fromFloat (100 * n / max 1 top) ++ "%")

        segment metric =
            span [ style "background" (colour metric), height (toFloat (amount metric g)) (if share then toFloat (stackSize g) else scale) ] []

        missing =
            span [ class "usage-gap" ] [ text "—" ]

        tick =
            count <= 12 || modBy (if count >= 100 then 10 else 5) position == 0
    in
    node
        [ span [ class "usage-stack" ] (if g.calls == 0 then [ missing ] else List.map segment metrics)
        , span [ class "usage-stack usage-warm" ]
            [ if g.warm == 0 then missing else span [ height (warmMean g) warmScale ] [] ]
        , span [ class "usage-tick" ] [ text (if tick then String.fromInt position else "") ]
        , Ui.when (point.tick /= "") (span [ class "usage-name ellipsis" ] [ text point.tick ])
        ]


-- RANKINGS


rankings : Selection -> Metric -> UsageSummary -> Html Msg
rankings s sort report =
    let
        ranked =
            selectedStreams s report
                |> List.sortBy (\( id, stream ) -> ( if stream.total.calls == 0 then 1 else 0, negate (amount sort stream.total), id ))

        heading metric =
            button
                [ classList [ ( "on", sort == metric ) ], onClick (Rank metric)
                , attribute "aria-pressed" (if sort == metric then "true" else "false")
                , title ("Rank by " ++ String.toLower (label metric))
                ]
                [ span [] [ text (label metric), Ui.when (sort == metric) (Ui.icon Icon.chevronDown) ] ]
    in
    Ui.when (not (List.isEmpty ranked))
        (div [ class "card usage-list" ]
            [ div [ class "usage-grid usage-head" ]
                (div []
                    [ strong [] [ text (if s.ws == "" then Ui.plural (List.length ranked) "workstream" else "Workstream totals") ]
                    , Ui.when (s.ws == "") (div [ class "small muted" ] [ text ("Ranked by " ++ String.toLower (label sort)) ])
                    ]
                    :: List.map heading metrics
                )
            , Keyed.node "div" [] (List.map (streamRow s sort) ranked)
            ]
        )


streamRow : Selection -> Metric -> ( String, StreamUsage ) -> ( String, Html Msg )
streamRow s sort ( id, stream ) =
    let
        cell metric =
            span [ class "usage-value", classList [ ( "on", sort == metric ) ] ]
                [ value metric stream.total ]

        part ( key, group ) =
            div [ class "usage-grid usage-part" ]
                (div [] [ text (partLabel key), div [ class "small muted" ] [ text (coverage group) ] ]
                    :: List.map (\metric -> value metric group) metrics
                )
    in
    ( id
    , details (class "usage-stream" :: (if s.ws == id then [ attribute "open" "" ] else []))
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
            , Ui.when (s.window /= "all") (a [ href (link { s | window = "all", ws = id, agent = "" }) ] [ text "All-time usage" ])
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
