module Page.Home exposing (Model, Msg, Prefill, init, jump, reload, subscriptions, update, view)

{-| The factory floor: Build → Gate → Deliver side by side, with Needs you
and Latest updates beside them. All work under way, ready to start or
waiting on you is on the page, which grows with it; only history is
summarised. Every count opens its queue on demand. Rank there comes from
Needs and Ready, not from workstream activity. Pin the reading pane to a
card, never a rank.
-}

import Browser.Events
import Json.Decode as D
import Api exposing (CatalogModel, Need, Ready, Summary)
import Browser.Dom as Dom
import Delete
import NoteReader
import Dict
import Html exposing (Html, a, div, form, h1, input, span, text, textarea)
import Html.Attributes exposing (attribute, class, classList, disabled, href, id, placeholder, rows, title, value)
import Html.Events exposing (onClick, onInput, onSubmit)
import Html.Keyed as Keyed
import Icon
import NoteRef
import NoteView
import ModelPicker
import Models
import Needs
import Prose
import Set exposing (Set)
import Shared exposing (Shared)
import Stages
import Task
import Ui exposing (Tone(..))
import When


{-| Prefill starts a workstream at a ready TASK (Home?start=<id>&…).
-}
type alias Prefill =
    { start : String
    , title : String
    , brief : String
    , repos : List String
    , base : String
    }


type alias Composer =
    { open : Bool
    , title : String
    , repo : String
    , base : String
    , path : String
    , brief : String
    , pathEdited : Bool
    , start : String
    , repos : List String
    , stages : List String
    , prs : String
    , cloud : Bool
    , overrides : Dict.Dict String Api.ModelChoice
    , modelSearch : Models.Search
    , status : ComposerStatus
    }


type ComposerStatus
    = Idle
    | Starting
    | Started String
    | Failed String


emptyComposer : Composer
emptyComposer =
    { open = False, title = "", repo = "", base = "", path = "", brief = "", pathEdited = False, start = "", repos = [], stages = Stages.all, prs = "", cloud = False, overrides = Dict.empty, modelSearch = Models.closed, status = Idle }


{-| existing are the pull requests typed so far, separated by spaces, commas
or lines.
-}
existing : Composer -> List String
existing c =
    String.replace "," " " c.prs |> String.words |> List.filter ((/=) "")


{-| missing says what Start still needs, if anything.
-}
missing : Composer -> Maybe String
missing c =
    if String.trim c.title == "" then
        Just "Add a title"

    else if not (List.member "build" c.stages) && existing c == [] then
        Just "Name the PRs to review"

    else
        Nothing


{-| Notifying is a notification being written for some of the workstreams that
were unfinished when it was opened: live updates don't move the choices.
-}
type alias Notifying =
    { choices : List Summary
    , chosen : Set String
    , text : String
    , status : NotifyStatus
    }


type NotifyStatus
    = Writing
    | Sending
    | Refused String
    | Sent Api.Notified


unfinished : Model -> List Summary
unfinished model =
    List.filter (\w -> not (List.member w.ws.phase [ "done", "abandoned" ])) model.workstreams


type Queue
    = Waiting
    | Questions
    | Pulls
    | Tasks
    | Phase String


type Item
    = Ask Need
    | Start Ready
    | Work Summary


type alias Model =
    { workstreams : List Summary
    , generation : Int
    , applied : Dict.Dict String Int
    , barrier : Int
    , jumpTarget : String
    , queue : Maybe Queue
    , selection : Maybe String
    , narrow : Bool
    , reading : Bool
    , search : Maybe String
    , needs : List Need
    , ready : List Ready
    , detail : Maybe (Result Api.Error Api.NoteHistory)
    , detailRequest : Int
    , models : List CatalogModel
    , defaults : Api.Defaults
    , errors : Dict.Dict String String
    , composer : Composer
    , notifying : Maybe Notifying
    , cards : Needs.Model
    , delete : Delete.Model
    }


type Msg
    = GotWorkstreams Int (Result Api.Error (List Summary))
    | GotNeeds Int (Result Api.Error (List Need))
    | GotReady Int (Result Api.Error (List Ready))
    | GotDetail Int (Result Api.Error Api.NoteHistory)
    | Resize Int
    | Switch Queue
    | Pick Queue String
    | CloseQueues
    | Read String
    | RetryDetail
    | CloseReader
    | Search (Maybe String)
    | GotModels (Result Api.Error (List CatalogModel))
    | GotDefaults (Result Api.Error Api.Defaults)
    | Open
    | Collapse
    | SetTitle String
    | SetRepo String
    | SetBase String
    | SetPath String
    | SetBrief String
    | SetStages (List String)
    | SetPrs String
    | SetCloud Bool
    | SetModel Models.Search String Api.ModelChoice
    | UseDefault String
    | ModelSearch Models.Search
    | Submit
    | Created (Result Api.Error Api.Workstream)
    | StartReady Ready
    | OpenNotify
    | CloseNotify
    | SetNotice String
    | Choose (List String) Bool
    | SendNotice
    | Notified (Result Api.Error Api.Notified)
    | NeedsMsg Needs.Msg
    | DeleteMsg Delete.Msg
    | NoOp


init : Shared -> Maybe Prefill -> String -> ( Model, Cmd Msg )
init _ prefill fragment =
    let
        model =
            { workstreams = [], needs = [], ready = [], detail = Nothing, detailRequest = 0, models = [], defaults = { models = Api.engineModels, cloudEngine = Err "", tangled = "", automatic = [] }, errors = Dict.empty, composer = emptyComposer, notifying = Nothing, cards = Needs.init, delete = Delete.init
            , generation = 0, applied = Dict.empty, barrier = 0, jumpTarget = fragment, queue = Nothing, selection = Nothing
            , narrow = False, reading = False, search = Nothing
            }

        ( filled, cmd ) =
            case prefill of
                Just p ->
                    fill p model

                Nothing ->
                    ( model, Cmd.none )
    in
    reloadWith (Cmd.batch [ Api.getModels GotModels, Api.getDefaults GotDefaults, Task.perform (.viewport >> .width >> round >> Resize) Dom.getViewport, cmd ]) filled


subscriptions : Sub Msg
subscriptions =
    Browser.Events.onResize (\width _ -> Resize width)


reload : Model -> ( Model, Cmd Msg )
reload =
    request Cmd.none


-- Explicit jumps and completed writes invalidate earlier reads. Ordinary
-- feed traffic doesn't: a slow, successful response can still advance its
-- own queue, even if another request was started while it was in flight.
reloadWith : Cmd Msg -> Model -> ( Model, Cmd Msg )
reloadWith cmd model =
    request cmd { model | barrier = model.generation + 1 }


request : Cmd Msg -> Model -> ( Model, Cmd Msg )
request cmd model =
    let
        g = model.generation + 1
    in
    ( { model | generation = g }
    , Cmd.batch [ cmd, Api.getWorkstreams (GotWorkstreams g), Api.getNeeds "" (GotNeeds g), Api.getReady "" (GotReady g) ]
    )


{-| fill prefills the composer to start a workstream at a ready TASK (its
id is the path: starting there adopts the TASK), with its repo if it
names exactly one. Nothing starts until you press Start.
-}
fill : Prefill -> Model -> ( Model, Cmd Msg )
fill p model =
    let
        one =
            case p.repos of
                [ r ] ->
                    r

                _ ->
                    ""
    in
    ( { model
        | composer =
            { emptyComposer
                | open = True
                , title = p.title
                , brief = p.brief
                , repo = one
                , base = if p.base == "" then "main" else p.base
                , path = p.start
                , pathEdited = True
                , start = p.start
                , repos = p.repos
            }
      }
    , Task.attempt (\_ -> NoOp)
        (Dom.focus
            (if one == "" then
                "composer-repo"

             else
                "composer-start"
            )
        )
    )


