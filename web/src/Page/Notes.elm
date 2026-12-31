module Page.Notes exposing (Model, Msg, afterWrite, follow, init, openDelete, reload, scopeHref, update, view)

import Api exposing (Need, Note, Pull, Ready, Scope, ScopeLink, Summary)
import Delete
import Dict exposing (Dict)
import Discuss
import Html exposing (Html, a, button, div, h1, input, option, pre, select, span, text)
import Html.Attributes as Attr exposing (attribute, class, classList, href, rel, style, target, title, type_, value)
import Html.Events exposing (onClick, onInput)
import Html.Keyed as Keyed
import Icon
import Needs
import NoteIndex as Index exposing (Filters, Index, Panel(..))
import NoteReader
import NoteRef
import NoteView
import Page.Findings as Findings
import Prose
import Set exposing (Set)
import Shared exposing (Shared)
import Ui
import Url.Builder as B


type Source
    = Inventory
    | Scopes
    | Questions
    | Tasks
    | Workstreams
    | ScopeBrief


type alias Read =
    { source : Source, generation : Int, again : Bool }


-- Keep the last successful snapshot through retries, but never across scopes.
type alias Queue a =
    { items : Maybe (List a), error : Maybe String }


loading : Queue a
loading =
    { items = Nothing, error = Nothing }


queueResult : Result Api.Error (List a) -> Queue a -> Queue a
queueResult result queue =
    case result of
        Ok items -> { items = Just items, error = Nothing }
        Err e -> { queue | error = Just e.message }


type alias Model =
    { filters : Filters
    , index : Maybe Index
    , scopes : Maybe (Dict String Scope)
    , needs : Queue Need
    , ready : Queue Ready
    , workstreams : Queue Summary
    , showCompleted : Bool
    , brief : String
    , error : String
    , generation : Int
    , pending : List Read
    , cards : Needs.Model
    , move : Maybe { path : String, saving : Bool, error : String }
    , delete : Delete.Model
    }


type Msg
    = Loaded Source Int Msg
    | GotNotes (Result Api.Error (List Note))
    | GotScopes (Result Api.Error (List Scope))
    | GotNeeds (Result Api.Error (List Need))
    | GotReady (Result Api.Error (List Ready))
    | GotWorkstreams (Result Api.Error (List Summary))
    | GotBrief (Result Api.Error String)
    | Filter (Filters -> Filters)
    | Toggle Panel
    | ToggleCompleted
    | OpenMove
    | CancelMove
    | EditPath String
    | Move
    | Moved String (Result Api.Error String)
    | OpenDelete String String
    | NeedsMsg Needs.Msg
    | DeleteMsg Delete.Msg


scopeHref : Model -> String -> String
scopeHref model path =
    Index.focus model.filters path |> Index.href


init : Filters -> ( Model, Cmd Msg )
init f =
    reload
        { filters = f, index = Nothing, scopes = Nothing, needs = loading, ready = loading, workstreams = loading
        , showCompleted = False, brief = "", error = "", generation = 0, pending = [], cards = Needs.init
        , delete = Delete.init, move = Nothing
        }


follow : Filters -> Model -> ( Model, Cmd Msg )
follow f model =
    if model.filters.scope /= f.scope then
        load (scoped f)
            { model | filters = f, ready = loading, needs = loading, workstreams = loading, showCompleted = False, brief = "", move = Nothing
            , pending = List.filter (\r -> List.member r.source global) model.pending
            , delete = Delete.dismiss model.delete, cards = Needs.dismissAbandon model.cards
            }
    else if f.panel == Just Brief && f.panel /= model.filters.panel then
        load [ ScopeBrief ] { model | filters = f }
    else
        ( { model | filters = f }, Cmd.none )


global : List Source
global =
    [ Inventory, Scopes ]


scoped : Filters -> List Source
scoped f =
    [ Questions, Tasks ]
        ++ (if f.scope /= "" then [ Workstreams ] else [])
        ++ (if f.panel == Just Brief then [ ScopeBrief ] else [])


reload : Model -> ( Model, Cmd Msg )
reload model =
    load (global ++ scoped model.filters) { model | error = "" }


-- A successful write fences pre-write responses, unlike a feed hint.
afterWrite : Model -> ( Model, Cmd Msg )
afterWrite model =
    reload { model | pending = [] }


-- One read and at most one trailing refresh per source. A slow inventory
-- can keep making progress without delaying the scoped queues or brief.
load : List Source -> Model -> ( Model, Cmd Msg )
load sources model =
    let
        scope = model.filters.scope
        generation = model.generation + 1
        request source =
            case source of
                Inventory -> Api.getNotes [] GotNotes
                Scopes -> Api.getScopes GotScopes
                Questions -> Api.getNeeds scope GotNeeds
                Tasks -> Api.getReady scope GotReady
                Workstreams -> Api.getWorkstreamsIn scope GotWorkstreams
                ScopeBrief -> Api.getBrief [ ( "scope", scope ) ] GotBrief

        fresh = List.filter (\s -> not (List.any (\r -> r.source == s) model.pending)) sources
        startRead s = { source = s, generation = generation, again = False }
        queue r = { r | again = r.again || List.member r.source sources }
    in
    ( { model | generation = generation, pending = List.map startRead fresh ++ List.map queue model.pending }
    , Cmd.batch (List.map (\s -> Cmd.map (Loaded s generation) (request s)) fresh)
    )


openDelete : Note -> Msg
openDelete n =
    OpenDelete (if n.workstream then "workstream" else "note") n.id


