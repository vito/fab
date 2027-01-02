module Page.Usage exposing (Model, Msg, follow, init, update, view)

import Api exposing (AgentUsage, StreamUsage, UsageCall, UsageConfig, UsageGroup, UsageSummary)
import Array exposing (Array)
import Browser.Dom as Dom
import Browser.Navigation as Nav
import Dict
import Html exposing (Html, a, button, details, div, h1, span, strong, summary, text)
import Html.Attributes exposing (attribute, class, classList, disabled, href, style, tabindex, title)
import Html.Events exposing (on, onClick, onFocus, onInput, onMouseEnter, onMouseLeave, preventDefaultOn)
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
    , result : Maybe (Result Api.Error Chart)
    , offsets : Dict.Dict String Float
    , pins : Dict.Dict String Int
    , hover : Maybe Int
    , lastMouse : Maybe ( Float, Float )
    , touchPress : Bool
    }


type alias Chart =
    { snapshot : UsageSummary
    , streams : List ( String, StreamUsage )
    , agent : Maybe AgentUsage
    , total : UsageGroup
    , configured : String
    , items : Array Point
    }


type alias Selection =
    { window : String, ws : String, agent : String, streams : Bool, share : Bool, route : String }


type Metric
    = Input
    | Reads
    | Writes
    | Output


type Msg
    = Refresh
    | Loaded (Result Api.Error UsageSummary)
    | Rank Metric
    | Filter String
    | Hover Int Float Float
    | Enter Int
    | Wheel Int
    | Leave
    | Press String
    | Activate Int (Maybe Selection)
    | Pin Int
    | Step Int
    | Clear
    | Remember String Float
    | NoOp


windows : List String
windows =
    [ "24h", "7d", "30d", "all" ]


selection : (String -> String) -> Selection
selection q =
    let
        window =
            if List.member (q "window") windows then q "window" else if q "ws" == "" then "24h" else "all"

        -- Previous links always included window, but omitted agents and tokens.
        landing =
            List.all (\key -> q key == "") [ "window", "ws", "agent", "by", "scale" ]
    in
    Selection window (q "ws") (q "agent") (landing || q "by" == "streams") (q "scale" == "share") (q "route")


link : Selection -> String
link s =
    Api.usageHref s.window s.ws
        ++ (if s.agent == "" then "" else "&agent=" ++ Api.escape s.agent)
        ++ (if s.streams then "&by=streams" else "&by=agents")
        ++ (if s.share then "&scale=share" else "&scale=tokens")
        ++ (if s.route == "" then "" else "&route=" ++ Api.escape s.route)


init : (String -> String) -> ( Model, Cmd Msg )
init q =
    let
        s =
            selection q
    in
    ( Model s s.ws Input Nothing Dict.empty Dict.empty Nothing Nothing False, Api.getUsage s.window s.ws Loaded )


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
            ( { m | selection = s, hover = Nothing, result = Maybe.map (Result.map (.snapshot >> chart s)) m.result }
            , if plotKey s == plotKey m.selection then
                Cmd.none

              else
                Cmd.batch
                    [ Task.perform (always NoOp) (Dom.setViewport 0 0)
                    , Task.attempt (always NoOp)
                        (Dom.setViewportOf "usage-scroll" (Dict.get (plotKey s) m.offsets |> Maybe.withDefault 0) 0)
                    ]
            )

    else
        Nothing


