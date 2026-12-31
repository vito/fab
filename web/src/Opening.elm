port module Opening exposing (Change, Entry, Store, automatic, change, entry, form, heading, keep, stored, submission)

{-| The form that opens a pull request on someone else's project: the owner's
own note, the draft's title and description to edit, and whether to ask again.

What he types or ticks is kept in this browser under its workstream (see
static/boot.js), so it outlives a reload, a refused submit and another round
of Build. Each edit remembers what it was made on. If the draft has other text
by now, the form shows the draft's, and what he had beside it.

-}

import Api
import Dict exposing (Dict)
import Html exposing (Html, button, details, div, input, label, p, pre, span, summary, text, textarea)
import Html.Attributes exposing (attribute, checked, class, disabled, rows, type_, value)
import Html.Events exposing (onCheck, onClick, onInput)
import Icon
import Json.Decode as D
import Json.Encode as E
import Prose
import Ui


port saveOpening : ( String, E.Value ) -> Cmd msg


port openings : (D.Value -> msg) -> Sub msg


{-| base is the draft's text when this was typed; earlier, what he had before
the draft's own text changed under it. For the box, both are "on" or "off".
-}
type alias Edit =
    { base : String, text : String, earlier : List String }


{-| By field: note, title, body, automatic.
-}
type alias Entry =
    Dict String Edit


{-| By workstream.
-}
type alias Store =
    Dict String Entry


type Change
    = Typed String String
    | Ticked Bool
    | Restored String String
    | Dismissed String


stored : (Store -> msg) -> Sub msg
stored toMsg =
    let
        edit =
            D.map3 Edit (D.field "base" D.string) (D.field "text" D.string) (D.field "earlier" (D.list D.string))
    in
    openings (D.decodeValue (D.dict (D.dict edit)) >> Result.withDefault Dict.empty >> toMsg)


keep : String -> Entry -> Cmd msg
keep ws edits =
    saveOpening
        ( ws
        , E.dict identity (\x -> E.object [ ( "base", E.string x.base ), ( "text", E.string x.text ), ( "earlier", E.list E.string x.earlier ) ]) edits
        )


{-| This page's edits are newer than what was stored when it asked.
-}
entry : String -> Store -> Store -> Entry
entry ws kept here =
    case Dict.get ws here of
        Just edits ->
            edits

        Nothing ->
            Dict.get ws kept |> Maybe.withDefault Dict.empty


drafted : String -> Api.Opening -> String
drafted field draft =
    case field of
        "note" ->
            draft.note

        "title" ->
            draft.title

        "automatic" ->
            onOff draft.automatic

        _ ->
            draft.body


onOff : Bool -> String
onOff on =
    if on then
        "on"

    else
        "off"


stale : Api.Opening -> String -> Edit -> Bool
stale draft field x =
    x.base /= drafted field draft && x.text /= drafted field draft


shown : Api.Opening -> Entry -> String -> String
shown draft edits field =
    case Dict.get field edits of
        Just x ->
            if stale draft field x then
                drafted field draft

            else
                x.text

        Nothing ->
            drafted field draft


had : Api.Opening -> Entry -> String -> List String
had draft edits field =
    case Dict.get field edits of
        Just x ->
            (if stale draft field x then
                x.text :: x.earlier

             else
                x.earlier
            )
                |> List.filter (\s -> String.trim s /= "")

        Nothing ->
            []


change : Api.Opening -> Change -> Entry -> Entry
change draft what edits =
    let
        put field new earlier =
            Dict.insert field { base = drafted field draft, text = new, earlier = earlier } edits
    in
    case what of
        Typed field new ->
            put field new (had draft edits field)

        Ticked on ->
            put "automatic" (onOff on) []

        Restored field old ->
            put field old (List.filter ((/=) old) (had draft edits field))

        Dismissed field ->
            put field (shown draft edits field) []


{-| What the box shows, and so what a submit saves: the setting as it is now,
unless he changed it here.
-}
automatic : Api.Opening -> Entry -> Bool
automatic draft edits =
    shown draft edits "automatic" == onOff True