{-| autoPath is the path suggested from the title, under the repo's name
(vito/fab → fab/<slug>), until you type one.
-}
autoPath : Composer -> Composer
autoPath c =
    if c.pathEdited then
        c

    else
        let
            repoName =
                String.trim c.repo
                    |> (\r -> if String.endsWith ".git" r then String.dropRight 4 r else r)
                    |> String.split "/"
                    |> List.reverse
                    |> List.head
                    |> Maybe.withDefault ""

            root =
                Ui.slug (if repoName == "" then "fab" else repoName)
        in
        { c
            | path =
                if String.trim c.title == "" then
                    ""

                else
                    root ++ "/" ++ Ui.slug c.title
        }


jump : String -> Model -> ( Model, Cmd Msg )
jump fragment model =
    if String.startsWith "answer-" fragment || fragment == "needs-you" then
        reloadWith Cmd.none { model | jumpTarget = fragment, search = Nothing }

    else
        ( { model | jumpTarget = "" }, Cmd.none )


itemKey : Item -> String
itemKey item =
    case item of
        Ask n -> Needs.cardKey n
        Start r -> "ready:" ++ r.id
        Work w -> "ws:" ++ w.ws.id


openPulls : Summary -> List Api.Pull
openPulls w =
    List.filter (\pr -> String.toUpper pr.state == "OPEN" && not (Api.held pr)) w.prs


-- A draft fab holds, on a forge without any.
holdsDraft : Summary -> Bool
holdsDraft w =
    List.any (\pr -> String.toUpper pr.state == "OPEN" && Api.held pr) w.prs


isNote : Need -> Bool
isNote n =
    case n.item of
        Api.NeedNote _ -> True
        _ -> False


items : Model -> Queue -> List Item
items model queue =
    case queue of
        Waiting -> List.filter .urgent model.needs |> List.map Ask
        Questions -> List.filter isNote model.needs |> List.map Ask
        Tasks -> List.map Start model.ready
        Pulls -> List.filter (openPulls >> List.isEmpty >> not) model.workstreams |> List.map Work
        Phase phase -> List.filter (\w -> w.ws.phase == phase) model.workstreams |> List.map Work


selectFirst : Queue -> Model -> Model
selectFirst queue model =
    { model | queue = Just queue, selection = List.head (items model queue) |> Maybe.map itemKey, reading = False, jumpTarget = "" }


-- If the chosen item goes away, leave its place empty. In particular,
-- never put another Send button under a finger during a live refresh.
settle : Model -> Model
settle model =
    case ( model.queue, model.selection, model.jumpTarget ) of
        ( Just q, Nothing, "" ) -> selectFirst q model
        _ -> model


-- A fragment jump targets the pane, not the nested list. Align the
-- selected row below the sticky heading without moving page focus.
revealSelection : Cmd Msg
revealSelection =
    Task.map3 (\row heading list -> list.viewport.y + row.element.y - heading.element.y - heading.element.height)
        (Dom.getElement "inbox-selection")
        (Dom.getElement "needs-you")
        (Dom.getViewportOf "inbox-list")
        |> Task.andThen (Dom.setViewportOf "inbox-list" 0)
        |> Task.attempt (always NoOp)


receivedNeeds : List Need -> Model -> ( Model, Cmd Msg )
receivedNeeds needs model =
    let
        ( syncedCards, previewCmd ) =
            ( Needs.sync needs model.cards, Cmd.none )

        fresh = { model | needs = needs, cards = syncedCards, jumpTarget = "" }
        target = model.jumpTarget
        withPreview ( m, c ) = ( m, Cmd.batch [ c, Cmd.map NeedsMsg previewCmd ] )
    in
    withPreview <|
        if String.startsWith "answer-" target then
            let
                match = needs |> List.filter (\n -> "answer-" ++ n.id == target) |> List.head
                key = Maybe.map Needs.cardKey match
                queue = if Maybe.map .urgent match == Just False then Questions else Waiting
            in
            ( { fresh | queue = Just queue, selection = Just (Maybe.withDefault "missing" key), reading = True }
            , Cmd.batch [ revealSelection, Dom.focus target |> Task.attempt (always NoOp) ]
            )

        else if target == "needs-you" then
            ( selectFirst Waiting fresh
            , Cmd.batch
                [ Dom.setViewport 0 0 |> Task.attempt (always NoOp)
                , Dom.setViewportOf "inbox-list" 0 0 |> Task.attempt (always NoOp)
                ]
            )

        else if model.queue == Nothing then
            -- The floor is the landing page. Queues open only when asked.
            ( fresh, Cmd.none )

        else if model.queue == Just Waiting && List.any (\n -> not n.urgent && Just (Needs.cardKey n) == model.selection) needs then
            -- The same question is still open. Keep its reader and draft even
            -- when the last workstream stops waiting.
            ( { fresh | queue = Just Questions }, revealSelection )

        else
            ( settle fresh, Cmd.none )


update : Shared -> Msg -> Model -> ( Model, Cmd Msg )
update shared msg model =
    let
        ( next, cmd ) =
            step shared msg model

        requestId = model.detailRequest + 1

        source = if next.queue == Just Tasks then "Ready" else "Needs you"
        retry =
            case ( msg, model.detail ) of
                ( Read _, Just (Err _) ) -> True
                ( RetryDetail, Just (Err _) ) -> True
                _ -> False

        changed =
            retry || next.selection /= model.selection || next.reading /= model.reading || next.narrow /= model.narrow
                || Dict.get source next.applied /= Dict.get source model.applied
    in
    if changed && (not next.narrow || next.reading) then
        let
            load path =
                ( { next | detailRequest = requestId, detail = if next.selection == model.selection then model.detail else Nothing }
                , Cmd.batch [ cmd, Api.getNote path (GotDetail requestId) ]
                )
        in
        case selectedItem next of
            Just (Start r) -> load r.id
            Just (Ask n) -> if isNote n then load n.id else ( next, cmd )
            _ -> ( next, cmd )
    else
        ( next, cmd )


selectedItem : Model -> Maybe Item
selectedItem model =
    model.queue |> Maybe.andThen (\q -> items model q |> List.filter (\i -> Just (itemKey i) == model.selection) |> List.head)


