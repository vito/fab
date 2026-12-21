module NoteReader exposing (Field(..), author, reader, embedded, noteBody, fullContent, extras, evidence, annotatedCard, card, answerRevision)

import Images
import Api exposing (Note)
import Discuss
import Html exposing (Html, a, button, details, div, span, summary, text)
import Html.Attributes exposing (attribute, class, href, rel, target, title, type_)
import Html.Events exposing (onClick)
import Html.Keyed as Keyed
import Icon
import NoteRef
import NoteView
import Prose
import Related
import Needs
import Shared exposing (Shared)
import Ui exposing (Tone(..))


type Field
    = Path
    | Content
    | Kind
    | Author
    | Revision


author : Html msg -> Note -> Html msg
author annotation n =
    if n.by == "USER" then
        Ui.pill Muted [] [ Ui.icon Icon.user, text "you", annotation ]
    else
        Ui.pill Muted [] [ Ui.icon Icon.bot, text "agent", annotation ]


badges : Bool -> (Field -> Html msg) -> Note -> List (Html msg)
badges editing annotate n =
    List.filter ((/=) Ui.none)
        [ author (annotate Author) n
        , NoteView.status n
        , Ui.when (n.kind == "QUESTION" && not (List.member n.status [ "OPEN", "DROPPED" ])) (Ui.pill Muted [] [ text (String.toLower n.status) ])
        , if n.blocking && n.status == "OPEN" then Ui.pill Red [] [ text "blocking" ] else Ui.none
        , if n.workstream then a ([ class "pill tone-blue", href (Api.wsHref n.id) ] ++ Related.protect editing) [ Ui.icon Icon.factory, text "workstream" ] else Ui.none
        ]


card : Note -> List (Html.Attribute msg) -> (String -> Html msg) -> Html msg -> Html msg
card =
    annotatedCard (always Ui.none)


annotatedCard : (Field -> Html msg) -> Note -> List (Html.Attribute msg) -> (String -> Html msg) -> Html msg -> Html msg
annotatedCard annotate n attrs proof foot =
    div (class "note-card" :: attribute "data-note" n.id :: attrs)
        [ div [ class "note-card-id mono" ] [ NoteRef.pair n.kind n.id, annotate Kind, annotate Path ]
        , content Prose.summaryText (Prose.compact n.kind (n.answeredQuestion /= "") n.text) (annotate Content) n
        , Images.gallery n.images
        , div [ class "tags note-badges" ] (badges False annotate n)
        , Ui.when (n.evidence /= []) (div [ class "evidence" ] (Ui.icon Icon.check :: List.intersperse (text ", ") (List.map proof n.evidence)))
        , Ui.when (n.labels /= []) (div [ class "tags" ] (List.map (\l -> span [ class "label" ] [ text l ]) n.labels))
        , div [ class "note-card-foot" ] [ foot, annotate Revision ]
        ]


-- Only the server's explicit citations navigate to another note.
evidence : Note -> String -> Html msg
evidence n ev =
    case List.filter (\link -> link.ref == ev) n.links of
        link :: _ ->
            if link.id == "" then
                span [ class "muted" ] [ text (ev ++ " · revision unavailable") ]

            else
                NoteRef.read ev [ title ev ]
                    [ NoteRef.pair link.kind link.id, text (" · rev " ++ String.fromInt link.rev)
                    , text (if link.image == 0 then "" else " · image #" ++ String.fromInt link.image)
                    ]

        [] ->
            otherEvidence ev


otherEvidence : String -> Html msg
otherEvidence ev =
    if String.startsWith "http://" ev || String.startsWith "https://" ev then
        a [ href ev, target "_blank", rel "noopener" ] [ text (String.replace "https://" "" ev |> String.replace "http://" "") ]

    else
        case String.split "#" ev of
            [ repo, num ] ->
                if String.contains "/" repo && String.toInt num /= Nothing then
                    a [ href ("https://github.com/" ++ repo ++ "/pull/" ++ num), target "_blank", rel "noopener" ] [ text ev ]

                else
                    Ui.mono ev

            _ ->
                Ui.mono ev


