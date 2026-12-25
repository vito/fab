module ChiefPrompts exposing (Model, Msg, clear, init, observe, pager, refresh, update, view, waiting)

{-| The prompts a conversation's current turn waits on, answered beside its
composer. They are the session's queue, not part of the transcript: what you
type stays in memory, apart from the composer's draft, and goes when the
prompt, the turn or the visit does.
-}

import Api
import Dict
import Html exposing (Html, a, button, div, span, text)
import Html.Attributes exposing (attribute, class, disabled, href, title, type_)
import Html.Events exposing (onClick)
import Html.Keyed as Keyed
import Icon
import Needs
import Ui
import When exposing (Clock)


type alias Model =
    { visit : Int -- fences replies to an earlier thread or turn
    , turn : Maybe Int -- the turn that can wait, if any
    , cards : Needs.Model
    , prompts : List Api.Prompt
    , shown : String -- the key of the one on screen
    , loaded : Bool
    , loading : Bool
    , again : Bool
    , restoring : Bool
    , error : String
    , answered : Bool
    , unconfirmed : Bool
    }


init : Model
init =
    { visit = 0, turn = Nothing, cards = Needs.init, prompts = [], shown = "", loaded = False, loading = False
    , again = False, restoring = False, error = "", answered = False, unconfirmed = False
    }


clear : Model -> Model
clear m =
    { init | visit = m.visit + 1 }


type Msg
    = Got String Int (Result Api.Error Api.ChiefPrompts)
    | Card String Int Needs.Msg
    | Show String
    | Retry String


{-| Follow a fresh read of the conversation: its turn, unless that ended,
and whether it says it waits. Nothing is read for a turn that just works.
-}
observe : String -> Maybe Int -> Bool -> Model -> ( Model, Cmd Msg )
observe name turn waits m =
    if turn /= m.turn then
        let
            fresh =
                clear m
        in
        if turn == Nothing then
            ( fresh, Cmd.none )

        else
            refresh name { fresh | turn = turn }

    else if waits || not m.loaded || m.restoring || m.error /= "" || not (List.isEmpty m.prompts) then
        refresh name m

    else
        ( m, Cmd.none )


{-| Read the queue again, once at a time.
-}
refresh : String -> Model -> ( Model, Cmd Msg )
refresh name m =
    if m.turn == Nothing then
        ( m, Cmd.none )

    else if m.loading then
        ( { m | again = True }, Cmd.none )

    else
        ( { m | loading = True, again = False }, Api.getChiefPrompts name (Got name m.visit) )


{-| The last result says whether the turn may have moved on, so that the
conversation is worth reading again.
-}
update : Msg -> Model -> ( Model, Cmd Msg, Bool )
update msg m =
    case msg of
        Got name visit result ->
            if visit /= m.visit then
                ( m, Cmd.none, False )

            else
                let
                    done =
                        { m | loading = False }

                    ( next, moved ) =
                        case result of
                            Err e ->
                                ( { done | error = e.message }, False )

                            Ok queue ->
                                if Just queue.turn == m.turn then
                                    reconcile queue { done | error = "", loaded = True }

                                else
                                    -- One of the two reads is behind. The
                                    -- next one of the conversation asks again.
                                    ( { done | error = "", loaded = False }, False )

                    ( model, cmd ) =
                        if m.again then
                            refresh name next

                        else
                            ( next, Cmd.none )
                in
                ( model, cmd, moved )

        Card name visit event ->
            if visit /= m.visit then
                ( m, Cmd.none, False )

            else
                let
                    ( cards, cmd, _ ) =
                        Needs.update event m.cards

                    sent =
                        not (Dict.isEmpty (Dict.diff cards.sent m.cards.sent))

                    next =
                        { m | cards = cards, unconfirmed = m.unconfirmed && not sent }

                    -- An answer came back. The queue says what became of it.
                    ( model, read ) =
                        case Needs.promptResult event of
                            Just ( key, ok ) ->
                                refresh name
                                    { next
                                        | answered = next.answered || ok
                                        , unconfirmed = next.unconfirmed || (not ok && not (List.member key (keys m)))
                                    }

                            Nothing ->
                                ( next, Cmd.none )
                in
                ( model, Cmd.batch [ read, Cmd.map (Card name visit) cmd ], False )

        Show key ->
            ( { m | shown = key }, Cmd.none, False )

        Retry name ->
            let
                ( model, cmd ) =
                    refresh name m
            in
            ( model, cmd, False )


keys : Model -> List String
keys m =
    List.map Needs.promptKey m.prompts


