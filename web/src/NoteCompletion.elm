port module NoteCompletion exposing (Model, Msg(..), attributes, close, init, update, view)

{-| One lookup per slash token, never per keystroke. Scopes already carries
note titles and their Markdown context; namespaces without notes have no kind.
-}

import Api exposing (Scope)
import Html exposing (Html, span, text)
import Html.Attributes exposing (attribute, class, id)
import Html.Events as Events
import Icon
import Json.Decode as D
import Prose
import Regex
import Ui


port revealNoteOption : () -> Cmd msg


type alias Token =
    { start : Int, caret : Int, end : Int, query : String }


type alias Model =
    { serial : Int, token : Maybe Token, notes : List Scope, hits : List Scope, index : Int }


init : Model
init =
    { serial = 0, token = Nothing, notes = [], hits = [], index = 0 }


close : Model -> Model
close m =
    { init | serial = m.serial }


type Msg
    = Input String (Maybe Token)
    | Cursor (Maybe Token)
    | Loaded Int (Result Api.Error (List Scope))
    | Move Int
    | Dismiss


-- Search from the slash to the caret, but replace the whole token. Both
-- Regex and textarea offsets count UTF-16 units. Leave sentence dots intact.
prefix : Regex.Regex
prefix =
    Regex.fromString "(?:^|[\\s([{<`'\"“‘])(/(?:[a-zA-Z0-9._-]+/)*[a-zA-Z0-9._-]*)$"
        |> Maybe.withDefault Regex.never


