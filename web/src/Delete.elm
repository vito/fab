module Delete exposing (Model, Msg, Out(..), dismiss, impact, init, open, references, update, view)

{-| Deleting what should never have existed: a note, a workstream or a
scope. The dialog shows the preview (DELETE …?preview=1): what goes, what
refers to it from outside, and what GitHub has of it, which is touched
only if you tick it. A workstream or scope is confirmed by typing its
path. If the set changed since the preview, fab refuses and the dialog
shows the new one.
-}

import Api
import Dict
import Html exposing (Html, a, b, div, h2, input, label, li, span, text, ul)
import Html.Attributes exposing (attribute, checked, class, disabled, href, placeholder, rel, target, type_, value)
import Html.Events exposing (onClick, onInput)
import Icon
import Json.Decode as D
import Ui exposing (Tone(..))


-- Keep the generation even when closed. Main scopes it to a page visit.
type Model
    = Model Int (Maybe Dialog)


type alias Dialog =
    { kind : String
    , root : String
    , state : State
    , typed : String
    , closePRs : Bool
    , deleteBranches : Bool
    , note : String
    }


type State
    = Loading
    | Failed String
    | Previewed Api.DeletePreview
    | Deleting Api.DeletePreview
    | Done Api.DeleteResult


type Msg
    = ForDialog Int Event


type Event
    = Previewed_ (Result Api.Error Api.DeletePreview)
    | Typed String
    | ClosePRs Bool
    | DeleteBranches Bool
    | Confirm String
    | Deleted (Result Api.Error Api.DeleteResult)
    | Close
    | Finish
    | Ignore


type Out
    = Closed
    | Gone String String


init : Model
init =
    Model 0 Nothing


dismiss : Model -> Model
dismiss (Model generation _) =
    Model generation Nothing


open : String -> String -> Model -> ( Model, Cmd Msg )
open kind root (Model generation _) =
    let
        d =
            { kind = kind, root = root, state = Loading, typed = "", closePRs = False, deleteBranches = False, note = "" }
    in
    ( Model (generation + 1) (Just d)
    , Api.deletePreview kind root (Previewed_ >> ForDialog (generation + 1))
    )


matches : Dialog -> Api.DeletePreview -> Bool
matches d p =
    d.kind == p.kind && d.root == p.root && p.token /= ""


canConfirm : Dialog -> Api.DeletePreview -> Bool
canConfirm d p =
    matches d p && (d.kind == "note" || String.trim d.typed == d.root)


showPreview : Dialog -> Api.DeletePreview -> String -> Dialog
showPreview d p note =
    if matches d p then
        { d | state = Previewed p, typed = "", closePRs = False, deleteBranches = False, note = note }

    else
        { d | state = Failed "The preview does not match this deletion. Close and try again." }


update : Msg -> Model -> ( Model, Cmd Msg, Maybe Out )
update (ForDialog request event) ((Model generation dialog) as model) =
    case dialog of
        Just d ->
            if request == generation then
                step generation event d

            else
                ( model, Cmd.none, Nothing )

        Nothing ->
            ( model, Cmd.none, Nothing )


step : Int -> Event -> Dialog -> ( Model, Cmd Msg, Maybe Out )
step generation event d =
    let
        keep next =
            ( Model generation (Just next), Cmd.none, Nothing )
    in
    case ( event, d.state ) of
        ( Previewed_ (Ok p), Loading ) ->
            keep (showPreview d p "")

        ( Previewed_ (Err e), Loading ) ->
            keep { d | state = Failed e.message }

        ( Typed s, Previewed _ ) ->
            keep { d | typed = s }

        ( ClosePRs v, Previewed _ ) ->
            keep { d | closePRs = v }

        ( DeleteBranches v, Previewed _ ) ->
            keep { d | deleteBranches = v }

        ( Confirm token, Previewed p ) ->
            if token == p.token && canConfirm d p then
                -- Retire the rendered controls, including on a 409 with a new preview.
                ( Model (generation + 1) (Just { d | state = Deleting p, note = "" })
                , Api.deleteFor p { closeDraftPRs = d.closePRs, deleteBranches = d.deleteBranches } (Deleted >> ForDialog (generation + 1))
                , Nothing
                )

            else
                keep d

        ( Deleted (Ok r), Deleting _ ) ->
            keep { d | state = Done r }

        ( Deleted (Err e), Deleting previous ) ->
            case Api.changedPreview e of
                Just p ->
                    keep (showPreview d p "It changed since the preview, so nothing was deleted. Here is what would go now.")

                Nothing ->
                    keep { d | state = Previewed previous, note = e.message }

        ( Close, _ ) ->
            ( Model generation Nothing, Cmd.none, Just Closed )

        ( Finish, Done _ ) ->
            ( Model generation Nothing, Cmd.none, Just (Gone d.kind d.root) )

        _ ->
            keep d


view : Model -> Html Msg
view (Model generation dialog) =
    case dialog of
        Just d ->
            Html.map (ForDialog generation) (modal d)

        Nothing ->
            Ui.none


