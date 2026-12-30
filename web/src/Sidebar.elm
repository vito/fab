module Sidebar exposing (Config, Filter(..), Model, Msg(..), archive, filters, hit, init, matches, now, receive, row, settle, since, trim, update)

{-| A conversation in the list, and what happened in it while the owner was
away. It grows where it stands, until he writes in it or dismisses it.

Nothing moves under the pointer: what he dismisses dims in its place, with
Undo where Dismiss was, and shrinks when he goes to another conversation.
What still waits on him stays bright: his proposals, and what it needs.
-}

import Api exposing (Conversation, Entry, ProposalLine, Updates, WorkLine)
import Dict exposing (Dict)
import Html exposing (Html, a, button, div, li, span, strong, text)
import Html.Attributes exposing (attribute, class, classList, href, id, title, type_)
import Html.Events exposing (onClick)
import Icon exposing (Icon)
import Json.Decode as D
import Set exposing (Set)
import Ui
import Watching
import When exposing (Clock)


type alias Model =
    { entries : Dict String Entry
    , only : Maybe Filter
    , menu : String -- the row whose menu is open
    , expanded : Set String
    , cleared : Dict String Cleared
    , failed : Dict String Failure
    , serial : Int
    }


type Filter
    = NeedYou
    | Updated


{-| What he dismissed. dim: still on screen as it was.
-}
type alias Cleared =
    { entry : Entry, key : String, state : Clearing, dim : Bool }


type Clearing
    = Saving
    | Saved
    | Undoing
    | Elsewhere -- in another tab, which can undo it


{-| The same dismissal is sent again under the same key.
-}
type alias Failure =
    { message : String, key : String, through : Maybe Api.Through }


type Msg
    = Only Filter
    | Menu String
    | Shut String
    | Expand String
    | Dismiss String
    | Dismissed String String (Result Api.Error ())
    | Undo String
    | Undone String String (Result Api.Error ())


init : Model
init =
    Model Dict.empty Nothing "" Set.empty Dict.empty Dict.empty 0


blank : Entry
blank =
    Entry Nothing Nothing [] [] Nothing



-- WHAT IS THERE


{-| The entry as he sees it, and whether it is dimmed.
-}
now : Model -> String -> ( Entry, Bool )
now m name =
    let
        live =
            Dict.get name m.entries |> Maybe.withDefault blank
    in
    case Dict.get name m.cleared of
        Just x ->
            if x.state == Undoing || x.dim then
                ( over live x.entry, x.state /= Undoing )

            else
                ( without live, False )

        Nothing ->
            ( live, False )


{-| What he dismissed, with what waits on him as it is now.
-}
over : Entry -> Entry -> Entry
over live was =
    { was | need = live.need, proposals = live.proposals }


without : Entry -> Entry
without e =
    { e | updates = Nothing, work = [], through = Nothing }


later : Entry -> Entry -> Bool
later was live =
    case ( was.through, live.through ) of
        ( Just a, Just b ) ->
            b.turn > a.turn || (b.turn == a.turn && b.ended > a.ended) || b.started > a.started

        ( Nothing, Just _ ) ->
            True

        _ ->
            False


{-| A fresh list. It can have been read before a dismissal was saved.
-}
receive : List ( Conversation, Entry ) -> Model -> Model
receive list m =
    let
        fold ( c, live ) acc =
            case ( Dict.get c.id m.cleared, Dict.get c.id m.entries ) of
                ( Just x, _ ) ->
                    if later x.entry live || (live.through /= Nothing && (x.state == Saved || x.state == Elsewhere)) || (not c.automatic && live.updates == Nothing && x.entry.updates /= Nothing) then
                        { acc | cleared = Dict.remove c.id acc.cleared }

                    else
                        acc

                ( Nothing, Just was ) ->
                    -- Not because he wrote, or resumed the last turn.
                    if was.updates /= Nothing && live.updates == Nothing && c.automatic && c.state /= "running" then
                        { acc | cleared = Dict.insert c.id (Cleared was "" Elsewhere True) acc.cleared }

                    else
                        acc

                _ ->
                    acc
    in
    List.foldl fold { m | entries = Dict.fromList (List.map (Tuple.mapFirst .id) list) } list


