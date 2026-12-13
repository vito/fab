module Page.Workstream exposing (Model, Msg, init, reload, update, view)

{-| A workstream: where it is, its agents (with their transcripts, and
your pause, resume, stop and messages), what happened, what needs you, and what
it delivered.
-}

import Api exposing (Agent, AgentDetail, FeedEntry, Need, Note, WorkstreamDetail)
import Browser.Dom as Dom
import Delete
import Dict exposing (Dict)
import Html exposing (Html, a, b, button, details, div, h1, input, p, pre, span, summary, text)
import Html.Attributes exposing (attribute, class, classList, disabled, href, id, placeholder, rel, target, title, type_, value)
import Html.Events exposing (onClick, onInput, onSubmit)
import Html.Keyed as Keyed
import Icon
import Json.Decode as D
import Json.Encode as E
import Needs
import Process
import Set exposing (Set)
import Shared exposing (Shared)
import Task
import Ui exposing (Tone(..))
import When


type alias Model =
    { id : String
    , detail : Maybe WorkstreamDetail
    , gone : Bool
    , error : String
    , notes : List Note
    , needs : List Need
    , queues : List Api.Queue
    , blockers : Dict String Note
    , cards : Needs.Model
    , delete : Maybe Delete.Model
    , open : Set String
    , transcripts : Dict String (Result String AgentDetail)
    , messages : Dict String String
    , agentStatus : Dict String String
    , pending : Set String
    , generation : Int
    , paused : Set String
    , confirmStop : Maybe String
    , steer : String
    , steerStatus : String
    , raw : Bool
    , menu : Bool
    , notice : String
    }


type Msg
    = GotDetail Int (Result Api.Error WorkstreamDetail)
    | GotNotes (Result Api.Error (List Note))
    | GotNeeds (Result Api.Error (List Need))
    | GotQueues (Result Api.Error (List Api.Queue))
    | GotBlocker String (Result Api.Error Api.NoteHistory)
    | ToggleTranscript String
    | GotTranscript Int String (Result Api.Error AgentDetail)
    | SetMessage String String
    | SendMessage String Bool
    | Sent String (Result Api.Error Api.SendResult)
    | Pause Agent
    | Resume Agent
    | Stop Agent
    | CancelStop
    | Verbed Agent String (Result Api.Error String)
    | CheckPause String Int
    | CheckedPause String Int (Result Api.Error String)
    | SetSteer String
    | SendSteer
    | Steered (Result Api.Error ())
    | ToggleRaw
    | ToggleMenu
    | Tick
    | Ticked (Result Api.Error ())
    | OpenDelete
    | NeedsMsg Needs.Msg
    | DeleteMsg Delete.Msg
    | NoOp


init : Shared -> String -> Maybe String -> ( Model, Cmd Msg )
init _ wsId agent =
    let
        model =
            { id = wsId
            , detail = Nothing
            , gone = False
            , error = ""
            , notes = []
            , needs = []
            , queues = []
            , blockers = Dict.empty
            , cards = Needs.init
            , delete = Nothing
            , open = Maybe.map Set.singleton agent |> Maybe.withDefault Set.empty
            , transcripts = Dict.empty
            , messages = Dict.empty
            , agentStatus = Dict.empty
            , pending = Set.empty
            , generation = 0
            , paused = Set.empty
            , confirmStop = Nothing
            , steer = ""
            , steerStatus = ""
            , raw = False
            , menu = False
            , notice = ""
            }
    in
    ( model
    , Cmd.batch
        [ reload model
        , case agent of
            Just h ->
                scrollTo h

            Nothing ->
                Cmd.none
        ]
    )


scrollTo : String -> Cmd Msg
scrollTo handle =
    Process.sleep 300
        |> Task.andThen (\_ -> Dom.getElement ("agent-" ++ handle))
        |> Task.andThen (\e -> Dom.setViewport 0 (e.element.y - 96))
        |> Task.attempt (\_ -> NoOp)


