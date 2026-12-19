module NoteIndex exposing (Filters, Index, Panel(..), at, bare, build, children, clear, filters, focus, href, inScope, leaf, listing, matches, parent, preview, under)

{-| One complete set of current revisions. Neither the agent's brief nor
scoped Ready/Needs responses are inventories: they include outside context.
-}

import Api exposing (Note)
import Dict exposing (Dict)
import Html exposing (Html, span, text)
import Html.Attributes exposing (class)
import Html.Lazy
import NoteRef
import Prose
import Set exposing (Set)


type Panel
    = Brief
    | Manage
    | Inbox


type alias Filters =
    { scope : String
    , panel : Maybe Panel
    , reviewed : String
    , q : String
    , kind : String
    , status : String
    , label : String
    , ready : Bool
    , flat : Bool
    , expanded : Set String
    , controls : Bool
    }


bare : (String -> String) -> Bool
bare get =
    List.all (\key -> get key == "") [ "scope", "ws", "q", "kind", "label", "status", "ready", "flat", "expand", "panel", "filters" ]


filters : String -> String -> (String -> String) -> Filters
filters route coldNote get =
    let
        explicit = if get "scope" == "" then get "ws" else get "scope"
        label = String.trim (get "label")
        legacy = route == "/memory" && explicit == "" && String.startsWith "ws:" label
        path = if bare get then parent (if coldNote == "" then get "note" else coldNote) else explicit
        panel =
            case get "panel" of
                "brief" -> Just Brief
                "manage" -> Just Manage
                "inbox" -> Just Inbox
                _ -> Nothing
    in
    { scope = (if legacy then String.dropLeft 3 label else String.trim path) |> segments |> String.join "/"
    , panel = panel
    , reviewed = get "reviewed"
    , q = get "q"
    , kind = String.toUpper (get "kind")
    , status = String.toUpper (get "status")
    , label = if legacy then "" else label
    , ready = get "ready" == "1"
    , flat = get "flat" == "1"
    , expanded = String.split "," (get "expand") |> List.filter ((/=) "") |> Set.fromList
    , controls = get "filters" == "1"
    }


href : Filters -> String
href f =
    let
        panel =
            case f.panel of
                Just Brief -> "brief"
                Just Manage -> "manage"
                Just Inbox -> "inbox"
                Nothing -> ""
    in
    Api.notesHref
        [ ( "scope", f.scope ), ( "reviewed", f.reviewed ), ( "panel", panel )
        , ( "q", f.q ), ( "kind", f.kind ), ( "status", f.status ), ( "label", f.label )
        , ( "ready", if f.ready then "1" else "" ), ( "flat", if f.flat then "1" else "" )
        , ( "expand", Set.toList f.expanded |> String.join "," )
        , ( "filters", if f.controls then "1" else "" )
        ]


clear : Filters -> Filters
clear f =
    { f | panel = Nothing, q = "", kind = "", status = "", label = "", ready = False, flat = False, controls = False }


focus : Filters -> String -> Filters
focus f path =
    if f.scope == path then
        clear f
    else
        { f | scope = path, expanded = Set.empty, reviewed = "" } |> clear


listing : Filters -> Bool
listing f =
    f.flat || f.ready || String.trim f.q /= "" || f.kind /= "" || f.status /= "" || f.label /= ""


segments : String -> List String
segments =
    String.split "/" >> List.filter ((/=) "")


parent : String -> String
parent path =
    segments path |> List.reverse |> List.drop 1 |> List.reverse |> String.join "/"


leaf : String -> String
leaf path =
    segments path |> List.reverse |> List.head |> Maybe.withDefault "Notes"


inScope : String -> String -> Bool
inScope scope path =
    scope == "" || path == scope || String.startsWith (scope ++ "/") path


type alias Copy =
    { body : String, question : String, lower : String }


extract : Note -> Copy
extract n =
    let
        answered = n.answeredQuestion /= ""
        question = if answered then Prose.visibleText "QUESTION" n.answeredQuestion else ""
        body = if answered then n.text else Prose.visibleText n.kind n.text
    in
    { body = body, question = question, lower = String.toLower (String.join "\n" [ n.id, question, body ]) }


type alias Index =
    { notes : Dict String Note
    , copies : Dict String Copy
    , labels : Set String
    , visible : Dict String (List Note)
    , dropped : List Note
    , paths : Dict String (Set String)
    }