{-| He goes to another conversation: what he dismissed shrinks.
-}
settle : Model -> Model
settle m =
    let
        fold name x acc =
            case x.state of
                Saving ->
                    { acc | cleared = Dict.insert name { x | dim = False } acc.cleared }

                Undoing ->
                    { acc | cleared = Dict.insert name x acc.cleared }

                _ ->
                    { acc | entries = Dict.update name (Maybe.map without) acc.entries }
    in
    Dict.foldl fold { m | menu = "", cleared = Dict.empty, failed = Dict.empty } m.cleared


matches : Model -> Filter -> Conversation -> Bool
matches m filter c =
    let
        ( e, _ ) =
            now m c.id
    in
    not c.settings.archived && (if filter == NeedYou then e.need /= Nothing else e.updates /= Nothing)


{-| A filter that matches nothing any more clears itself.
-}
trim : List Conversation -> Model -> Model
trim threads m =
    case m.only of
        Just filter ->
            if List.any (matches m filter) threads then m else { m | only = Nothing }

        Nothing ->
            m



-- UPDATE


{-| The last is whether to read the list again.
-}
update : String -> Msg -> Model -> ( Model, Cmd Msg, Bool )
update document msg m =
    let
        stay =
            ( m, Cmd.none, False )

        fail name message key through next =
            { next | failed = Dict.insert name (Failure message key through) next.failed }
    in
    case msg of
        Only filter ->
            ( { m | only = if m.only == Just filter then Nothing else Just filter }, Cmd.none, False )

        Menu name ->
            ( { m | menu = if m.menu == name then "" else name }, Cmd.none, False )

        -- Not Menu: leaving it can say so twice.
        Shut name ->
            ( if m.menu == name then { m | menu = "" } else m, Cmd.none, False )

        Expand name ->
            ( { m | expanded = (if Set.member name m.expanded then Set.remove else Set.insert) name m.expanded }, Cmd.none, False )

        Dismiss name ->
            case ( Dict.get name m.cleared, Dict.get name m.entries |> Maybe.andThen (\e -> Maybe.map (Tuple.pair e) e.through) ) of
                ( Nothing, Just ( e, through ) ) ->
                    let
                        key =
                            case Dict.get name m.failed of
                                Just last ->
                                    if last.through == Just through then last.key else fresh

                                Nothing ->
                                    fresh

                        fresh =
                            document ++ "-" ++ String.fromInt (m.serial + 1)
                    in
                    ( { m
                        | menu = "", serial = m.serial + 1, failed = Dict.remove name m.failed
                        , cleared = Dict.insert name (Cleared e key Saving True) m.cleared
                      }
                    , Api.dismissUpdates name key through (Dismissed name key)
                    , False
                    )

                _ ->
                    ( { m | menu = "" }, Cmd.none, False )

        Dismissed name key result ->
            case Dict.get name m.cleared of
                Just x ->
                    if x.key /= key || x.state /= Saving then
                        stay

                    else
                        case result of
                            Ok _ ->
                                if x.dim then
                                    ( { m | cleared = Dict.insert name { x | state = Saved } m.cleared }, Cmd.none, True )

                                else
                                    ( { m | cleared = Dict.remove name m.cleared, entries = Dict.update name (Maybe.map without) m.entries }, Cmd.none, True )

                            Err e ->
                                ( fail name ("Not dismissed: " ++ e.message) key x.entry.through { m | cleared = Dict.remove name m.cleared }, Cmd.none, True )

                Nothing ->
                    -- Something newer took its place in the list meanwhile.
                    ( m, Cmd.none, True )

        Undo name ->
            case Dict.get name m.cleared of
                Just x ->
                    if x.state == Saving || x.state == Saved then
                        ( { m | menu = "", failed = Dict.remove name m.failed, cleared = Dict.insert name { x | state = Undoing } m.cleared }
                        , Api.undoDismissal name x.key (Undone name x.key)
                        , False
                        )

                    else
                        stay

                Nothing ->
                    stay

        Undone name key result ->
            case Dict.get name m.cleared of
                Just x ->
                    if x.key /= key || x.state /= Undoing then
                        stay

                    else
                        case result of
                            Ok _ ->
                                ( { m
                                    | cleared = Dict.remove name m.cleared
                                    , entries = Dict.update name (Maybe.map (\live -> if live.through == Nothing then over live x.entry else live)) m.entries
                                  }
                                , Cmd.none
                                , True
                                )

                            Err e ->
                                ( fail name ("Not undone: " ++ e.message) key Nothing { m | cleared = Dict.insert name { x | state = Saved } m.cleared }, Cmd.none, True )

                Nothing ->
                    ( m, Cmd.none, True )



