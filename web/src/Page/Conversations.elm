port module Page.Conversations exposing (Model, Msg(..), Target(..), article, enter, init, leave, new, subscriptions, update, view, working)

{-| Only the visible transcript is resident. Drafts and writes belong to their
own URLs, even when the owner leaves the page before a receipt comes back.
-}

import Images
import Api exposing (Conversation, ConversationAction(..), ConversationDetail)
import Browser.Dom as Dom
import Browser.Navigation as Nav
import ConversationSearch as Search
import Dict exposing (Dict)
import Html exposing (Html, a, div, span, text)
import Html.Attributes exposing (attribute, class, classList, disabled, href, id, placeholder, rows, selected, title, type_, value)
import Html.Events exposing (onClick, onInput, onSubmit)
import Html.Keyed as Keyed
import Html.Lazy as Lazy
import Icon
import Json.Decode as D
import Markdown.Block as Block
import Markdown.Html
import Markdown.Parser
import Markdown.Renderer as Markdown
import Proposals
import Related
import Shared exposing (Shared)
import Task
import Time
import Ui
import Url


type Target
    = New
    | Discuss String String
    | Thread String


new : String -> String -> Target
new kind ref =
    if List.member kind [ "note", "scope", "workstream", "finding" ] && String.trim ref /= "" then
        Discuss kind ref

    else
        New


url : Target -> String
url target =
    case target of
        New ->
            "/conversations"

        Discuss kind ref ->
            "/conversations?kind=" ++ kind ++ "&ref=" ++ Url.percentEncode ref

        Thread name ->
            "/conversations/" ++ Api.escape name


type alias Draft =
    { body : String, model : String, uncertain : Bool, submission : String }


-- A nonempty third field makes a receipt conditional on that submission.
port saveDraft : ( String, Maybe Draft, String ) -> Cmd msg


port restoreDrafts : (D.Value -> msg) -> Sub msg


port draftStorageFailed : (() -> msg) -> Sub msg


port revealChat : String -> Cmd msg


port watchReply : Maybe ( String, Int, Int ) -> Cmd msg


port replyFrame : (( Int, D.Value ) -> msg) -> Sub msg


type alias Preview =
    { base : Int, blocks : List Api.Block, tools : Int }


previewDecoder : D.Decoder Preview
previewDecoder =
    D.map3 Preview (D.field "base" D.int) (D.field "blocks" (D.list Api.block)) (D.field "tools" D.int)


type alias TitleEdit =
    { value : String, saving : Bool, error : String }


type alias Model =
    { active : Maybe Target
    , titles : Dict String TitleEdit
    , uploads : Dict String (List String)
    , drafts : Dict String Draft
    , storageFailed : Bool
    , documentId : String
    , sequence : Int
    , sending : Dict String ConversationAction
    , errors : Dict String String
    , models : List Api.CatalogModel
    , threads : Maybe (List Conversation)
    , listError : String
    , search : Search.Model
    , preview : Maybe Preview
    , outgoing : Maybe Preview
    , review : Proposals.Model
    , detail : Maybe ConversationDetail
    , detailError : String
    , generation : Int
    , streamGeneration : Int
    , loadingList : Bool
    , loadingDetail : Bool
    , pendingTurn : Int
    , atEnd : Bool
    }


draftsDecoder : D.Decoder (Dict String Draft)
draftsDecoder =
    D.dict
        (D.map4 Draft (D.field "body" D.string) (D.field "model" D.string) (D.field "uncertain" D.bool)
            (D.oneOf [ D.field "submission" D.string, D.succeed "" ])
        )


init : D.Value -> Model
init flags =
    let
        stored =
            D.decodeValue (D.field "drafts" draftsDecoder) flags
    in
    { active = Nothing, titles = Dict.empty, uploads = Dict.empty, drafts = Result.withDefault Dict.empty stored, storageFailed = Result.toMaybe stored == Nothing
    , documentId = D.decodeValue (D.field "documentId" D.string) flags |> Result.withDefault ""
    , search = Search.init
    , sequence = 0, sending = Dict.empty, errors = Dict.empty, models = [], threads = Nothing, listError = ""
    , review = Proposals.init, preview = Nothing, outgoing = Nothing, detail = Nothing, detailError = "", generation = 0, streamGeneration = 0, loadingList = False, loadingDetail = False, atEnd = True, pendingTurn = 0
    }


draftFor : Target -> Model -> Draft
draftFor target m =
    let
        seed =
            case target of
                Discuss "finding" ref ->
                    "Please use findings(ref: \"" ++ ref ++ "\") and discuss this historical observation with me. Check for existing follow-ups. If we draft a new TASK, use this ref as proposeNote’s finding.\n\n"

                Discuss kind ref ->
                    "Please inspect the Fab " ++ kind ++ " /" ++ ref ++ " and discuss it with me.\n\n"

                _ ->
                    ""
    in
    Dict.get (url target) m.drafts |> Maybe.withDefault (Draft seed "" False "")


type Msg
    = Refresh
    | GotThreads Int (Result Api.Error (List Conversation))
    | PreviewChanged ( Int, D.Value )
    | GotDetail Int String (Result Api.Error ConversationDetail)
    | GotModels (Result Api.Error (List Api.CatalogModel))
    | Rename Conversation
    | EditTitle String String
    | CancelRename String
    | SaveTitle String
    | TitleSaved String (Result Api.Error String)
    | Edit Target Draft
    | RestoreDrafts D.Value
    | StorageFailed
    | Uploads Target (List String)
    | Send Target
    | Control ConversationAction
    | Receipt Target String (Result Api.Error ConversationDetail)
    | Reading String Bool
    | Review Proposals.Msg
    | Search Search.Msg
    | BackToResults
    | Latest String
    | RelatedOpened String
    | NoOp


working : Model -> Bool
working m =
    List.any (\c -> List.member c.state [ "running", "waiting" ]) (Maybe.withDefault [] m.threads)


subscriptions : Model -> Sub Msg
subscriptions m =
    Sub.batch
        [ draftStorageFailed (always StorageFailed)
        , restoreDrafts RestoreDrafts
        , replyFrame PreviewChanged
        , if m.active /= Nothing then
            Time.every 5000 (always Refresh)

          else
            -- Another tab or device can start a chief while we're on Home.
            Time.every 30000 (always Refresh)
        ]


{-| Fence reads on navigation and write receipts, including A → B → A.
Within a generation allow just one outstanding read per resource.
-}
invalidate : Model -> Model
invalidate m =
    invalidateReads { m | streamGeneration = m.streamGeneration + 1, preview = Nothing, outgoing = Nothing }


