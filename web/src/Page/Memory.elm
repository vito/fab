module Page.Memory exposing (Field(..), Filters, Model, Msg, annotatedCard, card, follow, init, reload, update, view)

{-| Memory: questions, tasks, owner decisions and agents' readings, filtered by scope or
label, kind and status; a note's history; the brief agents get.
-}

import Images
import Api exposing (Note)
import Delete
import Discuss
import Html exposing (Html, a, button, details, div, h1, input, option, pre, select, span, summary, text)
import Html.Attributes exposing (attribute, class, classList, href, id, placeholder, rel, selected, target, title, type_, value)
import Html.Events exposing (onClick, onInput)
import Html.Keyed as Keyed
import Icon
import Json.Decode as Json
import Needs
import Shared exposing (Shared)
import Ui exposing (Tone(..))
import Url.Builder as B
import When


type alias Filters =
    { scope : String
    , label : String
    , kind : String
    , status : String
    , note : String
    }


type alias Model =
    { filters : Filters
    , notes : Maybe (List Note)
    , scopes : List Api.Scope
    , history : Maybe Api.NoteHistory
    , brief : String
    , error : String
    , cards : Needs.Model
    , delete : Delete.Model
    }


type Msg
    = GotNotes (Result Api.Error (List Note))
    | GotScopes (Result Api.Error (List Api.Scope))
    | GotHistory (Result Api.Error Api.NoteHistory)
    | GotBrief (Result Api.Error String)
    | SetScope String
    | SetLabel String
    | SetKind String
    | SetStatus String
    | Select String
    | OpenDelete String String
    | NeedsMsg Needs.Msg
    | DeleteMsg Delete.Msg


init : Shared -> Filters -> ( Model, Cmd Msg )
init _ f =
    let
        model =
            { filters = f, notes = Nothing, scopes = [], history = Nothing, brief = "", error = "", cards = Needs.init, delete = Delete.init }
    in
    ( model, Cmd.batch [ reload model, Api.getScopes GotScopes ] )


{-| what a view is of: a scope (a path; its subtree), else a label.
-}
subject : Filters -> ( String, String )
subject f =
    if String.trim f.label /= "" then
        ( "label", String.trim f.label )

    else
        ( "scope", trimSlashes (String.trim f.scope) )


trimSlashes : String -> String
trimSlashes s =
    if String.startsWith "/" s then
        trimSlashes (String.dropLeft 1 s)

    else if String.endsWith "/" s then
        trimSlashes (String.dropRight 1 s)

    else
        s


reload : Model -> Cmd Msg
reload model =
    let
        f =
            model.filters

        ( k, v ) =
            subject f
    in
    Cmd.batch
        [ Api.getNotes [ ( k, v ), ( "kind", f.kind ), ( "status", f.status ) ] GotNotes
        , Api.getBrief [ ( k, v ) ] GotBrief
        , if f.note == "" then
            Cmd.none

          else
            Api.getNote f.note GotHistory
        ]


{-| follow shows the view the URL names: a link to another Memory view
from within the page changes only the URL.
-}
follow : Filters -> Model -> ( Model, Cmd Msg )
follow f model =
    if f == model.filters then
        ( model, Cmd.none )

    else
        let
            m =
                { model | filters = f, delete = Delete.dismiss model.delete, history = if f.note == model.filters.note then model.history else Nothing }
        in
        ( m, reload m )


href_ : Filters -> String
href_ f =
    Api.memoryHref [ ( "scope", f.scope ), ( "label", f.label ), ( "kind", f.kind ), ( "status", f.status ), ( "note", f.note ) ]


refilter : Shared -> Filters -> Model -> ( Model, Cmd Msg )
refilter shared f model =
    let
        m =
            { model | filters = f, history = if f.note == "" then Nothing else model.history }
    in
    ( m, Cmd.batch [ Ui.replace shared.key (href_ f), reload m ] )