step : Shared -> Msg -> Model -> ( Model, Cmd Msg )
step shared msg model =
    let
        composer =
            model.composer

        setComposer c =
            ( { model | composer = c }, Cmd.none )

        resetPane =
            Dom.setViewportOf "inbox-pane" 0 0 |> Task.attempt (always NoOp)

        -- A send in flight owns the dialog until it answers.
        notifying change =
            ( { model
                | notifying =
                    Maybe.map (\n -> if n.status == Sending then n else change { n | status = Writing }) model.notifying
              }
            , Cmd.none
            )

        receive generation source result apply =
            if generation < model.barrier || generation <= (Dict.get source model.applied |> Maybe.withDefault 0) then
                ( model, Cmd.none )
            else
                case result of
                    Err e ->
                        ( { model | errors = Dict.insert source e.message model.errors }, Cmd.none )

                    Ok data ->
                        apply data { model | errors = Dict.remove source model.errors, applied = Dict.insert source generation model.applied }
    in
    case msg of
        GotWorkstreams g result ->
            receive g "Workstreams" result <| \ws fresh ->
                let
                    recent = ws |> List.filter (\w -> w.ws.phase /= "abandoned") |> List.sortBy (\w -> negate w.ws.updatedAt)
                in
                ( settle { fresh | workstreams = recent }, Cmd.none )

        GotNeeds g result ->
            receive g "Needs you" result receivedNeeds

        GotReady g result ->
            receive g "Ready" result (\rs fresh -> ( settle { fresh | ready = rs }, Cmd.none ))

        GotDetail requestId result ->
            if requestId == model.detailRequest then
                ( { model | detail = Just result }, Cmd.none )
            else
                ( model, Cmd.none )

        Resize width ->
            ( { model | narrow = width <= 820 }, Cmd.none )

        Switch q ->
            ( selectFirst q model, Cmd.batch [ resetPane, Dom.setViewportOf "inbox-list" 0 0 |> Task.attempt (always NoOp) ] )

        Pick q key ->
            ( { model | queue = Just q, selection = Just key, reading = True, jumpTarget = "" }, Cmd.batch [ resetPane, revealSelection ] )

        CloseQueues ->
            ( { model | queue = Nothing, selection = Nothing, reading = False, jumpTarget = "" }, Cmd.none )

        RetryDetail ->
            ( model, Cmd.none )

        Read key ->
            ( { model | selection = Just key, reading = True, jumpTarget = "" }, resetPane )

        CloseReader ->
            ( { model | reading = False }, Cmd.none )

        Search query ->
            ( { model | search = query }, Cmd.none )

        GotModels (Ok ms) ->
            ( { model | models = ms }, Cmd.none )

        GotModels (Err _) ->
            -- Without the catalogue, workstreams get fab's defaults.
            ( model, Cmd.none )

        GotDefaults (Ok defaults) ->
            ( { model | defaults = defaults }, Cmd.none )

        GotDefaults (Err _) ->
            ( model, Cmd.none )

        Open ->
            ( { model | composer = { emptyComposer | open = True, base = "main" } }, Api.getDefaults GotDefaults )

        Collapse ->
            if composer.status == Starting then
                ( model, Cmd.none )
            else
                setComposer emptyComposer

        SetTitle s ->
            setComposer (autoPath { composer | title = s, open = True })

        SetRepo s ->
            setComposer (autoPath { composer | repo = s })

        SetBase s ->
            setComposer { composer | base = s }

        SetPath s ->
            setComposer { composer | path = s, pathEdited = String.trim s /= "" }

        SetBrief s ->
            setComposer { composer | brief = s }

        SetStages stages ->
            setComposer { composer | stages = stages }

        SetPrs s ->
            setComposer { composer | prs = s }

        SetCloud on ->
            setComposer { composer | cloud = on }

        ModelSearch search ->
            setComposer { composer | modelSearch = search }

        SetModel search setting choice ->
            setComposer { composer | overrides = Dict.insert setting choice composer.overrides, modelSearch = search }

        UseDefault setting ->
            setComposer { composer | overrides = Dict.remove setting composer.overrides, modelSearch = Models.closed }

        Submit ->
            if missing composer /= Nothing || composer.status == Starting then
                ( model, Cmd.none )

            else
                let
                    prs =
                        existing composer

                    base =
                        String.trim composer.base
                in
                ( { model | composer = { composer | status = Starting } }
                , Api.createWorkstream
                    { title = String.trim composer.title
                    , repo = String.trim composer.repo

                    -- The suggested base gives way to the PRs' own.
                    , base = if prs /= [] && base == "main" then "" else base
                    , stages = composer.stages
                    , prs = prs
                    , path = String.trim composer.path
                    , brief = String.trim composer.brief
                    , unique = not composer.pathEdited
                    , models = List.filterMap (\s -> Dict.get s composer.overrides |> Maybe.map (Tuple.pair s)) (modelled composer)
                    , cloud = composer.cloud
                    }
                    Created
                )

        Created (Ok w) ->
            reloadWith Cmd.none { model | queue = Nothing, selection = Nothing, reading = False, composer = { emptyComposer | status = Started w.id } }

        Created (Err e) ->
            setComposer { composer | status = Failed e.message }

        StartReady r ->
            if composer.open then
                ( model, Cmd.none )

            else
                fill { start = r.id, title = r.title, brief = r.brief, repos = r.repos, base = "main" } model

        OpenNotify ->
            ( { model | notifying = Just { choices = unfinished model, chosen = Set.empty, text = "", status = Writing } }, Cmd.none )

        CloseNotify ->
            ( { model | notifying = Maybe.andThen (\n -> if n.status == Sending then Just n else Nothing) model.notifying }, Cmd.none )

        SetNotice s ->
            notifying (\n -> { n | text = s })

        Choose paths on ->
            notifying (\n -> { n | chosen = (if on then Set.union else \new old -> Set.diff old new) (Set.fromList paths) n.chosen })

        SendNotice ->
            case model.notifying of
                Just n ->
                    if n.status == Sending || String.trim n.text == "" || Set.isEmpty n.chosen then
                        ( model, Cmd.none )

                    else
                        ( { model | notifying = Just { n | status = Sending } }
                        , Api.notify { workstreams = Set.toList n.chosen, text = String.trim n.text, replaces = 0 } Notified
                        )

                Nothing ->
                    ( model, Cmd.none )

        Notified result ->
            ( { model
                | notifying =
                    Maybe.map
                        (\n ->
                            { n
                                | status =
                                    case result of
                                        Ok sent -> Sent sent
                                        Err e -> Refused e.message
                            }
                        )
                        model.notifying
              }
            , Cmd.none
            )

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
            in
            if out == Nothing then
                ( { model | delete = d }, Cmd.map DeleteMsg cmd )

            else
                reloadWith Cmd.none { model | delete = d }

        NoOp ->
            ( model, Cmd.none )


handleOut : Shared -> Needs.Out -> ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
handleOut shared out ( model, cmd ) =
    case out of
        Needs.Reload ->
            -- A receipt can also arrive after the reopened card.
            reloadWith cmd { model | cards = Needs.sync model.needs model.cards }

        Needs.ShowAgent ws handle ->
            ( model, Cmd.batch [ cmd, Ui.navigate shared.key (Api.wsHref ws ++ "?agent=" ++ handle) ] )

        Needs.Delete kind root ->
            let
                ( d, dcmd ) =
                    Delete.open kind root model.delete
            in
            ( { model | reading = False, delete = d }, Cmd.batch [ cmd, Cmd.map DeleteMsg dcmd ] )



-- VIEW


view : Shared -> Model -> { title : String, body : List (Html Msg) }
view shared model =
    { title = "Factory floor"
    , body =
        [ div [ class "inbox floor", Needs.background model.delete model.cards ]
            [ div [ class "inbox-tools" ]
                [ h1 [ class "grow" ] [ text "Factory floor" ]
                , Ui.btn "" [ id "find-work", onClick (Search (Just "")), attribute "aria-label" "Find work", attribute "aria-keyshortcuts" "/" ]
                    [ Ui.icon Icon.search, span [] [ text "Find work…" ], Html.kbd [] [ text "/" ] ]
                , Ui.btn ""
                    [ onClick OpenNotify, disabled (List.isEmpty (unfinished model)), attribute "aria-label" "Notify workstreams", attribute "aria-haspopup" "dialog"
                    , title "Give running work context without waking or redirecting it"
                    ]
                    [ Ui.icon Icon.bell, span [] [ text "Notify…" ] ]
                , a [ class "chief-link btn", href "/conversations?new=1", attribute "aria-label" "Talk to a chief" ] [ Ui.icon Icon.messageCircle, span [] [ text "Talk to a chief" ] ]
                , Ui.btn "primary" [ onClick Open, attribute "aria-label" "New workstream" ] [ Ui.icon Icon.plus, span [] [ text "New workstream" ] ]
                ]
            , case model.composer.status of
                Started path ->
                    div [ class "composer-status" ] [ Ui.icon Icon.rocket, text "Started ", a [ href (Api.wsHref path), class "mono" ] [ text path ] ]

                _ -> Ui.none
            , div [] (Dict.toList model.errors |> List.map (\( source, error ) -> Ui.errorBanner (source ++ ": " ++ error)))
            , shortcuts model
            , div [ class "floor-grid" ]
                [ div [ class "floor-main" ] [ inFlight shared model, outcomes shared model, readyNow model ]
                , Html.aside [ class "floor-rail", attribute "aria-label" "Needs you and latest updates" ]
                    [ needsRail shared model, latest shared model.workstreams ]
                ]
            , case model.queue of
                Just queue ->
                    -- A modal would hide and block the deletion and Abandon
                    -- previews. Their state stays in the model meanwhile.
                    if Needs.dialogOpen model.delete model.cards then Ui.none else queues shared model queue

                Nothing -> Ui.none
            , case model.search of
                Just query -> searchDialog shared query model.workstreams
                Nothing -> Ui.none
            , if model.composer.open then viewComposer model.models model.defaults model.composer else Ui.none
            , Maybe.map viewNotify model.notifying |> Maybe.withDefault Ui.none
            ]
        , Html.map NeedsMsg (Needs.dialog model.cards)
        , Html.map DeleteMsg (Delete.view model.delete)
        ]
    }