-- One question/answer layout for the guide and the reader.
content : (String -> Html msg) -> Html msg -> Html msg -> Note -> Html msg
content render body annotation n =
    div [ class "note-content" ]
        [ Ui.when (n.answeredQuestion /= "")
            (div [ class "note-card-question" ] [ NoteRef.mark "QUESTION", div [] [ render n.answeredQuestion ] ])
        , div [ class "note-card-text" ] [ body, annotation ]
        ]


heading : Shared -> Bool -> Bool -> Note -> Html msg
heading shared editing pinned r =
    span [ class "rev-head" ]
        (span [ class "rev-n" ] [ text ("rev " ++ String.fromInt r.rev) ]
            :: Ui.when pinned (Ui.pill Green [] [ text "pinned" ])
            :: badges editing (always Ui.none) r ++ [ Ui.timeAgo shared.clock r.updatedAt ]
        )


-- History contains stored records, not NoteViews. Mirror withPrevious
-- on adjacent revisions only; never backfill a later edit.
priorRevisions : Api.NoteHistory -> List Note
priorRevisions h =
    let
        contextual r prev =
            if r.kind == "DECISION" && r.by == "USER" && Needs.openQuestion prev
                && prev.id == r.id && prev.createdAtRaw == r.createdAtRaw && prev.rev + 1 == r.rev then
                { r | answeredQuestion = prev.text }
            else
                r
    in
    List.map2 contextual h.history (h.note :: h.history)
        |> List.filter (\r -> r.rev < h.note.rev)
        |> List.reverse


answerRevision : Api.NoteHistory -> Maybe Note
answerRevision h =
    (h.note :: priorRevisions h)
        |> List.filter (\r -> r.id == h.note.id && r.createdAtRaw == h.note.createdAtRaw && r.answeredQuestion /= "")
        |> List.head


historyRows : Shared -> Bool -> Api.NoteHistory -> Html msg
historyRows shared editing h =
    let
        prior = priorRevisions h

        row r =
            ( String.fromInt r.rev
            , details [ class "rev", attribute "data-fold" (String.fromInt r.rev) ]
                [ summary []
                    [ Ui.icon Icon.chevronRight
                    , span [ class "rev-info" ] [ NoteRef.pair r.kind r.id, heading shared editing False r ]
                    ]
                , bodyWith editing 0 False r
                ]
            )
    in
    Ui.when (prior /= []) (Keyed.node "div" [ class "revs" ] (List.map row prior))


liveActions : Bool -> String -> String -> String -> Html msg -> Html msg -> Html msg
liveActions editing scopeHref path origin workstream delete =
    let
        leaving = Related.protect editing
    in
    div [ class "reader-actions" ]
        [ div [ class "reader-links" ]
            [ a ([ class "link-btn", href scopeHref ] ++ leaving) [ Ui.icon Icon.folder, text "Open scope" ]
            , Discuss.origin leaving origin
            , Discuss.pastWith leaving path
            , workstream
            ]
        , delete
        ]


-- Ready and Inbox already show the current body and contextual controls.
-- Embed the remaining reader sections without replacing the selected card.
embedded : Shared -> String -> List String -> Int -> Maybe Api.NoteHistory -> Html msg -> Html msg -> Html msg
embedded shared path direct total history workstream delete =
    let
        revision h =
            let
                n = h.note
            in
            details [ class "reader-details" ]
                [ summary [] [ Ui.icon Icon.chevronRight, text "History & evidence" ]
                , span [ class "rev-head" ]
                    [ span [ class "rev-n" ] [ text ("rev " ++ String.fromInt n.rev) ]
                    , text (if n.by == "USER" then "by you" else "by agent")
                    , Ui.timeAgo shared.clock n.updatedAt
                    ]
                , Ui.when (n.kind == "TASK") (Images.gallery n.images)
                , extras 0 False { n | options = [] }
                , historyRows shared False h
                ]
    in
    div [ class "embedded-reader" ]
        [ liveActions False (Api.scopeHref path) path (Maybe.map .origin history |> Maybe.withDefault "") workstream delete
        , Maybe.map revision history |> Maybe.withDefault Ui.none
        , NoteView.dependencies direct total history
        ]


