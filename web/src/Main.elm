port module Main exposing (main)

{-| fab's web UI: one Elm application over the public /v1 API. The pages
are Home, Conversations, a workstream, Notes, Sessions, Usage, Settings and How it works; the shell around them
has the navigation, the live feed's health, and the colour scheme.
-}

import Activity
import Api
import Browser
import Browser.Dom as Dom
import Browser.Navigation as Nav
import Delete
import Dict
import Html exposing (Html, a, button, div, input, nav, span, text)
import Html.Attributes exposing (attribute, class, classList, href, placeholder, style, title, type_, value)
import Html.Events exposing (onClick, onInput)
import Icon
import Needs
import NoteIndex
import NoteRef
import Opening
import Json.Decode as D
import Page.Conversations as Chats
import Page.Home as Home
import Page.HowItWorks as Guide
import Page.Findings as Findings
import NoteReader
import Page.Notes as Notes
import Page.Sessions as Sessions
import Page.Settings as Settings
import Page.Usage as Usage
import Page.Workstream as Workstream
import Process
import Shared exposing (Shared)
import Task
import Time
import Ui
import Url exposing (Url)



-- PORTS (see static/boot.js)


port pushReader : ( String, Int ) -> Cmd msg


port readerDepth : (Int -> msg) -> Sub msg


port setTheme : String -> Cmd msg


port listen : String -> Cmd msg


port feed : (String -> msg) -> Sub msg


port live : (Bool -> msg) -> Sub msg


port systemDark : (Bool -> msg) -> Sub msg


port themeChanged : (String -> msg) -> Sub msg



-- MODEL


type alias Theme =
    { slug : String
    , name : String
    , variant : String
    , colors : List String
    }


type alias Flags =
    { themes : List Theme
    , theme : String
    , dark : Bool
    , now : Int
    }


flagsDecoder : D.Decoder Flags
flagsDecoder =
    D.map4 Flags
        (D.field "themes"
            (D.list
                (D.map4 Theme
                    (D.field "slug" D.string)
                    (D.field "name" D.string)
                    (D.field "variant" D.string)
                    (D.field "colors" (D.list D.string))
                )
            )
        )
        (D.field "theme" D.string)
        (D.field "dark" D.bool)
        (D.field "now" D.int)


type Page
    = Home Home.Model
    | Conversations Chats.Target Int String
    | Workstream Workstream.Model
    | Notes Notes.Model
    | Findings Findings.Model
    | Sessions Sessions.Model
    | Usage Usage.Model
    | Settings Settings.Model
    | HowItWorks Guide.Model
    | NotFound


type ReaderLoad
    = Idle
    | Loading
    | RefreshAgain


type alias Model =
    { shared : Shared
    , url : Url
    , reading : Maybe (Result Api.Error Api.NoteHistory)
    , request : Int
    , readerLoad : ReaderLoad
    , readerCards : Needs.Model
    , depth : Int
    , page : Page
    , visit : Int
    , chats : Chats.Model
    , stream : Maybe String
    , activity : Activity.Model
    , live : Bool
    , reconnecting : Bool
    , gen : Int
    , feedScheduled : Bool
    , themes : List Theme
    , theme : String
    , dark : Bool
    , picker : Bool
    , filter : String
    }


type Msg
    = UrlRequested Browser.UrlRequest
    | UrlChanged Url
    | ReaderDepth Int
    | OnPage Int PageMsg
    | ReadNote Int (Result Api.Error Api.NoteHistory)
    | ReadTask { visit : Int, rail : Int, reader : Int } (Result Api.Error Api.NoteHistory)
    | ReaderAnswer Int Needs.Msg
    | CloseNote
    | DeleteNote Api.Note
    | GotZone Time.Zone
    | Tick Time.Posix
    | Refresh Time.Posix
    | Feed String
    | Debounced Int
    | Live Bool
    | ActivityMsg Activity.Msg
    | SystemDark Bool
    | ThemeChanged String
    | TogglePicker
    | Filter String
    | PickTheme String
    | Openings Opening.Store
    | ChatMsg Chats.Msg


-- Unlike the persistent chat model, these models live for one visit.
type PageMsg
    = NoOp
    | HomeMsg Home.Msg
    | WorkstreamMsg Workstream.Msg
    | NotesMsg Notes.Msg
    | FindingsMsg Findings.Msg
    | SessionsMsg Sessions.Msg
    | UsageMsg Usage.Msg
    | SettingsMsg Settings.Msg
    | GuideStep Guide.Msg


