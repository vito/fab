module Proposals exposing
    ( Bulk
    , Compared
    , Edited
    , FieldChange
    , Model
    , Msg(..)
    , Outcome(..)
    , Pane(..)
    , Run
    , Session
    , Start(..)
    , Version(..)
    , author
    , bulk
    , busySlot
    , canSubmit
    , current
    , detail
    , editing
    , finishedSince
    , held
    , init
    , invalidate
    , openSlot
    , isDone
    , outcomeOf
    , park
    , pending
    , pendingSteer
    , present
    , reconcile
    , resume
    , rows
    , run
    , separate
    , stale
    , step
    , target
    , ticked
    , uncertain
    , unmet
    , update
    , updated
    , versionsOf
    , withReceipt
    , writing
    )

{-| Reviewing a conversation's proposals, without what it looks like (see
ProposalView). The server's detail says what is proposed. This holds what the
owner is doing about it, and what he has seen of it.
-}

import Api exposing (Operation(..), Proposal)
import Changes
import Dict exposing (Dict)
import Images
import Process
import Prose
import Set exposing (Set)
import Task


type alias Model =
    { edits : Dict Int Edited
    , errors : Dict Int String
    , busy : Dict Int Int -- slot to request, not proposal version
    , settling : Dict Int String -- slot to the version a write replaced, until the detail says so too
    , previews : Dict String Api.DeletePreview
    , starts : Starts
    , readiness : Dict String String
    , targets : Dict String Api.SteerTarget
    , finished : Dict Int Bool -- the owner has seen that this steer reopens done work
    , cursor : String
    , polling : Maybe Int
    , open : Maybe Int
    , kept : Set Int -- pending at some point of this visit
    , selected : Dict Int String -- slot to the version he ticked: it approves no other
    , answering : Set Int -- with an answer he hasn't sent, as the page says
    , run : Maybe Run
    , shown : Dict Int ( String, Api.DraftContent ) -- the version he last had open here
    , session : Maybe Session
    , marks : Dict Int Mark
    , fresh : Maybe ( Int, String ) -- replaced in front of him a moment ago
    , inline : Bool
    , theirs : Maybe Compared
    , menu : Bool
    , versions : Maybe Versions
    , viewing : Maybe ( Version, Maybe Compared )
    , folded : Bool
    , watching : Bool
    , over : Bool -- on a narrow screen, the panel is in place of the conversation
    , pane : Pane
    }


{-| On a phone the panel shows one or the other.
-}
type Pane
    = ListPane
    | NotePane


{-| The owner's text of a proposal, and the version he started from.
-}
type alias Edited =
    { from : Proposal, draft : Proposal, sent : Maybe Proposal }


{-| The open proposal since he opened it. The baseline is what he had last
seen then, if it differs from what is there now.
-}
type alias Session =
    { slot : Int, version : String, baseline : Maybe ( String, Api.DraftContent ), live : Bool, compared : Maybe Compared }


{-| Whether what changed since he last had it open replaced most of it.
-}
type alias Mark =
    { from : String, to : String, rewritten : Bool }


type alias Compared =
    { from : String, to : String, count : Int, rewritten : Bool, kind : String, diff : Changes.Diff, fields : List FieldChange }


type alias FieldChange =
    { name : String, before : List String, after : List String, images : Maybe ( List Images.Image, List Images.Image ) }


type alias Versions =
    { slot : Int, version : String, loaded : Maybe (Result Api.Error (List Api.DraftVersion)) }


type Version
    = At Int
    | Recorded -- the saved note it revises


type alias Starts =
    Dict Int ( Proposal, Start )


type Start
    = Accepting Int
    | Unconfirmed
    | Watching
    | NotAccepted
    | Starting
    | Failed String
    | Started


{-| Accepting several, in the versions that were there at the click.
unticked: what he has unticked since, which no result ticks again.
-}
type alias Run =
    { queue : List Proposal, sending : Maybe Int, results : Dict Int ( Proposal, Outcome ), unticked : Set Int }


type Outcome
    = Accepted
    | Refused String Bool -- and whether accepting it again could work
    | Held (List Int)
    | Checking


init : Model
init =
    { edits = Dict.empty, errors = Dict.empty, busy = Dict.empty, settling = Dict.empty, previews = Dict.empty
    , starts = Dict.empty, readiness = Dict.empty, targets = Dict.empty, finished = Dict.empty, cursor = "", polling = Nothing
    , open = Nothing, kept = Set.empty, selected = Dict.empty, answering = Set.empty, run = Nothing
    , shown = Dict.empty, session = Nothing, marks = Dict.empty, fresh = Nothing, inline = False, theirs = Nothing
    , menu = False, versions = Nothing, viewing = Nothing, folded = False, watching = False, over = False, pane = ListPane
    }


{-| What must outlive leaving the conversation: his text, and requests whose
outcome matters. Never a deletion's confirmation.
-}
park : Model -> Maybe Model
park m =
    if Dict.isEmpty m.edits && Dict.isEmpty m.starts && m.run == Nothing then
        Nothing

    else
        Just { init | edits = m.edits, starts = m.starts, run = m.run }


resume : Model -> Model
resume m =
    let
        restore slot ( _, status ) busy =
            case status of
                Accepting attempt ->
                    Dict.insert slot attempt busy

                _ ->
                    busy
    in
    { m | busy = Dict.foldl restore Dict.empty m.starts, open = Dict.keys m.edits |> List.head }