update : Shared -> Msg -> Model -> ( Model, Cmd Msg )
update shared msg model =
    let
        path = model.filters.scope
    in
    case msg of
        Loaded source generation response ->
            case List.partition (\r -> r.source == source && r.generation == generation) model.pending of
                ( [], _ ) ->
                    ( model, Cmd.none )

                ( read :: _, rest ) ->
                    let
                        done = { model | pending = rest }
                    in
                    -- A feed refresh can see the move before our POST returns.
                    if Maybe.map .saving model.move == Just True then
                        ( done, Cmd.none )
                    else if read.again then
                        let
                            ( next, cmd ) = update shared response done
                        in
                        load [ source ] next |> Tuple.mapSecond (\c -> Cmd.batch [ cmd, c ])
                    else
                        update shared response done

        GotNotes (Ok ns) ->
            ( { model | index = Just (Index.build model.index ns), cards = Needs.syncNotes ns model.cards }, Cmd.none )

        GotNotes (Err e) ->
            ( { model | error = e.message }, Cmd.none )

        GotScopes (Ok ss) ->
            let
                scopes = Dict.fromList (List.map (\s -> ( s.path, s )) ss)
                gone = path /= "" && not (Dict.member path scopes)
            in
            -- Never silently widen a scoped search, or navigate away from
            -- a reader (possibly a pinned revision) during a live move.
            ( { model | scopes = Just scopes, move = if gone then Nothing else model.move }, Cmd.none )

        GotScopes (Err e) ->
            ( { model | error = e.message }, Cmd.none )

        GotNeeds result ->
            let
                ( cards, previewCmd ) =
                    case result of
                        Ok ns ->
                            ( Needs.sync ns model.cards, Cmd.none )

                        Err _ ->
                            ( model.cards, Cmd.none )
            in
            ( { model | needs = queueResult result model.needs, cards = cards }, Cmd.map NeedsMsg previewCmd )

        GotReady result ->
            ( { model | ready = queueResult result model.ready }, Cmd.none )

        GotWorkstreams result ->
            ( { model | workstreams = queueResult result model.workstreams }, Cmd.none )

        GotBrief (Ok t) ->
            ( { model | brief = t }, Cmd.none )

        GotBrief (Err e) ->
            ( { model | brief = e.message }, Cmd.none )

        Filter apply ->
            -- A keystroke can arrive between navigation and the next
            -- paint. Change only its field, never restore the old scope.
            let
                current = model.filters
                f = apply { current | panel = Nothing }
            in
            ( { model | filters = f }, Ui.replace shared.key (Index.href f) )

        Toggle panel ->
            let
                f = model.filters
                target = { f | panel = if f.panel == Just panel then Nothing else Just panel }
            in
            ( model, Ui.replace shared.key (Index.href target) )

        ToggleCompleted ->
            ( { model | showCompleted = not model.showCompleted }, Cmd.none )

        OpenMove ->
            ( { model | move = Just { path = path, saving = False, error = "" } }, Cmd.none )

        CancelMove ->
            ( { model | move = Nothing }, Cmd.none )

        EditPath dest ->
            ( { model | move = Maybe.map (\m -> { m | path = dest, error = "" }) model.move }, Cmd.none )

        Move ->
            case model.move of
                Just m ->
                    if m.saving || String.trim m.path == "" || String.trim m.path == path then
                        ( model, Cmd.none )
                    else
                        ( { model | move = Just { m | saving = True, error = "" } }
                        , Api.moveScope path (String.trim m.path) (Moved path)
                        )

                Nothing ->
                    ( model, Cmd.none )

        Moved from result ->
            if from /= path then
                afterWrite model
            else
                case result of
                    Ok dest ->
                        load global { model | pending = [], move = Nothing, index = Nothing, scopes = Nothing }
                            |> Tuple.mapSecond (\cmd -> Cmd.batch [ cmd, Ui.replace shared.key (Api.scopeHref dest) ])

                    Err e ->
                        afterWrite { model | move = Maybe.map (\m -> { m | saving = False, error = e.message }) model.move }

        OpenDelete kind root ->
            if kind == "scope" && (root == "" || root /= path) then
                ( model, Cmd.none )
            else
                Delete.open kind root model.delete
                    |> Tuple.mapBoth (\d -> { model | delete = d }) (Cmd.map DeleteMsg)

        NeedsMsg m ->
            let
                ( cards, cmd, outs ) = Needs.update m model.cards
                handle out ( next, pending ) =
                    let
                        add = Tuple.mapSecond (\c -> Cmd.batch [ pending, c ])
                    in
                    case out of
                        Needs.Reload -> add (afterWrite next)
                        Needs.ShowAgent ws h -> add ( next, Ui.navigate shared.key (Api.wsHref ws ++ "?agent=" ++ h) )
                        Needs.Delete kind root -> add (update shared (OpenDelete kind root) next)
            in
            List.foldl handle ( { model | cards = cards }, Cmd.map NeedsMsg cmd ) outs

        DeleteMsg m ->
            let
                ( d, cmd, out ) = Delete.update m model.delete
                next = { model | delete = d }
            in
            if out == Nothing then ( next, Cmd.map DeleteMsg cmd ) else afterWrite next


-- VIEW


view : Shared -> Model -> { title : String, body : List (Html Msg) }
view shared model =
    let
        f = model.filters
        path = f.scope
        scope = model.scopes |> Maybe.andThen (Dict.get path)
        gone = path /= "" && model.scopes /= Nothing && scope == Nothing
        nearest p =
            if p == "" || (Maybe.map (Dict.member p) model.scopes == Just True) then p else nearest (Index.parent p)
    in
    { title = "Notes · fab"
    , body =
        [ div [ class "notes", Needs.background model.delete model.cards ]
            [ header model scope
            , Ui.when (model.error /= "") (Ui.errorBanner model.error)
            , queueWarning "Needs you" model.needs
            , queueWarning "Ready" model.ready
            , Ui.when (path /= "") (queueWarning "Workstreams" model.workstreams)
            , if gone then
                div [ class "notes-caption" ]
                    [ text "Scope not found. It may have moved or been deleted. "
                    , a [ href (Api.scopeHref (nearest path)) ] [ text "Go up" ]
                    ]
              else
                div []
                    [ panelView shared model scope
                    , if model.filters.panel == Just Inbox then Ui.none else
                        case model.index of
                            Nothing -> Ui.loading
                            Just index -> collection shared model index
                    ]
            ]
        , Html.map NeedsMsg (Needs.dialog model.cards)
        , Html.map DeleteMsg (Delete.view model.delete)
        ]
    }