update : Nav.Key -> Msg -> Model -> ( Model, Cmd Msg )
update nav msg m =
    let
        s =
            m.selection

        pin i =
            { m | pins = Dict.insert (plotKey s) i m.pins, hover = Nothing }

        focus i =
            Task.attempt (always NoOp) (Dom.focus (columnId i))
    in
    case msg of
        Refresh ->
            ( { m | result = Nothing, hover = Nothing, pins = Dict.empty, offsets = Dict.empty }, Api.getUsage s.window m.scope Loaded )

        Loaded result ->
            ( { m | result = Just (Result.map (chart s) result) }, Cmd.none )

        Rank metric ->
            ( { m | sort = metric }, Cmd.none )

        Filter route ->
            ( m, Nav.pushUrl nav (link { s | route = route }) )

        -- A parked mouse can re-enter a different column after Back or
        -- a tap. WebKit even sends mousemove at the old coordinates.
        Hover index x y ->
            if m.lastMouse == Just ( x, y ) then
                ( m, Cmd.none )

            else
                ( { m | hover = Just index, lastMouse = Just ( x, y ) }, Cmd.none )

        -- Scrolling moves columns under a stationary mouse. Wheel resumes
        -- preview after a pin; entry follows the column, not the wheel
        -- target, which can stay fixed throughout the gesture.
        Wheel index ->
            ( { m | hover = Just (Maybe.withDefault index m.hover) }, Cmd.none )

        Enter index ->
            ( { m | hover = Maybe.map (always index) m.hover }, Cmd.none )

        Leave ->
            if m.hover == Nothing then
                ( m, Cmd.none )

            else
                ( { m | hover = Nothing, lastMouse = Nothing }, Cmd.none )

        -- WebKit can report a tap's compatibility click as a mouse click.
        -- Remember the initiating pointer, not the device's capabilities.
        Press pointer ->
            ( { m | touchPress = pointer /= "mouse" }, Cmd.none )

        Activate i target ->
            let
                selected = pin i
            in
            ( { selected | touchPress = False }
            , case ( m.touchPress, target ) of
                ( False, Just detail ) -> Nav.pushUrl nav (link detail)
                ( True, _ ) -> focus i
                _ -> Cmd.none
            )

        Pin i ->
            ( pin i, Cmd.none )

        Step i ->
            ( pin i, focus i )

        Clear ->
            ( { m | pins = Dict.remove (plotKey s) m.pins, hover = Nothing }, Cmd.none )

        Remember key offset ->
            ( { m | offsets = Dict.insert key offset m.offsets }, Cmd.none )

        NoOp ->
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
                , a [ class "small", href ("/static/dang/findings/?page=usage&" ++ String.dropLeft (String.length "/usage?") (link s)) ] [ text "Try the Dang version" ]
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


dashboard : Model -> Chart -> Html Msg
dashboard m data =
    let
        s =
            m.selection

        start =
            if s.window == "all" then "before " else "from " ++ stamp data.snapshot.since ++ " to "

        pinned =
            Dict.get (plotKey s) m.pins

        inspecting =
            case m.hover of
                Just index -> Just index
                Nothing -> pinned
    in
    div [ class "usage-body" ]
        [ div [ class "row" ]
            [ div [ class "page-sub grow" ]
                [ text ("Agents first recorded " ++ start ++ stamp data.snapshot.until ++ " UTC · Whole snapshots, not call times") ]
            , Ui.when (s.ws == "" || List.isEmpty data.streams) (Lazy.lazy2 routeFilter s.route data.snapshot)
            ]
        , if List.isEmpty data.streams then
            div [ class "card usage-empty" ] [ text "No retained factory agents match this selection." ]

          else if s.agent /= "" && data.agent == Nothing then
            div [ class "card usage-empty" ] [ text "Agent unavailable in this window." ]

          else
            div [ classList [ ( "card usage-chart", True ), ( "previewing", m.hover /= Nothing ) ] ]
                [ controls s data.agent data.total (List.length data.streams)
                , readout data inspecting (pinned /= Nothing && pinned == inspecting)
                , if Array.isEmpty data.items then
                    div [ class "usage-empty" ] [ text "No recorded calls available for this agent." ]

                  else
                    Lazy.lazy3 plot s data.items (Maybe.withDefault -1 pinned)
                , div [ class "usage-caption small muted" ]
                    [ text "Providers may count new input as cache writes. Less uncached input alone doesn’t mean better reuse. Warm calls read from cache. Dashes mean unavailable."
                    , Ui.when (s.agent /= "" && data.total.compactions > 0)
                        (text " Dashed lines mark compactions: older messages replaced by a summary.")
                    ]
                ]
        , sources m.scope data.total data.snapshot
        , Lazy.lazy3 rankings s m.sort data.streams
        ]


sources : String -> UsageGroup -> UsageSummary -> Html msg
sources scope total r =
    details [ class "usage-sources" ]
        [ summary []
            [ text ("Coverage · " ++ coverage total ++ " · snapshots may be partial or stale") ]
        , div []
            [ text "Models are workstream settings, not observed per call. Defaults and automatic providers may vary." ]
        , strong [] [ text (if scope == "" then "Full factory snapshot before filtering" else "Full workstream snapshot") ]
        , div []
            [ text ("Archives: " ++ number r.archives ++ " usable, " ++ number r.invalid ++ " invalid, " ++ number (r.total.agents - r.archives - r.invalid) ++ " absent. Held sessions: " ++ number r.live ++ " snapshots used instead of archives, " ++ number r.unavailable ++ " unavailable or shorter.") ]
        , div []
            [ text ("Only retained factory agents. Excludes chiefs, untracked children and other roles (" ++ number r.omitted ++ " rows skipped). Only measured calls contribute. Token counts and shares are not quota usage.") ]
        ]


