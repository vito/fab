module Page.Workstream exposing (Model, Msg, init, reload, update, view)

{-| A workstream: where it is, its agents (with their transcripts, and
your pause, resume, stop and messages), what happened, what needs you, and what
it delivered.
-}

import Images
import Api exposing (Agent, AgentDetail, FeedEntry, Need, Note, WorkstreamDetail)
import Browser.Dom as Dom
import Delete
import Dict exposing (Dict)
import Discuss
import Html exposing (Html, a, b, button, details, div, h1, input, p, pre, span, summary, text)
import Html.Attributes exposing (attribute, class, classList, disabled, href, id, placeholder, rel, target, title, type_, value)
import Html.Events exposing (onClick, onInput, onSubmit)
import Html.Keyed as Keyed
import Icon
import Page.Findings as Findings
import Page.Memory as Memory
import Page.Results as Results
import Json.Decode as D
import Json.Encode as E
import Needs
import Process
import Prose
import Set exposing (Set)
import Shared exposing (Shared)
import Task
import Ui exposing (Tone(..))
import When


type alias Model =
    { id : String
    , readSequence : Int
    , lastRead : Dict String Int
    , steerRequest : Int
    , steerEditedSinceSend : Bool
    , abandon : Abandon
    , upgrade : Upgrade
    , upgradeRequest : Int
    , tickRequest : Int
    , detail : Maybe WorkstreamDetail
    , gone : Bool
    , error : String
    , notes : List Note
    , needs : List Need
    , queues : List Api.Queue
    , blockers : Dict String Note
    , cards : Needs.Model
    , results : Results.Model
    , findings : Findings.Model
    , delete : Delete.Model
    , open : Set String
    , transcripts : Dict String (Result String AgentDetail)
    , messages : Dict String String
    , agentStatus : Dict String String
    , pending : Set String
    , confirmStop : Maybe String
    , steer : String
    , steerStatus : SteerStatus
    , raw : Bool
    , menu : Bool
    , notice : String
    }


type SteerStatus
    = Idle
    | Sending
    | Receipt String


type Abandon
    = Hidden
    | LoadingPreview
    | Preview Api.AbandonPreview
    | Abandoning
    | AbandonError String


type Upgrade
    = Checking
    | Available String
    | Unavailable String
    | Upgrading
    | Upgraded String
    | UpgradeFailed String


type Read
    = GotDetail (Result Api.Error WorkstreamDetail)
    | GotFindings (Result Api.Error ( List Api.Finding, List String ))
    | GotNotes (Result Api.Error (List Note))
    | GotNeeds (Result Api.Error (List Need))
    | GotQueues (Result Api.Error (List Api.Queue))
    | GotBlocker String (Result Api.Error Api.NoteHistory)
    | GotTranscript String (Result Api.Error AgentDetail)


type Msg
    = Loaded Int Read
    | ResultMsg Results.Msg
    | Review Findings.Msg
    | CheckedUpgrade Int (Result Api.Error String)
    | UpgradeSession
    | GotUpgrade (Result Api.Error String)
    | ToggleTranscript String
    | SetMessage String String
    | SendMessage String Bool
    | Sent String (Result Api.Error Api.SendResult)
    | Pause Agent
    | Resume Agent
    | Stop Agent
    | CancelStop
    | Verbed Agent String (Result Api.Error String)
    | SetSteer String
    | SendSteer
    | DismissSteerStatus
    | Steered Int (Result Api.Error ())
    | ToggleRaw
    | ToggleMenu
    | Tick
    | Ticked Int (Result Api.Error ())
    | OpenDelete
    | OpenAbandon
    | CancelAbandon
    | GotPreview (Result Api.Error Api.AbandonPreview)
    | ConfirmAbandon
    | GotAbandon (Result Api.Error ())
    | NeedsMsg Needs.Msg
    | DeleteMsg Delete.Msg
    | NoOp


init : Shared -> String -> Maybe String -> ( Model, Cmd Msg )
init _ wsId agent =
    let
        model =
            { id = wsId
            , readSequence = 0
            , lastRead = Dict.empty
            , steerRequest = 0
            , steerEditedSinceSend = False
            , upgrade = Checking
            , upgradeRequest = 0
            , tickRequest = 0
            , detail = Nothing
            , gone = False
            , error = ""
            , notes = []
            , needs = []
            , queues = []
            , blockers = Dict.empty
            , cards = Needs.init
            , results = Results.init
            , findings = Findings.inline wsId
            , delete = Delete.init
            , abandon = Hidden
            , open = Maybe.map Set.singleton agent |> Maybe.withDefault Set.empty
            , transcripts = Dict.empty
            , messages = Dict.empty
            , agentStatus = Dict.empty
            , pending = Set.empty
            , confirmStop = Nothing
            , steer = ""
            , steerStatus = Idle
            , raw = False
            , menu = False
            , notice = ""
            }
    in
    reload model |> withCmd (Maybe.map scrollTo agent |> Maybe.withDefault Cmd.none)


withCmd : Cmd Msg -> ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
withCmd extra ( model, cmd ) =
    ( model, Cmd.batch [ extra, cmd ] )


scrollTo : String -> Cmd Msg
scrollTo handle =
    Process.sleep 300
        |> Task.andThen (\_ -> Dom.getElement ("agent-" ++ handle))
        |> Task.andThen (\e -> Dom.setViewport 0 (e.element.y - 96))
        |> Task.attempt (\_ -> NoOp)


reload : Model -> ( Model, Cmd Msg )
reload model =
    let
        transcripts =
            Set.toList model.open |> List.map (\h -> Api.getAgent h (GotTranscript h))
    in
    startRead model <|
        Cmd.batch
            ([ Api.getWorkstream model.id GotDetail
             , Api.getNotes [ ( "scope", model.id ) ] GotNotes
             , Api.getNeeds model.id GotNeeds
             , Api.getPromptQueues GotQueues
             ]
                ++ transcripts
            )


startRead : Model -> Cmd Read -> ( Model, Cmd Msg )
startRead model cmd =
    let
        next =
            model.readSequence + 1
    in
    ( { model | readSequence = next }, Cmd.map (Loaded next) cmd )


openTranscript : String -> Model -> ( Model, Cmd Msg )
openTranscript h model =
    startRead { model | open = Set.insert h model.open } (Api.getAgent h (GotTranscript h))


transcriptKey : String -> String
transcriptKey h =
    "transcript:" ++ h


readKey : Read -> String
readKey response =
    case response of
        GotDetail _ ->
            "detail"

        GotFindings _ ->
            "findings"

        GotNotes _ ->
            "notes"

        GotNeeds _ ->
            "needs"

        GotQueues _ ->
            "queues"

        GotBlocker bid _ ->
            "blocker:" ++ bid

        GotTranscript h _ ->
            transcriptKey h


hasTarget : Model -> Bool
hasTarget model =
    not model.gone && Maybe.map (\d -> d.ws.id) model.detail == Just model.id


applyRead : Int -> Read -> Model -> ( Model, Cmd Msg )
applyRead request response model =
    case response of
        GotFindings result ->
            ( { model | findings = Findings.loaded result model.findings }, Cmd.none )

        GotDetail (Ok d) ->
            if d.ws.id /= model.id then
                ( { model | error = "Received a different workstream." }, Cmd.none )

            else
                ( { model | detail = Just d, gone = False, error = "" }
                , Maybe.map .blockedOn d.task
                    |> Maybe.withDefault []
                    |> List.map (\b -> Api.getNote b (GotBlocker b))
                    |> (::) (if (stateOf d.state).round.gate > 0 then Api.getFindings model.findings.applied GotFindings else Cmd.none)
                    |> Cmd.batch
                    |> Cmd.map (Loaded request)
                )

        GotDetail (Err e) ->
            if e.status == 404 then
                ( { model | gone = True }, Cmd.none )

            else
                ( { model | error = e.message }, Cmd.none )

        GotNotes (Ok ns) ->
            ( { model | notes = ns }, Cmd.none )

        GotNotes (Err _) ->
            ( model, Cmd.none )

        GotNeeds (Ok ns) ->
            ( { model | needs = ns, cards = Needs.sync ns model.cards }, Cmd.none )

        GotNeeds (Err _) ->
            ( model, Cmd.none )

        GotQueues (Ok qs) ->
            ( { model | queues = qs }, Cmd.none )

        GotQueues (Err _) ->
            ( model, Cmd.none )

        GotBlocker bid (Ok h) ->
            ( { model | blockers = Dict.insert bid h.note model.blockers }, Cmd.none )

        GotBlocker _ (Err _) ->
            ( model, Cmd.none )

        GotTranscript h r ->
            ( { model | transcripts = Dict.insert h (Result.mapError .message r) model.transcripts }, Cmd.none )


