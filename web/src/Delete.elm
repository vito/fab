module Delete exposing (Model, Msg, Out(..), open, update, view)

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
import Html.Events exposing (onCheck, onClick, onInput)
import Icon
import Json.Decode as D
import Ui exposing (Tone(..))


type alias Model =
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
    = Previewed_ (Result Api.Error Api.DeletePreview)
    | Typed String
    | ClosePRs Bool
    | DeleteBranches Bool
    | Confirm
    | Deleted (Result Api.Error Api.DeleteResult)
    | Close
    | Finish
    | Ignore


type Out
    = Closed
    | Gone


open : String -> String -> ( Model, Cmd Msg )
open kind root =
    ( { kind = kind, root = root, state = Loading, typed = "", closePRs = False, deleteBranches = False, note = "" }
    , Api.deletePreview kind root Previewed_
    )


update : Msg -> Model -> ( Model, Cmd Msg, Maybe Out )
update msg model =
    case msg of
        Previewed_ (Ok p) ->
            ( { model | state = Previewed p }, Cmd.none, Nothing )

        Previewed_ (Err e) ->
            ( { model | state = Failed e.message }, Cmd.none, Nothing )

        Typed s ->
            ( { model | typed = s }, Cmd.none, Nothing )

        ClosePRs v ->
            ( { model | closePRs = v }, Cmd.none, Nothing )

        DeleteBranches v ->
            ( { model | deleteBranches = v }, Cmd.none, Nothing )

        Confirm ->
            case model.state of
                Previewed p ->
                    ( { model | state = Deleting p, note = "" }
                    , Api.deleteFor p { closeDraftPRs = model.closePRs, deleteBranches = model.deleteBranches } Deleted
                    , Nothing
                    )

                _ ->
                    ( model, Cmd.none, Nothing )

        Deleted (Ok r) ->
            ( { model | state = Done r }, Cmd.none, Nothing )

        Deleted (Err e) ->
            case ( Api.changedPreview e, model.state ) of
                ( Just p, _ ) ->
                    ( { model | state = Previewed p, note = "It changed since the preview, so nothing was deleted. Here is what would go now." }, Cmd.none, Nothing )

                ( Nothing, Deleting p ) ->
                    ( { model | state = Previewed p, note = e.message }, Cmd.none, Nothing )

                _ ->
                    ( { model | state = Failed e.message }, Cmd.none, Nothing )

        Close ->
            ( model, Cmd.none, Just Closed )

        Finish ->
            ( model, Cmd.none, Just Gone )

        Ignore ->
            ( model, Cmd.none, Nothing )


view : Model -> Html Msg
view model =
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


body : Model -> List (Html Msg)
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


preview : Model -> Api.DeletePreview -> Bool -> List (Html Msg)
preview model p busy =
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
                , if c "files" > 0 then Ui.plural (c "files") "file" else ""
                ]

        needsTyping =
            model.kind /= "note"

        closable =
            List.filter .closable p.pulls

        deletable =
            List.filter .deletable p.branches

        ready =
            not busy && (not needsTyping || String.trim model.typed == p.root)
    in
    [ Ui.when (model.note /= "") (Ui.errorBanner model.note)
    , div [ class "delete-summary" ]
        [ b [] [ text "This goes for good: " ]
        , text (if summary == [] then "nothing" else String.join " · " summary)
        , span [ class "muted" ] [ text ". There is no undo; the log keeps one line saying it happened." ]
        ]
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
    , Ui.when (p.references /= [])
        (div [ class "delete-sec" ]
            [ div [ class "delete-sec-title" ] [ text "Outside it" ]
            , ul [ class "plain" ] (List.map (\r -> li [] [ text r ]) p.references)
            ]
        )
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
                [ input [ type_ "checkbox", checked model.closePRs, onCheck ClosePRs, disabled (not p.githubChecked || closable == []), attribute "data-opt" "closeDraftPRs" ] []
                , text ("Close its open draft pull requests (" ++ String.fromInt (List.length closable) ++ ")")
                ]
            , label [ class "check" ]
                [ input [ type_ "checkbox", checked model.deleteBranches, onCheck DeleteBranches, disabled (not p.githubChecked || deletable == []), attribute "data-opt" "deleteBranches" ] []
                , text ("Delete its fab/ branches (" ++ String.fromInt (List.length deletable) ++ ")")
                ]
            ]
        )
    , div [ class "modal-actions" ]
        [ if needsTyping then
            input
                [ class "input mono grow"
                , placeholder p.root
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
        , Ui.btn "danger" [ onClick Confirm, disabled (not ready), attribute "data-confirm-delete" "" ]
            [ if busy then Ui.spinner else Ui.icon Icon.trash2, text ("Delete " ++ model.kind) ]
        ]
    , Ui.when needsTyping (div [ class "hint" ] [ text "Type its path to confirm." ])
    ]