{-| What a submit sends, and the edits that then stand for it: each field, so
that a refusal can show what changed even where he typed nothing.
-}
submission : Api.Opening -> Entry -> ( Api.OpeningText, Entry )
submission draft edits =
    let
        now =
            shown draft edits
    in
    ( { note = now "note", title = now "title", body = now "body" }
    , List.foldl (\field -> change draft (Typed field (now field))) edits [ "note", "title", "body" ]
    )


{-| A question's first paragraph is its heading.
-}
heading : String -> Html msg
heading question =
    case String.split "\n\n" question of
        first :: rest ->
            div []
                [ p [ class "need-title" ] [ text first ]
                , p [ class "need-text" ] [ text (String.join "\n\n" rest) ]
                ]

        [] ->
            Ui.none


form : { change : Change -> msg, open : msg, busy : Bool } -> String -> Api.Opening -> Entry -> Html msg
form act ws draft edits =
    let
        now =
            shown draft edits

        note =
            if String.trim (now "note") == "" then
                ""

            else
                trimLines (now "note")

        untitled =
            String.trim (now "title") == ""

        attrs field =
            [ class "input"
            , value (now field)
            , onInput (act.change << Typed field)
            , disabled act.busy
            , attribute "data-field" field
            , attribute "data-base" (drafted field draft)
            ]

        field_ name caption control help =
            div [ class "opening-field" ]
                [ label [] [ span [ class "opening-label" ] [ text caption ], control ]
                , help
                , changed act name caption (had draft edits name)
                ]
    in
    div [ class "opening", attribute "data-opening" ws ]
        [ field_ "note" "Your note" (textarea (rows 4 :: attrs "note") []) (p [ class "hint" ] [ text "Goes at the top of the description, exactly as you write it." ])
        , field_ "title" "Title" (input (type_ "text" :: attrs "title") []) (Ui.when untitled (p [ class "hint" ] [ text "The pull request needs a title." ]))
        , field_ "body" "Description" (textarea (rows 8 :: attrs "body") []) Ui.none
        , details [ class "compact opening-preview", attribute "open" "" ]
            [ summary [] [ text "Preview of the whole description" ]
            , div [ class "task-prose" ] [ Prose.markdown (List.filter ((/=) "") [ note, now "body" ] |> String.join "\n\n") ]
            ]
        , label [ class "opening-always" ]
            [ input
                [ type_ "checkbox"
                , checked (automatic draft edits)
                , onCheck (act.change << Ticked)
                , disabled act.busy
                , attribute "data-field" "automatic"
                , attribute "data-base" (drafted "automatic" draft)
                ]
                []
            , span [] [ text ("Next time, open pull requests on " ++ draft.name ++ " without asking") ]
            ]
        , div [ class "options" ]
            [ Ui.btn "primary"
                [ onClick act.open, disabled (act.busy || untitled) ]
                [ Ui.icon Icon.gitPullRequest
                , text
                    (if note == "" then
                        "Open without a note"

                     else
                        "Open pull request"
                    )
                ]
            ]
        ]


changed : { act | change : Change -> msg, busy : Bool } -> String -> String -> List String -> Html msg
changed act field caption before =
    Ui.when (not (List.isEmpty before))
        (div [ class "opening-changed", attribute "role" "status" ]
            (p [] [ text (caption ++ " changed since you last had it here. The field shows the current text. You had:") ]
                :: List.map
                    (\old ->
                        div []
                            [ pre [ class "code" ] [ text old ]
                            , button [ type_ "button", class "link-btn", onClick (act.change (Restored field old)), disabled act.busy ] [ text "Use this instead" ]
                            ]
                    )
                    before
                ++ [ button [ type_ "button", class "link-btn", onClick (act.change (Dismissed field)), disabled act.busy ] [ text "Dismiss" ] ]
            )
        )


{-| As the server does: the description has one blank line under the note.
-}
trimLines : String -> String
trimLines s =
    if String.startsWith "\n" s then
        trimLines (String.dropLeft 1 s)

    else if String.endsWith "\n" s then
        trimLines (String.dropRight 1 s)

    else
        s
