module Page.Scopes exposing (Model, Msg, follow, init, reload, update, view)

{-| Scopes: the tree of paths (workstreams, notes, namespaces) with what
waits in each subtree, and the selected scope's needs, ready work, and brief.
-}

import Api exposing (Need, Ready, Scope)
import Delete
import Discuss
import Html exposing (Html, a, b, button, details, div, h1, pre, span, summary, text)
import Html.Attributes exposing (attribute, class, classList, href, style, title, type_)
import Html.Events exposing (onClick)
import Html.Keyed as Keyed
import Icon
import Page.Findings as Findings
import Json.Decode as Json
import Needs
import Set exposing (Set)
import Shared exposing (Shared)
import Ui exposing (Tone(..))
import Url.Builder as B


type alias Model =
    { selected : String
    , reviewed : String
    , scopes : Maybe (List Scope)
    , needs : List Need
    , ready : List Ready
    , brief : String
    , error : String
    , collapsed : Set String
    , cards : Needs.Model
    , move : Maybe { path : String, saving : Bool, error : String }
    , delete : Delete.Model
    }


type Msg
    = Loaded String Msg
    | GotScopes (Result Api.Error (List Scope))
    | GotNeeds (Result Api.Error (List Need))
    | GotReady (Result Api.Error (List Ready))
    | GotBrief (Result Api.Error String)
    | Select String
    | Toggle String
    | OpenMove
    | CancelMove
    | EditPath String
    | Move
    | Moved String (Result Api.Error String)
    | OpenDelete String
    | NeedsMsg Needs.Msg
    | DeleteMsg Delete.Msg


init : Shared -> String -> String -> ( Model, Cmd Msg )
init _ sel reviewed =
    let
        model =
            { selected = sel, reviewed = reviewed, scopes = Nothing, needs = [], ready = [], brief = "", error = "", collapsed = Set.empty, cards = Needs.init, delete = Delete.init, move = Nothing }
    in
    ( model, reload model )