invalidateReads : Model -> Model
invalidateReads m =
    { m | generation = m.generation + 1, loadingList = False, loadingDetail = False }


leave : Model -> ( Model, Cmd Msg )
leave m =
    if m.active /= Nothing then
        ( reset m, watchReply Nothing )

    else if m.threads == Nothing then
        refresh ( m, Cmd.none )

    else
        ( m, Cmd.none )


reset : Model -> Model
reset m =
    invalidate { m | active = Nothing, review = Proposals.init, detail = Nothing, detailError = "", pendingTurn = 0, atEnd = True }


enter : Target -> Int -> String -> Model -> ( Model, Cmd Msg )
enter target turn path old =
    if target == New && path /= "" then
        let
            ( search, cmd ) =
                Search.update (Search.Related path) old.search
        in
        openTarget target turn { old | search = search } |> withCmd (Cmd.map Search cmd)

    else
        enterThread target turn old


enterThread : Target -> Int -> Model -> ( Model, Cmd Msg )
enterThread target turn old =
    case ( target, old.detail ) of
        ( Thread name, Just d ) ->
            -- A turn link (including Back) changes the reading position,
            -- not the thread. Keep local proposal edits and the live stream.
            if old.active /= Just target || d.conversation.id /= name then
                openTarget target turn old

            else
                let
                    next =
                        { old | pendingTurn = 0, atEnd = False }
                in
                if turn > 0 then
                    if turn <= turnNumber d then
                        ( next, focusTurn name turn )

                    else
                        -- Search saw a turn before this tab's next poll. Fence
                        -- any detail request that predates the search result.
                        fetch name (invalidateReads { next | pendingTurn = turn })

                else
                    case phraseSelection name next of
                        Just hit ->
                            if hasHit hit next.detail then
                                ( next, revealChat "chat-match" )

                            else
                                fetch name next

                        Nothing ->
                            ( { next | atEnd = True }, latest name )

        _ ->
            openTarget target turn old


openTarget : Target -> Int -> Model -> ( Model, Cmd Msg )
openTarget target turn old =
    let
        m =
            reset old

        load =
            case target of
                Thread name ->
                    fetch name { m | active = Just target, pendingTurn = turn, atEnd = turn <= 0 && selection name m == Nothing }

                _ ->
                    ( { m | active = Just target }, Api.getModels GotModels )
    in
    refresh load |> withCmd (watchReply Nothing) |> withCmd (Task.perform (always NoOp) (Dom.setViewport 0 0))


withCmd : Cmd Msg -> ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
withCmd cmd ( m, other ) =
    ( m, Cmd.batch [ cmd, other ] )


refresh : ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
refresh ( m, cmd ) =
    if m.loadingList then
        ( m, cmd )

    else
        ( { m | loadingList = True }, Cmd.batch [ cmd, Api.getConversations (GotThreads m.generation) ] )


fetch : String -> Model -> ( Model, Cmd Msg )
fetch name m =
    if m.loadingDetail || Dict.member (url (Thread name)) m.sending then
        ( m, Cmd.none )

    else
        ( { m | loadingDetail = True }, Api.getConversation name (GotDetail m.generation name) )


