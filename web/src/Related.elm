module Related exposing (Earlier(..), Index, actionLink, current, index, inline, phaseMark, phases, protect, view, workstream)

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
                "note" -> Just (objectLink editing { ref | phase = Nothing } path)
                "workstream" -> Just (objectLink editing ref path)
                _ -> Nothing

        Nothing ->
            Nothing


-- Fab's own records name a workstream, not a TASK. The link shows the phase
-- it is in now. There is none to one that is gone.
workstream : Bool -> Index -> String -> Html msg
workstream editing links path =
    case Dict.get path links.mentions of
        Just ref ->
            objectLink editing ref ("/" ++ path)

        Nothing ->
            Ui.mono ("/" ++ path)


-- The same where a link can't go: the last part of its path is enough.
phaseMark : Index -> String -> Html msg
phaseMark links path =
    let
        name =
            String.split "/" path |> List.reverse |> List.head |> Maybe.withDefault path
    in
    case Dict.get path links.mentions |> Maybe.andThen .phase of
        Just phase ->
            span [ class "phase-link mono", class (Ui.toneClass (Ui.toneOfPhase phase)), title ("/" ++ path ++ " · " ++ Ui.phaseLabel phase) ]
                [ Ui.icon (Ui.phaseIcon phase), text name ]

        Nothing ->
            span [ class "mono", title ("/" ++ path) ] [ text name ]


-- The feed's phases are newer than those the links came with. A TASK there
-- has just been started.
current : Dict String String -> List Related -> List Related
current known =
    List.map
        (\ref ->
            case Dict.get ref.path known of
                Just phase -> { ref | phase = Just phase }
                Nothing -> ref
        )


phases : List Related -> Dict String String
phases links =
    List.filterMap (\ref -> Maybe.map (Tuple.pair ref.path) ref.phase) links |> Dict.fromList


objectLink : Bool -> Related -> String -> Html msg
objectLink editing ref token =
    let
        attrs label =
            class "chat-object" :: named label
    in
    case ref.phase of
        Just phase ->
            workstreamLink editing ref.path phase [ class "inline-note chat-object" ]
                [ span [ class "note-ref mono" ] [ Ui.icon (Ui.phaseIcon phase), span [ class "note-path" ] [ text token ] ] ]

        Nothing ->
            if ref.kind == "scope" then
                a (href (Api.scopeHref ref.path) :: attrs ("Scope /" ++ ref.path) ++ protect editing) [ Ui.icon Icon.folder, text token ]

            else
                NoteRef.read ref.path (class "inline-note" :: attrs (ref.kind ++ " /" ++ ref.path)) [ NoteRef.pair ref.kind token ]


workstreamLink : Bool -> String -> String -> List (Html.Attribute msg) -> List (Html msg) -> Html msg
workstreamLink editing path phase attrs =
    a ([ href (Api.wsHref path), class "phase-link", class (Ui.toneClass (Ui.toneOfPhase phase)) ]
        ++ attrs
        ++ named ("Workstream /" ++ path ++ " · " ++ Ui.phaseLabel phase)
        ++ protect editing
      )


named : String -> List (Html.Attribute msg)
named label =
    [ title label, attribute "aria-label" label ]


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
                , case primary.phase of
                    Just phase -> workstreamLink editing primary.path phase [] [ Ui.icon (Ui.phaseIcon phase), text "Workstream" ]
                    Nothing -> Ui.none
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

        -- Don't count what we know is only a part.
        labelText =
            if earlier /= Complete then
                "Referenced"

            else
                String.fromInt (List.length outcomes + List.length mentioned + List.length inspected) ++ " referenced"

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
        Ui.countPanel Icon.link2 "chat-related" labelText
            [ Html.Events.on "toggle" (D.at [ "target", "open" ] D.bool |> D.andThen (\open -> if open then D.succeed opened else D.fail "closed")) ]
            (List.map item outcomes ++ [ section "Mentions" mentioned, section "Inspections" inspected, progress ])