update : Shared -> Msg -> Model -> ( Model, Cmd Msg )
update shared msg model =
    case msg of
        Loaded request response ->
            -- A newer read in flight may never catch up with the feed. Only a
            -- newer response for this same resource makes this one obsolete.
            let
                key =
                    readKey response
            in
            if request > Maybe.withDefault 0 (Dict.get key model.lastRead) then
                applyRead request response { model | lastRead = Dict.insert key request model.lastRead }

            else
                ( model, Cmd.none )

        ResultMsg sub ->
            ( { model | results = Results.update sub model.results }, Cmd.none )

        Review sub ->
            let
                ( findings, cmd ) =
                    Findings.update shared sub model.findings

                next =
                    { model | findings = findings }
            in
            if model.findings.busy && not findings.busy && findings.error == "" then
                -- Invalidate only finding reads begun before the link committed.
                reload { next | lastRead = Dict.insert "findings" model.readSequence model.lastRead }

            else
                ( next, Cmd.map Review cmd )

        ToggleTranscript h ->
            if Set.member h model.open then
                -- Discard outstanding reads even if reopened before they arrive.
                ( { model
                    | open = Set.remove h model.open
                    , lastRead = Dict.insert (transcriptKey h) model.readSequence model.lastRead
                  }
                , Cmd.none
                )

            else
                openTranscript h model

        SetMessage h s ->
            ( { model | messages = Dict.insert h s model.messages }, Cmd.none )

        SendMessage h resume ->
            let
                t =
                    String.trim (Dict.get h model.messages |> Maybe.withDefault "")
            in
            if t == "" then
                ( model, Cmd.none )

            else
                startAction model h (if resume then "Sending and resuming…" else "Sending…") (Api.sendToAgent h t resume (Sent h))

        Sent h (Ok result) ->
            -- Even on a partial failure the message is already in the mailbox.
            finishAction { model | messages = Dict.remove h model.messages } h (sendStatus result)

        Sent h (Err e) ->
            finishAction model h e.message

        Pause ag ->
            startAction model ag.handle "Pausing…" (Api.agentVerb "pause" ag.handle (Verbed ag "pause"))

        Resume ag ->
            startAction model ag.handle "Resuming…" (Api.agentVerb "resume" ag.handle (Verbed ag "resume"))

        Stop ag ->
            if model.confirmStop == Just ag.handle then
                startAction model ag.handle "Stopping…" (Api.agentVerb "stop" ag.handle (Verbed ag "stop"))

            else
                ( { model | confirmStop = Just ag.handle }, Cmd.none )

        CancelStop ->
            ( { model | confirmStop = Nothing }, Cmd.none )

        Verbed ag verb (Ok _) ->
            finishAction model ag.handle
                (case verb of
                    "pause" ->
                        "Paused. Use Resume to continue, or Send & resume in the transcript to add guidance."

                    "resume" ->
                        "Resumed without sending a new message."

                    _ ->
                        "Stopped."
                )

        Verbed ag verb (Err e) ->
            finishAction model ag.handle ("Could not " ++ verb ++ ": " ++ e.message)

        SetSteer s ->
            ( { model | steer = s, steerEditedSinceSend = True }, Cmd.none )

        DismissSteerStatus ->
            ( { model | steerStatus = Idle }, Cmd.none )

        SendSteer ->
            if not (hasTarget model) || String.trim model.steer == "" then
                ( model, Cmd.none )

            else
                let
                    next =
                        model.steerRequest + 1
                in
                ( { model | steerStatus = Sending, steerRequest = next, steerEditedSinceSend = False }
                , Api.steer model.id (String.trim model.steer) (Steered next)
                )

        Steered request result ->
            if request /= model.steerRequest then
                ( model, Cmd.none )

            else
                case result of
                    Ok () ->
                        reload
                            { model
                                | steer = if model.steerEditedSinceSend then model.steer else ""
                                , steerStatus = Receipt "Sent to the factory."
                            }

                    Err e ->
                        ( { model | steerStatus = Receipt e.message }, Cmd.none )

        ToggleRaw ->
            ( { model | raw = not model.raw }, Cmd.none )

        ToggleMenu ->
            if not model.menu && model.upgrade /= Upgrading && Maybe.map .session model.detail == Just "held" then
                ( { model | menu = True, upgrade = Checking, upgradeRequest = model.upgradeRequest + 1 }
                , Api.previewUpgrade model.id (CheckedUpgrade (model.upgradeRequest + 1))
                )

            else
                ( { model | menu = not model.menu }, Cmd.none )

        CheckedUpgrade request result ->
            if request /= model.upgradeRequest || model.upgrade /= Checking then
                ( model, Cmd.none )

            else
                case result of
                    Ok generation ->
                        ( { model | upgrade = Available generation }, Cmd.none )

                    Err e ->
                        ( { model | upgrade = Unavailable e.message }, Cmd.none )

        UpgradeSession ->
            case model.upgrade of
                Available generation ->
                    ( { model | menu = False, upgrade = Upgrading }, Api.upgradeSession model.id generation GotUpgrade )

                _ ->
                    ( model, Cmd.none )

        GotUpgrade result ->
            case result of
                Ok trace ->
                    reload { model | upgrade = Upgraded trace }

                Err e ->
                    reload { model | upgrade = UpgradeFailed e.message }

        Tick ->
            if hasTarget model then
                ( { model | menu = False, notice = "Stepping…", tickRequest = model.tickRequest + 1 }
                , Api.tick model.id (Ticked (model.tickRequest + 1))
                )

            else
                ( model, Cmd.none )

        Ticked request result ->
            if request /= model.tickRequest then
                ( model, Cmd.none )

            else
                case result of
                    Ok () ->
                        reload { model | notice = "" }

                    Err e ->
                        ( { model | notice = e.message }, Cmd.none )

        OpenAbandon ->
            ( { model | menu = False, abandon = LoadingPreview }, Api.previewAbandon model.id GotPreview )

        CancelAbandon ->
            ( { model | abandon = Hidden }, Cmd.none )

        GotPreview result ->
            case result of
                Ok preview ->
                    ( { model | abandon = Preview preview }, Cmd.none )

                Err e ->
                    ( { model | abandon = AbandonError e.message }, Cmd.none )

        ConfirmAbandon ->
            case model.abandon of
                Preview preview ->
                    ( { model | abandon = Abandoning }, Api.abandon model.id preview GotAbandon )

                _ ->
                    ( model, Cmd.none )

        GotAbandon result ->
            case result of
                Ok _ ->
                    reload { model | abandon = Hidden }

                Err e ->
                    reload { model | abandon = AbandonError e.message }

        OpenDelete ->
            if hasTarget model then
                handleOut shared (Needs.Delete "workstream" model.id) ( { model | menu = False }, Cmd.none )

            else
                ( model, Cmd.none )

        NeedsMsg m ->
            let
                ( cards, cmd, outs ) =
                    Needs.update m model.cards
            in
            List.foldl (handleOut shared) ( { model | cards = cards }, Cmd.map NeedsMsg cmd ) outs

        DeleteMsg m ->
            let
                ( d, cmd, out ) =
                    Delete.update m model.delete

                next =
                    { model | delete = d }
            in
            case out of
                Just (Delete.Gone "workstream" root) ->
                    ( next, Ui.navigate shared.key (Api.scopeHref (parentOf root)) )

                Just (Delete.Gone _ _) ->
                    reload next

                _ ->
                    ( next, Cmd.map DeleteMsg cmd )

        NoOp ->
            ( model, Cmd.none )


handleOut : Shared -> Needs.Out -> ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
handleOut shared out ( model, cmd ) =
    case out of
        Needs.Reload ->
            reload model |> withCmd cmd

        Needs.ShowAgent ws handle ->
            if ws == model.id then
                openTranscript handle model
                    |> withCmd cmd
                    |> withCmd (scrollTo handle)

            else
                ( model, Cmd.batch [ cmd, Ui.navigate shared.key (Api.wsHref ws ++ "?agent=" ++ handle) ] )

        Needs.Delete kind root ->
            let
                ( d, dcmd ) =
                    Delete.open kind root model.delete
            in
            ( { model | delete = d }, Cmd.batch [ cmd, Cmd.map DeleteMsg dcmd ] )


parentOf : String -> String
parentOf id =
    String.split "/" id |> List.reverse |> List.drop 1 |> List.reverse |> String.join "/"



-- STATE: what the page reads of the factory's state


type alias Gate =
    { round : Int, verdict : String, report : String, head : String, attention : String, claims : Dict Int String }


type alias FindingAnswer =
    { round : Int, finding : Int, status : String, commit : String, note : String }


type alias State =
    { prs : List Api.Pull
    , round : Api.Rounds
    , gates : List Gate
    , answers : List FindingAnswer
    , report : String
    , resultEvidence : List String
    }