queueWarning : String -> Queue a -> Html msg
queueWarning name queue =
    case queue.error of
        Nothing -> Ui.none
        Just message ->
            let
                status =
                    case queue.items of
                        Nothing -> " unavailable. "
                        Just _ -> " may be out of date. "
            in
            div [ attribute "role" "alert" ] [ Ui.errorBanner (name ++ status ++ message) ]


expanded : Bool -> Html.Attribute msg
expanded on =
    attribute "aria-expanded" (if on then "true" else "false")


header : Model -> Maybe Scope -> Html Msg
header model scope =
    let
        f = model.filters
        path = f.scope
        crumb p =
            if p == "" then
                [ a [ href "/notes" ] [ text "Notes" ] ]
            else
                crumb (Index.parent p) ++
                    [ span [ class "muted" ] [ text "/" ]
                    , a [ classList [ ( "mono", True ), ( "selected", p == path ) ], attribute "data-scope" p, href (scopeHref model p) ] [ text (Index.leaf p) ]
                    ]
        toggle panel label content =
            Ui.btn "" [ title label, attribute "aria-label" label, expanded (model.filters.panel == Just panel), onClick (Toggle panel) ] content
    in
    div [ class "notes-heading" ]
        [ h1 [ class "page-title" ] (crumb path)
        , case model.index of
            Nothing -> Ui.none
            Just index -> span [ class "muted small" ] [ text (Ui.plural (List.length (Index.under index path)) "note") ]
        , span [ class "grow" ] []
        , Ui.when (path == "" || scope /= Nothing)
            (div [ class "scope-actions" ]
                [ toggle Brief "Scope brief" [ text "Scope brief" ]
                , toggle Manage "Manage scope" [ Ui.icon Icon.ellipsis ]
                ]
            )
        ]


panelView : Shared -> Model -> Maybe Scope -> Html Msg
panelView shared model scope =
    let
        path = model.filters.scope
    in
    case model.filters.panel of
        Nothing -> Ui.none
        Just Brief ->
            div [ class "notes-panel" ]
                [ div [ class "hint" ] [ text "What an agent here gets from brief(), including inherited context." ]
                , pre [ class "code brief" ] [ text model.brief ]
                ]
        Just Inbox ->
            div [ class "notes-panel" ]
                [ Ui.btn "ghost" [ onClick (Toggle Inbox) ] [ Ui.icon Icon.arrowLeft, text "Back to notes" ]
                , case model.needs.items of
                    Nothing -> Ui.when (model.needs.error == Nothing) Ui.loading
                    Just needs ->
                        Html.map NeedsMsg (Needs.view shared.clock { showWs = True, stale = model.needs.error /= Nothing, openings = shared.openings } needs model.cards)
                -- Back restores the Start link as soon as it mounts. Wait
                -- for the preceding cards so they can't push it offscreen.
                , if model.needs == loading then Ui.none else outsideReady model
                ]
        Just Manage ->
            div [ class "notes-panel card" ]
                [ div [ class "scope-actions" ]
                    [ Findings.link path
                    , Ui.btn "ghost" [ onClick (Toggle Inbox) ] [ Ui.icon Icon.inbox, text "Needs you" ]
                    , Ui.when (path /= "") (Discuss.past path)
                    , Discuss.origin [] (Maybe.map .origin scope |> Maybe.withDefault "")
                    , span [ class "grow" ] []
                    , Ui.when (path /= "" && model.move == Nothing) (Ui.btn "ghost" [ onClick OpenMove ] [ text "Move…" ])
                    , Ui.when (path /= "") (Ui.btn "ghost" [ class "danger", onClick (OpenDelete "scope" path), attribute "data-delete" ("scope:" ++ path) ] [ Ui.icon Icon.trash2, text "Delete scope…" ])
                    ]
                , moveForm model
                ]


-- The scoped queue can include ready work in other branches. Keep those
-- prerequisites actionable, separately from the local inventory.
outsideReady : Model -> Html Msg
outsideReady model =
    let
        outside = List.filter (not << Index.inScope model.filters.scope << .id) (Maybe.withDefault [] model.ready.items)
        line r =
            div [ class "list-item ready-line", attribute "data-ready" r.id ]
                [ NoteRef.read r.id [ class "grow" ] [ NoteView.readyRow r ]
                , startLink r
                ]
    in
    Ui.when (outside /= [])
        (Ui.section { icon = Icon.rocket, title = "Ready elsewhere · blocking this scope", count = Just (List.length outside), aside = [] }
            [ div [ class "list" ] (List.map line outside) ])


moveForm : Model -> Html Msg
moveForm model =
    case model.move of
        Nothing -> Ui.none
        Just m ->
            Html.form [ class "field", Html.Events.onSubmit Move ]
                [ Html.label [ class "field-label", Attr.for "move-to" ] [ text "New full path" ]
                , input [ Attr.id "move-to", class "input mono", value m.path, Attr.disabled m.saving, onInput EditPath ] []
                , Ui.moveHint
                , div [ class "hint" ] [ text "Choose an unused destination. Answer open questions first and wait for workstreams to finish." ]
                , Ui.when (m.error /= "") (Ui.errorBanner m.error)
                , div [ class "scope-actions" ]
                    [ Ui.btn "primary" [ type_ "submit", Attr.disabled (m.saving || String.trim m.path == "" || String.trim m.path == model.filters.scope) ] [ text (if m.saving then "Moving…" else "Move scope") ]
                    , Ui.btn "ghost" [ onClick CancelMove, Attr.disabled m.saving ] [ text "Cancel" ]
                    ]
                ]


