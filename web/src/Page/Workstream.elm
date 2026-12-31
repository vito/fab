module Page.Workstream exposing (Model, Msg, editStages, init, loadedBlockers, reload, reloadNeeds, update, view)

{-| A workstream: where it is, its agents (with their transcripts, and
your pause, resume, stop and messages), what happened, what needs you, and what
it delivered.
-}

import Abandon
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
import NoteRef
import NoteView
import Notifications
import Page.Findings as Findings
import NoteReader
import Page.Results as Results
import Related
import Json.Decode as D
import Json.Encode as E
import ModelPicker
import Models
import Needs
import Process
import Prose
import Set exposing (Set)
import Shared exposing (Shared)
import Stages
import Task
import Ui exposing (Tone(..))
import Watching
import When


type alias BlockerSummary =
    { request : Int, kind : String, title : String }


type alias ModelEdit =
    { saved : Api.Models
    , choice : Api.Models
    , search : Models.Search
    , busy : Bool
    , error : String
    }


{-| StagesEdit keeps only what the owner chose, or Nothing until they choose.
The page may move on while it is open: what a choice does now, and what is
fixed, always comes from the latest detail (settleStages).
-}
type alias StagesEdit =
    { choice : Maybe (List String)
    , busy : Bool
    , error : String
    }


type alias Model =
    { id : String
    , modelEdit : Maybe ModelEdit
    , stagesEdit : Maybe StagesEdit
    , stagesSaved : Maybe (List String)
    , catalog : List Api.CatalogModel
    , readSequence : Int
    , lastRead : Dict String Int
    , steerRequest : Int
    , steerEditedSinceSend : Bool
    , upgrade : Upgrade
    , upgradeRequest : Int
    , tickRequest : Int
    , detail : Maybe WorkstreamDetail
    , gone : Bool
    , error : String
    , notes : List Note
    , needs : List Need
    , queues : List Api.Queue
    , blockers : { request : Int, paths : List String, byId : Dict String BlockerSummary }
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
    , notifications : Notifications.Model
    , raw : Bool
    , menu : Bool
    , notice : String
    , engine : EngineAsk
    }


type SteerStatus
    = Idle
    | Sending
    | Receipt String


{-| EngineAsk is your request for another Dagger Cloud engine.
-}
type EngineAsk
    = NotAsked
    | Asking
    | AskFailed String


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
    | GotBlockers (Result Api.Error Api.NoteHistory)
    | GotTranscript String (Result Api.Error AgentDetail)


type Msg
    = Loaded Int Read
    | ResultMsg Results.Msg
    | Review Findings.Msg
    | EditModel Api.Models
    | GotModels (Result Api.Error (List Api.CatalogModel))
    | SearchModels Models.Search
    | ChooseModel Models.Search String Api.ModelChoice
    | ResetModels
    | CancelModel
    | SaveModel
    | SavedModel (Result Api.Error Api.Models)
    | EditStages
    | ChooseStages (List String)
    | CancelStages
    | SaveStages (List String)
    | SavedStages (List String) (Result Api.Error ())
    | CheckedUpgrade Int (Result Api.Error String)
    | UpgradeSession
    | GotUpgrade (Result Api.Error String)
    | OpenEngine
    | OpenedEngine (Result Api.Error ())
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
    | SendNotify
    | DismissSteerStatus
    | Steered Int String (Result Api.Error ())
    | NotificationsMsg Notifications.Msg
    | ToggleRaw
    | ToggleMenu
    | Tick
    | Ticked Int (Result Api.Error ())
    | OpenDelete
    | NeedsMsg Needs.Msg
    | DeleteMsg Delete.Msg
    | NoOp


init : Shared -> String -> Maybe String -> Bool -> ( Model, Cmd Msg )
init _ wsId agent editing =
    let
        model =
            { id = wsId
            , modelEdit = Nothing
            , stagesEdit = if editing then Just (StagesEdit Nothing False "") else Nothing
            , stagesSaved = Nothing
            , catalog = []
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
            , blockers = { request = 0, paths = [], byId = Dict.empty }
            , cards = Needs.init
            , results = Results.init
            , findings = Findings.inline wsId
            , delete = Delete.init
            , open = Maybe.map Set.singleton agent |> Maybe.withDefault Set.empty
            , transcripts = Dict.empty
            , messages = Dict.empty
            , agentStatus = Dict.empty
            , pending = Set.empty
            , confirmStop = Nothing
            , steer = ""
            , steerStatus = Idle
            , notifications = Notifications.init
            , raw = False
            , menu = False
            , notice = ""
            , engine = NotAsked
            }
    in
    reload model |> withCmd (Maybe.map scrollTo agent |> Maybe.withDefault Cmd.none)


{-| editStages opens the stage editor, keeping an edit in progress.
-}
editStages : Model -> ( Model, Cmd Msg )
editStages model =
    ( { model | menu = False, stagesEdit = Just (Maybe.withDefault (StagesEdit Nothing False "") model.stagesEdit) }
    , Process.sleep 50
        |> Task.andThen (\_ -> Dom.focus "stages-editor")
        |> Task.attempt (\_ -> NoOp)
    )


withCmd : Cmd Msg -> ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
withCmd extra ( model, cmd ) =
    ( model, Cmd.batch [ extra, cmd ] )


scrollTo : String -> Cmd Msg
scrollTo handle =
    Process.sleep 300
        |> Task.andThen (\_ -> Dom.getElement ("agent-" ++ handle))
        |> Task.andThen (\e -> Dom.setViewport 0 (e.element.y - 96))
        |> Task.attempt (\_ -> NoOp)


loadedBlockers : Int -> Result Api.Error Api.NoteHistory -> Msg
loadedBlockers request result =
    Loaded request (GotBlockers result)


reloadNeeds : Bool -> Model -> ( Model, Cmd Msg )
reloadNeeds sharingTask model =
    let
        -- External prerequisites can reopen even when none are currently
        -- blocking. The live reader may already be fetching this TASK.
        dependencies =
            case Maybe.andThen .task model.detail |> Maybe.map .blockedBy of
                Just [] ->
                    Cmd.none

                _ ->
                    if sharingTask then Cmd.none else Api.getNote model.id GotBlockers
    in
    startRead model (Cmd.batch [ Api.getNeeds model.id GotNeeds, dependencies ])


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

        GotBlockers _ ->
            "blockers"

        GotTranscript h _ ->
            transcriptKey h


