module Page.Home exposing (Model, Msg, Prefill, card, init, jump, reload, update, view)

{-| Home: start a workstream, the board of workstreams by phase, what is
ready to start, and what
needs you.
-}

import Api exposing (CatalogModel, Need, Ready, Summary)
import Browser.Dom as Dom
import Delete
import Dict
import Html exposing (Html, a, div, form, h1, input, span, text, textarea)
import Html.Attributes exposing (attribute, class, classList, disabled, href, id, placeholder, rows, selected, title, value)
import Html.Events exposing (onClick, onFocus, onInput, onSubmit)
import Html.Keyed as Keyed
import Icon
import Needs
import Shared exposing (Shared)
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
    , model : String
    , status : ComposerStatus
    }


type ComposerStatus
    = Idle
    | Starting
    | Started String
    | Failed String


emptyComposer : Composer
emptyComposer =
    { open = False, title = "", repo = "", base = "", path = "", brief = "", pathEdited = False, start = "", repos = [], model = "", status = Idle }


type Section
    = Board
    | ReadyList
    | NeedsList


type alias Model =
    { workstreams : Maybe (List Summary)
    , jumpTarget : String
    , needsGeneration : Int
    , beforeJump : List Section
    , needs : List Need
    , ready : List Ready
    , models : List CatalogModel
    , error : String
    , composer : Composer
    , cards : Needs.Model
    , delete : Delete.Model
    }


type Msg
    = GotWorkstreams (Result Api.Error (List Summary))
    | GotNeeds Int (Result Api.Error (List Need))
    | GotReady (Result Api.Error (List Ready))
    | GotModels (Result Api.Error (List CatalogModel))
    | Open
    | Collapse
    | SetTitle String
    | SetRepo String
    | SetBase String
    | SetPath String
    | SetBrief String
    | SetModel String
    | Submit
    | Created (Result Api.Error Api.Workstream)
    | StartReady Ready
    | NeedsMsg Needs.Msg
    | DeleteMsg Delete.Msg
    | NoOp


init : Shared -> Maybe Prefill -> String -> ( Model, Cmd Msg )
init _ prefill fragment =
    let
        model =
            { workstreams = Nothing, needs = [], ready = [], models = [], error = "", composer = emptyComposer, cards = Needs.init, delete = Delete.init
            , needsGeneration = 0
            , jumpTarget = fragment
            , beforeJump = if fragment == "needs-you" || String.startsWith "answer-" fragment then [ Board, ReadyList, NeedsList ] else []
            }
    in
    case prefill of
        Just p ->
            let
                ( m, cmd ) =
                    fill p model
            in
            reloadWith (Cmd.batch [ Api.getModels GotModels, cmd ]) m

        Nothing ->
            reloadWith (Api.getModels GotModels) model


reload : Model -> ( Model, Cmd Msg )
reload =
    reloadWith Cmd.none


reloadWith : Cmd Msg -> Model -> ( Model, Cmd Msg )
reloadWith cmd model =
    readNeeds model
        |> Tuple.mapSecond (\get -> Cmd.batch [ cmd, Api.getWorkstreams GotWorkstreams, get, Api.getReady "" GotReady ])


{-| Sequence every read, including feed and post-answer reloads. A jump's
response can itself be stale by the time a question reopens.
-}
readNeeds : Model -> ( Model, Cmd Msg )
readNeeds model =
    let
        generation =
            model.needsGeneration + 1
    in
    ( { model | needsGeneration = generation }, Api.getNeeds "" (GotNeeds generation) )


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


{-| A new question can reach Activity before Home reloads. Fetch its card
without discarding drafts when we're already here.
-}
jump : String -> Model -> ( Model, Cmd Msg )
jump fragment model =
    if String.startsWith "answer-" fragment then
        readNeeds { model | jumpTarget = fragment, beforeJump = [ NeedsList ] }

    else
        ( { model | beforeJump = [] }, Cmd.none )