reload : Model -> Cmd Msg
reload model =
    Cmd.batch
        ([ Api.getWorkstream model.id (GotDetail model.generation)
         , Api.getNotes [ ( "scope", model.id ) ] GotNotes
         , Api.getNeeds model.id GotNeeds
         , Api.getPromptQueues GotQueues
         ]
            ++ List.map (\h -> Api.getAgent h (GotTranscript model.generation h)) (Set.toList (Set.diff model.open model.pending))
        )


update : Shared -> Msg -> Model -> ( Model, Cmd Msg )
update shared msg model =
    case msg of
        GotDetail generation (Ok d) ->
            if generation /= model.generation then
                ( model, Cmd.none )

            else
                let
                    -- Keep a live confirmation until the ledger catches up
                    -- or a newer live read or control supersedes it.
                    keep h =
                        List.any (\a -> a.handle == h && pausable a.state) d.agents
                in
                ( { model | detail = Just d, gone = False, error = "", paused = Set.filter keep model.paused }
                , Cmd.batch
                    (List.map (\b -> Api.getNote b (GotBlocker b))
                        (Maybe.map .blockedOn d.task |> Maybe.withDefault [])
                    )
                )

        GotDetail generation (Err e) ->
            if generation /= model.generation then
                ( model, Cmd.none )

            else if e.status == 404 then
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

        ToggleTranscript h ->
            if Set.member h model.open then
                ( { model | open = Set.remove h model.open }, Cmd.none )

            else
                ( { model | open = Set.insert h model.open }, Api.getAgent h (GotTranscript model.generation h) )

        GotTranscript generation h r ->
            if generation /= model.generation then
                ( model, Cmd.none )

            else
                let
                    live =
                        Result.map .liveState r |> Result.withDefault ""

                    pauses =
                        if live /= "" && live /= "PAUSED" then
                            Set.remove h model.paused

                        else
                            model.paused
                in
                ( { model | transcripts = Dict.insert h (Result.mapError .message r) model.transcripts, paused = pauses }, Cmd.none )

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
            if result.deliveryError /= "" then
                -- An interrupt discarded this input. Keep it for manual retry.
                finishAction model h (deliveryFailure result.ref result.deliveryError)

            else
                -- Even on a resume failure the message is already in the mailbox.
                let
                    accepted =
                        { model | messages = Dict.remove h model.messages }
                in
                finishAction (if result.resumed then clearPause accepted h else accepted) h (sendStatus result)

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

        Verbed ag "pause" (Ok state) ->
            if state == "PAUSED" then
                confirmedPause model ag.handle

            else
                -- Interrupt can return before the running step has unwound.
                -- Keep submission disabled until the live state catches up.
                -- Four 1.1s requests plus three 500ms delays at most.
                ( model, Api.getAgentState ag.handle (CheckedPause ag.handle 3) )

        CheckPause h remaining ->
            ( model, Api.getAgentState h (CheckedPause h remaining) )

        CheckedPause h remaining response ->
            let
                state =
                    Result.withDefault "" response
            in
            if state == "PAUSED" then
                confirmedPause model h

            else if remaining == 0 || gone state || state == "FAILED" then
                finishAction model h "Pause not confirmed. Check the agent state before sending."

            else
                ( model, Process.sleep 500 |> Task.perform (\_ -> CheckPause h (remaining - 1)) )

        Verbed ag verb (Ok _) ->
            finishAction (clearPause model ag.handle) ag.handle (if verb == "resume" then "Resumed without sending a new message." else "Stopped.")

        Verbed ag verb (Err e) ->
            finishAction model ag.handle ("Could not " ++ verb ++ ": " ++ e.message)

        SetSteer s ->
            ( { model | steer = s }, Cmd.none )

        SendSteer ->
            if String.trim model.steer == "" then
                ( model, Cmd.none )

            else
                ( { model | steerStatus = "Sending…" }, Api.steer model.id (String.trim model.steer) Steered )

        Steered (Ok ()) ->
            ( { model | steer = "", steerStatus = "Sent to the factory." }, reload model )

        Steered (Err e) ->
            ( { model | steerStatus = e.message }, Cmd.none )

        ToggleRaw ->
            ( { model | raw = not model.raw }, Cmd.none )

        ToggleMenu ->
            ( { model | menu = not model.menu }, Cmd.none )

        Tick ->
            ( { model | menu = False, notice = "Stepping…" }, Api.tick model.id Ticked )

        Ticked (Ok ()) ->
            ( { model | notice = "" }, reload model )

        Ticked (Err e) ->
            ( { model | notice = e.message }, Cmd.none )

        OpenDelete ->
            let
                ( d, cmd ) =
                    Delete.open "workstream" model.id
            in
            ( { model | menu = False, delete = Just d }, Cmd.map DeleteMsg cmd )

        NeedsMsg m ->
            let
                ( cards, cmd, outs ) =
                    Needs.update m model.cards
            in
            List.foldl (handleOut shared) ( { model | cards = cards }, Cmd.map NeedsMsg cmd ) outs

        DeleteMsg m ->
            case model.delete of
                Just d ->
                    let
                        ( d2, cmd, out ) =
                            Delete.update m d
                    in
                    case out of
                        Just Delete.Gone ->
                            if d.kind == "workstream" then
                                ( { model | delete = Nothing }, Ui.navigate shared.key (Api.scopeHref (parentOf model.id)) )

                            else
                                ( { model | delete = Nothing }, reload model )

                        Just Delete.Closed ->
                            ( { model | delete = Nothing }, Cmd.none )

                        Nothing ->
                            ( { model | delete = Just d2 }, Cmd.map DeleteMsg cmd )

                Nothing ->
                    ( model, Cmd.none )

        NoOp ->
            ( model, Cmd.none )