-- VIEW


type alias Config msg =
    { send : Msg -> msg
    , organize : String -> Api.Organization -> msg
    , review : String -> Int -> msg -- a proposal by its slot, or -1 for all of them
    , clock : Clock
    , current : String
    , draft : String -> Bool
    , problem : String -> String
    , saving : String -> Bool
    }


link : String -> String
link name =
    "/conversations/" ++ Api.escape name


turn : String -> Int -> String
turn name n =
    link name ++ "?turn=" ++ String.fromInt n


{-| How many conversations want what, each a switch for showing only those.
-}
filters : Config msg -> Model -> List Conversation -> Html msg
filters config m threads =
    let
        count test =
            List.length (List.filter test threads)

        pill filter n name label =
            let
                on =
                    m.only == Just filter
            in
            Ui.when (n > 0 || on)
                (button
                    [ type_ "button", class name, onClick (config.send (Only filter)), attribute "aria-pressed" (flag on)
                    , title (if on then "Show all conversations" else "Show only these")
                    ]
                    (label ++ [ Ui.when on (Ui.icon Icon.x) ])
                )

        need =
            count (matches m NeedYou)

        updated =
            count (\c -> matches m Updated c && not (Tuple.second (now m c.id)))
    in
    Ui.when (need > 0 || updated > 0 || m.only /= Nothing)
        (div [ class "chat-filters", attribute "role" "group", attribute "aria-label" "Filter conversations" ]
            [ pill NeedYou need "for-answer" [ Ui.icon Icon.circleQuestionMark, text (String.fromInt need ++ (if need == 1 then " needs you" else " need you")) ]
            , pill Updated updated "" [ text (String.fromInt updated ++ " updated") ]
            ]
        )


{-| The way to the archived ones, and back.
-}
archive : Model -> Bool -> msg -> List Conversation -> Html msg
archive m open toggle threads =
    let
        filed =
            List.filter (.settings >> .archived) threads

        new =
            List.length (List.filter (\c -> (Tuple.first (now m c.id)).updates /= Nothing) filed)
    in
    button [ type_ "button", class "chat-archive", onClick toggle, attribute "aria-pressed" (flag open) ] <|
        if open then
            [ Ui.icon Icon.arrowLeft, text "Back to conversations" ]

        else
            [ Ui.icon Icon.archive, span [ class "grow" ] [ text "Archived" ]
            , span [] [ text ((if new > 0 then String.fromInt new ++ " new · " else "") ++ String.fromInt (List.length filed)) ]
            ]