reconcile : Api.ChiefPrompts -> Model -> ( Model, Bool )
reconcile queue m =
    let
        now =
            List.map Needs.promptKey queue.prompts

        gone =
            List.filter (\key -> not (List.member key now)) (keys m)

        first =
            List.head now |> Maybe.withDefault ""

        sent key =
            Dict.member key m.cards.sent
    in
    ( { m
        | prompts = queue.prompts
        , restoring = queue.restoring

        -- A restart hides a card for a moment. Keep what was typed into it.
        , cards = if queue.restoring then m.cards else Needs.keepPrompts queue.prompts m.cards
        , answered = m.answered || List.any sent gone
        , unconfirmed = m.unconfirmed || (not queue.restoring && List.any (\key -> Dict.member key m.cards.errors) gone)
        , shown =
            if List.member m.shown now then
                m.shown

            else if m.shown /= "" && not (List.isEmpty now) && not queue.restoring && not (sent m.shown) then
                -- Resolved elsewhere. Don't slide another request's
                -- buttons under a click meant for this one.
                m.shown

            else
                first
      }
    , now /= keys m
    )


{-| What a waiting turn waits for, if its cards don't say.
-}
waiting : Model -> String
waiting m =
    if not (List.isEmpty m.prompts) then
        "Waiting for your answer."

    else if m.error /= "" then
        "Waiting for your input."

    else if m.restoring || not m.loaded then
        "Loading the request…"

    else if m.answered then
        "Answer received. Waiting for the chief to continue…"

    else
        "Waiting for the request…"


view : Clock -> String -> Bool -> Model -> Html Msg
view clock name waits m =
    let
        shown =
            List.filter (\pr -> Needs.promptKey pr == m.shown) m.prompts |> List.head

        count =
            List.length m.prompts

        failed =
            m.error /= "" && (waits || count > 0)
    in
    Ui.when (count > 0 || failed || m.unconfirmed)
        (div [ class "chat-prompts", attribute "role" "region", attribute "aria-label" "Requests from the chief" ]
            [ Ui.when failed
                (div [ class "chat-warning", attribute "role" "alert" ]
                    [ text ("Could not load the chief’s requests: " ++ m.error ++ " ")
                    , button [ type_ "button", class "link-btn", onClick (Retry name) ] [ text "Retry" ]
                    , text " or answer in "
                    , a [ href "/#needs-you" ] [ text "Needs you" ]
                    , text "."
                    ]
                )
            , Ui.when m.unconfirmed
                (div [ class "chat-warning", attribute "role" "alert" ]
                    [ text "That request is no longer pending. Your last answer wasn’t confirmed." ]
                )
            , case shown of
                Just pr ->
                    Keyed.node "div" [ class "chat-prompt" ]
                        [ ( m.shown, Html.map (Card name m.visit) (Needs.chiefPrompt clock m.cards pr) ) ]

                Nothing ->
                    Ui.when (count > 0)
                        (div [ class "need" ]
                            [ div [ class "need-text" ] [ text "This request was resolved elsewhere." ]
                            , div [ class "options" ]
                                [ Ui.btn "" [ onClick (Show (keys m |> List.head |> Maybe.withDefault "")) ]
                                    [ text (if count == 1 then "Review the other request" else "Review the other " ++ String.fromInt count ++ " requests") ]
                                ]
                            ]
                        )
            ]
        )


{-| One request shows at a time. This sits beside the status below it, so
that neither stepping through them nor a new one moves the controls.
-}
pager : Model -> Html Msg
pager m =
    let
        ( before, rest ) =
            split [] (keys m)

        split seen left =
            case left of
                key :: more ->
                    if key == m.shown then
                        ( seen, left )

                    else
                        split (key :: seen) more

                [] ->
                    ( seen, [] )

        step label icon key =
            Ui.btn "ghost"
                [ class "btn-sm btn-icon"
                , title label
                , attribute "aria-label" label
                , disabled (key == Nothing)
                , onClick (Show (Maybe.withDefault "" key))
                ]
                [ Ui.icon icon ]
    in
    Ui.when (List.length m.prompts > 1 && not (List.isEmpty rest))
        (div [ class "chat-pager row small muted" ]
            [ span [ attribute "role" "status" ]
                [ text ("Request " ++ String.fromInt (List.length before + 1) ++ " of " ++ String.fromInt (List.length m.prompts)) ]
            , step "Previous request" Icon.arrowLeft (List.head before)
            , step "Next request" Icon.arrowRight (List.drop 1 rest |> List.head)
            ]
        )