main : Program D.Value Model Msg
main =
    Browser.application
        { init = init
        , update = update
        , view = view
        , subscriptions = subscriptions
        , onUrlRequest = UrlRequested
        , onUrlChange = UrlChanged
        }


init : D.Value -> Url -> Nav.Key -> ( Model, Cmd Msg )
init raw url key =
    let
        flags =
            D.decodeValue flagsDecoder raw |> Result.withDefault { themes = [], theme = "", dark = False, now = 0 }

        shared =
            { key = key, clock = { now = flags.now, zone = Time.utc }, openings = Dict.empty }

        depth = D.decodeValue (D.field "readerDepth" D.int) raw |> Result.withDefault 0

        -- A cold fragment has no underlying view. A reload of a reader
        -- pushed over the root index does, even without a query string.
        ( page, cmd ) =
            route shared url (if depth == 0 then noteId url else "")

        model =
            { shared = shared, url = url, reading = Nothing, request = 0, readerLoad = Idle, readerCards = Needs.init, depth = depth, feedScheduled = False, page = page, visit = 0, chats = Chats.init raw, stream = Nothing, activity = Activity.init, live = False, reconnecting = False, gen = 0, themes = flags.themes, theme = flags.theme, dark = flags.dark, picker = False, filter = "" }

        initial =
            follow ( model, Cmd.batch [ Cmd.map (OnPage model.visit) cmd, Task.perform GotZone Time.here ] )
    in
    case ( page, url.fragment ) of
        ( Notes m, Just fragment ) ->
            if depth == 0 && noteId url /= "" && m.filters.scope /= "" && NoteIndex.bare (query url) then
                -- Make the inferred parent part of this entry so Back from
                -- Open scope can reconstruct it. UrlChanged loads the reader.
                let
                    target = NoteIndex.href m.filters ++ "#" ++ fragment
                in
                Tuple.mapSecond (\c -> Cmd.batch [ c, Nav.replaceUrl key target ]) initial
            else
                loadReader initial

        _ ->
            loadReader initial



-- ROUTES


query : Url -> String -> String
query url k =
    (url.query |> Maybe.withDefault "")
        |> String.split "&"
        |> List.filterMap
            (\kv ->
                case String.split "=" kv of
                    [ key, v ] ->
                        if key == k then
                            Url.percentDecode (String.replace "+" " " v)

                        else
                            Nothing

                    _ ->
                        Nothing
            )
        |> List.head
        |> Maybe.withDefault ""


route : Shared -> Url -> String -> ( Page, Cmd PageMsg )
route shared url coldNote =
    let
        q =
            query url

        path =
            if String.length url.path > 1 && String.endsWith "/" url.path then
                String.dropRight 1 url.path

            else
                url.path
    in
    if path == "/" || path == "" then
        let
            prefill =
                if q "start" == "" || q "decision" /= "" then
                    Nothing

                else
                    Just { start = q "start", title = q "title", brief = q "brief", repos = String.split "," (q "repos") |> List.filter ((/=) ""), base = q "base" }

            ( m, c ) =
                Home.init shared prefill (url.fragment |> Maybe.andThen Url.percentDecode |> Maybe.withDefault "")
        in
        ( Home m
        , Cmd.batch
            [ Cmd.map HomeMsg c
            , if prefill /= Nothing then
                Nav.replaceUrl shared.key "/"

              else
                Cmd.none
            ]
        )

    else if path == "/conversations" then
        ( Conversations (Chats.new (q "kind") (q "ref")) (if q "new" == "" then 0 else 1) (q "path"), Cmd.none )

    else if String.startsWith "/conversations/" path then
        ( Conversations (Chats.Thread (String.dropLeft (String.length "/conversations/") path |> Url.percentDecode |> Maybe.withDefault "")) (Maybe.withDefault 0 (String.toInt (q "turn"))) "", Cmd.none )

    else if path == "/how-it-works" then
        ( HowItWorks Guide.init, Task.perform (always NoOp) (Dom.setViewport 0 0) )

    else if String.startsWith "/ws/" path then
        let
            id =
                String.dropLeft 4 path |> Url.percentDecode |> Maybe.withDefault (String.dropLeft 4 path)

            ( m, c ) =
                Workstream.init shared id (if q "agent" == "" then Nothing else Just (q "agent")) (q "stages" == "edit")
        in
        ( Workstream m, Cmd.map WorkstreamMsg c )

    else if notesPath path then
        Notes.init (NoteIndex.filters path coldNote q) |> Tuple.mapBoth Notes (Cmd.map NotesMsg)

    else if path == "/findings" then
        Findings.init (q "scope") (q "q") (q "all" == "1") |> Tuple.mapBoth Findings (Cmd.map FindingsMsg)

    else if path == "/usage" then
        Usage.init q |> Tuple.mapBoth Usage (Cmd.map UsageMsg)

    else if path == "/settings" then
        Settings.init |> Tuple.mapBoth Settings (Cmd.map SettingsMsg)

    else if path == "/sessions" then
        Sessions.init shared |> Tuple.mapBoth Sessions (Cmd.map SessionsMsg)

    else
        ( NotFound, Cmd.none )