stateOf : D.Value -> State
stateOf v =
    let
        str k =
            D.oneOf [ D.field k (D.nullable D.string) |> D.map (Maybe.withDefault ""), D.succeed "" ]

        int k =
            D.oneOf [ D.field k (D.nullable D.int) |> D.map (Maybe.withDefault 0), D.succeed 0 ]

        listOf k item =
            D.oneOf [ D.field k (D.nullable (D.list item)) |> D.map (Maybe.withDefault []), D.succeed [] ]

        pullDec =
            D.map8 (\repo branch base layer title_ number url ( state, draft ) -> { repo = repo, branch = branch, base = base, layer = layer, title = title_, number = number, url = url, state = state, draft = draft })
                (str "repo")
                (str "branch")
                (str "base")
                (int "layer")
                (str "title")
                (int "number")
                (str "url")
                (D.map2 Tuple.pair (str "state") (D.oneOf [ D.field "draft" D.bool, D.succeed False ]))

        claims =
            D.oneOf
                [ D.at [ "review", "findings" ] (D.list (D.map2 Tuple.pair (int "number") (str "claim"))) |> D.map Dict.fromList
                , D.succeed Dict.empty
                ]

        gate =
            D.map6 Gate (int "round") (str "verdict") (str "report") (str "head") (D.oneOf [ D.field "review" (str "attention"), D.succeed "" ]) claims

        dec =
            D.map6 State
                (listOf "prs" pullDec |> D.map (List.filter (\pr -> pr.number > 0)))
                (D.oneOf [ D.field "round" (D.map2 Api.Rounds (int "build") (int "gate")), D.succeed { build = 0, gate = 0 } ])
                (D.map2 (++) (listOf "gates" gate) (listOf "incomplete" gate))
                (listOf "answers" (D.map5 FindingAnswer (int "round") (int "finding") (str "status") (str "commit") (str "note")))
                (D.oneOf [ D.field "report" (str "status"), D.succeed "" ])
                (listOf "resultEvidence" D.string)
    in
    D.decodeValue dec v |> Result.withDefault { prs = [], round = { build = 0, gate = 0 }, gates = [], answers = [], report = "", resultEvidence = [] }



-- VIEW


view : Shared -> Model -> { title : String, body : List (Html Msg) }
view shared model =
    { title = model.id ++ " · fab"
    , body =
        [ if model.gone then
            div [ class "gone" ]
                [ Ui.icon Icon.ban
                , h1 [] [ text "No such workstream" ]
                , p [ class "muted" ] [ Ui.mono model.id, text " is not here. It may have moved or been deleted." ]
                , div [ class "row" ]
                    [ a [ class "btn", href (Api.scopeHref (parentOf model.id)) ] [ Ui.icon Icon.folderTree, text "Its scope" ]
                    , a [ class "btn", href "/" ] [ Ui.icon Icon.house, text "Home" ]
                    ]
                ]

          else
            case model.detail of
                Nothing ->
                    if model.error /= "" then
                        Ui.errorBanner model.error

                    else
                        Ui.loading

                Just d ->
                    page shared model d
        , Html.map DeleteMsg (Delete.view model.delete)
        ]
    }


page : Shared -> Model -> WorkstreamDetail -> Html Msg
page shared model d =
    let
        st =
            withSubmissions d.delivery (stateOf d.state)

        ( results, context ) =
            Results.splitNotes model.id model.notes
    in
    div []
        [ header shared model d st
        , div [ class "layout" ]
            [ div [ class "main" ]
                [ Ui.when (d.ws.error /= "") (Ui.errorBanner d.ws.error)
                , Ui.when (d.ws.phase /= "abandoned") (steerBox model)
                , Html.map ResultMsg (Results.view model.results d st.report results)
                , agentsSection shared model d
                , activity shared model d
                ]
            , Html.aside [ class "rail" ]
                [ Ui.section { icon = Icon.inbox, title = "Needs you", count = if List.isEmpty model.needs then Nothing else Just (List.length model.needs), aside = [] }
                    [ Html.map NeedsMsg (Needs.view shared.clock { showWs = False, emptyText = "Nothing needs you here." } model.needs model.cards) ]
                , blockedBy d model
                , taskEvidence d.task st.prs
                , delivery d st
                , gates model.findings d st
                , case List.filter (\g -> g.round == st.round.gate && g.attention /= "") st.gates of
                    g :: _ ->
                        Ui.when
                            ((List.member d.ws.phase [ "deliver", "done" ]
                                || (d.ws.phase == "failed" && D.decodeValue (D.at [ "failure", "phase" ] D.string) d.state == Ok "deliver"))
                                && (model.findings.loadError /= "" || Maybe.map (Tuple.first >> List.isEmpty) model.findings.results == Just True)
                            )
                            (Ui.section
                                { icon = Icon.shieldCheck
                                , title = if g.verdict == "BLOCK" then "Unresolved at draft delivery" else "Review advisories"
                                , count = Nothing
                                , aside = [ Ui.pill (if g.verdict == "BLOCK" then Red else Yellow) [] [ text ("Round " ++ String.fromInt g.round ++ " · " ++ g.verdict) ] ]
                                }
                                [ pre [ class "code" ] [ text g.attention ] ]
                            )

                    [] ->
                        Ui.none
                , notesSection { model | notes = context }
                , detailsSection shared model d
                ]
            ]
        ]


header : Shared -> Model -> WorkstreamDetail -> State -> Html Msg
header shared model d st =
    let
        w =
            d.ws

        ended =
            List.member w.phase [ "done", "failed", "abandoned" ]

        elapsed =
            When.duration ((if ended then w.updatedAt else shared.clock.now) - w.createdAt)

        own =
            List.filter (\s -> not s.housekeeping && s.traceId /= "") d.sessions

        current =
            case List.filter (\s -> s.endedAt == Nothing) own |> List.reverse of
                s :: _ ->
                    Just s

                [] ->
                    if d.session == "held" then
                        Nothing

                    else
                        List.reverse own |> List.head
    in
    div [ class "page-head" ]
        [ div [ class "page-crumbs" ] [ Ui.crumbs w.id ]
        , div [ class "page-title-row" ]
            [ h1 [ class "page-title" ] [ text w.title ]
            , Ui.phasePill w.phase
            , Needs.waitingOn w
            , case d.task of
                Just t ->
                    Ui.when (List.any (\bid -> not (List.member bid w.waitingOn)) t.blockedOn) (Ui.pill Red [ title ("blocked on " ++ String.join ", " t.blockedOn) ] [ Ui.icon Icon.ban, text "blocked" ])

                Nothing ->
                    Ui.none
            , span [ class "grow" ] []
            , Ui.when (List.member w.phase [ "failed", "deliver" ] || (w.phase == "build" && not (List.isEmpty w.waitingOn)) || (w.phase == "gate" && List.any (\q -> q.kind == "gate-cap") d.questions))
                (Ui.btn "ghost" [ onClick OpenAbandon, disabled (model.abandon /= Hidden) ] [ Ui.icon Icon.circleStop, text "Abandon…" ])
            , Discuss.past w.id
            , Discuss.link "workstream" w.id
            , case current |> Maybe.andThen (\s -> Api.cloudUrl d.cloud s.traceId "") of
                Just url ->
                    a [ class "btn btn-ghost", href url, target "_blank", rel "noopener", title "its session's trace in Dagger Cloud" ] [ Ui.icon Icon.cloud, text "Trace" ]

                Nothing ->
                    Ui.none
            , div [ class "menu-wrap" ]
                [ Ui.btn "ghost" [ class "btn-icon", onClick ToggleMenu, attribute "aria-label" "more", title "More" ] [ Ui.icon Icon.ellipsis ]
                , Ui.when model.menu (div [ class "menu-backdrop", onClick ToggleMenu ] [])
                , Ui.when model.menu
                    (div [ class "menu" ]
                        [ Ui.when (w.phase /= "abandoned") (button [ type_ "button", class "menu-item", onClick Tick, id "tick", title "Step the factory now, as the ticker would" ] [ Ui.icon Icon.refreshCw, text "Tick" ])
                        , a [ class "menu-item", href (Api.scopeHref w.id) ] [ Ui.icon Icon.folderTree, text "Scope" ]
                        , a [ class "menu-item", href (Api.memoryHref [ ( "scope", w.id ) ]) ] [ Ui.icon Icon.brain, text "Notes" ]
                        , button [ type_ "button", class "menu-item danger", onClick OpenDelete, id "delete" ] [ Ui.icon Icon.trash2, text "Delete…" ]
                        , Ui.when (d.session == "held") (upgradeMenu model.upgrade)
                        ]
                    )
                ]
            ]
        , div [ class "page-sub" ]
            (List.filter ((/=) Ui.none)
                [ Ui.when (w.repo /= "") (span [] [ Ui.icon Icon.gitBranch, text (w.repo ++ (if w.base == "" then "" else " ← " ++ w.base)) ])
                , if w.model == "" then
                    span [ class "faint", title "its agents converse with the engine's configured default model" ] [ Ui.icon Icon.bot, text "default model" ]

                  else
                    span [ title "the model its agents (builders, the gate, the reporter) converse with" ]
                        [ Ui.icon Icon.bot, Ui.mono w.model, Ui.when (w.provider /= "") (text (" via " ++ w.provider)) ]
                , span [ title ("started " ++ When.local shared.clock.zone w.createdAt) ] [ Ui.icon Icon.clock, text ((if ended then "ran " else if List.isEmpty w.waitingOn then "running " else "elapsed ") ++ elapsed) ]
                , case d.parents of
                    p :: _ ->
                        a [ href (Api.wsHref p), title "the workstream it is part of" ] [ Ui.icon Icon.layers, text ("part of " ++ p) ]

                    [] ->
                        Ui.none
                ]
                ++ List.map Ui.prChip st.prs
            )
        , if w.phase == "abandoned" then
            p [ class "muted" ] [ text "Task dropped. This workstream cannot be restarted." ]

          else
            stepper w.phase st.round (st.resultEvidence /= [])
        , abandonPanel model.abandon
        , instructions d
        , Ui.when (model.notice /= "") (div [ class "hint" ] [ text model.notice ])
        , case model.upgrade of
            Upgrading ->
                div [ class "hint" ] [ text "Checking and replacing this session…" ]

            Upgraded trace ->
                div [ class "hint" ]
                    [ text "Session upgraded. No work started. "
                    , if trace == "" then
                        text "New trace unavailable."

                      else
                        Ui.cloudLink d.cloud trace "" "New session trace" |> Maybe.withDefault (Ui.mono trace)
                    ]

            UpgradeFailed reason ->
                Ui.errorBanner ("Session upgrade: " ++ reason)

            _ ->
                Ui.none
        ]


