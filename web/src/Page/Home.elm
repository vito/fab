module Page.Home exposing (Model, Msg, Prefill, init, reload, update, view)

{-| Home: start a workstream, the board of workstreams by phase, what is
ready to start, what you decided that nothing implements yet, and what
needs you.
-}

import Api exposing (CatalogModel, Decided, Need, Ready, Summary)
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


{-| Prefill starts a workstream at a ready TASK (Home?start=<id>&…), or
beside a decision nothing implements yet (start is the path beside it,
decision its id).
-}
type alias Prefill =
    { start : String
    , title : String
    , brief : String
    , repos : List String
    , base : String
    , decision : String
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
    , decision : String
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
    { open = False, title = "", repo = "", base = "", path = "", brief = "", pathEdited = False, start = "", decision = "", repos = [], model = "", status = Idle }


type alias Model =
    { workstreams : Maybe (List Summary)
    , needs : List Need
    , ready : List Ready
    , decided : List Decided
    , models : List CatalogModel
    , error : String
    , composer : Composer
    , cards : Needs.Model
    , delete : Maybe Delete.Model
    }


type Msg
    = GotWorkstreams (Result Api.Error (List Summary))
    | GotNeeds (Result Api.Error (List Need))
    | GotReady (Result Api.Error (List Ready))
    | GotDecided (Result Api.Error (List Decided))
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
    | StartDecided Decided
    | NeedsMsg Needs.Msg
    | DeleteMsg Delete.Msg
    | NoOp


init : Shared -> Maybe Prefill -> ( Model, Cmd Msg )
init _ prefill =
    let
        model =
            { workstreams = Nothing, needs = [], ready = [], decided = [], models = [], error = "", composer = emptyComposer, cards = Needs.init, delete = Nothing }
    in
    case prefill of
        Just p ->
            let
                ( m, cmd ) =
                    fill p model
            in
            ( m, Cmd.batch [ reload m, Api.getModels GotModels, cmd ] )

        Nothing ->
            ( model, Cmd.batch [ reload model, Api.getModels GotModels ] )


reload : Model -> Cmd Msg
reload _ =
    Cmd.batch [ Api.getWorkstreams GotWorkstreams, Api.getNeeds "" GotNeeds, Api.getReady "" GotReady, Api.getDecided "" GotDecided ]


{-| fill prefills the composer to start a workstream at a ready TASK (its
id is the path: starting there adopts the TASK) or beside a decision (a
free path next to it, and a brief quoting it), with its repo if it names
exactly one. Nothing starts until you press Start.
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
                , decision = p.decision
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
            ( { model | workstreams = Just ws, error = "" }, Cmd.none )

        GotWorkstreams (Err e) ->
            ( { model | error = e.message }, Cmd.none )

        GotNeeds (Ok n) ->
            ( { model | needs = n, cards = Needs.sync n model.cards }, Cmd.none )

        GotNeeds (Err _) ->
            ( model, Cmd.none )

        GotReady (Ok r) ->
            ( { model | ready = r }, Cmd.none )

        GotReady (Err _) ->
            ( model, Cmd.none )

        GotDecided (Ok d) ->
            ( { model | decided = d }, Cmd.none )

        GotDecided (Err _) ->
            ( model, Cmd.none )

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
            ( { model | composer = { emptyComposer | status = Started w.id } }, reload model )

        Created (Err e) ->
            setComposer { composer | status = Failed e.message }

        StartReady r ->
            fill { start = r.id, title = r.title, brief = r.brief, repos = r.repos, base = "main", decision = "" } model

        StartDecided d ->
            fill { start = d.path, title = d.title, brief = d.brief, repos = d.repos, base = "main", decision = d.id } model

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
                        Just _ ->
                            ( { model | delete = Nothing }, reload model )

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
            ( model, Cmd.batch [ cmd, Ui.navigate shared.key (Api.wsHref ws ++ "?agent=" ++ handle) ] )

        Needs.Delete kind root ->
            let
                ( d, dcmd ) =
                    Delete.open kind root
            in
            ( { model | delete = Just d }, Cmd.batch [ cmd, Cmd.map DeleteMsg dcmd ] )



-- VIEW


view : Shared -> Model -> { title : String, body : List (Html Msg) }
view shared model =
    { title = "fab"
    , body =
        [ div [ class "layout" ]
            [ div [ class "main" ]
                [ viewComposer model.models model.composer
                , Ui.when (model.error /= "") (Ui.errorBanner model.error)
                , case model.workstreams of
                    Nothing ->
                        Ui.loading

                    Just ws ->
                        board shared ws
                , viewReady shared model
                , viewDecided shared model
                ]
            , Html.aside [ class "rail" ]
                [ Ui.section { icon = Icon.inbox, title = "Needs you", count = nonZero (List.length model.needs), aside = [] }
                    [ Html.map NeedsMsg (Needs.view shared.clock { showWs = True, emptyText = "Nothing needs you. Enjoy it." } model.needs model.cards) ]
                ]
            ]
        , case model.delete of
            Just d ->
                Html.map DeleteMsg (Delete.view d)

            Nothing ->
                Ui.none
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
                      if c.decision /= "" then
                        span [ class "hint" ]
                            [ Ui.icon Icon.lightbulb
                            , text "Implements your decision "
                            , Ui.mono c.decision
                            , text (", from a new TASK beside it; its brief quotes it." ++ pickRepo)
                            ]

                      else if c.start /= "" then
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
    [ "intake", "build", "gate", "deliver", "done", "failed" ]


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

        toMerge =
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
    in
    a
        [ class "ws-card"
        , classList [ ( "needs-you", needsYou > 0 || toMerge ), ( "has-error", w.ws.error /= "" ) ]
        , href (Api.wsHref w.ws.id)
        , title w.ws.id
        , attribute "data-ws" w.ws.id
        ]
        [ div [ class "ws-card-title" ] [ text w.ws.title ]
        , div [ class "ws-card-meta" ]
            [ Ui.when (w.ws.repo /= "") (span [] [ text w.ws.repo ])
            , span [ title ("started " ++ When.local shared.clock.zone w.ws.createdAt) ] [ Ui.icon Icon.clock, text elapsed ]
            ]
        , Ui.when (not (List.isEmpty w.prs)) (div [ class "chips" ] (List.map Ui.prChip w.prs))
        , let
            tags =
                List.filter ((/=) Ui.none)
                    [ if needsYou > 0 then
                        Ui.pill Orange [ title "questions and prompts waiting on you" ] [ Ui.icon Icon.messageCircle, text (String.fromInt needsYou ++ " for you") ]

                      else
                        Ui.none
                    , if toMerge then
                        Ui.pill Orange [ title "merging is yours" ] [ Ui.icon Icon.gitMerge, text "ready to merge" ]

                      else
                        Ui.none
                    , case running of
                        [] ->
                            Ui.none

                        ag :: _ ->
                            Ui.pill Blue [] [ Ui.liveDot Blue True, text (Api.role ag ++ (if List.length running > 1 then " +" ++ String.fromInt (List.length running - 1) else "") ++ " working") ]
                    , if w.blocked then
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


viewDecided : Shared -> Model -> Html Msg
viewDecided shared model =
    Ui.when (not (List.isEmpty model.decided))
        (Ui.section
            { icon = Icon.lightbulb
            , title = "Decided, not done"
            , count = Just (List.length model.decided)
            , aside = [ span [ class "muted", title "your open decisions that no live workstream, plain TASK or work naming them implements yet; newest first" ] [ text "nothing implements them yet" ] ]
            }
            [ div [ class "ready-grid" ] (List.map (decidedCard shared) model.decided) ]
        )


decidedCard : Shared -> Decided -> Html Msg
decidedCard shared d =
    div [ class "ready-card decided-card", attribute "data-decided" d.id ]
        [ div [ class "ready-title" ] [ text d.title ]
        , div [ class "ready-meta" ]
            [ a [ href (Api.scopeHref d.id), class "mono" ] [ text d.id ]
            , Ui.when (d.repos /= []) (span [] [ text (String.join ", " d.repos) ])
            ]
        , Ui.when (d.question /= "") (div [ class "decided-asked", title d.question ] [ text ("Asked: " ++ d.question) ])
        , div [ class "ready-foot" ]
            [ span [ class "faint", title "decided" ] [ Ui.timeAgo shared.clock d.at ]
            , span [ class "grow" ] []
            , Ui.btn "" [ onClick (StartDecided d), attribute "data-start" d.path, title ("fill the composer to start a workstream at " ++ d.path ++ ", implementing it") ] [ Ui.icon Icon.play, text "Start…" ]
            ]
        ]


readyCard : Shared -> Dict.Dict String String -> Ready -> Html Msg
readyCard shared justReady r =
    div [ class "ready-card", classList [ ( "fresh", Dict.member r.id justReady ) ], attribute "data-ready" r.id ]
        [ div [ class "ready-title" ] [ text r.title ]
        , div [ class "ready-meta" ]
            [ a [ href (Api.scopeHref r.id), class "mono" ] [ text r.id ]
            , Ui.when (r.repos /= []) (span [] [ text (String.join ", " r.repos) ])
            ]
        , case Dict.get r.id justReady of
            Just by ->
                div [ class "hint tone-green" ] [ Ui.icon Icon.zap, text "Just unblocked by your answer to ", Ui.mono by ]

            Nothing ->
                Ui.none
        , div [ class "ready-foot" ]
            [ if List.isEmpty r.unblocks then
                span [ class "faint" ] [ Ui.timeAgo shared.clock r.at ]

              else
                span [ class "unblocks", title (String.join ", " r.unblocks) ] [ Ui.icon Icon.zap, text ("Unblocks " ++ Ui.plural r.waiting "thing") ]
            , span [ class "grow" ] []
            , Ui.btn "" [ onClick (StartReady r), attribute "data-start" r.id, title ("fill the composer to start a workstream at " ++ r.id) ] [ Ui.icon Icon.play, text "Start…" ]
            ]
        ]