coverage : UsageGroup -> String
coverage g =
    number g.covered ++ "/" ++ Ui.plural g.agents "agent" ++ " with counters · " ++ Ui.plural g.calls "measured call"
        ++ (if g.missing == 0 then "" else " · " ++ Ui.plural g.missing "message" ++ " without counters")
        ++ (if g.compactions == 0 then "" else " · " ++ Ui.plural g.compactions "compaction")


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
    { name : String, tick : String, configured : String, group : UsageGroup, target : Maybe Selection, compaction : Bool }


empty : UsageGroup
empty =
    UsageGroup 0 0 0 0 0 0 0 0 0 0 0


callPoints : AgentUsage -> List Point
callPoints item =
    let
        calls =
            Array.fromList item.series

        compaction i =
            List.member i item.compactions

        -- What the nearest reply on that side sent. A summary's own request
        -- carries only the messages it replaces.
        context step i =
            if compaction i then
                context step (i + step)

            else
                Array.get i calls |> Maybe.andThen identity |> Maybe.map (\c -> Ui.tokenSize (c.uncached + c.reads + c.writes))

        name i call =
            "Compacted"
                ++ (context -1 i |> Maybe.map ((++) " ") |> Maybe.withDefault "")
                ++ (context 1 i |> Maybe.map ((++) " → ") |> Maybe.withDefault "")
                ++ (Maybe.map (\c -> " · " ++ Ui.tokenSize c.output ++ " summary") call |> Maybe.withDefault "")

        point i call =
            let
                plain =
                    callPoint (configLabel item.configured) call
            in
            if compaction i then { plain | name = name i call, compaction = True } else plain
    in
    List.indexedMap point item.series


callPoint : String -> Maybe UsageCall -> Point
callPoint configured call =
    case call of
        Nothing ->
            Point "Counters unavailable" "" configured { empty | missing = 1 } Nothing False

        Just c ->
            let
                warm =
                    c.reads > 0

                group =
                    { empty | uncached = c.uncached, reads = c.reads, writes = c.writes, output = c.output, calls = 1
                    , warm = if warm then 1 else 0, warmInput = if warm then c.uncached else 0
                    }
            in
            Point (if warm then "Warm call" else "No cache reads") "" configured group Nothing False


agentName : AgentUsage -> String
agentName item =
    (if item.round == "" then partLabel item.role else partLabel item.round ++ " · " ++ item.role)
        ++ " · " ++ stamp item.created ++ " UTC"


routeKey : StreamUsage -> String
routeKey stream =
    case stream.configured of
        Nothing -> if stream.mixed then "mixed" else "unknown"
        Just c -> c.provider ++ "/" ++ c.model


routeLabel : StreamUsage -> String
routeLabel stream =
    if stream.mixed then "Different models by stage" else configLabel stream.configured


configLabel : Maybe UsageConfig -> String
configLabel configured =
    case configured of
        Nothing -> "Unknown"
        Just c ->
            if c.model == "" then "Engine default (unknown)"
            else if c.provider == "" then c.model ++ " (auto provider)"
            else c.provider ++ " / " ++ c.model


routeFilter : String -> UsageSummary -> Html Msg
routeFilter route report =
    let
        choices =
            List.map (\( _, stream ) -> ( routeKey stream, routeLabel stream )) report.streams |> Dict.fromList

        available =
            if route /= "" && not (Dict.member route choices) then
                Dict.insert route (route ++ " (unavailable)") choices

            else
                choices

        choice ( key, name ) =
            -- Set the attribute even for "": otherwise the option can submit its label.
            Html.option [ attribute "value" key, Html.Attributes.selected (route == key) ] [ text name ]
    in
    Html.label [ class "usage-filter" ]
        [ text "Configured model"
        , Html.select [ onInput Filter ] (List.map choice (( "", "All models" ) :: Dict.toList available))
        ]


add : UsageGroup -> UsageGroup -> UsageGroup
add a b =
    UsageGroup (a.uncached + b.uncached) (a.reads + b.reads) (a.writes + b.writes) (a.output + b.output)
        (a.calls + b.calls) (a.missing + b.missing) (a.agents + b.agents) (a.covered + b.covered)
        (a.warm + b.warm) (a.warmInput + b.warmInput) (a.compactions + b.compactions)