-- The TASK and workstream keep the launch request. Only factory state
-- tells us the effective brief. Use event boundaries for Markdown only
-- when the complete sequence agrees: a steer can quote the delimiter,
-- and the ledger may have advanced since the state was read.
instructions : WorkstreamDetail -> Html Msg
instructions d =
    let
        original =
            String.trim d.ws.brief

        current =
            D.decodeValue (D.at [ "workstream", "brief" ] D.string) d.state |> Result.toMaybe |> Maybe.map String.trim

        steers =
            List.map String.trim d.steers |> List.filter ((/=) "")

        combined =
            String.trim (d.ws.brief ++ String.concat (List.map (\s -> "\n\nSteer from the owner: " ++ s) steers))

        section label body =
            div [ class "instruction" ]
                [ div [ class "instruction-label" ] [ text label ]
                , if body == "" then span [ class "muted" ] [ text "No additional instructions." ] else Prose.markdown body
                ]

        request =
            section (if original == "" then "Original request · title only" else "Original request") original

        ( status, parts ) =
            case current of
                Nothing ->
                    ( "Factory brief unavailable", [ request ] )

                Just brief ->
                    if brief == original then
                        ( if brief == "" then "Title only" else "Original request", [ request ] )

                    else if brief == combined then
                        ( Ui.plural (List.length steers) "steer"
                        , request :: List.indexedMap (\i -> section ("Steer " ++ String.fromInt (i + 1))) steers
                        )

                    else
                        ( "Updated", [ request, section "Current factory brief" brief ] )

        taskLink =
            case d.task of
                Just n ->
                    a [ class "task-link", href (Api.readHref n.id) ]
                        [ Ui.icon Icon.listTodo
                        , text (if n.evidence /= [] then "Task & evidence" else if Api.hasBody n.text then "Read task" else "Task · title only")
                        ]

                Nothing ->
                    Ui.none
    in
    div [ class "instructions card" ]
        [ details []
            [ summary []
                [ Ui.icon Icon.chevronRight
                , Html.strong [] [ text (if current == Nothing then "Original request" else "Current factory brief") ]
                , span [ class "muted" ] [ text status ]
                ]
            , div [ class "instruction-body" ] parts
            ]
        , taskLink
        ]


upgradeMenu : Upgrade -> Html Msg
upgradeMenu upgrade =
    let
        hint explanation =
            div [ class "hint" ] [ text explanation ]
    in
    div [ class "menu-upgrade" ]
        (case upgrade of
            Available _ ->
                [ button [ type_ "button", class "menu-item", onClick UpgradeSession ] [ Ui.icon Icon.layers, text "Upgrade session" ]
                , hint "Replace this session and end its agents. Keeps pushed work and open questions. No retry."
                ]

            Checking ->
                [ hint "Checking session…" ]

            Unavailable reason ->
                [ hint ("Can’t upgrade session: " ++ reason) ]

            _ ->
                []
        )


stepper : String -> Api.Rounds -> Bool -> Html msg
stepper phase r withResults =
    let
        order =
            if withResults then
                [ "intake", "build", "done" ]

            else
                Ui.mainPhases

        at =
            List.indexedMap Tuple.pair order |> List.filter (\( _, p ) -> p == phase) |> List.head |> Maybe.map Tuple.first

        roundOf p =
            if p == "build" && r.build > 0 then
                "round " ++ String.fromInt r.build

            else if p == "gate" && r.gate > 0 then
                "round " ++ String.fromInt r.gate

            else
                ""
    in
    div [ class "stepper", classList [ ( "failed", phase == "failed" ) ] ]
        (List.indexedMap
            (\i p ->
                let
                    stateClass =
                        case at of
                            Just n ->
                                if i < n || phase == "done" then
                                    "step-done"

                                else if i == n then
                                    "step-current"

                                else
                                    "step-todo"

                            Nothing ->
                                "step-todo"
                in
                div [ class "step", class stateClass ]
                    [ span [ class "step-dot" ]
                        [ if stateClass == "step-done" then
                            Ui.icon Icon.check

                          else
                            Ui.icon (Ui.phaseIcon p)
                        ]
                    , span [ class "step-label" ] [ text (Ui.phaseLabel p) ]
                    , Ui.when (roundOf p /= "") (span [ class "step-round" ] [ text (roundOf p) ])
                    ]
            )
            order
            ++ (if phase == "failed" then
                    [ div [ class "step step-failed" ] [ span [ class "step-dot" ] [ Ui.icon Icon.circleX ], span [ class "step-label" ] [ text "Failed" ] ] ]

                else
                    []
               )
        )


abandonPanel : Abandon -> Html Msg
abandonPanel state =
    let
        cancel = Ui.btn "ghost" [ onClick CancelAbandon ] [ text "Cancel" ]

        pull pr =
            div [ class "row" ]
                [ Ui.pill (if pr.closable then Orange else Muted) []
                    [ text (if pr.closable then "Close draft" else if pr.state == "OPEN" then "Ready for review" else pr.state) ]
                , a [ href pr.url, target "_blank", rel "noopener" ] [ text (pr.repo ++ "#" ++ String.fromInt pr.number) ]
                , Ui.mono pr.branch
                ]
    in
    case state of
        Hidden ->
            Ui.none

        LoadingPreview ->
            p [ class "muted" ] [ text "Checking delivery PRs…" ]

        Abandoning ->
            p [ class "muted" ] [ text "Rechecking and abandoning…" ]

        AbandonError reason ->
            div []
                [ Ui.errorBanner reason
                , div [ class "row" ] [ Ui.btn "ghost" [ onClick OpenAbandon ] [ text "Preview again" ], cancel ]
                ]

        Preview preview ->
            let
                blocked = List.any (\pr -> pr.state == "OPEN" && not pr.closable) preview.pulls
                close = List.any .closable preview.pulls
            in
            Ui.section { icon = Icon.circleStop, title = "Abandon this workstream?", count = Nothing, aside = [] }
                [ p [] [ text "This drops the task permanently. History, findings, results and branches stay. You won’t be able to retry or steer it." ]
                , Ui.when (not (List.isEmpty preview.questions))
                    (p [] [ text "Drop without answering: ", Ui.mono (String.join ", " preview.questions) ])
                , div [] (List.map pull preview.pulls)
                , Ui.when blocked (Ui.errorBanner "Close ready PRs on GitHub first, then preview again. No drafts will close yet.")
                , div [ class "row" ]
                    [ cancel
                    , if blocked then
                        Ui.btn "ghost" [ onClick OpenAbandon ] [ text "Preview again" ]

                      else
                        Ui.btn "danger" [ onClick ConfirmAbandon, Html.Attributes.style "white-space" "normal" ]
                            [ text (if close then "Close owned draft PRs and abandon" else "Abandon workstream") ]
                    ]
                ]


steerBox : Model -> Html Msg
steerBox model =
    Html.form [ class "steer", onSubmit SendSteer, attribute "autocomplete" "off", id "steer" ]
        [ Ui.icon Icon.navigation
        , input [ class "steer-input", placeholder "Steer this workstream: it goes into the brief and to the builder…", value model.steer, onInput SetSteer, attribute "aria-label" "steer" ] []
        , case model.steerStatus of
            Idle ->
                Ui.none

            Sending ->
                span [ class "hint" ] [ text "Sending…" ]

            Receipt receipt ->
                span [ class "hint" ]
                    [ span [ attribute "role" "status" ] [ text receipt ]
                    , Ui.btn "ghost" [ class "btn-icon btn-sm", onClick DismissSteerStatus, attribute "aria-label" "Dismiss Steer status" ] [ Ui.icon Icon.x ]
                    ]
        , Ui.btn "primary" [ type_ "submit", disabled (String.trim model.steer == "") ] [ Ui.icon Icon.send, text "Steer" ]
        ]