update : Shared -> Msg -> Model -> ( Model, Cmd Msg )
update shared msg m =
    let
        stay =
            ( m, Cmd.none )
    in
    case msg of
        Refresh ->
            refresh stay

        GotThreads gen result ->
            if gen /= m.generation then
                stay

            else
                let
                    next =
                        case result of
                            Err e ->
                                { m | loadingList = False, listError = e.message }

                            Ok threads ->
                                { m | loadingList = False, listError = "", threads = Just threads }
                in
                case m.active of
                    Just (Thread name) ->
                        let
                            summary =
                                List.filter (\c -> c.id == name) (Maybe.withDefault [] next.threads) |> List.head
                        in
                        -- Avoid downloading a long, idle transcript on every tick.
                        if next.listError /= "" || m.detailError /= "" || summary == Nothing || summary /= Maybe.map .conversation m.detail || List.member (Maybe.map .state summary) [ Just "running", Just "waiting" ] then
                            fetch name next

                        else
                            ( next, Cmd.none )

                    _ ->
                        ( next, Cmd.none )

        PreviewChanged ( gen, raw ) ->
            case m.detail of
                Just d ->
                    if gen /= m.streamGeneration || d.conversation.state /= "running" then
                        stay

                    else
                        let
                            -- Don't collapse the scroll range while waiting for
                            -- the saved step. Swap both rows in one render.
                            handoff next =
                                fetch d.conversation.id { m | outgoing = visiblePreview d m, preview = next }
                        in
                        case D.decodeValue (D.nullable previewDecoder) raw of
                            Ok (Just frame) ->
                                if frame.base > committedLength d then
                                    handoff (Just frame)

                                else if frame.base < committedLength d then
                                    stay

                                else if m.preview == Just frame then
                                    stay

                                else
                                    ( { m | preview = Just frame }
                                    , if m.atEnd then latest d.conversation.id else Cmd.none
                                    )

                            Ok Nothing ->
                                handoff Nothing

                            Err _ ->
                                -- Disconnected or hidden. Polling stays active.
                                ( { m | preview = Nothing, outgoing = Nothing }, Cmd.none )

                Nothing ->
                    stay

        GotDetail gen name result ->
            if gen /= m.generation || m.active /= Just (Thread name) then
                stay

            else
                case result of
                    Ok d ->
                        if d.conversation.id == name then
                            show d { m | loadingDetail = False }

                        else
                            ( { m | loadingDetail = False, detailError = "Received a different conversation." }, Cmd.none )

                    Err e ->
                        ( { m | loadingDetail = False, detailError = e.message, outgoing = Nothing }, Cmd.none )

        GotModels result ->
            -- The conversation API accepts a model name, not a provider override.
            ( { m | models = Result.withDefault m.models result |> List.filter (\item -> item.provider == "") }, Cmd.none )

        RestoreDrafts value ->
            case D.decodeValue draftsDecoder value of
                Ok drafts ->
                    refresh ( { m | drafts = drafts }, Cmd.none )

                Err _ ->
                    ( { m | storageFailed = True }, Cmd.none )

        StorageFailed ->
            ( { m | storageFailed = True }, Cmd.none )

        Rename c ->
            ( { m | titles = Dict.insert c.id (TitleEdit c.title False "") m.titles }
            , Dom.focus "chat-title" |> Task.attempt (always NoOp)
            )

        EditTitle name input ->
            editTitle name m <| \_ ->
                ( { m | titles = Dict.insert name (TitleEdit input False "") m.titles }, Cmd.none )

        CancelRename name ->
            editTitle name m <| \_ ->
                ( { m | titles = Dict.remove name m.titles }
                , Dom.focus "chat-rename" |> Task.attempt (always NoOp)
                )

        SaveTitle name ->
            editTitle name m <| \edit ->
                if String.trim edit.value == "" then
                    stay

                else
                    ( { m | titles = Dict.insert name { edit | saving = True, error = "" } m.titles }
                    , Api.renameConversation name edit.value (TitleSaved name)
                    )

        TitleSaved name (Err e) ->
            let
                failed edit =
                    { edit | saving = False, error = e.message }
            in
            ( { m | titles = Dict.update name (Maybe.map failed) m.titles }, Cmd.none )

        TitleSaved name (Ok saved) ->
            let
                rename c =
                    if c.id == name then
                        { c | title = saved }

                    else
                        c

                -- A saved rename can both add and remove title hits.
                ( search, searchCmd ) =
                    Search.refresh m.search

                updated =
                    { m | titles = Dict.remove name m.titles
                        , search = search
                        , threads = Maybe.map (List.map rename) m.threads
                        , detail = Maybe.map (\d -> { d | conversation = rename d.conversation }) m.detail
                    }
            in
            -- Fence older reads, not the running reply or its preview.
            -- Restart any interrupted detail load (possibly another thread).
            withCmd (Cmd.map Search searchCmd) <|
                case ( m.loadingDetail, m.active ) of
                    ( True, Just (Thread active) ) ->
                        refresh (fetch active (invalidateReads updated))

                    _ ->
                        refresh ( invalidateReads updated, Cmd.none )

        Edit target draft ->
            if Dict.member (url target) m.sending then
                stay

            else
                save target "" (Just { draft | submission = "" }) m

        Uploads target urls ->
            ( { m | uploads = Dict.insert (url target) urls m.uploads }, Cmd.none )

        Send target ->
            let
                draft =
                    draftFor target m
            in
            if m.active /= Just target || (String.trim draft.body == "" && List.isEmpty (imagesFor target m)) || not (canSend target m) then
                stay

            else
                case target of
                    Thread name ->
                        let
                            pausedTurn =
                                case m.detail of
                                    Just d ->
                                        if d.conversation.state == "paused" then Just (turnNumber d) else Nothing

                                    Nothing ->
                                        Nothing
                        in
                        submit target (Continue name draft.body pausedTurn) m

                    _ ->
                        submit target (Create draft.body draft.model) m

        Control action ->
            case m.active of
                Just target ->
                    if control target m == Just action && m.detailError == "" then
                        submit target action m

                    else
                        stay

                Nothing ->
                    stay

        Receipt target submission result ->
            if submission /= "" && (draftFor target m).submission /= submission then
                -- This document was cached while another one edited the draft.
                refresh ( { m | sending = Dict.remove (url target) m.sending }, Cmd.none )

            else
                receive shared target result m

        Reading name atEnd ->
            if m.active == Just (Thread name) then
                ( { m | atEnd = atEnd }, Cmd.none )

            else
                stay

        Review action ->
            let
                thread =
                    Maybe.map (.conversation >> .id) m.detail |> Maybe.withDefault ""

                ( review, cmd ) =
                    Proposals.update thread (Maybe.map .proposals m.detail |> Maybe.withDefault []) action m.review

                next =
                    { m | review = review }
            in
            case action of
                Proposals.Saved owner _ _ ->
                    if thread == owner then
                        refresh (fetch thread (invalidateReads next))

                    else
                        refresh stay

                _ ->
                    ( next, Cmd.map Review cmd )

        Search action ->
            let
                ( search, cmd ) =
                    Search.update action m.search

                next =
                    { m | search = search }
            in
            case action of
                Search.Open hit ->
                    if hit.turn > 0 then
                        ( next, Ui.navigate shared.key (url (Thread hit.id) ++ "?turn=" ++ String.fromInt hit.turn) )

                    else if m.active == Just (Thread hit.id) then
                        -- Replace any old ?turn= anchor. The phrase stays in
                        -- memory; enterThread reveals the selected match.
                        ( next, Nav.replaceUrl shared.key (url (Thread hit.id)) )

                    else
                        ( next, Ui.navigate shared.key (url (Thread hit.id)) )

                _ ->
                    ( next, Cmd.map Search cmd )
                        |> withCmd
                            (if m.search.path /= "" && search.path == "" && m.active == Just New then
                                Nav.replaceUrl shared.key (url New)

                             else
                                Cmd.none
                            )

        BackToResults ->
            ( { m | pendingTurn = 0 }, revealChat "chat-result" )

        Latest name ->
            ( { m | pendingTurn = 0, atEnd = True }, latest name )

        RelatedOpened name ->
            -- Moving or deleting a note doesn't change the thread summary.
            if m.active == Just (Thread name) then
                fetch name m

            else
                stay

        NoOp ->
            stay


turnNumber : ConversationDetail -> Int
turnNumber d =
    List.length (List.filter (\item -> item.turnState /= "") d.messages)


editTitle : String -> Model -> (TitleEdit -> ( Model, Cmd Msg )) -> ( Model, Cmd Msg )
editTitle name m change =
    case Dict.get name m.titles of
        Just edit ->
            if edit.saving then
                ( m, Cmd.none )

            else
                change edit

        Nothing ->
            ( m, Cmd.none )


selection : String -> Model -> Maybe Api.ConversationHit
selection name m =
    m.search.selected |> Maybe.andThen (\hit -> if hit.id == name then Just hit else Nothing)


-- Related results point to turn anchors, not highlighted blocks.
phraseSelection : String -> Model -> Maybe Api.ConversationHit
phraseSelection name m =
    if m.search.path == "" then
        selection name m

    else
        Nothing


hasHit : Api.ConversationHit -> Maybe ConversationDetail -> Bool
hasHit hit detail =
    Maybe.andThen (\d -> locateHit d.messages hit) detail /= Nothing


-- A saved step can land before a receipt after the search snapshot.
-- Count sends in order, including uncertain attempts without a ref.
locateHit : List Api.Transcript -> Api.ConversationHit -> Maybe Api.ConversationHit
locateHit messages hit =
    let
        find i remaining items =
            case items of
                [] ->
                    Nothing

                item :: rest ->
                    if item.sendState == "" then
                        find (i + 1) remaining rest

                    else if remaining == 1 then
                        Just { hit | message = i }

                    else
                        find (i + 1) (remaining - 1) rest
    in
    if hit.followup > 0 then
        find 0 hit.followup messages

    else if hit.message < 0 || (List.drop hit.message messages |> List.head |> Maybe.map .sendState) == Just "" then
        Just hit

    else
        Nothing


