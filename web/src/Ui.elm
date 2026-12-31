module Ui exposing
    ( Tone(..)
    , agentLink
    , agentState
    , avatar
    , btn
    , card
    , cleanupOption
    , cloudIcon
    , cloudLink
    , countPanel
    , crumbs
    , empty
    , errorBanner
    , growingTextarea
    , icon
    , iconLabel
    , lines
    , liveDot
    , loading
    , localTime
    , mainPhases
    , mono
    , moveHint
    , navigate
    , none
    , notReviewed
    , onEnter
    , phaseIcon
    , phaseLabel
    , phasePill
    , pill
    , plural
    , prChip
    , pullBadge
    , verdict
    , replace
    , section
    , slug
    , spinner
    , textLines
    , timeAgo
    , tokenSize
    , toneClass
    , toneOfPhase
    , tooltip
    , when
    )

{-| The UI's building blocks: icons, pills, buttons, cards, sections. Every
colour is a base16 slot (see style.css), so every scheme themes them.
-}

import Api
import Browser.Navigation as Nav
import Html exposing (Attribute, Html, a, button, div, span, text)
import Html.Attributes exposing (attribute, class, classList, href, rel, target, title, type_)
import Html.Events exposing (keyCode, on)
import Icon exposing (Icon)
import Json.Decode as D
import Svg.Attributes as SA
import When exposing (Clock)