columns : List ( String, String )
columns =
    [ ( "QUESTION", "Questions" ), ( "DECISION", "Decisions" ), ( "TASK", "Tasks" ), ( "RESULT", "Results" ), ( "READY", "Ready" ) ]


count : String -> List Note -> Int
count kind =
    List.filter (\n -> if kind == "READY" then n.ready else n.kind == kind) >> List.length


mark : String -> Html msg
mark kind =
    if kind == "READY" then Ui.icon Icon.rocket else NoteRef.mark kind


controls : Filters -> Index -> Html Msg
controls f index =
    let
        base = { f | ready = False, kind = "" }
        ready = { base | ready = True, kind = if f.kind == "TASK" then f.kind else "", status = if f.status == "OPEN" then f.status else "" }
        questions = { base | kind = "QUESTION" }
        total target = String.fromInt (List.length (Index.matches index target))
        quick target label children =
            a [ href (Index.href target), classList [ ( "on", target == f ) ], title label ] children

        field label current change options =
            Html.label []
                [ text label
                , select [ class "select", onInput (change >> Filter), attribute "aria-label" label ]
                    (List.map (\( v, copy ) -> option [ value v, Attr.selected (current == v) ] [ text copy ]) options)
                ]

        labels = Set.insert f.label index.labels |> Set.remove "" |> Set.toList |> List.map (\l -> ( l, l ))
    in
    div [ class "notes-controls" ]
        [ div [ class "notes-tools" ]
            [ Html.label [ class "note-search" ]
                [ Ui.icon Icon.search
                , input [ Attr.id "note-search", type_ "search", class "input-bare", Attr.placeholder "Find by words or path…", attribute "aria-label" "Find notes", value f.q, onInput (\q -> Filter (\current -> { current | q = q })) ] []
                , Html.kbd [] [ text "/" ]
                ]
            , div [ class "notes-quick" ]
                [ quick base "All" [ text "All" ]
                , quick ready "Ready to start" [ Ui.icon Icon.rocket, text ("Ready " ++ total ready) ]
                , quick questions "Questions" [ text ("Questions " ++ total questions) ]
                ]
            , Ui.btn "" [ onClick (Filter (\current -> { current | controls = not current.controls })), expanded f.controls ] [ text "Filters" ]
            ]
        , Ui.when f.controls
            (div [ class "notes-fields" ]
                [ field "Kind" f.kind (\k current -> { current | kind = k, ready = current.ready && List.member k [ "", "TASK" ] })
                    [ ( "", "Any" ), ( "QUESTION", "Question" ), ( "DECISION", "Decision" ), ( "TASK", "Task" ), ( "RESULT", "Result" ) ]
                , field "Stored state" f.status (\s current -> { current | status = s, ready = current.ready && List.member s [ "", "OPEN" ] })
                    [ ( "", "Except dropped" ), ( "OPEN", "Open" ), ( "DONE", "Done" ), ( "DROPPED", "Dropped" ) ]
                , field "Label" f.label (\l current -> { current | label = l }) (( "", "Any" ) :: labels)
                ]
            )
        ]


type alias Context =
    { shared : Shared
    , model : Model
    , index : Index
    , ready : Dict String Ready
    }


collection : Shared -> Model -> Index -> Html Msg
collection shared model index =
    let
        f = model.filters
        notes = Index.under index f.scope
        ctx = { shared = shared, model = model, index = index, ready = List.map (\r -> ( r.id, r )) (Maybe.withDefault [] model.ready.items) |> Dict.fromList }
    in
    div [ class "notes-collection" ]
        [ controls f index
        , Ui.when (model.cards.answered /= []) (Html.map NeedsMsg (Needs.receipts model.cards))
        , if Index.listing f then results ctx else browse ctx notes
        ]


-- Preserve server ordering within a ranked queue, but only include local
-- matches. Some scoped responses also report work this branch waits for.
rank : List String -> List Note -> List Note
rank ids notes =
    let
        order = List.indexedMap (\i id -> ( id, i )) ids |> Dict.fromList
    in
    List.sortBy (\n -> Dict.get n.id order |> Maybe.withDefault (Dict.size order)) notes


results : Context -> Html Msg
results ctx =
    let
        f = ctx.model.filters
        question nd =
            case nd.item of
                Api.NeedNote n -> Just n.id
                _ -> Nothing
        hits = Index.matches ctx.index f
        -- Wait for rank before mounting links for Back. If the first
        -- request fails, the inventory can still supply unranked hits.
        rankedBy ids queue =
            case queue.items of
                Just items -> Just (rank (ids items) hits)
                Nothing -> if queue.error == Nothing then Nothing else Just hits
        ordered =
            if f.ready then rankedBy (List.map .id) ctx.model.ready
            else if f.kind == "QUESTION" then rankedBy (List.filterMap question) ctx.model.needs
            else Just hits
        total = List.length hits
        across = { f | scope = "", reviewed = "", expanded = Set.empty }
        chip name label target =
            if label == "" then Ui.none else
                a [ class "notes-chip", href (Index.href target), attribute "aria-label" ("Remove " ++ name ++ ": " ++ label) ] [ text label, Ui.icon Icon.x ]
        display field = String.left 1 field ++ String.toLower (String.dropLeft 1 field)
    in
    div []
        [ div [ class "notes-caption matches" ]
            [ Html.strong [] [ text (String.fromInt total ++ (if total == 1 then " match" else " matches")) ]
            , chip "kind" (display f.kind) { f | kind = "" }
            , chip "state" (display f.status) { f | status = "" }
            , chip "label" f.label { f | label = "" }
            , Ui.when f.ready (chip "filter" "Ready" { f | ready = False })
            , span [ class "match-actions" ]
                [ Ui.when (f.scope /= "") (a [ href (Index.href across) ] [ text "Search all projects" ])
                , a [ href (Index.href (Index.clear f)) ] [ text "Clear" ]
                ]
            ]
        , case ordered of
            Nothing -> Ui.loading
            Just [] -> Ui.empty Icon.search "No matching notes."
            Just ranked -> rows ctx ranked
        ]