show : ConversationDetail -> Model -> ( Model, Cmd Msg )
show d m =
    let
        jump =
            m.pendingTurn > 0 && m.pendingTurn <= turnNumber d

        watch =
            if d.conversation.state == "running" then
                watchReply (Just ( d.conversation.id, m.streamGeneration, turnNumber d ))

            else
                watchReply Nothing
    in
    if m.detail == Just d then
        ( { m | detailError = "", outgoing = Nothing }, watch )

    else
        ( { m | detail = Just d, detailError = "", preview = matchingPreview d m.preview, outgoing = Nothing
              , review = if d.conversation.pending == 0 && Dict.isEmpty m.review.edits then Proposals.init else m.review
              , pendingTurn = if jump then 0 else m.pendingTurn
          }
        , Cmd.batch
            [ watch
            , if jump then
                focusTurn d.conversation.id m.pendingTurn

              else if Maybe.map (\h -> not (hasHit h m.detail) && hasHit h (Just d)) (phraseSelection d.conversation.id m) == Just True then
                revealChat "chat-match"

              else if m.atEnd then
                latest d.conversation.id

              else
                Cmd.none
            ]
        )


visiblePreview : ConversationDetail -> Model -> Maybe Preview
visiblePreview d m =
    case m.outgoing of
        Just _ ->
            m.outgoing

        Nothing ->
            matchingPreview d m.preview


-- The live cursor counts only committed messages, not pending receipts.
committedLength : ConversationDetail -> Int
committedLength d =
    List.length (List.filter (\item -> item.sendState == "" || item.sendState == "confirmed") d.messages)


matchingPreview : ConversationDetail -> Maybe Preview -> Maybe Preview
matchingPreview d preview =
    case preview of
        Just frame ->
            if d.conversation.state == "running" && frame.base == committedLength d && (frame.tools > 0 || not (List.isEmpty frame.blocks)) then
                preview

            else
                Nothing

        Nothing ->
            Nothing


latest : String -> Cmd Msg
latest name =
    Dom.setViewportOf ("history-" ++ name) 0 100000000 |> Task.attempt (always NoOp)


save : Target -> String -> Maybe Draft -> Model -> ( Model, Cmd Msg )
save target expected draft m =
    let
        drafts =
            Dict.update (url target) (always draft) m.drafts
    in
    ( { m | drafts = drafts }, saveDraft ( url target, draft, expected ) )


imagesFor : Target -> Model -> List String
imagesFor target m =
    Dict.get (url target) m.uploads |> Maybe.withDefault []


canSend : Target -> Model -> Bool
canSend target m =
    case target of
        Thread name ->
            m.detailError == "" && Maybe.map (\d -> d.conversation.id) m.detail == Just name
                && (List.isEmpty (imagesFor target m)
                        || Maybe.map (\d -> List.member d.conversation.state [ "running", "waiting", "paused" ]) m.detail == Just False
                   )

        _ ->
            True


control : Target -> Model -> Maybe ConversationAction
control target m =
    case ( target, m.detail ) of
        ( Thread name, Just d ) ->
            -- Only text can queue. Keep Interrupt/Resume available while
            -- a draft with images waits for the next turn.
            if name /= d.conversation.id || (String.trim (draftFor target m).body /= "" && List.isEmpty (imagesFor target m)) then
                Nothing

            else
                case d.conversation.state of
                    "running" ->
                        Just (Pause name)

                    "paused" ->
                        Just (Resume name)

                    _ ->
                        Nothing

        _ ->
            Nothing


submit : Target -> ConversationAction -> Model -> ( Model, Cmd Msg )
submit target action m =
    let
        key =
            url target

        draft =
            draftFor target m

        submission =
            if sendsMessage action then
                m.documentId ++ ":" ++ String.fromInt m.sequence

            else
                ""

        pending =
            { draft | submission = submission }
    in
    if Dict.member key m.sending then
        ( m, Cmd.none )

    else
        -- On reload before a send receipt, restore a warning, not a retry.
        -- Keep the prior uncertainty in memory in case this attempt is refused.
        ( { m | sending = Dict.insert key action m.sending, errors = Dict.remove key m.errors
            , sequence = m.sequence + 1
            , drafts = if submission == "" then m.drafts else Dict.insert key pending m.drafts
          }
        , Cmd.batch
            [ Api.actOnConversation (if submission == "" then [] else imagesFor target m) action (Receipt target submission)
            , if submission /= "" then
                saveDraft ( key, Just { pending | uncertain = True }, "" )

              else
                Cmd.none
            ]
        )


sendsMessage : ConversationAction -> Bool
sendsMessage action =
    case action of
        Create _ _ ->
            True

        Continue _ _ _ ->
            True

        _ ->
            False


receive : Shared -> Target -> Result Api.Error ConversationDetail -> Model -> ( Model, Cmd Msg )
receive shared target result m =
    let
        key =
            url target

        visible =
            m.active == Just target

        next =
            { m | sending = Dict.remove key m.sending }

        draft =
            draftFor target m

        sent =
            Dict.get key m.sending |> Maybe.map sendsMessage |> Maybe.withDefault False

        failed message unknown =
            let
                problem =
                    { next | errors = Dict.insert key message m.errors }
            in
            if sent then
                save target draft.submission (Just { draft | uncertain = draft.uncertain || unknown, submission = "" }) problem |> refresh

            else
                refresh ( problem, Cmd.none )
    in
    case result of
        Err e ->
            failed e.message (e.status < 400 || e.status >= 500)

        Ok d ->
            let
                name =
                    d.conversation.id

                ( cleared, persist ) =
                    if sent then
                        save target draft.submission Nothing { next | uploads = Dict.remove (url target) next.uploads }

                    else
                        ( next, Cmd.none )
            in
            case target of
                Thread expected ->
                    if name /= expected then
                        failed "Received a different conversation." True

                    else if visible then
                        let
                            -- A send or control may predate a rename. Keep the current title.
                            c =
                                d.conversation

                            current =
                                Maybe.map (.conversation >> .title) m.detail |> Maybe.withDefault c.title

                            sameTurn previous =
                                previous.conversation.state == "running" && turnNumber previous == turnNumber d

                            -- A mailbox receipt doesn't end the current stream.
                            fence =
                                if sent && d.conversation.state == "running" && Maybe.map sameTurn m.detail == Just True then
                                    invalidateReads

                                else
                                    invalidate
                        in
                        show { d | conversation = { c | title = current } } (fence cleared) |> withCmd persist |> refresh

                    else
                        refresh ( cleared, persist )

                _ ->
                    if visible then
                        ( cleared, Cmd.batch [ persist, Ui.navigate shared.key (url (Thread name)) ] )

                    else
                        refresh ( cleared, persist )