{-| queues are All work, on demand: every queue and phase, a ranked
list and the selected item with its answer controls (a dialog on phones).
-}
queues : Shared -> Model -> Queue -> Html Msg
queues shared model queue =
    modalWith "inbox-dialog inbox-queues" "All work" CloseQueues
        [ div [ class "inbox-heading" ] [ Ui.icon Icon.layers, text "All work" ]
        , div [ class "inbox-grid" ]
            [ filters model
            , inboxList shared model queue
            , reader shared model
            ]
        ]


-- THE FLOOR


lanes : List String
lanes =
    [ "build", "gate", "deliver" ]


inPhase : String -> Model -> List Summary
inPhase phase model =
    List.filter (\w -> w.ws.phase == phase) model.workstreams


loaded : String -> Model -> Bool
loaded source model =
    Dict.member source model.applied


openQueue : Queue -> List (Html.Attribute Msg)
openQueue q =
    [ onClick (Switch q), attribute "data-queue" (queueName q), attribute "aria-haspopup" "dialog" ]


floorHeading : Html Msg -> String -> Int -> List (Html Msg) -> Html Msg
floorHeading icon label n aside =
    div [ class "floor-heading" ] (icon :: Html.h2 [] [ text label ] :: count n :: span [ class "grow" ] [] :: aside)


queueLink : Queue -> Html Msg
queueLink q =
    Html.button (class "link-btn floor-all" :: title (queueName q ++ " in All work") :: openQueue q) [ text "Open queue", Ui.icon Icon.arrowRight ]


{-| shortcuts lead to the queues that need a decision. Phones show them
above the lanes, where the rail would be out of reach.
-}
shortcuts : Model -> Html Msg
shortcuts model =
    let
        shortcut q =
            Html.button [ onClick (Switch q), attribute "data-shortcut" (queueName q), attribute "aria-haspopup" "dialog" ]
                [ span [ class "ellipsis" ] [ text (queueName q) ], count (List.length (items model q)) ]
    in
    Html.nav [ class "floor-shortcuts", attribute "aria-label" "Queues" ] (List.map shortcut [ Waiting, Pulls, Tasks ])


inFlight : Shared -> Model -> Html Msg
inFlight shared model =
    let
        intake = List.length (inPhase "intake" model)
        flying = List.sum (List.map (\p -> List.length (inPhase p model)) lanes)
    in
    Html.section [ class "floor-flight", attribute "aria-label" "In flight" ]
        [ floorHeading (Ui.icon Icon.layers) "In flight" flying
            [ Html.button (class "floor-chip" :: title "Workstreams starting up" :: openQueue (Phase "intake"))
                [ Ui.icon Icon.inbox, text "Intake", count intake ]
            ]
        , div [ class "floor-lanes" ] (List.map (lane shared model) lanes)
        ]


lane : Shared -> Model -> String -> Html Msg
lane shared model phase =
    let
        entries = inPhase phase model
        n = List.length entries
        label = Ui.phaseLabel phase
    in
    Html.section [ class "floor-lane", class (Ui.toneClass (Ui.toneOfPhase phase)), attribute "aria-label" label ]
        [ Html.button (class "floor-lane-head" :: title ("All " ++ String.fromInt n ++ " in " ++ label) :: openQueue (Phase phase))
            [ Ui.icon (Ui.phaseIcon phase), span [ class "floor-lane-name" ] [ text label ], count n, span [ class "grow" ] []
            , Ui.icon Icon.chevronRight
            ]
        , if List.isEmpty entries then
            div [ class "floor-empty" ] [ text (if loaded "Workstreams" model then "Nothing in " ++ label else "Loading…") ]

          else
            Keyed.node "div" [ class "floor-cards" ] (List.map (\w -> ( w.ws.id, floorCard shared w )) entries)
        ]


waitsForYou : Summary -> Bool
waitsForYou w =
    not (List.isEmpty w.ws.waitingOn) || w.openQuestions > 0 || w.prompts > 0


workTitle : Summary -> String
workTitle w =
    Prose.titleText w.ws.title w.ws.brief


floorCard : Shared -> Summary -> Html Msg
floorCard shared w =
    a [ class "floor-card", classList [ ( "waiting", waitsForYou w ) ], href (Api.wsHref w.ws.id), attribute "data-card" w.ws.id, title (workTitle w ++ "\n" ++ w.ws.id) ]
        [ Html.strong [ class "ellipsis" ] [ text (workTitle w) ]
        , span [ class "floor-line" ] [ span [ class "mono ellipsis grow" ] [ text w.ws.id ], Ui.timeAgo shared.clock w.ws.updatedAt ]
        , span [ class "floor-states" ] (cardStates w)
        , route w
        ]


{-| route shows the stages of a workstream that doesn't run them all.
-}
route : Summary -> Html msg
route w =
    Ui.when (w.ws.stages /= Stages.all && w.ws.stages /= [])
        (span [ class "floor-route", title "Only these stages run" ] [ text (Stages.describe w.ws.stages) ])


{-| cardStates say whether it waits on you or an agent is at work, the gate
round, and each open pull request's current delivery verdict.
-}
cardStates : Summary -> List (Html Msg)
cardStates w =
    let
        phase = w.ws.phase
        agents state = List.filter (\ag -> ag.state == state) w.agents
        working = not (List.isEmpty (agents "RUNNING"))
        paused = not (List.isEmpty (agents "PAUSED"))
        roundOf n = if n > 0 then " · R" ++ String.fromInt n else ""
        rounds =
            if phase == "gate" then roundOf (Api.displayGateRound phase w.round)
            else if phase == "build" && w.round.build > 1 then roundOf w.round.build
            else ""
        pulls = openPulls w
        activity =
            if waitsForYou w then
                Just (Ui.pill Orange [] [ Ui.icon Icon.messageCircle, text ("Waiting for you" ++ rounds) ])

            else if paused then
                Just (Ui.pill Yellow [] [ Ui.icon Icon.pause, text ("Paused" ++ rounds) ])

            else if phase == "build" then
                Just (if working then Ui.pill Blue [] [ Ui.liveDot Blue True, text ("Builder working" ++ rounds) ] else Ui.pill Muted [] [ text ("Builder idle" ++ rounds) ])

            else if phase == "gate" then
                Just (if working then Ui.pill Purple [] [ Ui.liveDot Purple True, text ("Reviewing" ++ rounds) ] else Ui.pill Muted [] [ text ("Review pending" ++ rounds) ])

            else if List.isEmpty pulls then
                Just (Ui.pill Muted [] [ text (if working then "Reporting" else if holdsDraft w && w.publication /= "" then "Draft in fab" else "Opening PRs") ])

            else
                Nothing
        problems =
            List.filterMap identity
                [ if w.ws.error /= "" then Just (Ui.pill Red [ title w.ws.error ] [ Ui.icon Icon.circleAlert, text "Error" ]) else Nothing
                , if List.any (\bid -> not (List.member bid w.ws.waitingOn)) w.blockedOn then
                    Just (Ui.pill Red [ title ("blocked on " ++ String.join ", " w.blockedOn) ] [ Ui.icon Icon.ban, text "Blocked" ])
                  else
                    Nothing
                ]
    in
    problems ++ List.filterMap identity [ activity ] ++ (if phase == "deliver" then List.map (pullVerdict w) pulls else [])


