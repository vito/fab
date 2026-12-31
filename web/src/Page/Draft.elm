module Page.Draft exposing (Model, Msg, init, loaded, update, view)

{-| What a forge without drafts doesn't show yet: a pull request fab hasn't
opened, or the next version of one it has. The files changed come with the
workstream; the patch is read once you open it.
-}

import Api
import Dict exposing (Dict)
import Html exposing (Html, details, div, h3, p, pre, span, summary, text)
import Html.Attributes exposing (attribute, class, title)
import Html.Events
import Html.Lazy
import Icon
import Json.Decode as D
import Prose
import Ui


type alias Model =
    { open : Bool
    , patch : Maybe (Result String Api.DraftDiff)
    }


type Msg
    = Toggle Bool
    | GotPatch (Result Api.Error Api.DraftDiff)


init : Model
init =
    { open = False, patch = Nothing }


{-| A push replaces the diff. Read the new patch if the old one is on show.
-}
loaded : String -> Maybe Api.DraftDiff -> Model -> Cmd Msg
loaded ws diff model =
    if model.open then
        read ws diff model

    else
        Cmd.none


read : String -> Maybe Api.DraftDiff -> Model -> Cmd Msg
read ws diff model =
    case diff of
        Just d ->
            if d.hasPatch && current d model == Nothing then
                Api.getDraftDiff ws GotPatch

            else
                Cmd.none

        Nothing ->
            Cmd.none


update : String -> Maybe Api.DraftDiff -> Msg -> Model -> ( Model, Cmd Msg )
update ws diff msg model =
    case msg of
        Toggle open ->
            let
                next =
                    { model | open = open }
            in
            ( next, if open then read ws diff next else Cmd.none )

        GotPatch result ->
            ( { model | patch = Just (Result.mapError .message result) }, Cmd.none )


{-| The patch of this diff, if it is the one read.
-}
current : Api.DraftDiff -> Model -> Maybe Api.DraftDiff
current diff model =
    case model.patch of
        Just (Ok d) ->
            if d.head == diff.head then
                Just d

            else
                Nothing

        _ ->
            Nothing


view : { stages : List String, publication : String } -> Maybe Api.DraftDiff -> Model -> Api.Pull -> Api.InHouse -> Html Msg
view at diff model pr draft =
    let
        waits =
            List.member "deliver" at.stages && at.publication == ""

        after =
            if List.member "gate" at.stages then
                " once review passes."

            else
                " in Deliver."

        status =
            if pr.number > 0 then
                "#" ++ String.fromInt pr.number ++ " still shows " ++ short draft.shown ++ "." ++ (if waits then " It gets this version" ++ after else "")

            else if waits then
                "No pull request yet. fab opens it" ++ after

            else
                "No pull request was opened."

        row label value =
            [ span [] [ text label ], value ]
    in
    Ui.section
        { icon = Icon.gitPullRequestDraft
        , title = if pr.number > 0 then "Next version in fab" else "Draft in fab"
        , count = Nothing
        , aside = []
        }
        [ div [ class "card draft-card" ]
            [ h3 [] [ text (if pr.title == "" then pr.branch else pr.title) ]
            , p [ class "small muted" ] [ text status ]
            , div [ class "kv" ]
                (List.concat
                    [ row "branch" (span [ class "mono" ] [ text (pr.branch ++ " → " ++ pr.base) ])
                    , if draft.fork == "" || draft.fork == pr.repo then [] else row "pushed to" (Ui.mono draft.fork)
                    , row "commit" (span [ class "mono", title draft.head ] [ text (short draft.head) ])
                    ]
                )
            , Ui.when (String.trim draft.body /= "")
                (details [ class "compact draft-description" ] [ summary [] [ text "Description" ], div [ class "task-prose" ] [ Prose.markdown draft.body ] ])
            , Maybe.map (changes model draft.head) diff |> Maybe.withDefault Ui.none
            ]
        ]


changes : Model -> String -> Api.DraftDiff -> Html Msg
changes model head diff =
    let
        added =
            List.sum (List.map .added diff.files)

        removed =
            List.sum (List.map .removed diff.files)

        patches =
            current diff model |> Maybe.map (.patch >> byFile) |> Maybe.withDefault Dict.empty
    in
    details
        [ class "compact draft-diff"
        , Html.Events.on "toggle" (D.at [ "target", "open" ] D.bool |> D.map Toggle)
        ]
        (summary []
            [ text (Ui.plural (List.length diff.files) "file" ++ ", ")
            , counts added removed
            , Ui.when (diff.head /= head) (span [ class "muted" ] [ text (" · as of " ++ short diff.head) ])
            ]
            :: List.map (file patches) diff.files
            ++ [ case model.patch of
                    Just (Err e) ->
                        p [ class "small", attribute "role" "alert" ] [ text ("Can’t read the patch: " ++ e) ]

                    _ ->
                        Ui.when (not diff.hasPatch) (p [ class "small muted" ] [ text "The patch is too large to keep here. The branch has it." ])
               ]
        )


counts : Int -> Int -> Html msg
counts added removed =
    span [ class "mono" ]
        [ span [ class "added" ] [ text ("+" ++ String.fromInt added) ]
        , text " "
        , span [ class "removed" ] [ text ("−" ++ String.fromInt removed) ]
        ]


file : Dict String String -> Api.DraftFile -> Html msg
file patches f =
    let
        name =
            [ span [ class "mono draft-path" ] [ text f.path ]
            , Ui.when (f.kind /= "MODIFIED") (span [ class "muted" ] [ text (String.toLower f.kind) ])
            , counts f.added f.removed
            ]
    in
    case Dict.get f.path patches of
        Just patch ->
            details [ class "compact draft-file" ] [ summary [] name, Html.Lazy.lazy hunks patch ]

        Nothing ->
            div [ class "draft-file draft-file-plain" ] name


hunks : String -> Html msg
hunks patch =
    let
        line l =
            span
                [ class
                    (case String.left 1 l of
                        "+" ->
                            "added"

                        "-" ->
                            "removed"

                        "@" ->
                            "muted"

                        _ ->
                            ""
                    )
                ]
                [ text (l ++ "\n") ]
    in
    pre [ class "code draft-patch" ] (List.map line (String.lines patch))


{-| Each file's hunks, by the path after the change. A path git had to quote
is left out: its counts are shown without them.
-}
byFile : String -> Dict String String
byFile patch =
    String.split "\ndiff --git " ("\n" ++ patch)
        |> List.filterMap
            (\part ->
                case String.lines part of
                    names :: rest ->
                        case ( pathOf names, dropUntil (String.startsWith "@@") rest ) of
                            ( Just path, (_ :: _) as body ) ->
                                Just ( path, String.trimRight (String.join "\n" body) )

                            _ ->
                                Nothing

                    [] ->
                        Nothing
            )
        |> Dict.fromList


{-| git names both sides, a/<path> b/<path>. A path may contain " b/", so a
file that kept its name is halved instead.
-}
pathOf : String -> Maybe String
pathOf names =
    let
        half =
            (String.length names - 1) // 2

        after =
            String.dropLeft (half + 1) names
    in
    if String.startsWith "a/" names && String.dropLeft 2 (String.left half names) == String.dropLeft 2 after then
        Just (String.dropLeft 2 after)

    else
        case String.indexes " b/" names of
            [ i ] ->
                Just (String.dropLeft (i + 3) names)

            _ ->
                Nothing


dropUntil : (a -> Bool) -> List a -> List a
dropUntil found items =
    case items of
        x :: rest ->
            if found x then
                items

            else
                dropUntil found rest

        [] ->
            []


short : String -> String
short =
    String.left 8