-- VIEW


view : Shared -> Target -> Model -> { title : String, body : List (Html Msg) }
view shared target m =
    { title = (Maybe.map (\d -> d.conversation.title ++ " · ") m.detail |> Maybe.withDefault "") ++ "Conversations · fab"
    , body =
        [ div [ class "chats" ]
            [ Html.aside [ class "chat-index" ]
                [ div [ class "row" ]
                    [ Html.h2 [ class "grow" ] [ text "Conversations" ]
                    , a [ class "btn", href (url New) ] [ Ui.icon Icon.plus, text "New" ]
                    ]
                , Ui.when (m.listError /= "") (warning ("List refresh failed: " ++ m.listError))
                , Html.map Search (Search.controls m.search)
                , if Search.active m.search then
                    Html.map Search (Lazy.lazy Search.results m.search)

                  else
                    div [ class "chat-list" ]
                        (case m.threads of
                            Nothing ->
                                [ Ui.when (m.listError == "") Ui.loading ]

                            Just [] ->
                                [ div [ class "muted" ] [ text "No conversations yet." ] ]

                            Just threads ->
                                List.map (threadLink shared m target) threads
                        )
                ]
            , Keyed.node "div" [ class "chat-main" ]
                [ ( url target
                  , case target of
                        Thread _ ->
                            threadView target m

                        _ ->
                            div [ class "chat-new" ]
                                [ Ui.icon Icon.messageCircle
                                , Html.h1 [] [ text "Talk to a chief" ]
                                , Html.p [ class "muted" ] [ text "Ask a question, investigate a problem or work through a design. Each conversation starts with a fresh chief." ]
                                , composer target m
                                , Html.p [ class "small muted" ] [ text "Ready to start a workstream instead? ", a [ href "/" ] [ text "Start on Home" ] ]
                                ]
                  )
                ]
            , case m.detail of
                Just d ->
                    Html.map Review (Proposals.panel m.review d.proposals)

                Nothing ->
                    Ui.none
            ]
        ]
    }


warning : String -> Html msg
warning message =
    div [ class "chat-warning", attribute "role" "alert" ] [ text message ]


threadLink : Shared -> Model -> Target -> Conversation -> Html Msg
threadLink shared m target c =
    let
        key =
            url (Thread c.id)
    in
    a [ class "chat-link", classList [ ( "current", target == Thread c.id ) ], href key, title c.title ]
        [ span [ class "chat-subject" ] [ text c.title ]
        , span [ class "row small muted" ]
            [ status c
            , Ui.when (c.pending > 0) (span [ class "proposal-count" ] [ text (String.fromInt c.pending ++ " pending") ])
            , if Dict.member key m.errors then
                text "Check send"

              else if (draftFor (Thread c.id) m).body /= "" then
                text "Draft"

              else
                Ui.none
            , span [ class "grow" ] []
            , Ui.timeAgo shared.clock c.updatedAt
            ]
        ]


status : Conversation -> Html msg
status c =
    let
        tone =
            case c.state of
                "running" ->
                    Ui.Green

                "idle" ->
                    Ui.Muted

                "failed" ->
                    Ui.Red

                _ ->
                    Ui.Orange
    in
    Ui.pill tone [] [ Ui.liveDot tone (c.state == "running"), text c.state ]


threadTitle : Conversation -> Maybe TitleEdit -> Maybe Api.ConversationHit -> Html Msg
threadTitle c editing titleHit =
    let
        heading =
            Html.h1 [ classList [ ( "ellipsis", titleHit == Nothing ) ], title c.title ]
                (Search.highlight titleHit c.title)
    in
    case editing of
        Nothing ->
            div [ class "chat-title" ]
                [ div [ class "row" ]
                    [ heading
                    , Ui.btn "ghost" [ id "chat-rename", onClick (Rename c) ] [ text "Rename" ]
                    ]
                ]

        Just edit ->
            let
                escape =
                    Html.Events.on "keydown" <|
                        D.map2
                            (\key composing ->
                                if key == "Escape" && not composing then
                                    CancelRename c.id

                                else
                                    NoOp
                            )
                            (D.field "key" D.string)
                            (D.field "isComposing" D.bool)
            in
            Html.form [ class "chat-title", onSubmit (SaveTitle c.id), escape ]
                [ Ui.when (titleHit /= Nothing) heading
                , div [ class "row" ]
                    [ Html.input
                        [ class "input", id "chat-title", attribute "aria-label" "Conversation title"
                        , value edit.value, Html.Attributes.readonly edit.saving, onInput (EditTitle c.id)
                        ] []
                    , Ui.btn "primary" [ type_ "submit", disabled (edit.saving || String.trim edit.value == "") ]
                        [ text (if edit.saving then "Saving…" else "Save") ]
                    , Ui.btn "ghost" [ disabled edit.saving, onClick (CancelRename c.id) ] [ text "Cancel" ]
                    ]
                , Ui.when (edit.error /= "") (warning ("Could not rename: " ++ edit.error))
                ]


threadView : Target -> Model -> Html Msg
threadView target m =
    case m.detail of
        Nothing ->
            if m.detailError == "" then
                Ui.loading

            else
                warning ("Cannot open conversation: " ++ m.detailError)

        Just d ->
            let
                c =
                    d.conversation

                hit =
                    selection c.id m

                inTitle =
                    Maybe.map .kind hit == Just "title"
            in
            div [ class "chat-thread" ]
                [ div [ class "chat-heading" ]
                    [ div [ class "row" ]
                        [ threadTitle c (Dict.get c.id m.titles) (if inTitle then hit else Nothing)
                        , case List.filter (\p -> p.state == "pending") d.proposals |> List.head of
                            Just first ->
                                Ui.btn "" [ id "proposal-toggle", attribute "aria-expanded" (if m.review.open then "true" else "false"), onClick (Review (if m.review.open then Proposals.Close else Proposals.Open first.version)) ]
                                    [ text ("Proposals · " ++ String.fromInt c.pending) ]

                            Nothing ->
                                Ui.none
                        , case Proposals.recovery m.review d.proposals of
                            Just draft ->
                                Ui.when (not m.review.open)
                                    (Ui.btn "" [ onClick (Review (Proposals.Open draft.version)) ] [ text "Unsaved edits" ])

                            Nothing ->
                                Ui.none
                        ]
                    , div [ class "row small", attribute "role" "status" ]
                        [ status c
                        , span [ class "mono muted ellipsis" ] [ text c.model ]
                        , span [ class "grow" ] []
                        , Ui.when (hit /= Nothing) (Ui.btn "ghost" [ onClick BackToResults ] [ text "Back to results" ])
                        , Ui.btn "ghost" [ onClick (Latest c.id) ] [ text "Latest ↓" ]
                        ]
                    , Lazy.lazy3 related c.id d.related (not (Dict.isEmpty m.review.edits))
                    ]
                , Lazy.lazy7 history c.id d.messages d.proposals (visiblePreview d m) hit d.related (not (Dict.isEmpty m.review.edits))
                , div [ class "chat-foot" ]
                    [ Ui.when (m.detailError /= "") (warning ("Showing last update. Refresh failed: " ++ m.detailError))
                    , progress d
                    , composer target m
                    ]
                ]