-- AGENTS


startAction : Model -> String -> String -> Cmd Msg -> ( Model, Cmd Msg )
startAction model h status cmd =
    if Set.member h model.pending then
        ( model, Cmd.none )

    else
        ( { model
            | pending = Set.insert h model.pending
            , confirmStop = Nothing
            , agentStatus = Dict.insert h status model.agentStatus
          }
        , cmd
        )


finishAction : Model -> String -> String -> ( Model, Cmd Msg )
finishAction model h status =
    reload { model | pending = Set.remove h model.pending, agentStatus = Dict.insert h status model.agentStatus }


deliveryLabel : String -> String -> String
deliveryLabel ref outcome =
    let
        label =
            case outcome of
                "QUEUED" ->
                    "Queued"

                "STARTED" ->
                    "Started a new turn"

                "STEERED" ->
                    "Steered the running turn"

                "" ->
                    "Accepted, delivery unknown"

                other ->
                    other
    in
    if ref == "" then
        label

    else
        label ++ " (" ++ ref ++ ")"


sendStatus : Api.SendResult -> String
sendStatus result =
    deliveryLabel result.ref result.delivery
        ++ (if result.resumeError /= "" then
                ". " ++ result.resumeError

            else if result.resumed then
                ". Agent resumed."

            else if result.delivery == "QUEUED" then
                ". If paused, use Resume to continue without sending again."

            else
                "."
           )


pausable : String -> Bool
pausable s =
    List.member s [ "", "RUNNING", "WAITING_INPUT", "IDLE" ]


gone : String -> Bool
gone s =
    List.member s [ "STOPPED", "LOST", "RELEASED" ]


agentsSection : Shared -> Model -> WorkstreamDetail -> Html Msg
agentsSection shared model d =
    Ui.section { icon = Icon.bot, title = "Agents", count = Just (List.length d.agents), aside = [] }
        [ if List.isEmpty d.agents then
            Ui.empty Icon.bot "No agents yet."

          else
            Keyed.node "div" [ class "agents card" ] (List.map (\ag -> ( ag.handle, agentRow shared model d ag )) (List.reverse d.agents))
        ]


agentRow : Shared -> Model -> WorkstreamDetail -> Agent -> Html Msg
agentRow shared model d ag =
    let
        isOpen =
            Set.member ag.handle model.open

        confirming =
            model.confirmStop == Just ag.handle

        busy =
            Set.member ag.handle model.pending
    in
    div [ class "agent", classList [ ( "open", isOpen ) ], id ("agent-" ++ ag.handle) ]
        [ div [ class "agent-row" ]
            [ button [ type_ "button", class "agent-toggle", onClick (ToggleTranscript ag.handle), attribute "aria-expanded" (if isOpen then "true" else "false"), attribute "data-transcript" ag.handle, title "transcript" ]
                [ Ui.icon (if isOpen then Icon.chevronDown else Icon.chevronRight)
                , Ui.avatar ag.role
                , span [ class "agent-name" ]
                    [ b [] [ text (Api.role ag) ]
                    , Ui.when (ag.name /= "") (span [ class "mono faint" ] [ text ag.name ])
                    ]
                ]
            , Ui.agentState ag.state
            , Ui.when ag.waiting (span [ class "faint small", title "fab waits for it to settle" ] [ text "fab waits on it" ])
            , span [ class "grow" ] []
            , Ui.timeAgo shared.clock ag.updatedAt
            , Ui.cloudLink d.cloud ag.traceId ag.spanId "the session it lives in" |> Maybe.withDefault Ui.none
            , Ui.when (pausable ag.state)
                (Ui.btn "ghost" [ class "btn-icon", disabled busy, onClick (Pause ag), title "Pause: interrupt this agent until you resume it." ] [ Ui.icon Icon.pause ])
            , Ui.when (ag.state == "PAUSED")
                (Ui.btn "" [ class "btn-sm", disabled busy, onClick (Resume ag), title "Resume this agent with any queued messages. Sends nothing new." ] [ Ui.icon Icon.play, text "Resume" ])
            , Ui.when (not (gone ag.state))
                (if confirming then
                    span [ class "confirm" ]
                        [ Ui.btn "danger" [ onClick (Stop ag), class "btn-sm" ] [ text "Stop it" ]
                        , Ui.btn "ghost" [ onClick CancelStop, class "btn-sm" ] [ text "Keep" ]
                        ]

                 else
                    Ui.btn "ghost" [ class "btn-icon stop", disabled busy, onClick (Stop ag), title "Stop: kill its turn and release it. A builder fab waits on fails the workstream, which asks you to retry or abandon." ] [ Ui.icon Icon.square ]
                )
            ]
        , Ui.when (ag.error /= "") (div [ class "agent-error" ] [ text ag.error ])
        , Ui.when confirming
            (div [ class "hint" ]
                [ text
                    ("Its turn is killed and its runtime released."
                        ++ (if ag.waiting && ag.role == "builder" then
                                " fab waits on it: the workstream fails and asks you to retry or abandon."

                            else
                                ""
                           )
                    )
                ]
            )
        , case Dict.get ag.handle model.agentStatus of
            Just s ->
                div [ class "hint", attribute "role" "status" ] [ text s ]

            Nothing ->
                Ui.none
        , Ui.when isOpen (transcriptView shared model ag)
        ]


transcriptView : Shared -> Model -> Agent -> Html Msg
transcriptView shared model ag =
    let
        paused =
            ag.state == "PAUSED"

        busy =
            Set.member ag.handle model.pending

        draft =
            Dict.get ag.handle model.messages |> Maybe.withDefault ""
    in
    div [ class "transcript", attribute "data-transcript-for" ag.handle ]
        [ case Dict.get ag.handle model.transcripts of
            Nothing ->
                Ui.loading

            Just (Err e) ->
                div [ class "hint" ] [ text e ]

            Just (Ok t) ->
                case t.messages of
                    Nothing ->
                        div [ class "hint" ] [ text (if t.messagesError == "" then "No transcript." else t.messagesError) ]

                    Just ms ->
                        div []
                            [ div [ class "transcript-meta" ]
                                [ text (Ui.plural (List.length ms) "message")
                                , case t.usage of
                                    Just u ->
                                        span [ title (String.fromInt u.input ++ " in · " ++ String.fromInt u.output ++ " out · " ++ String.fromInt u.cached ++ " cached") ] [ text (" · " ++ tokens u.total ++ " tokens") ]

                                    Nothing ->
                                        Ui.none
                                , Ui.when (t.storedAt > 0) (text (" · as kept " ++ When.ago shared.clock.now t.storedAt ++ " (its session has ended)"))
                                ]
                            , div [ class "messages" ] (List.map message ms)
                            ]
        , Ui.when (not (gone ag.state))
            (Html.form [ class "reply", onSubmit (SendMessage ag.handle paused) ]
                [ input
                    [ class "input"
                    , placeholder ("Message " ++ Api.role ag ++ " directly (the factory won't see it)…")
                    , value draft
                    , disabled busy
                    , onInput (SetMessage ag.handle)
                    , attribute "aria-label" ("message " ++ ag.handle)
                    ]
                    []
                , if paused then
                    Ui.btn "primary" [ type_ "submit", disabled (busy || String.trim draft == "") ] [ Ui.icon Icon.send, text "Send & resume" ]

                  else
                    button [ type_ "submit", class "reply-send", title "Send", disabled (busy || String.trim draft == "") ] [ Ui.icon Icon.send ]
                ]
            )
        ]