browse : Context -> List Note -> Html Msg
browse ctx notes =
    let
        f = ctx.model.filters
        path = f.scope
        isBranch child = Dict.member child ctx.index.paths
        branches = Index.children ctx.index path |> List.filter isBranch
        local = List.filter (\n -> n.scope == path && not (isBranch n.id)) notes
        headerCell ( kind, label ) =
            span [ class "branch-label", title label, attribute "aria-label" label ] [ mark kind, span [] [ text label ] ]
        heading = div [ class "branch-grid branch-heading" ]
            (span [] [ text "Scope" ] :: List.map headerCell columns ++ [ span [ class "latest" ] [ text "Latest note" ] ])
        caption label =
            div [ class "notes-caption" ]
                [ text label, span [ class "grow" ] []
                , Ui.when (label == "By scope" || List.isEmpty branches)
                    (a [ href (Index.href { f | flat = True }) ] [ text ("List all " ++ Ui.plural (List.length notes) "note") ])
                ]
    in
    div []
        [ case Index.at ctx.index path of
            Just n ->
                div []
                    [ div [ class "notes-caption" ] [ text (String.left 1 n.kind ++ String.toLower (String.dropLeft 1 n.kind) ++ " at this path") ]
                    , if Needs.openQuestion n then
                        Html.map NeedsMsg (Needs.viewNoteCard ctx.shared.clock ctx.model.cards n)
                      else rows ctx [ n ]
                    ]
            Nothing -> Ui.none
        , rollup ctx
        , if List.isEmpty branches then Ui.none else
            div []
                [ caption "By scope"
                , Keyed.node "div" [ class "notes-box" ] (( "head", heading ) :: List.concatMap (branch ctx 0) branches)
                ]
        , if List.isEmpty local then Ui.none else
            div [] [ caption ("Notes here · " ++ String.fromInt (List.length local)), rows ctx local ]
        , Ui.when (List.isEmpty notes) (Ui.empty Icon.folderTree "No notes here. Check Filters for dropped notes.")
        ]


rollup : Context -> Html Msg
rollup ctx =
    let
        path = ctx.model.filters.scope
        prefix = path ++ "/"
        allFetched =
            if path == "" then
                []
            else
                Maybe.withDefault [] ctx.model.workstreams.items

        isDescendant s =
            String.startsWith prefix s.ws.id

        isLinked s =
            s.ws.id /= path && not (isDescendant s) && not (List.isEmpty s.scopeLinks)

        -- Strict path descendants first, plus deduplicated cross-scope linked workstreams.
        rollupItems =
            let
                ( desc, rest ) =
                    List.partition isDescendant allFetched

                seenDesc =
                    List.map (.ws >> .id) desc |> Set.fromList

                linked =
                    rest
                        |> List.filter isLinked
                        |> List.foldl
                            (\s ( seen, acc ) ->
                                if Set.member s.ws.id seen then
                                    ( seen, acc )
                                else
                                    ( Set.insert s.ws.id seen, acc ++ [ s ] )
                            )
                            ( seenDesc, [] )
                        |> Tuple.second
            in
            desc ++ linked
    in
    if List.isEmpty rollupItems then
        Ui.none
    else
        let
            knownPhases =
                List.map (\s -> ( s.ws.id, s.ws.phase )) allFetched |> Dict.fromList

            isOpenPr pr =
                pr.number > 0
                    && (let
                            st = String.toUpper pr.state
                        in
                        st /= "MERGED" && st /= "CLOSED"
                       )

            isCompleted s =
                (s.ws.phase == "done" || s.ws.phase == "abandoned")
                    && not (List.any isOpenPr s.prs)

            ( completedRaw, activeRaw ) =
                List.partition isCompleted rollupItems

            active =
                topoSort ctx.index activeRaw

            completed =
                topoSort ctx.index completedRaw

            repos =
                rollupItems
                    |> List.filterMap (\s -> if s.ws.repo == "" then Nothing else Just s.ws.repo)
                    |> Set.fromList
                    |> Set.size

            linkedCount =
                rollupItems
                    |> List.filter (\s -> not (List.isEmpty s.scopeLinks))
                    |> List.length

            allPrs =
                List.concatMap .prs rollupItems |> List.filter (\pr -> pr.number > 0)

            countPr pred =
                List.filter pred allPrs |> List.length

            prCounts =
                [ ( countPr (\p -> isOpenPr p && not p.draft), "open" )
                , ( countPr (\p -> isOpenPr p && p.draft), "draft" )
                , ( List.concatMap .prs rollupItems |> List.filter (\p -> Api.held p && String.toUpper p.state == "OPEN") |> List.length, "draft in fab" )
                , ( countPr (\p -> String.toUpper p.state == "MERGED"), "merged" )
                , ( countPr (\p -> String.toUpper p.state == "CLOSED"), "closed" )
                ]
                    |> List.filterMap (\( n, label ) -> if n > 0 then Just (String.fromInt n ++ " " ++ label) else Nothing)

            summaryParts =
                (if repos > 1 then [ Ui.plural repos "repo" ] else [])
                    ++ (if linkedCount > 0 then [ String.fromInt linkedCount ++ " linked" ] else [])
                    ++ prCounts

            foldThreshold =
                (not (List.isEmpty active) && (List.length completed > 3 || (List.length rollupItems > 6 && not (List.isEmpty completed))))
                    || (List.isEmpty active && List.length completed > 5)

            ( visibleRows, hiddenRows, foldNoun ) =
                if not foldThreshold then
                    ( active ++ completed, [], "" )
                else if not (List.isEmpty active) then
                    ( active, completed, "completed" )
                else
                    ( List.take 5 completed, List.drop 5 completed, "more completed" )

            hiddenMerged =
                List.concatMap .prs hiddenRows
                    |> List.filter (\p -> p.number > 0 && String.toUpper p.state == "MERGED")
                    |> List.length

            foldLabel =
                if ctx.model.showCompleted then
                    "Hide " ++ String.fromInt (List.length hiddenRows) ++ " " ++ foldNoun
                else
                    "Show "
                        ++ String.fromInt (List.length hiddenRows)
                        ++ " "
                        ++ foldNoun
                        ++ (if hiddenMerged > 0 then " · " ++ Ui.plural hiddenMerged "merged PR" else "")

            foldRow =
                if List.isEmpty hiddenRows then
                    []
                else
                    [ ( "rollup:fold"
                      , button
                            [ type_ "button"
                            , class "rollup-fold"
                            , attribute "data-rollup-fold" ""
                            , expanded ctx.model.showCompleted
                            , onClick ToggleCompleted
                            ]
                            [ Ui.icon (if ctx.model.showCompleted then Icon.chevronDown else Icon.chevronRight)
                            , text foldLabel
                            ]
                      )
                    ]

            renderList =
                List.map (\s -> ( "ws:" ++ s.ws.id, rollupRow ctx path prefix knownPhases (isCompleted s) s ))
        in
        div [ class "rollup-section", attribute "data-rollup" "workstreams" ]
            [ div [ class "notes-caption rollup-head" ]
                [ span [ class "rollup-title" ]
                    [ Ui.icon Icon.factory
                    , text "Workstreams & PRs"
                    , span [ class "branch-total" ] [ text (String.fromInt (List.length rollupItems)) ]
                    ]
                , span [ class "grow" ] []
                , Ui.when (summaryParts /= [])
                    (span [ class "rollup-summary" ] [ text (String.join " · " summaryParts) ])
                ]
            , Keyed.node "div" [ class "notes-box rollup-box" ]
                (renderList visibleRows
                    ++ foldRow
                    ++ (if ctx.model.showCompleted then renderList hiddenRows else [])
                )
            ]