build : Maybe Index -> List Note -> Index
build previous notes =
    let
        -- Parse only changed documents on refresh, never on keystrokes.
        document id n =
            case previous of
                Nothing -> extract n
                Just old ->
                    case ( Dict.get id old.notes, Dict.get id old.copies ) of
                        ( Just before, Just cached ) ->
                            if before.kind == n.kind && before.text == n.text && before.answeredQuestion == n.answeredQuestion then
                                cached
                            else
                                extract n
                        _ -> extract n

        byId = List.map (\n -> ( n.id, n )) notes |> Dict.fromList

        -- Insert once at each prefix, newest first. A branch head is in
        -- its own subtree but is not one of its own children.
        insert n path index =
            let
                visible = Dict.update path (Maybe.withDefault [] >> (::) n >> Just) index.visible
                up = parent path
            in
            if path == "" then
                { index | visible = visible }
            else
                insert n up
                    { index | visible = visible
                    , paths = Dict.update up (Maybe.withDefault Set.empty >> Set.insert path >> Just) index.paths
                    }

        add n index =
            if n.status == "DROPPED" then
                { index | dropped = n :: index.dropped }
            else
                insert n n.id index
    in
    List.foldl add
        { notes = byId, copies = Dict.map document byId
        , labels = List.concatMap .labels notes |> Set.fromList
        , visible = Dict.empty, paths = Dict.empty, dropped = []
        }
        (List.sortBy .updatedAt notes)


children : Index -> String -> List String
children index path =
    Dict.get path index.paths |> Maybe.map Set.toList |> Maybe.withDefault []


under : Index -> String -> List Note
under index path =
    Dict.get path index.visible |> Maybe.withDefault []


at : Index -> String -> Maybe Note
at index path =
    Dict.get path index.notes
        |> Maybe.andThen (\n -> if n.status == "DROPPED" then Nothing else Just n)


matches : Index -> Filters -> List Note
matches index f =
    let
        terms = String.words (String.toLower f.q)
        include n =
            let
                source = Dict.get n.id index.copies |> Maybe.map .lower |> Maybe.withDefault ""
            in
            (not f.ready || n.ready)
                && (f.kind == "" || n.kind == f.kind)
                && (f.status == "" || n.status == f.status)
                && (f.label == "" || List.member f.label n.labels)
                && List.all (\word -> String.contains word source) terms
    in
    if f.status == "DROPPED" then
        List.filter (\n -> inScope f.scope n.id && include n) index.dropped
    else
        List.filter include (under index f.scope)


preview : Index -> String -> Note -> Html msg
preview index query n =
    case Dict.get n.id index.copies of
        Just doc ->
            span []
                [ if n.answeredQuestion == "" then text "" else
                    span [ class "prior-question" ] [ NoteRef.mark "QUESTION", Html.Lazy.lazy3 previewText True query doc.question ]
                , Html.Lazy.lazy3 previewText False query doc.body
                ]
        Nothing -> text ""


previewText : Bool -> String -> String -> Html msg
previewText prior query source =
    let
        words = String.words (String.toLower query)
        summary = String.lines source |> List.filter (String.trim >> (/=) "") |> List.head |> Maybe.withDefault "Deleted text"
        hit terms copy =
            let
                lower = String.toLower copy
            in
            terms |> List.filterMap (\term -> String.indexes term lower |> List.head |> Maybe.map (\pos -> ( pos, String.length term ))) |> List.minimum

        highlight copy =
            case hit words copy of
                Nothing -> [ text copy ]
                Just ( pos, len ) ->
                    [ text (String.left pos copy)
                    , Html.mark [] [ text (String.slice pos (pos + len) copy) ]
                    , text (String.dropLeft (pos + len) copy)
                    ]

        short = if String.length summary > 200 then String.left 199 summary ++ "…" else summary
        more = List.filter (\word -> not (String.contains word (String.toLower short))) words
        excerpt =
            case hit more source of
                Nothing -> text ""
                Just ( pos, len ) ->
                    let
                        -- Don't repeat the title when the match is in the next paragraph.
                        afterTitle =
                            if pos > String.length summary && String.startsWith (summary ++ "\n") source then String.length summary + 1 else 0
                        start = max afterTitle (pos - 60)
                        end = pos + len + 100
                        copy = (if start > 0 then "…" else "") ++ String.slice start end source ++ (if end < String.length source then "…" else "")
                    in
                    span [ class "hit-context" ] (highlight copy)
    in
    if prior then
        span [] (highlight short ++ [ excerpt ])
    else
        span [ class "note-preview" ] [ Html.strong [ class "scope-title" ] (highlight short), excerpt ]