row : Config msg -> Model -> Conversation -> Html msg
row config m c =
    let
        ( e, dim ) =
            now m c.id

        icons =
            states config c e.need

        many =
            List.length e.work >= 3

        lines =
            if e.updates == Nothing || many || not (List.isEmpty e.proposals) then
                timeline config c e

            else
                []

        current =
            config.current == c.id
    in
    div
        [ class "r", attribute "data-thread" c.id
        , classList
            [ ( "new", e.updates /= Nothing ), ( "current", current ), ( "cleared", dim ), ( "many", many )
            , ( "menu-open", m.menu == c.id ), ( "stated", not (List.isEmpty icons) ), ( "railed", not (List.isEmpty lines) )
            ]
        ]
        [ div [ class "r-upper" ]
            [ span [ class "lane", id ("state-" ++ c.id) ] (List.map Tuple.second icons)
            , div [ class "r-body" ]
                [ div [ class "r-top" ]
                    [ a
                        [ class "r-title", href (link c.id), title (String.join " · " (c.title :: List.map Tuple.first icons)), attribute "aria-describedby" ("state-" ++ c.id ++ " when-" ++ c.id)
                        , attribute "aria-current" (if current then "page" else "false")
                        ]
                        [ text c.title ]
                    , end config m c.id c
                    ]
                , Maybe.map (needs (e.updates /= Nothing)) e.need |> Maybe.withDefault Ui.none
                , case e.updates of
                    Just u ->
                        Ui.when (e.need == Nothing || not u.told) (said u)

                    Nothing ->
                        Ui.none
                , Ui.when (config.problem c.id /= "") (div [ class "r-problem" ] [ text (config.problem c.id) ])
                ]
            ]
        , Ui.when (not (List.isEmpty lines)) (Html.ol [ class "wlog" ] lines)
        , Ui.when (e.updates /= Nothing || dim) (foot config m c e dim)
        , case ( e.updates, Set.member c.id m.expanded ) of
            ( Just u, True ) ->
                inside config.clock c.id u

            _ ->
                Ui.none
        , case Dict.get c.id m.failed of
            Just failure ->
                div [ class "chat-warning", attribute "role" "alert" ] [ text failure.message ]

            Nothing ->
                Ui.none
        ]


{-| A search result, with the menu of the conversation it is in. One can have
several, so a menu goes by its result.
-}
hit : Config msg -> Model -> String -> Conversation -> Html msg -> Html msg
hit config m key c result =
    div [ class "r-hit", classList [ ( "menu-open", m.menu == key ) ] ]
        [ result
        , end config m key c
        , Ui.when (config.problem c.id /= "") (div [ class "r-problem" ] [ text (config.problem c.id) ])
        ]


{-| Working now, or how long since it was. Never both. The menu's button
takes its place, so nothing else moves.
-}
end : Config msg -> Model -> String -> Conversation -> Html msg
end config m key c =
    let
        ( e, dim ) =
            now m c.id

        open =
            m.menu == key

        item icon label action =
            button [ type_ "button", class "menu-item", attribute "role" "menuitem", attribute "tabindex" "-1", onClick action ] [ Ui.icon icon, text label ]
    in
    span [ class "r-end" ]
        [ span [ class "r-when", id ("when-" ++ key) ]
            [ if c.state == "running" then
                span [ class "live-dot", attribute "role" "img", attribute "aria-label" "Working now", title "Working now" ] []

              else
                span [ title ("Last active " ++ When.local config.clock.zone c.updatedAt) ] [ text (When.agoShort config.clock.now c.updatedAt) ]
            ]
        , Ui.btn "ghost"
            [ class "btn-icon r-more", onClick (config.send (Menu key)), title "More", attribute "aria-label" ("More: " ++ c.title)
            , attribute "aria-haspopup" "menu", attribute "aria-expanded" (flag open), attribute "aria-disabled" (flag (config.saving c.id))
            ]
            [ Ui.icon Icon.ellipsis ]
        , Ui.when open
            (Html.node "row-menu"
                [ class "menu", attribute "role" "menu", attribute "aria-label" c.title, Html.Events.on "dismiss" (D.succeed (config.send (Shut key))) ]
                [ Ui.when (e.through /= Nothing && not dim) (item Icon.check "Dismiss updates" (config.send (Dismiss c.id)))
                , item Icon.pin (if c.settings.pinned then "Unpin" else "Pin") (config.organize c.id (Api.Pin (not c.settings.pinned)))
                , if c.settings.archived then
                    item Icon.archiveRestore "Restore" (config.organize c.id (Api.Archive False))

                  else
                    item Icon.archive "Archive" (config.organize c.id (Api.Archive True))
                ]
            )
        ]