reader : Shared -> Bool -> String -> Maybe (Note -> msg) -> Html msg -> Api.NoteHistory -> Html msg
reader shared editing scopeHref delete answer h =
    let
        n = h.note
        current = if not h.pinned && Needs.openQuestion n then { n | options = [] } else n
    in
    div [ class "history" ]
        [ heading shared editing h.pinned n
        , bodyWith editing h.image h.pinned current
        , if h.pinned then Ui.none else answer
        , Ui.when (not h.pinned && (n.blocks /= [] || n.blockedOn /= []))
            (NoteView.dependencies n.blocks (List.length h.waiting) (Just h))
        , historyRows shared editing h
        , if h.pinned then
            div [ class "reader-actions hint" ]
                [ text "Evidence"
                , Ui.mono n.citation
                , Ui.when (h.image > 0) (a [ href (Api.readHref h.revisionCitation) ] [ text "View full revision" ])
                ]
          else
            liveActions editing scopeHref n.id h.origin Ui.none
                (case delete of
                    Nothing -> Ui.none
                    Just remove ->
                        button [ type_ "button", class "link-btn danger", onClick (remove n), attribute "data-delete" ("note:" ++ n.id) ]
                            [ Ui.icon Icon.trash2, text (if n.workstream then "delete workstream…" else "delete…") ]
                )
        ]


noteBody : Int -> Bool -> Note -> Html msg
noteBody =
    bodyWith False


bodyWith : Bool -> Int -> Bool -> Note -> Html msg
bodyWith editing imageNumber pinned r =
    div [ class "note-body" ]
        (fullContent editing imageNumber r ++ [ extras imageNumber pinned r ])


fullContent : Bool -> Int -> Note -> List (Html msg)
fullContent editing imageNumber r =
    [ Ui.when (imageNumber > 0) (Images.pinned imageNumber r.images)
    , content (if editing then Prose.prose True (Related.index []) else Prose.markdown) (Prose.note editing r) Ui.none r
    , Ui.when (imageNumber == 0) (Images.gallery r.images)
    ]


extras : Int -> Bool -> Note -> Html msg
extras imageNumber pinned r =
    let
        body =
            div [ class "note-extras" ]
                [ Ui.when (r.files /= [] && imageNumber == 0)
                    (div [ class "proof note-files" ]
                        (Html.strong [] [ text "Private files" ] :: List.indexedMap (download r.citation) r.files)
                    )
                , Ui.when (r.options /= [])
                    (div [ class "hint" ] [ text ("Options: " ++ String.join " · " r.options ++ (if r.recommended == "" then "" else " · recommends " ++ r.recommended)) ])
                , Ui.when (r.evidence /= [])
                    (div [ class "proof" ]
                        (Html.strong [] [ text "Evidence" ] :: List.map (\e -> div [] [ evidence r e ]) r.evidence)
                    )
                , Ui.when (r.labels /= []) (div [ class "tags" ] (List.map (\l -> span [ class "label" ] [ text l ]) r.labels))
                , Ui.when (r.citation /= "" && not pinned)
                    (div [ class "hint citation-links" ]
                        (a [ href (Api.readHref r.citation), title r.citation ] [ text "Link to revision" ]
                            :: List.indexedMap (imageLink r.citation) r.images
                        )
                    )
                ]

        download ref i file =
            let
                number = String.fromInt (i + 1)
            in
            div [ class "note-file" ]
                [ div []
                    [ if ref == "" then
                        -- Proposal snapshots don't identify a downloadable revision.
                        span [ title ("SHA-256: " ++ file.sha256) ] [ text file.name ]
                      else
                        a
                            [ href ("/v1/note-files/" ++ ref ++ "/" ++ number)
                            , attribute "download" file.name
                            , title ("SHA-256: " ++ file.sha256)
                            ]
                            [ text ("Download " ++ file.name) ]
                    , span [ class "muted" ] [ text (" · " ++ file.mediaType ++ " · " ++ String.fromInt file.size ++ " bytes") ]
                    ]
                , Ui.when (file.caption /= "") (div [] [ text file.caption ])
                ]

        imageLink ref i image =
            let
                number = String.fromInt (i + 1)
            in
            a [ href (Api.readHref (ref ++ ":image:" ++ number)), title image.caption ] [ text ("Image #" ++ number) ]
    in
    body
