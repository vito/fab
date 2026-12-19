module NoteIndex exposing (Filters, Index, at, build, children, clear, filters, focus, href, inScope, leaf, listing, matches, parent, preview, under)

{-| One complete set of current revisions. Neither the agent's brief nor
scoped Ready/Needs responses are inventories: they include outside context.
-}

import Api exposing (Note)
import Dict exposing (Dict)
import Html exposing (Html, span, text)
import Html.Attributes exposing (class)
import Html.Lazy
import Prose
import Set exposing (Set)


type alias Filters =
    { scope : String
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


filters : String -> (String -> String) -> Filters
filters route get =
    let
        explicit = if get "scope" == "" then get "ws" else get "scope"
        label = String.trim (get "label")
        legacy = route == "/memory" && explicit == "" && String.startsWith "ws:" label
        bare = List.all (\key -> get key == "") [ "scope", "ws", "q", "kind", "label", "status", "ready", "flat", "expand" ]
        path = if bare then parent (get "note") else explicit
    in
    { scope = (if legacy then String.dropLeft 3 label else String.trim path) |> segments |> String.join "/"
    , reviewed = get "reviewed"
    , q = get "q"
    , kind = String.toUpper (get "kind")
    , status = String.toUpper (get "status")
    , label = if legacy then "" else label
    , ready = get "ready" == "1"
    , flat = get "flat" == "1"
    , expanded = String.split "," (get "expand") |> List.filter ((/=) "") |> Set.fromList
    , controls = get "filters" == "1" || (get "filters" /= "0" && (get "kind" /= "" || get "status" /= "" || label /= ""))
    }


href : Filters -> String
href f =
    Api.notesHref
        [ ( "scope", f.scope ), ( "reviewed", f.reviewed )
        , ( "q", f.q ), ( "kind", f.kind ), ( "status", f.status ), ( "label", f.label )
        , ( "ready", if f.ready then "1" else "" ), ( "flat", if f.flat then "1" else "" )
        , ( "expand", Set.toList f.expanded |> String.join "," )
        , ( "filters", if f.controls then "1" else if f.kind /= "" || f.status /= "" || f.label /= "" then "0" else "" )
        ]


clear : Filters -> Filters
clear f =
    { f | q = "", kind = "", status = "", label = "", ready = False, flat = False, controls = False }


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


type alias Index =
    { notes : Dict String Note
    , labels : Set String
    , visible : Dict String (List Note)
    , dropped : List Note
    , paths : Dict String (Set String)
    }


build : List Note -> Index
build notes =
    let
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
        { notes = List.map (\n -> ( n.id, n )) notes |> Dict.fromList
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
                source = String.toLower (n.id ++ "\n" ++ n.text)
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


-- Parse Markdown only for displayed rows, not every note in the tree on
-- every keystroke. A body-only hit needs context beyond the first line.
preview : String -> Note -> Html msg
preview query n =
    Html.Lazy.lazy4 previewText query n.kind (n.answeredQuestion /= "") n.text


previewText : String -> String -> Bool -> String -> Html msg
previewText query kind answered source =
    let
        words = String.words (String.toLower query)
        summary = Prose.compactString kind answered source |> String.lines |> List.head |> Maybe.withDefault ""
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
    span [ class "note-preview" ] [ Html.strong [ class "scope-title" ] (highlight short), excerpt ]