related : String -> List Api.Related -> Bool -> Html Msg
related name links editing =
    Related.view (url (Thread name)) (RelatedOpened name) editing links


progress : ConversationDetail -> Html Msg
progress d =
    div [ class "chat-progress", attribute "role" "status" ]
        [ case d.conversation.state of
            "running" ->
                span [ class "row" ] [ Ui.spinner, text "Chief is working… Send a follow-up at any time." ]

            "waiting" ->
                span [] [ text "Check ", a [ href "/#needs-you" ] [ text "Needs you" ], text " for pending prompts. Don’t send credentials here." ]

            "paused" ->
                text "Send queues a follow-up. Resume continues this turn."

            "interrupted" ->
                text "Turn interrupted. Check what finished before sending further instructions."

            "failed" ->
                text "Turn failed. Check for partial work before continuing."

            _ ->
                Ui.none
        , Ui.when (d.error /= "") (warning d.error)
        ]


sendShortcut : Target -> Html.Attribute Msg
sendShortcut target =
    Html.Events.preventDefaultOn "keydown"
        (D.map7
            (\key ctrl alt shift meta composing repeat ->
                if key == "Enter" && ctrl && not (alt || shift || meta || composing) then
                    ( if repeat then NoOp else Send target, True )

                else
                    ( NoOp, False )
            )
            (D.field "key" D.string)
            (D.field "ctrlKey" D.bool)
            (D.field "altKey" D.bool)
            (D.field "shiftKey" D.bool)
            (D.field "metaKey" D.bool)
            (D.field "isComposing" D.bool)
            (D.field "repeat" D.bool)
        )


composer : Target -> Model -> Html Msg
composer target m =
    let
        draft =
            draftFor target m

        key =
            url target

        busy =
            Dict.member key m.sending

        fresh =
            case target of
                Thread _ ->
                    False

                _ ->
                    True
    in
    Html.form [ class "chat-composer card", onSubmit (Send target), sendShortcut target ]
        [ case Dict.get key m.errors of
            Just message ->
                warning message

            Nothing ->
                Ui.none
        , Ui.when (draft.uncertain && not busy) (warning "Outcome unknown. Check the conversation list and messages before trying again.")
        , Ui.when m.storageFailed (warning "Can’t save drafts in this tab. Copy your text before reloading.")
        , div [ class "private-gallery" ]
            (List.indexedMap (\i src ->
                Html.button [ class "private-thumb", type_ "button", disabled busy
                    , onClick (Uploads target (List.take i (imagesFor target m) ++ List.drop (i + 1) (imagesFor target m))) ]
                    [ Html.img [ Html.Attributes.src src, Html.Attributes.alt "Attached image" ] [], span [] [ text "× Remove" ] ]) (imagesFor target m))
        , Ui.growingTextarea draft.body
            [ attribute "aria-label" "Message to chief", rows 2
            , placeholder (if fresh then "What’s on your mind?" else "Continue this conversation…")
            , disabled busy, onInput (\s -> Edit target { draft | body = s })
            ]
        , div [ class "row" ]
            [ Html.label [ class "private-upload" ]
                [ text "Attach or paste PNG/JPEG"
                , Html.input [ type_ "file", attribute "multiple" "", attribute "accept" "image/png,image/jpeg", disabled busy
                    , attribute "data-draft" key
                    , Html.Events.on "images" (D.map (\xs -> Uploads target (imagesFor target m ++ xs)) (D.field "detail" (D.list D.string))) ] [] ]
            , div [ class "row chat-actions" ]
                [ Ui.when (fresh && (not (List.isEmpty m.models) || draft.model /= ""))
                    (Html.select [ class "select", attribute "aria-label" "Chief model", disabled busy, onInput (\s -> Edit target { draft | model = s }) ]
                        (List.map (\name -> Html.option [ value name, selected (draft.model == name) ] [ text (if name == "" then "Default model" else name) ])
                            ("" :: (if List.isEmpty m.models then [ draft.model ] else List.map .model m.models))
                        )
                    )
                , case control target m of
                    Just action ->
                        let
                            attrs =
                                [ disabled (busy || m.detailError /= ""), onClick (Control action) ]
                        in
                        case action of
                            Pause _ ->
                                Ui.btn "primary" (class "btn-icon" :: title "Interrupt" :: attribute "aria-label" "Interrupt" :: attrs)
                                    [ Ui.icon Icon.square ]

                            _ ->
                                Ui.btn "primary" attrs [ Ui.icon Icon.play, text "Resume" ]

                    Nothing ->
                        Ui.btn "primary"
                            [ type_ "submit", title "Send (Ctrl+Enter)", attribute "aria-keyshortcuts" "Control+Enter"
                            , disabled (busy || not (canSend target m) || (String.trim draft.body == "" && List.isEmpty (imagesFor target m)))
                            ]
                            [ if busy then Ui.spinner else Ui.icon Icon.send, text "Send" ]
                ]
            ]
        ]


-- Keep trailing receipts below the step being read. Only a confirmation
-- can place a follow-up inside the committed dialogue.
splitReceipts : List Api.Transcript -> ( List Api.Transcript, List Api.Transcript )
splitReceipts messages =
    let
        split reversed tail =
            case reversed of
                item :: rest ->
                    if item.sendState /= "" && item.sendState /= "confirmed" then
                        split rest (item :: tail)

                    else if List.isEmpty tail then
                        ( messages, [] )

                    else
                        ( List.reverse reversed, tail )

                [] ->
                    ( [], tail )
    in
    split (List.reverse messages) []