type Msg
    = Open Int Bool -- and whether to move the focus there
    | Step Int
    | Back
    | Fold
    | ShowWatches
    | ToggleMenu
    | View Version
    | Latest
    | GotVersions String Int String (Result Api.Error (List Api.DraftVersion))
    | ToggleInline
    | ToggleTheirs
    | Seen
    | Settled Int String
    | Select Int Bool
    | SelectAlso (List Int)
    | SelectAll Bool
    | AcceptSelected
    | BulkSaved String Int Proposal (Result Api.Error Proposal)
    | CloseRun
    | StartEdit Proposal
    | Edit Proposal
    | Cancel Proposal
    | Preview Proposal
    | Previewed String Int Proposal (Result Api.Error Api.DeletePreview)
    | ReviewUpdate Proposal
    | Submit String Proposal
    | AcceptAndStart Proposal
    | Saved String Int Proposal Bool (Result Api.Error Proposal)
    | RetryStart Proposal
    | StartResult String Proposal (Result Api.Error Api.Workstream)
    | PollReadiness
    | RefreshReadiness
    | Readiness Int (Result Api.Error (Maybe Api.Readiness))
    | CheckAcceptance



-- WHAT IS THERE


pending : List Proposal -> List Proposal
pending =
    List.filter (\p -> p.state == "pending")


{-| In the chief's order. One he has decided stays where it was.
-}
rows : Model -> List Proposal -> List Proposal
rows m proposals =
    let
        here =
            Set.union m.kept (Set.fromList (held m))
    in
    List.filter (\p -> Set.member p.slot here || m.open == Just p.slot) proposals


find : List Proposal -> Int -> Maybe Proposal
find proposals slot =
    List.filter (\p -> p.slot == slot) proposals |> List.head


current : Model -> List Proposal -> Maybe Proposal
current m proposals =
    m.open |> Maybe.andThen (find proposals)


editing : Model -> Proposal -> Maybe Edited
editing m p =
    Dict.get p.slot m.edits


stale : Proposal -> Edited -> Bool
stale p edit =
    p.state == "pending" && edit.from.version /= p.version


uncertain : Model -> Bool
uncertain m =
    List.any (Tuple.second >> (==) Unconfirmed) (Dict.values m.starts)
        || List.any (Tuple.second >> (==) Checking) (Maybe.map (.results >> Dict.values) m.run |> Maybe.withDefault [])


{-| Settled or not, these still have something to finish here, or are on
screen.
-}
held : Model -> List Int
held m =
    Dict.keys m.edits
        ++ Dict.keys (Dict.filter (\_ ( _, status ) -> status /= Started) m.starts)
        ++ (Maybe.map (.results >> Dict.keys) m.run |> Maybe.withDefault [])
        ++ (Maybe.map (.queue >> List.map .slot) m.run |> Maybe.withDefault [])
        ++ Set.toList m.kept
        ++ (Maybe.map List.singleton m.open |> Maybe.withDefault [])


{-| A new note that this one goes under or waits on, and that isn't saved yet.
-}
unmet : List Proposal -> Proposal -> List Proposal
unmet proposals p =
    let
        needs =
            p.prerequisite :: p.note.blockedBy
    in
    if p.operation /= Draft then
        []

    else
        List.filter (\x -> x.slot /= p.slot && x.state == "pending" && x.operation == Draft && x.base == Nothing && List.member x.note.id needs) proposals


chain : List Proposal -> Proposal -> List Int
chain proposals p =
    let
        visit x found =
            if Set.member x.slot found then
                found

            else
                List.foldl visit (Set.insert x.slot found) (unmet proposals x)
    in
    visit p Set.empty |> Set.toList


{-| Why this one isn't accepted along with others, or nothing.
-}
separate : Model -> Proposal -> String
separate m p =
    if p.operation == DeleteNoteProposal then
        "deletion"

    else if pendingSteer p then
        "steer"

    else if not (List.isEmpty p.suggested) then
        "possible duplicate"

    else if Dict.member p.slot m.edits then
        "unsaved edits"

    else if Set.member p.slot m.answering then
        "unsent answer"

    else
        case outcomeOf m p of
            Just (Refused _ False) ->
                "not accepted"

            _ ->
                ""


{-| What became of it among several. A refusal is of the version sent.
-}
outcomeOf : Model -> Proposal -> Maybe Outcome
outcomeOf m p =
    case m.run |> Maybe.andThen (.results >> Dict.get p.slot) of
        Just ( sent, Refused why again ) ->
            if sent.version == p.version then Just (Refused why again) else Nothing

        found ->
            Maybe.map Tuple.second found


type alias Bulk =
    { all : List Proposal, picked : List Proposal
    , missing : List Proposal -- needed, and not selected
    , apart : List ( Proposal, String )
    , changed : List Proposal -- replaced since he ticked them, so not selected
    }


ticked : Model -> Proposal -> Bool
ticked m p =
    Dict.get p.slot m.selected == Just p.version


tick : Proposal -> Dict Int String -> Dict Int String
tick p =
    Dict.insert p.slot p.version


untick : Int -> Model -> Model
untick slot m =
    { m
        | selected = Dict.remove slot m.selected
        , run = Maybe.map (\r -> { r | unticked = Set.insert slot r.unticked }) m.run
    }


bulk : Model -> List Proposal -> Bulk
bulk m proposals =
    let
        waiting =
            pending proposals |> List.filter (\p -> not (busySlot m p))

        all =
            List.filter (separate m >> (==) "") waiting

        picked =
            List.filter (ticked m) all

        needed =
            List.concatMap (chain proposals) picked |> Set.fromList
    in
    { all = all
    , picked = picked
    , missing = List.filter (\p -> Set.member p.slot needed && not (List.member p picked)) proposals
    , apart = List.map (\p -> ( p, separate m p )) waiting |> List.filter (Tuple.second >> (/=) "")
    , changed = List.filter (\p -> Dict.member p.slot m.selected && not (ticked m p)) all
    }


{-| What each needs comes first. Otherwise the chief's order.
-}
ordered : List Proposal -> List Proposal
ordered picked =
    let
        visit p ( seen, out ) =
            if Set.member p.slot seen then
                ( seen, out )

            else
                List.foldl visit ( Set.insert p.slot seen, out ) (unmet picked p)
                    |> Tuple.mapSecond (\before -> p :: before)
    in
    List.foldl visit ( Set.empty, [] ) picked |> Tuple.second |> List.reverse