update : Shared -> Msg -> Model -> ( Model, Cmd Msg )
update shared msg model =
    let
        f =
            model.filters
    in
    case msg of
        GotNotes (Ok ns) ->
            ( { model | notes = Just ns, error = "" }, Cmd.none )

        GotNotes (Err e) ->
            ( { model | error = e.message }, Cmd.none )

        GotScopes (Ok ss) ->
            ( { model | scopes = ss }, Cmd.none )

        GotScopes (Err _) ->
            ( model, Cmd.none )

        GotHistory (Ok h) ->
            ( { model | history = Just h }, Cmd.none )

        GotHistory (Err e) ->
            if e.status == 404 then
                refilter shared { f | note = "" } model

            else
                ( model, Cmd.none )

        GotBrief r ->
            ( { model | brief = Result.withDefault "" (Result.mapError .message r |> resultOr) }, Cmd.none )

        SetScope s ->
            refilter shared { f | scope = s, label = if s == "" then f.label else "" } model

        SetLabel s ->
            refilter shared { f | label = s, scope = if s == "" then f.scope else "" } model

        SetKind s ->
            refilter shared { f | kind = s } model

        SetStatus s ->
            refilter shared { f | status = s } model

        Select nid ->
            refilter shared { f | note = if nid == f.note then "" else nid } { model | delete = Delete.dismiss model.delete }

        OpenDelete kind root ->
            let
                ( d, cmd ) =
                    Delete.open kind root model.delete
            in
            ( { model | delete = d }, Cmd.map DeleteMsg cmd )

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

                next =
                    { model | delete = d }
            in
            case out of
                Just (Delete.Gone _ root) ->
                    if f.note /= "" && (f.note == root || String.startsWith (root ++ "/") f.note) then
                        refilter shared { f | note = "" } next

                    else
                        ( next, reload next )

                _ ->
                    ( next, Cmd.map DeleteMsg cmd )


resultOr : Result String String -> Result String String
resultOr r =
    case r of
        Err e ->
            Ok e

        ok ->
            ok



-- VIEW


column : Note -> String
column n =
    if n.status == "DROPPED" then
        "dropped"

    else if n.kind == "QUESTION" && (n.status == "OPEN" || n.status == "BLOCKED") then
        "needs"

    else if n.kind == "TASK" then
        "tasks"

    else if n.kind == "DECISION" then
        if n.by == "AGENT" then
            "reading"

        else
            "decisions"

    else
        "closed"


columns : List ( String, String, Icon.Icon )
columns =
    [ ( "needs", "Needs your answer", Icon.messageCircle )
    , ( "tasks", "Tasks", Icon.listTodo )
    , ( "decisions", "Owner decisions", Icon.lightbulb )
    , ( "reading", "Agents' reading", Icon.bot )
    ]


view : Shared -> Model -> { title : String, body : List (Html Msg) }
view shared model =
    let
        f =
            model.filters

        cols =
            if f.status == "DROPPED" then
                columns ++ [ ( "dropped", "Dropped", Icon.circleX ) ]

            else if List.any (\n -> column n == "closed") (Maybe.withDefault [] model.notes) then
                columns ++ [ ( "closed", "Closed questions", Icon.circleCheck ) ]

            else
                columns
    in
    { title = "Memory · fab"
    , body =
        [ div [ class (if model.history == Nothing then "solo" else "layout layout-wide-rail") ]
            [ div [ class "main" ]
                [ div [ class "page-head" ] [ h1 [ class "page-title" ] [ text "Memory" ] ]
                , filtersBar model
                , briefView f model.brief
                , Ui.when (model.error /= "") (Ui.errorBanner model.error)
                , case model.notes of
                    Nothing ->
                        Ui.loading

                    Just ns ->
                        div [ class "mem-board" ]
                            (List.map
                                (\( key, label, i ) ->
                                    let
                                        here =
                                            List.filter (\n -> column n == key) ns
                                    in
                                    div [ class "column", attribute "data-col" key ]
                                        [ div [ class "column-head" ] [ Ui.icon i, span [] [ text label ], span [ class "count" ] [ text (String.fromInt (List.length here)) ] ]
                                        , if List.isEmpty here then
                                            div [ class "column-none" ] [ text "None" ]

                                          else
                                            Keyed.node "div" [ class "column-cards" ] (List.map (\n -> ( n.id, noteCard shared model n )) here)
                                        ]
                                )
                                cols
                            )
                ]
            , case model.history of
                Just h ->
                    Html.aside [ class "rail" ] [ historyView shared h ]

                Nothing ->
                    Ui.none
            ]
        , Html.map DeleteMsg (Delete.view model.delete)
        ]
    }