hasTarget : Model -> Bool
hasTarget model =
    not model.gone && Maybe.map (\d -> d.ws.id) model.detail == Just model.id


canAbandon : WorkstreamDetail -> Bool
canAbandon d =
    let
        w =
            d.ws
    in
    List.member w.phase [ "failed", "deliver" ]
        || (w.phase == "build" && not (List.isEmpty w.waitingOn))
        || (w.phase == "gate" && List.any (\q -> q.kind == "gate-cap" && q.answer == Nothing && q.closedAt == Nothing) d.questions)


-- Both Needs and TASK reads can supply a question's wording. Neither
-- should roll back a title already received from the other.
rememberSummary : String -> BlockerSummary -> Dict String BlockerSummary -> Dict String BlockerSummary
rememberSummary path fresh summaries =
    if fresh.request < Maybe.withDefault 0 (Maybe.map .request (Dict.get path summaries)) then
        summaries

    else
        Dict.insert path fresh summaries


applyRead : Int -> Read -> Model -> ( Model, Cmd Msg )
applyRead request response model =
    case response of
        GotFindings result ->
            ( { model | findings = Findings.loaded result model.findings }, Cmd.none )

        GotDetail (Ok d) ->
            if d.ws.id /= model.id then
                ( { model | error = "Received a different workstream." }, Cmd.none )

            else
                let
                    paths =
                        Maybe.map .blockedOn d.task |> Maybe.withDefault []

                    -- A filtered TASK read can overtake the full detail. Otherwise
                    -- show the current paths even while their summaries load.
                    refresh =
                        request > model.blockers.request
                in
                ( { model
                    | detail = Just d
                    , blockers =
                        if refresh then
                            { request = request, paths = paths, byId = model.blockers.byId }

                        else
                            model.blockers
                    , gone = False
                    , error = ""
                    , cards =
                        -- The rail can also hold questions from child workstreams.
                        if Abandon.active model.cards.abandon == Just model.id && not (canAbandon d) then
                            Needs.dismissAbandon model.cards

                        else
                            model.cards
                  }
                , Cmd.batch
                    [ if refresh && not (List.isEmpty paths) then Api.getNote model.id GotBlockers else Cmd.none
                    , if (stateOf d.state).round.gate > 0 then Api.getFindings model.findings.applied GotFindings else Cmd.none
                    ]
                    |> Cmd.map (Loaded request)
                )

        GotDetail (Err e) ->
            if e.status == 404 then
                ( { model | gone = True, cards = Needs.dismissAbandon model.cards }, Cmd.none )

            else
                ( { model | error = e.message }, Cmd.none )

        GotNotes (Ok ns) ->
            ( { model | notes = ns }, Cmd.none )

        GotNotes (Err _) ->
            ( model, Cmd.none )

        GotNeeds (Ok ns) ->
            let
                blockers =
                    model.blockers

                withQuestion need summaries =
                    case need.item of
                        Api.NeedNote note ->
                            if List.member note.id blockers.paths then
                                rememberSummary note.id (BlockerSummary request note.kind note.text) summaries

                            else
                                summaries

                        _ ->
                            summaries
            in
            let
                ( syncedCards, previewCmd ) =
                    ( Needs.sync ns model.cards, Cmd.none )
            in
            ( { model
                | needs = ns
                , cards = syncedCards
                , blockers = { blockers | byId = List.foldl withQuestion blockers.byId ns }
              }
            , Cmd.map NeedsMsg previewCmd
            )

        GotNeeds (Err _) ->
            ( model, Cmd.none )

        GotQueues (Ok qs) ->
            ( { model | queues = qs }, Cmd.none )

        GotQueues (Err _) ->
            ( model, Cmd.none )

        GotBlockers (Ok h) ->
            let
                -- lastRead guards summaries. A faster full detail can already
                -- have newer membership, but carries no titles of its own.
                paths =
                    if request < model.blockers.request then
                        model.blockers.paths

                    else
                        List.map .id h.blockers

                withTitle row =
                    rememberSummary row.id (BlockerSummary request row.kind row.title)
            in
            ( { model
                | blockers =
                    { request = max request model.blockers.request
                    , paths = paths
                    , byId =
                        List.foldl withTitle model.blockers.byId h.blockers
                            |> Dict.filter (\path _ -> List.member path paths)
                    }
              }
            , Cmd.none
            )

        GotBlockers (Err _) ->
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
            sendInstruction model (\s next -> Api.steer model.id s (Steered next "Sent to the factory."))

        SendNotify ->
            sendInstruction model
                (\s next ->
                    Api.notify { workstreams = [ model.id ], text = s, replaces = 0 }
                        (Result.map (always ()) >> Steered next "Notification recorded.")
                )

        NotificationsMsg m ->
            let
                ( notifications, cmd, changed ) =
                    Notifications.update model.id m model.notifications

                updated =
                    { model | notifications = notifications }
            in
            (if changed then reload updated else ( updated, Cmd.none )) |> withCmd (Cmd.map NotificationsMsg cmd)

        Steered request receipt result ->
            if request /= model.steerRequest then
                ( model, Cmd.none )

            else
                case result of
                    Ok () ->
                        reload
                            { model
                                | steer = if model.steerEditedSinceSend then model.steer else ""
                                , steerStatus = Receipt receipt
                            }

                    Err e ->
                        ( { model | steerStatus = Receipt e.message }, Cmd.none )

        EditModel choice ->
            ( { model | modelEdit = Just (ModelEdit choice choice Models.closed False "") }
            , Api.getModels GotModels
            )

        GotModels (Ok catalog) ->
            ( { model | catalog = catalog }, Cmd.none )

        GotModels (Err e) ->
            ( { model | modelEdit = Maybe.map (\m -> { m | error = "Cannot load models: " ++ e.message }) model.modelEdit }, Cmd.none )

        SearchModels search ->
            ( { model | modelEdit = Maybe.map (\m -> { m | search = search }) model.modelEdit }, Cmd.none )

        ChooseModel search setting choice ->
            ( { model | modelEdit = Maybe.map (\m -> { m | search = search, choice = Models.set setting choice m.choice, error = "" }) model.modelEdit }, Cmd.none )

        ResetModels ->
            ( { model | modelEdit = Maybe.map (\m -> { m | search = Models.closed, choice = Api.engineModels, error = "" }) model.modelEdit }, Cmd.none )

        CancelModel ->
            ( { model | modelEdit = Nothing }, Cmd.none )

        SaveModel ->
            case model.modelEdit of
                Just m ->
                    if m.busy || not (hasTarget model) then
                        ( model, Cmd.none )

                    else
                        ( { model | modelEdit = Just { m | search = Models.closed, busy = True, error = "" } }
                        , Api.changeModels model.id m.saved m.choice SavedModel
                        )

                Nothing ->
                    ( model, Cmd.none )

        SavedModel result ->
            let
                fresh =
                    { model | lastRead = Dict.insert "detail" model.readSequence model.lastRead }

                saved choice d =
                    let
                        w = d.ws
                    in
                    { d | ws = { w | models = choice, modelUncertain = False } }
            in
            case result of
                Ok choice ->
                    reload { fresh | detail = Maybe.map (saved choice) model.detail, modelEdit = Nothing }

                Err e ->
                    reload { fresh | modelEdit = Maybe.map (\m -> { m | busy = False, error = e.message }) model.modelEdit }

        EditStages ->
            editStages model

        ChooseStages stages ->
            ( { model | stagesEdit = Maybe.map (\m -> { m | choice = Just stages, error = "" }) model.stagesEdit }, Cmd.none )

        CancelStages ->
            ( { model | stagesEdit = Nothing }, Cmd.none )

        SaveStages stages ->
            case model.stagesEdit of
                Just m ->
                    if m.busy || not (hasTarget model) then
                        ( model, Cmd.none )

                    else
                        ( { model | stagesEdit = Just { m | busy = True, error = "" } }
                        , Api.changeStages model.id stages (SavedStages stages)
                        )

                Nothing ->
                    ( model, Cmd.none )

        SavedStages stages result ->
            case result of
                Ok () ->
                    reload { model | stagesEdit = Nothing, stagesSaved = Just stages }

                Err e ->
                    ( { model | stagesEdit = Maybe.map (\m -> { m | busy = False, error = e.message }) model.stagesEdit }, Cmd.none )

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

        OpenEngine ->
            if hasTarget model && model.engine /= Asking then
                ( { model | engine = Asking }, Api.openEngine model.id OpenedEngine )

            else
                ( model, Cmd.none )

        OpenedEngine result ->
            case result of
                Ok () ->
                    reload { model | engine = NotAsked }

                Err e ->
                    reload { model | engine = AskFailed e.message }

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
    { round : Int, verdict : String, report : String, head : String, attention : String, claims : Dict Int String, reviewers : Maybe (List String), important : Int }