{-| Down the left edge, the owner's first. Two fit beside two lines of title.
-}
states : Config msg -> Conversation -> Maybe Api.Stop -> List ( String, Html msg )
states config c need =
    let
        state name icon label =
            ( label, span [ class name, attribute "role" "img", attribute "aria-label" label ] [ Ui.icon icon ] )
    in
    List.take 2 <|
        List.filterMap identity
            [ Maybe.map (\n -> if stops n then state "for-help" Icon.circleAlert (needLabel n) else state "for-answer" Icon.circleQuestionMark (needLabel n)) need
            , if c.keepGoing then Just (state "keep-on" Icon.zap "Keep going is on") else Nothing
            , if c.state == "paused" then Just (state "" Icon.pause "Paused") else Nothing
            , if config.draft c.id then Just (state "" Icon.pencil "Unsent draft") else Nothing
            ]


stops : Api.Stop -> Bool
stops n =
    List.member n.kind [ "failed", "interrupted" ]


needLabel : Api.Stop -> String
needLabel n =
    if stops n then "Stopped" else if n.kind == "permission" then "Needs your permission" else "Needs your answer"


needs : Bool -> Api.Stop -> Html msg
needs full n =
    div [ class "r-need", classList [ ( "for-help", stops n ) ] ] <|
        if full then
            [ strong [] [ text (needLabel n ++ ".") ]
            , text (if n.text == "" then "" else " " ++ n.text)
            , Ui.when (n.more > 0) (span [ class "muted" ] [ text (" +" ++ String.fromInt n.more ++ " more") ])
            ]

        else
            [ text (needLabel n) ]


said : Updates -> Html msg
said u =
    div [ class "r-said" ]
        [ if u.text /= "" then
            Html.p [ class "r-lead" ] [ text u.text ]

          else if u.next == "" then
            Html.p [ class "r-lead" ]
                (Ui.when (u.latest.workstream /= "") (span [ class "mono", title ("/" ++ u.latest.workstream) ] [ text (tail u.latest.workstream) ])
                    :: [ text
                            (List.filter ((/=) "")
                                [ if u.latest.workstream == "" then "" else " "
                                , Watching.stopped u.latest.phase u.latest.label
                                , if u.latest.more > 0 then "+" ++ String.fromInt u.latest.more ++ " more" else ""
                                ]
                                |> String.join " · "
                            )
                       , text ". "
                       , span [ class "muted" ] [ text "No summary." ]
                       ]
                )

          else
            Ui.none
        , Ui.when (u.next /= "") (Html.p [] [ strong [] [ text "Next: " ], text u.next ])
        , Ui.when (u.again > 0) (Html.p [ class "muted" ] [ text "Then the same wait again." ])
        ]


foot : Config msg -> Model -> Conversation -> Entry -> Bool -> Html msg
foot config m c e dim =
    div [ class "r-foot" ]
        [ case e.updates of
            Just u ->
                button [ type_ "button", class "r-count", onClick (config.send (Expand c.id)), attribute "aria-expanded" (flag (Set.member c.id m.expanded)) ]
                    [ text (Ui.plural u.count "update"), Ui.icon Icon.chevronDown ]

            Nothing ->
                Ui.none
        , span [ class "grow" ] []
        , span [ class "r-gone", attribute "role" "status" ] [ text (if dim then "Dismissed" else "") ]
        , dismissal config m c [ Ui.icon Icon.check, text "Dismiss" ] "ghost"
        ]


{-| One button, so neither its place nor the focus changes.
-}
dismissal : Config msg -> Model -> Conversation -> List (Html msg) -> String -> Html msg
dismissal config m c label kind =
    let
        act name message busy =
            Ui.btn kind [ class "btn-sm act", onClick (config.send message), attribute "aria-label" (name ++ ": " ++ c.title), attribute "aria-disabled" (flag busy) ]
    in
    case Dict.get c.id m.cleared |> Maybe.map .state of
        Just Elsewhere ->
            Ui.none

        Just Undoing ->
            act "Dismiss updates" (Dismiss c.id) True label

        Just _ ->
            act "Undo dismissing" (Undo c.id) False [ text "Undo" ]

        Nothing ->
            act "Dismiss updates" (Dismiss c.id) False label