history : String -> List Api.Transcript -> List Api.Proposal -> Maybe Preview -> Maybe Api.ConversationHit -> List Api.Related -> Bool -> Html Msg
history name messages proposals preview selected links editing =
    let
        hit =
            Maybe.andThen (locateHit messages) selected

        ( saved, receipts ) =
            if preview == Nothing then ( messages, [] ) else splitReceipts messages

        scroll =
            D.field "target" <|
                D.map3 (\top height total -> Reading name (top + height >= total - 24))
                    (D.field "scrollTop" D.float)
                    (D.field "clientHeight" D.float)
                    (D.field "scrollHeight" D.float)
    in
    div [ class "chat-history", id ("history-" ++ name), attribute "tabindex" "0", Html.Events.on "scroll" scroll ]
        [ Lazy.lazy6 committed name saved proposals hit links editing
        , case preview of
            Just frame ->
                let
                    tools =
                        Ui.when (frame.tools > 0)
                            (div [ class "small muted" ] [ text (count frame.tools "tool call") ])
                in
                div [ class "chat-preview chat-message" ]
                    (Html.strong [] [ text "Chief" ] :: reply name editing Dict.empty (List.map (Located Nothing) frame.blocks) ++ [ tools ])

            Nothing ->
                Ui.none
        , if List.isEmpty receipts then
            Ui.none

          else
            -- Search positions count the entire detail, not the live preview.
            Lazy.lazy6 committed name receipts [] (Maybe.map (\h -> { h | message = h.message - List.length saved }) hit) [] editing
        ]


focusTurn : String -> Int -> Cmd Msg
focusTurn name turn =
    revealChat (turnId name turn)


turnId : String -> Int -> String
turnId name turn =
    "turn-" ++ name ++ "-" ++ String.fromInt turn


committed : String -> List Api.Transcript -> List Api.Proposal -> Maybe Api.ConversationHit -> List Api.Related -> Bool -> Html Msg
committed name messages proposals hit links editing =
    let
        paths =
            Related.index links

        followup item located =
            let
                label =
                    if item.ref == "" then "You" else "You · " ++ item.ref

                body =
                    dialogue editing (if item.sendState == "confirmed" then paths else Dict.empty) located
            in
            case item.sendState of
                "pending" ->
                    article True (label ++ " · Pending") [ body ]

                "confirmed" ->
                    article True (label ++ " · Confirmed") [ body ]

                "interrupted" ->
                    article True (label ++ " · Interrupted") [ body, warning "Discarded before the chief read it. Resume won’t resend it." ]

                _ ->
                    article True label [ body, warning "Delivery uncertain. Check before sending again." ]

        refs turn =
            proposals
                |> List.filter (\p -> List.member turn p.turns)
                |> List.map (Proposals.reference >> Html.map Review)

        -- Anchor even when a tool result never made it to the transcript.
        append row ( turn, acc ) =
            case row of
                Input state body images ->
                    let
                        label =
                            if List.member state [ "failed", "interrupted" ] then "You · turn " ++ state else "You"

                        owner =
                            Html.article [ id (turnId name (turn + 1)), class "chat-message mine chat-source", attribute "tabindex" "-1" ]
                                [ Html.strong [] [ text label ], dialogue editing paths body, Images.gallery images ]
                    in
                    ( turn + 1, owner :: List.reverse (refs turn) ++ acc )

                -- Follow-ups do not advance proposal or source turn numbers.
                Followup item located ->
                    ( turn, followup item located :: acc )

                Reply blocks ->
                    ( turn, article False "Chief" (reply name editing paths blocks) :: acc )

        ( last, reversed ) =
            List.foldl append ( 0, [] ) (List.foldr (collect hit) [] (List.indexedMap Tuple.pair messages))
    in
    div [] (List.reverse reversed ++ refs last)


article : Bool -> String -> List (Html msg) -> Html msg
article mine label content =
    Html.article [ class "chat-message", classList [ ( "mine", mine ) ] ]
        (Html.strong [] [ text label ] :: content)


type alias Located =
    { hit : Maybe Api.ConversationHit, content : Api.Block }


dialogue : Bool -> Related.Index -> Located -> Html Msg
dialogue editing paths b =
    case b.hit of
        Just _ ->
            div [ class "prose" ] (Search.highlight b.hit b.content.text)

        Nothing ->
            Lazy.lazy3 prose editing paths b.content.text


type Row
    = Input String Located (List Images.Image)
    | Followup Api.Transcript Located
    | Reply (List Located)


{-| A turn starts with the owner's input. Subsequent USER messages carrying
results are part of the same reply, as are all the assistant steps.
-}
collect : Maybe Api.ConversationHit -> ( Int, Api.Transcript ) -> List Row -> List Row
collect selected ( i, item ) rows =
    let
        role =
            String.toUpper item.role

        add ( j, b ) rest =
            let
                hit =
                    selected |> Maybe.andThen (\h -> if h.message == i && h.block == j then Just h else Nothing)

                located =
                    Located hit b
            in
            if role == "USER" && b.kind == "TEXT" then
                if item.sendState /= "" then
                    Followup item located :: rest

                else
                    Input item.turnState located item.images :: rest

            else if List.member b.kind [ "TEXT", "THINKING" ] && String.trim b.text == "" then
                rest

            else
                case rest of
                    (Reply blocks) :: tail ->
                        Reply (located :: blocks) :: tail

                    _ ->
                        Reply [ located ] :: rest
    in
    if role == "SYSTEM" then
        rows

    else if List.isEmpty item.blocks then
        add ( 0, Api.Block "TEXT" item.text "" "" "" False ) rows

    else
        List.foldr add rows (List.indexedMap Tuple.pair item.blocks)


type alias Entry =
    { block : Located, results : List Located }


{-| Pair within the reply before splitting at prose. Record the position of
an actual call, not just its name: results can arrive out of order. Unmatched
blocks stay visible and don't invent calls.
-}
reply : String -> Bool -> Related.Index -> List Located -> List (Html Msg)
reply name editing paths blocks =
    let
        pair ( i, located ) ( calls, matches, entries ) =
            let
                b =
                    located.content

                keep =
                    ( i, located ) :: entries
            in
            if b.kind == "TOOL_CALL" && b.callId /= "" then
                ( Dict.insert b.callId i calls, matches, keep )

            else if b.kind == "TOOL_RESULT" then
                case Dict.get b.callId calls of
                    Just index ->
                        ( calls, Dict.update index (\old -> Just (located :: Maybe.withDefault [] old)) matches, entries )

                    Nothing ->
                        ( calls, matches, keep )

            else
                ( calls, matches, keep )

        ( _, results, reversed ) =
            List.foldl pair ( Dict.empty, Dict.empty, [] ) (List.indexedMap Tuple.pair blocks)

        flush pending rows =
            if List.isEmpty pending then rows else activity name pending ++ rows

        render ( i, b ) ( pending, rows ) =
            if b.content.kind == "TEXT" then
                ( [], dialogue editing paths b :: flush pending rows )

            else
                ( Entry b (Dict.get i results |> Maybe.withDefault [] |> List.reverse) :: pending, rows )

        ( first, rest ) =
            List.foldl render ( [], [] ) reversed
    in
    flush first rest


