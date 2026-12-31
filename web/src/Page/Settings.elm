module Page.Settings exposing (Model, Msg, init, update, view)

{-| fab's own settings: the accounts it works as, and the models new
workstreams start with.
-}

import Accounts
import Api exposing (CatalogModel, Models)
import Html exposing (Html, div, form, h1, span, text)
import Html.Attributes exposing (attribute, class, disabled, type_)
import Html.Events exposing (onClick, onSubmit)
import Icon
import ModelPicker
import Models
import Ui


type alias Model =
    { accounts : Accounts.Model
    , saved : Maybe Models
    , choice : Models
    , catalog : List CatalogModel
    , search : Models.Search
    , status : Status
    , automatic : List String -- where fab opens pull requests without asking
    , asking : Maybe String -- the one being turned off
    , askError : String
    }


type Status
    = Editing
    | Saving
    | Saved
    | Failed String


type Msg
    = GotDefaults (Result Api.Error Api.Defaults)
    | OnAccounts Accounts.Msg
    | GotModels (Result Api.Error (List CatalogModel))
    | Search Models.Search
    | Choose Models.Search String Api.ModelChoice
    | Save
    | SavedDefaults (Result Api.Error Models)
    | AskAgain String
    | AsksAgain (Result Api.Error (List String))


init : ( Model, Cmd Msg )
init =
    ( { accounts = Accounts.init, saved = Nothing, choice = Api.engineModels, catalog = [], search = Models.closed, status = Editing, automatic = [], asking = Nothing, askError = "" }
    , Cmd.batch [ Cmd.map OnAccounts Accounts.load, Api.getDefaults GotDefaults, Api.getModels GotModels ]
    )


update : Msg -> Model -> ( Model, Cmd Msg )
update msg model =
    case msg of
        GotDefaults (Ok { models, tangled, automatic }) ->
            ( { model | saved = Just models, choice = models, automatic = automatic, accounts = Accounts.loaded tangled model.accounts }, Cmd.none )

        OnAccounts m ->
            Accounts.update m model.accounts |> Tuple.mapBoth (\a -> { model | accounts = a }) (Cmd.map OnAccounts)

        GotDefaults (Err e) ->
            ( { model | status = Failed e.message }, Cmd.none )

        GotModels (Ok catalog) ->
            ( { model | catalog = catalog }, Cmd.none )

        GotModels (Err e) ->
            ( { model | status = Failed ("Cannot load models: " ++ e.message) }, Cmd.none )

        Search search ->
            ( { model | search = search }, Cmd.none )

        Choose search setting choice ->
            ( { model | search = search, choice = Models.set setting choice model.choice, status = Editing }, Cmd.none )

        Save ->
            if ready model then
                ( { model | search = Models.closed, status = Saving }, Api.saveDefaultModels model.choice SavedDefaults )

            else
                ( model, Cmd.none )

        SavedDefaults (Ok models) ->
            ( { model | saved = Just models, choice = models, status = Saved }, Cmd.none )

        SavedDefaults (Err e) ->
            ( { model | status = Failed e.message }, Cmd.none )

        AskAgain repo ->
            ( { model | asking = Just repo, askError = "" }, Api.askAgain repo AsksAgain )

        AsksAgain (Ok automatic) ->
            ( { model | automatic = automatic, asking = Nothing }, Cmd.none )

        AsksAgain (Err e) ->
            ( { model | asking = Nothing, askError = e.message }, Cmd.none )


ready : Model -> Bool
ready model =
    model.status /= Saving && model.saved /= Nothing && model.saved /= Just model.choice && not (Models.unsupported model.catalog model.choice)


opening : Model -> Html Msg
opening model =
    let
        row repo =
            div [ class "account", attribute "data-automatic" repo ]
                [ div [ class "row" ]
                    [ span [ class "grow" ] [ Ui.mono repo ]
                    , Ui.btn "" [ class "btn-sm", onClick (AskAgain repo), disabled (model.asking /= Nothing), attribute "aria-label" ("Ask again on " ++ repo) ]
                        [ text (if model.asking == Just repo then "Saving…" else "Ask again") ]
                    ]
                ]
    in
    Ui.section { icon = Icon.gitPullRequest, title = "Pull requests on others’ projects", count = Nothing, aside = [] }
        [ div [ class "accounts" ]
            (div [ class "account hint" ]
                [ text
                    (if List.isEmpty model.automatic then
                        "Fab asks you to open each one, so you can add a note of your own. You can turn that off for a project where it asks."

                     else
                        "Fab asks you to open each one, so you can add a note of your own. On these, it opens them after review without asking."
                    )
                ]
                :: List.map row model.automatic
                ++ [ Ui.when (model.askError /= "") (Ui.errorBanner model.askError) ]
            )
        ]


view : Model -> { title : String, body : List (Html Msg) }
view model =
    let
        busy =
            model.status == Saving || model.saved == Nothing

        row setting =
            { setting = setting
            , saved = Models.get setting (Maybe.withDefault model.choice model.saved)
            , choice = Models.get setting model.choice
            , note = Ui.when (Models.get setting model.choice == ModelPicker.default) (text "Engine default")
            }
    in
    { title = "Settings · fab"
    , body =
        [ div [ class "page-head" ] [ h1 [ class "page-title" ] [ text "Settings" ] ]
        , Html.map OnAccounts (Accounts.view model.accounts)
        , Ui.when (model.saved /= Nothing) (opening model)
        , Ui.section { icon = Icon.bot, title = "Default models", count = Nothing, aside = [] }
            [ form [ class "default-models", onSubmit Save ]
                [ div [ class "hint" ] [ text "New workstreams start with these unless you choose others. Existing workstreams keep their own." ]
                , Models.view { busy = busy, search = model.search, toSearch = Search, choose = Choose } model.catalog (List.map row Models.settings)
                , case model.status of
                    Failed e ->
                        Ui.errorBanner e

                    _ ->
                        Ui.none
                , div [ class "model-actions" ]
                    [ div [ class "hint", attribute "role" "status" ] [ text (if model.status == Saved then "Saved" else "") ]
                    , Ui.btn "primary" [ type_ "submit", disabled (not (ready model)) ] [ text (if model.status == Saving then "Saving…" else "Save") ]
                    ]
                ]
            ]
        ]
    }