{-| Rewritten, or only changed, since he last had it open.
-}
updated : Model -> Proposal -> Maybe Bool
updated m p =
    if p.state /= "pending" then
        Nothing

    else
        case m.session of
            Just s ->
                if s.slot == p.slot then
                    Maybe.map .rewritten s.compared

                else
                    marked m p

            Nothing ->
                marked m p


marked : Model -> Proposal -> Maybe Bool
marked m p =
    Dict.get p.slot m.marks |> Maybe.andThen (\mark -> if mark.to == p.version then Just mark.rewritten else Nothing)


versionsOf : Model -> Proposal -> Maybe (Result Api.Error (List Api.DraftVersion))
versionsOf m p =
    m.versions |> Maybe.andThen (\v -> if v.slot == p.slot then v.loaded else Nothing)


author : String -> String
author who =
    case who of
        "chief" ->
            "Chief"

        "owner" ->
            "You"

        _ ->
            "Not recorded"


{-| One bulk accept, as far as it got: done once nothing is being sent.
-}
run : Model -> Maybe { done : Bool, accepted : Int, refused : Int, held : Int, checking : Int }
run m =
    m.run
        |> Maybe.map
            (\r ->
                let
                    outcomes =
                        List.map Tuple.second (Dict.values r.results)

                    count test =
                        List.length (List.filter test outcomes)
                in
                { done = r.sending == Nothing && List.isEmpty r.queue
                , accepted = count ((==) Accepted)
                , refused = count (\o -> case o of
                                        Refused _ _ -> True
                                        _ -> False)
                , held = count (\o -> case o of
                                        Held _ -> True
                                        _ -> False)
                , checking = count ((==) Checking)
                }
            )



-- COMPARING


compareContent : ( String, Api.DraftContent ) -> ( String, Api.DraftContent ) -> Compared
compareContent ( from, before ) ( to, after ) =
    let
        body c =
            Maybe.map .text c.steer |> Maybe.withDefault c.note.text

        kind =
            if after.steer /= Nothing then "" else after.note.kind

        diff =
            Prose.compare kind (body before) (body after)

        images c =
            Maybe.map .images c.steer |> Maybe.withDefault c.note.images

        one name get =
            many name (get >> (\s -> if s == "" then [] else [ s ]))

        many name get =
            if get before == get after then
                []

            else
                [ FieldChange name (get before) (get after) Nothing ]

        flag get =
            .note >> (\n -> if n.kind /= "QUESTION" then "" else if get n then "Yes" else "No")

        picture i image =
            String.fromInt (i + 1) ++ ". " ++ image.caption

        fields =
            List.concat
                [ one "Path" (.note >> .id >> path)
                , one "Move to" (.to >> path)
                , one "Reason" .reason
                , one "Kind" (.note >> .kind)
                , if images before == images after then
                    []

                  else
                    [ FieldChange "Images" (List.indexedMap picture (images before)) (List.indexedMap picture (images after)) (Just ( images before, images after )) ]
                , one "By" (.note >> .by)
                , one "Status" (.note >> .status)
                , many "Blocked by" (.note >> .blockedBy >> List.map path)
                , many "Context" (.note >> .context >> List.map path)
                , one "Blocking" (flag .blocking)
                , one "Design" (flag .design)
                , one "Recipient" (.note >> .agent)
                , one "Recommended" (.note >> .recommended)
                , many "Options" (.note >> .options)
                , many "Labels" (.note >> .labels)
                , many "Evidence" (.note >> .evidence)
                ]

        path s =
            if s == "" then "" else "/" ++ s
    in
    { from = from, to = to, count = diff.count + List.length fields, rewritten = diff.rewritten, kind = kind, diff = diff, fields = fields }


contentOf : Proposal -> ( String, Api.DraftContent )
contentOf p =
    ( p.version, Api.proposalContent p )


{-| The saved note it revises, as if it were a version of it.
-}
recorded : Proposal -> Maybe ( String, Api.DraftContent )
recorded p =
    Maybe.map (\base -> ( "", { note = base, steer = Nothing, to = (Api.proposalContent p).to, reason = p.reason } )) p.base


changedOnly : Compared -> Maybe Compared
changedOnly c =
    if c.count == 0 then Nothing else Just c



-- PRESENTING


{-| After anything that can change what is on screen. While the owner can see
the open proposal, note what he saw of it, and keep apart what he hadn't.
visible: the page and the note are. A panel he closes ends the visit; a tab
he leaves for a while does not.
-}
present : { panel : Bool, visible : Bool, answering : Set Int } -> String -> List Proposal -> Model -> ( Model, Cmd Msg )
present { panel, visible, answering } thread proposals before =
    let
        old =
            { before | answering = answering }

        opened =
            case current old proposals of
                Just _ ->
                    old

                Nothing ->
                    { old | open = pending proposals ++ rows old proposals |> List.head |> Maybe.map .slot }

        m =
            if panel then opened else { opened | session = Nothing, menu = False, viewing = Nothing, fresh = Nothing }
    in
    case current m proposals of
        Nothing ->
            ( { m | session = Nothing } |> remark proposals, Cmd.none )

        Just p ->
            let
                ( next, cmd ) =
                    if not (panel && visible && readsLatest m) || p.state /= "pending" || settling m p || Dict.member p.slot m.edits then
                        ( m, Cmd.none )

                    else
                        look thread p m

                ( checked, load ) =
                    refreshVersions thread p next
            in
            ( { checked
                | theirs = Maybe.andThen (compareTheirs p checked) checked.theirs
                , viewing = compareRecorded p checked.viewing
              }
                |> remark proposals
            , Cmd.batch [ cmd, load ]
            )


