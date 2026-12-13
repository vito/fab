module Page.Sessions exposing (Model, Msg, init, reload, update, view)

{-| Sessions: the workstream sessions held now and their prompt queues,
every session fab held, the prompt rules and remembered grants that answer
prompts before they reach you, and the engine's session archive.
-}

import Api
import Html exposing (Html, a, button, div, h1, input, option, select, span, table, tbody, td, text, th, thead, tr)
import Html.Attributes exposing (attribute, class, classList, disabled, href, placeholder, selected, title, type_, value)
import Html.Events exposing (onClick, onInput)
import Icon
import Set exposing (Set)
import Shared exposing (Shared)
import Ui exposing (Tone(..))
import When


type Tab
    = Held
    | History
    | Rules
    | Archive


type alias Model =
    { tab : Tab
    , sessions : Maybe Api.Sessions
    , queues : List Api.Queue
    , rules : Maybe Api.Rules
    , grants : List Api.Grant
    , forgetting : Set String
    , q : String
    , state : String
    , error : String
    }


type Msg
    = GotSessions ( String, String ) (Result Api.Error Api.Sessions)
    | GotQueues (Result Api.Error (List Api.Queue))
    | GotRules (Result Api.Error Api.Rules)
    | GotGrants (Result Api.Error (List Api.Grant))
    | SetTab Tab
    | SetQuery String
    | SetState String
    | Forget String
    | Forgot String (Result Api.Error ())


init : Shared -> ( Model, Cmd Msg )
init _ =
    let
        model =
            { tab = Held, sessions = Nothing, queues = [], rules = Nothing, grants = [], forgetting = Set.empty, q = "", state = "", error = "" }
    in
    ( model, reload model )


reload : Model -> Cmd Msg
reload model =
    Cmd.batch
        [ getSessions model
        , Api.getPromptQueues GotQueues
        , Api.getRules GotRules
        , Api.getGrants GotGrants
        ]


{-| getSessions asks for the archive under the filter as it is now; its
answer names that filter, so one for a filter since changed is dropped.
-}
getSessions : Model -> Cmd Msg
getSessions model =
    Api.getSessions [ ( "q", model.q ), ( "state", model.state ) ] (GotSessions ( model.q, model.state ))


update : Shared -> Msg -> Model -> ( Model, Cmd Msg )
update _ msg model =
    case msg of
        GotSessions filter r ->
            if filter /= ( model.q, model.state ) then
                ( model, Cmd.none )

            else
                case r of
                    Ok s ->
                        ( { model | sessions = Just s, error = "" }, Cmd.none )

                    Err e ->
                        ( { model | error = e.message }, Cmd.none )

        GotQueues (Ok qs) ->
            ( { model | queues = qs }, Cmd.none )

        GotQueues (Err _) ->
            ( model, Cmd.none )

        GotRules (Ok r) ->
            ( { model | rules = Just r }, Cmd.none )

        GotRules (Err _) ->
            ( model, Cmd.none )

        GotGrants (Ok g) ->
            ( { model | grants = g }, Cmd.none )

        GotGrants (Err _) ->
            ( model, Cmd.none )

        SetTab t ->
            ( { model | tab = t }, Cmd.none )

        SetQuery s ->
            let
                m =
                    { model | q = s }
            in
            ( m, getSessions m )

        SetState s ->
            let
                m =
                    { model | state = s }
            in
            ( m, getSessions m )

        Forget key ->
            ( { model | forgetting = Set.insert key model.forgetting }, Api.forgetGrant key (Forgot key) )

        Forgot key (Ok ()) ->
            ( { model | forgetting = Set.remove key model.forgetting }, Api.getGrants GotGrants )

        Forgot key (Err e) ->
            ( { model | forgetting = Set.remove key model.forgetting, error = e.message }, Cmd.none )



-- VIEW


view : Shared -> Model -> { title : String, body : List (Html Msg) }
view shared model =
    { title = "Sessions · fab"
    , body =
        [ div [ class "narrow" ]
            [ div [ class "page-head" ]
                [ h1 [ class "page-title" ] [ text "Sessions" ]
                , div [ class "page-sub" ]
                    [ case model.sessions |> Maybe.andThen .cloud of
                        Just c ->
                            span [] [ Ui.icon Icon.cloud, text ("Traces link to Dagger Cloud org " ++ c.org) ]

                        Nothing ->
                            span [ title "dagger login, or set [cloud] org in fab.toml" ] [ Ui.icon Icon.cloud, text "No Dagger Cloud org: no trace links" ]
                    ]
                ]
            , div [ class "tabs", attribute "role" "tablist" ]
                [ tab model Held Icon.radio "Held now" (List.length model.queues)
                , tab model History Icon.history "Workstream sessions" (Maybe.map (.wsSessions >> List.length) model.sessions |> Maybe.withDefault 0)
                , tab model Rules Icon.shieldCheck "Rules & grants" ((Maybe.map (.rules >> List.length) model.rules |> Maybe.withDefault 0) + List.length model.grants)
                , tab model Archive Icon.layers "Engine archive" (Maybe.map (.sessions >> List.length) model.sessions |> Maybe.withDefault 0)
                ]
            , Ui.when (model.error /= "") (Ui.errorBanner model.error)
            , case model.tab of
                Held ->
                    held shared model

                History ->
                    history shared model

                Rules ->
                    rules shared model

                Archive ->
                    archive shared model
            ]
        ]
    }