{-| briefView is the brief agents in this view's scope get, folded.
-}
briefView : Filters -> String -> Html Msg
briefView f brief =
    let
        ( k, v ) =
            subject f

        url =
            "/v1/brief" ++ B.toQuery [ B.string k v ]
    in
    details [ class "brief-fold" ]
        [ summary []
            [ Ui.icon Icon.scrollText
            , text "The brief agents here get"
            , span [ class "faint" ] [ text ("~" ++ String.fromInt (String.length brief // 4) ++ " tokens") ]
            ]
        , div [ class "hint" ] [ a [ class "mono", href url, target "_blank", rel "noopener" ] [ text url ] ]
        , pre [ class "code brief" ] [ text brief ]
        ]


filtersBar : Model -> Html Msg
filtersBar model =
    let
        f =
            model.filters
    in
    div [ class "filters" ]
        [ Html.label [ class "filter grow" ]
            [ Ui.icon Icon.folderTree
            , input [ class "input-bare", placeholder "Scope, e.g. fab/intake (empty: everything)", value f.scope, onInput SetScope, attribute "list" "mem-scopes", attribute "aria-label" "scope" ] []
            ]
        , Html.datalist [ id "mem-scopes" ] (List.map (\s -> option [ value s.path ] [ text s.title ]) model.scopes)
        , Html.label [ class "filter" ]
            [ Ui.icon Icon.search
            , input [ class "input-bare", placeholder "or a label: repo:vito/fab", value f.label, onInput SetLabel, attribute "aria-label" "label" ] []
            ]
        , div [ class "segmented", attribute "role" "group", attribute "aria-label" "kind" ]
            (List.map
                (\( k, l ) -> button [ type_ "button", classList [ ( "on", f.kind == k ) ], onClick (SetKind k) ] [ text l ])
                [ ( "", "Any" ), ( "QUESTION", "Questions" ), ( "DECISION", "Decisions" ), ( "TASK", "Tasks" ) ]
            )
        , select [ class "select", onInput SetStatus, attribute "aria-label" "status" ]
            (List.map (\( v, l ) -> option [ value v, selected (f.status == v) ] [ text l ])
                [ ( "", "All except dropped" ), ( "OPEN", "Stored: open" ), ( "DONE", "Stored: done" ), ( "DROPPED", "Dropped" ) ]
            )
        ]


type Field
    = Path
    | Content
    | Kind
    | Author
    | Revision


badges : (Field -> Html msg) -> Note -> List (Html msg)
badges annotate n =
    List.filter ((/=) Ui.none)
        [ Ui.pill Muted [] [ text (String.toLower n.kind), annotate Kind ]
        , if n.by == "USER" then
            Ui.pill Orange [] [ Ui.icon Icon.user, text "you", annotate Author ]
          else
            Ui.pill Purple [] [ Ui.icon Icon.bot, text "agent", annotate Author ]
        , if n.status /= "OPEN" && (n.kind /= "DECISION" || n.status == "DROPPED") then Ui.pill (if n.status == "DONE" then Green else Muted) [] [ text (String.toLower n.status) ] else Ui.none
        , if n.blocked then Ui.pill Red [ title ("blocked on " ++ String.join ", " n.blockedOn) ] [ Ui.icon Icon.ban, text "blocked" ] else Ui.none
        , if n.blocking && n.status == "OPEN" then Ui.pill Red [] [ text "blocking" ] else Ui.none
        , if n.workstream then a [ class "pill tone-blue", href (Api.wsHref n.id) ] [ Ui.icon Icon.factory, text "workstream" ] else Ui.none
        ]


noteCard : Shared -> Model -> Note -> Html Msg
noteCard shared model n =
    if column n == "needs" then
        div [ class "selectable", classList [ ( "selected", n.id == model.filters.note ) ], onClickSelf n.id ]
            [ Html.map NeedsMsg (Needs.viewNoteCard shared.clock model.cards n) ]

    else
        card n [ classList [ ( "selected", n.id == model.filters.note ) ], onClick (Select n.id) ] evidence (span [ class "faint" ] [ text (revision shared.clock.now n) ])


revision : Int -> Note -> String
revision now n =
    "rev " ++ String.fromInt n.rev ++ " · " ++ When.ago now n.updatedAt


card : Note -> List (Html.Attribute msg) -> (String -> Html msg) -> Html msg -> Html msg
card =
    annotatedCard (always Ui.none)


annotatedCard : (Field -> Html msg) -> Note -> List (Html.Attribute msg) -> (String -> Html msg) -> Html msg -> Html msg
annotatedCard annotate n attrs proof foot =
    div (class "note-card" :: attribute "data-note" n.id :: attrs)
        [ div [ class "note-card-id mono" ] [ text n.id, annotate Path ]
        , Ui.when (n.answeredQuestion /= "")
            (div [ class "note-card-question" ] [ Ui.icon Icon.circleQuestionMark, span [] [ text n.answeredQuestion ] ])
        , div [ class "note-card-text" ] [ text n.text, annotate Content ]
        , Images.gallery n.images
        , div [ class "tags note-badges" ] (badges annotate n)
        , Ui.when (n.evidence /= []) (div [ class "evidence" ] (Ui.icon Icon.check :: List.intersperse (text ", ") (List.map proof n.evidence)))
        , Ui.when (n.labels /= []) (div [ class "tags" ] (List.map (\l -> span [ class "label" ] [ text l ]) n.labels))
        , div [ class "note-card-foot" ] [ foot, annotate Revision ]
        ]


onClickSelf : String -> Html.Attribute Msg
onClickSelf nid =
    Html.Events.on "click"
        (Json.field "target" (Json.field "tagName" Json.string)
            |> Json.andThen
                (\tag ->
                    if List.member tag [ "BUTTON", "INPUT", "A", "TEXTAREA", "svg", "path" ] then
                        Json.fail "a control"

                    else
                        Json.succeed (Select nid)
                )
        )


{-| evidence links: a URL, an owner/repo#N pull request, or text (a
commit, a check, a span).
-}
evidence : String -> Html msg
evidence ev =
    if String.startsWith "http://" ev || String.startsWith "https://" ev then
        a [ href ev, target "_blank", rel "noopener" ] [ text (String.replace "https://" "" ev |> String.replace "http://" "") ]

    else
        case String.split "#" ev of
            [ repo, num ] ->
                if String.contains "/" repo && String.toInt num /= Nothing then
                    a [ href ("https://github.com/" ++ repo ++ "/pull/" ++ num), target "_blank", rel "noopener" ] [ text ev ]

                else
                    Ui.mono ev

            _ ->
                Ui.mono ev


historyView : Shared -> Api.NoteHistory -> Html Msg
historyView shared h =
    Ui.section
        { icon = Icon.history
        , title = "History"
        , count = Just (List.length h.history)
        , aside =
            [ Discuss.past h.note.id
            , Discuss.link "note" h.note.id
            , button [ type_ "button", class "link-btn", onClick (Select h.note.id), title "close" ] [ Ui.icon Icon.x ]
            ]
        }
        [ div [ class "card history" ]
            [ div [ class "history-head" ]
                [ span [ class "mono" ] [ text h.note.id ]
                , span [ class "grow" ] []
                , if h.note.workstream then
                    button [ type_ "button", class "link-btn danger", onClick (OpenDelete "workstream" h.note.id), title "a workstream's TASK goes with its workstream" ] [ Ui.icon Icon.trash2, text "workstream…" ]

                  else
                    button [ type_ "button", class "link-btn danger", onClick (OpenDelete "note" h.note.id), attribute "data-delete" ("note:" ++ h.note.id) ] [ Ui.icon Icon.trash2, text "delete…" ]
                ]
            , div [ class "revs" ]
                (List.map
                    (\r ->
                        div [ class "rev" ]
                            [ div [ class "rev-head" ]
                                [ span [ class "rev-n" ] [ text ("rev " ++ String.fromInt r.rev) ]
                                , Ui.pill Muted [] [ text (String.toLower r.kind ++ " · " ++ String.toLower r.status) ]
                                , span [ class "faint" ] [ text (if r.by == "USER" then "you" else "an agent") ]
                                , span [ class "grow" ] []
                                , Ui.timeAgo shared.clock r.updatedAt
                                ]
                            , div [ class "prose" ] [ text r.text ]
                            , Images.gallery r.images
                            , Ui.when (r.options /= [])
                                (div [ class "faint" ]
                                    [ text ("options: " ++ String.join " · " r.options ++ (if r.recommended == "" then "" else " · recommends " ++ r.recommended)) ]
                                )
                            , Ui.when (r.evidence /= []) (div [ class "evidence" ] (Ui.icon Icon.check :: List.intersperse (text ", ") (List.map evidence r.evidence)))
                            , Ui.when (r.labels /= []) (div [ class "tags" ] (List.map (\l -> span [ class "label" ] [ text l ]) r.labels))
                            ]
                    )
                    (List.reverse h.history)
                )
            ]
        ]