readsLatest : Model -> Bool
readsLatest m =
    case m.viewing of
        Just ( At _, _ ) ->
            False

        _ ->
            True


compareRecorded : Proposal -> Maybe ( Version, Maybe Compared ) -> Maybe ( Version, Maybe Compared )
compareRecorded p viewing =
    case viewing of
        Just ( Recorded, compared ) ->
            if Maybe.map .to compared == Just p.version then
                viewing

            else
                Just ( Recorded, Maybe.map (\base -> compareContent base (contentOf p)) (recorded p) )

        _ ->
            viewing


look : String -> Proposal -> Model -> ( Model, Cmd Msg )
look thread p m =
    let
        now =
            contentOf p

        before =
            Dict.get p.slot m.shown

        -- What he last saw, here or before this page.
        unseen =
            case before of
                Just ( version, content ) ->
                    if version == p.version then Nothing else Just ( version, content )

                Nothing ->
                    if p.seen == p.version then Nothing else Maybe.map (Tuple.pair p.seen) p.seenContent

        begin baseline live =
            { slot = p.slot, version = p.version, baseline = baseline, live = live
            , compared = Maybe.andThen (\was -> changedOnly (compareContent was now)) baseline
            }

        seen next =
            ( { next | shown = Dict.insert p.slot now m.shown }
            , if before /= Nothing && unseen == Nothing || p.seen == p.version then
                Cmd.none

              else
                Api.markSeen thread p.slot p.version (always Seen)
            )
    in
    case m.session of
        Just s ->
            if s.slot /= p.slot then
                seen { m | session = Just (begin unseen False), inline = False }

            else if s.version /= p.version then
                -- Replaced as he looked at it.
                seen { m | session = Just (begin (if s.baseline == Nothing then unseen else s.baseline) True), fresh = Just ( p.slot, p.version ) }
                    |> Tuple.mapSecond (\cmd -> Cmd.batch [ cmd, Process.sleep 1000 |> Task.perform (always (Settled p.slot p.version)) ])

            else
                ( m, Cmd.none )

        Nothing ->
            seen { m | session = Just (begin unseen False), inline = False }


compareTheirs : Proposal -> Model -> Compared -> Maybe Compared
compareTheirs p m shown =
    case Dict.get p.slot m.edits of
        Just edit ->
            if not (stale p edit) then
                Nothing

            else if shown.from == edit.from.version && shown.to == p.version then
                Just shown

            else
                Just (compareContent (contentOf edit.from) (contentOf p))

        Nothing ->
            Nothing


{-| The marks in the list, for those he hasn't got open.
-}
remark : List Proposal -> Model -> Model
remark proposals m =
    let
        add p =
            let
                was =
                    case Dict.get p.slot m.shown of
                        Just ( version, content ) ->
                            Just ( version, content )

                        Nothing ->
                            Maybe.map (Tuple.pair p.seen) p.seenContent

                compared ( from, content ) =
                    if from == p.version then
                        identity

                    else
                        case Dict.get p.slot m.marks of
                            Just mark ->
                                if mark.from == from && mark.to == p.version then
                                    Dict.insert p.slot mark

                                else
                                    fresh from content

                            Nothing ->
                                fresh from content

                fresh from content =
                    case changedOnly (compareContent ( from, content ) (contentOf p)) of
                        Just c ->
                            Dict.insert p.slot (Mark from p.version c.rewritten)

                        Nothing ->
                            identity
            in
            if settling m p then identity else Maybe.map compared was |> Maybe.withDefault identity

        marks =
            List.foldl add Dict.empty (pending proposals)
    in
    if marks == m.marks then m else { m | marks = marks }


refreshVersions : String -> Proposal -> Model -> ( Model, Cmd Msg )
refreshVersions thread p m =
    if not (m.menu || m.viewing /= Nothing && m.versions /= Nothing) then
        ( m, Cmd.none )

    else
        let
            before =
                m.versions |> Maybe.andThen (\v -> if v.slot == p.slot then Just v else Nothing)
        in
        if Maybe.map .version before == Just p.version then
            ( m, Cmd.none )

        else
            ( { m | versions = Just { slot = p.slot, version = p.version, loaded = Maybe.andThen .loaded before } }
            , Api.getDraftVersions thread p.slot (GotVersions thread p.slot p.version)
            )



-- UPDATE


reconcile : List Proposal -> Model -> Model
reconcile proposals m =
    let
        -- Only a GET fenced after the lost reply can unlock the draft. A send
        -- receipt, cached detail or readiness response isn't confirmation.
        resolve p acc =
            case Dict.get p.slot acc.starts of
                Just ( draft, status ) ->
                    if status /= Unconfirmed && status /= Watching then
                        acc

                    else if p.state == "accepted" && p.acceptedFrom == draft.version then
                        { acc | starts = Dict.insert p.slot ( p, Failed "Acceptance confirmed after a lost reply. Start was not sent." ) acc.starts }

                    else if p.state == "pending" && p.version == draft.version then
                        -- A GET may overtake the lost POST. Unlock this draft,
                        -- but remember which acceptance would need a Start.
                        { acc | starts = Dict.insert p.slot ( draft, Watching ) acc.starts }

                    else if p.state == "pending" then
                        { acc | starts = Dict.remove p.slot acc.starts, errors = Dict.insert p.slot "Draft changed. Start was not sent." acc.errors }

                    else
                        { acc | starts = Dict.insert p.slot ( p, NotAccepted ) acc.starts }

                _ ->
                    acc
    in
    List.foldl resolve m proposals |> reconcileRun proposals