{-| On mobile the board and Ready list push the rail down. Measure only
once, after the initial layout has rendered, never on later feed updates.
-}
settled : Section -> Model -> ( Model, Cmd Msg )
settled section model =
    let
        pending =
            List.filter ((/=) section) model.beforeJump
    in
    ( { model | beforeJump = pending }
    , if not (List.isEmpty model.beforeJump) && List.isEmpty pending then
        if model.jumpTarget == "needs-you" then
            Dom.getElement "needs-you"
                |> Task.andThen (\el -> Dom.setViewport 0 (max 0 (el.element.y - 76)))
                |> Task.attempt (always NoOp)

        else
            -- Focus scrolls the nested desktop rail as well as the page.
            Dom.focus model.jumpTarget |> Task.attempt (always NoOp)

      else
        Cmd.none
    )


update : Shared -> Msg -> Model -> ( Model, Cmd Msg )
update shared msg model =
    let
        composer =
            model.composer

        setComposer c =
            ( { model | composer = c }, Cmd.none )
    in
    case msg of
        GotWorkstreams (Ok ws) ->
            let
                recentFirst =
                    ws |> List.filter (\w -> w.ws.phase /= "abandoned") |> List.sortBy (\w -> negate w.ws.updatedAt)
            in
            settled Board { model | workstreams = Just recentFirst, error = "" }

        GotWorkstreams (Err e) ->
            settled Board { model | error = e.message }

        GotNeeds generation result ->
            if generation /= model.needsGeneration then
                ( model, Cmd.none )

            else
                case result of
                    Ok n ->
                        settled NeedsList { model | needs = n, cards = Needs.sync n model.cards }

                    Err _ ->
                        settled NeedsList model

        GotReady (Ok r) ->
            settled ReadyList { model | ready = r }

        GotReady (Err _) ->
            settled ReadyList model

        GotModels (Ok ms) ->
            ( { model | models = ms }, Cmd.none )

        GotModels (Err _) ->
            -- Without the catalogue, workstreams get the engine's default.
            ( model, Cmd.none )

        Open ->
            setComposer { composer | open = True }

        Collapse ->
            setComposer { emptyComposer | status = composer.status }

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

        SetModel s ->
            setComposer { composer | model = s }

        Submit ->
            if String.trim composer.title == "" then
                ( model, Cmd.none )

            else
                let
                    picked =
                        List.filter (\m -> modelKey m == composer.model) model.models |> List.head
                in
                ( { model | composer = { composer | status = Starting } }
                , Api.createWorkstream
                    { title = String.trim composer.title
                    , repo = String.trim composer.repo
                    , base = String.trim composer.base
                    , path = String.trim composer.path
                    , brief = String.trim composer.brief
                    , unique = not composer.pathEdited
                    , model = picked |> Maybe.map .model |> Maybe.withDefault ""
                    , provider = picked |> Maybe.map .provider |> Maybe.withDefault ""
                    }
                    Created
                )

        Created (Ok w) ->
            reload { model | composer = { emptyComposer | status = Started w.id } }

        Created (Err e) ->
            setComposer { composer | status = Failed e.message }

        StartReady r ->
            fill { start = r.id, title = r.title, brief = r.brief, repos = r.repos, base = "main" } model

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
                reload { model | delete = d }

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
            ( { model | delete = d }, Cmd.batch [ cmd, Cmd.map DeleteMsg dcmd ] )



-- VIEW


view : Shared -> Model -> { title : String, body : List (Html Msg) }
view shared model =
    { title = "fab"
    , body =
        [ div [ class "layout", Needs.background model.delete model.cards ]
            [ div [ class "main" ]
                [ a [ class "chief-link", href "/conversations" ] [ Ui.icon Icon.messageCircle, text "Talk to a chief", span [ class "muted" ] [ text "Start or continue a conversation" ], Ui.icon Icon.arrowRight ]
                , viewComposer model.models model.composer
                , Ui.when (model.error /= "") (Ui.errorBanner model.error)
                , case model.workstreams of
                    Nothing ->
                        Ui.loading

                    Just ws ->
                        board shared ws
                , viewReady shared model
                ]
            , Html.aside [ class "rail", id "needs-you" ]
                [ Ui.section { icon = Icon.inbox, title = "Needs you", count = nonZero (List.length model.needs), aside = [] }
                    [ Html.map NeedsMsg (Needs.view shared.clock { showWs = True, emptyText = "Nothing needs you. Enjoy it." } model.needs model.cards) ]
                ]
            ]
        , Html.map NeedsMsg (Needs.dialog model.cards)
        , Html.map DeleteMsg (Delete.view model.delete)
        ]
    }


