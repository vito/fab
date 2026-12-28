module Related exposing (Earlier(..), Index, actionLink, index, inline, protect, view)

import Api exposing (Related)
import Dict exposing (Dict)
import Html exposing (Html, a, div, span, text)
import Html.Attributes exposing (attribute, class, href, title)
import Html.Events
import Icon
import NoteRef
import Json.Decode as D
import Regex
import Ui


-- Leaving this thread discards the proposal editor, even with its panel closed.
protect : Bool -> List (Html.Attribute msg)
protect editing =
    if editing then
        [ attribute "target" "_blank", attribute "rel" "noopener" ]

    else
        []


type alias Index =
    { mentions : Dict String Related, byPath : Dict String Related }


-- Prose uses source spellings (including former paths). Actions use
-- current paths and needn't have been mentioned in prose at all.
index : List Related -> Index
index links =
    { mentions = List.foldl (\ref acc -> List.foldl (\token -> Dict.insert token ref) acc ref.mentions) Dict.empty links
    , byPath = Dict.fromList (List.map (\ref -> ( ref.path, ref )) links)
    }


-- A TASK and its workstream share a path. The call determines which
-- one to link to, regardless of the default destination in prose.
actionLink : Bool -> Index -> String -> String -> Maybe (Html msg)
actionLink editing links path target =
    case Dict.get path links.byPath of
        Just ref ->
            case target of
                "note" -> Just (objectLink editing { ref | workstream = False } path)
                "workstream" -> Just (objectLink editing ref path)
                _ -> Nothing

        Nothing ->
            Nothing


objectLink : Bool -> Related -> String -> Html msg
objectLink editing ref token =
    let
        attrs kind =
            let
                label = kind ++ " /" ++ ref.path
            in
            [ class "chat-object", title label, attribute "aria-label" label ]

        leave kind icon destination =
            a (href destination :: attrs kind ++ protect editing) [ Ui.icon icon, text token ]
    in
    if ref.workstream then
        leave "Workstream" Icon.gitBranch (Api.wsHref ref.path)

    else if ref.kind == "scope" then
        leave "Scope" Icon.folder (Api.scopeHref ref.path)

    else
        NoteRef.read ref.path (class "inline-note" :: attrs ref.kind) [ NoteRef.pair ref.kind token ]


-- Scan Markdown text leaves only. Consume URLs and whole path-like tokens
-- so a known name can't turn a suffix of a URL or filesystem path into a link.
tokens : Regex.Regex
tokens =
    Regex.fromString "(?:[a-zA-Z][\\w+.-]*:)?//\\S+|[\\w./~\\u0080-\\uFFFF-]+"
        |> Maybe.withDefault Regex.never


inline : Bool -> Index -> String -> List (Html msg)
inline editing paths body =
    let
        links =
            paths.mentions

        step match ( start, nodes ) =
            let
                token =
                    Regex.replace trailingDots (always "") match.match
            in
            case Dict.get token links of
                Just ref ->
                    ( match.index + String.length token, objectLink editing ref token :: text (String.slice start match.index body) :: nodes )

                Nothing ->
                    ( start, nodes )

        trailingDots =
            Regex.fromString "\\.+$" |> Maybe.withDefault Regex.never
    in
    if Dict.isEmpty links || not (String.contains "/" body) then
        [ text body ]

    else
        let
            ( end, reversed ) =
                List.foldl step ( 0, [] ) (Regex.find tokens body)
        in
        List.reverse (text (String.dropLeft end body) :: reversed)


type alias Object =
    { primary : Related, others : List Related }


-- A single row per object. Lead with the latest outcome, then an explicit
-- mention in preference to a lookup. Keep every other turn reachable.
group : List Related -> List Object
group links =
    let
        priority ref =
            case ref.relation of
                "Inspected" -> 0
                "Mentioned" -> 1
                _ -> 2

        add ref existing =
            case existing of
                Nothing ->
                    Just (Object ref [])

                Just obj ->
                    if priority ref >= priority obj.primary then
                        Just (Object ref (obj.primary :: obj.others))

                    else
                        Just { obj | others = ref :: obj.others }
    in
    List.foldl (\ref -> Dict.update ref.path (add ref)) Dict.empty links
        |> Dict.values
        |> List.sortBy (\obj -> -obj.primary.turn)


-- Links from turns that aren't shown arrive once the panel is open.
type Earlier
    = Complete
    | Loading
    | Failed String


view : String -> msg -> Bool -> Earlier -> List Related -> Html msg
view thread opened editing earlier links =
    let
        ( inspected, rest ) =
            List.partition (\obj -> obj.primary.relation == "Inspected") (group links)

        ( mentioned, outcomes ) =
            List.partition (\obj -> obj.primary.relation == "Mentioned") rest

        source ref =
            let
                turn = String.fromInt ref.turn
            in
            a [ href (thread ++ "?turn=" ++ turn), title ref.relation ] [ text ("Turn " ++ turn) ]

        item { primary, others } =
            div [ class "row" ]
                [ if primary.kind == "scope" then
                    a (href (Api.scopeHref primary.path) :: protect editing) [ text ("Scope /" ++ primary.path) ]
                  else
                    NoteRef.read primary.path [] [ NoteRef.pair primary.kind ("/" ++ primary.path) ]
                , Ui.when primary.workstream (a (href (Api.wsHref primary.path) :: protect editing) [ Ui.icon Icon.gitBranch, text "Workstream" ])
                , span [ class "muted" ] [ text primary.relation ]
                , source primary
                , case others of
                    [] -> Ui.none
                    [ other ] -> source other
                    _ ->
                        Html.details [ class "chat-turns" ]
                            [ Html.summary [] [ text ("+" ++ String.fromInt (List.length others) ++ " turns") ]
                            , div [ class "row" ] (List.map source (List.sortBy .turn others))
                            ]
                ]

        section label objects =
            Ui.when (not (List.isEmpty objects))
                (Html.details []
                    (Html.summary [] [ text (label ++ " · " ++ String.fromInt (List.length objects)) ] :: List.map item objects)
                )

        count =
            List.length outcomes

        referenced =
            List.length mentioned + List.length inspected

        -- Don't count what we know is only a part.
        labelText =
            if earlier /= Complete then
                "Related"

            else
                "Related"
                    ++ (if count == 0 then "" else " · " ++ String.fromInt count ++ (if count == 1 then " outcome" else " outcomes"))
                    ++ (if referenced == 0 then "" else " · " ++ String.fromInt referenced ++ " referenced")

        progress =
            case earlier of
                Complete ->
                    Ui.none

                Loading ->
                    div [ class "muted" ] [ text "Loading earlier turns…" ]

                Failed message ->
                    div [ class "row" ]
                        [ span [ class "chat-warning", attribute "role" "alert" ] [ text ("Can’t load earlier turns: " ++ message) ]
                        , Ui.btn "" [ Html.Events.onClick opened ] [ text "Try again" ]
                        ]
    in
    if List.isEmpty links && earlier == Complete then
        Ui.none

    else
        Html.details
            [ class "chat-related small"
            , Html.Events.on "toggle" (D.at [ "target", "open" ] D.bool |> D.andThen (\open -> if open then D.succeed opened else D.fail "closed"))
            ]
            [ Html.summary [] [ text labelText ]
            , div [] (List.map item outcomes ++ [ section "Mentions" mentioned, section "Inspections" inspected, progress ])
            ]
