module Page.Notes exposing (Model, Msg, follow, init, openDelete, reload, scopeHref, update, view)

import Api exposing (Need, Note, Ready, Scope)
import Delete
import Dict exposing (Dict)
import Discuss
import Html exposing (Html, a, button, div, h1, input, option, pre, select, span, text)
import Html.Attributes as Attr exposing (attribute, class, classList, href, style, title, type_, value)
import Html.Events exposing (onClick, onInput)
import Html.Keyed as Keyed
import Icon
import Needs
import NoteIndex as Index exposing (Filters, Index)
import NoteReader
import NoteRef
import NoteView
import Page.Findings as Findings
import Prose
import Set
import Shared exposing (Shared)
import Ui
import Url.Builder as B


type Panel
    = Brief
    | Manage
    | Inbox


type alias Model =
    { filters : Filters
    , index : Maybe Index
    , scopes : Maybe (Dict String Scope)
    , needs : List Need
    , ready : List Ready
    , brief : String
    , error : String
    , generation : Int
    , panel : Maybe Panel
    , cards : Needs.Model
    , move : Maybe { path : String, saving : Bool, error : String }
    , delete : Delete.Model
    }


type Msg
    = Loaded Int Msg
    | GotNotes (Result Api.Error (List Note))
    | GotScopes (Result Api.Error (List Scope))
    | GotNeeds (Result Api.Error (List Need))
    | GotReady (Result Api.Error (List Ready))
    | GotBrief (Result Api.Error String)
    | Filter (Filters -> Filters)
    | Toggle Panel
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
        { filters = f, index = Nothing, scopes = Nothing, needs = [], ready = [], brief = ""
        , error = "", generation = 0, panel = Nothing, cards = Needs.init, delete = Delete.init, move = Nothing
        }


follow : Filters -> Model -> ( Model, Cmd Msg )
follow f model =
    if model.filters.scope /= f.scope then
        reload
            { model | filters = f, ready = [], needs = [], brief = "", panel = Nothing, move = Nothing
            , delete = Delete.dismiss model.delete, cards = Needs.dismissAbandon model.cards
            }
    else if f /= model.filters then
        ( { model | filters = f, panel = Nothing }, Cmd.none )
    else
        ( model, Cmd.none )


getBrief : String -> Cmd Msg
getBrief path =
    Api.getBrief [ ( "scope", path ) ] GotBrief