inside : Clock -> String -> Updates -> Html msg
inside clock name u =
    let
        verb key say =
            Dict.get key u.actions |> Maybe.map say

        known =
            [ verb "startWorkstream" (\n -> "started " ++ Ui.plural n "workstream")
            , verb "steer" (\n -> "steered " ++ String.fromInt n)
            , verb "notify" (\n -> "notified " ++ String.fromInt n)
            , verb "answerQuestion" (\n -> "answered " ++ Ui.plural n "question")
            , verb "answerNote" (\n -> "made " ++ Ui.plural n "decision")
            , verb "writeNote" (\n -> "wrote " ++ Ui.plural n "note")
            ]
                |> List.filterMap identity

        unnamed =
            Dict.foldl (\key n sum -> if List.member key [ "startWorkstream", "steer", "notify", "answerQuestion", "answerNote", "writeNote" ] then sum else sum + n) 0 u.actions

        did =
            known ++ (if unnamed > 0 then [ "did " ++ Ui.plural unnamed "other thing" ] else []) |> String.join ", "
    in
    div [ class "r-inside" ]
        [ Ui.when (did /= "") (div [] [ strong [] [ text "What the chief did. " ], text (String.toUpper (String.left 1 did) ++ String.dropLeft 1 did ++ ".") ])
        , Html.ol []
            (List.map
                (\t ->
                    li []
                        [ a [ href (turn name t.turn), title ("Turn " ++ String.fromInt t.turn) ] [ text (stamp clock t.at) ]
                        , if t.text /= "" then
                            span [] [ text t.text ]

                          else
                            span [ class "muted" ] [ text (if t.state == "idle" then "No summary." else "The chief’s turn " ++ (if t.state == "failed" then "failed." else "was interrupted.")) ]
                        ]
                )
                u.recent
            )
        , Ui.when (u.count > List.length u.recent) (a [ href (turn name u.first) ] [ text ("All " ++ String.fromInt u.count ++ " in the conversation") ])
        ]



-- THE TIMELINE


type alias Line msg =
    { at : Int, view : Html msg }


{-| Newest first, what still runs before that. One from before its time was
kept comes last.
-}
timeline : Config msg -> Conversation -> Entry -> List (Html msg)
timeline config c e =
    let
        name =
            shorten (List.map .workstream e.work ++ List.map .path e.proposals)

        proposals =
            List.map (proposal config c.id name) e.proposals

        more =
            c.pending - List.length e.proposals

        rest =
            if more > 0 && not (List.isEmpty e.proposals) then
                [ Line (List.map .at e.proposals |> List.minimum |> Maybe.withDefault 0) (others config c more) ]

            else
                []

        wrote =
            case e.updates of
                Just u ->
                    [ li [ class "wrote" ]
                        [ time config.clock u.since, span [] [ text (if u.dismissed then "You dismissed" else "You wrote") ] ]
                    ]

                Nothing ->
                    []
    in
    (List.sortBy (.at >> negate) (proposals ++ rest ++ List.map (work config.clock name) e.work) |> List.map .view) ++ wrote


work : Clock -> (String -> String) -> WorkLine -> Line msg
work clock name w =
    let
        running =
            List.member w.state [ "running", "review" ]

        ends =
            case w.state of
                "review" ->
                    "in review"

                "merge" ->
                    "to merge"

                "question" ->
                    "has a question"

                other ->
                    other

        label =
            if w.state == "deleted" then
                span [ class "w", title ("/" ++ w.workstream) ] [ text (name w.workstream) ]

            else
                a [ class "w", href (Api.wsHref w.workstream), title ("Workstream /" ++ w.workstream) ] [ text (name w.workstream) ]
    in
    { at = if running then clock.now + 1 else w.at
    , view =
        li [ class ("work is-" ++ w.state), classList [ ( "is-running", running ) ] ]
            [ if running then Html.time [] [ text "now" ] else time clock w.at, label, span [ class "end" ] [ text ends ] ]
    }