-- Capture the choice before a parent click handler can synchronously
-- redraw the old checked value (the browser's change event comes later).
cleanupOption : String -> Bool -> Bool -> (Bool -> msg) -> String -> Html msg
cleanupOption name selected unavailable change caption =
    Html.label [ class "check" ]
        [ Html.input
            [ type_ "checkbox"
            , attribute "data-opt" name
            , Html.Attributes.checked selected
            , Html.Attributes.disabled unavailable
            , Html.Events.stopPropagationOn "click" (D.map (\v -> ( change v, True )) Html.Events.targetChecked)
            ]
            []
        , text caption
        ]


moveHint : Html msg
moveHint =
    div [ class "hint" ] [ text "Moves everything below this path too. Revisions and references follow. Git branches stay as written." ]


growingTextarea : String -> List (Attribute msg) -> List (Html msg) -> Html msg
growingTextarea body attrs decorations =
    span [ class "growing", attribute "data-value" body ]
        (Html.textarea (Html.Attributes.value body :: attrs) [] :: decorations)


icon : Icon -> Html msg
icon i =
    Html.map never (i [ SA.class "icon", attribute "aria-hidden" "true" ])


iconLabel : Icon -> String -> Html msg
iconLabel i label =
    span [ class "icon-label" ] [ icon i, span [] [ text label ] ]


{-| A count in a conversation's header, which opens what it counts over the
thread. boot.js closes it on Escape or on using something else.
-}
countPanel : Icon -> String -> String -> List (Attribute msg) -> List (Html msg) -> Html msg
countPanel i name label attrs content =
    Html.details (class ("chat-count " ++ name) :: attribute "name" "chat-count" :: attrs)
        [ Html.summary [] [ icon i, text label ], div [] content ]


none : Html msg
none =
    text ""


navigate : Nav.Key -> String -> Cmd msg
navigate =
    Nav.pushUrl


{-| replace changes the URL without a new history entry (a selection).
-}
replace : Nav.Key -> String -> Cmd msg
replace =
    Nav.replaceUrl


when : Bool -> Html msg -> Html msg
when cond html =
    if cond then
        html

    else
        none


mono : String -> Html msg
mono s =
    span [ class "mono" ] [ text s ]


tooltip : String -> Attribute msg
tooltip =
    title


textLines : String -> Html msg
textLines s =
    div [ class "prose" ] [ text s ]


type Tone
    = Red
    | Orange
    | Yellow
    | Green
    | Cyan
    | Blue
    | Purple
    | Muted


toneClass : Tone -> String
toneClass t =
    case t of
        Red ->
            "tone-red"

        Orange ->
            "tone-orange"

        Yellow ->
            "tone-yellow"

        Green ->
            "tone-green"

        Cyan ->
            "tone-cyan"

        Blue ->
            "tone-blue"

        Purple ->
            "tone-purple"

        Muted ->
            "tone-muted"


pill : Tone -> List (Attribute msg) -> List (Html msg) -> Html msg
pill tone attrs children =
    span (class "pill" :: class (toneClass tone) :: attrs) children


{-| btn is a button: "primary", "ghost", "danger", "subtle" or "" kinds.
-}
btn : String -> List (Attribute msg) -> List (Html msg) -> Html msg
btn kind attrs children =
    button (type_ "button" :: class "btn" :: classList [ ( "btn-" ++ kind, kind /= "" ) ] :: attrs) children


card : List (Attribute msg) -> List (Html msg) -> Html msg
card attrs =
    div (class "card" :: attrs)


{-| section is a titled block: an icon, a title, an optional count, and
something on the right.
-}
section : { icon : Icon, title : String, count : Maybe Int, aside : List (Html msg) } -> List (Html msg) -> Html msg
section s children =
    Html.section [ class "section" ]
        (div [ class "section-head" ]
            [ span [ class "section-title" ]
                [ icon s.icon
                , text s.title
                , case s.count of
                    Just n ->
                        span [ class "count" ] [ text (String.fromInt n) ]

                    Nothing ->
                        none
                ]
            , span [ class "section-aside" ] s.aside
            ]
            :: children
        )


empty : Icon -> String -> Html msg
empty i s =
    div [ class "empty" ] [ icon i, span [] [ text s ] ]


loading : Html msg
loading =
    div [ class "empty" ] [ spinner, span [] [ text "Loading…" ] ]


spinner : Html msg
spinner =
    span [ class "spin" ] [ icon Icon.loaderCircle ]


errorBanner : String -> Html msg
errorBanner s =
    div [ class "banner banner-error" ] [ icon Icon.circleAlert, div [ class "prose" ] [ text s ] ]


liveDot : Tone -> Bool -> Html msg
liveDot tone pulse =
    span [ class "dot", class (toneClass tone), classList [ ( "pulse", pulse ) ] ] []


timeAgo : Clock -> Int -> Html msg
timeAgo clock t =
    span [ class "time", title (When.local clock.zone t) ] [ text (When.ago clock.now t) ]


-- Said by the browser, for what is drawn without a Clock.
localTime : Int -> Html msg
localTime t =
    Html.node "local-time" [ class "time", attribute "at" (String.fromInt t) ] []


-- To read at a glance: 640, 2.8k, 402k, 1.2M.
tokenSize : Int -> String
tokenSize n =
    let
        tenths x =
            String.fromFloat (toFloat (round (x * 10)) / 10)

        k =
            toFloat n / 1000
    in
    if n >= 999500 then tenths (k / 1000) ++ "M"
    else if n >= 10000 then String.fromInt (round k) ++ "k"
    else if n >= 1000 then tenths k ++ "k"
    else String.fromInt n


onEnter : msg -> Attribute msg
onEnter msg =
    on "keydown"
        (D.map2 Tuple.pair keyCode (D.field "shiftKey" D.bool)
            |> D.andThen
                (\( k, shift ) ->
                    if k == 13 && not shift then
                        D.succeed msg

                    else
                        D.fail "not enter"
                )
        )


plural : Int -> String -> String
plural n one =
    String.fromInt n
        ++ " "
        ++ (if n == 1 then
                one

            else if String.endsWith "y" one then
                String.dropRight 1 one ++ "ies"

            else
                one ++ "s"
           )


{-| lines is how many a diff adds and removes.
-}
lines : Int -> Int -> Html msg
lines added removed =
    span [ class "mono diff-lines" ]
        [ span [ class "added" ] [ text ("+" ++ String.fromInt added) ]
        , text " "
        , span [ class "removed" ] [ text ("−" ++ String.fromInt removed) ]
        ]


{-| avatar is an agent's role as a round badge.
-}
avatar : String -> Html msg
avatar r =
    span [ class "avatar", class ("role-" ++ r) ]
        [ icon
            (case r of
                "builder" ->
                    Icon.hammer

                "gate" ->
                    Icon.shieldCheck

                "reporter" ->
                    Icon.fileText

                _ ->
                    Icon.bot
            )
        ]


{-| agentState is an agent's recorded state; "" is one the runner hasn't
observed yet.
-}
agentState : String -> Html msg
agentState s =
    let
        ( tone, pulse, label ) =
            case s of
                "RUNNING" ->
                    ( Blue, True, "running" )

                "WAITING_INPUT" ->
                    ( Orange, True, "waiting on you" )

                "PAUSED" ->
                    ( Yellow, False, "paused" )

                "IDLE" ->
                    ( Muted, False, "idle" )

                "FAILED" ->
                    ( Red, False, "failed" )

                "LOST" ->
                    ( Red, False, "lost" )

                "STOPPED" ->
                    ( Muted, False, "stopped" )

                "RELEASED" ->
                    ( Muted, False, "released" )

                "" ->
                    ( Muted, False, "starting" )

                other ->
                    ( Muted, False, String.toLower other )
    in
    pill tone [ class "pill-state" ] [ liveDot tone pulse, text label ]


mainPhases : List String
mainPhases =
    [ "intake", "build", "gate", "deliver", "done" ]


phaseIcon : String -> Icon
phaseIcon p =
    case p of
        "intake" ->
            Icon.inbox

        "build" ->
            Icon.hammer

        "gate" ->
            Icon.shieldCheck

        "deliver" ->
            Icon.gitPullRequest

        "done" ->
            Icon.circleCheck

        "abandoned" ->
            Icon.circleStop

        "failed" ->
            Icon.circleX

        _ ->
            Icon.circleDashed


phaseLabel : String -> String
phaseLabel p =
    case p of
        "intake" ->
            "Intake"

        "build" ->
            "Build"

        "gate" ->
            "Gate"

        "deliver" ->
            "Deliver"

        "done" ->
            "Done"

        "abandoned" ->
            "Abandoned"

        "failed" ->
            "Failed"

        _ ->
            p


toneOfPhase : String -> Tone
toneOfPhase p =
    case p of
        "intake" ->
            Muted

        "build" ->
            Blue

        "gate" ->
            Purple

        "deliver" ->
            Cyan

        "done" ->
            Green

        "failed" ->
            Red

        _ ->
            Muted


phasePill : String -> Html msg
phasePill p =
    pill (toneOfPhase p) [] [ icon (phaseIcon p), text (phaseLabel p) ]


{-| notReviewed marks work that finished without a review: never a PASS.
-}
notReviewed : Html msg
notReviewed =
    pill Orange [ title "Gate was off for this build, so nothing reviewed it." ] [ icon Icon.circleDashed, text "Not reviewed" ]


{-| prChip is a pull request from the factory's state: a link once it has
a number. A draft fab holds has neither.
-}
prChip : Pull -> Html msg
prChip pr =
    if pr.number > 0 && pr.url /= "" then
        pullBadge (\attrs -> a (href pr.url :: target "_blank" :: rel "noopener" :: attrs)) pr

    else if Api.held pr then
        span
            [ class ("chip chip-" ++ (if String.toUpper pr.state == "CLOSED" then "closed" else "draft"))
            , title (String.join " · " (List.filter ((/=) "") [ pr.branch, "no pull request", pr.title ]))
            ]
            [ icon Icon.gitPullRequestDraft, text "Draft in fab" ]

    else
        none


verdict : String -> Html msg
verdict result =
    pill (if result == "PASS" then Green else Red) [] [ text result ]


pullBadge : (List (Html.Attribute msg) -> List (Html msg) -> Html msg) -> Pull -> Html msg
pullBadge tag pr =
    let
        name =
            String.split "/" pr.repo |> List.reverse |> List.head |> Maybe.withDefault pr.repo

        state =
            String.toUpper pr.state

        ( i, tone, what ) =
            if state == "MERGED" then
                ( Icon.gitMerge, "merged", "merged" )

            else if state == "CLOSED" then
                ( Icon.gitPullRequestClosed, "closed", "closed" )

            else if pr.draft then
                ( Icon.gitPullRequestDraft, "draft", "draft" )

            else
                ( Icon.gitPullRequest, "open", "open" )

        tip =
            String.join " · " (List.filter ((/=) "") [ pr.branch, what, pr.title ])
    in
    tag [ class "chip", class ("chip-" ++ tone), title tip ]
        [ icon i, text (name ++ " #" ++ String.fromInt pr.number) ]


type alias Pull =
    Api.Pull


cloudLink : Maybe Api.Cloud -> String -> String -> String -> Maybe (Html msg)
cloudLink cloud traceId spanId what =
    Api.cloudUrl cloud traceId spanId
        |> Maybe.map (cloudIcon what)


{-| agentLink opens an agent's transcript, or its trace if its handle is
missing.
-}
agentLink : Maybe Api.Cloud -> Api.Agent -> Html msg
agentLink cloud ag =
    let
        name =
            if ag.name == "" then
                Api.role ag

            else
                ag.name

        what =
            if ag.handle == "" then
                "the trace " ++ name ++ " ran in"

            else
                name ++ "’s transcript"
    in
    Api.agentUrl cloud ag |> Maybe.map (cloudIcon what) |> Maybe.withDefault none


cloudIcon : String -> String -> Html msg
cloudIcon what url =
    a [ class "cloud-link", href url, target "_blank", rel "noopener noreferrer", title ("Dagger Cloud: " ++ what) ]
        [ icon Icon.cloud ]


{-| crumbs is a path, each scope above the last a link into the scopes
view.
-}
crumbs : String -> Html msg
crumbs path =
    let
        segs =
            String.split "/" path

        n =
            List.length segs
    in
    span [ class "crumbs" ]
        (List.indexedMap
            (\i s ->
                let
                    p =
                        String.join "/" (List.take (i + 1) segs)
                in
                if i == n - 1 then
                    span [ class "crumb crumb-last" ] [ text s ]

                else
                    span [ class "crumb" ] [ a [ href (Api.scopeHref p) ] [ text s ], span [ class "sep" ] [ text "/" ] ]
            )
            segs
        )


{-| slug is a slug of a title, as fab makes ids (Slug in ledger.go).
-}
slug : String -> String
slug title =
    let
        dashed =
            String.toLower title
                |> String.toList
                |> List.map
                    (\c ->
                        if Char.isLower c || Char.isDigit c then
                            c

                        else
                            '-'
                    )
                |> String.fromList
                |> String.split "-"
                |> List.filter ((/=) "")
                |> String.join "-"

        clipped =
            if String.length dashed > 40 then
                trimDashes (String.left 40 dashed)

            else
                dashed

        digitsThenDash =
            case String.indexes "-" clipped of
                i :: _ ->
                    i > 0 && String.all Char.isDigit (String.left i clipped)

                [] ->
                    False
    in
    if clipped == "" then
        "ws"

    else if digitsThenDash then
        "ws-" ++ clipped

    else
        clipped


trimDashes : String -> String
trimDashes s =
    if String.endsWith "-" s then
        trimDashes (String.dropRight 1 s)

    else
        s