notesPath : String -> Bool
notesPath path =
    List.member path [ "/notes", "/scopes", "/memory" ]


{-| within keeps the page across a URL change of its own (a selection, a
filter, a link to another scope in Notes), and has it follow the URL;
Nothing for a change that is another page.
-}
within : Page -> Url -> Maybe ( Page, Cmd PageMsg )
within page url =
    case page of
        Usage m ->
            if url.path == "/usage" then
                Usage.follow (query url) m |> Maybe.map (Tuple.mapBoth Usage (Cmd.map UsageMsg))

            else
                Nothing

        Notes m ->
            if notesPath url.path then
                Just (Notes.follow (NoteIndex.filters url.path "" (query url)) m |> Tuple.mapBoth Notes (Cmd.map NotesMsg))

            else
                Nothing

        Workstream m ->
            -- A native jump to a question must not recreate its form.
            if url.path == Api.wsHref m.id && String.startsWith "answer-" (Maybe.withDefault "" url.fragment) then
                Just ( page, Cmd.none )

            else if url.path == Api.wsHref m.id && query url "stages" == "edit" then
                -- Likewise its Gate question's link to the stage editor.
                Just (Workstream.editStages m |> Tuple.mapBoth Workstream (Cmd.map WorkstreamMsg))

            else
                Nothing

        Home m ->
            if url.path == "/" && url.query == Nothing then
                Just (Home.jump (url.fragment |> Maybe.andThen Url.percentDecode |> Maybe.withDefault "") m |> Tuple.mapBoth Home (Cmd.map HomeMsg))

            else
                Nothing

        _ ->
            Nothing


{-| follow keeps the feed on what the page shows: a workstream's own
entries, or everything.
-}
follow : ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
follow ( model, cmd ) =
    let
        want =
            case model.page of
                Workstream m ->
                    m.id

                _ ->
                    ""

        ( chats, chatCmd ) =
            case model.page of
                Conversations target turn path ->
                    Chats.enter target turn path model.chats

                _ ->
                    Chats.leave model.chats
    in
    ( { model | stream = Just want, chats = chats }
    , Cmd.batch [ cmd, Cmd.map ChatMsg chatCmd, if model.stream == Just want then Cmd.none else listen want ]
    )


setPage : Model -> ( Page, Cmd PageMsg ) -> ( Model, Cmd Msg )
setPage model ( page, cmd ) =
    ( { model | page = page }, Cmd.map (OnPage model.visit) cmd )


reload : Model -> ( Model, Cmd Msg )
reload model =
    case model.page of
        Home m ->
            Home.reload m |> Tuple.mapBoth Home (Cmd.map HomeMsg) |> setPage model

        Workstream m ->
            Workstream.reload m |> Tuple.mapBoth Workstream (Cmd.map WorkstreamMsg) |> setPage model

        Notes m ->
            Notes.reload m |> Tuple.mapBoth Notes (Cmd.map NotesMsg) |> setPage model

        Sessions m ->
            setPage model ( model.page, Cmd.map SessionsMsg (Sessions.reload m) )

        _ ->
            -- Conversations poll independently of workstream feed traffic.
            ( model, Cmd.none )



-- Note links overlay the current visit, including its drafts and scroll
-- position. Keep accepting /memory?note= links from other views.
noteId : Url -> String
noteId url =
    case url.fragment of
        Just hash ->
            if String.startsWith "note=" hash then
                String.dropLeft 5 hash |> Url.percentDecode |> Maybe.withDefault ""

            else
                ""

        Nothing ->
            query url "note"