pullVerdict : Summary -> Api.Pull -> Html Msg
pullVerdict w pr =
    let
        ( tone, verdict ) =
            case deliveryVerdict w of
                Just "PASS" -> ( Cyan, "PASS" )
                Just "BLOCK" -> ( Red, "BLOCK" )
                _ -> ( Orange, "no verdict" )
        number = if pr.number > 0 then "#" ++ String.fromInt pr.number else "draft"
    in
    Ui.pill tone [ class "floor-pr", title (pr.repo ++ " " ++ number ++ " · gate " ++ verdict) ] [ Ui.icon Icon.gitPullRequest, text (number ++ " · " ++ verdict) ]


{-| outcomes summarise Done and Failed: a count, the latest, and the rest a
click away. A failure's retry is only offered where fab actually asks.
-}
outcomes : Shared -> Model -> Html Msg
outcomes shared model =
    let
        outcome phase =
            let
                entries = inPhase phase model
            in
            Html.button (class "floor-outcome" :: class (Ui.toneClass (Ui.toneOfPhase phase)) :: openQueue (Phase phase))
                [ span [ class "floor-line floor-outcome-head" ]
                    [ Ui.icon (Ui.phaseIcon phase), Html.strong [] [ text (Ui.phaseLabel phase) ], count (List.length entries), span [ class "grow" ] [], Ui.icon Icon.arrowRight ]
                , case List.head entries of
                    Just w -> span [ class "floor-line", attribute "data-latest" w.ws.id ] [ span [ class "ellipsis grow floor-title" ] [ text (workTitle w) ], Ui.timeAgo shared.clock w.ws.updatedAt ]
                    Nothing -> span [ class "floor-line" ] [ text "None yet" ]
                ]
    in
    div [ class "floor-outcomes" ] [ outcome "done", outcome "failed" ]


readyNow : Model -> Html Msg
readyNow model =
    let
        row r =
            ( r.id
            , div [ class "floor-ready-row" ]
                [ Html.button [ class "floor-ready-main", onClick (Pick Tasks (itemKey (Start r))), title r.id ]
                    [ NoteView.readyRow r
                    , Ui.when (Dict.member r.id (Needs.justReady model.cards)) (span [ class "tone-green" ] [ text "Just unblocked" ])
                    ]
                , NoteView.start "" r (StartReady r)
                ]
            )
    in
    Html.section [ class "floor-ready", attribute "aria-label" "Ready to start" ]
        [ floorHeading (span [ class "tone-purple" ] [ Ui.icon Icon.rocket ]) "Ready to start" (List.length model.ready) [ queueLink Tasks ]
        , if List.isEmpty model.ready then
            div [ class "floor-empty" ] [ text (if loaded "Ready" model then "Nothing is ready to start." else "Loading…") ]

          else
            Keyed.node "div" [ class "floor-rows" ] (List.map row model.ready)
        ]


isRetry : Need -> Bool
isRetry n =
    case n.item of
        Api.NeedQuestion q -> q.kind == "failed"
        _ -> False


{-| needsRail ranks what waits on you for active work, as GET /v1/needs
does. Retry decisions fab asked for fold into one row; open questions
that hold up nothing active stay out of the count.
-}
needsRail : Shared -> Model -> Html Msg
needsRail shared model =
    let
        waiting = items model Waiting |> List.filterMap (\i -> case i of
            Ask n -> Just n
            _ -> Nothing)
        retries = List.filter isRetry waiting
        questions = List.length (items model Questions)

        needCard n =
            let
                key = Needs.cardKey n
                ( summary, hint ) = needText n
            in
            ( key
            , Html.button [ class "floor-need", onClick (Pick Waiting key), attribute "data-need" n.id, title (needPath n ++ "\n" ++ summary) ]
                [ span [ class "floor-line" ] [ needIdentity n Ui.none, Ui.timeAgo shared.clock n.at ]
                , Html.strong [ class "floor-clamp" ] [ text summary ]
                , span [ class "floor-line" ]
                    [ NoteView.waiting n.waiting
                    , span [ class "ellipsis" ] [ text (if not (List.isEmpty n.idle) then "Agent waiting" else hint) ]
                    , span [ class "grow" ] []
                    , span [ class "floor-answer" ] [ text "Answer", Ui.icon Icon.arrowRight ]
                    ]
                ]
            )

        row attrs icon label n =
            Html.button (class "floor-row" :: attrs) [ icon, span [ class "grow" ] [ text label ], count n, Ui.icon Icon.chevronRight ]
    in
    Html.section [ class "floor-needs", id "floor-needs", attribute "aria-label" "Needs you" ]
        [ floorHeading (span [ class "tone-orange" ] [ Ui.icon Icon.inbox ]) "Needs you" (List.length waiting) [ queueLink Waiting ]
        , if List.isEmpty waiting then
            div [ class "floor-empty" ] [ Ui.icon Icon.sparkles, text (if loaded "Needs you" model then " Nothing needs you." else " Loading…") ]

          else
            Keyed.node "div" [ class "floor-cards" ] (List.map needCard (List.filter (not << isRetry) waiting))
        , case retries of
            first :: _ ->
                row [ onClick (Pick Waiting (Needs.cardKey first)), attribute "data-retries" "" ] (span [ class "tone-red" ] [ Ui.icon Icon.circleX ]) "Retry or abandon" (List.length retries)

            [] ->
                Ui.none
        , Ui.when (questions > 0)
            (row (title "Open questions, including those that hold up nothing active" :: openQueue Questions) (span [ class "tone-muted" ] [ Ui.icon Icon.messageCircle ]) "Open questions" questions)
        ]


queueName : Queue -> String
queueName queue =
    case queue of
        Waiting -> "Needs you"
        Questions -> "Questions"
        Pulls -> "Open PRs"
        Tasks -> "Ready"
        Phase p -> Ui.phaseLabel p


queueIcon : Queue -> Html msg
queueIcon queue =
    let
        tinted tone icon = span [ class (Ui.toneClass tone) ] [ Ui.icon icon ]
    in
    case queue of
        Waiting -> tinted Orange Icon.inbox
        Questions -> tinted Muted Icon.messageCircle
        Pulls -> tinted Cyan Icon.gitPullRequest
        Tasks -> tinted Purple Icon.rocket
        Phase p -> tinted (Ui.toneOfPhase p) (Ui.phaseIcon p)


count : Int -> Html Msg
count n =
    span [ class "inbox-count" ] [ text (String.fromInt n) ]


filters : Model -> Html Msg
filters model =
    let
        tab q =
            Html.button
                [ onClick (Switch q)
                , attribute "aria-pressed" (if model.queue == Just q then "true" else "false")
                , attribute "data-tab" (queueName q)
                ]
                [ queueIcon q, text (queueName q), count (List.length (items model q)) ]
    in
    Html.aside [ class "inbox-tabs" ]
        (Html.h2 [] [ text "Queues" ] :: List.map tab [ Waiting, Pulls, Tasks, Questions ]
            ++ [ Html.h2 [] [ text "Workstreams" ] ]
            ++ List.map (Phase >> tab) (Ui.mainPhases ++ [ "failed" ])
        )


inboxList : Shared -> Model -> Queue -> Html Msg
inboxList shared model queue =
    let
        entries = items model queue
        ranked = queue == Waiting || queue == Tasks
        label =
            case queue of
                Tasks -> "Ready to start"
                Questions -> "Open questions"
                _ -> queueName queue
    in
    div [ class "inbox-list", id "inbox-list" ]
        [ div [ class "inbox-heading", id "needs-you" ]
            [ text label, count (List.length entries), span [ class "grow" ] []
            , span [ class "muted small" ] [ text (if queue == Questions then "Active first" else if ranked then "By impact" else "Latest first") ]
            ]
        , if List.isEmpty entries then
            div [ class "inbox-empty" ] [ text (if queue == Waiting then "Nothing needs you." else "Nothing here yet.") ]
          else
            Keyed.node "div" [] (List.map (letter shared model) entries)
        ]