tab : Model -> Tab -> Icon.Icon -> String -> Int -> Html Msg
tab model t i label n =
    button [ type_ "button", class "tab", classList [ ( "on", model.tab == t ) ], onClick (SetTab t), attribute "role" "tab" ]
        [ Ui.icon i, text label, Ui.when (n > 0) (span [ class "count" ] [ text (String.fromInt n) ]) ]


cloudOf : Model -> Maybe Api.Cloud
cloudOf model =
    model.sessions |> Maybe.andThen .cloud


traceCell : Model -> String -> Html msg
traceCell model traceId =
    td [ class "cell-link" ]
        [ Ui.cloudLink (cloudOf model) traceId "" ("trace " ++ traceId)
            |> Maybe.withDefault (span [ class "mono faint", title traceId ] [ text (String.left 8 traceId) ])
        ]


held : Shared -> Model -> Html Msg
held shared model =
    if List.isEmpty model.queues then
        Ui.empty Icon.radio "No workstream session is held."

    else
        let
            wsSessions =
                Maybe.map .wsSessions model.sessions |> Maybe.withDefault []
        in
        div [ class "card table-card" ]
            [ table [ class "table" ]
                [ thead [] [ tr [] [ th [] [ text "Workstream" ], th [] [ text "Prompts" ], th [] [ text "Since" ], th [] [] ] ]
                , tbody []
                    (List.map
                        (\q ->
                            let
                                current =
                                    List.filter (\s -> s.ws == q.ws && s.endedAt == Nothing) wsSessions |> List.reverse |> List.head
                            in
                            tr [ attribute "data-ws" q.ws ]
                                [ td [] [ a [ href (Api.wsHref q.ws) ] [ text q.ws ] ]
                                , td []
                                    [ Ui.pill
                                        (case q.state of
                                            "queued" ->
                                                Green

                                            "unavailable" ->
                                                Red

                                            "reconnecting" ->
                                                Yellow

                                            _ ->
                                                Muted
                                        )
                                        [ title q.detail ]
                                        [ text
                                            (case q.state of
                                                "queued" ->
                                                    "queued for fab"

                                                "unavailable" ->
                                                    "not queued"

                                                s ->
                                                    s
                                            )
                                        ]
                                    , Ui.when (q.state /= "queued" && q.detail /= "") (div [ class "faint small" ] [ text q.detail ])
                                    ]
                                , td [] [ Ui.timeAgo shared.clock q.since ]
                                , traceCell model (Maybe.map .traceId current |> Maybe.withDefault "")
                                ]
                        )
                        model.queues
                    )
                ]
            ]


history : Shared -> Model -> Html Msg
history shared model =
    case Maybe.map .wsSessions model.sessions of
        Nothing ->
            Ui.loading

        Just [] ->
            Ui.empty Icon.history "No workstream session yet."

        Just ss ->
            div [ class "card table-card" ]
                [ table [ class "table" ]
                    [ thead [] [ tr [] [ th [] [ text "Workstream" ], th [] [ text "Started" ], th [] [ text "Ended" ], th [] [] ] ]
                    , tbody []
                        (List.map
                            (\s ->
                                tr []
                                    [ td []
                                        [ a [ href (Api.wsHref s.ws) ] [ text s.ws ]
                                        , Ui.when s.housekeeping (span [ class "faint small", title "a housekeeping session, in fab serve's trace" ] [ text " · housekeeping" ])
                                        ]
                                    , td [ title (When.local shared.clock.zone s.startedAt) ] [ text (When.local shared.clock.zone s.startedAt) ]
                                    , td []
                                        [ case s.endedAt of
                                            Just t ->
                                                text (When.local shared.clock.zone t)

                                            Nothing ->
                                                Ui.pill Blue [] [ Ui.liveDot Blue True, text "held" ]
                                        ]
                                    , traceCell model s.traceId
                                    ]
                            )
                            (List.reverse ss)
                        )
                    ]
                ]