samePage : Url -> Url -> Bool
samePage a b =
    a.path == b.path && a.query == b.query


changeUrl : Url -> Model -> ( Model, Cmd Msg )
changeUrl url model =
    let
        next =
            { model | url = url, reading = Nothing, picker = False, depth = if noteId url == "" then 0 else model.depth }

        overlay =
            (noteId url /= "" || noteId model.url /= "") && samePage url model.url
    in
    (if overlay then
        ( next, Cmd.none )

     else
        case ( within model.page url, samePage url model.url && (url.fragment /= Nothing || model.url.fragment /= Nothing) ) of
            ( Just page, _ ) ->
                setPage next page

            ( Nothing, True ) ->
                -- A place on this page, even the same one again. Keep what is
                -- typed in it.
                ( next, Cmd.none )

            ( Nothing, False ) ->
                let
                    -- Switching threads reuses chats. Park the outgoing
                    -- thread before nextVisit drops its in-flight answers.
                    ( fresh, cmd ) =
                        route model.shared url ""
                            |> setPage { next | readerCards = Needs.init, visit = model.visit + 1, gen = model.gen + 1, feedScheduled = False }
                            |> follow

                    ( cards, _ ) = readerState model
                    ( _, store ) = readerState fresh
                in
                ( store (Needs.nextVisit cards), cmd )
    )
        |> loadReader


loadReader : ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
loadReader ( model, cmd ) =
    let
        id = noteId model.url
        request = model.request + 1
    in
    if id == "" then
        ( { model | readerLoad = Idle }, cmd )

    else
        ( { model | request = request, readerLoad = Loading }, Cmd.batch [ cmd, Api.getNote id (ReadNote request) ] )


-- Notes can be continuously busy. Coalesce hints for the overlay too,
-- but always start a new request on navigation or after an answer.
refreshReader : ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
refreshReader ( model, cmd ) =
    if isNotes model.page && model.readerLoad /= Idle then
        ( { model | readerLoad = RefreshAgain }, cmd )
    else
        loadReader ( model, cmd )


closeReader : Model -> Cmd Msg
closeReader model =
    let
        url = model.url
        params = Maybe.withDefault "" url.query |> String.split "&" |> List.filter (not << String.startsWith "note=") |> String.join "&"
    in
    if model.depth > 0 then
        Nav.back model.shared.key 1

    else
        case model.page of
            Notes m ->
                Nav.replaceUrl model.shared.key (NoteIndex.href m.filters)

            _ ->
                Nav.replaceUrl model.shared.key (Url.toString { url | fragment = Nothing, query = if params == "" then Nothing else Just params })


-- When the same question is also on the page, share its selection,
-- context, in-flight guard and receipt with the overlay.
readerState : Model -> ( Needs.Model, Needs.Model -> Model )
readerState model =
    case model.page of
        Home m -> ( m.cards, \cards -> { model | page = Home { m | cards = cards } } )
        Workstream m -> ( m.cards, \cards -> { model | page = Workstream { m | cards = cards } } )
        Notes m -> ( m.cards, \cards -> { model | page = Notes { m | cards = cards } } )
        Conversations _ _ _ ->
            let
                chats = model.chats
            in
            ( chats.cards, \cards -> { model | chats = { chats | cards = cards } } )
        _ -> ( model.readerCards, \cards -> { model | readerCards = cards } )


reader : Model -> Html Msg
reader model =
    let
        id = noteId model.url
        path =
            case model.reading of
                Just (Ok h) -> h.note.id
                _ -> id

        editing = not (Dict.isEmpty model.chats.review.edits)

        scopeHref =
            case model.page of
                Notes m -> Notes.scopeHref m path
                _ -> Api.scopeHref path

        delete =
            case model.page of
                Notes m ->
                    if Delete.isOpen m.delete || model.depth > 1 then Nothing else Just DeleteNote
                _ -> Nothing
    in
    if id == "" then
        Ui.none

    else
        Html.node "note-reader" [ attribute "data-id" id ]
            [ Html.node "dialog"
                [ class "reader", attribute "aria-label" ("Note " ++ path)
                , Html.Events.preventDefaultOn "cancel" (D.succeed ( CloseNote, True ))
                ]
                [ div [ class "reader-bar" ]
                    [ Ui.when (model.depth > 0)
                        (button [ class "btn btn-ghost", onClick CloseNote, attribute "aria-label" "Back" ] [ Ui.icon Icon.arrowLeft ])
                    , span [ class "grow" ]
                        [ case model.reading of
                            Just (Ok h) -> NoteRef.pair h.note.kind path
                            _ -> Ui.mono path
                        ]
                    , button [ class "btn btn-ghost", onClick CloseNote, attribute "aria-label" "Close note" ] [ Ui.icon Icon.x ]
                    ]
                , case model.reading of
                    Nothing -> Ui.loading
                    Just (Err e) ->
                        if e.status == 404 && String.startsWith "note:" id then
                            Ui.errorBanner "The cited revision or image is unavailable."
                        else
                            Ui.errorBanner (if e.status == 404 then "Note not found. It may have moved or been deleted." else e.message)

                    Just (Ok h) ->
                        NoteReader.reader model.shared editing scopeHref delete
                            (Html.map (ReaderAnswer model.visit) (Needs.readerAnswer (model.chats.active /= Nothing) editing (Tuple.first (readerState model)) h.note)) h
                ]
            ]