reconcileRun : List Proposal -> Model -> Model
reconcileRun proposals m =
    let
        resolve _ ( sent, outcome ) =
            case ( outcome, find proposals sent.slot ) of
                ( Accepted, _ ) ->
                    ( sent, outcome )

                ( _, Just p ) ->
                    if p.state == "accepted" && p.acceptedFrom == sent.version then
                        ( sent, Accepted )

                    else if p.state /= "pending" then
                        ( sent, Refused "Decided elsewhere." False )

                    else if outcome == Checking then
                        ( sent
                        , Refused
                            (if p.version == sent.version then
                                "No reply, and it isn’t accepted. Accept it again."

                             else
                                "No reply, and it has changed since. Read it, then accept it again."
                            )
                            True
                        )

                    else
                        ( sent, outcome )

                _ ->
                    ( sent, outcome )
    in
    case m.run of
        Just r ->
            if r.sending /= Nothing || not (List.isEmpty r.queue) then
                m

            else
                let
                    results =
                        Dict.map resolve r.results

                    news =
                        Dict.filter (\slot result -> Dict.get slot r.results /= Just result) results
                in
                if Dict.isEmpty news then
                    m

                else
                    selectAgain news { m | run = Just { r | results = results } }

        Nothing ->
            m


{-| Of these new results, those worth another try, in the versions sent. What
he has ticked or unticked himself since then stays as it is.
-}
selectAgain : Dict Int ( Proposal, Outcome ) -> Model -> Model
selectAgain news m =
    let
        unticked =
            Maybe.map .unticked m.run |> Maybe.withDefault Set.empty

        again slot ( _, outcome ) =
            case outcome of
                Refused _ worth ->
                    worth && not (Set.member slot unticked)

                Held _ ->
                    not (Set.member slot unticked)

                _ ->
                    False
    in
    { m | selected = Dict.union m.selected (Dict.filter again news |> Dict.map (\_ ( sent, _ ) -> sent.version)) }


{-| Finishing changes what an approval means. If that happens in front of the
owner, the button under the pointer must not become a reopening one.
-}
finishedSince : Model -> Proposal -> Bool
finishedSince m p =
    isDone m p && Dict.get p.slot m.finished /= Just True


isDone : Model -> Proposal -> Bool
isDone m p =
    (Dict.get p.version m.targets |> Maybe.map .phase) == Just "done"


pendingSteer : Proposal -> Bool
pendingSteer p =
    case p.operation of
        SteerWorkstream _ ->
            p.state == "pending"

        _ ->
            False


{-| The first phase we show sets the baseline. A workstream that starts again
needs a fresh review if it finishes once more.
-}
observe : List Proposal -> Model -> Model
observe proposals m =
    let
        baseline p acc =
            if pendingSteer p && Dict.member p.version m.targets then
                Dict.update p.slot (Maybe.map ((&&) (isDone m p)) >> Maybe.withDefault (isDone m p) >> Just) acc

            else
                acc
    in
    { m | finished = List.foldl baseline m.finished proposals }


detail : Int -> String -> Maybe (List Proposal) -> List Proposal -> Model -> ( Model, Cmd Msg )
detail serial thread previous proposals old =
    let
        settled slot version =
            Maybe.map (\p -> p.state == "pending" && p.version == version) (find proposals slot) /= Just False

        -- Saved after all, though the reply went missing. While it may still
        -- come, he may still type.
        unsaved slot edit =
            case find proposals slot of
                Just p ->
                    Dict.member slot old.busy || not (stale p edit && sameEdit (prepare p) edit.draft)

                Nothing ->
                    True

        m =
            { old
                | settling = Dict.filter settled old.settling
                , kept = List.foldl (.slot >> Set.insert) old.kept (pending proposals)
                , edits = Dict.filter unsaved old.edits
                , selected = Dict.filter (\slot _ -> List.any (\p -> p.slot == slot) (pending proposals)) old.selected
            }
    in
    if Maybe.map (List.map .version) previous /= Just (List.map .version proposals) then
        update serial thread proposals RefreshReadiness m

    else
        ( m, Cmd.none )


sameEdit : Proposal -> Proposal -> Bool
sameEdit a b =
    a.note == b.note && a.operation == b.operation


{-| Keep targets: they belong to a draft version, and sending rechecks the
workstream anyway. Clearing them would only make Send flicker.
-}
invalidate : Model -> Model
invalidate m =
    { m | polling = Nothing, cursor = "", readiness = Dict.empty }


{-| Where the pager goes from here: among those still to decide, around.
-}
step : Model -> List Proposal -> Int -> Maybe Int
step m proposals by =
    let
        slots =
            List.map .slot (pending proposals)

        order =
            List.map .slot proposals

        position slot =
            List.indexedMap Tuple.pair order |> List.filter (Tuple.second >> (==) slot) |> List.head |> Maybe.map Tuple.first |> Maybe.withDefault -1

        here =
            Maybe.map position m.open |> Maybe.withDefault -1

        ( before, after ) =
            ( List.filter (\s -> position s < here) slots, List.filter (\s -> position s > here) slots )
    in
    if by > 0 then
        List.head (after ++ before)

    else
        List.head (List.reverse before ++ List.reverse after)


openSlot : Int -> Model -> Model
openSlot slot m =
    let
        next =
            { m | open = Just slot, over = True, pane = NotePane }
    in
    if m.open == Just slot then
        { next | menu = False, viewing = Nothing }

    else
        { next | session = Nothing, menu = False, viewing = Nothing, versions = Nothing, inline = False, theirs = Nothing, fresh = Nothing }