rules : Shared -> Model -> Html Msg
rules shared model =
    div []
        [ Ui.section
            { icon = Icon.shieldCheck
            , title = "Prompt rules"
            , count = Nothing
            , aside = [ span [ class "mono faint" ] [ text (Maybe.map .path model.rules |> Maybe.withDefault "" |> orDefault "no fab.toml") ] ]
            }
            [ case model.rules of
                Nothing ->
                    Ui.loading

                Just r ->
                    div []
                        [ Ui.when (r.error /= "") (Ui.errorBanner (r.error ++ " — no prompt is answered by a rule until it is fixed."))
                        , if List.isEmpty r.rules then
                            Ui.empty Icon.shieldCheck "No rules: every prompt but those you allowed forever is yours to answer."

                          else
                            div [ class "rules" ] (List.map ruleCard r.rules)
                        ]
            ]
        , Ui.section
            { icon = Icon.keyRound
            , title = "Remembered grants"
            , count = Just (List.length model.grants)
            , aside = [ span [ class "faint" ] [ text "“Always allow”, answered before any rule" ] ]
            }
            [ if List.isEmpty model.grants then
                Ui.empty Icon.keyRound "None: nothing was allowed forever."

              else
                div [ class "card table-card" ]
                    [ table [ class "table" ]
                        [ thead [] [ tr [] [ th [] [ text "What" ], th [] [ text "Module" ], th [] [ text "Granted" ], th [] [] ] ]
                        , tbody []
                            (List.map
                                (\g ->
                                    tr [ title g.key ]
                                        [ td [] [ Ui.pill Muted [] [ text g.kind ], span [ class "mono" ] [ text (" " ++ g.subject) ] ]
                                        , td [] [ text g.module_ ]
                                        , td [] [ Ui.timeAgo shared.clock g.grantedAt, Ui.when (g.ws /= "") (span [ class "faint" ] [ text (" in " ++ g.ws) ]) ]
                                        , td [ class "cell-link" ]
                                            [ Ui.btn "ghost" [ class "btn-sm", onClick (Forget g.key), disabled (Set.member g.key model.forgetting), attribute "data-forget" g.key ] [ Ui.icon Icon.x, text "Forget" ] ]
                                        ]
                                )
                                model.grants
                            )
                        ]
                    ]
            ]
        ]


orDefault : String -> String -> String
orDefault d s =
    if s == "" then
        d

    else
        s


ruleCard : Api.Rule -> Html msg
ruleCard r =
    div [ class "rule card" ]
        [ div [ class "rule-head" ]
            [ span [ class "rule-name" ] [ text r.name ]
            , Ui.pill Muted [] [ text (orDefault "approval" r.type_) ]
            , Ui.pill Blue [] [ text r.kind ]
            , span [ class "grow" ] []
            , span [ class "faint" ] [ text "answers " ]
            , Ui.pill Green [] [ text r.answer ]
            ]
        , Ui.when (r.subject /= []) (div [ class "rule-subjects" ] (List.map (\s -> div [ class "mono" ] [ text s ]) r.subject))
        , let
            who =
                List.filter ((/=) "")
                    [ if r.module_ /= "" then "module " ++ r.module_ else ""
                    , if r.moduleRef /= "" then "ref " ++ r.moduleRef else ""
                    , if r.function /= "" then "function " ++ r.function else ""
                    ]
          in
          Ui.when (who /= []) (div [ class "faint" ] [ text (String.join " · " who) ])
        ]


archive : Shared -> Model -> Html Msg
archive shared model =
    div []
        [ div [ class "filters" ]
            [ Html.label [ class "filter grow" ]
                [ Ui.icon Icon.search
                , input [ class "input-bare", type_ "search", placeholder "Title contains…", value model.q, onInput SetQuery, attribute "aria-label" "title contains" ] []
                ]
            , select [ class "select", onInput SetState, attribute "aria-label" "state" ]
                (List.map (\( v, l ) -> option [ value v, selected (model.state == v) ] [ text l ])
                    [ ( "", "Any state" ), ( "active", "Active" ), ( "finalizing", "Finalizing" ), ( "closed", "Closed" ), ( "interrupted", "Interrupted" ), ( "incomplete", "Incomplete" ) ]
                )
            ]
        , case model.sessions of
            Nothing ->
                Ui.loading

            Just s ->
                let
                    wsOf traceId =
                        List.filter (\x -> not x.housekeeping && x.traceId == traceId) s.wsSessions |> List.head |> Maybe.map .ws
                in
                if List.isEmpty s.sessions then
                    Ui.empty Icon.layers "No sessions."

                else
                    div [ class "card table-card" ]
                        [ table [ class "table" ]
                            [ thead [] [ tr [] [ th [] [ text "Title" ], th [] [ text "State" ], th [] [ text "Started" ], th [] [] ] ]
                            , tbody []
                                (List.map
                                    (\e ->
                                        tr [ classList [ ( "dim", e.goneAt /= 0 ) ], title e.traceId ]
                                            [ td []
                                                [ if e.title == "" then span [ class "faint" ] [ text "untitled" ] else text e.title
                                                , case wsOf e.traceId of
                                                    Just ws ->
                                                        div [] [ a [ class "small", href (Api.wsHref ws) ] [ text ws ] ]

                                                    Nothing ->
                                                        if e.traceId == s.fabTrace then
                                                            div [ class "faint small" ] [ text "fab serve" ]

                                                        else
                                                            Ui.none
                                                ]
                                            , td []
                                                [ Ui.pill
                                                    (if e.state == "active" then Blue else if e.state == "interrupted" || e.state == "incomplete" then Yellow else Muted)
                                                    []
                                                    [ text e.state ]
                                                , Ui.when (e.goneAt /= 0) (div [ class "faint small" ] [ text "gone from the engine" ])
                                                ]
                                            , td [ class "nowrap" ] [ text (When.local shared.clock.zone e.startedAt) ]
                                            , traceCell model e.traceId
                                            ]
                                    )
                                    s.sessions
                                )
                            ]
                        ]
        ]