{-| Render to Elm nodes, never HTML strings. The default renderer has no
allowed HTML tags. Unsupported markup falls back to literal text.
-}
prose : Bool -> Related.Index -> String -> Html msg
prose editing paths body =
    let
        base =
            Markdown.defaultHtmlRenderer

        link info children =
            case Url.fromString info.destination of
                Just _ ->
                    -- Only absolute HTTP(S) links, and only on explicit navigation.
                    a [ href info.destination, attribute "rel" "noreferrer noopener", attribute "target" "_blank" ] children

                Nothing ->
                    -- Allow local citations, not arbitrary relative URLs.
                    case String.split "?turn=" info.destination of
                        [ path, number ] ->
                            let
                                name = String.dropLeft (String.length "/conversations/") path
                            in
                            if path == url (Thread name) && name /= "" && String.all (\c -> Char.isAlphaNum c || c == '-') name && String.toInt number /= Nothing then
                                a (href info.destination :: Related.protect editing) children

                            else
                                span [] children

                        _ ->
                            span [] children

        -- Delay rendering until we know whether we're already inside a
        -- Markdown link. Never nest anchors or rewrite the Markdown source.
        childrenOf enabled =
            List.map (\child -> child enabled)

        wrap tag children enabled =
            tag (childrenOf enabled children)

        leaf content enabled =
            if enabled then Related.inline editing paths content else [ text content ]

        renderer =
            { text = \str enabled -> span [] (leaf str enabled)
            , codeSpan = \str enabled -> Html.code [] (leaf str enabled)
            , link = \info children _ -> link info (childrenOf False children)
            , image = \image _ -> text image.alt
            , paragraph = wrap base.paragraph
            , strong = wrap base.strong
            , emphasis = wrap base.emphasis
            , strikethrough = wrap base.strikethrough
            , heading = \h enabled -> base.heading { level = h.level, rawText = h.rawText, children = childrenOf enabled h.children }
            , blockQuote = wrap base.blockQuote
            , hardLineBreak = always base.hardLineBreak
            , thematicBreak = always base.thematicBreak
            , unorderedList = \items enabled -> base.unorderedList (List.map (\(Block.ListItem task kids) -> Block.ListItem task (childrenOf enabled kids)) items)
            , orderedList = \start items enabled -> Html.ol [ Html.Attributes.start start ] (List.map (childrenOf enabled >> Html.li []) items)
            , codeBlock = \code _ -> Html.pre [ class "chat-code" ] [ Html.code [] [ text code.body ] ]
            , table = \children enabled -> div [ class "chat-table" ] [ Html.table [] (childrenOf enabled children) ]
            , tableHeader = wrap base.tableHeader
            , tableBody = wrap base.tableBody
            , tableRow = wrap base.tableRow
            , tableCell = base.tableCell >> wrap
            , tableHeaderCell = base.tableHeaderCell >> wrap
            , html = Markdown.Html.oneOf []
            }

        -- elm-markdown merges inline tokens recursively. Bound both the input
        -- and potential tokens before parsing: a dense JSON paste can otherwise
        -- overflow the JS stack instead of returning a parse error.
        delimiter c =
            String.contains (String.fromChar c) "[]`*_~<>\n\u{000D}"
    in
    if String.length body > 32768 || String.length (String.filter delimiter body) > 512 then
        Ui.textLines body

    else
        case Markdown.Parser.parse body |> Result.toMaybe |> Maybe.andThen (Markdown.render renderer >> Result.toMaybe) of
            Just (first :: rest) ->
                div [ class "prose markdown" ] (childrenOf True (first :: rest))

            _ ->
                -- Even a successful parse can consume a whole log line as a
                -- link definition, or discard an HTML comment.
                Ui.textLines body


count : Int -> String -> String
count n noun =
    String.fromInt n ++ " " ++ noun ++ (if n == 1 then "" else "s")


activity : String -> List Entry -> List (Html Msg)
activity name entries =
    let
        calls =
            List.filter (\entry -> entry.block.content.kind == "TOOL_CALL") entries

        errors =
            entries
                |> List.concatMap (\entry -> entry.block :: entry.results)
                |> List.filter (\b -> b.content.kind == "TOOL_RESULT" && b.content.errored)
                |> List.length

        details =
            List.map (entryView name) entries
    in
    if List.isEmpty calls then
        details

    else
        [ Html.details [ class "chat-activity" ]
            (Html.summary [ onClick (Reading name False) ]
                [ Ui.icon Icon.chevronRight
                , text ("Worked through " ++ count (List.length calls) "tool call")
                , Ui.when (errors > 0) (span [ class "errored" ] [ text (" · " ++ count errors "error") ])
                ]
                :: details
            )
        ]


entryView : String -> Entry -> Html Msg
entryView name { block, results } =
    let
        literal b =
            let
                hit =
                    if Maybe.map .kind b.hit == Just "tool" then Nothing else b.hit
            in
            Html.pre [] (Search.highlight hit (String.join "\n" (List.filter ((/=) "") [ b.content.arguments, b.content.text ])))

        nameHit =
            if Maybe.map .kind block.hit == Just "tool" then block.hit else Nothing

        detail kind label body =
            Html.details [ class ("chat-detail " ++ kind) ]
                (Html.summary [ onClick (Reading name False) ] (Ui.icon Icon.chevronRight :: Search.highlight nameHit label) :: body)

        output result =
            div []
                [ if result.content.errored then span [ class "errored" ] [ text "Error" ] else text "Result"
                , literal result
                ]

        tool =
            if block.content.toolName == "" then "Tool call" else block.content.toolName
    in
    case block.content.kind of
        "THINKING" ->
            detail "reasoning" "Reasoning" [ literal block ]

        "TOOL_CALL" ->
            let
                failed =
                    List.any (.content >> .errored) results
            in
            detail (if failed then "errored" else "")
                (if failed then tool ++ " · Error" else tool)
                (div [] [ text "Arguments", literal block ]
                    :: (if List.isEmpty results then
                            [ div [] [ text "No result recorded" ] ]

                        else
                            List.map output results
                       )
                )

        "TOOL_RESULT" ->
            detail (if block.content.errored then "errored" else "")
                ((if block.content.errored then "Error " else "Result ") ++ block.content.callId)
                [ literal block ]

        _ ->
            detail "" block.content.kind [ literal block ]