type alias FindingAnswer =
    { round : Int, finding : Int, status : String, commit : String, note : String }


type alias State =
    { prs : List Api.Pull
    , round : Api.Rounds
    , gates : List Gate
    , answers : List FindingAnswer
    , report : String
    , resultEvidence : List String
    , publication : String
    , failedAt : String
    , unstacked : Maybe Unstacked
    }


{-| Pull requests that belong in one stack, bottom first, but aren't linked. -}
type alias Unstacked =
    { status : String, chain : List Int, base : String, why : String }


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
            D.map8 Gate (int "round") (str "verdict") (str "report") (str "head") (D.oneOf [ D.field "review" (str "attention"), D.succeed "" ]) claims
                (D.maybe (D.at [ "review", "reviewers" ] (D.list (str "handle"))))
                (D.oneOf [ D.at [ "review", "findings" ] (D.list (str "section")), D.succeed [] ] |> D.map (List.filter ((==) "IMPORTANT") >> List.length))

        dec =
            D.map2 (<|) delivered unstacked

        -- While Needs you still asks about the link, it says the same.
        unstacked =
            str "stack"
                |> D.andThen
                    (\stack ->
                        if List.member stack [ "unsupported", "unlinked" ] then
                            D.maybe (D.field "stackLink" (D.map3 (Unstacked stack) (listOf "chain" D.int) (str "base") (str "why")))

                        else
                            D.succeed Nothing
                    )

        delivered =
            D.map8 State
                (listOf "prs" pullDec |> D.map (List.filter (\pr -> pr.number > 0)))
                Api.rounds
                (D.map2 (++) (listOf "gates" gate) (listOf "incomplete" gate))
                (listOf "answers" (D.map5 FindingAnswer (int "round") (int "finding") (str "status") (str "commit") (str "note")))
                (D.oneOf [ D.field "report" (str "status"), D.succeed "" ])
                (listOf "resultEvidence" D.string)
                (str "publication")
                (D.oneOf [ D.field "failure" (str "phase"), D.succeed "" ])
    in
    D.decodeValue dec v |> Result.withDefault { prs = [], round = { build = 0, gate = 0, hasGateWork = False }, gates = [], answers = [], report = "", resultEvidence = [], publication = "", failedAt = "", unstacked = Nothing }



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
        , Html.map NeedsMsg (Needs.dialog model.cards)
        , Html.map DeleteMsg (Delete.view model.delete)
        ]
    }


