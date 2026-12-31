module Page.Settings exposing (Model, Msg, init, update, view)

{-| fab's own settings: the accounts it works as, and the models new
workstreams start with.
-}

import Accounts
import Api exposing (CatalogModel, Models)
import Html exposing (Html, div, form, h1, text)
import Html.Attributes exposing (attribute, class, disabled, type_)
import Html.Events exposing (onSubmit)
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


init : ( Model, Cmd Msg )
init =
    ( { accounts = Accounts.init, saved = Nothing, choice = Api.engineModels, catalog = [], search = Models.closed, status = Editing }
    , Cmd.batch [ Cmd.map OnAccounts Accounts.load, Api.getDefaults GotDefaults, Api.getModels GotModels ]
    )


update : Msg -> Model -> ( Model, Cmd Msg )
update msg model =
    case msg of
        GotDefaults (Ok { models, tangled }) ->
            ( { model | saved = Just models, choice = models, accounts = Accounts.loaded tangled model.accounts }, Cmd.none )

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


ready : Model -> Bool
ready model =
    model.status /= Saving && model.saved /= Nothing && model.saved /= Just model.choice && not (Models.unsupported model.catalog model.choice)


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