nonZero : Int -> Maybe Int
nonZero n =
    if n == 0 then
        Nothing

    else
        Just n


viewComposer : List CatalogModel -> Composer -> Html Msg
viewComposer models c =
    form [ class "composer", classList [ ( "open", c.open ), ( "prefilled", c.start /= "" ) ], onSubmit Submit, attribute "autocomplete" "off" ]
        [ div [ class "composer-main" ]
            [ span [ class "composer-icon" ] [ Ui.icon Icon.sparkles ]
            , input
                [ class "composer-title"
                , placeholder "What should the factory do?"
                , value c.title
                , onInput SetTitle
                , onFocus Open
                , attribute "aria-label" "title"
                , attribute "name" "title"
                ]
                []
            , Ui.btn "primary" [ Html.Attributes.type_ "submit", id "composer-start", disabled (String.trim c.title == "" || c.status == Starting) ]
                [ if c.status == Starting then Ui.spinner else Ui.icon Icon.play, text "Start" ]
            ]
        , Ui.when c.open
            (div [ class "composer-more" ]
                [ textarea [ class "input", rows 3, placeholder "Brief: what done looks like (optional)", value c.brief, onInput SetBrief, attribute "name" "brief", attribute "aria-label" "brief" ] []
                , div [ class "composer-fields" ]
                    [ field Icon.gitBranch "Repo" (input [ class "input", id "composer-repo", placeholder "owner/repo", value c.repo, onInput SetRepo, attribute "name" "repo", attribute "list" "composer-repos" ] [])
                    , field Icon.gitMerge "Base" (input [ class "input", placeholder "main", value c.base, onInput SetBase, attribute "name" "base" ] [])
                    , field Icon.folderTree "Path" (input [ class "input mono", placeholder "fab/notes/dogfood", value c.path, onInput SetPath, attribute "name" "path", title "Its path: the workstream is the TASK note there. Suggested from the title, under the repo's name." ] [])
                    , Html.label [ class "field field-wide" ]
                        [ span [ class "field-label" ] [ Ui.icon Icon.bot, text "Model" ]
                        , modelPicker models c.model
                        ]
                    ]
                , Html.datalist [ id "composer-repos" ] (List.map (\r -> Html.option [ value r ] []) c.repos)
                , div [ class "composer-foot" ]
                    [ let
                        pickRepo =
                            case c.repos of
                                [ _ ] ->
                                    ""

                                [] ->
                                    " Pick its repo."

                                rs ->
                                    " Pick its repo: " ++ String.join " or " rs ++ "."
                      in
                      if c.start /= "" then
                        span [ class "hint" ]
                            [ Ui.icon Icon.listTodo
                            , text "Starting at "
                            , Ui.mono c.start
                            , text (" adopts its TASK note." ++ pickRepo)
                            ]

                      else
                        span [] []
                    , span [ class "grow" ] []
                    , Ui.btn "ghost" [ onClick Collapse ] [ text "Cancel" ]
                    ]
                ]
            )
        , case c.status of
            Failed e ->
                div [ class "composer-status need-error" ] [ Ui.icon Icon.circleAlert, text e ]

            Started id ->
                div [ class "composer-status" ] [ Ui.icon Icon.rocket, text "Started ", a [ href (Api.wsHref id), class "mono" ] [ text id ] ]

            _ ->
                Ui.none
        ]


field : Icon.Icon -> String -> Html msg -> Html msg
field i label control =
    Html.label [ class "field" ] [ span [ class "field-label" ] [ Ui.icon i, text label ], control ]