reload : Model -> ( Model, Cmd Msg )
reload model =
    let
        scope = model.filters.scope
        generation = model.generation + 1
    in
    ( { model | generation = generation, error = "" }
    , Cmd.batch
        [ Api.getNotes [] GotNotes
        , Api.getScopes GotScopes
        , Api.getNeeds scope GotNeeds
        , Api.getReady scope GotReady
        , if model.panel == Just Brief then getBrief scope else Cmd.none
        ]
        |> Cmd.map (Loaded generation)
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
        Loaded generation response ->
            -- A feed refresh can see the move before our POST returns.
            if generation /= model.generation || Maybe.map .saving model.move == Just True then
                ( model, Cmd.none )
            else
                update shared response model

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

        GotNeeds (Ok ns) ->
            ( { model | needs = ns, cards = Needs.sync ns model.cards }, Cmd.none )

        GotNeeds (Err e) ->
            ( { model | error = e.message }, Cmd.none )

        GotReady (Ok rs) ->
            ( { model | ready = rs }, Cmd.none )

        GotReady (Err e) ->
            ( { model | ready = [], error = e.message }, Cmd.none )

        GotBrief (Ok t) ->
            ( { model | brief = t }, Cmd.none )

        GotBrief (Err e) ->
            ( { model | brief = e.message }, Cmd.none )

        Filter apply ->
            -- A keystroke can arrive between navigation and the next
            -- paint. Change only its field, never restore the old scope.
            let
                f = apply model.filters
            in
            ( { model | filters = f, panel = Nothing }, Ui.replace shared.key (Index.href f) )

        Toggle panel ->
            if model.panel == Just panel then
                ( { model | panel = Nothing }, Cmd.none )
            else
                ( { model | panel = Just panel }
                , if panel == Brief then Cmd.map (Loaded model.generation) (getBrief path) else Cmd.none
                )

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
                reload model
            else
                case result of
                    Ok dest ->
                        ( { model | move = Nothing, panel = Nothing, index = Nothing, scopes = Nothing }
                        , Ui.replace shared.key (Api.scopeHref dest)
                        )

                    Err e ->
                        reload { model | move = Maybe.map (\m -> { m | saving = False, error = e.message }) model.move }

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
                        Needs.Reload -> add (reload next)
                        Needs.ShowAgent ws h -> add ( next, Ui.navigate shared.key (Api.wsHref ws ++ "?agent=" ++ h) )
                        Needs.Delete kind root -> add (update shared (OpenDelete kind root) next)
            in
            List.foldl handle ( { model | cards = cards }, Cmd.map NeedsMsg cmd ) outs

        DeleteMsg m ->
            let
                ( d, cmd, out ) = Delete.update m model.delete
                next = { model | delete = d }
            in
            if out == Nothing then ( next, Cmd.map DeleteMsg cmd ) else reload next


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
            , if gone then
                div [ class "notes-caption" ]
                    [ text "Scope not found. It may have moved or been deleted. "
                    , a [ href (Api.scopeHref (nearest path)) ] [ text "Go up" ]
                    ]
              else
                div []
                    [ panelView shared model scope
                    , if model.panel == Just Inbox then Ui.none else
                        case model.index of
                            Nothing -> Ui.loading
                            Just index -> collection shared model index
                    ]
            ]
        , Html.map NeedsMsg (Needs.dialog model.cards)
        , Html.map DeleteMsg (Delete.view model.delete)
        ]
    }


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
            Ui.btn "" [ title label, attribute "aria-label" label, expanded (model.panel == Just panel), onClick (Toggle panel) ] content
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
    case model.panel of
        Nothing -> Ui.none
        Just Brief ->
            div [ class "notes-panel" ]
                [ div [ class "hint" ] [ text "What an agent here gets from brief(), including inherited context." ]
                , pre [ class "code brief" ] [ text model.brief ]
                ]
        Just Inbox ->
            div [ class "notes-panel" ]
                [ Ui.btn "ghost" [ onClick (Toggle Inbox) ] [ Ui.icon Icon.arrowLeft, text "Back to notes" ]
                , Html.map NeedsMsg (Needs.view shared.clock True model.needs model.cards)
                , outsideReady model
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
        outside = List.filter (not << Index.inScope model.filters.scope << .id) model.ready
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
            a [ href (Index.href target), classList [ ( "on", target.kind == f.kind && target.ready == f.ready ) ], title label ] children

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
                , field "Stored state" f.status (\s current -> { current | status = s })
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
        ctx = { shared = shared, model = model, index = index, ready = List.map (\r -> ( r.id, r )) model.ready |> Dict.fromList }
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
        ordered =
            if f.ready then rank (List.map .id ctx.model.ready) hits
            else if f.kind == "QUESTION" then rank (List.filterMap question ctx.model.needs) hits
            else hits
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
        , if total == 0 then Ui.empty Icon.search "No matching notes." else rows ctx ordered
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
        , if List.isEmpty branches then Ui.none else
            div []
                [ caption "By scope"
                , Keyed.node "div" [ class "notes-box" ] (( "head", heading ) :: List.concatMap (branch ctx 0) branches)
                ]
        , if List.isEmpty local then Ui.none else
            div [] [ caption ("Notes here · " ++ String.fromInt (List.length local)), rows ctx local ]
        , Ui.when (List.isEmpty notes) (Ui.empty Icon.folderTree "No notes here. Check Filters for dropped notes.")
        ]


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