tokens : Int -> String
tokens n =
    if n >= 1000000 then
        String.fromFloat (toFloat (n // 100000) / 10) ++ "M"

    else if n >= 1000 then
        String.fromInt (n // 1000) ++ "k"

    else
        String.fromInt n


clip : Int -> String -> String
clip n s =
    if String.length s > n then
        String.left n s ++ "…"

    else
        s


message : Api.Transcript -> Html msg
message m =
    let
        r =
            String.toLower m.role
    in
    div [ class "msg", class ("msg-" ++ r) ]
        [ span [ class "msg-role" ] [ text r ]
        , div [ class "msg-body" ]
            (List.map
                (\bl ->
                    case bl.kind of
                        "TEXT" ->
                            div [ class "prose" ] [ text (clip 1600 bl.text) ]

                        "THINKING" ->
                            div [ class "msg-thinking" ] [ text (clip 400 bl.text) ]

                        "TOOL_CALL" ->
                            div [ class "msg-call mono" ] [ Ui.icon Icon.wrench, b [] [ text bl.toolName ], span [ class "faint" ] [ text ("(" ++ clip 240 bl.arguments ++ ")") ] ]

                        "TOOL_RESULT" ->
                            div [ class "msg-result mono", classList [ ( "errored", bl.errored ) ] ] [ text (clip 500 bl.text) ]

                        other ->
                            div [ class "faint" ] [ text (String.toLower other) ]
                )
                m.blocks
            )
        ]



-- ACTIVITY


activity : Shared -> Model -> WorkstreamDetail -> Html Msg
activity shared model d =
    let
        roles =
            Dict.fromList (List.map (\ag -> ( ag.handle, Api.role ag )) d.agents)

        questions =
            Dict.fromList (List.map (\q -> ( q.key, q )) d.questions)

        rows =
            if model.raw then
                List.map (\e -> ( e, rawLine e )) d.log

            else
                List.filterMap (\e -> story roles questions e |> Maybe.map (Tuple.pair e)) d.log
    in
    Ui.section
        { icon = Icon.activity
        , title = "Activity"
        , count = Nothing
        , aside = [ button [ type_ "button", class "link-btn", onClick ToggleRaw, id "raw-toggle" ] [ text (if model.raw then "Readable" else "Raw") ] ]
        }
        [ if List.isEmpty rows then
            Ui.empty Icon.activity "Nothing yet."

          else
            Keyed.node "div"
                [ class "timeline card" ]
                (List.map
                    (\( e, ( i, tone, line ) ) ->
                        ( String.fromInt e.seq
                        , div [ class "event" ]
                            [ span [ class "event-icon", class tone ] [ Ui.icon i ]
                            , div [ class "event-line" ] line
                            , span [ class "event-when" ]
                                [ Ui.timeAgo shared.clock e.at
                                , entryLink d e
                                ]
                            ]
                        )
                    )
                    rows
                )
        ]


{-| entryLink is where an entry happened, in Dagger Cloud: its own trace,
or that of the step that took it.
-}
entryLink : WorkstreamDetail -> FeedEntry -> Html msg
entryLink d e =
    let
        stepOf seq =
            List.filter (\x -> x.type_ == "step" && fieldInt "event" x.data == seq) d.log |> List.head

        at =
            if e.traceId /= "" then
                Just e

            else if e.type_ == "event" then
                stepOf (fieldInt "seq" e.data)

            else
                Nothing
    in
    case at of
        Just x ->
            -- Both prompt entries carry the request's IDs, even after an
            -- answer. Steps, agent loops and session controls aren't calls.
            if isToolEntry x.type_ then
                Api.conversationUrl d.cloud x.traceId x.spanId
                    |> Maybe.map (\link -> Ui.cloudIcon (if link.anchored then e.type_ ++ " in Conversation" else e.type_) link.url)
                    |> Maybe.withDefault Ui.none

            else
                Ui.cloudLink d.cloud x.traceId x.spanId e.type_ |> Maybe.withDefault Ui.none

        Nothing ->
            Ui.none


isToolEntry : String -> Bool
isToolEntry kind =
    String.startsWith "tool." kind
        || List.member kind [ "prompt.added", "prompt.removed", "note.recorded", "delivery.plan", "delivery.answer", "delivery.report", "delivery.finish" ]


fieldStr : String -> D.Value -> String
fieldStr k v =
    D.decodeValue (D.field k D.string) v |> Result.withDefault ""


fieldInt : String -> D.Value -> Int
fieldInt k v =
    D.decodeValue (D.field k D.int) v |> Result.withDefault 0


fieldBool : String -> D.Value -> Bool
fieldBool k v =
    D.decodeValue (D.field k D.bool) v |> Result.withDefault False


fieldVal : String -> D.Value -> D.Value
fieldVal k v =
    D.decodeValue (D.field k D.value) v |> Result.withDefault E.null


rawLine : FeedEntry -> ( Icon.Icon, String, List (Html msg) )
rawLine e =
    ( Icon.terminal, "tone-muted", [ span [ class "mono event-type" ] [ text e.type_ ], span [ class "mono faint raw" ] [ text (E.encode 0 e.data) ] ] )


quote : Int -> String -> Html msg
quote n s =
    span [ class "quote" ] [ text ("“" ++ clip n s ++ "”") ]


{-| story turns the log into one readable line per thing that happened:
the inputs and step bookkeeping that duplicate them are left out, and
agents are named by role.
-}
story : Dict String String -> Dict String Api.Question -> FeedEntry -> Maybe ( Icon.Icon, String, List (Html msg) )
story roles questions e =
    let
        d =
            e.data

        who h =
            case Dict.get h roles of
                Just r ->
                    b [] [ text r ]

                Nothing ->
                    span [ class "mono" ] [ text (Api.short h) ]
    in
    case e.type_ of
        "workstream.created" ->
            Just ( Icon.sparkles, "tone-green", [ text "Started: ", b [] [ text (fieldStr "title" d) ] ] )

        "workstream.error" ->
            if fieldStr "error" d == "" then
                Just ( Icon.circleCheck, "tone-green", [ text "The error cleared" ] )

            else
                Just ( Icon.circleAlert, "tone-red", [ text (fieldStr "error" d) ] )

        "transition" ->
            Just
                ( Ui.phaseIcon (fieldStr "to" d)
                , "tone-" ++ phaseToneName (fieldStr "to" d)
                , [ text "Moved to ", b [] [ text (Ui.phaseLabel (fieldStr "to" d)) ], Ui.when (fieldStr "reason" d /= "") (span [ class "muted" ] [ text (" · " ++ fieldStr "reason" d) ]) ]
                )

        "event" ->
            let
                body =
                    fieldVal "body" d
            in
            case fieldStr "kind" body of
                "steer" ->
                    Just ( Icon.navigation, "tone-orange", [ text "You steered: ", quote 400 (fieldStr "text" body) ] )

                "agent-settled" ->
                    Just ( Icon.circleDot, "tone-muted", [ who (fieldStr "handle" body), text " settled ", Ui.agentState (fieldStr "state" body), Ui.when (fieldStr "error" body /= "") (span [ class "muted" ] [ text (" " ++ fieldStr "error" body) ]) ] )

                _ ->
                    Nothing

        "step.refused" ->
            Just ( Icon.ban, "tone-red", [ text ("Step refused (" ++ fieldStr "kind" d ++ "): " ++ fieldStr "error" d) ] )

        "agent.state" ->
            if fieldStr "state" d == "FAILED" || fieldStr "state" d == "LOST" then
                Just ( Icon.circleX, "tone-red", [ who (fieldStr "handle" d), text " ", Ui.agentState (fieldStr "state" d), Ui.when (fieldStr "error" d /= "") (span [ class "muted" ] [ text (" " ++ fieldStr "error" d) ]) ] )

            else
                Nothing

        "agent.added" ->
            Just ( Icon.bot, "tone-blue", [ text "Spawned ", b [] [ text (String.join " " (List.filter ((/=) "") [ fieldStr "role" d, fieldStr "unit" d ])) ] ] )

        "agent.sent" ->
            let
                from =
                    case fieldStr "by" d of
                        "factory" ->
                            "The factory"

                        "fab" ->
                            "fab"

                        _ ->
                            "You"

                outcome =
                    fieldStr "delivery" d
            in
            Just
                ( Icon.messageSquareText
                , "tone-muted"
                , [ text (from ++ " → "), who (fieldStr "handle" d)
                  , Ui.when (outcome /= "" || fieldStr "by" d /= "factory") (span [ class "muted" ] [ text (" · " ++ deliveryLabel (fieldStr "ref" d) outcome) ])
                  , Ui.when (fieldBool "resume" d) (span [ class "faint" ] [ text " (resume requested)" ])
                  , text ": ", quote 200 (fieldStr "text" d)
                  ]
                )

        "agent.resumed" ->
            Just ( Icon.play, "tone-green", [ text "You resumed ", who (fieldStr "handle" d) ] )

        "agent.resume-failed" ->
            Just ( Icon.circleX, "tone-red", [ who (fieldStr "handle" d), text (" · " ++ fieldStr "error" d) ] )

        "agent.paused" ->
            Just ( Icon.pause, "tone-yellow", [ text "You paused ", who (fieldStr "handle" d) ] )

        "agent.stopped" ->
            Just ( Icon.square, "tone-red", [ text "You stopped ", who (fieldStr "handle" d) ] )

        "session.upgraded" ->
            Just ( Icon.layers, "tone-green", [ text "You upgraded the session" ] )

        "session.upgrade-failed" ->
            Just ( Icon.circleAlert, "tone-red", [ text ("Session upgrade: " ++ fieldStr "error" d) ] )

        "question.asked" ->
            Just ( Icon.circleQuestionMark, "tone-orange", [ text "Asked: ", quote 300 (fieldStr "text" d) ] )

        "question.answered" ->
            let
                q =
                    Dict.get (fieldStr "key" d) questions
            in
            Just ( Icon.check, "tone-green", [ text "You answered: ", quote 300 (answerText (fieldStr "answer" d) (Maybe.map .options q |> Maybe.withDefault [])) ] )

        "question.closed" ->
            Just ( Icon.circleX, "tone-muted", [ text ("Closed " ++ fieldStr "key" d ++ ", unanswered") ] )

        "question.reopened" ->
            Just ( Icon.refreshCw, "tone-orange", [ text ("Reopened " ++ fieldStr "key" d ++ ": the answer's step failed") ] )

        "delivery.plan" ->
            Just ( Icon.packageCheck, "tone-blue", [ text ("Builder planned " ++ Ui.plural (fieldInt "count" d) "pull request") ] )

        "delivery.answer" ->
            Just ( Icon.shieldCheck, "tone-cyan", [ text ("Round " ++ String.fromInt (fieldInt "round" d) ++ " · #" ++ String.fromInt (fieldInt "finding" d) ++ " · " ++ fieldStr "status" d) ] )

        "delivery.finish" ->
            Just ( Icon.fileText, "tone-cyan", [ text "Builder submitted results and a private report" ] )

        "delivery.report" ->
            Just ( Icon.fileText, "tone-cyan", [ text "Private report submitted" ] )

        "report.added" ->
            Just ( Icon.fileText, "tone-cyan", [ text "Report: ", a [ href (fieldStr "url" d), target "_blank" ] [ text (fieldStr "name" d) ] ] )

        "note" ->
            Just ( Icon.notebookPen, "tone-muted", [ span [ class "muted" ] [ text (D.decodeValue D.string d |> Result.withDefault (E.encode 0 d)) ] ] )

        "note.recorded" ->
            Just ( Icon.notebookPen, "tone-purple", [ b [] [ text (String.toLower (fieldStr "kind" d)) ], text " ", a [ class "mono", href (Api.readHref (fieldStr "id" d)) ] [ text (fieldStr "id" d) ], text ": ", span [ class "muted" ] [ text (clip 200 (fieldStr "text" d)) ] ] )

        "note.answered" ->
            Just ( Icon.check, "tone-green", [ text "You decided ", span [ class "mono" ] [ text (fieldStr "id" d) ], text ": ", quote 200 (fieldStr "text" d) ] )

        "note.ready" ->
            Just ( Icon.rocket, "tone-green", [ a [ class "mono", href (Api.readHref (fieldStr "id" d)) ] [ text (fieldStr "id" d) ], text " is ready to start, unblocked by your answer" ] )

        "note.relay-failed" ->
            Just ( Icon.circleAlert, "tone-red", [ text ("Your answer to " ++ fieldStr "note" d ++ " didn't reach " ++ Api.short (fieldStr "handle" d) ++ ": " ++ fieldStr "error" d) ] )

        "prompt.added" ->
            Just ( Icon.circleQuestionMark, "tone-orange", [ whoAsks who d, text " asks: ", span [ class "muted" ] [ text (clip 160 (firstNonEmpty [ fieldStr "subject" d, fieldStr "title" d, fieldStr "message" d ])) ] ] )

        "prompt.removed" ->
            let
                kind =
                    if fieldStr "kind" d == "" || fieldStr "kind" d == "prompt" then
                        fieldStr "type" d

                    else
                        fieldStr "kind" d
            in
            Just ( Icon.circleCheck, "tone-muted", [ whoAsks who d, text ("'s " ++ kind ++ " prompt: "), span [ class "muted" ] [ text (resolution d) ] ] )

        "deleted" ->
            Just ( Icon.trash2, "tone-red", [ text ("Deleted " ++ fieldStr "kind" d ++ " "), Ui.mono (fieldStr "root" d) ] )

        _ ->
            Nothing


whoAsks : (String -> Html msg) -> D.Value -> Html msg
whoAsks who d =
    if fieldStr "agent" d /= "" then
        who (fieldStr "agent" d)

    else
        text "The session"


firstNonEmpty : List String -> String
firstNonEmpty xs =
    List.filter ((/=) "") xs |> List.head |> Maybe.withDefault ""


resolution : D.Value -> String
resolution d =
    let
        reason =
            firstNonEmpty [ fieldStr "resolution" d, fieldStr "reason" d ]

        by =
            firstNonEmpty [ fieldStr "answeredBy" d, fieldStr "by" d ]
    in
    if reason == "answered" then
        (case by of
            "you" ->
                "you answered"

            "fab" ->
                "auto-answered"

            _ ->
                "answered outside fab"
        )
            ++ (if fieldStr "answer" d /= "" then " “" ++ fieldStr "answer" d ++ "”" else "")
            ++ (if by == "fab" && fieldStr "why" d /= "" then " by " ++ fieldStr "why" d else "")

    else
        firstNonEmpty [ reason, "gone" ] ++ (if fieldStr "why" d /= "" then ": " ++ fieldStr "why" d else "")


{-| answerText is an answer as you meant it: a letter on its first line
names an option, as the factory reads it.
-}
answerText : String -> List String -> String
answerText answer options =
    case String.lines (String.trim answer) of
        first :: rest ->
            let
                a1 =
                    String.trim first

                idx =
                    case String.toList (String.toLower a1) of
                        [ c ] ->
                            if c >= 'a' && c <= 'f' then
                                Just (Char.toCode c - 97)

                            else
                                Nothing

                        _ ->
                            Nothing

                named =
                    idx |> Maybe.andThen (\i -> List.drop i options |> List.head)
            in
            (case named of
                Just o ->
                    o ++ " (" ++ String.toUpper a1 ++ ")"

                Nothing ->
                    a1
            )
                ++ (if List.isEmpty rest then "" else "\n" ++ String.join "\n" rest)

        [] ->
            answer


phaseToneName : String -> String
phaseToneName p =
    case Ui.toneOfPhase p of
        Red ->
            "red"

        Green ->
            "green"

        Blue ->
            "blue"

        Purple ->
            "purple"

        Cyan ->
            "cyan"

        _ ->
            "muted"



-- RAIL


blockedBy : WorkstreamDetail -> Model -> Html Msg
blockedBy d model =
    case d.task of
        Just t ->
            let
                others =
                    List.filter (\bid -> not (List.member bid d.ws.waitingOn)) t.blockedOn
            in
            Ui.when (not (List.isEmpty others))
                (Ui.section { icon = Icon.ban, title = "Blocked by", count = Nothing, aside = [] }
                    [ div [ class "list" ]
                        (List.map
                            (\bid ->
                                let
                                    n =
                                        Dict.get bid model.blockers
                                in
                                div [ class "list-item" ]
                                    [ Ui.pill Red [] [ text (Maybe.map (.kind >> String.toLower) n |> Maybe.withDefault "note") ]
                                    , a [ class "mono", href (Api.readHref bid) ] [ text bid ]
                                    , span [ class "muted ellipsis" ] [ text (Maybe.map (.text >> firstLine) n |> Maybe.withDefault "") ]
                                    ]
                            )
                            others
                        )
                    ]
                )

        Nothing ->
            Ui.none


firstLine : String -> String
firstLine s =
    String.lines s |> List.head |> Maybe.withDefault ""


withSubmissions : D.Value -> State -> State
withSubmissions value_ st =
    let
        fresh =
            (stateOf value_).answers

        replaced a =
            List.any (\x -> x.round == a.round && x.finding == a.finding) fresh
    in
    { st
        | answers = List.filter (not << replaced) st.answers ++ fresh
        , report = if D.decodeValue (D.field "submitted" D.bool) value_ == Ok True then "submitted" else st.report
    }


type alias Layer =
    { branch : String, title : String, body : String }


plannedPulls : WorkstreamDetail -> State -> List (Html Msg)
plannedPulls d st =
    let
        layer =
            D.map3 Layer (D.field "branch" D.string) (D.field "title" D.string) (D.field "body" D.string)

        plan =
            D.at [ "plan", "layers" ] (D.list layer)

        layers =
            D.decodeValue plan d.delivery
                |> Result.withDefault (D.decodeValue plan d.state |> Result.withDefault [])

        preview i l =
            let
                base =
                    List.take i layers |> List.reverse |> List.head |> Maybe.map .branch |> Maybe.withDefault d.ws.base
            in
            if List.any (\pr -> pr.branch == l.branch) st.prs then
                Nothing

            else
                Just
                    (details [ class "planned" ]
                        [ summary []
                            [ span [ class "pill tone-blue" ] [ text "Planned" ]
                            , span [ class "muted" ] [ text (" Layer " ++ String.fromInt (i + 1) ++ " of " ++ String.fromInt (List.length layers)) ]
                            , b [] [ text l.title ]
                            , span [ class "mono" ] [ text (l.branch ++ " → " ++ base) ]
                            , span [ class "inspect faint" ] [ text "Show proposed body" ]
                            ]
                        , pre [ class "code" ] [ text l.body ]
                        ]
                    )
    in
    List.indexedMap preview layers |> List.filterMap identity


delivery : WorkstreamDetail -> State -> Html Msg
delivery d st =
    let
        cited =
            Maybe.map .evidence d.task |> Maybe.withDefault []

        other =
            List.filter (\pr -> not (List.member pr.url cited)) st.prs

        rows =
            List.map pullRow other ++ plannedPulls d st
    in
    Ui.when (rows /= [])
        (Ui.section { icon = Icon.gitPullRequest, title = if cited == [] then "Delivery" else "Other pull requests", count = Nothing, aside = [] }
            [ div [ class "list" ] rows ]
        )


pullRow : Api.Pull -> Html msg
pullRow pr =
    div [ class "list-item" ]
        [ Ui.prChip pr
        , span [ class "ellipsis" ] [ text (if pr.title == "" then pr.branch else pr.title) ]
        ]


taskEvidence : Maybe Note -> List Api.Pull -> Html msg
taskEvidence task pulls =
    let
        item n ref =
            case List.filter (\pr -> pr.url == ref) pulls |> List.head of
                Just pr ->
                    pullRow pr

                Nothing ->
                    div [ class "list-item" ] [ Memory.evidence n ref ]

        items =
            Maybe.map (\n -> List.map (item n) n.evidence) task |> Maybe.withDefault []
    in
    Ui.when (items /= [])
        (Ui.section { icon = Icon.listTodo, title = "Task evidence", count = Nothing, aside = [] }
            [ div [ class "list task-evidence" ] items ]
        )


gates : Findings.Model -> WorkstreamDetail -> State -> Html Msg
gates findings d st =
    let
        rounds =
            List.reverse (List.range 1 st.round.gate)

        history ns =
            div [ class "rounds" ]
                (List.map
                    (\n ->
                        let
                            g =
                                List.filter (\x -> x.round == n) st.gates |> List.head

                            mine =
                                List.filter (\x -> x.round == n) st.answers

                            finders =
                                List.filter (\ag -> ag.role == "gate" && String.startsWith ("r" ++ String.fromInt n ++ "/") ag.name) d.agents
                        in
                        details [ class "round" ]
                            [ summary []
                                [ Ui.when (n == st.round.gate) (span [ class "muted" ] [ text "Latest" ])
                                , b [] [ text ("Round " ++ String.fromInt n) ]
                                , case g of
                                    Just x ->
                                        if List.member x.verdict [ "PASS", "BLOCK" ] then
                                            Ui.verdict x.verdict

                                        else
                                            Ui.pill Yellow [] [ text (x.verdict ++ " · no verdict") ]

                                    Nothing ->
                                        Ui.pill Muted [] [ text "no verdict" ]
                                , span [ class "grow" ] []
                                , Ui.when (mine /= []) (span [ class "muted" ] [ text (Ui.plural (List.length mine) "answer") ])
                                , span [ class "mono muted" ] [ text (Maybe.map (.head >> String.left 8) g |> Maybe.withDefault "") ]
                                ]
                            , Ui.when (finders /= [])
                                (div [ class "finders" ]
                                    (List.map (\ag -> span [ class "pill tone-muted" ] [ text (String.dropLeft (String.length ("r" ++ String.fromInt n ++ "/")) ag.name), Ui.cloudLink d.cloud ag.traceId ag.spanId ag.name |> Maybe.withDefault Ui.none ]) finders)
                                )
                            , Ui.when (mine /= [])
                                (div [ class "answers" ]
                                    (List.map
                                        (\x ->
                                            div [ class "answer" ]
                                                [ case Maybe.andThen (\gate -> Dict.get x.finding gate.claims) g of
                                                    Just claim ->
                                                        b [ class "claim" ] [ text claim ]

                                                    Nothing ->
                                                        Ui.none
                                                , Ui.mono ("#" ++ String.fromInt x.finding)
                                                , Ui.pill (if x.status == "FIXED" then Green else if x.status == "DECLINED" then Muted else Yellow) [] [ text (String.toLower x.status) ]
                                                , Ui.when (x.commit /= "") (span [ class "mono faint" ] [ text (String.left 7 x.commit) ])
                                                , Ui.when (x.note /= "") (span [ class "muted" ] [ text x.note ])
                                                ]
                                        )
                                        mine
                                    )
                                )
                            , case g of
                                Just x ->
                                    Ui.when (x.report /= "") (pre [ class "code report" ] [ text x.report ])

                                Nothing ->
                                    Ui.none
                            ]
                    )
                    ns
                )
    in
    Ui.when (not (List.isEmpty rounds))
        (Ui.section { icon = Icon.shieldCheck, title = "Gate rounds", count = Nothing, aside = [ Findings.link d.ws.id ] }
            [ history (List.take 1 rounds)
            , Html.map Review (Findings.review True findings)
            , Ui.when (List.length rounds > 1) (history (List.drop 1 rounds))
            ]
        )


notesSection : Model -> Html Msg
notesSection model =
    let
        rel n =
            if String.startsWith (model.id ++ "/") n.id then
                String.dropLeft (String.length model.id + 1) n.id

            else
                n.id

        shown =
            List.filter (\n -> n.id /= model.id && not (n.kind == "QUESTION" && n.status == "OPEN")) model.notes
    in
    Ui.when (not (List.isEmpty shown))
        (Ui.section
            { icon = Icon.notebookPen
            , title = "Notes"
            , count = Just (List.length shown)
            , aside = [ a [ href (Api.memoryHref [ ( "scope", model.id ) ]) ] [ text "All" ] ]
            }
            [ div [ class "list" ]
                (List.map
                    (\n ->
                        div [] [ a [ class "list-item note-line", href (Api.readHref n.id), title n.text ]
                            [ noteIcon n
                            , span [ class "note-line-text" ]
                                [ Ui.when (n.answeredQuestion /= "") (span [ class "ellipsis muted" ] [ text (firstLine n.answeredQuestion) ])
                                , span [ class "ellipsis" ] [ text (firstLine n.text) ]
                                , span [ class "mono faint" ] [ text (rel n), text (if Api.hasBody n.text then " · more" else if n.kind == "TASK" then " · title only" else "") ]
                                ]
                            , Ui.when n.blocked (Ui.pill Red [] [ text "blocked" ])
                            ]
                            , Images.gallery n.images ]
                    )
                    shown
                )
            ]
        )


noteIcon : Note -> Html msg
noteIcon n =
    let
        ( i, tone ) =
            if n.kind == "TASK" && n.status == "DONE" then
                ( Icon.circleCheck, "tone-green" )

            else if n.status == "DROPPED" then
                ( Icon.circleX, "tone-muted" )

            else
                case n.kind of
                    "TASK" ->
                        ( Icon.listTodo, "tone-blue" )

                    "RESULT" ->
                        ( Icon.fileText, "tone-cyan" )

                    "DECISION" ->
                        ( Icon.lightbulb, if n.by == "USER" then "tone-orange" else "tone-purple" )

                    _ ->
                        ( Icon.circleQuestionMark, "tone-orange" )
    in
    span [ class "note-icon", class tone, title (String.toLower n.kind ++ (if Api.isKnowledge n && n.status /= "DROPPED" then "" else " · " ++ String.toLower n.status) ++ (if n.by == "USER" then " · by you" else " · by an agent")) ] [ Ui.icon i ]


detailsSection : Shared -> Model -> WorkstreamDetail -> Html Msg
detailsSection shared model d =
    let
        queue =
            List.filter (\q -> q.ws == model.id) model.queues |> List.head
    in
    details [ class "section more" ]
        [ summary [ class "section-head" ] [ span [ class "section-title" ] [ Ui.icon Icon.terminal, text "Details" ] ]
        , div [ class "kv" ]
            [ span [] [ text "path" ], Ui.mono d.ws.id
            , span [] [ text "session" ]
            , span []
                [ text
                    (if d.session == "held" then
                        "held"

                     else
                        "released; the next event opens one"
                    )
                ]
            , span [] [ text "prompts" ]
            , span []
                [ case queue of
                    Just q ->
                        span [ title q.detail ] [ text (if q.state == "queued" then "queued for you" else q.state) ]

                    Nothing ->
                        span [ class "faint" ] [ text "—" ]
                ]
            ]
        , Ui.when (d.cloud == Nothing) (div [ class "hint" ] [ text "No Dagger Cloud org, so no trace links: dagger login, or set [cloud] org in fab.toml." ])
        , div [ class "list" ]
            (List.map
                (\s ->
                    div [ class "list-item" ]
                        [ Ui.pill (if s.housekeeping then Muted else if s.endedAt == Nothing then Blue else Muted) [] [ text (if s.housekeeping then "housekeeping" else if s.endedAt == Nothing then "held" else "ended") ]
                        , Ui.timeAgo shared.clock s.startedAt
                        , span [ class "grow" ] []
                        , Ui.cloudLink d.cloud s.traceId "" "the session's trace" |> Maybe.withDefault (span [ class "mono faint", title s.traceId ] [ text (String.left 8 s.traceId) ])
                        ]
                )
                (List.reverse d.sessions)
            )
        , details [ class "raw-state" ] [ summary [] [ text "Factory state" ], pre [ class "code" ] [ text (E.encode 2 d.state) ] ]
        ]