-- UPDATE


update : Msg -> Model -> ( Model, Cmd Msg )
update msg model =
    let
        shared =
            model.shared

        clock =
            shared.clock
    in
    case msg of
        UrlRequested (Browser.Internal url) ->
            if String.startsWith "/v1/" url.path || String.startsWith "/r/" url.path || String.startsWith "/static/" url.path then
                ( model, Nav.load (Url.toString url) )

            else if url == model.url && noteId url /= "" then
                ( model, Cmd.none )

            else if noteId url == "" && noteId model.url /= "" && url.fragment /= Nothing && samePage url model.url then
                -- A heading in the open note. Going there would close the note.
                ( model, Cmd.none )

            else if noteId url /= "" && samePage url model.url then
                let
                    -- A deep link has no Back button but is still a parent.
                    depth = if noteId model.url == "" then 1 else max 1 model.depth + 1
                    ( next, cmd ) = changeUrl url { model | depth = depth }
                in
                ( next, Cmd.batch [ pushReader ( Url.toString url, depth ), cmd ] )

            else
                ( { model | picker = False, depth = 0 }
                , Cmd.batch
                    [ Nav.pushUrl shared.key (Url.toString url)
                    , if notesPath url.path then Task.perform (always (OnPage model.visit NoOp)) (Dom.setViewport 0 0) else Cmd.none
                    ]
                )

        ReaderDepth depth ->
            ( { model | depth = depth }, Cmd.none )

        UrlRequested (Browser.External href) ->
            ( model, Nav.load href )

        UrlChanged url ->
            changeUrl url model

        ReadTask requests result ->
            -- Closing or switching the reader need not invalidate the rail.
            let
                ( next, pageCmd ) =
                    update (OnPage requests.visit (WorkstreamMsg (Workstream.loadedBlockers requests.rail result))) model

                ( final, readerCmd ) =
                    update (ReadNote requests.reader result) next
            in
            ( final, Cmd.batch [ pageCmd, readerCmd ] )

        ReadNote request result ->
            if request == model.request && noteId model.url /= "" then
                let
                    ( cards, store ) = readerState model
                    next =
                        case result of
                            Ok h -> if h.pinned then model else store (Needs.syncNotes [ h.note ] cards)
                            Err _ -> model
                    done = ( { next | reading = Just result, readerLoad = Idle }, Cmd.none )
                in
                if model.readerLoad == RefreshAgain then loadReader done else done

            else
                ( model, Cmd.none )

        ReaderAnswer visit event ->
            let
                ( cards, store ) = readerState model
                ( next, cmd, outs ) = Needs.update event cards
            in
            if visit /= model.visit then
                ( model, Cmd.none )
            else if List.member Needs.Reload outs then
                let
                    updated = store next
                in
                case ( updated.page, Needs.confirmedAnswer event ) of
                    ( Conversations _ _ _, Just ( n, answer ) ) ->
                        update (ChatMsg (Chats.AnswerConfirmed n answer)) updated |> loadReader

                    ( Notes m, _ ) -> Notes.afterWrite m |> Tuple.mapBoth Notes (Cmd.map NotesMsg) |> setPage updated |> loadReader
                    _ -> reload updated |> loadReader
            else
                case ( model.page, Needs.failedAnswer event ) of
                    ( Conversations _ _ _, Just path ) ->
                        update (ChatMsg (Chats.RefreshQuestions path)) (store next) |> loadReader

                    _ ->
                        ( store next, Cmd.map (ReaderAnswer visit) cmd )

        CloseNote ->
            ( model, closeReader model )

        DeleteNote n ->
            let
                ( next, cmd ) =
                    update (OnPage model.visit (NotesMsg (Notes.openDelete n))) model
            in
            ( next, Cmd.batch [ cmd, closeReader model ] )

        GotZone z ->
            ( { model | shared = { shared | clock = { clock | zone = z } } }, Cmd.none )

        Tick t ->
            ( { model | shared = { shared | clock = { clock | now = Time.posixToMillis t } } }, Cmd.none )

        Refresh _ ->
            reload model |> refreshReader

        Feed "needs.changed" ->
            case model.page of
                Workstream m ->
                    let
                        sharingTask =
                            noteId model.url == m.id

                        ( rail, needs ) =
                            Workstream.reloadNeeds sharingTask m

                        ( next, cmd ) =
                            setPage model ( Workstream rail, Cmd.map WorkstreamMsg needs )
                    in
                    if sharingTask then
                        let
                            requests =
                                { visit = model.visit, rail = rail.readSequence, reader = model.request + 1 }
                        in
                        ( { next | request = requests.reader }, Cmd.batch [ cmd, Api.getNote m.id (ReadTask requests) ] )

                    else
                        -- Pins have no live dependencies. Moves and deletions
                        -- come through the full refresh below.
                        case model.reading of
                            Just (Ok h) -> if h.pinned then ( next, cmd ) else loadReader ( next, cmd )
                            _ -> loadReader ( next, cmd )

                _ ->
                    ( model, Cmd.none )

        Feed kind ->
            let
                -- Conversations skip the page reload below.
                ( next, cmd ) =
                    if List.member kind [ "prompt.added", "prompt.removed", "resume" ] then
                        update (ChatMsg Chats.PromptsChanged) model

                    else
                        ( model, Cmd.none )
            in
            -- A fixed Notes window still fires if the events never stop.
            if isNotes model.page && model.feedScheduled then
                ( next, cmd )
            else
                ( { next | gen = model.gen + 1, feedScheduled = True }
                , Cmd.batch [ cmd, Process.sleep 150 |> Task.perform (\_ -> Debounced (model.gen + 1)) ]
                )

        Debounced gen ->
            if gen == model.gen then
                reload { model | feedScheduled = False } |> refreshReader

            else
                ( model, Cmd.none )

        ActivityMsg event ->
            Activity.update event model.activity
                |> Tuple.mapBoth (\a -> { model | activity = a }) (Cmd.map ActivityMsg)

        Live up ->
            let
                ( next, activityCmd ) =
                    update (ActivityMsg (Activity.Connection up)) { model | live = up, reconnecting = not up }
            in
            -- Startup already reads the index. Retry a failure or catch up
            -- after a disconnect, not on the first healthy connection.
            if up && (model.reconnecting || model.chats.listError /= "") then
                update (ChatMsg Chats.Refresh) next
                    |> Tuple.mapSecond (\cmd -> Cmd.batch [ cmd, activityCmd ])

            else
                ( next, activityCmd )

        SystemDark d ->
            ( { model | dark = d }, Cmd.none )

        ThemeChanged slug ->
            ( { model | theme = slug }, Cmd.none )

        TogglePicker ->
            ( { model | picker = not model.picker, filter = "" }, Cmd.none )

        Filter s ->
            ( { model | filter = s }, Cmd.none )

        PickTheme slug ->
            ( { model | theme = slug }, setTheme slug )

        Openings store ->
            ( { model | shared = { shared | openings = store } }, Cmd.none )

        ChatMsg m ->
            Chats.update shared m model.chats |> Tuple.mapBoth (\x -> { model | chats = x }) (Cmd.map ChatMsg)

        OnPage visit event ->
            if visit == model.visit then
                updatePage shared event model.page |> setPage model

            else
                ( model, Cmd.none )