needPath : Need -> String
needPath n =
    case n.item of
        Api.NeedNote note -> note.id
        _ -> if n.ws == "" then n.id else n.ws


needIdentity : Need -> Html msg -> Html msg
needIdentity n icon =
    case n.item of
        Api.NeedNote note -> NoteRef.pair note.kind note.id
        _ -> span [ class "mono grow ellipsis" ] [ icon, text (needPath n) ]


{-| needText is a need's first line and what kind of answer it takes ("" for
a question holding up active work).
-}
needText : Need -> ( String, String )
needText n =
    let
        firstLine s = String.lines (String.trim s) |> List.head |> Maybe.withDefault ""
    in
    case n.item of
        Api.NeedNote note -> ( Prose.noteSummary note, if n.urgent then "" else "Scope question" )
        Api.NeedQuestion q ->
            ( firstLine q.text
            , if q.kind == "failed" then
                "Retry or abandon"

              else if q.kind == "opening" then
                "Yours to open"

              else
                "Factory question"
            )
        Api.NeedPrompt _ pr -> ( firstLine (if pr.title /= "" then pr.title else if pr.question /= "" then pr.question else pr.message), pr.type_ ++ " prompt" )


needPhase : Model -> Need -> Queue
needPhase model n =
    model.workstreams |> List.filter (\w -> w.ws.id == n.ws) |> List.head |> Maybe.map (.ws >> .phase >> Phase) |> Maybe.withDefault (if n.urgent then Waiting else Questions)


letter : Shared -> Model -> Item -> ( String, Html Msg )
letter shared model item =
    let
        key = itemKey item
        row q path at summary info =
            ( key
            , Html.button
                [ class "inbox-row", onClick (Read key), attribute "data-item" key
                , id (if Just key == model.selection then "inbox-selection" else "inbox-item-" ++ key)
                , attribute "aria-pressed" (if Just key == model.selection then "true" else "false")
                , title (path ++ "\n" ++ summary)
                ]
                [ span [ class "inbox-line" ]
                    [ case item of
                        Start _ -> NoteRef.pair "TASK" path
                        Ask n -> needIdentity n (queueIcon q)
                        Work _ -> span [ class "mono grow ellipsis" ] [ queueIcon q, text path ]
                    , Ui.timeAgo shared.clock at
                    ]
                , Html.strong [ class "ellipsis" ] [ text summary ]
                , span [ class "inbox-line" ] info
                ]
            )
    in
    case item of
        Ask n ->
            let
                ( summary, hint ) = needText n
            in
            row (needPhase model n) (needPath n) n.at summary
                [ NoteView.waiting n.waiting, text (if hint == "" then "Waiting for you" else hint) ]

        Start r ->
            row Tasks r.id r.at (Prose.titleText r.title r.brief) [ NoteView.waiting r.waiting, Ui.when (Dict.member r.id (Needs.justReady model.cards)) (text "Just unblocked") ]

        Work w ->
            let
                pulls = openPulls w
                info =
                    if List.isEmpty pulls then
                        if not (List.isEmpty w.ws.waitingOn) then "Waiting for you" else if w.blocked then "Blocked" else if holdsDraft w then "Draft in fab" else w.ws.repo
                    else
                        String.join ", " (List.map (\pr -> "#" ++ String.fromInt pr.number) pulls)
                            ++ " · " ++ (if w.publication == "Not reviewed" then "not reviewed" else deliveryVerdict w |> Maybe.withDefault "no verdict")
            in
            row (Phase w.ws.phase) w.ws.id w.ws.updatedAt (workTitle w) [ span [ class "ellipsis" ] [ text info ] ]


reader : Shared -> Model -> Html Msg
reader shared model =
    let
        embedded path matches direct total workstream delete =
            let
                consistent h =
                    if h.note.id == path && matches h.note && h.note.blocks == direct && List.length h.waiting == total then
                        Just h
                    else
                        Nothing

                history = model.detail |> Maybe.andThen Result.toMaybe |> Maybe.andThen consistent
            in
            div []
                [ case model.detail of
                    Just (Err e) ->
                        div [ class "row", attribute "role" "alert" ]
                            [ Ui.errorBanner ("History, evidence and full waits unavailable: " ++ e.message)
                            , Ui.btn "ghost" [ onClick RetryDetail ] [ text "Retry" ]
                            ]

                    _ -> Ui.none
                , NoteReader.embedded shared path direct total history workstream delete
                ]

        content =
            case selectedItem model of
                Just (Ask n) ->
                    div []
                        [ Html.map NeedsMsg (Needs.inboxCard shared (queueIcon (needPhase model n)) (queueName (needPhase model n)) n model.cards)
                        , case n.item of
                            Api.NeedNote q ->
                                embedded q.id (\r -> r.rev == q.rev && r.createdAtRaw == q.createdAtRaw) n.blocks n.waiting
                                    (Ui.when (n.ws /= "") (a [ class "link-btn", href (Api.wsHref n.ws) ] [ Ui.icon Icon.factory, text "Open workstream" ]))
                                    (Html.map NeedsMsg (Needs.deleteNote q))

                            _ ->
                                if n.ws /= "" then destination "Open workstream" (Api.wsHref n.ws)
                                else destination "Open scope" (Api.scopeHref n.id)
                        ]

                Just (Start r) ->
                    div []
                        [ NoteView.readyCard r (text (NoteView.revision shared.clock.now r)) (StartReady r)
                        , embedded r.id (\n -> n.ready && Api.revisionKey n == Api.revisionKey r) r.unblocks r.waiting Ui.none Ui.none
                        ]

                Just (Work w) -> workDetail shared w

                Nothing ->
                    if model.selection == Nothing then
                        Ui.none
                    else
                        div [ class "muted", attribute "role" "status" ] [ text "No longer in this queue. Select another item." ]

        pane =
            Keyed.node "div" [ class "inbox-pane", id "inbox-pane" ]
                [ ( Maybe.withDefault "" model.selection, content )
                , ( "receipts", Html.map NeedsMsg (Needs.receipts model.cards) )
                ]
    in
    if model.narrow then
        if model.reading && not model.composer.open && model.search == Nothing && not (Needs.dialogOpen model.delete model.cards) then
            dialog "inbox-dialog inbox-detail" "Details" CloseReader
                [ div [ class "detail-bar" ]
                    [ span [ class "grow" ] [ text (Maybe.map queueName model.queue |> Maybe.withDefault "Details") ]
                    , closeButton CloseReader
                    ]
                , pane
                ]

        else
            Ui.none
    else
        pane


queueTag : Queue -> Html Msg
queueTag q =
    span [ class "inbox-tag" ] [ queueIcon q, text (queueName q) ]


phaseTag : Summary -> Html Msg
phaseTag w =
    queueTag (Phase w.ws.phase)


detailHead : Shared -> Html Msg -> String -> Int -> Html Msg
detailHead shared tag path at =
    div [ class "inbox-line" ] [ tag, span [ class "mono grow" ] [ text path ], Ui.timeAgo shared.clock at ]


destination : String -> String -> Html Msg
destination label link =
    div [ class "inbox-destination" ] [ a [ href link ] [ text label, Ui.icon Icon.externalLink ] ]


