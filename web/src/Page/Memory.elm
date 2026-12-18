module Page.Memory exposing (Field(..), Filters, Model, Msg, openDelete, reader, embedded, noteBody, evidence, annotatedCard, card, follow, init, reload, update, view)

{-| Memory: questions, tasks, results, owner decisions and agents' readings, filtered by scope or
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
import NoteRef
import NoteView
import Prose
import Related
import Needs
import Shared exposing (Shared)
import Ui exposing (Tone(..))
import Url.Builder as B


type alias Filters =
    { scope : String
    , label : String
    , kind : String
    , status : String
    }


type alias Model =
    { filters : Filters
    , notes : Maybe (List Note)
    , scopes : List Api.Scope
    , brief : String
    , error : String
    , cards : Needs.Model
    , delete : Delete.Model
    }


type Msg
    = GotNotes (Result Api.Error (List Note))
    | GotScopes (Result Api.Error (List Api.Scope))
    | GotBrief (Result Api.Error String)
    | SetScope String
    | SetLabel String
    | SetKind String
    | SetStatus String
    | OpenDelete String String
    | NeedsMsg Needs.Msg
    | DeleteMsg Delete.Msg


init : Shared -> Filters -> ( Model, Cmd Msg )
init _ f =
    let
        model =
            { filters = f, notes = Nothing, scopes = [], brief = "", error = "", cards = Needs.init, delete = Delete.init }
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
                { model | filters = f, delete = Delete.dismiss model.delete }
        in
        ( m, reload m )


href_ : Filters -> String
href_ f =
    Api.memoryHref [ ( "scope", f.scope ), ( "label", f.label ), ( "kind", f.kind ), ( "status", f.status ) ]


refilter : Shared -> Filters -> Model -> ( Model, Cmd Msg )
refilter shared f model =
    let
        m =
            { model | filters = f }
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
            ( { model | notes = Just ns, cards = Needs.syncNotes ns model.cards, error = "" }, Cmd.none )

        GotNotes (Err e) ->
            ( { model | error = e.message }, Cmd.none )

        GotScopes (Ok ss) ->
            ( { model | scopes = ss }, Cmd.none )

        GotScopes (Err _) ->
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
                Just (Delete.Gone _ _) ->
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

    else if Needs.openQuestion n then
        "needs"

    else if n.kind == "TASK" then
        "tasks"

    else if n.kind == "RESULT" then
        "results"

    else if n.kind == "DECISION" then
        if n.by == "AGENT" then
            "reading"

        else
            "decisions"

    else
        "closed"


columns : List ( String, String, Html msg )
columns =
    [ ( "needs", "Open questions", NoteRef.mark "QUESTION" )
    , ( "tasks", "Tasks", NoteRef.mark "TASK" )
    , ( "results", "Results", NoteRef.mark "RESULT" )
    , ( "decisions", "Owner decisions", NoteRef.mark "DECISION" )
    , ( "reading", "Agents' reading", NoteRef.mark "DECISION" )
    ]


view : Shared -> Model -> { title : String, body : List (Html Msg) }
view shared model =
    let
        f =
            model.filters

        cols =
            if f.status == "DROPPED" then
                columns ++ [ ( "dropped", "Dropped", Ui.icon Icon.circleX ) ]

            else if List.any (\n -> column n == "closed") (Maybe.withDefault [] model.notes) then
                columns ++ [ ( "closed", "Closed questions", Ui.icon Icon.circleCheck ) ]

            else
                columns
    in
    { title = "Memory · fab"
    , body =
        [ div [ class "solo" ]
            [ div [ class "main" ]
                [ div [ class "page-head" ] [ h1 [ class "page-title" ] [ text "Memory" ] ]
                , filtersBar model
                , briefView f model.brief
                , Ui.when (model.cards.answered /= []) (Html.map NeedsMsg (Needs.receipts model.cards))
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
                                        [ div [ class "column-head" ] [ i, span [] [ text label ], span [ class "count" ] [ text (String.fromInt (List.length here)) ] ]
                                        , if List.isEmpty here then
                                            div [ class "column-none" ] [ text "None" ]

                                          else
                                            Keyed.node "div" [ class "column-cards" ] (List.map (\n -> ( n.id, noteCard shared model n )) here)
                                        ]
                                )
                                (List.filter (\( key, _, _ ) ->
                                    if f.kind == "RESULT" then
                                        key == (if f.status == "DROPPED" then "dropped" else "results")
                                    else
                                        key /= "results" || List.any (\n -> column n == key) ns
                                ) cols)
                            )
                ]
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
            , text "Scope context · brief()"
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
        , Html.datalist [ id "mem-scopes" ] (List.map (\s -> option [ value s.path ] [ Prose.scopeTitle s ]) model.scopes)
        , Html.label [ class "filter" ]
            [ Ui.icon Icon.search
            , input [ class "input-bare", placeholder "or a label: repo:vito/fab", value f.label, onInput SetLabel, attribute "aria-label" "label" ] []
            ]
        , div [ class "segmented", attribute "role" "group", attribute "aria-label" "kind" ]
            (List.map
                (\( k, l ) -> button [ type_ "button", classList [ ( "on", f.kind == k ) ], onClick (SetKind k) ] [ text l ])
                [ ( "", "Any" ), ( "QUESTION", "Questions" ), ( "DECISION", "Decisions" ), ( "TASK", "Tasks" ), ( "RESULT", "Results" ) ]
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


badges : Bool -> (Field -> Html msg) -> Note -> List (Html msg)
badges editing annotate n =
    List.filter ((/=) Ui.none)
        [ if n.by == "USER" then
            Ui.pill Muted [] [ Ui.icon Icon.user, text "you", annotate Author ]
          else
            Ui.pill Muted [] [ Ui.icon Icon.bot, text "agent", annotate Author ]
        , NoteView.status n
        , Ui.when (n.kind == "QUESTION" && not (List.member n.status [ "OPEN", "DROPPED" ])) (Ui.pill Muted [] [ text (String.toLower n.status) ])
        , if n.blocking && n.status == "OPEN" then Ui.pill Red [] [ text "blocking" ] else Ui.none
        , if n.workstream then a ([ class "pill tone-blue", href (Api.wsHref n.id) ] ++ Related.protect editing) [ Ui.icon Icon.factory, text "workstream" ] else Ui.none
        ]


noteCard : Shared -> Model -> Note -> Html Msg
noteCard shared model n =
    if column n == "needs" then
        Html.map NeedsMsg (Needs.viewNoteCard shared.clock model.cards n)

    else
        card n [] (evidence n)
            (NoteRef.read n.id [ class "read-card", attribute "aria-label" ("Read " ++ n.kind ++ " " ++ n.id) ]
                [ span [ class "faint" ] [ text (NoteView.revision shared.clock.now n) ]
                , Ui.when (n.kind == "TASK" && not (Api.hasBody n.text)) (span [ class "muted" ] [ text "Title only" ])
                , Ui.icon Icon.chevronRight
                ]
            )


card : Note -> List (Html.Attribute msg) -> (String -> Html msg) -> Html msg -> Html msg
card =
    annotatedCard (always Ui.none)


annotatedCard : (Field -> Html msg) -> Note -> List (Html.Attribute msg) -> (String -> Html msg) -> Html msg -> Html msg
annotatedCard annotate n attrs proof foot =
    div (class "note-card" :: attribute "data-note" n.id :: attrs)
        [ div [ class "note-card-id mono" ] [ NoteRef.pair n.kind n.id, annotate Kind, annotate Path ]
        , content Prose.summaryText (Prose.compact n.kind (n.answeredQuestion /= "") n.text) (annotate Content) n
        , Images.gallery n.images
        , div [ class "tags note-badges" ] (badges False annotate n)
        , Ui.when (n.evidence /= []) (div [ class "evidence" ] (Ui.icon Icon.check :: List.intersperse (text ", ") (List.map proof n.evidence)))
        , Ui.when (n.labels /= []) (div [ class "tags" ] (List.map (\l -> span [ class "label" ] [ text l ]) n.labels))
        , div [ class "note-card-foot" ] [ foot, annotate Revision ]
        ]


-- Only the server's explicit citations navigate to another note.
evidence : Note -> String -> Html msg
evidence n ev =
    case List.filter (\link -> link.ref == ev) n.links of
        link :: _ ->
            if link.id == "" then
                span [ class "muted" ] [ text (ev ++ " · revision unavailable") ]

            else
                NoteRef.read ev [ title ev ]
                    [ NoteRef.pair link.kind link.id, text (" · rev " ++ String.fromInt link.rev)
                    , text (if link.image == 0 then "" else " · image #" ++ String.fromInt link.image)
                    ]

        [] ->
            otherEvidence ev


otherEvidence : String -> Html msg
otherEvidence ev =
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


-- One question/answer layout for the guide, the board and the reader.
content : (String -> Html msg) -> Html msg -> Html msg -> Note -> Html msg
content render body annotation n =
    div [ class "note-content" ]
        [ Ui.when (n.answeredQuestion /= "")
            (div [ class "note-card-question" ] [ NoteRef.mark "QUESTION", div [] [ render n.answeredQuestion ] ])
        , div [ class "note-card-text" ] [ body, annotation ]
        ]


openDelete : Note -> Msg
openDelete n =
    OpenDelete (if n.workstream then "workstream" else "note") n.id


heading : Shared -> Bool -> Bool -> Note -> Html msg
heading shared editing pinned r =
    span [ class "rev-head" ]
        (span [ class "rev-n" ] [ text ("rev " ++ String.fromInt r.rev) ]
            :: Ui.when pinned (Ui.pill Green [] [ text "pinned" ])
            :: badges editing (always Ui.none) r ++ [ Ui.timeAgo shared.clock r.updatedAt ]
        )


historyRows : Shared -> Bool -> Api.NoteHistory -> Html msg
historyRows shared editing h =
    let
        n = h.note

        -- History contains stored records, not NoteViews. Mirror withPrevious
        -- on adjacent revisions only; never backfill a later edit.
        contextual r prev =
            if r.kind == "DECISION" && r.by == "USER" && prev.kind == "QUESTION" && List.member prev.status [ "OPEN", "BLOCKED" ] && prev.id == r.id && prev.rev + 1 == r.rev then
                { r | answeredQuestion = prev.text }

            else
                r

        prior =
            List.map2 contextual h.history (n :: h.history)
                |> List.filter (\r -> r.rev < n.rev)
                |> List.reverse

        row r =
            ( String.fromInt r.rev
            , details [ class "rev", attribute "data-fold" (String.fromInt r.rev) ]
                [ summary []
                    [ Ui.icon Icon.chevronRight
                    , span [ class "rev-info" ] [ NoteRef.pair r.kind r.id, heading shared editing False r ]
                    ]
                , bodyWith editing 0 False r
                ]
            )
    in
    Ui.when (prior /= []) (Keyed.node "div" [ class "revs" ] (List.map row prior))


liveActions : Bool -> String -> String -> String -> Html msg -> Html msg -> Html msg
liveActions editing scopeHref path origin workstream delete =
    let
        leaving = Related.protect editing
    in
    div [ class "reader-actions" ]
        [ div [ class "reader-links" ]
            [ a ([ class "link-btn", href scopeHref ] ++ leaving) [ Ui.icon Icon.folder, text "Open scope" ]
            , Discuss.origin leaving origin
            , Discuss.pastWith leaving path
            , workstream
            ]
        , delete
        ]


-- Ready and Inbox already show the current body and contextual controls.
-- Embed the remaining reader sections without replacing the selected card.
embedded : Shared -> String -> List String -> Int -> Maybe Api.NoteHistory -> Html msg -> Html msg -> Html msg
embedded shared path direct total history workstream delete =
    let
        revision h =
            let
                n = h.note
            in
            details [ class "reader-details" ]
                [ summary [] [ Ui.icon Icon.chevronRight, text "History & evidence" ]
                , span [ class "rev-head" ]
                    [ span [ class "rev-n" ] [ text ("rev " ++ String.fromInt n.rev) ]
                    , text (if n.by == "USER" then "by you" else "by agent")
                    , Ui.timeAgo shared.clock n.updatedAt
                    ]
                , Ui.when (n.kind == "TASK") (Images.gallery n.images)
                , extras 0 False { n | options = [] }
                , historyRows shared False h
                ]
    in
    div [ class "embedded-reader" ]
        [ liveActions False (Api.scopeHref path) path (Maybe.map .origin history |> Maybe.withDefault "") workstream delete
        , Maybe.map revision history |> Maybe.withDefault Ui.none
        , NoteView.dependencies direct total history
        ]


reader : Shared -> Bool -> String -> Maybe (Note -> msg) -> Html msg -> Api.NoteHistory -> Html msg
reader shared editing scopeHref delete answer h =
    let
        n = h.note
        current = if not h.pinned && Needs.openQuestion n then { n | options = [] } else n
    in
    div [ class "history" ]
        [ heading shared editing h.pinned n
        , bodyWith editing h.image h.pinned current
        , if h.pinned then Ui.none else answer
        , Ui.when (not h.pinned && (n.blocks /= [] || n.blockedOn /= []))
            (NoteView.dependencies n.blocks (List.length h.waiting) (Just h))
        , historyRows shared editing h
        , if h.pinned then
            div [ class "reader-actions hint" ]
                [ text "Evidence"
                , Ui.mono n.citation
                , Ui.when (h.image > 0) (a [ href (Api.readHref h.revisionCitation) ] [ text "View full revision" ])
                ]
          else
            liveActions editing scopeHref n.id h.origin Ui.none
                (case delete of
                    Nothing -> Ui.none
                    Just remove ->
                        button [ type_ "button", class "link-btn danger", onClick (remove n), attribute "data-delete" ("note:" ++ n.id) ]
                            [ Ui.icon Icon.trash2, text (if n.workstream then "delete workstream…" else "delete…") ]
                )
        ]


noteBody : Int -> Bool -> Note -> Html msg
noteBody =
    bodyWith False


bodyWith : Bool -> Int -> Bool -> Note -> Html msg
bodyWith editing imageNumber pinned r =
    div [ class "note-body" ]
        [ Ui.when (imageNumber > 0) (Images.pinned imageNumber r.images)
        , content (if editing then Prose.prose True (Related.index []) else Prose.markdown) (Prose.note editing r) Ui.none r
        , Ui.when (imageNumber == 0) (Images.gallery r.images)
        , extras imageNumber pinned r
        ]


extras : Int -> Bool -> Note -> Html msg
extras imageNumber pinned r =
    let
        body =
            div [ class "note-extras" ]
                [ Ui.when (r.files /= [] && imageNumber == 0)
                    (div [ class "proof note-files" ]
                        (Html.strong [] [ text "Private files" ] :: List.indexedMap (download r.citation) r.files)
                    )
                , Ui.when (r.options /= [])
                    (div [ class "hint" ] [ text ("Options: " ++ String.join " · " r.options ++ (if r.recommended == "" then "" else " · recommends " ++ r.recommended)) ])
                , Ui.when (r.evidence /= [])
                    (div [ class "proof" ]
                        (Html.strong [] [ text "Evidence" ] :: List.map (\e -> div [] [ evidence r e ]) r.evidence)
                    )
                , Ui.when (r.labels /= []) (div [ class "tags" ] (List.map (\l -> span [ class "label" ] [ text l ]) r.labels))
                , Ui.when (r.citation /= "" && not pinned)
                    (div [ class "hint citation-links" ]
                        (a [ href (Api.readHref r.citation), title r.citation ] [ text "Link to revision" ]
                            :: List.indexedMap (imageLink r.citation) r.images
                        )
                    )
                ]

        download ref i file =
            let
                number = String.fromInt (i + 1)
            in
            div [ class "note-file" ]
                [ div []
                    [ a
                        [ href ("/v1/note-files/" ++ ref ++ "/" ++ number)
                        , attribute "download" file.name
                        , title ("SHA-256: " ++ file.sha256)
                        ]
                        [ text ("Download " ++ file.name) ]
                    , span [ class "muted" ] [ text (" · " ++ file.mediaType ++ " · " ++ String.fromInt file.size ++ " bytes") ]
                    ]
                , Ui.when (file.caption /= "") (div [] [ text file.caption ])
                ]

        imageLink ref i image =
            let
                number = String.fromInt (i + 1)
            in
            a [ href (Api.readHref (ref ++ ":image:" ++ number)), title image.caption ] [ text ("Image #" ++ number) ]
    in
    body