updatePage : Shared -> PageMsg -> Page -> ( Page, Cmd PageMsg )
updatePage shared event page =
    case ( event, page ) of
        ( HomeMsg m, Home p ) ->
            Home.update shared m p |> Tuple.mapBoth Home (Cmd.map HomeMsg)

        ( WorkstreamMsg m, Workstream p ) ->
            Workstream.update shared m p |> Tuple.mapBoth Workstream (Cmd.map WorkstreamMsg)

        ( NotesMsg m, Notes p ) ->
            Notes.update shared m p |> Tuple.mapBoth Notes (Cmd.map NotesMsg)

        ( FindingsMsg m, Findings p ) ->
            Findings.update shared m p |> Tuple.mapBoth Findings (Cmd.map FindingsMsg)

        ( GuideStep m, HowItWorks p ) ->
            Guide.update m p |> Tuple.mapBoth HowItWorks (Cmd.map GuideStep)

        ( UsageMsg m, Usage p ) ->
            Usage.update shared.key m p |> Tuple.mapBoth Usage (Cmd.map UsageMsg)

        ( SettingsMsg m, Settings p ) ->
            Settings.update m p |> Tuple.mapBoth Settings (Cmd.map SettingsMsg)

        ( SessionsMsg m, Sessions p ) ->
            Sessions.update shared m p |> Tuple.mapBoth Sessions (Cmd.map SessionsMsg)

        _ ->
            ( page, Cmd.none )