{-| modelPicker picks the model the workstream's agents (builders, the
gate, the reporter) converse with, from fab's catalogue by provider; the
first option leaves it to the engine's configured default.
-}
modelPicker : List CatalogModel -> String -> Html Msg
modelPicker models picked =
    let
        option m =
            Html.option [ value (modelKey m), selected (modelKey m == picked), title m.model ] [ text (modelLabel m) ]
    in
    Html.select [ class "select", onInput SetModel, attribute "name" "model", attribute "aria-label" "model" ]
        (Html.option [ value "", selected (picked == "") ] [ text "The engine's default model" ]
            :: List.map (\( group, ms ) -> Html.optgroup [ attribute "label" group ] (List.map option ms)) (byGroup models)
        )


{-| modelKey names a catalogue entry uniquely: a model may be listed by
several providers.
-}
modelKey : CatalogModel -> String
modelKey m =
    m.group ++ " " ++ m.model


modelLabel : CatalogModel -> String
modelLabel m =
    String.join " · "
        (List.filter ((/=) "")
            [ m.name
            , if m.contextWindow >= 1000000 then
                String.fromInt (m.contextWindow // 1000000) ++ "M context"

              else if m.contextWindow > 0 then
                String.fromInt (m.contextWindow // 1000) ++ "K context"

              else
                ""
            , if m.inputPrice > 0 || m.outputPrice > 0 then
                "$" ++ String.fromFloat m.inputPrice ++ " / $" ++ String.fromFloat m.outputPrice ++ " per M"

              else
                ""
            , if m.recommended then
                "recommended"

              else
                ""
            ]
        )


{-| byGroup splits the catalogue (listed provider by provider) into its
providers, in order.
-}
byGroup : List CatalogModel -> List ( String, List CatalogModel )
byGroup models =
    List.foldr
        (\m acc ->
            case acc of
                ( g, ms ) :: rest ->
                    if g == m.groupName then
                        ( g, m :: ms ) :: rest

                    else
                        ( m.groupName, [ m ] ) :: acc

                [] ->
                    [ ( m.groupName, [ m ] ) ]
        )
        []
        models


phases : List String
phases =
    Ui.mainPhases ++ [ "failed" ]


board : Shared -> List Summary -> Html Msg
board shared wss =
    if List.isEmpty wss then
        div [ class "board-empty" ]
            [ Ui.icon Icon.factory
            , h1 [] [ text "The factory floor is quiet" ]
            , span [ class "muted" ] [ text "Start a workstream above, or one of the tasks ready below." ]
            ]

    else
        div [ class "board" ]
            (List.map
                (\p ->
                    let
                        here =
                            List.filter (\w -> w.ws.phase == p) wss
                    in
                    div [ class "column", classList [ ( "column-empty", List.isEmpty here ) ], attribute "data-phase" p ]
                        [ div [ class "column-head", class ("tone-" ++ phaseTone p) ]
                            [ Ui.icon (Ui.phaseIcon p)
                            , span [] [ text (Ui.phaseLabel p) ]
                            , Ui.when (not (List.isEmpty here)) (span [ class "count" ] [ text (String.fromInt (List.length here)) ])
                            ]
                        , Keyed.node "div" [ class "column-cards" ] (List.map (\w -> ( w.ws.id, wsCard shared w )) here)
                        ]
                )
                phases
            )


phaseTone : String -> String
phaseTone p =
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


wsCard : Shared -> Summary -> Html Msg
wsCard shared w =
    let
        running =
            List.filter (\ag -> ag.state == "RUNNING") w.agents

        openDelivery =
            w.ws.phase == "deliver" && List.any (\pr -> String.toUpper pr.state == "OPEN") w.prs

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

        -- The stretched title link covers the clock, so put the tooltip on the card.
        tooltip =
            String.join "\n"
                [ w.ws.id
                , "updated " ++ When.local shared.clock.zone w.ws.updatedAt
                , "started " ++ When.local shared.clock.zone w.ws.createdAt ++ " · elapsed " ++ elapsed
                ]
    in
    div
        [ class "ws-card"
        , classList [ ( "needs-you", needsYou > 0 || openDelivery || not (List.isEmpty w.ws.waitingOn) ), ( "has-error", w.ws.error /= "" ) ]
        , title tooltip
        , attribute "data-ws" w.ws.id
        ]
        [ a [ class "ws-card-title", href (Api.wsHref w.ws.id) ] [ text w.ws.title ]
        , div [ class "ws-card-meta" ]
            [ Ui.when (w.ws.repo /= "") (span [] [ text w.ws.repo ])
            , span [] [ Ui.icon Icon.clock, text (When.ago shared.clock.now w.ws.updatedAt) ]
            ]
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
                    , case running of
                        [] ->
                            Ui.none

                        ag :: _ ->
                            Ui.pill Blue [] [ Ui.liveDot Blue True, text (Api.role ag ++ (if List.length running > 1 then " +" ++ String.fromInt (List.length running - 1) else "") ++ " working") ]
                    , Needs.waitingOn w.ws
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
        ]


deliveryBadge : Summary -> Html Msg
deliveryBadge w =
    -- An incomplete round has no entry. Never borrow a previous verdict.
    case Dict.get w.round.gate w.verdicts of
        Just "PASS" ->
            Ui.pill Cyan [ title "The gate found no in-scope merge blockers." ] [ Ui.icon Icon.shieldCheck, text "Gate: PASS" ]

        Just "BLOCK" ->
            Ui.pill Red [ title "Draft delivery with unresolved blockers" ] [ Ui.icon Icon.shieldAlert, text "Gate: BLOCK" ]

        _ ->
            Ui.pill Orange [ title "No verdict recorded for this round" ] [ Ui.icon Icon.circleDashed, text "Gate: no verdict" ]


viewReady : Shared -> Model -> Html Msg
viewReady shared model =
    Ui.when (not (List.isEmpty model.ready))
        (Ui.section
            { icon = Icon.rocket
            , title = "Ready to start"
            , count = Just (List.length model.ready)
            , aside = [ span [ class "muted", title "open TASKs nothing holds up, with no workstream, no open work under them and no pull request, by what starting them would unblock" ] [ text "by what they unblock" ] ]
            }
            [ div [ class "ready-grid" ] (List.map (readyCard shared (Needs.justReady model.cards)) model.ready) ]
        )


readyCard : Shared -> Dict.Dict String String -> Ready -> Html Msg
readyCard shared justReady r =
    card r (Dict.get r.id justReady)
        (a [ href (Api.scopeHref r.id), class "mono" ] [ text r.id ])
        (if List.isEmpty r.unblocks then
            span [ class "faint" ] [ Ui.timeAgo shared.clock r.at ]

         else
            span [ class "unblocks", title (String.join ", " r.unblocks) ] [ Ui.icon Icon.zap, text ("Unblocks " ++ Ui.plural r.waiting "thing") ]
        )
        (StartReady r)


card : Ready -> Maybe String -> Html msg -> Html msg -> msg -> Html msg
card r justReady path info start =
    div [ class "ready-card", classList [ ( "fresh", justReady /= Nothing ) ], attribute "data-ready" r.id ]
        [ div [ class "ready-title" ] [ text r.title ]
        , div [ class "ready-meta" ]
            [ path
            , Ui.when (r.repos /= []) (span [] [ text (String.join ", " r.repos) ])
            ]
        , case justReady of
            Just by ->
                div [ class "hint tone-green" ] [ Ui.icon Icon.zap, text "Just unblocked by your answer to ", Ui.mono by ]

            Nothing ->
                Ui.none
        , div [ class "ready-foot" ]
            [ info
            , span [ class "grow" ] []
            , Ui.btn "" [ onClick start, attribute "data-start" r.id, title ("fill the composer to start a workstream at " ++ r.id) ] [ Ui.icon Icon.play, text "Start…" ]
            ]
        ]