proposal : Config msg -> String -> (String -> String) -> ProposalLine -> Line msg
proposal config thread name p =
    { at = p.at
    , view =
        li [ class "prop" ]
            [ span [ class "node" ] [ Ui.icon Icon.listChecks ]
            , time config.clock p.at
            , button [ type_ "button", class "prop-open w", onClick (config.review thread p.slot), title ("Review the proposal /" ++ p.path), attribute "aria-label" ("Review the proposal /" ++ p.path) ] [ text (name p.path) ]
            , span [ class "end", attribute "aria-hidden" "true" ] [ text "to review" ]
            ]
    }


others : Config msg -> Conversation -> Int -> Html msg
others config c more =
    li [ class "prop rest" ]
        [ span [ class "node" ] [ Ui.icon Icon.listChecks ]
        , button [ type_ "button", class "prop-open", onClick (config.review c.id -1), title ("Review all " ++ String.fromInt c.pending ++ " proposals") ]
            [ text (String.fromInt more ++ " more to review") ]
        ]


time : Clock -> Int -> Html msg
time clock at =
    Html.time (if at == 0 then [] else [ title (When.local clock.zone at) ])
        [ text (if at > 0 && clock.now - at >= 86400000 then When.agoShort clock.now at else if at == 0 then "" else When.hour clock.zone at) ]


stamp : Clock -> Int -> String
stamp clock at =
    if clock.now - at < 86400000 then When.hour clock.zone at else When.local clock.zone at


tail : String -> String
tail path =
    let
        parts =
            String.split "/" path
    in
    List.drop (List.length parts - 2) parts |> String.join "/"


{-| Paths as short as they can be and still tell these ones apart.
-}
shorten : List String -> String -> String
shorten paths =
    let
        distinct =
            Set.toList (Set.fromList paths)

        common lists =
            case List.map List.head lists |> List.foldl (\x seen -> if List.member x seen then seen else x :: seen) [] of
                [ Just _ ] ->
                    if List.any (\l -> List.length l < 2) lists then 0 else 1 + common (List.map (List.drop 1) lists)

                _ ->
                    0

        shared =
            if List.length distinct < 2 then 0 else common (List.map (String.split "/") distinct)

        short path =
            String.split "/" path |> List.drop shared |> String.join "/" |> tail

        taken =
            List.foldl (\p -> Dict.update (short p) (Maybe.withDefault 0 >> (+) 1 >> Just)) Dict.empty distinct
    in
    \path -> if Dict.get (short path) taken == Just 1 then short path else path



-- IN THE CONVERSATION


{-| Over the thread: how far back to go, and Dismiss for whoever read it there.
-}
since : Config msg -> Model -> Conversation -> Html msg
since config m c =
    let
        ( e, dim ) =
            now m c.id
    in
    case e.updates of
        Just u ->
            div [ class "since", classList [ ( "cleared", dim ) ] ]
                [ if dim then
                    span [ class "since-text" ] [ text "Caught up", Maybe.map (\last -> text (" through " ++ stamp config.clock last.at)) (List.head u.recent) |> Maybe.withDefault Ui.none ]

                  else
                    span [ class "since-text" ]
                        [ strong [] [ text (Ui.plural u.count "update") ]
                        , text (if u.dismissed then " since you dismissed" else " since you wrote")
                        , Ui.when (u.since > 0) (span [ class "when" ] [ text (", " ++ stamp config.clock u.since) ])
                        ]
                , Ui.when (not dim) (a [ href (turn c.id u.first) ] [ text "Go to first" ])
                , span [ class "grow" ] []
                , dismissal config m c [ text "Dismiss updates" ] (if dim then "ghost" else "")
                ]

        Nothing ->
            Ui.none


flag : Bool -> String
flag yes =
    if yes then "true" else "false"