subscriptions : Model -> Sub Msg
subscriptions model =
    Sub.batch
        [ Sub.map ChatMsg (Chats.subscriptions model.chats)
        , case model.page of
            Home _ -> Sub.map (HomeMsg >> OnPage model.visit) Home.subscriptions
            _ -> Sub.none
        , readerDepth ReaderDepth
        , feed Feed
        , live Live
        , Sub.map ActivityMsg (Activity.subscriptions model.live)
        , systemDark SystemDark
        , themeChanged ThemeChanged
        , Opening.stored Openings
        , Time.every 10000 Tick
        , Time.every 30000 Refresh
        ]



-- VIEW


view : Model -> Browser.Document Msg
view model =
    let
        doc =
            case model.page of
                Home m ->
                    mapDoc (HomeMsg >> OnPage model.visit) (Home.view model.shared m)

                Workstream m ->
                    mapDoc (WorkstreamMsg >> OnPage model.visit) (Workstream.view model.shared m)

                Notes m ->
                    mapDoc (NotesMsg >> OnPage model.visit) (Notes.view model.shared m)

                Findings m ->
                    mapDoc (FindingsMsg >> OnPage model.visit) (Findings.view m)

                Usage m ->
                    mapDoc (UsageMsg >> OnPage model.visit) (Usage.view m)

                Settings m ->
                    mapDoc (SettingsMsg >> OnPage model.visit) (Settings.view m)

                Sessions m ->
                    mapDoc (SessionsMsg >> OnPage model.visit) (Sessions.view model.shared m)

                Conversations target _ _ ->
                    mapDoc ChatMsg (Chats.view model.shared target model.chats)

                HowItWorks m ->
                    mapDoc (GuideStep >> OnPage model.visit) (Guide.view m)

                NotFound ->
                    { title = "Not found · fab"
                    , body =
                        [ div [ class "gone" ]
                            [ Ui.icon Icon.circleQuestionMark
                            , Html.h1 [] [ text "Nothing here" ]
                            , a [ class "btn", href "/" ] [ Ui.icon Icon.house, text "Home" ]
                            ]
                        ]
                    }
    in
    { title = doc.title
    , body =
        [ div [ class "app" ]
            [ topbar model
            , Html.main_ [ class "page" ] doc.body
            , reader model
            ]
        ]
    }


mapDoc : (a -> Msg) -> { title : String, body : List (Html a) } -> { title : String, body : List (Html Msg) }
mapDoc f d =
    { title = d.title, body = List.map (Html.map f) d.body }