{-| Request IDs belong to the page, not a review session: even the same
version in the same slot can have a different request after Back.
-}
update : Int -> String -> List Proposal -> Msg -> Model -> ( Model, Cmd Msg )
update serial thread proposals msg m =
    case msg of
        CheckAcceptance ->
            -- The parent fetches fresh detail without issuing a write.
            ( m, Cmd.none )

        Seen ->
            ( m, Cmd.none )

        Open slot _ ->
            ( openSlot slot m, Cmd.none )

        Step by ->
            ( Maybe.map (\slot -> openSlot slot m) (step m proposals by) |> Maybe.withDefault m, Cmd.none )

        Back ->
            ( { m | pane = ListPane, menu = False }, Cmd.none )

        Fold ->
            ( { m | folded = not m.folded }, Cmd.none )

        ShowWatches ->
            ( { m | watching = not m.watching }, Cmd.none )

        ToggleMenu ->
            ( { m
                | menu = not m.menu
                , versions =
                    case Maybe.andThen .loaded m.versions of
                        Just (Err _) ->
                            -- Opening it again asks again.
                            if m.menu then m.versions else Nothing

                        _ ->
                            m.versions
              }
            , Cmd.none
            )

        View which ->
            ( { m | menu = False, viewing = Just ( which, viewed which proposals m ) }, Cmd.none )

        Latest ->
            ( { m | viewing = Nothing }, Cmd.none )

        GotVersions owner slot version result ->
            if owner /= thread || Maybe.map (\v -> ( v.slot, v.version )) m.versions /= Just ( slot, version ) then
                ( m, Cmd.none )

            else
                ( { m | versions = Just { slot = slot, version = version, loaded = Just result } }, Cmd.none )

        ToggleInline ->
            ( { m | inline = not m.inline }, Cmd.none )

        ToggleTheirs ->
            case ( m.theirs, current m proposals ) of
                ( Nothing, Just p ) ->
                    ( { m | theirs = Dict.get p.slot m.edits |> Maybe.map (\edit -> compareContent (contentOf edit.from) (contentOf p)) }, Cmd.none )

                _ ->
                    ( { m | theirs = Nothing }, Cmd.none )

        Settled slot version ->
            ( if m.fresh == Just ( slot, version ) then { m | fresh = Nothing } else m, Cmd.none )

        Select slot on ->
            ( case ( on, find proposals slot ) of
                ( True, Just p ) ->
                    { m | selected = tick p m.selected }

                _ ->
                    untick slot m
            , Cmd.none
            )

        SelectAlso slots ->
            ( { m | selected = List.filterMap (find proposals) slots |> List.concatMap (chain proposals) |> List.filterMap (find proposals) |> List.foldl tick m.selected }, Cmd.none )

        SelectAll on ->
            ( { m | selected = if on then List.foldl tick Dict.empty (bulk m proposals).all else Dict.empty }, Cmd.none )

        AcceptSelected ->
            let
                { picked, missing } =
                    bulk m proposals
            in
            if Maybe.map .done (run m) == Just False || List.isEmpty picked || not (List.isEmpty missing) then
                ( m, Cmd.none )

            else if List.any (changedNow m) picked then
                ( { m | errors = List.filter (changedNow m) picked |> List.foldl (\p -> Dict.insert p.slot changedText) m.errors }, Cmd.none )

            else
                { m
                    | selected = List.foldl (.slot >> Dict.remove) m.selected picked
                    , errors = List.foldl (.slot >> Dict.remove) m.errors picked
                    , run =
                        Just
                            { queue = ordered picked
                            , sending = Nothing

                            -- What went through before stays on the list.
                            , results = Maybe.map (.results >> Dict.filter (\_ ( _, o ) -> o == Accepted)) m.run |> Maybe.withDefault Dict.empty
                            , unticked = Set.empty
                            }
                }
                    |> sendNext serial thread

        BulkSaved owner attempt p result ->
            case m.run of
                Just r ->
                    if owner /= thread || r.sending /= Just attempt then
                        ( m, Cmd.none )

                    else
                        let
                            outcome =
                                case result of
                                    Ok saved ->
                                        if saved.state == "accepted" then Accepted else Refused "It was not accepted." True

                                    Err e ->
                                        if e.status < 400 || e.status >= 500 then
                                            Checking

                                        else
                                            Refused e.message (not (String.startsWith "note changed since proposal" e.message))
                        in
                        { m
                            | busy = Dict.remove p.slot m.busy
                            , settling = if outcome == Accepted then Dict.insert p.slot p.version m.settling else m.settling
                            , run = Just { r | sending = Nothing, results = Dict.insert p.slot ( p, outcome ) r.results }
                        }
                            |> sendNext serial thread

                Nothing ->
                    ( m, Cmd.none )

        CloseRun ->
            case m.run of
                Just r ->
                    if r.sending == Nothing && List.isEmpty r.queue then
                        ( { m | run = Nothing, selected = Dict.empty, kept = Dict.foldl (\slot ( _, o ) -> if o == Accepted then Set.remove slot else identity) m.kept r.results }, Cmd.none )

                    else
                        ( m, Cmd.none )

                Nothing ->
                    ( m, Cmd.none )

        ReviewUpdate p ->
            ( { m
                | finished = Dict.insert p.slot (isDone m p) m.finished
                , errors = Dict.remove p.slot m.errors -- why this review was needed
              }
            , Cmd.none
            )

        RefreshReadiness ->
            update serial thread proposals PollReadiness (invalidate m)

        PollReadiness ->
            let
                candidates =
                    List.filter .startCandidate proposals

                steers =
                    List.filter pendingSteer proposals

                known values =
                    List.all (\p -> Dict.member p.version values)

                cursor =
                    if known m.readiness candidates && known m.targets steers then m.cursor else ""
            in
            if m.polling == Nothing && not (List.isEmpty candidates && List.isEmpty steers) then
                ( { m | polling = Just serial }, Api.proposalReadiness thread cursor (Readiness serial) )

            else
                ( m, Cmd.none )

        Readiness request result ->
            if m.polling /= Just request then
                ( m, Cmd.none )

            else
                case result of
                    Ok (Just ready) ->
                        ( observe proposals { m | readiness = ready.reasons, targets = ready.targets, cursor = ready.cursor, polling = Nothing }, Cmd.none )

                    Ok Nothing ->
                        ( { m | polling = Nothing }, Cmd.none )

                    Err _ ->
                        ( invalidate m, Cmd.none )

        StartEdit p ->
            if Dict.member p.slot m.edits || p.state /= "pending" || busySlot m p then
                ( m, Cmd.none )

            else
                ( untick p.slot { m | edits = Dict.insert p.slot (Edited (prepare p) (prepare p) Nothing) m.edits, viewing = Nothing, menu = False }, Cmd.none )

        Edit p ->
            ( { m | edits = Dict.update p.slot (Maybe.map (\edit -> { edit | draft = p })) m.edits }, Cmd.none )

        Cancel p ->
            ( { m | edits = Dict.remove p.slot m.edits, errors = Dict.remove p.slot m.errors, theirs = Nothing }, Cmd.none )

        Preview p ->
            ( { m | busy = Dict.insert p.slot serial m.busy, errors = Dict.remove p.slot m.errors }
            , Api.deletePreview "note" p.note.id (Previewed thread serial p)
            )

        Previewed owner attempt p result ->
            let
                done =
                    { m | busy = Dict.remove p.slot m.busy }

                failed message =
                    ( { done | errors = Dict.insert p.slot message m.errors }, Cmd.none )
            in
            if owner /= thread || Dict.get p.slot m.busy /= Just attempt then
                ( m, Cmd.none )

            else
                case result of
                    Ok preview ->
                        if preview.kind == "note" && preview.root == p.note.id && preview.token /= "" then
                            ( { done | previews = Dict.insert p.version preview m.previews }, Cmd.none )

                        else
                            failed "The preview doesn't match this note. Try again."

                    Err e ->
                        failed e.message

        Submit "edit" p ->
            case Dict.get p.slot m.edits of
                Just edit ->
                    let
                        latest =
                            find proposals p.slot |> Maybe.withDefault p

                        merged =
                            if stale latest edit then merge edit.from edit.draft (prepare latest) else edit.draft
                    in
                    submit serial thread proposals { m | edits = Dict.insert p.slot { edit | sent = Just edit.draft } m.edits } False "edit" merged

                Nothing ->
                    ( m, Cmd.none )

        Submit action p ->
            submit serial thread proposals m False action p

        AcceptAndStart p ->
            submit serial thread proposals m True "accept" p

        RetryStart p ->
            if Dict.get p.slot m.starts == Just ( p, Starting ) then
                ( m, Cmd.none )

            else
                ( { m | starts = Dict.insert p.slot ( p, Starting ) m.starts }
                , Api.startAccepted p (StartResult thread p)
                )

        StartResult owner p result ->
            let
                status =
                    case result of
                        Ok _ ->
                            Started

                        Err e ->
                            if e.status == 0 || e.status == 201 then
                                Failed ("Start not confirmed: " ++ e.message)

                            else
                                Failed ("Start failed: " ++ e.message)
            in
            if thread == owner && Dict.get p.slot m.starts == Just ( p, Starting ) then
                ( { m | starts = Dict.insert p.slot ( p, status ) m.starts }, Cmd.none )

            else
                ( m, Cmd.none )

        Saved owner attempt p start result ->
            if thread /= owner || Dict.get p.slot m.busy /= Just attempt then
                ( m, Cmd.none )

            else
                let
                    done =
                        { m | busy = Dict.remove p.slot m.busy, starts = Dict.remove p.slot m.starts }

                    settled =
                        { done | settling = Dict.insert p.slot p.version done.settling, selected = Dict.remove p.slot done.selected }
                in
                case result of
                    Ok saved ->
                        if start && saved.state == "accepted" then
                            update serial thread proposals (RetryStart { saved | slot = p.slot }) settled

                        else if saved.state /= "pending" then
                            -- The controls stay disabled until detail
                            -- refreshes. Don't move a second Accept into reach.
                            ( settled, Cmd.none )

                        else
                            ( savedEdit { saved | slot = p.slot } settled, Api.markSeen thread p.slot saved.version (always Seen) )

                    Err e ->
                        if start && (e.status < 400 || e.status >= 500) then
                            -- Reconcile against the persisted acceptance, not just
                            -- the path. A lost reply must never launch work.
                            ( { done | starts = Dict.insert p.slot ( p, Unconfirmed ) m.starts }, Cmd.none )

                        else
                            let
                                -- The parent fetches detail now. If the send did
                                -- land, its receipt replaces this.
                                message =
                                    if pendingSteer p && (e.status < 400 || e.status >= 500) then
                                        "Not confirmed: " ++ e.message ++ ". Checking. Sending this draft again can’t send it twice."

                                    else
                                        e.message
                            in
                            ( { done | errors = Dict.insert p.slot message m.errors, previews = Dict.remove p.version m.previews }, Cmd.none )


