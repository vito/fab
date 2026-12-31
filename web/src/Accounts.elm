module Accounts exposing (Model, Msg, init, load, loaded, update, view)

{-| The accounts fab works as, in Settings. GitHub's is the host's gh login, with
nothing to enter. Tangled's password is only ever sent: fab never says what it
has.
-}

import Api
import Html exposing (Html, a, div, form, input, span, text)
import Html.Attributes exposing (attribute, class, disabled, href, name, placeholder, rel, target, type_, value)
import Html.Events exposing (onClick, onInput, onSubmit)
import Icon
import Ui


type alias Model =
    { github : Maybe (Result String String) -- the login, "" for none; Nothing until read
    , tangled : Maybe String -- the handle connected, "" for none; Nothing until read
    , handle : String
    , password : String
    , doing : Doing
    , error : String
    }


type Doing
    = Showing
    | Changing
    | Connecting
    | Confirming
    | Removing


type Msg
    = GotGitHub (Result Api.Error (Result String String))
    | SetHandle String
    | SetPassword String
    | Connect
    | Connected (Result Api.Error String)
    | Do Doing
    | Remove
    | Removed (Result Api.Error String)


init : Model
init =
    { github = Nothing, tangled = Nothing, handle = "", password = "", doing = Showing, error = "" }


load : Cmd Msg
load =
    Api.getGitHub GotGitHub


loaded : String -> Model -> Model
loaded handle model =
    { model | tangled = Just handle }


update : Msg -> Model -> ( Model, Cmd Msg )
update msg model =
    case msg of
        GotGitHub result ->
            ( { model | github = Just (Result.mapError .message result |> Result.andThen identity) }, Cmd.none )

        SetHandle s ->
            ( { model | handle = s }, Cmd.none )

        SetPassword s ->
            ( { model | password = s }, Cmd.none )

        Connect ->
            if ready model then
                ( { model | doing = Connecting, error = "" }, Api.connectTangled { handle = model.handle, password = model.password } Connected )

            else
                ( model, Cmd.none )

        Connected (Ok handle) ->
            ( loaded handle { init | github = model.github }, Cmd.none )

        Connected (Err e) ->
            ( { model | doing = Changing, error = e.message }, Cmd.none )

        Do doing ->
            ( { model | doing = doing, error = "", password = "", handle = Maybe.withDefault "" model.tangled }, Cmd.none )

        Remove ->
            ( { model | doing = Removing }, Api.removeTangled Removed )

        Removed (Ok handle) ->
            ( loaded handle { init | github = model.github }, Cmd.none )

        Removed (Err e) ->
            ( { model | doing = Showing, error = e.message }, Cmd.none )


ready : Model -> Bool
ready model =
    model.doing /= Connecting && String.trim model.handle /= "" && String.trim model.password /= ""


view : Model -> Html Msg
view model =
    Ui.section { icon = Icon.keyRound, title = "Accounts", count = Nothing, aside = [] }
        [ div [ class "accounts" ]
            [ div [ class "account", attribute "data-account" "github" ] (github model.github)
            , div [ class "account", attribute "data-account" "tangled" ]
                (case model.tangled of
                    Nothing ->
                        [ Ui.loading ]

                    Just "" ->
                        entry model False

                    Just handle ->
                        if model.doing == Changing || model.doing == Connecting then
                            entry model True

                        else
                            connected handle model
                )
            ]
        ]


heading : String -> List (Html Msg) -> Html Msg
heading name more =
    div [ class "row" ] (span [ class "account-name" ] [ text name ] :: more)


github : Maybe (Result String String) -> List (Html Msg)
github login =
    let
        says =
            span [ class "grow" ] >> List.singleton >> heading "GitHub"
    in
    case login of
        Nothing ->
            [ says [ text "Asking ", Ui.mono "gh", text "…" ] ]

        Just (Ok "") ->
            [ says [ text "Not signed in. Run ", Ui.mono "gh auth login", text " on the machine Fab runs on." ] ]

        Just (Ok name) ->
            [ says [ text "Signed in as ", Ui.mono name, text " through ", Ui.mono "gh" ] ]

        Just (Err why) ->
            [ says [ text "Can’t tell who ", Ui.mono "gh", text " is signed in as." ], Ui.errorBanner why ]


connected : String -> Model -> List (Html Msg)
connected handle model =
    let
        asked =
            model.doing == Confirming || model.doing == Removing
    in
    [ heading "Tangled"
        [ span [ class "grow" ] [ text "Connected as ", Ui.mono handle ]
        , Ui.when (not asked) (Ui.btn "" [ class "btn-sm", onClick (Do Changing) ] [ text "Change" ])
        , Ui.when (not asked) (Ui.btn "" [ class "btn-sm", onClick (Do Confirming) ] [ text "Remove" ])
        ]
    , Ui.when asked
        (div [ class "row", attribute "role" "group", attribute "aria-label" "Remove the Tangled account" ]
            [ span [ class "grow" ] [ text "Work on Tangled stops until you connect again." ]
            , Ui.btn "" [ class "btn-sm", onClick (Do Showing), disabled (model.doing == Removing) ] [ text "Cancel" ]
            , Ui.btn "danger" [ class "btn-sm", onClick Remove, disabled (model.doing == Removing) ] [ text (if model.doing == Removing then "Removing…" else "Remove") ]
            ]
        )
    , problem model
    ]


entry : Model -> Bool -> List (Html Msg)
entry model changing =
    let
        busy =
            model.doing == Connecting

        field label attrs =
            Html.label [ class "field grow" ] [ text label, input ([ class "input", disabled busy ] ++ attrs) [] ]
    in
    [ heading "Tangled" []
    , form [ class "account-form", onSubmit Connect ]
        [ div [ class "hint" ] [ text "Fab pushes branches and opens pull requests as you. Use an app password, not your main one." ]
        , div [ class "account-fields" ]
            [ field "Handle" [ name "handle", placeholder "alice.example", value model.handle, onInput SetHandle, attribute "autocomplete" "off", attribute "autocapitalize" "none", attribute "spellcheck" "false" ]
            , field "App password" [ name "app-password", type_ "password", value model.password, onInput SetPassword, attribute "autocomplete" "new-password" ]
            ]
        , problem model
        , div [ class "row" ]
            [ a [ class "grow small", href "https://bsky.app/settings/app-passwords", target "_blank", rel "noopener noreferrer" ] [ text "Create an app password" ]
            , Ui.when changing (Ui.btn "" [ onClick (Do Showing), disabled busy ] [ text "Cancel" ])
            , Ui.btn "primary" [ type_ "submit", disabled (not (ready model)) ] [ text (if busy then "Connecting…" else "Connect") ]
            ]
        ]
    ]


problem : Model -> Html Msg
problem model =
    div [ attribute "role" "alert" ] [ Ui.when (model.error /= "") (Ui.errorBanner model.error) ]
