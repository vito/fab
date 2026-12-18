module Abandon exposing (Model, Msg, active, dismiss, finished, init, open, sync, update, view)

{-| One dialog per page, whether opened from a header or a factory question.
Keep the answer (including any annotation) with the preview that will send it.
-}

import Api exposing (AbandonPreview)
import Cleanup
import Html exposing (Html, b, div, span, text)
import Html.Attributes exposing (class, disabled)
import Html.Events exposing (onClick)
import Icon
import Ui exposing (Tone(..))


type alias Target =
    { ws : String, reply : Maybe ( Api.Question, String ) }


type Model
    = Model Int State


type State
    = Hidden
    | Active Target Step
    | Finished String


type Step
    = Loading
    | Failed String
    | Preview AbandonPreview Bool
    | Submitting AbandonPreview Bool


type Msg
    = ForDialog Int Event


type Event
    = Received (Result Api.Error AbandonPreview)
    | CloseDrafts Bool
    | Refresh
    | Confirm
    | Submitted (Result Api.Error ())
    | Close
    | Ignore


init : Model
init =
    Model 0 Hidden


active : Model -> Maybe String
active (Model _ state) =
    case state of
        Active target _ ->
            Just target.ws

        _ ->
            Nothing


-- Retire both triggers immediately, before the refreshed detail and cards arrive.
finished : String -> Model -> Bool
finished ws (Model _ state) =
    state == Finished ws


dismiss : Model -> Model
dismiss (Model generation _) =
    Model generation Hidden


sync : List Api.Need -> Model -> Model
sync needs ((Model _ state) as model) =
    case state of
        Active { reply } _ ->
            let
                matches need =
                    case ( reply, need.item ) of
                        ( Just ( original, _ ), Api.NeedQuestion q ) ->
                            q.id == original.id && q.instance == original.instance

                        _ ->
                            False
            in
            if reply /= Nothing && not (List.any matches needs) then
                dismiss model

            else
                model

        _ ->
            model


open : Target -> Model -> ( Model, Cmd Msg )
open target ((Model generation _) as model) =
    if active model /= Nothing || finished target.ws model then
        ( model, Cmd.none )

    else
        ( Model (generation + 1) (Active target Loading)
        , Api.previewAbandon target.ws (Received >> ForDialog (generation + 1))
        )


blocked : AbandonPreview -> Bool
blocked p =
    List.any (\pr -> pr.state == "OPEN" && not pr.closable) p.pulls


update : Msg -> Model -> ( Model, Cmd Msg, Bool )
update (ForDialog request event) ((Model generation state) as model) =
    let
        unchanged =
            ( model, Cmd.none, False )
    in
    case state of
        Active target step ->
            let
                keep next =
                    ( Model generation (Active target next), Cmd.none, False )
            in
            if request /= generation then
                unchanged

            else
                case ( event, step ) of
                    ( Close, _ ) ->
                        ( dismiss model, Cmd.none, False )

                    ( Received (Ok p), Loading ) ->
                        keep (Preview p (List.any .closable p.pulls))

                    ( Received (Err e), Loading ) ->
                        keep (Failed e.message)

                    ( CloseDrafts close, Preview p _ ) ->
                        keep (Preview p close)

                    ( Refresh, _ ) ->
                        let
                            ( next, cmd ) =
                                open target (dismiss model)
                        in
                        ( next, cmd, False )

                    ( Confirm, Preview p close ) ->
                        if blocked p then
                            unchanged

                        else
                            ( Model (generation + 1) (Active target (Submitting p close))
                            , Api.abandon target.ws p close target.reply (Submitted >> ForDialog (generation + 1))
                            , False
                            )

                    ( Submitted (Ok ()), Submitting _ _ ) ->
                        ( Model generation (Finished target.ws), Cmd.none, True )

                    ( Submitted (Err e), Submitting _ _ ) ->
                        ( Model generation (Active target (Failed e.message)), Cmd.none, True )

                    _ ->
                        unchanged

        _ ->
            unchanged


view : Model -> Html Msg
view (Model generation state) =
    case state of
        Active target step ->
            Cleanup.modal Icon.circleStop "Abandon workstream" target.ws Close Ignore (body target step)
                |> Html.map (ForDialog generation)

        _ ->
            Ui.none


retry : Html Event
retry =
    Ui.btn "ghost" [ onClick Refresh ] [ text "Preview again" ]


body : Target -> Step -> List (Html Event)
body target step =
    case step of
        Loading ->
            [ Ui.loading ]

        Failed reason ->
            [ Ui.errorBanner reason, Cleanup.actions Nothing Close retry ]

        Preview p close ->
            preview target p close False

        Submitting p close ->
            preview target p close True


preview : Target -> AbandonPreview -> Bool -> Bool -> List (Html Event)
preview target p close busy =
    let
        answer =
            Maybe.map Tuple.second target.reply |> Maybe.withDefault ""

        drafts =
            List.length (List.filter .closable p.pulls)

        branch pr =
            div [ class "row" ] [ Ui.icon Icon.gitBranch, Ui.mono pr.branch, Ui.pill Green [] [ text "kept" ] ]
    in
    [ div [ class "delete-summary" ]
        [ b [] [ text "The session ends and the TASK is dropped. " ]
        , span [ class "muted" ] [ text "Unsaved work is lost. You can’t retry or steer this workstream." ]
        , div [] [ text "History, findings, results and branches stay." ]
        ]
    , Ui.when (answer /= "" || p.questions /= [] || p.shared /= [])
        (div [ class "delete-sec" ]
            [ div [ class "delete-sec-title" ] [ text "Questions" ]
            , Ui.when (answer /= "") (div [] [ text "Your answer: ", text answer ])
            , Ui.when (p.questions /= []) (div [] [ text "Drop without answering: ", Ui.mono (String.join ", " p.questions) ])
            , Ui.when (p.shared /= []) (div [] [ text "Keep open for other work: ", Ui.mono (String.join ", " p.shared) ])
            ]
        )
    , Ui.when (p.pulls /= [])
        (Cleanup.github True
            [ div [ class "delete-list" ] (List.map Cleanup.pull p.pulls ++ List.map branch p.pulls)
            , Ui.when (drafts > 0)
                (Ui.cleanupOption "closeDraftPRs" close (busy || blocked p) CloseDrafts
                    ("Close open draft pull requests (" ++ String.fromInt drafts ++ ")")
                )
            , Ui.when (blocked p) (Ui.errorBanner "Close ready PRs on GitHub first, then preview again. No drafts will close yet.")
            ]
        )
    , Cleanup.actions Nothing Close
        (if blocked p then
            retry

         else
            Ui.btn "danger" [ onClick Confirm, disabled busy ]
                [ if busy then Ui.spinner else Ui.icon Icon.circleStop, text "Abandon" ]
        )
    ]