phaseRank : String -> Int
phaseRank p =
    case p of
        "deliver" -> 0
        "gate" -> 1
        "build" -> 2
        "intake" -> 3
        "failed" -> 4
        "done" -> 5
        "abandoned" -> 6
        _ -> 7


depsOf : Index -> Summary -> List String
depsOf index s =
    let
        declared =
            Dict.get s.ws.id index.notes
                |> Maybe.map .blockedBy
                |> Maybe.withDefault []

        addUnique id acc =
            if List.member id acc then acc else acc ++ [ id ]
    in
    List.foldl addUnique declared s.blockedOn


topoSort : Index -> List Summary -> List Summary
topoSort index items =
    let
        memberIds =
            List.map (.ws >> .id) items |> Set.fromList

        inGroupDeps s =
            depsOf index s
                |> List.filter (\d -> d /= s.ws.id && Set.member d memberIds)

        tieKey s =
            ( phaseRank s.ws.phase, if List.isEmpty s.scopeLinks then 0 else 1, s.ws.id )

        step placed remaining acc =
            if List.isEmpty remaining then
                acc
            else
                let
                    isReady s =
                        List.all (\d -> Set.member d placed) (inGroupDeps s)

                    ( ready, waiting ) =
                        List.partition isReady remaining
                in
                case List.sortBy tieKey ready of
                    [] ->
                        case List.sortBy tieKey waiting of
                            [] -> acc
                            next :: rest ->
                                step (Set.insert next.ws.id placed) rest (acc ++ [ next ])

                    ordered ->
                        let
                            nextPlaced =
                                List.foldl (\s p -> Set.insert s.ws.id p) placed ordered
                        in
                        step nextPlaced waiting (acc ++ ordered)
    in
    step Set.empty items []