modal : Dialog -> Html Event
modal model =
    div [ class "modal-backdrop", onClick Close ]
        [ div
            [ class "modal"
            , attribute "role" "dialog"
            , attribute "aria-label" ("delete " ++ model.kind ++ " " ++ model.root)
            , Html.Events.stopPropagationOn "click" (D.succeed ( Ignore, True ))
            ]
            [ div [ class "modal-head" ]
                [ span [ class "modal-icon tone-red" ] [ Ui.icon Icon.trash2 ]
                , div [ class "grow" ]
                    [ h2 [] [ text ("Delete " ++ model.kind) ]
                    , div [ class "mono muted" ] [ text model.root ]
                    ]
                , Ui.btn "ghost" [ class "btn-icon", onClick Close, attribute "aria-label" "close" ] [ Ui.icon Icon.x ]
                ]
            , div [ class "modal-body" ] (body model)
            ]
        ]


body : Dialog -> List (Html Event)
body model =
    case model.state of
        Loading ->
            [ Ui.loading ]

        Failed e ->
            [ Ui.errorBanner e, div [ class "modal-actions" ] [ Ui.btn "" [ onClick Close ] [ text "Close" ] ] ]

        Previewed p ->
            preview model p False

        Deleting p ->
            preview model p True

        Done r ->
            let
                n k =
                    Dict.get k r.counts |> Maybe.withDefault 0
            in
            [ div [ class "done-big" ]
                [ Ui.icon Icon.circleCheck
                , div []
                    [ b [] [ text "Deleted." ]
                    , div [ class "muted" ]
                        [ text
                            (String.join " · "
                                (List.filter ((/=) "")
                                    [ Ui.plural (n "notes") "note"
                                    , if n "workstreams" > 0 then Ui.plural (n "workstreams") "workstream" else ""
                                    , if n "files" > 0 then Ui.plural (n "files") "file" else ""
                                    ]
                                )
                            )
                        ]
                    ]
                ]
            , Ui.when (r.closed /= []) (div [] [ text ("Closed on GitHub: " ++ String.join ", " r.closed) ])
            , Ui.when (r.deletedBranches /= []) (div [] [ text ("Deleted branches: " ++ String.join ", " r.deletedBranches) ])
            , Ui.when (r.errors /= []) (Ui.errorBanner (String.join "\n" r.errors))
            , div [ class "modal-actions" ] [ Ui.btn "primary" [ onClick Finish, attribute "data-deleted" "" ] [ text "Done" ] ]
            ]