-- Filter whole workstreams before deriving any series or totals. The saved
-- configuration applies even to agents without a usable archive.
chart : Selection -> UsageSummary -> Chart
chart s report =
    let
        streams =
            List.filter (\( id, stream ) -> (s.ws == "" || id == s.ws) && (s.route == "" || routeKey stream == s.route)) report.streams

        byId =
            Dict.fromList streams

        configured =
            case streams of
                [] -> "Unknown"
                ( _, first ) :: rest ->
                    if List.all (\( _, stream ) -> routeKey stream == routeKey first) rest then
                        routeLabel first

                    else
                        "Mixed settings"

        agents =
            List.filter (\item -> Dict.member item.ws byId) report.agents

        agent =
            if s.agent == "" then Nothing else List.filter (\item -> item.key == s.agent && item.ws == s.ws) agents |> List.head

        agentPoint item =
            Point ((if s.ws == "" then item.ws ++ " · " else "") ++ agentName item)
                (if s.ws == "" then item.ws else if item.round == "" then partLabel item.role else item.round ++ " " ++ item.role)
                (configLabel item.configured)
                item.total
                (Just { s | ws = item.ws, agent = item.key })
                False

        total =
            if s.agent /= "" then
                Maybe.map .total agent |> Maybe.withDefault empty

            else
                List.foldl (\( _, stream ) -> add stream.total) empty streams

        points =
            if s.agent /= "" then
                Maybe.map callPoints agent |> Maybe.withDefault []

            else if s.streams && s.ws == "" then
                let
                    -- Order by first agent in the window, not the ranking or path.
                    first =
                        List.indexedMap (\i item -> ( item.ws, i )) agents |> List.reverse |> Dict.fromList
                in
                streams
                    |> List.sortBy (\( id, _ ) -> Dict.get id first |> Maybe.withDefault 0)
                    |> List.map (\( id, stream ) -> Point id id (routeLabel stream) stream.total (Just { s | ws = id }) False)

            else
                List.map agentPoint agents
    in
    Chart report streams agent total configured (Array.fromList points)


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