rollupRow : Context -> String -> String -> Dict String String -> Bool -> Summary -> Html Msg
rollupRow ctx scopePath prefix descendantPhases completed s =
    let
        relPath id =
            if String.startsWith prefix id then String.dropLeft (String.length prefix) id else id

        shortPath =
            relPath s.ws.id

        allDeps =
            depsOf ctx.index s

        siblingDeps =
            List.filter (\d -> Dict.member d descendantPhases) allDeps

        externalBlockers =
            List.filter (\d -> not (Dict.member d descendantPhases)) s.blockedOn

        hasUnresolved =
            List.any (\d -> List.member d s.blockedOn) siblingDeps || not (List.isEmpty externalBlockers)

        isDepDone dep =
            (Dict.get dep ctx.index.notes |> Maybe.map .status) == Just "DONE"
                || Dict.get dep descendantPhases == Just "done"

        depChip dep =
            let
                unresolved = List.member dep s.blockedOn
            in
            if Dict.member dep descendantPhases then
                let
                    depDone = not unresolved && isDepDone dep
                in
                a
                    [ classList [ ( "rollup-dep mono", True ), ( "waiting", unresolved ), ( "done", depDone ) ]
                    , href (Api.wsHref dep)
                    , title
                        (if unresolved then
                            "Blocked by " ++ dep
                         else if depDone then
                            "After " ++ dep ++ " (done)"
                         else
                            "After " ++ dep
                        )
                    ]
                    [ Ui.icon
                        (if unresolved then
                            Icon.clock
                         else if depDone then
                            Icon.check
                         else
                            Icon.arrowRight
                        )
                    , text (relPath dep)
                    ]
            else
                a
                    [ class "rollup-dep waiting mono"
                    , href (Api.readHref dep)
                    , title ("Blocked on " ++ dep)
                    ]
                    [ Ui.icon Icon.ban
                    , text (relPath dep)
                    ]

        -- Only include declared blockedBy for sibling workstreams, plus live external blockers.
        shownDeps =
            siblingDeps ++ externalBlockers

        needsYou =
            not (List.isEmpty s.ws.waitingOn) || s.openQuestions > 0 || s.prompts > 0

        otherBlockers =
            List.filter (\bid -> not (List.member bid s.ws.waitingOn)) s.blockedOn

        activityPills =
            if needsYou || not (List.isEmpty otherBlockers) then
                []
            else if List.any (\a -> a.state == "RUNNING") s.agents then
                [ Ui.pill Ui.Blue [] [ Ui.liveDot Ui.Blue True, text "Running" ] ]
            else if List.any (\a -> a.state == "PAUSED") s.agents then
                [ Ui.pill Ui.Yellow [] [ text "Paused" ] ]
            else
                []

        statusPills =
            [ Ui.phasePill s.ws.phase ]
                ++ (if needsYou then [ Ui.pill Ui.Orange [] [ Ui.icon Icon.inbox, text "Needs you" ] ] else [])
                ++ (if not (List.isEmpty otherBlockers) then
                        [ Ui.pill Ui.Red [ title ("Blocked on " ++ String.join ", " otherBlockers) ] [ Ui.icon Icon.ban, text "Blocked" ] ]
                    else
                        []
                   )
                ++ activityPills

        showTitle =
            s.ws.title /= "" && String.toLower s.ws.title /= String.toLower shortPath

        isLinked =
            not (List.isEmpty s.scopeLinks)

        edgeKinds =
            [ "blockedBy", "context" ]
                |> List.filter (\k -> List.any (\l -> l.kind == k) s.scopeLinks)

        describeLink : ScopeLink -> String
        describeLink l =
            if l.kind == "blockedBy" then
                l.source ++ " is blocked by " ++ l.target
            else
                l.source ++ " draws context from " ++ l.target

        edgePill kind =
            let
                matching =
                    List.filter (\l -> l.kind == kind) s.scopeLinks

                tip =
                    matching |> List.map describeLink |> String.join "; "

                ( cls, icon ) =
                    if kind == "blockedBy" then
                        ( "rollup-edge rollup-edge-blocked mono", Icon.ban )
                    else
                        ( "rollup-edge rollup-edge-context mono", Icon.layers )
            in
            span [ class cls, title tip, attribute "data-edge" kind ]
                [ Ui.icon icon, text kind ]
    in
    Html.article
        ([ classList [ ( "rollup-row", True ), ( "is-completed", completed ), ( "is-linked", isLinked ) ]
         , attribute "data-ws" s.ws.id
         , attribute "data-scope-parent" scopePath
         ]
            ++ (if isLinked then [ attribute "data-linked" (String.join "," edgeKinds) ] else [])
        )
        [ div [ class "rollup-main" ]
            [ div [ class "rollup-id-line" ]
                ([ a [ class "rollup-path mono", href (Api.wsHref s.ws.id), title s.ws.id ]
                    [ text shortPath ]
                 , Ui.when (s.ws.repo /= "")
                    (span [ class "rollup-repo mono" ] [ text s.ws.repo ])
                 ]
                    ++ List.map edgePill edgeKinds
                )
            , Ui.when showTitle
                (div [ class "rollup-ws-title" ] [ text s.ws.title ])
            , Ui.when (not (List.isEmpty shownDeps))
                (div [ class "rollup-deps", attribute "data-deps" (String.join "," shownDeps) ]
                    (span [ class "rollup-deps-label" ] [ text (if hasUnresolved then "Blocked by" else "After") ]
                        :: List.map depChip shownDeps
                    )
                )
            ]
        , div [ class "rollup-side" ]
            [ div [ class "rollup-status" ] statusPills
            , Ui.when (not (List.isEmpty s.prs))
                (div [ class "rollup-prs chips" ] (List.map (rollupPr s.ws.repo) s.prs))
            ]
        ]


rollupPr : String -> Pull -> Html msg
rollupPr fallbackRepo pr =
    if pr.number > 0 && pr.url /= "" then
        let
            repo =
                (if pr.repo /= "" then pr.repo else fallbackRepo)
                    |> String.replace "github.com/" ""

            state =
                String.toUpper pr.state

            ( i, tone, label ) =
                if state == "MERGED" then
                    ( Icon.gitMerge, "merged", "merged" )
                else if state == "CLOSED" then
                    ( Icon.gitPullRequestClosed, "closed", "closed" )
                else if pr.draft then
                    ( Icon.gitPullRequestDraft, "draft", "draft" )
                else
                    ( Icon.gitPullRequest, "open", "open" )

            tip =
                String.join " · " (List.filter ((/=) "") [ repo ++ " #" ++ String.fromInt pr.number, label, pr.title ])
        in
        a
            [ class ("chip chip-" ++ tone ++ " rollup-pr")
            , href pr.url
            , target "_blank"
            , rel "noopener"
            , title tip
            ]
            [ Ui.icon i
            , span [ class "mono" ] [ text (repo ++ " #" ++ String.fromInt pr.number) ]
            , span [ class "rollup-pr-state" ] [ text label ]
            ]
    else
        Ui.prChip pr


folder : String -> Html msg
folder path =
    a [ class "branch-folder mono", href (Api.scopeHref path), title ("Explore " ++ path), attribute "aria-label" ("Explore " ++ path), attribute "data-scope" path ]
        [ Ui.icon Icon.folder, span [] [ text (Index.leaf path) ] ]