handleOut : Shared -> Needs.Out -> ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
handleOut shared out ( model, cmd ) =
    case out of
        Needs.Reload ->
            ( model, Cmd.batch [ cmd, reload model ] )

        Needs.ShowAgent ws handle ->
            if ws == model.id then
                ( { model | open = Set.insert handle model.open }
                , Cmd.batch [ cmd, Api.getAgent handle (GotTranscript model.generation handle), scrollTo handle ]
                )

            else
                ( model, Cmd.batch [ cmd, Ui.navigate shared.key (Api.wsHref ws ++ "?agent=" ++ handle) ] )

        Needs.Delete kind root ->
            let
                ( d, dcmd ) =
                    Delete.open kind root
            in
            ( { model | delete = Just d }, Cmd.batch [ cmd, Cmd.map DeleteMsg dcmd ] )


parentOf : String -> String
parentOf id =
    String.split "/" id |> List.reverse |> List.drop 1 |> List.reverse |> String.join "/"



-- STATE: what the page reads of the factory's state


type alias Gate =
    { round : Int, verdict : String, report : String, head : String }


type alias FindingAnswer =
    { round : Int, finding : Int, status : String, commit : String, note : String }


type alias State =
    { prs : List Api.Pull
    , round : Api.Rounds
    , gates : List Gate
    , answers : List FindingAnswer
    , report : String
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

        dec =
            D.map5 State
                (listOf "prs" pullDec)
                (D.oneOf [ D.field "round" (D.map2 Api.Rounds (int "build") (int "gate")), D.succeed { build = 0, gate = 0 } ])
                (listOf "gates" (D.map4 Gate (int "round") (str "verdict") (str "report") (str "head")))
                (listOf "answers" (D.map5 FindingAnswer (int "round") (int "finding") (str "status") (str "commit") (str "note")))
                (D.oneOf [ D.field "report" (str "status"), D.succeed "" ])
    in
    D.decodeValue dec v |> Result.withDefault { prs = [], round = { build = 0, gate = 0 }, gates = [], answers = [], report = "" }



-- VIEW


view : Shared -> Model -> { title : String, body : List (Html Msg) }
view shared model =
    { title = model.id ++ " · fab"
    , body =
        [ if model.gone then
            div [ class "gone" ]
                [ Ui.icon Icon.ban
                , h1 [] [ text "No such workstream" ]
                , p [ class "muted" ] [ Ui.mono model.id, text " is not here (deleted?)." ]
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
        , case model.delete of
            Just dm ->
                Html.map DeleteMsg (Delete.view dm)

            Nothing ->
                Ui.none
        ]
    }


page : Shared -> Model -> WorkstreamDetail -> Html Msg
page shared model d =
    let
        st =
            stateOf d.state
    in
    div []
        [ header shared model d st
        , div [ class "layout" ]
            [ div [ class "main" ]
                [ Ui.when (d.ws.error /= "") (Ui.errorBanner d.ws.error)
                , steerBox model
                , agentsSection shared model d
                , activity shared model d
                ]
            , Html.aside [ class "rail" ]
                [ Ui.section { icon = Icon.inbox, title = "Needs you", count = if List.isEmpty model.needs then Nothing else Just (List.length model.needs), aside = [] }
                    [ Html.map NeedsMsg (Needs.view shared.clock { showWs = False, emptyText = "Nothing needs you here." } model.needs model.cards) ]
                , blockedBy d model
                , delivery shared d st
                , gates d st
                , notesSection model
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
            w.phase == "done" || w.phase == "failed"

        elapsed =
            When.duration ((if ended then w.updatedAt else shared.clock.now) - w.createdAt)

        own =
            List.filter (\s -> not s.housekeeping && s.traceId /= "") d.sessions

        current =
            case List.filter (\s -> s.endedAt == Nothing) own |> List.reverse of
                s :: _ ->
                    Just s

                [] ->
                    List.reverse own |> List.head
    in
    div [ class "page-head" ]
        [ div [ class "page-crumbs" ] [ Ui.crumbs w.id ]
        , div [ class "page-title-row" ]
            [ h1 [ class "page-title" ] [ text w.title ]
            , Ui.phasePill w.phase
            , case d.task of
                Just t ->
                    Ui.when t.blocked (Ui.pill Red [ title ("blocked on " ++ String.join ", " t.blockedOn) ] [ Ui.icon Icon.ban, text "blocked" ])

                Nothing ->
                    Ui.none
            , span [ class "grow" ] []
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
                        [ button [ type_ "button", class "menu-item", onClick Tick, id "tick", title "Step the factory now, as the ticker would" ] [ Ui.icon Icon.refreshCw, text "Tick" ]
                        , a [ class "menu-item", href (Api.scopeHref w.id) ] [ Ui.icon Icon.folderTree, text "Scope" ]
                        , a [ class "menu-item", href (Api.memoryHref [ ( "scope", w.id ) ]) ] [ Ui.icon Icon.brain, text "Notes" ]
                        , button [ type_ "button", class "menu-item danger", onClick OpenDelete, id "delete" ] [ Ui.icon Icon.trash2, text "Delete…" ]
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
                , span [ title ("started " ++ When.local shared.clock.zone w.createdAt) ] [ Ui.icon Icon.clock, text ((if ended then "ran " else "running ") ++ elapsed) ]
                , case d.parents of
                    p :: _ ->
                        a [ href (Api.wsHref p), title "the workstream it is part of" ] [ Ui.icon Icon.layers, text ("part of " ++ p) ]

                    [] ->
                        Ui.none
                ]
                ++ List.map Ui.prChip st.prs
            )
        , stepper w.phase st.round
        , Ui.when (model.notice /= "") (div [ class "hint" ] [ text model.notice ])
        ]


stepper : String -> Api.Rounds -> Html msg
stepper phase r =
    let
        order =
            [ "intake", "build", "gate", "deliver", "done" ]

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


steerBox : Model -> Html Msg
steerBox model =
    Html.form [ class "steer", onSubmit SendSteer, attribute "autocomplete" "off", id "steer" ]
        [ Ui.icon Icon.navigation
        , input [ class "steer-input", placeholder "Steer this workstream: it goes into the brief and to the builder…", value model.steer, onInput SetSteer, attribute "aria-label" "steer" ] []
        , Ui.when (model.steerStatus /= "") (span [ class "hint" ] [ text model.steerStatus ])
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


confirmedPause : Model -> String -> ( Model, Cmd Msg )
confirmedPause model h =
    finishAction { model | paused = Set.insert h model.paused } h pauseHint


pauseHint : String
pauseHint =
    "Paused. Resume as is, or open the transcript to send guidance and resume."


clearPause : Model -> String -> Model
clearPause model h =
    { model | paused = Set.remove h model.paused, transcripts = Dict.remove h model.transcripts }


finishAction : Model -> String -> String -> ( Model, Cmd Msg )
finishAction model h status =
    let
        -- A refresh issued before this action completed cannot contradict
        -- its observation, even if it arrives after the new requests.
        next =
            { model
                | generation = model.generation + 1
                , pending = Set.remove h model.pending
                , agentStatus = Dict.insert h status model.agentStatus
            }
    in
    ( next, reload next )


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


deliveryFailure : String -> String -> String
deliveryFailure ref problem =
    String.trim ("Not delivered " ++ ref) ++ ". Review before sending again. " ++ problem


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
agentRow shared model d recorded =
    let
        isOpen =
            Set.member recorded.handle model.open

        -- A transcript can see the interrupt finish before the next ledger
        -- poll. Don't replace a newer or terminal row with an old read.
        livePause =
            case Dict.get recorded.handle model.transcripts of
                Just (Ok t) ->
                    isOpen && t.liveState == "PAUSED" && t.agent.updatedAt >= recorded.updatedAt

                _ ->
                    False

        ag =
            if pausable recorded.state && (livePause || Set.member recorded.handle model.paused) then
                { recorded | state = "PAUSED" }

            else
                recorded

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
                Ui.when (s /= pauseHint || ag.state == "PAUSED") (div [ class "hint", attribute "role" "status" ] [ text s ])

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
            Ui.cloudLink d.cloud x.traceId x.spanId e.type_ |> Maybe.withDefault Ui.none

        Nothing ->
            Ui.none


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

                problem =
                    fieldStr "deliveryError" d
            in
            Just
                ( Icon.messageSquareText
                , "tone-muted"
                , [ text (from ++ " → "), who (fieldStr "handle" d)
                  , if problem /= "" then
                        span [ class "tone-red" ] [ text (" · " ++ deliveryFailure (fieldStr "ref" d) problem) ]

                    else
                        Ui.when (outcome /= "" || fieldStr "by" d /= "factory") (span [ class "muted" ] [ text (" · " ++ deliveryLabel (fieldStr "ref" d) outcome) ])
                  , Ui.when (problem == "" && fieldBool "resume" d) (span [ class "faint" ] [ text " (resume requested)" ])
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

        "report.added" ->
            Just ( Icon.fileText, "tone-cyan", [ text "Report: ", a [ href (fieldStr "url" d), target "_blank" ] [ text (fieldStr "name" d) ] ] )

        "note" ->
            Just ( Icon.notebookPen, "tone-muted", [ span [ class "muted" ] [ text (D.decodeValue D.string d |> Result.withDefault (E.encode 0 d)) ] ] )

        "note.recorded" ->
            Just ( Icon.notebookPen, "tone-purple", [ b [] [ text (String.toLower (fieldStr "kind" d)) ], text " ", a [ class "mono", href (Api.scopeHref (fieldStr "id" d)) ] [ text (fieldStr "id" d) ], text ": ", span [ class "muted" ] [ text (clip 200 (fieldStr "text" d)) ] ] )

        "note.answered" ->
            Just ( Icon.check, "tone-green", [ text "You decided ", span [ class "mono" ] [ text (fieldStr "id" d) ], text ": ", quote 200 (fieldStr "text" d) ] )

        "note.ready" ->
            Just ( Icon.rocket, "tone-green", [ a [ class "mono", href (Api.scopeHref (fieldStr "id" d)) ] [ text (fieldStr "id" d) ], text " is ready to start, unblocked by your answer" ] )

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
            Ui.when (not (List.isEmpty t.blockedOn))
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
                                    , a [ class "mono", href (Api.noteHref bid (Maybe.map .workstream n |> Maybe.withDefault False)) ] [ text bid ]
                                    , span [ class "muted ellipsis" ] [ text (Maybe.map (.text >> firstLine) n |> Maybe.withDefault "") ]
                                    ]
                            )
                            t.blockedOn
                        )
                    ]
                )

        Nothing ->
            Ui.none


firstLine : String -> String
firstLine s =
    String.lines s |> List.head |> Maybe.withDefault ""


delivery : Shared -> WorkstreamDetail -> State -> Html Msg
delivery shared d st =
    let
        final =
            List.filter (\r -> r.name == "report.html") d.reports |> List.reverse |> List.head
    in
    Ui.when (st.prs /= [] || final /= Nothing || st.report /= "")
        (Ui.section { icon = Icon.packageCheck, title = "Delivery", count = Nothing, aside = [] }
            [ div [ class "list" ]
                (List.map
                    (\pr ->
                        div [ class "list-item" ]
                            [ Ui.prChip pr
                            , span [ class "ellipsis" ] [ text (if pr.title == "" then pr.branch else pr.title) ]
                            ]
                    )
                    st.prs
                    ++ [ case final of
                            Just r ->
                                div [ class "list-item" ]
                                    [ a [ class "chip chip-open", href r.url, target "_blank" ] [ Ui.icon Icon.fileText, text "Final report" ]
                                    , Ui.timeAgo shared.clock r.at
                                    ]

                            Nothing ->
                                case st.report of
                                    "writing" ->
                                        div [ class "list-item hint" ] [ Ui.spinner, text "The reporter is writing the report." ]

                                    "failed" ->
                                        div [ class "list-item hint" ] [ Ui.icon Icon.circleAlert, text "The reporter wrote no report." ]

                                    _ ->
                                        Ui.none
                       ]
                )
            ]
        )


gates : WorkstreamDetail -> State -> Html Msg
gates d st =
    let
        rounds =
            List.reverse (List.range 1 st.round.gate)
    in
    Ui.when (not (List.isEmpty rounds))
        (Ui.section { icon = Icon.shieldCheck, title = "Gate rounds", count = Nothing, aside = [] }
            [ div [ class "list" ]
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
                                [ b [] [ text ("Round " ++ String.fromInt n) ]
                                , case g of
                                    Just x ->
                                        Ui.pill (if x.verdict == "PASS" then Green else Red) [] [ text x.verdict ]

                                    Nothing ->
                                        Ui.pill Muted [] [ text "no verdict" ]
                                , Ui.when (mine /= []) (span [ class "faint" ] [ text (Ui.plural (List.length mine) "answer") ])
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
                                                [ Ui.mono ("#" ++ String.fromInt x.finding)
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
                                    pre [ class "code report" ] [ text x.report ]

                                Nothing ->
                                    Ui.none
                            ]
                    )
                    rounds
                )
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
                        a [ class "list-item note-line", href (Api.noteHref n.id n.workstream), title n.text ]
                            [ noteIcon n
                            , span [ class "note-line-text" ]
                                [ span [ class "ellipsis" ] [ text (firstLine n.text) ]
                                , span [ class "mono faint" ] [ text (rel n) ]
                                ]
                            , Ui.when n.blocked (Ui.pill Red [] [ text "blocked" ])
                            ]
                    )
                    shown
                )
            ]
        )


noteIcon : Note -> Html msg
noteIcon n =
    let
        ( i, tone ) =
            if n.status == "DONE" then
                ( Icon.circleCheck, "tone-green" )

            else if n.status == "DROPPED" then
                ( Icon.circleX, "tone-muted" )

            else
                case n.kind of
                    "TASK" ->
                        ( Icon.listTodo, "tone-blue" )

                    "DECISION" ->
                        ( Icon.lightbulb, if n.by == "USER" then "tone-orange" else "tone-purple" )

                    _ ->
                        ( Icon.circleQuestionMark, "tone-orange" )
    in
    span [ class "note-icon", class tone, title (String.toLower n.kind ++ " · " ++ String.toLower n.status ++ (if n.by == "USER" then " · by you" else " · by an agent")) ] [ Ui.icon i ]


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