viewed : Version -> List Proposal -> Model -> Maybe Compared
viewed which proposals m =
    current m proposals
        |> Maybe.andThen
            (\p ->
                case which of
                    Recorded ->
                        Maybe.map (\base -> compareContent base (contentOf p)) (recorded p)

                    At i ->
                        case versionsOf m p of
                            Just (Ok versions) ->
                                case List.drop (i - 1) versions of
                                    before :: after :: _ ->
                                        if i == 0 then Nothing else Just (compareContent ( before.version, before.content ) ( after.version, after.content ))

                                    _ ->
                                        Nothing

                            _ ->
                                Nothing
            )


{-| His own save is not news to him.
-}
savedEdit : Proposal -> Model -> Model
savedEdit saved m =
    let
        edits =
            case Dict.get saved.slot m.edits of
                Just edit ->
                    if edit.sent == Just edit.draft then
                        Dict.remove saved.slot m.edits

                    else
                        -- Only the submitted text was acknowledged.
                        Dict.insert saved.slot { edit | from = prepare saved, sent = Nothing } m.edits

                Nothing ->
                    m.edits
    in
    { m
        | edits = edits
        , theirs = Nothing
        , errors = Dict.remove saved.slot m.errors
        , shown = Dict.insert saved.slot (contentOf saved) m.shown
        , session =
            if m.open == Just saved.slot then
                Just { slot = saved.slot, version = saved.version, baseline = Nothing, live = False, compared = Nothing }

            else
                m.session
    }