{-| follow selects the scope the URL names: a link to another scope within
the page (a breadcrumb, a card's scope) changes only the URL.
-}
follow : String -> String -> Model -> ( Model, Cmd Msg )
follow sel reviewed model =
    if sel == model.selected && reviewed == model.reviewed then
        ( model, Cmd.none )

    else
        let
            m =
                { model | selected = sel, reviewed = reviewed, ready = [], move = Nothing, delete = Delete.dismiss model.delete, cards = Needs.dismissAbandon model.cards }
        in
        ( m, reload m )


reload : Model -> Cmd Msg
reload model =
    Cmd.batch
        [ Api.getScopes GotScopes
        , Api.getNeeds model.selected GotNeeds
        , Api.getReady model.selected GotReady
        , Api.getBrief [ ( "scope", model.selected ) ] GotBrief
        ]
        |> Cmd.map (Loaded model.selected)


update : Shared -> Msg -> Model -> ( Model, Cmd Msg )
update shared msg model =
    case msg of
        Loaded selection response ->
            -- A live reload can see the move before our POST returns.
            if selection /= model.selected || Maybe.map .saving model.move == Just True then
                ( model, Cmd.none )

            else
                update shared response model

        GotScopes (Ok ss) ->
            -- A scope deleted or moved elsewhere: select what is left above it.
            if model.selected /= "" && not (List.any (\s -> s.path == model.selected) ss) then
                let
                    up =
                        nearest ss model.selected
                in
                ( { model | scopes = Just ss, selected = up, move = Nothing }, Cmd.batch [ Ui.replace shared.key (Api.scopeHref up), reload { model | selected = up } ] )

            else
                ( { model | scopes = Just ss, error = "" }, Cmd.none )

        GotScopes (Err e) ->
            ( { model | error = e.message }, Cmd.none )

        GotNeeds (Ok ns) ->
            ( { model | needs = ns, cards = Needs.sync ns model.cards }, Cmd.none )

        GotNeeds (Err _) ->
            ( model, Cmd.none )

        GotReady (Ok r) ->
            ( { model | ready = r }, Cmd.none )

        GotReady (Err _) ->
            ( model, Cmd.none )

        GotBrief (Ok t) ->
            ( { model | brief = t }, Cmd.none )

        GotBrief (Err e) ->
            ( { model | brief = e.message }, Cmd.none )

        Select path ->
            if path == model.selected then
                ( { model | move = Nothing, delete = Delete.dismiss model.delete, cards = Needs.dismissAbandon model.cards }, reload model )

            else
                let
                    m =
                        { model | selected = path, reviewed = "", ready = [], move = Nothing, delete = Delete.dismiss model.delete, cards = Needs.dismissAbandon model.cards }
                in
                ( m, Cmd.batch [ Ui.replace shared.key (Api.scopeHref path), reload m ] )

        Toggle path ->
            ( { model
                | collapsed =
                    if Set.member path model.collapsed then
                        Set.remove path model.collapsed

                    else
                        Set.insert path model.collapsed
              }
            , Cmd.none
            )

        OpenMove ->
            ( { model | move = Just { path = model.selected, saving = False, error = "" } }, Cmd.none )

        CancelMove ->
            ( { model | move = Nothing }, Cmd.none )

        EditPath path ->
            ( { model | move = Maybe.map (\m -> { m | path = path, error = "" }) model.move }, Cmd.none )

        Move ->
            case model.move of
                Just m ->
                    if m.saving || String.trim m.path == "" || String.trim m.path == model.selected then
                        ( model, Cmd.none )

                    else
                        ( { model | move = Just { m | saving = True, error = "" } }
                        , Api.moveScope model.selected (String.trim m.path) (Moved model.selected)
                        )

                Nothing ->
                    ( model, Cmd.none )

        Moved from result ->
            if from /= model.selected then
                ( model, reload model )

            else
                case result of
                    Ok path ->
                        update shared (Select path) { model | collapsed = Set.filter (\p -> not (String.startsWith (p ++ "/") path)) model.collapsed, scopes = Nothing }

                    Err e ->
                        ( { model | move = Maybe.map (\m -> { m | saving = False, error = e.message }) model.move }, Cmd.none )

        OpenDelete root ->
            if root /= model.selected then
                ( model, Cmd.none )

            else
                Delete.open "scope" root model.delete
                    |> Tuple.mapBoth (\d -> { model | delete = d }) (Cmd.map DeleteMsg)

        NeedsMsg m ->
            let
                ( cards, cmd, outs ) =
                    Needs.update m model.cards
            in
            List.foldl
                (\out ( mm, c ) ->
                    case out of
                        Needs.Reload ->
                            ( mm, Cmd.batch [ c, reload mm ] )

                        Needs.ShowAgent ws h ->
                            ( mm, Cmd.batch [ c, Ui.navigate shared.key (Api.wsHref ws ++ "?agent=" ++ h) ] )

                        Needs.Delete kind root ->
                            let
                                ( d, dc ) =
                                    Delete.open kind root mm.delete
                            in
                            ( { mm | delete = d }, Cmd.batch [ c, Cmd.map DeleteMsg dc ] )
                )
                ( { model | cards = cards }, Cmd.map NeedsMsg cmd )
                outs

        DeleteMsg m ->
            let
                ( d, cmd, out ) =
                    Delete.update m model.delete
            in
            ( { model | delete = d }, if out == Nothing then Cmd.map DeleteMsg cmd else reload model )


nearest : List Scope -> String -> String
nearest ss path =
    if path == "" || List.any (\s -> s.path == path) ss then
        path

    else
        nearest ss (String.split "/" path |> List.reverse |> List.drop 1 |> List.reverse |> String.join "/")



-- VIEW


view : Shared -> Model -> { title : String, body : List (Html Msg) }
view shared model =
    { title = "Scopes · fab"
    , body =
        [ div [ class "layout layout-wide-rail", Needs.background model.delete model.cards ]
            [ div [ class "main" ]
                [ div [ class "page-head" ] [ h1 [ class "page-title" ] [ text "Scopes" ] ]
                , Ui.when (model.error /= "") (Ui.errorBanner model.error)
                , case model.scopes of
                    Nothing ->
                        Ui.loading

                    Just ss ->
                        tree model ss
                ]
            , Html.aside [ class "rail" ] (rail shared model)
            ]
        , Html.map NeedsMsg (Needs.dialog model.cards)
        , Html.map DeleteMsg (Delete.view model.delete)
        ]
    }


hasChildren : List Scope -> String -> Bool
hasChildren ss path =
    List.any (\s -> String.startsWith (path ++ "/") s.path) ss


hidden : Set String -> String -> Bool
hidden collapsed path =
    Set.toList collapsed |> List.any (\c -> String.startsWith (c ++ "/") path)


tree : Model -> List Scope -> Html Msg
tree model ss =
    Keyed.node "div"
        [ class "tree card" ]
        (( "", rootRow model )
            :: (if List.isEmpty ss then
                    [ ( "empty", Ui.empty Icon.folderTree "No notes or workstreams yet." ) ]

                else
                    List.filter (\s -> not (hidden model.collapsed s.path)) ss
                        |> List.map (\s -> ( s.path, node model ss s ))
               )
        )


rootRow : Model -> Html Msg
rootRow model =
    a [ class "node", classList [ ( "selected", model.selected == "" ) ], href "/scopes", Html.Events.preventDefaultOn "click" (Json.succeed ( Select "", True )) ]
        [ span [ class "node-name" ] [ span [ class "node-icon tone-muted" ] [ Ui.icon Icon.layers ], b [] [ text "Everything" ] ] ]


node : Model -> List Scope -> Scope -> Html Msg
node model ss s =
    let
        seg =
            String.split "/" s.path |> List.reverse |> List.head |> Maybe.withDefault s.path

        kids =
            hasChildren ss s.path

        isCollapsed =
            Set.member s.path model.collapsed

        droppedResult =
            s.kind == "RESULT" && s.status == "DROPPED"

        ( i, tone ) =
            if s.phase /= "" then
                ( Ui.phaseIcon s.phase, "tone-blue" )

            else if droppedResult then
                ( Icon.circleX, "tone-muted" )

            else
                case s.kind of
                    "TASK" ->
                        if s.status == "DONE" then
                            ( Icon.circleCheck, "tone-green" )

                        else
                            ( Icon.listTodo, "tone-blue" )

                    "QUESTION" ->
                        ( Icon.circleQuestionMark, if s.status == "OPEN" then "tone-orange" else "tone-muted" )

                    "RESULT" ->
                        ( Icon.fileText, "tone-cyan" )

                    "DECISION" ->
                        ( Icon.lightbulb, "tone-purple" )

                    _ ->
                        ( if isCollapsed then Icon.folder else Icon.folderOpen, "tone-muted" )
    in
    div [ class "node-wrap", style "padding-left" ("min(" ++ String.fromInt (s.depth * 18) ++ "px, 16vw)") ]
        [ if kids then
            button [ type_ "button", class "node-toggle", onClick (Toggle s.path), Html.Attributes.attribute "aria-label" "toggle" ]
                [ Ui.icon (if isCollapsed then Icon.chevronRight else Icon.chevronDown) ]

          else
            span [ class "node-toggle" ] []
        , a
            [ class "node"
            , classList [ ( "selected", s.path == model.selected ), ( "namespace", s.kind == "" && s.phase == "" ) ]
            , href
                (if s.path == model.selected && model.reviewed /= "" then
                    "/scopes" ++ B.toQuery [ B.string "scope" s.path, B.string "reviewed" model.reviewed ]

                 else
                    Api.scopeHref s.path
                )
            , attribute "data-scope" s.path
            , Html.Events.preventDefaultOn "click" (Json.succeed ( Select s.path, True ))
            ]
            [ span [ class "node-name" ]
                [ span [ class "node-icon", class tone, title (if droppedResult then "result · dropped" else String.toLower s.kind) ] [ Ui.icon i ]
                , span [ class "node-seg" ] [ text seg ]
                , Ui.when (s.title /= "") (span [ class "node-title" ] [ text s.title ])
                ]
            , span [ class "node-badges" ]
                (List.filter ((/=) Ui.none)
                    [ if s.phase /= "" then Ui.phasePill s.phase else Ui.none
                    , if s.ready then Ui.pill Green [ title "ready to start" ] [ Ui.icon Icon.rocket, text "ready" ] else Ui.none
                    , if s.blocked then Ui.pill Red [] [ Ui.icon Icon.ban, text "blocked" ] else Ui.none
                    , if s.questions > 0 then
                        Ui.pill Orange [ title (Ui.plural s.questions "open question" ++ (if s.blocking > 0 then ", " ++ String.fromInt s.blocking ++ " blocking" else "")) ] [ Ui.icon Icon.messageCircle, text (String.fromInt s.questions) ]

                      else
                        Ui.none
                    , if s.tasks > 0 then
                        span [ class "node-count", title (Ui.plural s.tasks "open task" ++ (if s.blockedTasks > 0 then ", " ++ String.fromInt s.blockedTasks ++ " blocked" else "")) ] [ Ui.icon Icon.listTodo, text (String.fromInt s.tasks) ]

                      else
                        Ui.none
                    ]
                )
            ]
        , Ui.when (s.kind /= "")
            (a [ class "scope-reader", href (Api.readHref s.path), title ("Read note: " ++ s.path) ]
                [ text (if s.hasBody then "Full note" else "Note") ]
            )
        ]


rail : Shared -> Model -> List (Html Msg)
rail shared model =
    let
        s =
            model.scopes |> Maybe.andThen (List.filter (\x -> x.path == model.selected) >> List.head)
    in
    [ div [ class "scope-head card" ]
        [ div [ class "scope-path" ]
            [ if model.selected == "" then text "Everything" else Ui.crumbs model.selected ]
        , case s of
            Just x ->
                div []
                    [ Ui.when (x.title /= "") (div [ class "scope-title" ] [ text x.title ])
                    , Ui.when (x.kind /= "")
                        (a [ class "scope-reader", href (Api.readHref x.path) ]
                            [ Ui.icon Icon.notebookPen, text (if x.hasBody then "Read full note" else "Title only · View note") ]
                        )
                    ]

            Nothing ->
                Ui.none
        , div [ class "scope-actions" ]
            (Findings.link model.selected ::
             (if model.selected == "" then
                [ a [ class "btn btn-ghost btn-sm", href (Api.memoryHref []) ] [ Ui.icon Icon.brain, text "All notes" ] ]

             else
                [ case s of
                    Just x ->
                        Ui.when (x.phase /= "") (a [ class "btn btn-sm", href (Api.wsHref model.selected) ] [ Ui.icon Icon.arrowRight, text "Workstream" ])

                    Nothing ->
                        Ui.none
                , a [ class "btn btn-ghost btn-sm", href (Api.memoryHref [ ( "scope", model.selected ) ]) ] [ Ui.icon Icon.brain, text "Notes" ]
                , Ui.when (s /= Nothing && model.selected /= "") (Discuss.past model.selected)
                , Ui.when (s /= Nothing) (Discuss.link "scope" model.selected)
                , span [ class "grow" ] []
                , Ui.when (model.move == Nothing) (Ui.btn "ghost" [ class "btn-sm", onClick OpenMove ] [ text "Move…" ])
                , Ui.btn "ghost" [ class "btn-sm btn-icon", onClick (OpenDelete model.selected), title "delete this scope: a preview first", attribute "data-delete" ("scope:" ++ model.selected) ] [ Ui.icon Icon.trash2 ]
                ]
            ))
        , case model.move of
            Nothing ->
                Ui.none

            Just m ->
                Html.form [ class "field", Html.Events.onSubmit Move ]
                    [ Html.label [ class "field-label", Html.Attributes.for "move-to" ] [ text "New full path" ]
                    , Html.input
                        [ Html.Attributes.id "move-to", class "input mono", Html.Attributes.value m.path
                        , Html.Attributes.disabled m.saving, Html.Events.onInput EditPath
                        ]
                        []
                    , Ui.moveHint
                    , div [ class "hint" ] [ text "Choose an unused destination. Answer open questions first and wait for workstreams to finish." ]
                    , Ui.when (m.error /= "") (Ui.errorBanner m.error)
                    , div [ class "scope-actions" ]
                        [ Ui.btn "primary" [ type_ "submit", Html.Attributes.disabled (m.saving || String.trim m.path == "" || String.trim m.path == model.selected) ] [ text (if m.saving then "Moving…" else "Move scope") ]
                        , Ui.btn "ghost" [ onClick CancelMove, Html.Attributes.disabled m.saving ] [ text "Cancel" ]
                        ]
                    ]
        ]
    , Ui.section { icon = Icon.inbox, title = "Needs you", count = if List.isEmpty model.needs then Nothing else Just (List.length model.needs), aside = [] }
        [ Html.map NeedsMsg (Needs.view shared.clock { showWs = True, emptyText = "Nothing needs you here." } model.needs model.cards) ]
    , Ui.when (not (List.isEmpty model.ready))
        (Ui.section { icon = Icon.rocket, title = "Ready", count = Just (List.length model.ready), aside = [] }
            [ div [ class "list" ]
                (List.map
                    (\r ->
                        div [ class "list-item ready-line", attribute "data-ready" r.id ]
                            [ span [ class "note-line-text" ]
                                [ a [ class "ellipsis", href (Api.readHref r.id) ] [ text r.title ]
                                , span [ class "mono faint" ] [ text r.id ]
                                ]
                            , if r.id == model.selected && model.reviewed /= "" && Api.revisionKey r /= model.reviewed then
                                span [ class "small", attribute "role" "alert" ]
                                    [ text "This brief changed after acceptance. "
                                    , a [ href (Api.readHref r.id) ] [ text "Review history" ]
                                    ]

                              else
                                a [ class "btn btn-sm", href (startHref r), attribute "data-start" r.id, title "open Home's composer, prefilled" ] [ Ui.icon Icon.play, text "Start…" ]
                            ]
                    )
                    model.ready
                )
            ]
        )
    , details [ class "section more" ]
        [ summary [ class "section-head" ]
            [ span [ class "section-title" ] [ Ui.icon Icon.scrollText, text "Scope context" ]
            , span [ class "section-aside" ] [ text ("~" ++ String.fromInt (String.length model.brief // 4) ++ " tokens") ]
            ]
        , div [ class "hint" ] [ text "What an agent here gets from brief()." ]
        , pre [ class "code brief" ] [ text model.brief ]
        ]
    ]


{-| startHref is Home with the composer prefilled for a ready TASK.
-}
startHref : Ready -> String
startHref r =
    "/"
        ++ B.toQuery
            [ B.string "start" r.id
            , B.string "title" r.title
            , B.string "brief" r.brief
            , B.string "repos" (String.join "," r.repos)
            , B.string "base" "main"
            ]