readout : Chart -> Maybe Int -> Bool -> Html Msg
readout data inspecting pinned =
    let
        index =
            Maybe.withDefault -1 inspecting

        point =
            Array.get index data.items

        g =
            Maybe.map .group point |> Maybe.withDefault data.total

        name =
            case point of
                Nothing -> "Total"
                Just p -> pointName index p

        configured =
            Maybe.map .configured point |> Maybe.withDefault data.configured

        last =
            Array.length data.items - 1

        step target direction =
            button [ disabled (target < 0 || target > last), onClick (Step target), attribute "aria-label" (direction ++ " column") ]
                [ Ui.icon Icon.chevronRight ]

        actions =
            div [ class "usage-actions" ]
                [ step (if index < 0 then last else index - 1) "Previous"
                , step (index + 1) "Next"
                , button [ onClick Clear, disabled (index < 0) ] [ text "Total" ]
                , case ( pinned, Maybe.andThen .target point ) of
                    ( True, Just target ) ->
                        a [ href (link target) ] [ text (if target.agent == "" then "View agents" else "View calls"), Ui.icon Icon.arrowRight ]

                    ( False, Just target ) ->
                        span [ class "muted" ] [ text (if target.agent == "" then "Click for agents" else "Click for calls") ]

                    ( True, Nothing ) -> span [ class "muted" ] [ text "Pinned" ]
                    ( False, Nothing ) ->
                        span [ class "muted" ] [ text (if last < 0 then "" else if index < 0 then "Tap to pin" else "Click to pin") ]
                ]

        key metricName color count =
            div []
                [ span [ class "usage-swatch", style "background" color ] []
                , text metricName
                , strong [] [ text count ]
                ]
    in
    div [ class "usage-readout" ]
        [ div [ class "usage-inspector" ]
            [ div [ classList [ ( "usage-context", True ), ( "pinned", pinned ) ] ]
                [ strong [] [ text name ]
                , text " "
                , span [] [ text ("Configured: " ++ configured) ]
                , Ui.when (g.agents > 0) (div [ class "muted" ] [ text (coverage g) ])
                ]
            , actions
            ]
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


plot : Selection -> Array Point -> Int -> Html Msg
plot s series pinned =
    let
        items =
            Array.toList series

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

        ( order, hint ) =
            if s.agent /= "" then
                ( "Recorded call order", "Click or tap to pin" )

            else if s.streams && s.ws == "" then
                ( "First agent in window", "Click to view agents · Tap to pin" )

            else
                ( "First recorded", "Click to view calls · Tap to pin" )
    in
    div [ class "usage-plot" ]
        [ div [ class "usage-axis" ] (ticks scale s.share 4)
        , div [ class "usage-axis usage-lower" ] (ticks warmScale False 2)
        , div [ class "usage-warm-title" ]
            [ strong [] [ text "Uncached input per warm call" ], span [ class "small muted" ] [ text "Mean · tokens" ] ]
        -- Don't carry focus from the clicked column into an unrelated
        -- button at the same index on the next chart.
        , Keyed.node "div"
            [ class "usage-scroll", Html.Attributes.id "usage-scroll"
            , on "scroll" (D.map (Remember (plotKey s)) (D.at [ "target", "scrollLeft" ] D.float))
            ]
            [ ( plotKey s
              , div [ class "usage-columns", onMouseLeave Leave ]
                    (List.indexedMap (column s.share scale warmScale (Array.length series) pinned) items)
              )
            ]
        , div [ class "usage-order small muted" ] [ text (order ++ " · Oldest → Newest"), span [] [ text ("Hover to preview · " ++ hint) ] ]
        ]


columnId : Int -> String
columnId i =
    "usage-column-" ++ String.fromInt i


pointName : Int -> Point -> String
pointName index point =
    "#" ++ String.fromInt (index + 1) ++ " · " ++ point.name


column : Bool -> Float -> Float -> Int -> Int -> Int -> Point -> Html Msg
column share scale warmScale count pinned index point =
    let
        g =
            point.group

        position =
            index + 1

        tip =
            pointName index point ++ " · " ++ String.join " · " (List.map (\metric -> label metric ++ " " ++ tokens metric g) metrics)
                ++ " · Uncached per warm call " ++ warmText g ++ " · Configured: " ++ point.configured
                ++ (if g.agents == 0 then "" else " · " ++ coverage g)

        -- Mouse focus would pin and expand a wrapped readout, moving the
        -- column out from under the pointer before the click lands.
        press mouseButton =
            ( NoOp, mouseButton == 0 && point.target /= Nothing )

        -- Keyboard activation has no click count. Older click events
        -- have a count but no pointerType.
        activate pointer clicks =
            Activate index (if pointer == "mouse" && clicks > 0 then point.target else Nothing)

        move key =
            case key of
                "ArrowLeft" -> D.succeed ( Step (max 0 (index - 1)), True )
                "ArrowRight" -> D.succeed ( Step (min (count - 1) (index + 1)), True )
                "Escape" -> D.succeed ( Clear, True )
                _ -> D.fail "Not a chart key"

        height n top =
            style "height" (String.fromFloat (100 * n / max 1 top) ++ "%")

        segment metric =
            span [ style "background" (colour metric), height (toFloat (amount metric g)) (if share then toFloat (stackSize g) else scale) ] []

        missing =
            span [ class "usage-gap" ] [ text "—" ]

        tick =
            count <= 12 || modBy (if count >= 100 then 10 else 5) position == 0
    in
    button
        [ class "usage-column", classList [ ( "compaction", point.compaction ) ], Html.Attributes.id (columnId index), attribute "aria-label" tip
        , attribute "aria-pressed" (if pinned == index then "true" else "false")
        , tabindex (if index == (if pinned < 0 then count - 1 else pinned) then 0 else -1)
        , on "mousemove" (D.map2 (Hover index) (D.field "clientX" D.float) (D.field "clientY" D.float))
        , onMouseEnter (Enter index), on "wheel" (D.succeed (Wheel index))
        , onFocus (Pin index)
        , on "pointerdown" (D.map Press (D.field "pointerType" D.string))
        , preventDefaultOn "mousedown" (D.map press (D.field "button" D.int))
        , on "click" (D.map2 activate (D.oneOf [ D.field "pointerType" D.string, D.succeed "mouse" ]) (D.field "detail" D.int))
        , preventDefaultOn "keydown" (D.field "key" D.string |> D.andThen move)
        ]
        [ span [ class "usage-stack" ] (if g.calls == 0 then [ missing ] else List.map segment metrics)
        , span [ class "usage-stack usage-warm" ]
            [ if g.warm == 0 then missing else span [ height (warmMean g) warmScale ] [] ]
        , span [ class "usage-tick" ] [ text (if tick then String.fromInt position else "") ]
        , Ui.when (point.tick /= "") (span [ class "usage-name ellipsis" ] [ text point.tick ])
        ]


-- RANKINGS


rankings : Selection -> Metric -> List ( String, StreamUsage ) -> Html Msg
rankings s sort streams =
    let
        ranked =
            streams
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
                , span []
                    [ strong [ class "mono" ] [ text id ]
                    , span [ class "small" ] [ text ("Configured: " ++ routeLabel stream) ]
                    , span [ class "small muted" ] [ text (coverage stream.total) ]
                    ]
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