page : Shared -> Model -> WorkstreamDetail -> Html Msg
page shared model d =
    let
        st =
            withSubmissions d.delivery (stateOf d.state)

        -- A done workstream's reporter may still be to finish.
        finished =
            d.ws.phase == "abandoned" || (d.ws.phase == "done" && not (List.member st.report [ "due", "writing" ]))

        ( results, context ) =
            Results.splitNotes model.id model.notes

        blockers =
            List.filter (\bid -> not (List.member bid d.ws.waitingOn)) model.blockers.paths

        needs =
            -- Detail can settle before the separate Needs you response.
            let
                current need =
                    case need.item of
                        Api.NeedQuestion q ->
                            q.ws /= model.id || not (List.member d.ws.phase [ "done", "abandoned" ])

                        _ ->
                            True
            in
            List.filter current model.needs
    in
    div [ Needs.background model.delete model.cards ]
        [ header shared model d st blockers
        , div [ class "layout" ]
            [ div [ class "main" ]
                [ if d.engineUnavailable /= "" then
                    engineCard d model.engine

                  else
                    Ui.when (d.ws.error /= "") (Ui.errorBanner d.ws.error)
                , Ui.when (d.ws.phase /= "abandoned") (steerBox finished model)
                , Html.map NotificationsMsg
                    (Notifications.view { clock = shared.clock, agents = d.agents, refused = d.notifyRefused } d.notifications model.notifications)
                , Html.map ResultMsg (Results.view model.results d st.report results)
                , agentsSection shared model d
                , activity shared model d
                ]
            , Html.aside [ class "rail" ]
                [ Html.map NeedsMsg (Needs.view shared.clock { showWs = False, stale = False } needs model.cards)
                , blockedBy blockers model.blockers.byId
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
                                , title = if g.verdict == "BLOCK" then "Unresolved review findings" else "Review advisories"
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


{-| engineCard is a workstream that lost, or never got, its Dagger Cloud engine
and has work for one. Only you can open another.
-}
engineCard : WorkstreamDetail -> EngineAsk -> Html Msg
engineCard d ask =
    div [ class "banner banner-warn engine-card", attribute "role" "group", attribute "aria-label" "Dagger Cloud engine" ]
        [ Ui.icon Icon.cloud
        , div [ class "grow" ]
            [ Html.strong [] [ text "No Dagger Cloud engine" ]
            , p [] [ text d.engineUnavailable ]
            , p [ class "muted" ] [ text "Pushed work and notes are kept. Agents that were running there are gone. Another engine may cost money, so Fab waits for you." ]
            , div [ class "row" ]
                [ Ui.btn "primary" [ onClick OpenEngine, disabled (ask == Asking) ]
                    [ if ask == Asking then Ui.spinner else Ui.icon Icon.cloud, text "Open another engine" ]
                , case ask of
                    AskFailed e ->
                        span [ class "hint tone-red" ] [ text e ]

                    _ ->
                        Ui.none
                ]
            ]
        ]


modelLabel : Api.Workstream -> Bool -> Html Msg
modelLabel w editing =
    let
        label =
            Models.describe w.models

        contents =
            [ Ui.icon Icon.bot, text label ]
    in
    if w.phase == "abandoned" || editing then
        span [] contents

    else
        button
            [ type_ "button", class "link-btn", onClick (EditModel w.models)
            , title "Change models and effort", attribute "aria-label" ("Change models and effort: " ++ label)
            ]
            (contents ++ [ Ui.icon Icon.chevronDown ])


modelEditor : Api.Workstream -> Model -> Html Msg
modelEditor w model =
    let
        warning =
            Ui.when w.modelUncertain (Ui.errorBanner "The builder’s model is unconfirmed. Save the model again before continuing.")
    in
    case model.modelEdit of
        Nothing ->
            warning

        Just m ->
            let
                changed =
                    m.saved /= w.models

                row setting =
                    { setting = setting
                    , saved = Models.get setting m.saved
                    , choice = Models.get setting m.choice
                    , note =
                        if setting /= "report" && not (List.member setting w.stages) then
                            text "Stage is off"

                        else
                            Ui.when (Models.get setting m.choice == ModelPicker.default) (text "Engine default")
                    }
            in
            div [ class "workstream-model" ]
                [ Ui.when (not m.busy) warning
                , Models.view { busy = m.busy, search = m.search, toSearch = SearchModels, choose = ChooseModel } model.catalog (List.map row Models.settings)
                , div [ class "hint" ] [ text "Applies to the next turn and new agents. A stage can change while its own agents are idle. Saving won’t start or retry work." ]
                , if changed then
                    Ui.errorBanner "The saved settings changed. Cancel and edit the new settings."

                  else
                    Ui.when (m.error /= "") (Ui.errorBanner m.error)
                , div [ class "model-actions" ]
                    [ Ui.btn "ghost" [ disabled (m.busy || m.choice == Api.engineModels), onClick ResetModels ] [ text "Reset to engine defaults" ]
                    , Ui.btn "ghost" [ disabled m.busy, onClick CancelModel ] [ text "Cancel" ]
                    , Ui.btn "primary"
                        [ disabled (m.busy || changed || (not w.modelUncertain && m.choice == m.saved) || Models.unsupported model.catalog m.choice)
                        , onClick SaveModel
                        ]
                        [ text (if m.busy then "Saving…" else "Save") ]
                    ]
                ]


-- STAGES


{-| canEditStages: any time before Done, held session or not.
-}
canEditStages : Api.Workstream -> Bool
canEditStages w =
    not (List.member w.phase [ "done", "abandoned" ])


{-| position is the phase a workstream is in, or the one a failed one's
Retry returns to.
-}
position : Api.Workstream -> State -> String
position w st =
    if w.phase == "failed" then
        if st.failedAt == "" then "build" else st.failedAt

    else
        w.phase


{-| lockedStage says why a stage can't change any more. It mirrors
stagesFrom in factory/rules.dang, which decides.
-}
lockedStage : Api.Workstream -> State -> String -> Maybe String
lockedStage w st stage =
    let
        at =
            position w st

        builds =
            List.member "build" w.stages
    in
    case stage of
        "build" ->
            if at == "intake" then
                if st.prs == [] then Just "There are no existing PRs to review instead" else Nothing

            else if builds then
                Just "Build has started"

            else
                Just "Steer the workstream to start a build"

        "gate" ->
            if at == "deliver" then
                Just "Gate is over"

            else if not builds && at /= "intake" then
                Just "Gate is all that runs here"

            else
                Nothing

        _ ->
            if not builds && at /= "intake" then Just "Deliver needs Build" else Nothing


{-| settleStages keeps a choice within what can still change.
-}
settleStages : Api.Workstream -> State -> List String -> List String
settleStages w st wanted =
    let
        on stage =
            List.member stage (if lockedStage w st stage == Nothing then wanted else w.stages)
    in
    List.filter (\s -> on s && (s /= "deliver" || (on "build" && on "gate"))) Stages.all


{-| stagesEffect says what saving does right now, and names the button for it.
-}
stagesEffect : WorkstreamDetail -> State -> List String -> ( String, String )
stagesEffect d st next =
    let
        w =
            d.ws

        on stage =
            List.member stage next

        open =
            List.length (List.filter (\pr -> String.toUpper pr.state == "OPEN") st.prs)

        prs suffix =
            if open == 0 then
                ""

            else if open == 1 then
                " Its PR stays as it is" ++ suffix ++ "."

            else
                " Its " ++ String.fromInt open ++ " PRs stay as they are" ++ suffix ++ "."

        parked =
            List.any (\q -> String.startsWith "gate-" q.kind && q.answer == Nothing && q.closedAt == Nothing) d.questions

        reviewing =
            st.round.hasGateWork || List.any (\ag -> ag.role == "gate" && ag.waiting) d.agents

        latest =
            List.filter (\g -> g.round == st.round.gate) st.gates |> List.head

        findings g =
            if g.important == 1 then
                "important finding"

            else
                "important findings"

        kept =
            case latest of
                Just g ->
                    if g.verdict == "BLOCK" then
                        " The BLOCK" ++ (if g.important > 0 then " and its " ++ String.fromInt g.important ++ " " ++ findings g else "") ++ (if g.important > 0 then " are kept." else " is kept.")

                    else if g.important > 0 then
                        " The " ++ String.fromInt g.important ++ " " ++ findings g ++ " from the incomplete review " ++ (if g.important == 1 then "is" else "are") ++ " kept."

                    else
                        ""

                Nothing ->
                    ""

        blocked =
            Maybe.map .verdict latest == Just "BLOCK"

        rest =
            if on "deliver" then
                " Then Gate reviews, and Deliver marks eligible drafts ready."

            else if on "gate" then
                " Then Gate reviews. When review passes, the workstream is done. PRs are left as they are."

            else
                " When it finishes, the workstream is done. PRs are left as they are, unreviewed."
    in
    if w.phase == "failed" then
        ( if (st.failedAt == "gate" && not (on "gate")) || (st.failedAt == "deliver" && not (on "deliver")) then
            "Nothing happens until you retry. Retry then finishes the workstream." ++ prs "" ++ kept

          else
            "Nothing happens until you retry. Retry then follows the new stages."
        , "Save"
        )

    else if w.phase == "gate" && not (on "gate") then
        if reviewing then
            ( "This stops the review and finishes the workstream now. Findings recorded so far are kept." ++ prs ", unreviewed", "Stop review and finish" )

        else if parked then
            ( "This finishes the workstream now." ++ prs (if blocked then "" else ", unreviewed") ++ kept, "Save and finish" )

        else
            ( "This finishes the workstream now, before its review starts." ++ prs ", unreviewed", "Save and finish" )

    else if w.phase == "gate" then
        ( if on "deliver" then
            "The review carries on. When it passes, Deliver marks eligible drafts ready."

          else
            "The review carries on. When it passes, the workstream is done. PRs are left as they are."
        , "Save"
        )

    else if w.phase == "deliver" && not (on "deliver") then
        ( "This finishes the workstream now." ++ prs "" ++ " fab stops waiting for a merge.", "Save and finish" )

    else if w.phase == "build" then
        ( (if w.waitingOn == [] then "The builder keeps working." else "The builder keeps waiting for your answer.") ++ rest, "Save" )

    else
        ( Stages.outcome next, "Save" )


stagesEditor : WorkstreamDetail -> State -> Model -> Html Msg
stagesEditor d st model =
    let
        w =
            d.ws

        settled =
            settleStages w st

        pending =
            Maybe.map settled model.stagesSaved
    in
    if not (canEditStages w) then
        Ui.none

    else
        case model.stagesEdit of
            Just m ->
                let
                    next =
                        settled (Maybe.withDefault w.stages m.choice)

                    ( effect, save ) =
                        stagesEffect d st next

                    fixed =
                        List.all (\s -> lockedStage w st s /= Nothing) Stages.all
                in
                div [ class "workstream-stages", id "stages-editor", Html.Attributes.tabindex -1, attribute "role" "group", attribute "aria-label" "Edit stages" ]
                    [ Stages.view { busy = m.busy, locked = lockedStage w st, choose = ChooseStages } next
                    , div [ class "stages-effect", attribute "role" "status" ]
                        [ text
                            (if fixed then
                                "Only Gate runs here, so there is nothing to turn off. Steer the workstream to start a build."

                             else if next == w.stages then
                                "Turn off what you don’t need. Stages it has passed are fixed."

                             else
                                effect
                            )
                        ]
                    , Ui.when (m.error /= "") (Ui.errorBanner m.error)
                    , div [ class "model-actions" ]
                        [ span [] []
                        , Ui.btn "ghost" [ disabled m.busy, onClick CancelStages ] [ text "Cancel" ]
                        , Ui.when (not fixed)
                            (Ui.btn "primary" [ disabled (m.busy || next == w.stages), onClick (SaveStages next) ]
                                [ text (if m.busy then "Saving…" else if next == w.stages then "Save" else save) ]
                            )
                        ]
                    ]

            Nothing ->
                -- A step in progress finishes first, GitHub writes included.
                Ui.when (pending /= Nothing && pending /= Just w.stages)
                    (div [ class "hint", attribute "role" "status" ] [ text "Stages saved. They apply after the current step." ])


header : Shared -> Model -> WorkstreamDetail -> State -> List String -> Html Msg
header shared model d st blockers =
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
            [ h1 [ class "page-title" ] [ Prose.heading w.title w.brief ]
            , Ui.phasePill w.phase
            , Ui.when (w.phase == "done" && st.publication == "Not reviewed") Ui.notReviewed
            , Needs.waitingOn w
            , Ui.when (not (List.isEmpty blockers))
                (Ui.pill Red [ title ("blocked on " ++ String.join ", " blockers) ] [ Ui.icon Icon.ban, text "blocked" ])
            , span [ class "grow" ] []
            , Ui.when (canAbandon d && not (Abandon.finished w.id model.cards.abandon))
                (Ui.btn "ghost" [ onClick (NeedsMsg (Needs.openAbandon w.id)) ] [ Ui.icon Icon.circleStop, text "Abandon…" ])
            , Discuss.past w.id
            , Discuss.origin [] d.origin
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
                        , Ui.when (canEditStages w) (button [ type_ "button", class "menu-item", onClick EditStages, id "edit-stages", title "Choose which stages still run" ] [ Ui.icon Icon.listTodo, text "Edit stages…" ])
                        , a [ class "menu-item", href (Api.usageHref "all" w.id) ] [ Ui.icon Icon.activity, text "Token usage" ]
                        , a [ class "menu-item", href (Api.scopeHref w.id) ] [ Ui.icon Icon.notebookPen, text "Notes" ]
                        , button [ type_ "button", class "menu-item danger", onClick OpenDelete, id "delete" ] [ Ui.icon Icon.trash2, text "Delete…" ]
                        , Ui.when (d.session == "held") (upgradeMenu model.upgrade)
                        ]
                    )
                ]
            ]
        , div [ class "page-sub" ]
            (List.filter ((/=) Ui.none)
                [ Ui.when (w.repo /= "") (span [] [ Ui.icon Icon.gitBranch, text (w.repo ++ (if w.base == "" then "" else " ← " ++ w.base)) ])
                , modelLabel w (model.modelEdit /= Nothing)
                , Ui.when (w.enginePin /= "")
                    (span [ class "engine-pin", title "Its agents run on a Dagger Cloud engine of their own, pinned to this version" ] [ Ui.icon Icon.cloud, text ("Dagger Cloud · " ++ w.enginePin) ])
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
            Ui.none

          else
            modelEditor w model
        , stagesEditor d st model
        , if w.phase == "abandoned" then
            p [ class "muted" ] [ text "Task dropped. This workstream cannot be restarted." ]

          else
            stepper w st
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
            List.map (\s -> { s | text = String.trim s.text }) d.steers |> List.filter (\s -> s.text /= "")

        -- As in factory/rules.dang (steerEntry).
        combined =
            String.trim (d.ws.brief ++ String.concat (List.map (\s -> "\n\n" ++ (if s.byChief then "Steer from the owner's chief: " else "Steer from the owner: ") ++ s.text) steers))

        section label content =
            div [ class "instruction" ]
                [ div [ class "instruction-label" ] [ text label ], content ]

        request =
            if original == "" then
                section "Original request · title only" (span [ class "muted" ] [ text "No additional instructions." ])

            else
                section (if D.decodeValue (D.at [ "workstream", "by" ] D.string) d.state == Ok "chief" then "Original request · by an agent" else "Original request") (Prose.markdown original)

        -- The answer relay stores a single string, not typed fields. When
        -- either delimiter is ambiguous keep the entire instruction literal.
        relay =
            "The owner answered note "

        steer body =
            if not (String.startsWith relay body) then
                Prose.markdown body

            else
                case String.split "\nAnswer: " body of
                    [ prompt, answer ] ->
                        case String.split "\nQuestion: " prompt of
                            [ intro, question ] ->
                                div []
                                    [ Ui.textLines (intro ++ "\nQuestion:")
                                    , Prose.markdown question
                                    , Ui.textLines ("Answer: " ++ answer)
                                    ]

                            _ ->
                                Ui.textLines body

                    _ ->
                        Ui.textLines body

        ( status, parts ) =
            case current of
                Nothing ->
                    ( "Factory brief unavailable", [ request ] )

                Just brief ->
                    if brief == original then
                        ( if brief == "" then "Title only" else "Original request", [ request ] )

                    else if brief == combined then
                        ( Ui.plural (List.length steers) "steer"
                        , request :: List.indexedMap (\i s -> section ("Steer " ++ String.fromInt (i + 1) ++ (if s.byChief then " · by the chief" else "")) (steer s.text)) steers
                        )

                    else
                        ( "Updated", [ request, section "Current factory brief" (Ui.textLines brief) ] )

        taskLink =
            case d.task of
                Just n ->
                    a [ class "task-link", href (Api.readHref n.id) ]
                        [ NoteRef.pair n.kind n.id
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


-- Only the stages that run. Results without a PR end the build directly.
stepper : Api.Workstream -> State -> Html msg
stepper w st =
    let
        phase =
            w.phase

        r =
            st.round

        order =
            "intake" :: (if st.resultEvidence /= [] then [ "build" ] else w.stages) ++ [ "done" ]

        at =
            List.indexedMap Tuple.pair order |> List.filter (\( _, p ) -> p == phase) |> List.head |> Maybe.map Tuple.first

        gateRound =
            Api.displayGateRound phase r

        roundOf p =
            if p == "build" && r.build > 0 then
                "round " ++ String.fromInt r.build

            else if p == "gate" && gateRound > 0 then
                "round " ++ String.fromInt gateRound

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


-- One draft, two verbs. Enter steers, as it always has. A draft on its way
-- is sent once (a double-click); a new one needn't wait for it.
sendInstruction : Model -> (String -> Int -> Cmd Msg) -> ( Model, Cmd Msg )
sendInstruction model send =
    if not (hasTarget model) || String.trim model.steer == "" || (model.steerStatus == Sending && not model.steerEditedSinceSend) then
        ( model, Cmd.none )

    else
        let
            next =
                model.steerRequest + 1
        in
        ( { model | steerStatus = Sending, steerRequest = next, steerEditedSinceSend = False }
        , send (String.trim model.steer) next
        )


steerBox : Bool -> Model -> Html Msg
steerBox finished model =
    Html.form [ class "steer", onSubmit SendSteer, attribute "autocomplete" "off", id "steer" ]
        [ Ui.icon Icon.navigation
        , input [ class "steer-input", placeholder "Steer the work, or notify its agents…", value model.steer, onInput SetSteer, attribute "aria-label" "steer" ] []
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
        , div [ class "steer-verbs" ]
            [ Ui.btn ""
                [ onClick SendNotify
                , disabled (finished || String.trim model.steer == "")
                , title
                    (if finished then
                        "This workstream is finished: no agent is left to notify."

                     else
                        "Context for its agents, now and until it’s done. Wakes nobody; the brief and phase stay as they are."
                    )
                ]
                [ Ui.icon Icon.bell, text "Notify" ]
            , Ui.btn "primary" [ type_ "submit", disabled (String.trim model.steer == ""), title "Changes the work: added to the brief and sent to the builder. Can return it to Build." ] [ Ui.icon Icon.send, text "Steer" ]
            ]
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
            , Ui.agentLink d.cloud ag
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
    if m.role == "SUMMARY" then compaction m else said m


{-| Where Dagger replaced the messages above with a summary, which nobody
said: the agent goes on from it.
-}
compaction : Api.Transcript -> Html msg
compaction m =
    let
        size =
            case m.usage of
                Just u ->
                    if u.output > 0 then " · " ++ Ui.tokenSize u.output ++ " token summary" else " · summary"

                Nothing ->
                    " · summary"
    in
    details [ class "msg-compaction" ]
        [ summary [ title "The agent continued from this summary instead of the messages above." ] [ Ui.icon Icon.chevronRight, text ("Compacted" ++ size) ]
        , div [ class "prose" ] [ text m.text ]
        ]


said : Api.Transcript -> Html msg
said m =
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

        notices =
            Dict.fromList (List.map (\n -> ( n.id, n.text )) d.notifications)

        -- This one, as Conversations shows it.
        workstream =
            Related.workstream False (Related.index [ Api.Related 0 d.ws.id "TASK" (Just d.ws.phase) "" [ d.ws.id ] ])

        rows =
            if model.raw then
                List.map (\e -> ( e, rawLine e )) d.log

            else
                List.filterMap (\e -> story workstream roles questions notices e |> Maybe.map (Tuple.pair e)) d.log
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
        || List.member kind [ "prompt.added", "prompt.removed", "note.recorded", "delivery.receipt", "delivery.plan", "delivery.open", "delivery.withdraw", "delivery.update", "delivery.close", "delivery.answer", "delivery.report", "delivery.finish" ]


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
story : (String -> Html msg) -> Dict String String -> Dict String Api.Question -> Dict Int String -> FeedEntry -> Maybe ( Icon.Icon, String, List (Html msg) )
story workstream roles questions notices e =
    let
        d =
            e.data

        who h =
            case Dict.get h roles of
                Just r ->
                    b [] [ text r ]

                Nothing ->
                    span [ class "mono" ] [ text (Api.short h) ]

        notice k =
            quote 80 (Dict.get (fieldInt k d) notices |> Maybe.withDefault "")
    in
    case e.type_ of
        "workstream.created" ->
            Just ( Icon.sparkles, "tone-green", [ text "Started: ", b [] [ text (fieldStr "title" d) ] ] )

        "workstream.models" ->
            Just ( Icon.bot, "", [ text "Models saved: ", text (D.decodeValue Api.models d |> Result.map Models.describe |> Result.withDefault "") ] )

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
                    Just ( Icon.navigation, "tone-orange", [ text (decider body ++ " steered: "), quote 400 (fieldStr "text" body) ] )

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
                            decider d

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

        "notification.recorded" ->
            Just
                ( Icon.bell
                , "tone-blue"
                , [ text (decider d ++ (if fieldInt "replaces" d /= 0 then " replaced a notification: " else " notified: ")), quote 400 (fieldStr "text" d) ]
                )

        "notification.delivered" ->
            Just
                ( Icon.bell
                , "tone-muted"
                , [ who (fieldStr "handle" d)
                  , text
                        (if fieldBool "withdrawal" d then
                            " was told this no longer applies: "

                         else if fieldBool "opening" d then
                            " started with a notification: "

                         else
                            " got a notification: "
                        )
                  , notice "id"
                  ]
                )

        "notification.withdrawn" ->
            Just ( Icon.bell, "tone-muted", [ text (decider d ++ " withdrew a notification: "), notice "id" ] )

        "notification.refused" ->
            Just ( Icon.bell, "tone-muted", [ who (fieldStr "handle" d), text " can’t get notifications while it runs: its Dagger has no passive sends" ] )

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

        "engine.reopened" ->
            Just ( Icon.cloud, "tone-blue", [ text ("You asked for another Dagger Cloud engine · " ++ fieldStr "pin" d) ] )

        "question.asked" ->
            Just ( Icon.circleQuestionMark, "tone-orange", [ text "Asked: ", quote 300 (fieldStr "text" d) ] )

        "question.answered" ->
            let
                q =
                    Dict.get (fieldStr "key" d) questions
            in
            Just ( Icon.check, "tone-green", [ text (decider d ++ " answered: "), quote 300 (answerText (fieldStr "answer" d) (Maybe.map .options q |> Maybe.withDefault [])) ] )

        "question.closed" ->
            Just ( Icon.circleX, "tone-muted", [ text ("Closed " ++ fieldStr "key" d ++ ", unanswered") ] )

        "question.reopened" ->
            Just ( Icon.refreshCw, "tone-orange", [ text ("Reopened " ++ fieldStr "key" d ++ ": the answer's step failed") ] )

        "delivery.receipt" ->
            let
                outcome =
                    if D.decodeValue (D.field "rejected" D.bool) d == Ok True then
                        " rejected"

                    else if D.decodeValue (D.field "confirmed" D.bool) d == Ok True then
                        " confirmed"

                    else
                        " started"
            in
            Just ( Icon.gitPullRequest, "tone-blue", [ text ("GitHub · " ++ fieldStr "operation" d ++ outcome) ] )

        "delivery.plan" ->
            Just ( Icon.packageCheck, "tone-blue", [ text ("Builder planned " ++ Ui.plural (fieldInt "count" d) "pull request") ] )

        "delivery.open" ->
            Just ( Icon.packageCheck, "tone-blue", [ text ("Builder planned pull request on " ++ fieldStr "branch" d) ] )

        "delivery.withdraw" ->
            Just ( Icon.packageCheck, "tone-muted", [ text ("Builder withdrew planned pull request on " ++ fieldStr "branch" d) ] )

        "delivery.update" ->
            Just ( Icon.packageCheck, "tone-blue", [ text ("Builder queued update to " ++ fieldStr "pr" d) ] )

        "delivery.close" ->
            Just ( Icon.packageCheck, "tone-orange", [ text ("Builder queued close of " ++ fieldStr "pr" d) ] )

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
            Just ( Icon.notebookPen, "tone-muted", [ NoteRef.link (fieldStr "kind" d) (fieldStr "id" d), text ": ", span [ class "muted" ] [ text (clip 200 (fieldStr "text" d)) ] ] )

        "note.answered" ->
            Just ( Icon.check, "tone-green", [ text (if fieldStr "by" d == "AGENT" then "The chief decided " else "You decided "), NoteRef.link "DECISION" (fieldStr "id" d), text ": ", quote 200 (fieldStr "text" d) ] )

        "note.ready" ->
            Just ( Icon.rocket, "tone-green", [ NoteRef.link "TASK" (fieldStr "id" d), text (" is ready to start, unblocked by " ++ (if fieldStr "decidedBy" d == "AGENT" then "the chief’s answer" else "your answer")) ] )

        "note.relay-failed" ->
            Just ( Icon.circleAlert, "tone-red", [ text ((if fieldStr "by" d == "chief" then "The chief’s" else "Your") ++ " answer to " ++ fieldStr "note" d ++ " didn't reach " ++ Api.short (fieldStr "handle" d) ++ ": " ++ fieldStr "error" d) ] )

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

        "chief.acted" ->
            Just
                ( Icon.zap
                , "tone-purple"
                , [ text "The chief’s own decision: " ]
                    ++ List.intersperse (text " ") (Watching.delegated workstream (fieldStr "verb" d) (fieldStr "target" d) e.ws)
                    ++ [ text " · ", quote 400 (fieldStr "reason" d), text " · "
                       , a [ href ("/conversations/" ++ Api.escape (fieldStr "conversation" d) ++ "?turn=" ++ String.fromInt (fieldInt "turn" d)) ] [ text "Conversation" ]
                       ]
                )

        "deleted" ->
            Just ( Icon.trash2, "tone-red", [ text ("Deleted " ++ fieldStr "kind" d ++ " "), Ui.mono (fieldStr "root" d) ] )

        _ ->
            Nothing


-- Under Keep going a conversation's chief decides some of these.
decider : D.Value -> String
decider v =
    if fieldStr "by" v == "chief" then "The chief" else "You"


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


blockedBy : List String -> Dict String BlockerSummary -> Html Msg
blockedBy paths byId =
    let
        entry path =
            case Dict.get path byId of
                Just row ->
                    NoteView.dependency row.kind path (Prose.compact row.kind False row.title) Ui.none

                Nothing ->
                    NoteView.dependency "" path Ui.none Ui.none
    in
    Ui.when (not (List.isEmpty paths))
        (Ui.section { icon = Icon.ban, title = "Blocked by", count = Nothing, aside = [] }
            [ Keyed.node "div" [ class "list" ] (List.map (\path -> ( path, entry path )) paths) ]
        )


withSubmissions : D.Value -> State -> State
withSubmissions value_ st =
    let
        fresh =
            (stateOf value_).answers

        replaced a =
            List.any (\x -> x.round == a.round && x.finding == a.finding) fresh
    in
    { st
        | prs = List.foldl (\pr prs -> List.filter (\old -> old.number /= pr.number) prs ++ [ pr ]) st.prs (stateOf value_).prs
        , answers = List.filter (not << replaced) st.answers ++ fresh
        , report = if D.decodeValue (D.field "submitted" D.bool) value_ == Ok True then "submitted" else st.report
    }


delivery : WorkstreamDetail -> State -> Html Msg
delivery d st =
    let
        evidence =
            Maybe.map .evidence d.task |> Maybe.withDefault []

        ( cited, other ) =
            List.partition (\pr -> List.member pr.url evidence) st.prs

        rows =
            List.map pullRow (List.filter (\pr -> pr.number > 0) other)

        unstacked =
            if d.ws.phase == "deliver" then
                st.unstacked

            else
                Nothing
    in
    Ui.when (rows /= [] || unstacked /= Nothing)
        (Ui.section { icon = Icon.gitPullRequest, title = if cited == [] then "Delivery" else "Other pull requests", count = Nothing, aside = [] }
            [ Ui.when (List.member d.ws.phase [ "build", "gate" ] && List.member "gate" d.ws.stages) (Ui.pill Orange [] [ text "Review pending" ])
            , Maybe.map unstackedNotice unstacked |> Maybe.withDefault Ui.none
            , div [ class "list" ] rows
            ]
        )


unstackedNotice : Unstacked -> Html msg
unstackedNotice link =
    div [ class "banner banner-warn unstacked" ]
        [ Ui.icon Icon.triangleAlert
        , div []
            [ b [] [ text "Not a GitHub stack" ]
            , p [] [ text (String.join " → " (List.map (\n -> "#" ++ String.fromInt n) link.chain) ++ " on "), Ui.mono link.base ]
            , p []
                [ text
                    (if link.status == "unsupported" then
                        "This repository has no GitHub stacks."

                     else
                        link.why
                    )
                ]
            , p [] [ text "Merge from the bottom, and check each target first: commits merged into a branch that already merged stay there." ]
            ]
        ]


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
                    div [ class "list-item" ] [ NoteReader.evidence n ref ]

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
                                case Maybe.andThen .reviewers g of
                                    Just handles ->
                                        List.filter (\ag -> ag.role == "gate" && List.member ag.handle handles) d.agents

                                    Nothing ->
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
                                    (List.map (\ag -> span [ class "pill tone-muted" ] [ text (String.dropLeft (String.length ("r" ++ String.fromInt n ++ "/")) ag.name), Ui.agentLink d.cloud ag ]) finders)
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
        shown =
            List.filter (\n -> n.id /= model.id && not (n.kind == "QUESTION" && n.status == "OPEN")) model.notes
    in
    Ui.when (not (List.isEmpty shown))
        (Ui.section
            { icon = Icon.notebookPen
            , title = "Notes"
            , count = Just (List.length shown)
            , aside = [ a [ href (Api.notesHref [ ( "scope", model.id ), ( "flat", "1" ) ]) ] [ text "All" ] ]
            }
            [ div [ class "list" ]
                (List.map
                    (\n ->
                        let
                            summary =
                                Prose.noteSummary n
                        in
                        div [] [ a [ class "list-item note-line", href (Api.readHref n.id), title summary ]
                            [ NoteRef.row n.kind n.id
                                [ Ui.when (n.answeredQuestion /= "") (span [ class "ellipsis muted" ] [ text (Prose.summary n.answeredQuestion) ])
                                , span [ class "ellipsis" ] [ text summary ]
                                ]
                            , NoteView.status n
                            ]
                            , Images.gallery n.images ]
                    )
                    shown
                )
            ]
        )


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

                     else if d.engineUnavailable /= "" then
                        "none; waits for you to open an engine"

                     else
                        "released; the next event opens one"
                    )
                ]
            , span [] [ text "engine" ]
            , span [ class "engine-seen" ]
                [ text
                    (if d.ws.enginePin == "" then
                        "default"

                     else
                        "Dagger Cloud, pinned to "
                            ++ d.ws.enginePin
                            ++ (case List.filter (\s -> s.endedAt == Nothing && d.session == "held") d.sessions |> List.filterMap .engine |> List.reverse of
                                    e :: _ ->
                                        "; running " ++ String.trim (e.version ++ " " ++ e.name)

                                    [] ->
                                        "; none running"
                               )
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
                        , case s.engine of
                            Just e ->
                                span [ class "muted small", title e.name ] [ text ("Dagger Cloud " ++ e.version) ]

                            Nothing ->
                                Ui.none
                        , span [ class "grow" ] []
                        , Ui.cloudLink d.cloud s.traceId "" "the session's trace" |> Maybe.withDefault (span [ class "mono faint", title s.traceId ] [ text (String.left 8 s.traceId) ])
                        ]
                )
                (List.reverse d.sessions)
            )
        , details [ class "raw-state" ] [ summary [] [ text "Factory state" ], pre [ class "code" ] [ text (E.encode 2 d.state) ] ]
        ]