branch : Context -> Int -> String -> List ( String, Html Msg )
branch ctx level path =
    let
        index = ctx.index
        f = ctx.model.filters
        base = Index.focus f path
        notes = Index.under index path
        children = Index.children index path
        open = Set.member path f.expanded
        toggle = if open then Set.remove else Set.insert
        action = (if open then "Collapse " else "Expand ") ++ path
        cell ( kind, label ) =
            let
                total = count kind notes
                target = if kind == "READY" then { base | ready = True } else { base | kind = kind }
                name = label ++ " · " ++ path
            in
            if total == 0 then span [ class "branch-zero" ] [ text "–" ] else
                a [ class ("branch-count mono " ++ String.toLower kind), href (Index.href target), title name, attribute "aria-label" (name ++ ": " ++ String.fromInt total) ]
                    [ mark kind, text (String.fromInt total) ]
        latest =
            case List.head notes of
                Nothing -> Ui.none
                Just n ->
                    div [ class "latest" ]
                        [ NoteRef.read n.id [ title ("Read " ++ n.id) ] [ NoteRef.pair n.kind n.id, span [ class "note-preview scope-title" ] [ Prose.compact n.kind (n.answeredQuestion /= "") n.text ] ]
                        , Ui.timeAgo ctx.shared.clock n.updatedAt
                        ]
        nameCell =
            div [ class "branch-name", indent level ]
                [ button [ type_ "button", title action, attribute "aria-label" action, expanded open, onClick (Filter (\current -> { current | expanded = toggle path current.expanded })) ]
                    [ Ui.icon (if open then Icon.chevronDown else Icon.chevronRight) ]
                , folder path
                , a [ class "branch-total", title ("List all notes in " ++ path), attribute "aria-label" ("List " ++ Ui.plural (List.length notes) "note" ++ " in " ++ path), href (Index.href { base | flat = True }) ] [ text (String.fromInt (List.length notes)) ]
                ]
        line = div [ classList [ ( "branch-grid", True ), ( "open", open ), ( "nested", level > 0 ) ] ]
            (nameCell :: List.map cell columns ++ [ latest ])
        depth = if List.isEmpty children then level else level + 1
        own = Index.at index path |> Maybe.map (row ctx depth >> List.singleton) |> Maybe.withDefault []
    in
    if List.isEmpty children then own else
        ( "branch:" ++ path, line ) :: (if open then own ++ List.concatMap (branch ctx (level + 1)) children else [])


rows : Context -> List Note -> Html Msg
rows ctx notes =
    Keyed.node "div" [ class "notes-box" ] (List.map (row ctx 0) notes)


indent : Int -> Html.Attribute msg
indent level =
    style "padding-left" ("calc(var(--tree-slot, 0px) + min(" ++ String.fromInt (level * 18) ++ "px, 24%, 66px))")


row : Context -> Int -> Note -> ( String, Html Msg )
row ctx depth n =
    let
        nesting = if depth == 0 then [] else [ indent depth ]
        f = ctx.model.filters
        path = if Dict.member n.id ctx.index.paths then n.id else Index.parent n.id
        phase = ctx.model.scopes |> Maybe.andThen (Dict.get n.id) |> Maybe.map .phase |> Maybe.withDefault ""
        link id = NoteRef.link (Dict.get id ctx.index.notes |> Maybe.map .kind |> Maybe.withDefault "") id
        cue label links =
            if List.isEmpty links then Ui.none else div [ class "note-cue" ] (text label :: links)
        rich = f.scope /= "" || Index.listing f
    in
    ( "note:" ++ n.id
    , Html.article ([ class "notes-row", attribute "data-note" n.id ] ++ nesting ++ (if n.ready then [ attribute "data-ready" n.id ] else []))
        [ div [ class "grow" ]
            [ NoteRef.read n.id [ class "notes-read", title ("Read " ++ n.id) ]
                [ NoteRef.pair n.kind n.id
                , Index.preview ctx.index f.q n
                ]
            , if not rich then Ui.none else
                div []
                    [ cue "Waiting on" (List.map link n.blockedOn)
                    , cue "Blocks" (List.map link n.blocks)
                    , cue "Evidence" (List.map (NoteReader.evidence n) n.evidence)
                    ]
            ]
        , div [ class "notes-meta" ]
            [ Ui.when (n.kind == "DECISION") (NoteReader.author Ui.none n)
            , NoteView.status n
            , Ui.when (n.blocking && Needs.openQuestion n) (Ui.pill Ui.Red [] [ text "Blocking" ])
            , Ui.when n.workstream
                (a [ class "pill tone-blue", href (Api.wsHref n.id) ] [ Ui.icon Icon.factory, text (if phase == "" then "Workstream" else "Workstream · " ++ Ui.phaseLabel phase) ])
            , if n.ready then start ctx n else Ui.none
            , Ui.timeAgo ctx.shared.clock n.updatedAt
            , if path /= f.scope && n.id /= f.scope then folder path else Ui.none
            ]
        ]
    )


start : Context -> Note -> Html Msg
start ctx n =
    let
        f = ctx.model.filters
    in
    if n.id == f.scope && f.reviewed /= "" && Api.revisionKey n /= f.reviewed then
        span [ class "small", attribute "role" "alert" ]
            [ text "This brief changed after acceptance. ", a [ href (Api.readHref n.id) ] [ text "Review history" ] ]
    else
        case Dict.get n.id ctx.ready of
            Nothing -> Ui.none
            Just r ->
                if Api.revisionKey r /= Api.revisionKey n then Ui.none else startLink r


startLink : Ready -> Html msg
startLink r =
    a [ class "btn btn-sm", href (startHref r), attribute "data-start" r.id, title "open Home's composer, prefilled" ]
        [ Ui.icon Icon.play, text "Start…" ]


startHref : Ready -> String
startHref r =
    "/" ++ B.toQuery
        [ B.string "start" r.id
        , B.string "title" r.title
        , B.string "brief" r.brief
        , B.string "repos" (String.join "," r.repos)
        , B.string "base" "main"
        ]