{-| latest are the most recently updated workstreams, in any phase.
-}
latest : Shared -> List Summary -> Html Msg
latest shared ws =
    let
        updateLink w =
            a [ href (Api.wsHref w.ws.id), title (workTitle w ++ "\n" ++ w.ws.id) ]
                [ phaseTag w, span [ class "ellipsis grow" ] [ text (workTitle w) ], Ui.timeAgo shared.clock w.ws.updatedAt, Ui.icon Icon.chevronRight ]
    in
    Html.section [ class "floor-latest", attribute "aria-label" "Latest updates" ]
        [ div [ class "floor-heading" ]
            [ span [ class "tone-muted" ] [ Ui.icon Icon.history ], Html.h2 [] [ text "Latest updates" ], span [ class "grow" ] []
            , Html.button [ class "link-btn floor-all", onClick (Search (Just "")), attribute "aria-haspopup" "dialog" ] [ text "View all", Ui.icon Icon.arrowRight ]
            ]
        , if List.isEmpty ws then
            div [ class "floor-empty" ] [ text "No workstreams yet." ]

          else
            Keyed.node "div" [ class "floor-updates" ] (List.map (\w -> ( w.ws.id, updateLink w )) (List.take 5 ws))
        ]


modal : String -> Msg -> List (Html Msg) -> Html Msg
modal =
    modalWith "inbox-dialog"


modalWith : String -> String -> Msg -> List (Html Msg) -> Html Msg
modalWith classes label close body =
    dialog classes label close (closeButton close :: body)


closeButton : Msg -> Html Msg
closeButton close =
    Ui.btn "" [ class "inbox-close", onClick close, attribute "aria-label" "Close" ] [ Ui.icon Icon.x ]


dialog : String -> String -> Msg -> List (Html Msg) -> Html Msg
dialog classes label close body =
    Html.node "app-dialog" []
        [ Html.node "dialog"
            [ class classes, attribute "aria-label" label, Html.Events.preventDefaultOn "cancel" (D.succeed ( close, True )) ]
            body
        ]


searchDialog : Shared -> String -> List Summary -> Html Msg
searchDialog shared query ws =
    let
        matches =
            List.filter (\w -> String.contains (String.toLower (String.trim query)) (String.toLower (String.join " " [ w.ws.title, workTitle w, w.ws.id, w.ws.repo ]))) ws

        hit w =
            a [ href (Api.wsHref w.ws.id) ]
                [ phaseTag w
                , div [ class "grow" ] [ text (workTitle w), div [ class "mono muted" ] [ text w.ws.id ] ]
                , Ui.timeAgo shared.clock w.ws.updatedAt, Ui.icon Icon.chevronRight
                ]
    in
    modal "All workstreams" (Search Nothing)
        [ div [ class "inbox-heading" ] [ Ui.icon Icon.layers, text "All workstreams", count (List.length ws) ]
        , input [ class "input", Html.Attributes.type_ "search", Html.Attributes.autofocus True, placeholder "Find work…", attribute "aria-label" "Find work", value query, onInput (Just >> Search) ] []
        , div [ class "inbox-line" ] [ text (if List.length matches == 1 then "1 match" else String.fromInt (List.length matches) ++ " matches"), span [ class "grow" ] [], text "Last updated ↓" ]
        , Keyed.node "div" [ class "inbox-hits" ] (List.map (\w -> ( w.ws.id, hit w )) matches)
        ]


viewNotify : Notifying -> Html Msg
viewNotify n =
    modal "Notify workstreams" CloseNotify <|
        div [ class "inbox-heading" ] [ Ui.icon Icon.bell, text "Notify workstreams" ]
            :: (case n.status of
                    Sent result ->
                        [ div [ class "composer", attribute "role" "status" ]
                            [ div [] [ text ("Recorded for " ++ Ui.plural (List.length result.sent) "workstream" ++ ". Each one’s page shows which agents have it.") ]
                            , Ui.when (not (List.isEmpty result.skipped))
                                (div []
                                    (text "Skipped, already finished:"
                                        :: List.map (\( ws, phase ) -> div [] [ a [ href (Api.wsHref ws), class "mono" ] [ text ws ], text (" · " ++ Ui.phaseLabel phase) ]) result.skipped
                                    )
                                )
                            , div [ class "row" ] [ span [ class "grow" ] [], Ui.btn "primary" [ onClick CloseNotify ] [ text "Done" ] ]
                            ]
                        ]

                    _ ->
                        [ notifyForm n ]
               )


notifyForm : Notifying -> Html Msg
notifyForm n =
    let
        busy =
            n.status == Sending

        paths =
            List.map (.ws >> .id) n.choices

        every =
            Set.size n.chosen == List.length paths

        choice w =
            Html.label [ class "notify-choice", attribute "data-choice" w.ws.id ]
                [ input [ Html.Attributes.type_ "checkbox", Html.Attributes.checked (Set.member w.ws.id n.chosen), disabled busy, Html.Events.onCheck (Choose [ w.ws.id ]) ] []
                , span [ class "grow" ] [ text (workTitle w), span [ class "mono muted" ] [ text w.ws.id ] ]
                , phaseTag w
                ]
    in
    form [ class "composer", onSubmit SendNotice ]
        [ Html.label [ class "field" ]
            [ text "What should their agents know?"
            , textarea [ class "input", rows 3, value n.text, onInput SetNotice, disabled busy, Html.Attributes.autofocus True, attribute "name" "notice", placeholder "Say what it covers and what still matters." ] []
            ]
        , div [ class "hint" ] [ text "Context for builders, reviewers and reporters until the work is done. It wakes nobody and changes no brief, phase or review. To change the work, steer it." ]
        , div [ class "field" ]
            [ div [ class "row" ]
                [ span [ class "grow" ] [ text ("Workstreams · " ++ String.fromInt (Set.size n.chosen) ++ " selected") ]
                , Html.button [ Html.Attributes.type_ "button", class "link-btn", disabled busy, onClick (Choose paths (not every)) ] [ text (if every then "Select none" else "Select all") ]
                ]
            , div [ class "notify-choices" ] (List.map choice n.choices)
            ]
        , case n.status of
            Refused e -> Ui.errorBanner e
            _ -> Ui.none
        , div [ class "row" ]
            [ span [ class "grow" ] []
            , Ui.btn "" [ onClick CloseNotify, disabled busy ] [ text "Cancel" ]
            , Ui.btn "primary" [ Html.Attributes.type_ "submit", disabled (busy || String.trim n.text == "" || Set.isEmpty n.chosen) ]
                [ if busy then Ui.spinner else Ui.icon Icon.bell, text "Notify" ]
            ]
        ]


{-| modelled are the settings in use: those of the stages that run, and the
report's.
-}
modelled : Composer -> List String
modelled c =
    List.filter (\s -> s == "report" || List.member s c.stages) Models.settings