-- Related consumes everything from // to whitespace, even punctuation
-- which would normally start a fresh token (e.g. ?q=(/name).
insideUrl : Regex.Regex
insideUrl =
    Regex.fromString "//\\S*$" |> Maybe.withDefault Regex.never


suffix : Regex.Regex
suffix =
    Regex.fromString "^[a-zA-Z0-9._/-]*[a-zA-Z0-9_/-]" |> Maybe.withDefault Regex.never


tokenAt : String -> Int -> Int -> Maybe Token
tokenAt body caret end =
    if caret /= end then
        Nothing

    else
        case Regex.find prefix (String.left caret body) |> List.concatMap .submatches of
            [ Just path ] ->
                let
                    rest =
                        Regex.find suffix (String.dropLeft caret body)
                            |> List.head |> Maybe.map .match |> Maybe.withDefault ""
                in
                if String.contains "//" (path ++ rest) || Regex.contains insideUrl (String.left caret body) then
                    Nothing

                else
                    Just
                        { start = caret - String.length path, caret = caret, end = caret + String.length rest
                        , query = String.toLower (String.dropLeft 1 path)
                        }

            _ ->
                Nothing


-- Match fragments in distinct, ordered segments, allowing omitted ancestors.
-- A trailing slash requires another segment. Prefer a basename hit over a
-- matching parent, then exact and prefix matches over interior substrings.
rank : List String -> List String -> Maybe Int
rank parts segments =
    case ( parts, segments ) of
        ( [ part ], [ name ] ) ->
            if name == part then Just 0
            else if String.startsWith part name then Just 1
            else if String.contains part name then Just 2
            else Nothing

        ( [ part ], name :: more ) ->
            case rank parts more of
                Nothing ->
                    if String.contains part name then Just 3 else Nothing

                hit ->
                    hit

        ( part :: tail, name :: more ) ->
            if String.contains part name then rank tail more else rank parts more

        _ ->
            Nothing


trailingDot : Token -> Bool
trailingDot token =
    token.end == token.caret && String.endsWith "." token.query


suggest : Token -> Model -> ( Model, Cmd Msg )
suggest token m =
    let
        parts =
            String.split "/" token.query

        score note =
            rank parts (String.split "/" note.path)
                |> Maybe.map (\n -> ( if note.path == token.query then -1 else n, note ))

        hits =
            -- A sentence may have ended, but a dotted name may continue.
            -- Hide suggestions without discarding this lookup.
            if trailingDot token then
                []

            else
                m.notes |> List.filterMap score |> List.sortBy Tuple.first |> List.take 20 |> List.map Tuple.second
    in
    ( { m | token = Just token, hits = hits, index = 0 }, revealNoteOption () )


update : Msg -> Model -> ( Model, Cmd Msg )
update msg m =
    case msg of
        Input _ token ->
            update (Cursor token) m

        Cursor Nothing ->
            update Dismiss m

        Cursor (Just token) ->
            if m.token == Just token || (m.token == Nothing && trailingDot token) then
                ( m, Cmd.none )

            else if m.token == Nothing then
                ( { m | token = Just token, serial = m.serial + 1 }, Api.getScopes (Loaded (m.serial + 1)) )

            else
                suggest token m

        Loaded serial result ->
            -- A dismissed token or another composer may have superseded this read.
            case ( m.token, serial == m.serial, result ) of
                ( Just token, True, Ok scopes ) ->
                    suggest token { m | notes = List.filter (\s -> s.kind /= "") scopes }

                _ ->
                    ( m, Cmd.none )

        Move delta ->
            if List.isEmpty m.hits then
                ( m, Cmd.none )

            else
                ( { m | index = modBy (List.length m.hits) (m.index + delta) }, revealNoteOption () )

        Dismiss ->
            ( close m, Cmd.none )


optionId : Int -> String
optionId i =
    "note-option-" ++ String.fromInt i


attributes : (Msg -> msg) -> Model -> List (Html.Attribute msg)
attributes wrap m =
    let
        cursor =
            D.at [ "target" ] (D.map3 tokenAt (D.field "value" D.string) (D.field "selectionStart" D.int) (D.field "selectionEnd" D.int))

        input =
            D.map2 Input Events.targetValue
                (D.oneOf
                    [ D.field "completed" (D.succeed Nothing)
                    , D.field "inputType" D.string
                        |> D.andThen (\kind -> if String.startsWith "history" kind then D.succeed Nothing else cursor)
                    , cursor
                    ]
                )

        navigation key ctrl alt shift meta composing =
            let
                handle msg =
                    D.succeed { message = wrap msg, stopPropagation = True, preventDefault = True }

                ignore =
                    D.fail "native editing"
            in
            if ctrl || alt || shift || meta || composing then
                ignore

            else
                case ( key, m.hits ) of
                    ( "Escape", _ ) -> handle Dismiss
                    ( "ArrowDown", _ :: _ ) -> handle (Move 1)
                    ( "ArrowUp", _ :: _ ) -> handle (Move -1)
                    _ -> ignore

        intercept =
            D.map6 navigation (D.field "key" D.string)
                (D.field "ctrlKey" D.bool) (D.field "altKey" D.bool) (D.field "shiftKey" D.bool)
                (D.field "metaKey" D.bool) (D.field "isComposing" D.bool)
                |> D.andThen identity
    in
    [ attribute "aria-autocomplete" "list"
    , Events.stopPropagationOn "input" (D.map (\msg -> ( wrap msg, True )) input)
    , Events.on "click" (D.map (wrap << Cursor) cursor)
    , Events.onBlur (wrap Dismiss)
    ]
        ++ (if m.token == Nothing then [] else
                [ Events.stopPropagationOn "dismisspaths" (D.succeed ( wrap Dismiss, True ))
                , Events.custom "keydown" intercept
                , Events.on "selectionchange" (D.map (wrap << Cursor) cursor)
                ])
        ++ (if List.isEmpty m.hits then [] else
                [ attribute "aria-controls" "note-options", attribute "aria-activedescendant" (optionId m.index) ])


view : String -> Model -> List (Html msg)
view body m =
    let
        option i note =
            span [ id (optionId i), attribute "role" "option", attribute "aria-selected" (if i == m.index then "true" else "false")
                 , attribute "data-path" ("/" ++ note.path) ]
                [ span [ class "chat-object" ]
                    [ Ui.icon (if note.phase == "" then Icon.fileText else Icon.gitBranch), text ("/" ++ note.path) ]
                , span [ class "small muted ellipsis" ] [ Prose.scopeTitle note ]
                ]
    in
    case ( m.token, m.hits ) of
        ( Just t, _ :: _ ) ->
            -- Mirror the draft only while suggesting. No extra glyphs here:
            -- line breaks and the native caret must still match the textarea.
            [ span [ class "note-mirror", attribute "aria-hidden" "true" ]
                [ text (String.left t.start body)
                , span [ class "chat-object" ] [ text (String.slice t.start t.caret body) ]
                , text (String.dropLeft t.caret body)
                ]
            , span [ id "note-options", attribute "role" "listbox", attribute "aria-label" "Note paths"
                   , attribute "data-start" (String.fromInt t.start), attribute "data-end" (String.fromInt t.end)
                   , attribute "data-caret" (String.fromInt t.caret) ]
                (List.indexedMap option m.hits)
            ]

        _ ->
            []