topbar : Model -> Html Msg
topbar model =
    let
        link i label url on =
            let
                working =
                    url == "/conversations" && Chats.working model.chats
            in
            a [ class "nav-link", classList [ ( "on", on ), ( "working", working ) ], href url, title (if working then "Chief running or waiting" else label), attribute "aria-label" label ] [ Ui.icon i, span [] [ text label ] ]
    in
    Html.header [ class "topbar" ]
        [ a [ class "logo", href "/", title "fab" ] [ span [ class "logo-mark" ] [ Ui.icon Icon.factory ], span [ class "logo-word" ] [ text "fab" ] ]
        , nav [ class "nav" ]
            [ link Icon.house "Home" "/" (isHome model.page)
            , link Icon.messageCircle "Conversations" "/conversations" (model.chats.active /= Nothing)
            , link Icon.notebookPen "Notes" "/notes" (isNotes model.page)
            , link Icon.history "Sessions" "/sessions" (isSessions model.page)
            , link Icon.activity "Usage" "/usage" (model.url.path == "/usage")
            , link Icon.shieldCheck "Findings" "/findings" (model.url.path == "/findings")
            , link Icon.settings "Settings" "/settings" (model.url.path == "/settings")
            , link Icon.circleQuestionMark "How it works" "/how-it-works" (isGuide model.page)
            ]
        , Html.map ActivityMsg (Activity.notice model.activity)
        , button
            [ class "live"
            , classList [ ( "up", model.live ) ]
            , type_ "button"
            , attribute "popovertarget" "recent-activity"
            , attribute "aria-label" (if model.live then "Live · Recent activity" else "Reconnecting · Recent activity")
            , title "Recent activity"
            ]
            [ Ui.liveDot
                (if model.live then
                    Ui.Green

                 else
                    Ui.Yellow
                )
                model.live
            , span [ class "live-label" ] [ text (if model.live then "Live" else "Reconnecting") ]
            , Ui.icon Icon.chevronDown
            ]
        , Activity.history model.shared.clock model.activity
        , div [ class "menu-wrap" ]
            [ button [ type_ "button", class "btn btn-ghost btn-icon", onClick TogglePicker, title "Colour scheme", attribute "aria-label" "colour scheme" ] [ Ui.icon Icon.palette ]
            , Ui.when model.picker (div [ class "menu-backdrop", onClick TogglePicker ] [])
            , Ui.when model.picker (picker model)
            ]
        ]


isHome : Page -> Bool
isHome p =
    case p of
        Home _ ->
            True

        Workstream _ ->
            True

        _ ->
            False


isNotes : Page -> Bool
isNotes p =
    case p of
        Notes _ ->
            True

        _ ->
            False


isGuide : Page -> Bool
isGuide page =
    case page of
        HowItWorks _ ->
            True

        _ ->
            False


isSessions : Page -> Bool
isSessions p =
    case p of
        Sessions _ ->
            True

        _ ->
            False


{-| picker chooses the colour scheme: automatic (Rosé Pine, or Rosé Pine
Dawn in light mode) or any base16 scheme, light and dark apart.
-}
picker : Model -> Html Msg
picker model =
    let
        f =
            String.toLower (String.trim model.filter)

        matches t =
            f == "" || String.contains f (String.toLower t.name) || String.contains f t.slug

        group variant label =
            let
                ts =
                    List.filter (\t -> t.variant == variant && matches t) model.themes
            in
            Ui.when (not (List.isEmpty ts))
                (div [ class "picker-group" ]
                    (div [ class "picker-label" ] [ text label ] :: List.map (option model) ts)
                )

        auto =
            if model.dark then
                "Rosé Pine"

            else
                "Rosé Pine Dawn"
    in
    div [ class "menu picker" ]
        [ div [ class "picker-search" ]
            [ Ui.icon Icon.search
            , input [ class "input-bare", placeholder ("Search " ++ String.fromInt (List.length model.themes) ++ " schemes…"), value model.filter, onInput Filter, attribute "aria-label" "search schemes", Html.Attributes.autofocus True ] []
            ]
        , div [ class "picker-list" ]
            [ button [ type_ "button", class "picker-item", classList [ ( "on", model.theme == "" ) ], onClick (PickTheme "") ]
                [ span [ class "swatches auto" ] [ Ui.icon Icon.monitor ]
                , span [ class "picker-name" ] [ text "Automatic", span [ class "faint" ] [ text (" · " ++ auto) ] ]
                , Ui.when (model.theme == "") (Ui.icon Icon.check)
                ]
            , group "light" "Light"
            , group "dark" "Dark"
            ]
        ]


option : Model -> Theme -> Html Msg
option model t =
    let
        pick i =
            List.drop i t.colors |> List.head |> Maybe.withDefault "#000"
    in
    button [ type_ "button", class "picker-item", classList [ ( "on", model.theme == t.slug ) ], onClick (PickTheme t.slug), title t.slug ]
        [ span [ class "swatches", style "background" (pick 0) ]
            (List.map (\i -> span [ class "swatch", style "background" (pick i) ] []) [ 8, 11, 13, 14 ])
        , span [ class "picker-name" ] [ text t.name ]
        , Ui.when (model.theme == t.slug) (Ui.icon Icon.check)
        ]