viewComposer : List CatalogModel -> Api.Defaults -> Composer -> Html Msg
viewComposer models defaults c =
    let
        busy = c.status == Starting
        builds = List.member "build" c.stages
        modelRow setting =
            let
                inherited = Models.get setting defaults.models
            in
            { setting = setting
            , saved = inherited
            , choice = Dict.get setting c.overrides |> Maybe.withDefault inherited
            , note =
                if Dict.member setting c.overrides then
                    Html.button [ class "link-btn", Html.Attributes.type_ "button", disabled busy, onClick (UseDefault setting) ] [ text "Use default" ]
                else if inherited == ModelPicker.default then
                    text "Engine default"
                else
                    text "Fab default"
            }
        control label name val msg attrs =
            Html.label [ class "field" ]
                [ text label, input ([ class "input", value val, onInput msg, attribute "name" name, disabled busy ] ++ attrs) [] ]
    in
    modal "New workstream" Collapse
        [ div [ class "inbox-heading" ] [ Ui.icon Icon.rocket, text "New workstream" ]
        , form [ class "composer", onSubmit Submit, attribute "autocomplete" "off" ]
            [ control "Title" "title" c.title SetTitle [ placeholder "What should the factory do?", Html.Attributes.autofocus (c.start == "") ]
            , Html.label [ class "field" ] [ text "Brief", textarea [ class "input", rows 3, value c.brief, onInput SetBrief, attribute "name" "brief", disabled busy ] [] ]
            , div [ class "field" ]
                [ span [] [ text "Stages" ]
                , Stages.view { busy = busy, locked = always Nothing, choose = SetStages } c.stages
                , div [ class "stages-effect", attribute "role" "status" ] [ text (Stages.outcome c.stages) ]
                ]
            , control (if builds then "Existing PRs (optional)" else "Existing PRs") "prs" c.prs SetPrs
                [ placeholder "PR URLs or owner/repo#12, separated by spaces", Html.Attributes.required (not builds) ]
            , div [ class "composer-fields" ]
                [ control "Repo" "repo" c.repo SetRepo [ id "composer-repo", placeholder (if existing c == [] then "owner/repo or URL" else "From the PRs"), attribute "list" "composer-repos" ]
                , control "Base" "base" c.base SetBase [ placeholder "main" ]
                ]
            , Html.datalist [ id "composer-repos" ] (List.map (\r -> Html.option [ value r ] []) c.repos)
            , control "Path" "path" c.path SetPath [ placeholder "fab/notes/dogfood", title "Suggested from the title, under the repo’s name." ]
            , div [ class "field" ]
                [ span [] [ text "Models" ]
                , Models.view { busy = busy, search = c.modelSearch, toSearch = ModelSearch, choose = SetModel } models (List.map modelRow (modelled c))
                ]
            , engineChoice busy defaults.cloudEngine c.cloud
            , Ui.when (c.start /= "")
                (div [ class "small" ]
                    [ text "Starting at ", Ui.mono c.start, text " adopts its TASK note. "
                    , text (case c.repos of
                                [ _ ] -> ""
                                [] -> "Pick its repo."
                                rs -> "Pick its repo: " ++ String.join " or " rs ++ "."
                           )
                    ]
                )
            , case c.status of
                Failed e -> Ui.errorBanner e
                _ -> Ui.none
            , div [ class "row" ]
                [ span [ class "grow" ] []
                , Ui.btn "" [ onClick Collapse, disabled busy ] [ text "Cancel" ]
                , Ui.btn "primary" [ Html.Attributes.type_ "submit", id "composer-start", disabled (missing c /= Nothing || busy), title (Maybe.withDefault "" (missing c)) ]
                    [ if busy then Ui.spinner else Ui.icon Icon.play, text "Start" ]
                ]
            ]
        ]


{-| engineChoice is where its agents run: Fab's own engine, or one Dagger Cloud
opens for this workstream, if fab.toml pins a version for it.
-}
engineChoice : Bool -> Result String String -> Bool -> Html Msg
engineChoice busy available cloud =
    let
        choice label on enabled msg =
            Html.label [ class "radio" ]
                [ input [ Html.Attributes.type_ "radio", Html.Attributes.name "engine", Html.Attributes.checked on, disabled (busy || not enabled), onClick msg ] []
                , text label
                ]
    in
    div [ class "field engine-choice", attribute "role" "radiogroup", attribute "aria-label" "Engine" ]
        [ span [] [ text "Engine" ]
        , div [ class "row" ]
            [ choice "Default" (not cloud) True (SetCloud False)
            , choice
                (case available of
                    Ok version -> "Dagger Cloud · " ++ version
                    Err _ -> "Dagger Cloud"
                )
                cloud
                (Result.toMaybe available /= Nothing)
                (SetCloud True)
            ]
        , case available of
            Err why ->
                Ui.when (why /= "") (div [ class "engine-note" ] [ text why ])

            Ok _ ->
                Ui.when cloud
                    (div [ class "engine-note", attribute "role" "status" ]
                        [ text "Its agents and what they run get an engine of their own in Dagger Cloud, with the same model keys and Git access as here." ]
                    )
        ]


workDetail : Shared -> Summary -> Html Msg
workDetail shared w =
    let
        running =
            List.filter (\ag -> ag.state == "RUNNING") w.agents

        openDelivery =
            holdsDraft w || not (List.isEmpty (openPulls w))

        needsYou =
            w.openQuestions + w.prompts

        ended =
            w.ws.phase == "done" || w.ws.phase == "failed"

        elapsed =
            When.duration
                ((if ended then
                    w.ws.updatedAt

                  else
                    shared.clock.now
                 )
                    - w.ws.createdAt
                )

        tooltip =
            String.join "\n"
                [ w.ws.id
                , "updated " ++ When.local shared.clock.zone w.ws.updatedAt
                , "started " ++ When.local shared.clock.zone w.ws.createdAt ++ " · elapsed " ++ elapsed
                ]
    in
    div [ class "work-detail", title tooltip, attribute "data-ws" w.ws.id ]
        [ detailHead shared (phaseTag w) w.ws.id w.ws.updatedAt
        , Html.h2 [] [ Prose.heading w.ws.title w.ws.brief ]
        , span [ class "muted" ] [ text w.ws.repo ]
        , route w
        , Ui.when (not (List.isEmpty w.prs)) (div [ class "chips" ] (List.map Ui.prChip w.prs))
        , let
            tags =
                List.filter ((/=) Ui.none)
                    [ if needsYou > 0 then
                        Ui.pill Orange [ title "questions and prompts waiting on you" ] [ Ui.icon Icon.messageCircle, text (String.fromInt needsYou ++ " for you") ]

                      else
                        Ui.none
                    , if openDelivery then
                        deliveryBadge w

                      else
                        Ui.none
                    , if openDelivery && List.member w.stack [ "unsupported", "unlinked" ] then
                        Ui.pill Orange [ title "These pull requests build on each other without a GitHub stack. Open the workstream before merging." ] [ Ui.icon Icon.triangleAlert, text "Not stacked" ]

                      else
                        Ui.none
                    , case running of
                        [] ->
                            Ui.none

                        ag :: _ ->
                            Ui.pill Blue [] [ Ui.liveDot Blue True, text (Api.role ag ++ (if List.length running > 1 then " +" ++ String.fromInt (List.length running - 1) else "") ++ " working") ]
                    , Needs.homeWaitingOn w.ws
                    , if List.any (\bid -> not (List.member bid w.ws.waitingOn)) w.blockedOn then
                        Ui.pill Red [ title ("blocked on " ++ String.join ", " w.blockedOn) ] [ Ui.icon Icon.ban, text "blocked" ]

                      else
                        Ui.none
                    , if w.ws.error /= "" then
                        Ui.pill Red [ title w.ws.error ] [ Ui.icon Icon.circleAlert, text "error" ]

                      else
                        Ui.none
                    ]
          in
          Ui.when (not (List.isEmpty tags)) (div [ class "tags" ] tags)
        , destination "Open workstream" (Api.wsHref w.ws.id)
        ]


-- Done without Deliver: its PRs are open on purpose.
leftOpen : Summary -> Bool
leftOpen w =
    w.ws.phase == "done" && not (List.member "deliver" w.ws.stages)


-- A skipped handoff keeps the previous round for history only.
deliveryVerdict : Summary -> Maybe String
deliveryVerdict w =
    if (w.ws.phase == "deliver" || leftOpen w) && not (List.member w.publication [ "No code changes", "Not reviewed" ]) then
        Dict.get w.round.gate w.verdicts

    else
        Nothing


deliveryBadge : Summary -> Html Msg
deliveryBadge w =
    if w.publication == "Not reviewed" then
        Ui.notReviewed

    else
      case deliveryVerdict w of
        Just "PASS" ->
            Ui.pill Cyan [ title "The gate found no in-scope merge blockers." ] [ Ui.icon Icon.shieldCheck, text "Gate: PASS" ]

        Just "BLOCK" ->
            Ui.pill Red [ title "Draft delivery with unresolved blockers" ] [ Ui.icon Icon.shieldAlert, text "Gate: BLOCK" ]

        _ ->
            Ui.pill Orange [ title "No current delivery verdict" ] [ Ui.icon Icon.circleDashed, text "Gate: no verdict" ]