-- Capture the choice before the modal's synchronous click handler redraws
-- the old checked value (the browser's change event comes afterwards).
optionClick : (Bool -> Event) -> Html.Attribute Event
optionClick toEvent =
    Html.Events.stopPropagationOn "click" (D.map (\v -> ( toEvent v, True )) Html.Events.targetChecked)


impact : Api.DeletePreview -> Html msg
impact p =
    let
        c k =
            Dict.get k p.counts |> Maybe.withDefault 0

        summary =
            List.filter ((/=) "")
                [ if c "notes" > 0 then Ui.plural (c "notes") "note" else ""
                , if c "workstreams" > 0 then Ui.plural (c "workstreams") "workstream" else ""
                , if c "agents" > 0 then Ui.plural (c "agents") "agent" else ""
                , if c "prompts" > 0 then Ui.plural (c "prompts") "prompt" else ""
                , if c "feed" > 0 then Ui.plural (c "feed") "log entry" else ""
                , if c "files" > 0 then Ui.plural (c "files") "workstream file" else ""
                , if c "privateRefs" > 0 then Ui.plural (c "privateRefs") "private attachment reference" ++ " across note history" else ""
                ]

    in
    div [ class "delete-summary" ]
        [ b [] [ text "This goes for good: " ]
        , text (if summary == [] then "nothing" else String.join " · " summary)
        , span [ class "muted" ] [ text ". There is no undo; the log records the deletion." ]
        , div [] [ text p.historyNotice ]
        ]


references : Api.DeletePreview -> Html msg
references p =
    Ui.when (p.references /= [])
        (div [ class "delete-sec" ]
            [ div [ class "delete-sec-title" ] [ text "Outside it" ]
            , ul [ class "plain" ] (List.map (\r -> li [] [ text r ]) p.references)
            ]
        )


preview : Dialog -> Api.DeletePreview -> Bool -> List (Html Event)
preview model p busy =
    let
        needsTyping =
            model.kind /= "note"

        closable =
            List.filter .closable p.pulls

        deletable =
            List.filter .deletable p.branches

        ready =
            not busy && canConfirm model p
    in
    [ Ui.when (model.note /= "") (Ui.errorBanner model.note)
    , impact p
    , Ui.when (p.workstreams /= [])
        (div [ class "delete-sec" ]
            (List.map
                (\w ->
                    div [ class "delete-ws" ]
                        [ div [ class "row" ] [ Ui.phasePill w.phase, b [] [ text w.title ], span [ class "mono faint" ] [ text w.id ] ]
                        , ul [ class "plain" ]
                            (List.filter ((/=) (text ""))
                                [ if w.stepping then li [] [ text "A step is running: it is cancelled." ] else text ""
                                , if w.held then li [] [ text "Its session is held: it is released." ] else text ""
                                , if List.any .live w.agents then li [] [ text (Ui.plural (List.length (List.filter .live w.agents)) "live agent" ++ " stopped first.") ] else text ""
                                , if w.pendingPrompts /= [] then li [] [ text (Ui.plural (List.length w.pendingPrompts) "pending prompt" ++ " cancelled.") ] else text ""
                                ]
                            )
                        ]
                )
                p.workstreams
            )
        )
    , Ui.when (p.notes /= [] && model.kind /= "note")
        (Html.details [ class "delete-sec" ]
            [ Html.summary [] [ text (Ui.plural (List.length p.notes) "note" ++ ", with every revision") ]
            , div [ class "delete-list" ]
                (List.map (\n -> div [ class "row" ] [ Ui.pill Muted [] [ text (String.toLower n.kind) ], span [ class "mono" ] [ text n.id ], span [ class "muted ellipsis" ] [ text n.title ] ]) p.notes)
            ]
        )
    , references p
    , Ui.when (p.grants /= [] || p.rules /= [])
        (div [ class "delete-sec" ]
            [ div [ class "delete-sec-title" ] [ text "Goes with it" ]
            , ul [ class "plain" ]
                (List.map (\g -> li [] [ text "forever grant ", Ui.mono (if g.subject == "" then g.key else g.subject) ]) p.grants
                    ++ List.map (\r -> li [] [ text "fab.toml rule ", b [] [ text r.name ] ]) p.rules
                )
            ]
        )
    , Ui.when (p.workstreams /= [])
        (div [ class "delete-sec" ]
            [ div [ class "delete-sec-title" ]
                [ Ui.icon Icon.gitPullRequest
                , text
                    (if p.githubChecked then
                        "On GitHub"

                     else
                        "On GitHub, as fab recorded it"
                    )
                ]
            , Ui.when (p.githubError /= "") (div [ class "need-error" ] [ text p.githubError ])
            , if p.pulls == [] && p.branches == [] then
                div [ class "muted" ] [ text "No branches or pull requests." ]

              else
                div [ class "delete-list" ]
                    (List.map
                        (\x ->
                            div [ class "row" ]
                                [ if x.url /= "" then a [ href x.url, target "_blank", rel "noopener" ] [ text (x.repo ++ "#" ++ String.fromInt x.number) ] else text (x.repo ++ "#" ++ String.fromInt x.number)
                                , Ui.pill (if x.state == "MERGED" then Purple else if x.state == "OPEN" then Green else Muted) [] [ text (String.toLower x.state ++ (if x.draft then " · draft" else "")) ]
                                ]
                        )
                        p.pulls
                        ++ List.map
                            (\br ->
                                div [ class "row" ]
                                    [ Ui.icon Icon.gitBranch
                                    , span [ class "mono" ] [ text br.name ]
                                    , if br.deletable then Ui.pill Muted [] [ text "can go" ] else Ui.pill Green [ Html.Attributes.title br.why ] [ text "kept" ]
                                    ]
                            )
                            p.branches
                    )
            , label [ class "check" ]
                [ input [ type_ "checkbox", checked model.closePRs, optionClick ClosePRs, disabled (busy || not p.githubChecked || closable == []), attribute "data-opt" "closeDraftPRs" ] []
                , text ("Close its open draft pull requests (" ++ String.fromInt (List.length closable) ++ ")")
                ]
            , label [ class "check" ]
                [ input [ type_ "checkbox", checked model.deleteBranches, optionClick DeleteBranches, disabled (busy || not p.githubChecked || deletable == []), attribute "data-opt" "deleteBranches" ] []
                , text ("Delete its fab/ branches (" ++ String.fromInt (List.length deletable) ++ ")")
                ]
            ]
        )
    , div [ class "modal-actions" ]
        [ if needsTyping then
            input
                [ class "input mono grow"
                , disabled busy
                , placeholder model.root
                , value model.typed
                , onInput Typed
                , attribute "aria-label" "type the path to confirm"
                , attribute "autocomplete" "off"
                , attribute "spellcheck" "false"
                , Html.Attributes.autofocus True
                ]
                []

          else
            span [ class "grow" ] []
        , Ui.btn "ghost" [ onClick Close ] [ text "Cancel" ]
        , Ui.btn "danger" [ onClick (Confirm p.token), disabled (not ready), attribute "data-confirm-delete" "" ]
            [ if busy then Ui.spinner else Ui.icon Icon.trash2, text ("Delete " ++ model.kind) ]
        ]
    , Ui.when needsTyping (div [ class "hint" ] [ text "Type its path to confirm." ])
    ]
