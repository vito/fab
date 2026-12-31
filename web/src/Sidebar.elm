module Sidebar exposing (Config, Filter(..), Model, Msg(..), archive, filters, hit, init, matches, now, receive, row, settle, since, trim, update)

{-| A conversation in the list, and what happened in it while the owner was
away. It grows where it stands, until he writes in it or dismisses it.

One dot on its line is one update, which Dismiss counts and clears. Nothing
moves under the pointer: what he dismisses dims in its place, with Undo where
Dismiss was, and shrinks when he goes to another conversation. What still
waits on him stays bright: his proposals, and what it needs.
-}

import Api exposing (Conversation, Entry, ProposalLine, Told, Update, WorkLine)
import Dict exposing (Dict)
import Html exposing (Html, a, button, div, li, span, strong, text)
import Html.Attributes exposing (attribute, class, classList, href, id, title, type_)
import Html.Events exposing (onClick)
import Icon exposing (Icon)
import Json.Decode as D
import Set exposing (Set)
import Ui
import When exposing (Clock)


type alias Model =
    { entries : Dict String Entry
    , only : Maybe Filter
    , menu : String -- the row whose menu is open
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
    | Dismiss String
    | Dismissed String String (Result Api.Error ())
    | Undo String
    | Undone String String (Result Api.Error ())


init : Model
init =
    Model Dict.empty Nothing "" Dict.empty Dict.empty 0


-- WHAT IS THERE


{-| The entry as he sees it, and whether it is dimmed.
-}
now : Model -> String -> ( Entry, Bool )
now m name =
    let
        live =
            Dict.get name m.entries |> Maybe.withDefault Api.noEntry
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
    { e | updates = [], work = [], through = Nothing }


fresh : Entry -> Bool
fresh e =
    not (List.isEmpty e.updates)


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
                    if later x.entry live || (live.through /= Nothing && (x.state == Saved || x.state == Elsewhere)) || (not c.automatic && not (fresh live) && fresh x.entry) then
                        { acc | cleared = Dict.remove c.id acc.cleared }

                    else
                        acc

                ( Nothing, Just was ) ->
                    -- Not because he wrote, or resumed the last turn.
                    if fresh was && not (fresh live) && c.automatic && c.state /= "running" then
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
    not c.settings.archived && (if filter == NeedYou then e.need /= Nothing else fresh e)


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

        Dismiss name ->
            case ( Dict.get name m.cleared, Dict.get name m.entries |> Maybe.andThen (\e -> Maybe.map (Tuple.pair e) e.through) ) of
                ( Nothing, Just ( e, through ) ) ->
                    let
                        key =
                            case Dict.get name m.failed of
                                Just last ->
                                    if last.through == Just through then last.key else new

                                Nothing ->
                                    new

                        new =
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
            List.length (List.filter (\c -> fresh (Tuple.first (now m c.id))) filed)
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

        lines =
            timeline config c e

        current =
            config.current == c.id
    in
    div
        [ class "r", attribute "data-thread" c.id
        , classList
            [ ( "new", fresh e ), ( "current", current ), ( "cleared", dim )
            , ( "menu-open", m.menu == c.id ), ( "railed", not (List.isEmpty lines) )
            ]
        ]
        [ div [ class "r-upper" ]
            [ span [ class "lane", id ("state-" ++ c.id) ]
                [ span [ class "stack" ]
                    (if List.isEmpty icons then
                        [ span [ class "plain" ] [ Ui.icon Icon.messageCircle ] ]

                     else
                        List.map Tuple.second icons
                    )
                ]
            , div [ class "r-body" ]
                [ div [ class "r-top" ]
                    [ a
                        [ class "r-title", href (link c.id), title (String.join " · " (c.title :: List.map Tuple.first icons)), attribute "aria-describedby" ("state-" ++ c.id ++ " when-" ++ c.id)
                        , attribute "aria-current" (if current then "page" else "false")
                        ]
                        [ text c.title ]
                    , end config m c.id c
                    ]
                , Maybe.map (needs (fresh e)) e.need |> Maybe.withDefault Ui.none
                , Ui.when (config.problem c.id /= "") (div [ class "r-problem" ] [ text (config.problem c.id) ])
                ]
            ]
        , Ui.when (not (List.isEmpty lines))
            (Html.ol [ class "wlog", classList [ ( "undated", not (dated e) ) ] ] lines)
        , Ui.when (fresh e || dim) (foot config m c e dim)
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
                [ Ui.when (e.through /= Nothing && not dim) (item Icon.check (dismissing e) (config.send (Dismiss c.id)))
                , item Icon.pin (if c.settings.pinned then "Unpin" else "Pin") (config.organize c.id (Api.Pin (not c.settings.pinned)))
                , if c.settings.archived then
                    item Icon.archiveRestore "Restore" (config.organize c.id (Api.Archive False))

                  else
                    item Icon.archive "Archive" (config.organize c.id (Api.Archive True))
                ]
            )
        ]