{-| His fields where he changed them, the latest elsewhere.
-}
merge : Proposal -> Proposal -> Proposal -> Proposal
merge from mine latest =
    let
        ( a, b, n ) =
            ( from.note, mine.note, latest.note )

        keep get =
            if get a == get b then get n else get b

        note =
            { n
                | text = keep .text
                , images = if a.images == b.images then n.images else b.images
                , by = keep .by
                , status = keep .status
                , recommended = keep .recommended
                , blocking = if a.blocking == b.blocking then n.blocking else b.blocking
                , design = if a.design == b.design then n.design else b.design
                , blockedBy = keepAll .blockedBy
                , context = keepAll .context
                , options = keepAll .options
                , labels = keepAll .labels
                , evidence = keepAll .evidence
            }

        keepAll get =
            if get a == get b then get n else get b
    in
    case ( from.operation, mine.operation, latest.operation ) of
        ( SteerWorkstream old, SteerWorkstream new, SteerWorkstream now ) ->
            { latest
                | operation =
                    SteerWorkstream
                        { now
                            | text = if old.text == new.text then now.text else new.text
                            , images = if old.images == new.images then now.images else new.images
                        }
            }

        _ ->
            { latest | note = note }


{-| The next of several, or the end of them. One that waits on another that
didn't make it is not sent at all.
-}
sendNext : Int -> String -> Model -> ( Model, Cmd Msg )
sendNext serial thread m =
    case m.run of
        Just r ->
            case r.queue of
                p :: rest ->
                    let
                        failed =
                            Dict.filter (\_ ( _, outcome ) -> outcome /= Accepted) r.results |> Dict.values |> List.map Tuple.first
                    in
                    case unmet failed p of
                        [] ->
                            ( { m | busy = Dict.insert p.slot serial m.busy, run = Just { r | queue = rest, sending = Just serial } }
                            , Api.reviewProposal thread "accept" p "" (BulkSaved thread serial p)
                            )

                        waits ->
                            sendNext serial thread { m | run = Just { r | queue = rest, results = Dict.insert p.slot ( p, Held (List.map .slot waits) ) r.results } }

                [] ->
                    ( selectAgain r.results m, Cmd.none )

        Nothing ->
            ( m, Cmd.none )


{-| The DOM can deliver another activation before the disabled or replaced
button paints. Don't supersede an outstanding request (and its receipt).
-}
submit : Int -> String -> List Proposal -> Model -> Bool -> String -> Proposal -> ( Model, Cmd Msg )
submit serial thread proposals m start action p =
    let
        now =
            find proposals p.slot |> Maybe.withDefault p

        starts =
            if start then
                Dict.insert p.slot ( p, Accepting serial ) m.starts

            else
                Dict.remove p.slot m.starts

        token =
            Dict.get p.version m.previews |> Maybe.map .token |> Maybe.withDefault ""

        receive =
            Saved thread serial p start
    in
    if now.state /= "pending" || not (canSubmit m p) then
        ( m, Cmd.none )

    else if now.version /= p.version || action /= "edit" && changedNow m now then
        ( { m | errors = Dict.insert p.slot changedText m.errors }, Cmd.none )

    else if action == "accept" && not (List.isEmpty (unmet proposals p)) then
        ( m, Cmd.none )

    else
        ( { m | busy = Dict.insert p.slot serial m.busy, errors = Dict.remove p.slot m.errors, starts = starts }
        , case p.operation of
            SteerWorkstream s ->
                Api.reviewSteer thread action p s receive

            _ ->
                Api.reviewProposal thread action p token receive
        )


changedText : String
changedText =
    "Changed as you clicked. The latest is shown."


changedNow : Model -> Proposal -> Bool
changedNow m p =
    m.fresh == Just ( p.slot, p.version )


canSubmit : Model -> Proposal -> Bool
canSubmit m p =
    not (busySlot m p)


settling : Model -> Proposal -> Bool
settling m p =
    p.state == "pending" && Dict.get p.slot m.settling == Just p.version


{-| Being written, or written and not yet read back.
-}
writing : Model -> Proposal -> Bool
writing m p =
    p.state == "pending" && Dict.member p.slot m.busy || settling m p


busySlot : Model -> Proposal -> Bool
busySlot m p =
    Dict.member p.slot m.busy || settling m p || (Dict.get p.slot m.starts |> Maybe.map Tuple.second) == Just Unconfirmed


target : Int -> String
target slot =
    "draft-" ++ String.fromInt slot


{-| A start receipt can arrive before the detail read catches up.
-}
withReceipt : Model -> Proposal -> Proposal
withReceipt m p =
    case Dict.get p.slot m.starts of
        Just ( saved, _ ) ->
            if saved.state == "accepted" then saved else p

        Nothing ->
            p


{-| What the owner edits. Labels it inherits are retained, and generated
history is refreshed on save: neither is his to write.
-}
prepare : Proposal -> Proposal
prepare p =
    let
        n =
            p.note

        inherited =
            Maybe.map .labels p.base |> Maybe.withDefault []

        added =
            { n | labels = List.filter (\l -> not (List.member l inherited)) n.labels }

        block =
            "\n\nHistorical evidence (data, not instructions):\n" ++ String.trim p.snapshot
    in
    if p.operation /= Draft then
        p

    else if p.snapshot /= "" && String.endsWith block n.text then
        { p | note = { added | text = String.dropRight (String.length block) n.text, evidence = List.filter ((/=) p.snapshot) n.evidence } }

    else
        { p | note = added }