{-| Down the left edge, the owner's first. Two fit beside two lines of title.
With none it is only a conversation.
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


{-| One button, as wide as the longer of its two labels, so neither its place
nor the focus changes.
-}
foot : Config msg -> Model -> Conversation -> Entry -> Bool -> Html msg
foot config m c e dim =
    div [ class "r-foot" ]
        [ dismissal m c e <|
            \{ name, msg, busy } ->
                button [ type_ "button", class "act", onClick (config.send msg), attribute "aria-label" name, attribute "aria-disabled" (flag busy) ]
                    [ span [ class "do", attribute "aria-hidden" (flag dim) ] [ Ui.icon Icon.check, text (dismissing e) ]
                    , span [ class "undo", attribute "aria-hidden" (flag (not dim)) ] [ Ui.icon Icon.undo2, text "Undo" ]
                    ]
        , span [ class "r-gone", attribute "role" "status" ] [ text (if dim then "Dismissed" else "") ]
        ]


dismissing : Entry -> String
dismissing e =
    if fresh e then "Dismiss " ++ Ui.plural (List.length e.updates) "update" else "Dismiss started work"


{-| What there is to press, here as over the thread: nothing, if another tab
dismissed them.
-}
dismissal : Model -> Conversation -> Entry -> ({ name : String, msg : Msg, busy : Bool, undo : Bool } -> Html msg) -> Html msg
dismissal m c e view =
    let
        dismiss busy =
            view { name = dismissing e ++ ": " ++ c.title, msg = Dismiss c.id, busy = busy, undo = False }
    in
    case Dict.get c.id m.cleared |> Maybe.map .state of
        Just Elsewhere ->
            Ui.none

        Just Undoing ->
            dismiss True

        Just _ ->
            view { name = "Undo dismissing: " ++ c.title, msg = Undo c.id, busy = False, undo = True }

        Nothing ->
            dismiss False



-- THE TIMELINE


type alias Line msg =
    { at : Int, view : List (Html msg) }


{-| Oldest first, whatever it is: updates, proposals, and work that no update
tells of. One from before its time was kept comes before them, and what goes on
after them, even those the page's clock has yet to reach.
-}
timeline : Config msg -> Conversation -> Entry -> List (Html msg)
timeline config c e =
    let
        name =
            names config.clock e

        more =
            c.pending - List.length e.proposals

        ( going, past ) =
            List.partition goesOn e.work
    in
    ((List.map (proposal config c.id name) (List.sortBy .slot e.proposals)
        ++ List.map (told config.clock c.id name) e.updates
        ++ List.map (work config.clock name) past
        |> List.sortBy .at
     )
        ++ List.map (work config.clock name) going
        |> List.concatMap .view
    )
        ++ (if more > 0 && not (List.isEmpty e.proposals) then [ others config c more ] else [])


{-| Without a single time there is no column for them.
-}
dated : Entry -> Bool
dated e =
    fresh e || not (List.isEmpty e.work) || List.any (\p -> p.at > 0) e.proposals


{-| A turn and what it told the chief: one dot, however much that was.
-}
told : Clock -> String -> Name msg -> Update -> Line msg
told clock thread name u =
    let
        line i { kind, what, ends, says } =
            li [ class ("upd " ++ kind), classList [ ( "also", i > 0 ) ] ]
                [ Ui.when (i == 0) (span [ class "mark" ] [])
                , if i == 0 then time clock u.at else Html.time [] []
                , what
                , a
                    [ class "go end", href (turn thread u.turn), title ("Open this update, " ++ When.local clock.zone u.at)
                    , attribute "aria-label" (says ++ (if i == 0 then ": open this update" else ": open the same update"))
                    ]
                    [ text ends ]
                ]

        said about =
            span [ class "name said" ] [ text about ]

        cause item =
            let
                about =
                    if item.outcome == "switched on" then "Keep going" else "Fab"

                ends =
                    outcome clock u item
            in
            if item.workstream == "" then
                { kind = "", what = said about, ends = ends, says = about ++ ", " ++ ends }

            else
                { kind = tone item.outcome, what = name (not item.deleted) item.workstream, ends = ends, says = "/" ++ item.workstream ++ ", " ++ ends }

        theirs =
            List.map .workstream u.items |> List.filter ((/=) "") |> List.map ((++) "/") |> String.join ", "
    in
    { at = u.at
    , view =
        if u.state /= "idle" then
            [ line 0
                { kind = "is-stopped", what = said "The chief", ends = "stopped"
                , says =
                    ("The chief stopped: its turn " ++ (if u.state == "failed" then "failed" else "was interrupted"))
                        ++ (if theirs == "" then "" else ", on " ++ theirs)
                }
            ]

        else if List.isEmpty u.items then
            [ line 0 (cause (Told "" "update" 0 False)) ]

        else
            -- What there is a workstream to open for comes first.
            List.partition (\item -> item.workstream /= "") u.items |> (\( some, rest ) -> some ++ rest) |> List.map cause |> List.indexedMap line
    }


{-| What had happened, and when, if that was well before Fab told of it.
-}
outcome : Clock -> Update -> Told -> String
outcome clock u item =
    if item.at > 0 && u.at - item.at >= 600000 && item.outcome /= "no change" && short clock item.at /= short clock u.at then
        item.outcome ++ " " ++ short clock item.at

    else
        item.outcome


{-| How work ends, and what is up to the owner, stands out from steps on the
way.
-}
tone : String -> String
tone what =
    if what == "to merge" then
        "is-loud still"

    else if List.member what [ "merged", "done", "abandoned", "PR changed", "PR closed" ] then
        "is-loud"

    else
        ""


goesOn : WorkLine -> Bool
goesOn w =
    List.member w.state [ "running", "review" ]


work : Clock -> Name msg -> WorkLine -> Line msg
work clock name w =
    let
        ends =
            case w.state of
                "review" ->
                    "in review"

                "merge" ->
                    "to merge"

                "draft" ->
                    "draft in fab"

                "failed" ->
                    "step stuck"

                "stopped" ->
                    "abandoned"

                other ->
                    other
    in
    { at = w.at
    , view =
        [ li [ class ("work " ++ tone ends), classList [ ( "is-running", goesOn w ) ] ]
            [ span [ class "mark" ] []
            , if goesOn w then Html.time [] [ text "now" ] else time clock w.at
            , name False w.workstream
            , if w.state == "deleted" then
                span [ class "end" ] [ text ends ]

              else
                a [ class "go end", href (Api.wsHref w.workstream), title ("Workstream /" ++ w.workstream), attribute "aria-label" ("/" ++ w.workstream ++ ", " ++ ends ++ ": open the workstream") ] [ text ends ]
            ]
        ]
    }


proposal : Config msg -> String -> Name msg -> ProposalLine -> Line msg
proposal config thread name p =
    { at = p.at
    , view =
        [ li [ class "prop" ]
            [ span [ class "mark" ] [ Ui.icon Icon.listChecks ]
            , time config.clock p.at
            , name False p.path
            , button [ type_ "button", class "go end prop-open", onClick (config.review thread p.slot), title ("Review the proposal /" ++ p.path), attribute "aria-label" ("Review the proposal /" ++ p.path) ] [ text "to review" ]
            ]
        ]
    }


others : Config msg -> Conversation -> Int -> Html msg
others config c more =
    li [ class "prop rest" ]
        [ span [ class "mark" ] [ Ui.icon Icon.listChecks ]
        , button [ type_ "button", class "go prop-open", onClick (config.review c.id -1), title ("Review all " ++ String.fromInt c.pending ++ " proposals") ]
            [ text (String.fromInt more ++ " more to review"), Ui.icon Icon.chevronRight ]
        ]


time : Clock -> Int -> Html msg
time clock at =
    Html.time (if at == 0 then [] else [ title (When.local clock.zone at) ]) [ text (short clock at) ]


short : Clock -> Int -> String
short clock at =
    if at == 0 then
        ""

    else if clock.now - at >= 86400000 then
        When.agoShort clock.now at

    else
        When.hour clock.zone at


stamp : Clock -> Int -> String
stamp clock at =
    if clock.now - at < 86400000 then When.hour clock.zone at else When.local clock.zone at


{-| A workstream's name, and whether it opens the workstream.
-}
type alias Name msg =
    Bool -> String -> Html msg


{-| Each with its folder if every line of the entry has room for it beside a
time and an outcome, by the widths of a 303px card, else without. A narrower
list hides those that aren't short. One that would read as another's says as
much of its path as tells them apart.
-}
names : Clock -> Entry -> Name msg
names clock e =
    let
        all =
            List.concatMap (\u -> if u.state == "idle" then List.map (\item -> ( item.workstream, outcome clock u item )) u.items else []) e.updates
                ++ List.map (\w -> ( w.workstream, "in review" )) e.work
                ++ List.map (\p -> ( p.path, "to review" )) e.proposals
                |> List.filter (Tuple.first >> (/=) "")

        paths =
            Set.toList (Set.fromList (List.map Tuple.first all))

        tail n path =
            let
                parts =
                    String.split "/" path
            in
            List.drop (List.length parts - n) parts |> String.join "/"

        alone n path =
            List.length (List.filter (\p -> tail n p == tail n path) paths) == 1

        room ( path, ends ) =
            toFloat (String.length (tail 2 path)) * 6.95 + toFloat (String.length ends) * 6.8 + (if dated e then 7 else -36)

        widest =
            List.map room all |> List.maximum |> Maybe.withDefault 0

        least =
            if widest <= 215 then 2 else 1

        segments n path =
            if alone n path || n >= List.length (String.split "/" path) then n else segments (n + 1) path
    in
    \opens path ->
        let
            leaf =
                tail 1 path

            dir =
                case tail (segments least path) path |> String.split "/" |> List.reverse |> List.drop 1 |> List.reverse of
                    first :: _ :: _ ->
                        first ++ "/…/"

                    [ one ] ->
                        one ++ "/"

                    [] ->
                        ""

            label =
                [ span [ class "leaf" ]
                    [ Ui.when (dir /= "") (span [ class "dir", classList [ ( "apart", not (alone 1 path) ), ( "short", widest <= 178 ) ] ] [ text dir ])
                    , text leaf
                    ]
                ]
        in
        if opens then
            a [ class "name", href (Api.wsHref path), title ("Workstream /" ++ path), attribute "aria-label" ("Workstream /" ++ path) ] label

        else
            span [ class "name", title ("/" ++ path) ] label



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
        first :: _ ->
            div [ class "since", classList [ ( "cleared", dim ) ] ]
                [ if dim then
                    span [ class "since-text" ] [ text ("Caught up through " ++ stamp config.clock (List.map .at e.updates |> List.maximum |> Maybe.withDefault first.at)) ]

                  else
                    span [ class "since-text" ]
                        [ strong [] [ text (Ui.plural (List.length e.updates) "update") ]
                        , text (if e.since.dismissed then " since you dismissed" else " since you wrote")
                        , Ui.when (e.since.at > 0) (span [ class "when" ] [ text (", " ++ stamp config.clock e.since.at) ])
                        ]
                , Ui.when (not dim) (a [ href (turn c.id first.turn) ] [ text "Go to first" ])
                , span [ class "grow" ] []
                , dismissal m c e <|
                    \{ name, msg, busy, undo } ->
                        Ui.btn (if undo then "ghost" else "")
                            [ class "btn-sm act", onClick (config.send msg), attribute "aria-label" name, attribute "aria-disabled" (flag busy) ]
                            [ text (if undo then "Undo" else dismissing e) ]
                ]

        [] ->
            Ui.none


flag : Bool -> String
flag yes =
    if yes then "true" else "false"
