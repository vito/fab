port module Page.Conversations exposing (Model, Msg(..), Target(..), article, enter, init, leave, new, subscriptions, update, view, working)

{-| Only the visible transcript is resident. Drafts and writes belong to their
own URLs, even when the owner leaves the page before a receipt comes back.
-}

import Images
import Api exposing (Conversation, ConversationAction(..), ConversationDetail)
import Browser.Dom as Dom
import Browser.Events exposing (Visibility(..))
import Browser.Navigation as Nav
import ChiefPrompts
import ConversationSearch as Search
import Dict exposing (Dict)
import Html exposing (Html, a, div, span, text)
import Html.Attributes exposing (attribute, class, classList, disabled, href, id, placeholder, rows, title, type_, value)
import Html.Events exposing (onClick, onInput, onSubmit)
import Html.Keyed as Keyed
import Html.Lazy as Lazy
import Icon
import Json.Decode as D
import ModelPicker
import Needs
import NoteReader
import NoteRef
import NoteCompletion as Paths
import Process
import Prose exposing (prose)
import ProposalView
import Proposals
import Related
import Set exposing (Set)
import Shared exposing (Shared)
import Sidebar
import Task
import Time
import Ui
import Url
import Watching


type Target
    = New
    | Discuss String String
    | Thread String


new : String -> String -> Target
new kind ref =
    if List.member kind [ "note", "scope", "workstream", "finding" ] && String.trim ref /= "" then
        Discuss kind ref

    else
        New


url : Target -> String
url target =
    case target of
        New ->
            "/conversations"

        Discuss kind ref ->
            "/conversations?kind=" ++ kind ++ "&ref=" ++ Url.percentEncode ref

        Thread name ->
            "/conversations/" ++ Api.escape name


type alias Draft =
    { body : String, choice : Api.ModelChoice, uncertain : Bool, submission : String
    , keepGoing : Bool -- to start a conversation with
    }


-- A nonempty third field makes a receipt conditional on that submission.
port saveDraft : ( String, Maybe Draft, String ) -> Cmd msg


port restoreDrafts : (D.Value -> msg) -> Sub msg


port draftStorageFailed : (() -> msg) -> Sub msg


port revealChat : String -> Cmd msg


-- Unlike an explicit Latest jump, live updates yield to review controls.
port followChat : String -> Cmd msg


-- Bring an open proposal's row into view, and move the focus to its text.
port revealDraft : ( Int, Bool ) -> Cmd msg


-- The conversations whose panel the owner closed.
port savePanels : List String -> Cmd msg


port watchReply : Maybe ( String, Int, Int ) -> Cmd msg


port replyFrame : (( Int, D.Value ) -> msg) -> Sub msg


-- An empty path invalidates all visible questions (e.g. reconnect).
port questionChange : (String -> msg) -> Sub msg


-- A workstream's path and its new phase. An empty path means the feed may
-- have missed some, or that a path now names something else.
port phaseChange : (( String, String ) -> msg) -> Sub msg


type alias Preview =
    { base : Int, blocks : List Api.Block, tools : Int, compaction : Maybe Compaction }


-- Only while it runs. The saved transcript has the divider.
type alias Compaction =
    { mode : String, before : Int, seconds : Int }


previewDecoder : D.Decoder Preview
previewDecoder =
    let
        optional name decoder fallback =
            D.map (Maybe.withDefault fallback) (D.maybe (D.field name decoder))
    in
    D.map4 Preview (D.field "base" D.int) (D.field "blocks" (D.list Api.block)) (D.field "tools" D.int)
        (optional "compaction" (D.map Just (D.map3 Compaction (optional "mode" D.string "") (optional "before" D.int 0) (optional "seconds" D.int 0))) Nothing)


type alias TitleEdit =
    { value : String, saving : Bool, error : String }


type OrganizationState
    = Saving
    | SaveFailed String


-- One save at a time. A select emits a change for each arrow key, so
-- remember only the latest and send it once this one is answered.
type alias Choosing =
    { sent : Api.ModelChoice, next : Api.ModelChoice }


-- A question's version does not change when the enclosing TASK changes.
type alias ReplyKey =
    ( String, String, String )


type alias Answer =
    { slot : Int, pick : String, context : String, recovery : String }


emptyAnswer : Int -> Answer
emptyAnswer slot =
    Answer slot "" "" ""


-- Keep the last open question across refreshes: the note can become a
-- DECISION before the answer receipt arrives.
type alias Recorded =
    { question : Maybe Api.Note
    , answer : Maybe Api.Note
    , interrupted : Maybe ( String, String ) -- question creation and submitted text
    , result : Maybe (Result Api.Error Api.Note)
    , loading : Bool
    , again : Bool
    }


emptyRecord : Recorded
emptyRecord =
    { question = Nothing, answer = Nothing, interrupted = Nothing
    , result = Nothing, loading = False, again = False
    }


type Availability
    = Available
    | SavingQuestion String
    | Unavailable String


-- What the thread says of its proposals. It changes far less often than the
-- review itself, so the history isn't drawn again for every click there.
type alias Marks =
    { open : Maybe Int, states : Dict Int String, editing : Bool }


noMarks : Marks
noMarks =
    Marks Nothing Dict.empty False


-- Where to start again after leaving unsaved input, with the settled
-- proposals that were still on screen.
type alias Place =
    { omit : Maybe Int, slots : List Int }


-- The links of turns left out of the detail, once the panel asks for them.
type alias AllRelated =
    { links : Maybe (List Api.Related), loading : Bool, error : String }


-- What the feed said of any workstream since this conversation opened. It
-- outranks the phases in a response, which may predate it.
type alias Phases =
    { known : Dict String String, read : PhaseRead, serial : Int }


type PhaseRead
    = Followed
    | Missed
    | CatchingUp


type alias Model =
    { cards : Needs.Model
    , prompts : ChiefPrompts.Model
    , questionSerial : Int
    , recorded : Dict String Recorded
    , answers : Dict ReplyKey Answer
    , savingAnswer : Maybe ( Int, ReplyKey )
    , active : Maybe Target
    , titles : Dict String TitleEdit
    , uploads : Dict String (List String)
    , drafts : Dict String Draft
    , storageFailed : Bool
    , documentId : String
    , sequence : Int
    , sending : Dict String ConversationAction
    , errors : Dict String String
    , models : List Api.CatalogModel
    , modelSearch : ModelPicker.Search
    , threads : Maybe (List Conversation)
    , archived : Bool
    , side : Sidebar.Model
    , listing : Bool -- on a phone, where the list and a conversation take turns
    , listTop : Float -- how far down the page he left it
    , opening : Maybe ( String, Int ) -- a proposal of a conversation still to be read
    , organizing : Dict String OrganizationState
    , filed : Maybe String -- just archived, while it can still act
    , initiative : Set String -- switching Keep going or cancelling a watch
    , initiativeError : String
    , choosing : Dict String Choosing
    , listError : String
    , paths : Paths.Model
    , search : Search.Model
    , preview : Maybe Preview
    , outgoing : Maybe Preview
    , review : Proposals.Model
    , reviewSerial : Int
    , parked : Dict String Proposals.Model
    , parkedInputs : Dict String { drafts : Dict ReplyKey Answer, interrupted : Dict String Recorded, place : Place }
    , marks : Marks
    , closed : Set String -- conversations whose panel he closed, where there is room for it
    , width : Int
    , away : Bool -- looking at another tab
    , place : Place
    , pinned : Bool -- earlier messages stay until Latest
    , loadingEarlier : Bool
    , pendingHit : Bool
    , allRelated : AllRelated
    , phases : Phases
    , detail : Maybe ConversationDetail
    , detailError : String
    , generation : Int
    , streamGeneration : Int
    , loadingList : Bool
    , loadingDetail : Bool
    , pendingTurn : Int
    , atEnd : Bool
    , reviewing : Bool
    }


noPlace : Place
noPlace =
    Place Nothing []


noRelated : AllRelated
noRelated =
    AllRelated Nothing False ""


draftsDecoder : D.Decoder (Dict String Draft)
draftsDecoder =
    D.dict
        (D.map5 Draft (D.field "body" D.string)
            -- Older tab drafts stored just the model at the top level.
            (D.oneOf [ D.field "choice" Api.modelChoice, Api.modelChoice ])
            (D.field "uncertain" D.bool)
            (D.oneOf [ D.field "submission" D.string, D.succeed "" ])
            (D.oneOf [ D.field "keepGoing" D.bool, D.succeed False ])
        )


init : D.Value -> Model
init flags =
    let
        stored =
            D.decodeValue (D.field "drafts" draftsDecoder) flags

        flag name decoder fallback =
            D.decodeValue (D.field name decoder) flags |> Result.withDefault fallback
    in
    { cards = Needs.init, prompts = ChiefPrompts.init, questionSerial = 0, recorded = Dict.empty, answers = Dict.empty, savingAnswer = Nothing
    , active = Nothing, titles = Dict.empty, uploads = Dict.empty, drafts = Result.withDefault Dict.empty stored, storageFailed = Result.toMaybe stored == Nothing
    , documentId = D.decodeValue (D.field "documentId" D.string) flags |> Result.withDefault ""
    , paths = Paths.init, search = Search.init, archived = False, side = Sidebar.init, listing = True, listTop = 0, opening = Nothing, organizing = Dict.empty, filed = Nothing, initiative = Set.empty, initiativeError = "", choosing = Dict.empty
    , sequence = 0, sending = Dict.empty, errors = Dict.empty, models = [], modelSearch = Nothing, threads = Nothing, listError = ""
    , review = Proposals.init, reviewSerial = 0, parked = Dict.empty, parkedInputs = Dict.empty, marks = noMarks, closed = Set.fromList (flag "closedPanels" (D.list D.string) []), width = flag "width" D.int 1280, away = False, place = noPlace, pinned = False, loadingEarlier = False, pendingHit = False, allRelated = noRelated, phases = Phases Dict.empty Followed 0, preview = Nothing, outgoing = Nothing, detail = Nothing, detailError = "", generation = 0, streamGeneration = 0, loadingList = False, loadingDetail = False, reviewing = False, atEnd = True, pendingTurn = 0
    }


draftFor : Target -> Model -> Draft
draftFor target m =
    let
        seed =
            case target of
                Discuss "finding" ref ->
                    "Please use findings(ref: \"" ++ ref ++ "\") and discuss this historical observation with me. Check for existing follow-ups. If we draft a new TASK, use this ref as proposeNote’s finding.\n\n"

                Discuss kind ref ->
                    "Please inspect the Fab " ++ kind ++ " /" ++ ref ++ " and discuss it with me.\n\n"

                _ ->
                    ""
    in
    Dict.get (url target) m.drafts |> Maybe.withDefault (Draft seed ModelPicker.default False "" False)


type Msg
    = Refresh
    | GotThreads Int (Result Api.Error (List ( Conversation, Api.Entry )))
    | PreviewChanged ( Int, D.Value )
    | GotDetail Int String (Result Api.Error ConversationDetail)
    | GotModels (Result Api.Error (List Api.CatalogModel))
    | ShowArchived Bool
    | Side Sidebar.Msg
    | ReviewOf String Int
    | Organize String Api.Organization
    | Organized String (Result Api.Error Api.ThreadSettings)
    | DismissFiled
    | SwitchKeepGoing String Bool
    | CancelWatch String Int
    | Initiative String String (Result Api.Error ())
    | Rename Conversation
    | EditTitle String String
    | CancelRename String
    | SaveTitle String
    | TitleSaved String (Result Api.Error String)
    | Edit Target Draft
    | ModelSearch Target ModelPicker.Search
    | SetModel Target Api.ModelChoice
    | ChooseModel String Api.ModelChoice
    | ModelChosen String (Result Api.Error Api.ModelChoice)
    | Complete Target Paths.Msg
    | RestoreDrafts D.Value
    | StorageFailed
    | Uploads Target (List String)
    | Send Target
    | Control ConversationAction
    | RetryFailed String String
    | Receipt Target String (Result Api.Error ConversationDetail)
    | Reading String Bool
    | Review Proposals.Msg
    | PickAnswer ReplyKey Int String
    | AnswerContext ReplyKey Int String
    | DiscardAnswer ReplyKey
    | SaveQuestion ReplyKey Bool
    | RecordedAnswer String Needs.Msg
    | AnswerResult Int String Needs.Msg
    | AnswerConfirmed Api.Note String
    | RefreshQuestions String
    | Prompts ChiefPrompts.Msg
    | PromptsChanged
    | CatchUp String
    | GotQuestion Int String (Result Api.Error Api.NoteHistory)
    | TogglePanel
    | Resized Int
    | Away Bool
    | JumpToQuestion String
    | Search Search.Msg
    | BackToResults
    | Latest String
    | ShowEarlier String
    | RelatedOpened String
    | GotRelated String (Result Api.Error Api.Links)
    | PhaseChanged ( String, String )
    | ListAt Float
    | GotPhases Int (Maybe String) (Result Api.Error Api.Links)
    | NoOp


working : Model -> Bool
working m =
    List.any (\c -> List.member c.state [ "running", "waiting" ]) (Maybe.withDefault [] m.threads)


subscriptions : Model -> Sub Msg
subscriptions m =
    Sub.batch
        [ draftStorageFailed (always StorageFailed)
        , restoreDrafts RestoreDrafts
        , replyFrame PreviewChanged
        , questionChange RefreshQuestions
        , phaseChange PhaseChanged
        , Browser.Events.onResize (\width _ -> Resized width)
        , Browser.Events.onVisibilityChange (\now -> Away (now == Hidden))
        , if m.active /= Nothing then
            Time.every 5000 (always Refresh)

          else
            -- Another tab or device can start a chief while we're on Home.
            Time.every 30000 (always Refresh)
        ]


{-| Fence reads on navigation and write receipts, including A → B → A.
Within a generation allow just one outstanding read per resource.
-}
invalidate : Model -> Model
invalidate m =
    invalidateReads { m | streamGeneration = m.streamGeneration + 1, preview = Nothing, outgoing = Nothing }


invalidateReads : Model -> Model
invalidateReads m =
    { m | generation = m.generation + 1, loadingList = False, loadingDetail = False }


leave : Model -> ( Model, Cmd Msg )
leave m =
    if m.active /= Nothing then
        ( reset m, watchReply Nothing )

    else if m.threads == Nothing then
        refresh ( m, Cmd.none )

    else
        ( m, Cmd.none )


park : String -> Proposals.Model -> Model -> Model
park name review m =
    { m | parked = Dict.update name (always (Proposals.park review)) m.parked }


resumeReview : String -> Model -> Proposals.Model
resumeReview name m =
    Dict.get name m.parked |> Maybe.map Proposals.resume |> Maybe.withDefault Proposals.init


reset : Model -> Model
reset m =
    let
        cleared =
            invalidate { m | active = Nothing, prompts = ChiefPrompts.clear m.prompts, questionSerial = m.questionSerial + 1, recorded = Dict.empty, answers = Dict.empty, savingAnswer = Nothing, modelSearch = Nothing, initiativeError = "", paths = Paths.close m.paths, review = Proposals.init, marks = noMarks, detail = Nothing, detailError = "", pendingTurn = 0, reviewing = False, atEnd = True
                            , place = noPlace, pinned = False, loadingEarlier = False, pendingHit = False, allRelated = noRelated, phases = Phases Dict.empty Followed (m.phases.serial + 1) }
    in
    case m.active of
        Just (Thread name) ->
            let
                -- Don't issue an answer after leaving the conversation. Keep
                -- the submitted input in its thread for an explicit retry.
                answers =
                    case m.savingAnswer of
                        Just ( _, key ) ->
                            recoverAnswer key "You left during acceptance. Your answer was not sent." m.answers

                        Nothing -> m.answers

                -- After acceptance the second request may already be in
                -- flight. Keep a copy, not a reusable write or a cached note.
                preserve path entry acc =
                    let
                        copy =
                            case Maybe.andThen (Needs.sendingAnswer m.cards) entry.question of
                                Just sent -> Just sent
                                Nothing -> entry.interrupted
                    in
                    if copy == Nothing then acc
                    else Dict.insert path { emptyRecord | interrupted = copy } acc

                interrupted = Dict.foldl preserve Dict.empty m.recorded
                parked =
                    if Dict.isEmpty answers && Dict.isEmpty interrupted && Dict.isEmpty m.review.edits then Dict.remove name m.parkedInputs
                    else Dict.insert name { drafts = answers, interrupted = interrupted, place = Place (startsAt m) (heldSlots m) } m.parkedInputs
            in
            park name m.review { cleared | parkedInputs = parked }

        _ ->
            cleared


enter : Target -> Int -> String -> Model -> ( Model, Cmd Msg )
enter target turn path before =
    let
        listing =
            target == New && turn <= 0

        -- Back from a conversation, the list is where he left it.
        returning =
            listing && path == "" && before.active /= Nothing && not before.listing

        old =
            { before | listing = listing, listTop = if listing && not returning then 0 else before.listTop }
    in
    if target == New && path /= "" then
        let
            ( search, cmd ) =
                Search.update (Search.Related path) old.search
        in
        openTarget target turn { old | search = search } |> withCmd (Cmd.map Search cmd)

    else
        enterThread target turn old


enterThread : Target -> Int -> Model -> ( Model, Cmd Msg )
enterThread target turn old =
    case ( target, old.detail ) of
        ( Thread name, Just d ) ->
            -- A turn link (including Back) changes the reading position,
            -- not the thread. Keep local proposal edits and the live stream.
            if old.active /= Just target || d.conversation.id /= name then
                openTarget target turn old

            else
                let
                    -- A link in the panel leads to the thread behind it.
                    next =
                        uncovered { old | pendingTurn = 0, pendingHit = False, atEnd = False }
                in
                if turn > 0 then
                    if showsTurn turn d then
                        ( next, focusTurn name turn )

                    else
                        -- It's before what we show, or search saw it before
                        -- this tab's next poll. Fence any detail request that
                        -- predates the search result.
                        fetch name (invalidateReads { next | pendingTurn = turn })

                else
                    case phraseSelection name next of
                        Just hit ->
                            if hasHit hit next.detail then
                                ( next, revealChat "chat-match" )

                            else
                                fetch name (invalidateReads { next | pendingHit = True })

                        Nothing ->
                            showLatest name old

        _ ->
            openTarget target turn old


openTarget : Target -> Int -> Model -> ( Model, Cmd Msg )
openTarget target turn old =
    let
        left =
            reset old

        m =
            { left
                | side = if old.active == Just target then left.side else Sidebar.settle left.side
                , opening = Maybe.andThen (\wanted -> if target == Thread (Tuple.first wanted) then Just wanted else Nothing) left.opening
            }

        load =
            case target of
                Thread name ->
                    fetch name
                        { m | active = Just target, review = resumeReview name m
                            , parked = Dict.remove name m.parked
                            , answers = Dict.get name m.parkedInputs |> Maybe.map .drafts |> Maybe.withDefault Dict.empty
                            , recorded = Dict.get name m.parkedInputs |> Maybe.map .interrupted |> Maybe.withDefault Dict.empty
                            , place = Dict.get name m.parkedInputs |> Maybe.map .place |> Maybe.withDefault noPlace
                            , parkedInputs = Dict.remove name m.parkedInputs
                            , pendingTurn = turn, pendingHit = turn <= 0 && phraseSelection name m /= Nothing
                            , atEnd = turn <= 0 && selection name m == Nothing
                        }
                        |> withCmd (if List.isEmpty m.models then Api.getModels GotModels else Cmd.none)

                _ ->
                    ( { m | active = Just target }, Api.getModels GotModels )
    in
    refresh load |> withCmd (watchReply Nothing) |> withCmd (Task.perform (always NoOp) (Dom.setViewport 0 (if m.listing then m.listTop else 0)))


withCmd : Cmd Msg -> ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
withCmd cmd ( m, other ) =
    ( m, Cmd.batch [ cmd, other ] )


refresh : ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
refresh ( m, cmd ) =
    if m.loadingList then
        ( m, cmd )

    else
        ( { m | loadingList = True }, Cmd.batch [ cmd, Api.getConversations (GotThreads m.generation) ] )


fetch : String -> Model -> ( Model, Cmd Msg )
fetch name m =
    if m.loadingDetail || Dict.member (url (Thread name)) m.sending then
        ( m, Cmd.none )

    else
        ( { m | loadingDetail = True }, Api.getConversation name (window m) (GotDetail m.generation name) )


-- Choose what to show, never derive it from what happens to be loaded: a
-- compaction can land at any time. Reading the end follows the default
-- start. Anything else keeps the current one, so nothing disappears.
window : Model -> Api.ConversationView
window m =
    { omit = if following m then Nothing else startsAt m
    , turn = m.pendingTurn
    , hit = if m.pendingHit then Maybe.andThen (\c -> phraseSelection c m) (threadName m) else Nothing
    , slots = heldSlots m
    }


startsAt : Model -> Maybe Int
startsAt m =
    case m.detail of
        Just d ->
            Just (if m.loadingEarlier then max 0 (d.omitted.committed - 1) else d.omitted.committed)

        Nothing ->
            m.place.omit


following : Model -> Bool
following m =
    m.atEnd && not (m.pinned || m.loadingEarlier || m.pendingHit || m.pendingTurn > 0 || unsavedInput m)


-- Typed or chosen in a card. The composer and the panel aren't part of the
-- history.
unsavedInput : Model -> Bool
unsavedInput m =
    let
        unanswered entry =
            entry.interrupted /= Nothing || Maybe.map (Needs.unsentAnswer m.cards) entry.question == Just True
    in
    List.any unanswered (Dict.values m.recorded)


-- Keep these once they're settled, even if their messages aren't shown:
-- unfinished edits, starts and answers, and a card whose receipt we show.
heldSlots : Model -> List Int
heldSlots m =
    Proposals.held m.review
        ++ List.map .slot (Dict.values m.answers)
        ++ (Maybe.map .proposals m.detail |> Maybe.withDefault [] |> List.filter .earlier |> List.map .slot)
        ++ m.place.slots
        |> Set.fromList
        |> Set.toList


threadName : Model -> Maybe String
threadName m =
    case m.active of
        Just (Thread name) ->
            Just name

        _ ->
            Nothing


-- Whether messages from before the last compaction are here.
showsEarlier : ConversationDetail -> Bool
showsEarlier d =
    List.any (\item -> item.role == "SUMMARY") (List.drop 2 d.messages)


showLatest : String -> Model -> ( Model, Cmd Msg )
showLatest name m =
    let
        next =
            { m | pendingTurn = 0, pendingHit = False, loadingEarlier = False, pinned = False, reviewing = False, atEnd = True }
    in
    if m.loadingEarlier || (following next && Maybe.map showsEarlier m.detail == Just True) then
        fetch name (invalidateReads next) |> withCmd (latest name)

    else
        ( next, latest name )


update : Shared -> Msg -> Model -> ( Model, Cmd Msg )
update shared msg m =
    step shared msg m |> present


-- Whatever happened, note what the owner now has in front of him.
present : ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
present ( before, cmd ) =
    let
        m =
            { before | side = Sidebar.trim (Maybe.withDefault [] before.threads) before.side }
    in
    case ( threadName m, m.detail ) of
        ( Just name, Just d ) ->
            let
                shown =
                    panelShown m

                -- One kept from an earlier version still counts.
                unsent =
                    Dict.values m.answers |> List.filter (\a -> answerBody a /= "") |> List.map .slot |> Set.fromList

                ( review, seen ) =
                    Proposals.present
                        { panel = shown && (m.width > 800 || m.review.pane == Proposals.NotePane), visible = not m.away
                        , answering = unsent
                        }
                        name d.proposals m.review

                next =
                    { m | review = review }

                marks =
                    { open = if shown then review.open else Nothing
                    , states = List.map (\p -> ( p.slot, stateIn next p )) d.proposals |> Dict.fromList
                    , editing = not (Dict.isEmpty review.edits)
                    }
            in
            ( { next | marks = if marks == m.marks then m.marks else marks }, Cmd.batch [ cmd, Cmd.map Review seen ] )

        _ ->
            ( m, cmd )


stateIn : Model -> Api.Proposal -> String
stateIn m p =
    case ProposalView.state m.review p of
        "Accepted" ->
            case ( savedQuestion p, Dict.get p.note.id m.recorded |> Maybe.andThen .result ) of
                ( True, Just (Ok n) ) ->
                    if Needs.openQuestion n && not (Needs.showingAnswer m.cards n) then "Unanswered" else "Accepted"

                _ ->
                    "Accepted"

        other ->
            other


-- Beside the conversation if there is room, or in its place.
roomy : Model -> Bool
roomy m =
    m.width > 1180


panelShown : Model -> Bool
panelShown m =
    case ( threadName m, m.detail ) of
        ( Just name, Just d ) ->
            hasPanel m d && (if roomy m then not (Set.member name m.closed) else m.review.over)

        _ ->
            False


hasPanel : Model -> ConversationDetail -> Bool
hasPanel m d =
    not (List.isEmpty (Proposals.rows m.review d.proposals) && List.isEmpty (Watching.live d))


-- One proposal, or their list. Only ever to read: it decides and sends
-- nothing. One decided meanwhile, elsewhere, has left the detail.
openProposal : Int -> Model -> ( Model, Cmd Msg )
openProposal slot before =
    let
        m =
            { before | listing = False }

        review =
            m.review
    in
    if Maybe.map (.proposals >> List.any (\p -> p.slot == slot)) m.detail == Just True then
        showPanel True { m | review = Proposals.openSlot slot review }
            |> withCmd (revealDraft ( slot, True ))

    else
        showPanel True { m | review = { review | pane = Proposals.ListPane, folded = False } }
            |> withCmd (Dom.focus "review-panel" |> Task.attempt (always NoOp))


openWanted : ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
openWanted ( m, cmd ) =
    case m.opening of
        Just ( name, slot ) ->
            if m.active == Just (Thread name) then
                openProposal slot { m | opening = Nothing } |> withCmd cmd

            else
                ( m, cmd )

        Nothing ->
            ( m, cmd )


closeMenu : Sidebar.Model -> Sidebar.Model
closeMenu side =
    { side | menu = "" }


uncovered : Model -> Model
uncovered m =
    let
        review =
            m.review
    in
    { m | review = { review | over = False } }


showPanel : Bool -> Model -> ( Model, Cmd Msg )
showPanel open m =
    case threadName m of
        Just name ->
            let
                review =
                    m.review

                closed =
                    if open then
                        Set.remove name m.closed

                    else if roomy m then
                        Set.insert name m.closed

                    else
                        m.closed
            in
            ( { m | closed = closed, review = { review | over = open } }
            , if closed == m.closed then Cmd.none else savePanels (Set.toList closed)
            )

        Nothing ->
            ( m, Cmd.none )


step : Shared -> Msg -> Model -> ( Model, Cmd Msg )
step shared msg m =
    let
        stay =
            ( m, Cmd.none )
    in
    case msg of
        Refresh ->
            -- A changed detail refreshes readiness itself. For unchanged or
            -- failed reads, the next tick picks up the invalidated cursor.
            refresh <|
                catchUpPhases <|
                    if m.loadingDetail then
                        stay

                    else
                        step shared (Review Proposals.PollReadiness) m

        GotThreads gen result ->
            if gen /= m.generation then
                stay

            else
                let
                    next =
                        case result of
                            Err e ->
                                { m | loadingList = False, listError = e.message }

                            Ok threads ->
                                { m | loadingList = False, listError = "", threads = Just (List.map Tuple.first threads), side = Sidebar.receive threads m.side }
                in
                case m.active of
                    Just (Thread name) ->
                        let
                            summary =
                                List.filter (\c -> c.id == name) (Maybe.withDefault [] next.threads) |> List.head
                        in
                        -- Avoid downloading a long, idle transcript on every tick.
                        if next.listError /= "" || m.detailError /= "" || Proposals.uncertain m.review || summary == Nothing || summary /= Maybe.map .conversation m.detail || List.member (Maybe.map .state summary) [ Just "running", Just "waiting" ] then
                            fetch name next

                        else
                            ( next, Cmd.none )

                    _ ->
                        ( next, Cmd.none )

        PreviewChanged ( gen, raw ) ->
            case m.detail of
                Just d ->
                    if gen /= m.streamGeneration || d.conversation.state /= "running" then
                        stay

                    else
                        let
                            -- Don't collapse the scroll range while waiting for
                            -- the saved step. Swap both rows in one render.
                            handoff next =
                                let
                                    waiting =
                                        { m | outgoing = visiblePreview d m, preview = next }
                                in
                                -- A read already under way may predate the
                                -- saved step. Start again, once per step.
                                if m.loadingDetail && (next == Nothing || Maybe.map .base next /= Maybe.map .base m.preview) then
                                    refresh (fetch d.conversation.id (invalidateReads waiting))

                                else
                                    fetch d.conversation.id waiting
                        in
                        case D.decodeValue (D.nullable previewDecoder) raw of
                            Ok (Just frame) ->
                                if frame.base > committedLength d then
                                    handoff (Just frame)

                                else if frame.base < committedLength d then
                                    stay

                                else if m.preview == Just frame then
                                    stay

                                else
                                    ( { m | preview = Just frame }
                                    , if m.atEnd then followChat d.conversation.id else Cmd.none
                                    )

                            Ok Nothing ->
                                handoff Nothing

                            Err _ ->
                                -- Disconnected or hidden. Polling stays active.
                                ( { m | preview = Nothing, outgoing = Nothing }, Cmd.none )

                Nothing ->
                    stay

        GotDetail gen name result ->
            if gen /= m.generation || m.active /= Just (Thread name) then
                stay

            else
                case result of
                    Ok d ->
                        if d.conversation.id == name && not (following m) && Maybe.map (\old -> old.omitted.committed < d.omitted.committed) m.detail == Just True then
                            -- The start moved, but since asking he has
                            -- scrolled away or begun to edit.
                            fetch name { m | loadingDetail = False }

                        else if d.conversation.id == name then
                            show d { m | loadingDetail = False, review = Proposals.reconcile d.proposals m.review } |> openWanted

                        else
                            ( { m | loadingDetail = False, detailError = "Received a different conversation." }, Cmd.none )

                    Err e ->
                        ( { m | loadingDetail = False, loadingEarlier = False, detailError = e.message, outgoing = Nothing, modelSearch = Nothing }, Cmd.none )

        GotModels result ->
            ( { m | models = Result.withDefault m.models result }, Cmd.none )

        ModelSearch target search ->
            -- Ignore input still arriving before the submitting render.
            if m.active /= Just target || Dict.member (url target) m.sending then
                stay

            else
                ( { m | modelSearch = search }, Cmd.none )

        SetModel target choice ->
            let
                draft =
                    draftFor target m

                chosen =
                    case target of
                        Thread name ->
                            ChooseModel name choice

                        _ ->
                            Edit target { draft | choice = choice }
            in
            step shared chosen { m | modelSearch = Nothing }

        ChooseModel name choice ->
            if not (canChoose name m) || choice == threadChoice name m then
                stay

            else
                case Dict.get name m.choosing of
                    Just pending ->
                        ( { m | choosing = Dict.insert name { pending | next = choice } m.choosing }, Cmd.none )

                    Nothing ->
                        chooseModel name choice m

        ModelChosen name result ->
            let
                done =
                    { m | choosing = Dict.remove name m.choosing }
            in
            case ( result, Dict.get name m.choosing ) of
                ( Ok saved, Just { sent, next } ) ->
                    let
                        ( current, cmd ) =
                            updateSummary name (\c -> { c | choice = saved }) done
                    in
                    if next == sent then
                        ( current, cmd )

                    else
                        chooseModel name next current |> withCmd cmd

                ( Err e, _ ) ->
                    -- It may have been saved anyway. The list refresh will tell.
                    updateSummary name identity
                        { done | errors = Dict.insert (url (Thread name)) ("Could not change the model: " ++ e.message) m.errors }

                _ ->
                    ( done, Cmd.none )

        RestoreDrafts value ->
            case D.decodeValue draftsDecoder value of
                Ok drafts ->
                    refresh ( { m | drafts = drafts, paths = Paths.close m.paths }, Cmd.none )

                Err _ ->
                    ( { m | storageFailed = True }, Cmd.none )

        StorageFailed ->
            ( { m | storageFailed = True }, Cmd.none )

        ListAt top ->
            ( { m | listTop = top }, Cmd.none )

        ShowArchived archived ->
            ( { m | archived = archived }, Cmd.none )

        Side event ->
            let
                ( side, cmd, reread ) =
                    Sidebar.update m.documentId event m.side

                next =
                    { m | side = side }
            in
            if reread then
                -- A list already on its way can predate it.
                updateSummary "" identity next |> withCmd (Cmd.map Side cmd)

            else
                ( next, Cmd.map Side cmd )

        ReviewOf name slot ->
            if m.active == Just (Thread name) && m.detail /= Nothing then
                openProposal slot m

            else
                ( { m | opening = Just ( name, slot ) }, Ui.navigate shared.key (url (Thread name)) )

        Organize name action ->
            if Dict.get name m.organizing == Just Saving then
                stay

            else
                ( { m | organizing = Dict.insert name Saving m.organizing, side = closeMenu m.side }
                , Api.organizeConversation name action (Organized name)
                )

        Organized name (Err e) ->
            ( { m | organizing = Dict.insert name (SaveFailed e.message) m.organizing }, Cmd.none )

        Organized name (Ok saved) ->
            let
                before =
                    List.filter (\c -> c.id == name) (Maybe.withDefault [] m.threads) |> List.head |> Maybe.map (.settings >> .archived)

                filed =
                    if saved.archived && before == Just False then
                        Just name

                    else if m.filed == Just name && not saved.archived then
                        Nothing

                    else
                        m.filed
            in
            updateSummary name (\c -> { c | settings = saved }) { m | organizing = Dict.remove name m.organizing, filed = filed }

        DismissFiled ->
            ( { m | filed = Nothing }, Cmd.none )

        SwitchKeepGoing name on ->
            initiate name "keep-going" (Api.switchKeepGoing name on) m

        CancelWatch name number ->
            initiate name ("watch-" ++ String.fromInt number) (Api.cancelWatch name number) m

        Initiative name what result ->
            let
                done =
                    { m | initiative = Set.remove (name ++ "/" ++ what) m.initiative }

                problem =
                    case result of
                        Ok _ ->
                            ""

                        Err e ->
                            "Not saved: " ++ e.message
            in
            if m.active /= Just (Thread name) then
                refresh ( done, Cmd.none )

            else
                -- Read it back whatever came of it: a watch can be met as he
                -- cancels it, or a request take effect without a receipt.
                refresh (fetch name (invalidateReads { done | initiativeError = problem }))

        Rename c ->
            ( { m | titles = Dict.insert c.id (TitleEdit c.title False "") m.titles }
            , Dom.focus "chat-title" |> Task.attempt (always NoOp)
            )

        EditTitle name input ->
            editTitle name m <| \_ ->
                ( { m | titles = Dict.insert name (TitleEdit input False "") m.titles }, Cmd.none )

        CancelRename name ->
            editTitle name m <| \_ ->
                ( { m | titles = Dict.remove name m.titles }
                , Dom.focus "chat-rename" |> Task.attempt (always NoOp)
                )

        SaveTitle name ->
            editTitle name m <| \edit ->
                if String.trim edit.value == "" then
                    stay

                else
                    ( { m | titles = Dict.insert name { edit | saving = True, error = "" } m.titles }
                    , Api.renameConversation name edit.value (TitleSaved name)
                    )

        TitleSaved name (Err e) ->
            let
                failed edit =
                    { edit | saving = False, error = e.message }
            in
            ( { m | titles = Dict.update name (Maybe.map failed) m.titles }, Cmd.none )

        TitleSaved name (Ok saved) ->
            let
                -- A saved rename can both add and remove title hits.
                ( search, searchCmd ) =
                    Search.refresh m.search
            in
            updateSummary name (\c -> { c | title = saved }) { m | titles = Dict.remove name m.titles, search = search }
                |> withCmd (Cmd.map Search searchCmd)

        Complete target event ->
            if m.active /= Just target || Dict.member (url target) m.sending then
                stay

            else
                let
                    ( paths, cmd ) =
                        Paths.update event m.paths

                    next =
                        { m | paths = paths }
                in
                withCmd (Cmd.map (Complete target) cmd) <|
                    case event of
                        Paths.Input body _ ->
                            let
                                draft =
                                    draftFor target m
                            in
                            step shared (Edit target { draft | body = body }) next

                        _ ->
                            ( next, Cmd.none )

        Edit target draft ->
            if Dict.member (url target) m.sending then
                stay

            else
                save target "" (Just { draft | submission = "" }) m

        Uploads target urls ->
            ( { m | uploads = Dict.insert (url target) urls m.uploads }, Cmd.none )

        Send target ->
            let
                draft =
                    draftFor target m
            in
            if m.active /= Just target || (String.trim draft.body == "" && List.isEmpty (imagesFor target m)) || not (canSend target m) then
                stay

            else
                case target of
                    Thread name ->
                        let
                            pausedTurn =
                                case m.detail of
                                    Just d ->
                                        if d.conversation.state == "paused" then Just (turnNumber d) else Nothing

                                    Nothing ->
                                        Nothing
                        in
                        submit target (Continue name draft.body pausedTurn) m

                    _ ->
                        submit target (Create draft.body draft.choice draft.keepGoing) m

        RetryFailed name revision ->
            case m.detail of
                Just d ->
                    if m.active == Just (Thread name) && d.conversation.id == name && d.conversation.state == "failed" && d.revision == revision && m.detailError == "" && not (Dict.member name m.choosing) then
                        submit (Thread name) (Retry name revision) m

                    else
                        stay

                Nothing ->
                    stay

        Control action ->
            case m.active of
                Just target ->
                    if control target m == Just action && m.detailError == "" then
                        submit target action m

                    else
                        stay

                Nothing ->
                    stay

        Receipt target submission result ->
            if submission /= "" && (draftFor target m).submission /= submission then
                -- This document was cached while another one edited the draft.
                refresh ( { m | sending = Dict.remove (url target) m.sending }, Cmd.none )

            else
                receive shared target result m

        Reading name atEnd ->
            if m.active == Just (Thread name) then
                -- Revealing a short document can itself scroll to the end.
                -- Resume following only on Latest or a scroll away and back.
                ( { m | atEnd = atEnd && not m.reviewing, reviewing = m.reviewing && atEnd }, Cmd.none )

            else
                stay

        TogglePanel ->
            let
                open =
                    not (panelShown m)

                review =
                    m.review

                ( next, saved ) =
                    showPanel open (if open then { m | review = { review | pane = Proposals.ListPane } } else m)

                -- What was in the other's place took the focus along.
                focus =
                    Dom.focus (if open && not (roomy m) then "review-panel" else if m.width > 800 then "review-toggle" else "review-bar") |> Task.attempt (always NoOp)
            in
            ( next, Cmd.batch [ saved, focus, if not open && m.atEnd then Maybe.map latest (threadName m) |> Maybe.withDefault Cmd.none else Cmd.none ] )

        Resized width ->
            ( { m | width = width }, Cmd.none )

        Away away ->
            ( { m | away = away }, Cmd.none )

        JumpToQuestion path ->
            ( uncovered { m | atEnd = False, reviewing = True, pendingTurn = 0, pendingHit = False }, revealChat (questionId path) )

        -- Two inputs can arrive before the next animation frame. Merge
        -- against the model, not a selection captured by the old view.
        PickAnswer key slot pick ->
            changeAnswer m key slot (\answer -> { answer | pick = pick })

        AnswerContext key slot context ->
            changeAnswer m key slot (\answer -> { answer | context = context })

        DiscardAnswer key ->
            ( if m.savingAnswer == Nothing then { m | answers = Dict.remove key m.answers } else m, Cmd.none )

        SaveQuestion key withAnswer ->
            case m.detail of
                Just d ->
                    case List.filter (\p -> replyKey p == Just key) d.proposals of
                        [ p ] ->
                            let
                                answer = Dict.get key m.answers |> Maybe.map answerBody |> Maybe.withDefault ""
                                attempt = if withAnswer then Just ( m.reviewSerial + 1, key ) else Nothing
                            in
                            if answerAvailability m /= Available || (withAnswer && answer == "") || not (Proposals.canSubmit m.review p) then
                                stay
                            else
                                let
                                    ( next, cmd ) =
                                        step shared (Review (Proposals.Submit "accept" p)) { m | savingAnswer = attempt }
                                in
                                -- It may have refused, if it changed as he clicked.
                                ( if Dict.member p.slot next.review.busy then next else { next | savingAnswer = Nothing }, cmd )

                        _ -> stay

                Nothing -> stay

        AnswerResult serial path event ->
            if serial == m.questionSerial then
                step shared (RecordedAnswer path event) m
            else
                stay

        RecordedAnswer path event ->
            let
                ( cards, cmd, _ ) = Needs.update event m.cards
                next = { m | cards = cards }
            in
            case Needs.confirmedAnswer event of
                Just ( n, answer ) -> step shared (AnswerConfirmed n answer) next
                Nothing ->
                    if Needs.failedAnswer event == Just path then
                        refreshQuestion path ( next, Cmd.none )
                    else
                        ( next, Cmd.map (AnswerResult m.questionSerial path) cmd )

        AnswerConfirmed n answer ->
            refreshQuestion n.id ( clearRecovery n n.rev answer m, Cmd.none )

        RefreshQuestions path ->
            if path == "" then
                List.foldl refreshQuestion stay (Dict.keys m.recorded)
            else
                refreshQuestion path stay

        GotQuestion serial path result ->
            case Dict.get path m.recorded of
                Just entry ->
                    if serial /= m.questionSerial then
                        stay
                    else if entry.again then
                        -- An invalidation raced this read. Discard it and
                        -- coalesce all changes into one trailing refresh.
                        ( { m | recorded = Dict.insert path { entry | again = False } m.recorded }
                        , Api.getNote path (GotQuestion serial path)
                        )
                    else
                        let
                            note = Result.map .note result
                            saved = { entry | loading = False, result = Just note
                                            , answer = Result.toMaybe result |> Maybe.andThen NoteReader.answerRevision }
                            -- The form replaces a one-line placeholder. Keep the
                            -- end in view if that's where the owner is reading.
                            follow =
                                case ( entry.result, m.atEnd, m.active ) of
                                    ( Nothing, True, Just (Thread name) ) -> followChat name
                                    _ -> Cmd.none
                            store value cards =
                                ( { m | recorded = Dict.insert path value m.recorded, cards = cards }, follow )
                        in
                        case note of
                            Ok n ->
                                if Needs.openQuestion n && n.id == path then
                                    store { saved | question = Just n } (Needs.syncNotes [ n ] m.cards)
                                else
                                    store { saved | interrupted = Nothing } m.cards
                                        |> Tuple.mapFirst
                                            (case saved.answer of
                                                Just r -> clearRecovery r (r.rev - 1) r.text
                                                Nothing -> identity
                                            )

                            Err _ -> store saved m.cards

                Nothing -> stay

        Review action ->
            let
                thread =
                    case m.active of
                        Just (Thread name) ->
                            name

                        _ ->
                            ""

                serial =
                    m.reviewSerial + 1

                owner =
                    case action of
                        Proposals.Saved name _ _ True _ ->
                            name

                        Proposals.StartResult name _ _ ->
                            name

                        Proposals.BulkSaved name _ _ _ ->
                            name

                        _ ->
                            thread

                -- A late receipt can advance its own Start, never the
                -- review currently on screen (even at the same slot).
                ( next, cmd ) =
                    if owner == thread then
                        Proposals.update serial thread (Maybe.map .proposals m.detail |> Maybe.withDefault []) action m.review
                            |> Tuple.mapFirst (\review -> { m | review = review, reviewSerial = serial })

                    else
                        Proposals.update serial owner [] action (resumeReview owner m)
                            |> Tuple.mapFirst (\review -> park owner review { m | reviewSerial = serial })
            in
            case action of
                Proposals.Open slot focus ->
                    let
                        ( opened, saved ) =
                            showPanel True next
                    in
                    ( opened, Cmd.batch [ saved, revealDraft ( slot, focus ) ] )

                Proposals.Step _ ->
                    ( next, Maybe.map (\slot -> revealDraft ( slot, False )) next.review.open |> Maybe.withDefault Cmd.none )

                Proposals.Back ->
                    ( next, Maybe.map (\slot -> revealDraft ( slot, False )) next.review.open |> Maybe.withDefault Cmd.none )

                Proposals.BulkSaved name _ _ _ ->
                    if Maybe.map .done (Proposals.run next.review) == Just True && thread == name then
                        -- What became of all of them, in one read.
                        refresh (fetch thread (invalidateReads { next | review = Proposals.invalidate next.review }))

                    else
                        ( next, Cmd.map Review cmd )

                Proposals.CheckAcceptance ->
                    fetch thread next

                Proposals.Saved name attempt draft _ result ->
                    -- Fence the old projection immediately. The fresh detail
                    -- requests readiness for its versions, not the old list.
                    (if thread == name then
                        refresh (fetch thread (invalidateReads { next | review = Proposals.invalidate next.review }))

                     else
                        refresh (step shared (Review Proposals.RefreshReadiness) next)
                    )
                        |> withCmd (Cmd.map Review cmd)
                        |> afterAcceptance attempt draft result

                _ ->
                    ( next, Cmd.map Review cmd )

        Search action ->
            let
                ( search, cmd ) =
                    Search.update action m.search

                next =
                    { m | search = search }
            in
            case action of
                Search.Open hit ->
                    if hit.turn > 0 then
                        ( next, Ui.navigate shared.key (url (Thread hit.id) ++ "?turn=" ++ String.fromInt hit.turn) )

                    else if m.active == Just (Thread hit.id) then
                        -- Replace any old ?turn= anchor. The phrase stays in
                        -- memory; enterThread reveals the selected match.
                        ( next, Nav.replaceUrl shared.key (url (Thread hit.id)) )

                    else
                        ( next, Ui.navigate shared.key (url (Thread hit.id)) )

                _ ->
                    ( next, Cmd.map Search cmd )
                        |> withCmd
                            (if m.search.path /= "" && search.path == "" && m.active == Just New then
                                Nav.replaceUrl shared.key (url New)

                             else
                                Cmd.none
                            )

        BackToResults ->
            ( { m | listing = True, pendingTurn = 0, pendingHit = False }, revealChat "chat-result" )

        Latest name ->
            -- The button goes away at the end, and would take the focus along.
            showLatest name m |> withCmd (Dom.focus ("history-" ++ name) |> Task.attempt (always NoOp))

        ShowEarlier name ->
            if m.active /= Just (Thread name) || m.loadingEarlier || Dict.member (url (Thread name)) m.sending then
                stay

            else
                refresh (fetch name (invalidateReads { m | loadingEarlier = True, pendingTurn = 0, pendingHit = False, reviewing = False, atEnd = False }))

        RelatedOpened name ->
            -- Moving or deleting a note doesn't change the thread summary.
            if m.active == Just (Thread name) then
                fetch name m |> loadRelated

            else
                stay

        GotRelated name result ->
            if m.active /= Just (Thread name) then
                stay

            else
                let
                    all =
                        m.allRelated
                in
                case result of
                    Ok links ->
                        ( { m | allRelated = AllRelated (Just (Related.current m.phases.known links.related)) False "" }, Cmd.none )

                    Err e ->
                        ( { m | allRelated = { all | loading = False, error = e.message } }, Cmd.none )

        PhaseChanged ( path, phase ) ->
            let
                phases =
                    m.phases
            in
            if threadName m == Nothing then
                stay

            else if path == "" then
                catchUpPhases ( { m | phases = { phases | known = Dict.empty, read = Missed } }, Cmd.none )

            else
                ( setPhases (Dict.insert path phase phases.known) m, Cmd.none )

        GotPhases serial revision result ->
            if serial /= m.phases.serial then
                stay

            else
                case result of
                    Err _ ->
                        -- The next refresh tries again.
                        ( phasesRead Missed m, Cmd.none )

                    Ok links ->
                        let
                            next =
                                -- What the feed has said since is newer.
                                setPhases (Dict.union m.phases.known (Related.phases (links.related ++ links.workstreams))) m
                        in
                        if Maybe.map .revision m.detail == revision then
                            ( phasesRead Followed (relink links next), Cmd.none )

                        else
                            -- These may lack the links of what we show now.
                            catchUpPhases ( phasesRead Missed next, Cmd.none )

        Prompts event ->
            let
                ( prompts, cmd, moved ) =
                    ChiefPrompts.update event m.prompts

                next =
                    ( { m | prompts = prompts }, Cmd.map Prompts cmd )
            in
            case ( moved, m.active ) of
                ( True, Just (Thread name) ) ->
                    -- The turn's state follows within a second or so. Don't
                    -- wait for the next poll to show it going on.
                    next
                        |> withCmd (Process.sleep 1500 |> Task.perform (always (CatchUp name)))
                        |> withCmd (if m.atEnd then followChat name else Cmd.none)

                _ ->
                    next

        PromptsChanged ->
            case m.active of
                Just (Thread name) ->
                    ChiefPrompts.refresh name m.prompts
                        |> Tuple.mapBoth (\prompts -> { m | prompts = prompts }) (Cmd.map Prompts)

                _ ->
                    stay

        CatchUp name ->
            if m.active == Just (Thread name) then
                fetch name m

            else
                stay

        NoOp ->
            stay


-- Fence older reads, not the running reply or its preview. Restart any
-- interrupted detail load (possibly another thread).
updateSummary : String -> (Conversation -> Conversation) -> Model -> ( Model, Cmd Msg )
updateSummary name change m =
    let
        apply c =
            if c.id == name then change c else c

        next =
            invalidateReads
                { m | threads = Maybe.map (List.map apply) m.threads
                    , detail = Maybe.map (\d -> { d | conversation = apply d.conversation }) m.detail
                }
    in
    case ( m.loadingDetail, m.active ) of
        ( True, Just (Thread active) ) ->
            refresh (fetch active next)

        _ ->
            refresh ( next, Cmd.none )


-- One request at a time for each control. Nothing changes here until the
-- server says so.
initiate : String -> String -> ((Result Api.Error () -> Msg) -> Cmd Msg) -> Model -> ( Model, Cmd Msg )
initiate name what request m =
    let
        key =
            name ++ "/" ++ what
    in
    if Set.member key m.initiative then
        ( m, Cmd.none )

    else
        ( { m | initiative = Set.insert key m.initiative, initiativeError = "" }, request (Initiative name what) )


turnNumber : ConversationDetail -> Int
turnNumber d =
    d.omitted.turns + List.length (List.filter (\item -> item.turnState /= "") d.messages)


-- All of it, not just the input above a compaction.
showsTurn : Int -> ConversationDetail -> Bool
showsTurn turn d =
    turn <= turnNumber d && (turn > d.omitted.turns + 1 || (turn == d.omitted.turns + 1 && d.omitted.gap == 0))


loadRelated : ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
loadRelated ( m, cmd ) =
    case ( threadName m, m.detail ) of
        ( Just name, Just d ) ->
            if d.omitted.related == 0 || m.allRelated.loading then
                ( m, cmd )

            else
                ( { m | allRelated = AllRelated m.allRelated.links True "" }, Api.getRelated name (GotRelated name) )
                    |> withCmd cmd

        _ ->
            ( m, cmd )


phasesRead : PhaseRead -> Model -> Model
phasesRead read m =
    let
        phases =
            m.phases
    in
    { m | phases = { phases | read = read } }


-- Update the links we have, in place. An untouched detail stays the same
-- value, so changes elsewhere don't draw the history again.
setPhases : Dict String String -> Model -> Model
setPhases known m =
    let
        phases =
            m.phases

        all =
            m.allRelated
    in
    { m | phases = { phases | known = known }
        , detail = Maybe.map (withPhases known) m.detail
        , allRelated = { all | links = Maybe.map (Related.current known) all.links }
    }


withPhases : Dict String String -> ConversationDetail -> ConversationDetail
withPhases known d =
    let
        now =
            Related.current known
    in
    linked (Api.Links (now d.related) (now d.workstreams)) d


linked : Api.Links -> ConversationDetail -> ConversationDetail
linked links d =
    if links == Api.Links d.related d.workstreams then
        d

    else
        { d | related = links.related, workstreams = links.workstreams }


-- Paths can have moved too, so take the links whole.
relink : Api.Links -> Model -> Model
relink links m =
    let
        fresh =
            Related.current m.phases.known links.related

        all =
            m.allRelated

        shown d =
            linked
                (Api.Links (List.filter (\ref -> ref.turn > d.omitted.turns) fresh)
                    (Related.current m.phases.known links.workstreams)
                )
                d
    in
    { m | detail = Maybe.map shown m.detail, allRelated = { all | links = Maybe.map (always fresh) all.links } }


-- Read just the links again, not the messages.
catchUpPhases : ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
catchUpPhases ( m, cmd ) =
    case ( threadName m, m.phases.read ) of
        ( Just name, Missed ) ->
            if not m.loadingDetail && Maybe.map (\d -> List.isEmpty d.related && List.isEmpty d.workstreams && d.omitted.related == 0) m.detail == Just True then
                ( phasesRead Followed m, cmd )

            else
                let
                    serial =
                        m.phases.serial + 1
                in
                ( { m | phases = Phases m.phases.known CatchingUp serial }, Api.getRelated name (GotPhases serial (Maybe.map .revision m.detail)) )
                    |> withCmd cmd

        _ ->
            ( m, cmd )


editTitle : String -> Model -> (TitleEdit -> ( Model, Cmd Msg )) -> ( Model, Cmd Msg )
editTitle name m change =
    case Dict.get name m.titles of
        Just edit ->
            if edit.saving then
                ( m, Cmd.none )

            else
                change edit

        Nothing ->
            ( m, Cmd.none )


selection : String -> Model -> Maybe Api.ConversationHit
selection name m =
    m.search.selected |> Maybe.andThen (\hit -> if hit.id == name then Just hit else Nothing)


-- Related results point to turn anchors, not highlighted blocks.
phraseSelection : String -> Model -> Maybe Api.ConversationHit
phraseSelection name m =
    if m.search.path == "" then
        selection name m

    else
        Nothing


hasHit : Api.ConversationHit -> Maybe ConversationDetail -> Bool
hasHit hit detail =
    Maybe.andThen (\d -> locateHit d hit) detail /= Nothing


-- The hit's position in the messages we have, if it's among them.
-- A saved step can land before a receipt after the search snapshot.
-- Count sends in order, including uncertain attempts without a ref.
locateHit : ConversationDetail -> Api.ConversationHit -> Maybe Api.ConversationHit
locateHit { messages, omitted } hit =
    let
        position =
            if hit.message > omitted.messages || omitted.messages == 0 then
                hit.message - omitted.messages

            else if hit.message == omitted.messages - omitted.gap then
                0

            else
                -1

        find i remaining items =
            case items of
                [] ->
                    Nothing

                item :: rest ->
                    if item.sendState == "" then
                        find (i + 1) remaining rest

                    else if remaining == 1 then
                        Just { hit | message = i }

                    else
                        find (i + 1) (remaining - 1) rest
    in
    if hit.followup > omitted.followups then
        find 0 (hit.followup - omitted.followups) messages

    else if hit.followup > 0 then
        Nothing

    else if hit.message < 0 then
        Just hit -- in the title

    else if position >= 0 && (List.drop position messages |> List.head |> Maybe.map .sendState) == Just "" then
        Just { hit | message = position }

    else
        Nothing


show : ConversationDetail -> Model -> ( Model, Cmd Msg )
show d m =
    let
        ( prompts, cmd ) =
            ChiefPrompts.observe d.conversation.id
                (if inTurn d.conversation then Just (turnNumber d) else Nothing)
                (d.conversation.state == "waiting")
                m.prompts
    in
    showDetail (withPhases m.phases.known d) { m | prompts = prompts } |> withCmd (Cmd.map Prompts cmd)


showDetail : ConversationDetail -> Model -> ( Model, Cmd Msg )
showDetail d m =
    let
        jump =
            m.pendingTurn > 0 && showsTurn m.pendingTurn d

        found =
            m.pendingHit && Maybe.map (\hit -> hasHit hit (Just d)) (phraseSelection d.conversation.id m) == Just True

        -- Then <chat-history> holds what is being read, or follows the end.
        moved =
            Maybe.map (.omitted >> .messages) m.detail /= Just d.omitted.messages

        watch =
            if d.conversation.state == "running" then
                watchReply (Just ( d.conversation.id, m.streamGeneration, turnNumber d ))

            else
                watchReply Nothing
    in
    if m.detail == Just d then
        ( { m | detailError = "", outgoing = Nothing, loadingEarlier = False }, watch )

    else
        let
            serial =
                m.reviewSerial + 1

            ( review, poll ) =
                Proposals.detail serial d.conversation.id (Maybe.map .proposals m.detail) d.proposals m.review
        in
        ( { m | detail = Just d, detailError = "", preview = matchingPreview d m.preview, outgoing = Nothing
              -- Another tab may have started a turn. Don't reopen the menu after it.
              , modelSearch = if inTurn d.conversation then Nothing else m.modelSearch
              , review = review, reviewSerial = serial
              , pendingTurn = if jump then 0 else m.pendingTurn
              , pendingHit = m.pendingHit && not found
              , loadingEarlier = False
              , pinned = if jump || found || m.loadingEarlier then showsEarlier d else m.pinned
          }
        , Cmd.batch
            [ watch
            , Cmd.map Review poll
            , if jump then
                focusTurn d.conversation.id m.pendingTurn

              else if found then
                revealChat "chat-match"

              else if m.atEnd && m.detail == Nothing then
                latest d.conversation.id

              else if m.atEnd && not moved then
                followChat d.conversation.id

              else
                Cmd.none
            ]
        )
            |> loadQuestions
            -- The turns it now leaves out may not be in the list we have.
            |> (if m.allRelated.links /= Nothing && Maybe.map (\old -> old.omitted.turns < d.omitted.turns) m.detail == Just True then loadRelated else identity)


visiblePreview : ConversationDetail -> Model -> Maybe Preview
visiblePreview d m =
    case m.outgoing of
        Just _ ->
            m.outgoing

        Nothing ->
            matchingPreview d m.preview


-- The live cursor counts only committed messages, not pending receipts.
committedLength : ConversationDetail -> Int
committedLength d =
    d.omitted.committed + List.length (List.filter (\item -> item.sendState == "" || item.sendState == "confirmed") d.messages)


matchingPreview : ConversationDetail -> Maybe Preview -> Maybe Preview
matchingPreview d preview =
    case preview of
        Just frame ->
            if d.conversation.state == "running" && frame.base == committedLength d && (hasReply frame || frame.compaction /= Nothing) then
                preview

            else
                Nothing

        Nothing ->
            Nothing


hasReply : Preview -> Bool
hasReply frame =
    frame.tools > 0 || not (List.isEmpty frame.blocks)


-- A compaction alone is the turn's status, not a reply.
replyPreview : ConversationDetail -> Model -> Maybe Preview
replyPreview d m =
    case visiblePreview d m of
        Just frame ->
            if hasReply frame then Just frame else Nothing

        Nothing ->
            Nothing


latest : String -> Cmd Msg
latest name =
    Dom.setViewportOf ("history-" ++ name) 0 100000000 |> Task.attempt (always NoOp)


save : Target -> String -> Maybe Draft -> Model -> ( Model, Cmd Msg )
save target expected draft m =
    let
        drafts =
            Dict.update (url target) (always draft) m.drafts
    in
    ( { m | drafts = drafts }, saveDraft ( url target, draft, expected ) )


imagesFor : Target -> Model -> List String
imagesFor target m =
    Dict.get (url target) m.uploads |> Maybe.withDefault []


canSend : Target -> Model -> Bool
canSend target m =
    case target of
        Thread name ->
            m.detailError == "" && Maybe.map (\d -> d.conversation.id) m.detail == Just name
                && not (Dict.member name m.choosing)
                && (List.isEmpty (imagesFor target m)
                        || Maybe.map (.conversation >> inTurn) m.detail == Just False
                   )

        _ ->
            not (ModelPicker.unsupportedEffort m.models (draftFor target m).choice)


inTurn : Conversation -> Bool
inTurn c =
    List.member c.state [ "running", "waiting", "paused" ]


-- A turn keeps its model to the end, so choose only between turns.
canChoose : String -> Model -> Bool
canChoose name m =
    m.active == Just (Thread name) && m.detailError == "" && not (Dict.member (url (Thread name)) m.sending)
        && Maybe.map (\d -> d.conversation.id == name && not (inTurn d.conversation)) m.detail == Just True


threadChoice : String -> Model -> Api.ModelChoice
threadChoice name m =
    case Dict.get name m.choosing of
        Just { next } ->
            next

        Nothing ->
            Maybe.map (.conversation >> .choice) m.detail |> Maybe.withDefault ModelPicker.default


chooseModel : String -> Api.ModelChoice -> Model -> ( Model, Cmd Msg )
chooseModel name choice m =
    ( { m | choosing = Dict.insert name (Choosing choice choice) m.choosing, errors = Dict.remove (url (Thread name)) m.errors }
    , Api.chooseConversationModel name choice (ModelChosen name)
    )


control : Target -> Model -> Maybe ConversationAction
control target m =
    case ( target, m.detail ) of
        ( Thread name, Just d ) ->
            -- Only text can queue. Keep Interrupt/Resume available while
            -- a draft with images waits for the next turn.
            if name /= d.conversation.id || (String.trim (draftFor target m).body /= "" && List.isEmpty (imagesFor target m)) then
                Nothing

            else
                case d.conversation.state of
                    "running" ->
                        Just (Pause name)

                    -- Cancels the call that asked.
                    "waiting" ->
                        Just (Pause name)

                    "paused" ->
                        Just (Resume name)

                    _ ->
                        Nothing

        _ ->
            Nothing


submit : Target -> ConversationAction -> Model -> ( Model, Cmd Msg )
submit target action m =
    let
        key =
            url target

        draft =
            draftFor target m

        submission =
            if sendsMessage action then
                m.documentId ++ ":" ++ String.fromInt m.sequence

            else
                ""

        pending =
            { draft | submission = submission }

        wanted =
            window m
    in
    if Dict.member key m.sending then
        ( m, Cmd.none )

    else
        -- On reload before a send receipt, restore a warning, not a retry.
        -- Keep the prior uncertainty in memory in case this attempt is refused.
        ( { m | sending = Dict.insert key action m.sending, errors = Dict.remove key m.errors
            , paths = Paths.close m.paths
            , modelSearch = Nothing
            , sequence = m.sequence + 1
            , drafts = if submission == "" then m.drafts else Dict.insert key pending m.drafts
          }
        , Cmd.batch
            -- A receipt keeps the current start. The next read can move it.
            [ Api.actOnConversation { wanted | omit = startsAt m } (if submission == "" then [] else imagesFor target m) action (Receipt target submission)
            , if submission /= "" then
                saveDraft ( key, Just { pending | uncertain = True }, "" )

              else
                Cmd.none
            ]
        )


sendsMessage : ConversationAction -> Bool
sendsMessage action =
    case action of
        Create _ _ _ ->
            True

        Continue _ _ _ ->
            True

        _ ->
            False


receive : Shared -> Target -> Result Api.Error ConversationDetail -> Model -> ( Model, Cmd Msg )
receive shared target result m =
    let
        key =
            url target

        visible =
            m.active == Just target

        next =
            { m | sending = Dict.remove key m.sending }

        draft =
            draftFor target m

        sent =
            Dict.get key m.sending |> Maybe.map sendsMessage |> Maybe.withDefault False

        failed message unknown =
            let
                problem =
                    { next | errors = Dict.insert key message m.errors }
            in
            if sent then
                save target draft.submission (Just { draft | uncertain = draft.uncertain || unknown, submission = "" }) problem |> refresh

            else
                refresh ( problem, Cmd.none )
    in
    case result of
        Err e ->
            failed e.message (e.status < 400 || e.status >= 500)

        Ok d ->
            let
                name =
                    d.conversation.id

                ( cleared, persist ) =
                    if sent then
                        save target draft.submission Nothing { next | uploads = Dict.remove (url target) next.uploads }

                    else
                        ( next, Cmd.none )
            in
            case target of
                Thread expected ->
                    if name /= expected then
                        failed "Received a different conversation." True

                    else if visible then
                        let
                            -- A send or control may predate a rename. Keep the current title.
                            c =
                                d.conversation

                            current =
                                Maybe.map (.conversation >> .title) m.detail |> Maybe.withDefault c.title

                            sameTurn previous =
                                previous.conversation.state == "running" && turnNumber previous == turnNumber d

                            -- A mailbox receipt doesn't end the current stream.
                            fence =
                                if sent && d.conversation.state == "running" && Maybe.map sameTurn m.detail == Just True then
                                    invalidateReads

                                else
                                    invalidate
                        in
                        show { d | conversation = { c | title = current } } (fence cleared) |> withCmd persist |> refresh

                    else
                        refresh ( cleared, persist )

                _ ->
                    if visible then
                        ( cleared, Cmd.batch [ persist, Ui.navigate shared.key (url (Thread name)) ] )

                    else
                        refresh ( cleared, persist )


-- VIEW


view : Shared -> Target -> Model -> { title : String, body : List (Html Msg) }
view shared target m =
    let
        config =
            sidebarConfig shared target m

        threads =
            Maybe.withDefault [] m.threads
    in
    { title = (Maybe.map (\d -> d.conversation.title ++ " · ") m.detail |> Maybe.withDefault "") ++ "Conversations · fab"
    , body =
        [ div
            [ class "chats"
            , classList
                [ ( "with-panel", Maybe.map (hasPanel m) m.detail == Just True )
                , ( "closed", not (panelShown m) && roomy m )
                , ( "over", panelShown m && not (roomy m) )
                , ( "watching-only", Maybe.map (\d -> List.isEmpty (Proposals.rows m.review d.proposals)) m.detail == Just True )
                , ( "listing", m.listing )
                ]
            ]
            [ Html.aside [ class "chat-index", Html.Events.on "click" (D.map ListAt (D.at [ "view", "scrollY" ] D.float)) ]
                [ div [ class "chat-index-head" ]
                    [ Html.h2 [ class "grow" ] [ text "Conversations" ]
                    , a [ class "btn", href (url New ++ "?new=1") ] [ Ui.icon Icon.plus, text "New" ]
                    ]
                , Ui.when (m.listError /= "") (warning ("List refresh failed: " ++ m.listError))
                , Html.map Search (Search.controls m.search)
                , Ui.when (not (Search.active m.search || m.archived)) (Sidebar.filters config m.side threads)
                , filedNotice m
                , if Search.active m.search then
                    searchResults config m

                  else
                    threadList config m
                , Ui.when (not (Search.active m.search) && (m.archived || List.any (.settings >> .archived) threads))
                    (Sidebar.archive m.side m.archived (ShowArchived (not m.archived)) threads)
                ]
            , Keyed.node "div" [ class "chat-main" ]
                [ ( url target
                  , case target of
                        Thread _ ->
                            threadView shared target m

                        _ ->
                            div [ class "chat-new" ]
                                [ back
                                , Ui.icon Icon.messageCircle
                                , Html.h1 [] [ text "Talk to a chief" ]
                                , Html.p [ class "muted" ] [ text "Ask a question, investigate a problem or work through a design. Each conversation starts with a fresh chief." ]
                                , composer target m
                                ]
                  )
                ]
            , case m.detail of
                Just d ->
                    Ui.when (hasPanel m d) (reviewPanel shared d m)

                Nothing ->
                    Ui.none
            ]
        ]
    }


-- On a phone, where the list and a conversation take turns.
back : Html msg
back =
    a [ class "btn btn-ghost btn-icon chat-back", href (url New), title "All conversations", attribute "aria-label" "All conversations" ] [ Ui.icon Icon.arrowLeft ]


reviewPanel : Shared -> ConversationDetail -> Model -> Html Msg
reviewPanel shared d m =
    let
        name =
            d.conversation.id

        editing =
            not (Dict.isEmpty m.review.edits)

        links =
            Related.index d.workstreams

        availability p =
            case ( answerAvailability m, Proposals.unmet d.proposals p ) of
                ( Available, first :: rest ) ->
                    Unavailable ("Accept " ++ String.join " and " (List.map (\x -> "/" ++ x.note.id) (first :: rest)) ++ " first.")

                ( other, _ ) ->
                    other
    in
    ProposalView.panel
        { send = Review
        , close = TogglePanel
        , clock = shared.clock
        , state = stateIn m
        , watching = not (List.isEmpty (Watching.live d))
        , watches =
            Watching.panel
                { link = Related.workstream editing links, mark = Related.phaseMark links, turn = turnHref name
                , cancel = CancelWatch name, toggle = Review Proposals.ShowWatches
                }
                (Watching.live d)
        , answer =
            \p ->
                replyKey p
                    |> Maybe.map (\key -> { form = draftControls m.answers (availability p) p key, later = SaveQuestion key False, ready = availability p == Available })
        , extra = questionExtra d m
        , unsaved = editing
        }
        m.review
        d.proposals


{-| What a question needs besides its text: what became of an answer, or the
form for the saved one.
-}
questionExtra : ConversationDetail -> Model -> Api.Proposal -> Html Msg
questionExtra d m p =
    let
        awaiting =
            answerAvailability m == SavingQuestion p.acceptedFrom && p.acceptedFrom /= ""

        editing =
            not (Dict.isEmpty m.review.edits)

        atCalls =
            askedHere d

        why version a =
            if p.acceptedFrom == version && (Needs.showingAnswer m.cards p.note || (Dict.get p.note.id m.recorded |> Maybe.andThen .answer) /= Nothing) then
                "Your earlier draft for copying:"

            else if p.acceptedFrom == version && a.recovery /= "" then
                a.recovery

            else if p.acceptedFrom == version then
                "Saved without your answer. For copying:"

            else
                "Question or parent changed. Your unsaved answer for copying:"

        earlier =
            m.answers
                |> Dict.filter (\key a -> a.slot == p.slot && replyKey p /= Just key)
                |> Dict.toList
                |> List.filter (\( _, a ) -> answerBody a /= "")
                |> List.map kept

        -- Keyed, so the focus never passes to another's Discard.
        kept ( ( version, path, since ) as key, a ) =
            ( String.join ":" [ version, path, since ]
            , div [ class "need-warn" ]
                [ text (why version a)
                , Ui.textLines (answerBody a)
                , Ui.btn "" [ class "btn-sm", disabled (m.savingAnswer /= Nothing), onClick (DiscardAnswer key), title "Removes this text only. The question stays as it is." ] [ text "Discard" ]
                ]
            )
    in
    div [ class "draft-question" ]
        [ Keyed.node "div" [] (if awaiting then [] else earlier)
        , if awaiting then
            div [ class "small muted" ] [ text "Question saved. Waiting for confirmation before answering…" ]

          else if savedQuestion p && Maybe.map .slot (latestQuestion d p.note.id) == Just p.slot then
            if Set.member p.note.id atCalls then
                movedQuestion d atCalls p.note.id

            else
                recordedControls editing m.recorded m.cards (Just p.note) p.note.id

          else if p.state == "pending" && p.note.kind == "QUESTION" && p.base == Nothing && p.prerequisite /= "" then
            div [ class "small muted" ] [ text "Accept the TASK first without starting it. Then you can answer here." ]

          else
            Ui.none
        ]


latestQuestion : ConversationDetail -> String -> Maybe Api.Proposal
latestQuestion d path =
    d.proposals
        |> List.filter (\p -> savedQuestion p && p.note.id == path)
        |> List.reverse
        |> List.head


-- One live form per question. Anywhere else that asked links to it.
movedQuestion : ConversationDetail -> Set String -> String -> Html Msg
movedQuestion d atCalls path =
    let
        jump action =
            Ui.btn "ghost" [ class "draft-jump", onClick action ] [ text ("Asked again · /" ++ path ++ " →") ]
    in
    if Set.member path atCalls then
        jump (JumpToQuestion path)

    else
        latestQuestion d path |> Maybe.map (\p -> jump (openDraft p.slot)) |> Maybe.withDefault Ui.none


openDraft : Int -> Msg
openDraft slot =
    Review (Proposals.Open slot True)


-- What there is in the panel, wherever it is.
panelLabel : Model -> ConversationDetail -> String
panelLabel m d =
    let
        waiting =
            List.length (Proposals.pending d.proposals)

        reviewed =
            List.length (Proposals.rows m.review d.proposals)

        watches =
            List.length (Watching.live d)
    in
    [ if waiting > 0 then Ui.plural waiting "proposal" else if reviewed > 0 then String.fromInt reviewed ++ " reviewed" else ""
    , if watches > 0 then String.fromInt watches ++ " watching" else ""
    ]
        |> List.filter ((/=) "")
        |> String.join " · "


panelToggle : String -> Html Msg -> Model -> ConversationDetail -> Html Msg
panelToggle name trailing m d =
    Ui.when (hasPanel m d)
        (Html.button
            [ type_ "button", id name, class name, onClick TogglePanel, attribute "aria-expanded" (if panelShown m then "true" else "false") ]
            [ Ui.icon (if List.isEmpty (Proposals.rows m.review d.proposals) then Icon.eye else Icon.listChecks), text (panelLabel m d), trailing ]
        )


warning : String -> Html msg
warning message =
    div [ class "chat-warning", attribute "role" "alert" ] [ text message ]


filedNotice : Model -> Html Msg
filedNotice m =
    let
        thread =
            List.filter (\c -> Just c.id == m.filed) (Maybe.withDefault [] m.threads) |> List.head
    in
    case Maybe.andThen (\c -> Watching.archived c |> Maybe.map (Tuple.pair c)) thread of
        Just ( c, notice ) ->
            div [ class "chat-filed card small", attribute "role" "status" ]
                [ Html.strong [ class "ellipsis" ] [ text c.title ]
                , div [] [ text notice ]
                , div [ class "row" ]
                    [ a [ href (url (Thread c.id)) ] [ text "Open" ]
                    , Ui.btn "ghost" [ class "btn-sm", onClick (Organize c.id (Api.Archive False)) ] [ text "Restore" ]
                    , Ui.btn "ghost" [ class "btn-sm", onClick DismissFiled ] [ text "Dismiss" ]
                    ]
                ]

        Nothing ->
            Ui.none


threadList : Sidebar.Config Msg -> Model -> Html Msg
threadList config m =
    let
        row c =
            ( c.id, Sidebar.row config m.side c )

        group label threads =
            if List.isEmpty threads then
                []

            else
                ( label, Html.h3 [ class "chat-group" ] [ text label ] ) :: List.map row threads

        -- In the order of real activity. Keep archived workers in the model
        -- for polling, the nav indicator and direct links.
        rows threads =
            let
                listed =
                    List.filter (\c -> c.settings.archived == m.archived) threads

                shown =
                    case ( m.archived, m.side.only ) of
                        ( False, Just filter ) ->
                            List.filter (Sidebar.matches m.side filter) listed

                        _ ->
                            listed

                ( pinned, recent ) =
                    List.partition (\c -> c.settings.pinned) shown
            in
            if List.isEmpty listed then
                [ ( "empty"
                  , div [ class "chat-none muted" ]
                        [ text
                            (if m.archived then
                                "No archived conversations."

                             else if List.isEmpty threads then
                                "No conversations yet."

                             else
                                "Every conversation is archived."
                            )
                        ]
                  )
                ]

            else if m.archived then
                group "Archived" shown

            else
                group "Pinned" pinned ++ group "Recent" recent
    in
    case m.threads of
        Nothing ->
            Ui.when (m.listError == "") Ui.loading

        Just threads ->
            Keyed.node "div" [ class "chat-list" ] (rows threads)


-- Keep search positions and the selected match stable. Every hit for a
-- thread takes its menu and labels from the same live summary.
searchResults : Sidebar.Config Msg -> Model -> Html Msg
searchResults config m =
    let
        byId =
            Maybe.withDefault [] m.threads |> List.map (\c -> ( c.id, c )) |> Dict.fromList

        row found =
            case Dict.get found.id byId of
                Just c ->
                    Sidebar.hit config
                        m.side
                        (String.join "/" ([ c.id, found.kind ] ++ List.map String.fromInt [ found.message, found.block, found.followup, found.turn ]))
                        c
                        (Html.map Search (Search.result c.settings.archived m.search.selected found))

                Nothing ->
                    Html.map Search (Search.result False m.search.selected found)
    in
    Search.results Search row m.search


sidebarConfig : Shared -> Target -> Model -> Sidebar.Config Msg
sidebarConfig shared target m =
    { send = Side
    , organize = Organize
    , review = ReviewOf
    , clock = shared.clock
    , current =
        case target of
            Thread name ->
                name

            _ ->
                ""
    , draft = \name -> (draftFor (Thread name) m).body /= "" || not (List.isEmpty (imagesFor (Thread name) m))
    , problem =
        \name ->
            case ( Dict.get name m.organizing, Dict.member (url (Thread name)) m.errors ) of
                ( Just (SaveFailed message), _ ) ->
                    "Could not save: " ++ message

                ( _, True ) ->
                    "Check send"

                _ ->
                    ""
    , saving = \name -> Dict.get name m.organizing == Just Saving
    }


status : Conversation -> Html msg
status c =
    let
        tone =
            case c.state of
                "running" ->
                    Ui.Green

                "idle" ->
                    Ui.Muted

                "failed" ->
                    Ui.Red

                _ ->
                    Ui.Orange
    in
    Ui.pill tone [] [ Ui.liveDot tone (c.state == "running"), text c.state ]


threadTitle : Conversation -> Maybe TitleEdit -> Maybe Api.ConversationHit -> Html Msg
threadTitle c editing titleHit =
    let
        heading =
            Html.h1 [ classList [ ( "ellipsis", titleHit == Nothing ) ], title c.title ]
                (Search.highlight titleHit c.title)
    in
    case editing of
        Nothing ->
            div [ class "chat-title" ]
                [ div [ class "row" ]
                    [ back
                    , heading
                    , Ui.btn "ghost" [ id "chat-rename", class "btn-icon", title "Rename", attribute "aria-label" "Rename", onClick (Rename c) ] [ Ui.icon Icon.pencil ]
                    ]
                ]

        Just edit ->
            let
                escape =
                    Html.Events.on "keydown" <|
                        D.map2
                            (\key composing ->
                                if key == "Escape" && not composing then
                                    CancelRename c.id

                                else
                                    NoOp
                            )
                            (D.field "key" D.string)
                            (D.field "isComposing" D.bool)
            in
            Html.form [ class "chat-title", onSubmit (SaveTitle c.id), escape ]
                [ Ui.when (titleHit /= Nothing) heading
                , div [ class "row" ]
                    [ Html.input
                        [ class "input", id "chat-title", attribute "aria-label" "Conversation title"
                        , value edit.value, Html.Attributes.readonly edit.saving, onInput (EditTitle c.id)
                        ] []
                    , Ui.btn "primary" [ type_ "submit", disabled (edit.saving || String.trim edit.value == "") ]
                        [ text (if edit.saving then "Saving…" else "Save") ]
                    , Ui.btn "ghost" [ disabled edit.saving, onClick (CancelRename c.id) ] [ text "Cancel" ]
                    ]
                , Ui.when (edit.error /= "") (warning ("Could not rename: " ++ edit.error))
                ]


threadView : Shared -> Target -> Model -> Html Msg
threadView shared target m =
    case m.detail of
        Nothing ->
            if m.detailError == "" then
                Ui.loading

            else
                warning ("Cannot open conversation: " ++ m.detailError)

        Just d ->
            let
                c =
                    d.conversation

                hit =
                    selection c.id m

                inTitle =
                    Maybe.map .kind hit == Just "title"
            in
            div [ class "chat-thread" ]
                [ div [ class "chat-heading" ]
                    [ threadTitle c (Dict.get c.id m.titles) (if inTitle then hit else Nothing)
                    , div [ class "chat-counts" ] <|
                        span [ class "row", attribute "role" "status" ]
                            [ status c
                            , Ui.when c.settings.archived (span [ class "chat-archived" ] [ text "Archived" ])
                            ]
                            :: Watching.counts shared.clock (Related.workstream (not (Dict.isEmpty m.review.edits)) (Related.index d.workstreams)) (turnHref c.id) d
                            :: [ Lazy.lazy3 related d m.allRelated (not (Dict.isEmpty m.review.edits))
                               , span [ class "grow" ] []
                               , Ui.when (hit /= Nothing) (Ui.btn "ghost" [ onClick BackToResults ] [ text "Back to results" ])
                               , panelToggle "review-toggle" Ui.none m d
                               ]
                    ]
                , Sidebar.since (sidebarConfig shared target m) m.side c
                , Html.node "chat-history"
                    [ class "chat-history", id ("history-" ++ c.id), attribute "tabindex" "0", Html.Events.on "scroll" (reading c.id)
                    , attribute "data-start" (c.id ++ "/" ++ String.fromInt d.omitted.messages)
                    , attribute "data-follow" (if m.atEnd then "true" else "false")
                    ]
                    [ Ui.when (d.omitted.messages > 0) (earlierButton c.id m.loadingEarlier (Dict.member (url target) m.sending))
                    , Lazy.lazy6 history d (replyPreview d m) hit m.marks m.recorded m.cards
                    ]
                , div [ class "chat-latest" ] [ Ui.btn "" [ onClick (Latest c.id) ] [ text "Latest ↓" ] ]
                , div [ class "chat-foot" ]
                    [ Ui.when (m.detailError /= "") (warning ("Showing last update. Refresh failed: " ++ m.detailError))
                    , Html.map Prompts (ChiefPrompts.view shared.clock c.id (c.state == "waiting") m.prompts)
                    , div [ class "chat-status" ]
                        [ progress (Dict.member (url target) m.sending || Dict.member c.id m.choosing || m.detailError /= "") (Maybe.andThen .compaction m.preview) (ChiefPrompts.waiting m.prompts) d
                        , Html.map Prompts (ChiefPrompts.pager m.prompts)
                        ]
                    , panelToggle "review-bar" (Ui.icon Icon.chevronRight) m d
                    , composer target m
                    ]
                ]


turnHref : String -> Int -> String
turnHref name turn =
    url (Thread name) ++ "?turn=" ++ String.fromInt turn


related : ConversationDetail -> AllRelated -> Bool -> Html Msg
related d all editing =
    let
        name =
            d.conversation.id

        before =
            List.filter (\ref -> ref.turn <= d.omitted.turns) (Maybe.withDefault [] all.links)

        missing =
            if d.omitted.related == 0 then
                Related.Complete

            else if all.error /= "" then
                Related.Failed all.error

            else if all.links == Nothing then
                Related.Loading

            else
                Related.Complete
    in
    Related.view (url (Thread name)) (RelatedOpened name) editing missing (before ++ d.related)


earlierButton : String -> Bool -> Bool -> Html Msg
earlierButton name loading busy =
    div [ class "chat-earlier" ]
        -- Not disabled, which would drop the focus of whoever pressed it.
        [ Ui.btn "ghost" [ attribute "aria-disabled" (if loading || busy then "true" else "false"), onClick (ShowEarlier name) ]
            [ text (if loading then "Loading earlier messages…" else "Show earlier messages") ]
        ]


reading : String -> D.Decoder Msg
reading name =
    D.field "target" <|
        D.map3 (\top height total -> Reading name (top + height >= total - 24))
            (D.field "scrollTop" D.float)
            (D.field "clientHeight" D.float)
            (D.field "scrollHeight" D.float)


progress : Bool -> Maybe Compaction -> String -> ConversationDetail -> Html Msg
progress busy compaction waiting d =
    div [ class "chat-progress", attribute "role" "status" ]
        [ case d.conversation.state of
            "running" ->
                span [ class "row" ]
                    (Ui.spinner
                        :: (case compaction of
                                Just c ->
                                    [ text (if c.mode == "auto" then "Auto-compacting context…" else "Compacting context…")
                                    , Ui.when (c.before > 0) (span [ class "muted" ] [ text ("~" ++ Ui.tokenSize c.before ++ " tokens") ])

                                    -- Don't announce every second.
                                    , span [ class "muted", attribute "aria-hidden" "true" ] [ text (String.fromInt c.seconds ++ "s") ]
                                    ]

                                Nothing ->
                                    [ text "Chief is working… Send a follow-up at any time." ]
                           )
                    )

            "waiting" ->
                text waiting

            "paused" ->
                text "Send queues a follow-up. Resume continues this turn."

            "interrupted" ->
                text "Turn interrupted. Check what finished before sending further instructions."

            "failed" ->
                div [ class "chat-failure" ]
                    [ div [ class "chat-warning mono" ] [ text d.error ]
                    , div [ class "row" ]
                        [ Ui.btn "" [ disabled busy, onClick (RetryFailed d.conversation.id d.revision) ] [ text "Retry" ]
                        , text "Resumes the failed step or continues in a new turn if the session ended or you changed the model."
                        ]
                    ]

            _ ->
                Ui.none
        , Ui.when (d.conversation.state /= "failed" && d.error /= "") (warning d.error)
        ]


sendShortcut : Target -> Html.Attribute Msg
sendShortcut target =
    Html.Events.preventDefaultOn "keydown"
        (D.map8
            (\key ctrl alt shift meta composing repeat tag ->
                if key == "Enter" && ctrl && tag /= "A" && not (alt || shift || meta || composing) then
                    ( if repeat then NoOp else Send target, True )

                else
                    ( NoOp, False )
            )
            (D.field "key" D.string)
            (D.field "ctrlKey" D.bool)
            (D.field "altKey" D.bool)
            (D.field "shiftKey" D.bool)
            (D.field "metaKey" D.bool)
            (D.field "isComposing" D.bool)
            (D.field "repeat" D.bool)
            (D.at [ "target", "tagName" ] D.string)
        )


composer : Target -> Model -> Html Msg
composer target m =
    let
        draft =
            draftFor target m

        key =
            url target

        busy =
            Dict.member key m.sending

        fresh =
            case target of
                Thread _ ->
                    False

                _ ->
                    True

        attachment =
            "Attach or paste PNG/JPEG"
    in
    Html.form [ class "chat-composer", onSubmit (Send target), sendShortcut target ]
        [ div [ class "chat-box card" ]
            [ case Dict.get key m.errors of
                Just message ->
                    warning message

                Nothing ->
                    Ui.none
            , Ui.when (m.initiativeError /= "") (warning m.initiativeError)
            , Ui.when (draft.uncertain && not busy) (warning "Outcome unknown. Check the conversation list and messages before trying again.")
            , Ui.when m.storageFailed (warning "Can’t save drafts in this tab. Copy your text before reloading.")
            , Ui.when (fresh && ModelPicker.unsupportedEffort m.models draft.choice)
                (warning "This model doesn’t support the saved effort. Choose Default or another effort before sending.")
            , div [ class "private-gallery" ]
                (List.indexedMap (\i src ->
                    Html.button [ class "private-thumb", type_ "button", disabled busy
                        , onClick (Uploads target (List.take i (imagesFor target m) ++ List.drop (i + 1) (imagesFor target m))) ]
                        [ Html.img [ Html.Attributes.src src, Html.Attributes.alt "Attached image" ] [], span [] [ text "× Remove" ] ]) (imagesFor target m))
            , Ui.growingTextarea draft.body
                ([ attribute "aria-label" "Message to chief", rows 2
                 , placeholder (if fresh then "What’s on your mind?" else "Continue this conversation…")
                 , disabled busy
                 ] ++ Paths.attributes (Complete target) m.paths)
                (Paths.view draft.body m.paths)
            , div [ class "row chat-actions" ]
                [ Html.label [ class "private-upload" ]
                    [ Ui.icon Icon.plus
                    , Html.input [ type_ "file", attribute "multiple" "", attribute "accept" "image/png,image/jpeg", disabled busy
                        , title attachment, attribute "aria-label" attachment, attribute "data-draft" key
                        , Html.Events.on "images" (D.map (\xs -> Uploads target (imagesFor target m ++ xs)) (D.field "detail" (D.list D.string))) ] [] ]
                , case target of
                    Thread name ->
                        let
                            on =
                                Maybe.map (.conversation >> .keepGoing) m.detail == Just True
                        in
                        Watching.switch on (Set.member (name ++ "/keep-going") m.initiative) (SwitchKeepGoing name (not on))

                    _ ->
                        Watching.switch draft.keepGoing busy (Edit target { draft | keepGoing = not draft.keepGoing })
                , span [ class "grow" ] []
                , case control target m of
                    Just action ->
                        let
                            attrs =
                                [ disabled (busy || m.detailError /= ""), onClick (Control action) ]
                        in
                        case action of
                            Pause _ ->
                                Ui.btn "primary" (class "btn-icon" :: title "Interrupt" :: attribute "aria-label" "Interrupt" :: attrs)
                                    [ Ui.icon Icon.square ]

                            _ ->
                                Ui.btn "primary" attrs [ Ui.icon Icon.play, text "Resume" ]

                    Nothing ->
                        Ui.btn "primary"
                            [ type_ "submit", title "Send (Ctrl+Enter)", attribute "aria-keyshortcuts" "Control+Enter"
                            , disabled (busy || not (canSend target m) || (String.trim draft.body == "" && List.isEmpty (imagesFor target m)))
                            ]
                            [ if busy then Ui.spinner else Ui.icon Icon.send, text "Send" ]
                ]
            ]
        , div [ class "chat-settings" ] <|
            case target of
                Thread name ->
                    [ ModelPicker.view (ChooseModel name)
                        { label = "Chief model", busy = not (canChoose name m), saving = Dict.member name m.choosing, canReset = False
                        , search = ModelSearch target, choose = SetModel target
                        }
                        m.models m.modelSearch (threadChoice name m)
                    ]

                _ ->
                    [ a [ class "small", href "/" ] [ text "Start a workstream instead" ]
                    , ModelPicker.view (\choice -> Edit target { draft | choice = choice })
                        { label = "Chief model", busy = busy, saving = False, canReset = True, search = ModelSearch target, choose = SetModel target }
                        m.models m.modelSearch draft.choice
                    ]
        ]


-- Keep trailing receipts below the step being read. Only a confirmation
-- can place a follow-up inside the committed dialogue.
splitReceipts : List Api.Transcript -> ( List Api.Transcript, List Api.Transcript )
splitReceipts messages =
    let
        split reversed tail =
            case reversed of
                item :: rest ->
                    if item.sendState /= "" && item.sendState /= "confirmed" then
                        split rest (item :: tail)

                    else if List.isEmpty tail then
                        ( messages, [] )

                    else
                        ( List.reverse reversed, tail )

                [] ->
                    ( [], tail )
    in
    split (List.reverse messages) []


replyKey : Api.Proposal -> Maybe ReplyKey
replyKey p =
    if p.state == "pending" && p.operation == Api.Draft && p.base == Nothing && Needs.openQuestion p.note
        && p.prerequisite == "" && p.parentTask /= "" && p.parentSince /= "" then
        Just ( p.version, p.parentTask, p.parentSince )
    else
        Nothing


answerAvailability : Model -> Availability
answerAvailability m =
    let
        pendingWrite = Proposals.writing m.review
    in
    case m.savingAnswer of
        Just ( _, ( version, _, _ ) ) -> SavingQuestion version
        Nothing ->
            if not (Dict.isEmpty m.review.edits) then
                Unavailable "Finish your proposal edits first."
            else if m.detailError /= "" then
                Unavailable "Refresh the conversation before saving."
            else if Maybe.map (\d -> List.any pendingWrite d.proposals) m.detail == Just True then
                Unavailable "Waiting for review to finish…"
            else
                Available


changeAnswer : Model -> ReplyKey -> Int -> (Answer -> Answer) -> ( Model, Cmd Msg )
changeAnswer m key slot change =
    if m.savingAnswer /= Nothing then
        ( m, Cmd.none )
    else
        ( { m | answers = Dict.update key (Maybe.withDefault (emptyAnswer slot) >> change >> Just) m.answers }, Cmd.none )


recoverAnswer : ReplyKey -> String -> Dict ReplyKey Answer -> Dict ReplyKey Answer
recoverAnswer key reason =
    Dict.update key (Maybe.map (\a -> { a | recovery = reason }))


answerBody : Answer -> String
answerBody answer =
    String.trim (answer.pick ++ "\n\n" ++ String.trim answer.context)


-- An acceptance alone doesn't confirm an answer. Both reader and inline
-- receipts (or the adjacent decision on return) retire only the same text
-- submitted for this exact accepted revision.
clearRecovery : Api.Note -> Int -> String -> Model -> Model
clearRecovery n questionRev answer m =
    let
        clear p drafts =
            if p.state == "accepted" && p.note.id == n.id && p.note.createdAtRaw == n.createdAtRaw && p.note.rev == questionRev then
                Dict.filter (\( version, _, _ ) a -> version /= p.acceptedFrom || a.slot /= p.slot || answerBody a /= answer) drafts
            else
                drafts
    in
    { m | answers = List.foldl clear m.answers (Maybe.map .proposals m.detail |> Maybe.withDefault []) }


draftControls : Dict ReplyKey Answer -> Availability -> Api.Proposal -> ReplyKey -> Html Msg
draftControls drafts availability p key =
    let
        ( version, path, since ) = key
        group = version ++ ":" ++ path ++ ":" ++ since
        n = p.note
        selected = Dict.get key drafts
        answer = Maybe.withDefault (emptyAnswer p.slot) selected
        field =
            Html.textarea
                [ class "input", rows 2, attribute "aria-label" "Answer", value answer.context
                , placeholder (if answer.pick == "" then "Write your answer…" else "Add context (optional)…")
                , onInput (AnswerContext key p.slot)
                ] []
    in
    Keyed.node "div" []
        [ ( group, Html.fieldset [ disabled (availability /= Available) ]
              [ div [ class "small" ]
                    [ text ("Save answer records this question under /" ++ path ++ " and then answers it. This can steer unfinished work. Done stays done. No chat message.") ]
              , Ui.when (List.isEmpty n.options && n.recommended /= "")
                    (div [ class "hint" ] [ text ("Recommended: " ++ n.recommended) ])
              , Needs.labeledChoices "Save answer" group (if n.options == [] then [] else n.options ++ [ "" ]) n.recommended (Maybe.map .pick selected)
                    (PickAnswer key p.slot) field (SaveQuestion key True) (answerBody answer == "")
              , div [ class "small" ] [ text (if n.blocking then "Blocks this task until answered" else "Nonblocking") ]
              , case availability of
                    SavingQuestion active ->
                        Ui.when (version == active) (div [ class "small muted" ] [ text "Saving question and answer…" ])
                    Unavailable message -> div [ class "small muted" ] [ text message ]
                    Available -> Ui.none
              ]
          )
        ]


-- Never infer acceptance from refreshed detail. Only the response to the
-- owner's exact Save answer attempt can authorize the second request.
afterAcceptance : Int -> Api.Proposal -> Result Api.Error Api.Proposal -> ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
afterAcceptance attempt draft result ( m, cmd ) =
    case m.savingAnswer of
        Just ( pending, key ) ->
            if pending /= attempt || replyKey draft /= Just key then
                ( m, cmd )
            else
                let
                    done = { m | savingAnswer = Nothing }
                in
                case ( result, Dict.get key m.answers ) of
                    ( Ok saved, Just answer ) ->
                        if saved.state == "accepted" && saved.acceptedFrom == draft.version && saved.note.id == draft.note.id && Needs.openQuestion saved.note then
                            saveAcceptedAnswer key saved answer ( done, cmd )
                        else
                            ( done, cmd )

                    ( Err _, _ ) ->
                        ( { done | answers = recoverAnswer key "Acceptance wasn’t confirmed. Your answer was not sent." done.answers }, cmd )

                    _ -> ( done, cmd )

        Nothing -> ( m, cmd )


saveAcceptedAnswer : ReplyKey -> Api.Proposal -> Answer -> ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
saveAcceptedAnswer key saved answer ( m, cmd ) =
    let
        n = saved.note

        -- Acceptance is already an authoritative read. Keep the receipt
        -- reachable even if the subsequent note refresh fails.
        anchor old =
            case old of
                Just entry -> Just { entry | question = Just n }
                Nothing -> Just { emptyRecord | question = Just n, result = Just (Ok n) }
    in
    case Needs.answerAccepted n answer.pick answer.context m.cards of
        Nothing -> ( m, cmd )
        Just ( cards, send ) ->
            ( { m | cards = cards, answers = Dict.remove key m.answers, recorded = Dict.update n.id anchor m.recorded }
            , Cmd.batch [ cmd, Cmd.map (AnswerResult m.questionSerial n.id) send ]
            )


-- The ledger can change without any change to this conversation. Resolve
-- questions independently; never submit a historical proposal as current.
-- Related lists every reference, but only a saved proposal or an explicit
-- call (see askedHere) asks for an answer.
questionPaths : ConversationDetail -> Set String
questionPaths d =
    d.proposals
        |> List.filter savedQuestion
        |> List.map (.note >> .id)
        |> Set.fromList
        |> Set.union (askedHere d)


savedQuestion : Api.Proposal -> Bool
savedQuestion p =
    p.state == "accepted" && p.operation == Api.Draft && p.note.kind == "QUESTION"


-- Questions whose one live form is at a confirmed call, not at a proposal.
askedHere : ConversationDetail -> Set String
askedHere d =
    d.messages
        |> List.concatMap .blocks
        |> List.filterMap .asked
        |> List.filter (not << .later)
        |> List.map .path
        |> Set.fromList


-- Discover anchors once. The normal conversation poll (including every
-- running checkpoint) must not trigger full note-history reads.
loadQuestions : ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
loadQuestions ( m, cmd ) =
    let
        add path ( model, pending ) =
            let
                entry = Dict.get path model.recorded |> Maybe.withDefault emptyRecord
            in
            if entry.result == Nothing && not entry.loading then
                refreshQuestion path ( { model | recorded = Dict.insert path entry model.recorded }, pending )
            else
                ( model, pending )
    in
    case m.detail of
        Just d -> Set.foldl add ( m, cmd ) (questionPaths d)
        Nothing -> ( m, cmd )


refreshQuestion : String -> ( Model, Cmd Msg ) -> ( Model, Cmd Msg )
refreshQuestion path ( m, cmd ) =
    case Dict.get path m.recorded of
        Nothing -> ( m, cmd )
        Just entry ->
            if entry.loading then
                ( { m | recorded = Dict.insert path { entry | again = True } m.recorded }, cmd )
            else
                ( { m | recorded = Dict.insert path { entry | loading = True } m.recorded }
                , Cmd.batch [ cmd, Api.getNote path (GotQuestion m.questionSerial path) ]
                )


answerAnchor : Needs.Model -> Recorded -> Maybe Api.Note
answerAnchor cards entry =
    entry.question |> Maybe.andThen (\n -> if Needs.showingAnswer cards n then Just n else Nothing)


-- The proposal above this card is historical. The owner may have
-- answered a revised question, and the decision may since have changed.
recordedDecision : Bool -> Maybe Api.Note -> Api.Note -> Maybe Api.Note -> Html msg
recordedDecision editing accepted current answer =
    let
        original = Maybe.map .rev accepted |> Maybe.withDefault 0
        link = NoteRef.link current.kind current.id
    in
    case answer of
        Just r ->
            if r.rev <= original then
                link
            else
                div []
                    [ Ui.when (r.rev /= original + 1)
                        (div [ class "answered-question" ]
                            [ div [ class "small muted" ] [ text ("Question answered · r" ++ String.fromInt (r.rev - 1)) ]
                            , Prose.prose editing (Related.index []) r.answeredQuestion
                            , Images.gallery r.images
                            ])
                    , div [ class "small" ] [ text ("Answered · r" ++ String.fromInt r.rev) ]
                    , div [ class "answer-quote" ] [ Ui.textLines r.text ]
                    , div [ class "small" ]
                        [ link
                        , Ui.when (r.rev < current.rev) (text (" · Decision updated since · r" ++ String.fromInt current.rev))
                        ]
                    ]

        Nothing -> link


recordedControls : Bool -> Dict String Recorded -> Needs.Model -> Maybe Api.Note -> String -> Html Msg
recordedControls editing recorded cards accepted path =
    let
        -- Match the submitted question even if the live read already
        -- contains a decision. Never attach its receipt to another instance.
        display entry =
            case answerAnchor cards entry of
                Just n -> Just (Ok n)
                Nothing -> entry.result
    in
    case Dict.get path recorded |> Maybe.andThen display of
        Nothing -> text "Checking question…"
        Just (Err e) ->
            div []
                [ warning ("Can’t refresh /" ++ path ++ ": " ++ e.message)
                , Ui.btn "" [ onClick (RefreshQuestions path) ] [ text "Retry question" ]
                ]
        Just (Ok n) ->
            if n.id /= path || Maybe.map (\old -> old.createdAtRaw /= n.createdAtRaw) accepted == Just True then
                warning "The original question is no longer here."
            else
                div [ class "recorded-question", attribute "data-question" path ]
                    [ if Needs.showingAnswer cards n then
                        Ui.none
                      else if Needs.openQuestion n then
                        div []
                            [ Ui.when (Maybe.map .rev accepted /= Just n.rev)
                                (div [] [ NoteRef.link n.kind n.id, Prose.note editing n, Images.gallery n.images ])
                            , case Dict.get path recorded |> Maybe.andThen .interrupted of
                                Just ( created, submitted ) ->
                                    Ui.when (created == n.createdAtRaw)
                                        (div [ class "need-warn" ]
                                            [ text "You left while this answer was sending. Check the question before retrying."
                                            , Ui.textLines submitted
                                            ])

                                Nothing -> Ui.none
                            , Ui.when (List.isEmpty n.options && n.recommended /= "")
                                (div [ class "hint" ] [ text ("Recommended: " ++ n.recommended) ])
                            , div [ class "small" ]
                                [ text ((if accepted == Nothing then "Recorded" else "Saved for later here") ++ " · r" ++ String.fromInt n.rev ++ (if n.blocking then " · Blocking" else "") ++ ". Answering records a decision and can steer unfinished work. Done stays done. No chat message.") ]
                            ]
                      else if n.kind == "DECISION" then
                        recordedDecision editing accepted n (Dict.get path recorded |> Maybe.andThen .answer)
                      else
                        div [ class "small" ] [ NoteRef.link n.kind path, text " · No longer open" ]
                    , Html.map (RecordedAnswer path) (Needs.inlineAnswer editing (Maybe.map .rev accepted == Just n.rev) cards n)
                    ]


history : ConversationDetail -> Maybe Preview -> Maybe Api.ConversationHit -> Marks -> Dict String Recorded -> Needs.Model -> Html Msg
history d preview selected marks recorded cards =
    let
        name = d.conversation.id
        messages = d.messages
        hit =
            Maybe.andThen (locateHit d) selected

        ( saved, receipts ) =
            if preview == Nothing then ( messages, [] ) else splitReceipts messages

        omitted =
            d.omitted
    in
    div [ class "chat-transcript" ]
        [ Lazy.lazy6 committed d saved hit marks recorded cards
        , case preview of
            Just frame ->
                let
                    tools =
                        Ui.when (frame.tools > 0)
                            (div [ class "small muted" ] [ text (count frame.tools "tool call") ])
                in
                div [ class "chat-preview chat-message" ]
                    (Html.strong [] [ text "Chief" ] :: List.map Tuple.second (reply nothingHere name marks.editing (Related.index []) (List.map (Located Nothing "") frame.blocks)) ++ [ tools ])

            Nothing ->
                Ui.none
        , if List.isEmpty receipts then
            Ui.none

          else
            -- Search positions count the entire detail, not the live preview.
            committed { d | proposals = [], related = [], watches = [], omitted = { omitted | followups = omitted.followups + List.length (List.filter (.sendState >> (/=) "") saved) } } receipts
                (Maybe.map (\h -> { h | message = h.message - List.length saved }) hit) marks recorded cards
        ]


focusTurn : String -> Int -> Cmd Msg
focusTurn name turn =
    revealChat (turnId name turn)


turnId : String -> Int -> String
turnId name turn =
    "turn-" ++ name ++ "-" ++ String.fromInt turn


questionId : String -> String
questionId path =
    "question-" ++ path


committed : ConversationDetail -> List Api.Transcript -> Maybe Api.ConversationHit -> Marks -> Dict String Recorded -> Needs.Model -> Html Msg
committed d messages hit marks recorded cards =
    let
        editing = marks.editing
        name = d.conversation.id
        proposals = d.proposals
        paths =
            Related.index d.related

        -- As Fab's own events, watches and decisions name them.
        workstream =
            Related.workstream editing (Related.index d.workstreams)

        followup item located =
            let
                label =
                    if item.ref == "" then "You" else "You · " ++ item.ref

                body =
                    dialogue editing (if item.sendState == "confirmed" then paths else Related.index []) located
            in
            case item.sendState of
                "pending" ->
                    article True (label ++ " · Pending") [ body ]

                "confirmed" ->
                    article True (label ++ " · Confirmed") [ body ]

                "interrupted" ->
                    article True (label ++ " · Interrupted") [ body, warning "Discarded before the chief read it. Resume won’t resend it." ]

                _ ->
                    article True label [ body, warning "Delivery uncertain. Check before sending again." ]

        atCalls =
            askedHere d

        question { path, how, later } =
            if later then
                movedQuestion d atCalls path
            else
                Keyed.node "section" [ class "chat-document" ]
                    [ ( path
                      , div []
                            [ div [ class "small muted", id (questionId path), attribute "tabindex" "-1" ]
                                [ text (if how == "recorded" then "Recorded here" else "Presented by the chief") ]
                            , recordedControls editing recorded cards Nothing path
                            ]
                      )
                    ]

        reference =
            ProposalView.reference openDraft marks.open (\slot -> ProposalView.stateView (Dict.get slot marks.states |> Maybe.withDefault ""))

        here =
            { asked = .asked >> Maybe.map question
            , proposal = \version -> List.filter (\p -> p.version == version) proposals |> List.head
            , reference = reference
            }

        -- A deletion, or a call whose result was lost: at the end of the turn
        -- that made it.
        refs turn placed =
            if turn <= d.omitted.turns then
                []

            else
                let
                    ( first, again ) =
                        List.filter (\p -> List.member turn p.turns && not (Set.member p.slot placed)) proposals
                            |> List.partition (\p -> List.minimum p.turns == Just turn)

                    line verb ps =
                        if List.isEmpty ps then [] else [ ( "refs-" ++ verb ++ String.fromInt turn, reference verb ps ) ]
                in
                line "Proposed" first
                    ++ line "Updated" again
                    ++ (List.filter (\w -> w.turn == turn) d.watches
                            |> List.map (\w -> ( "watch-" ++ String.fromInt w.id, Watching.card workstream (turnHref name) w ))
                       )

        -- Anchor even when a tool result never made it to the transcript.
        append row { turn, sends, rows, placed } =
            case row of
                Input state (Just event) body _ ->
                    let
                        stopped =
                            if List.member state [ "failed", "interrupted" ] then " · turn " ++ state else ""

                        -- The words themselves, for a search hit in them.
                        told =
                            Html.details (class "chat-activity" :: (if body.hit == Nothing then [] else [ attribute "open" "" ]))
                                [ Html.summary [ onClick (Reading name False) ] [ Ui.icon Icon.chevronRight, text "What the chief was told" ]
                                , Html.pre [ class "chat-code" ] (Search.highlight body.hit body.content.text)
                                ]
                    in
                    { turn = turn + 1, sends = sends, placed = Set.empty
                    , rows =
                        ( turnId name (turn + 1)
                        , Html.article [ id (turnId name (turn + 1)), class "chat-message fab-event chat-source", attribute "tabindex" "-1" ]
                            (Watching.event workstream (turnHref name) d.watches (turn + 1) stopped event ++ [ told ])
                        )
                            :: List.reverse (refs turn placed)
                            ++ rows
                    }

                Input state Nothing body images ->
                    let
                        label =
                            if List.member state [ "failed", "interrupted" ] then "You · turn " ++ state else "You"

                        owner =
                            Html.article [ id (turnId name (turn + 1)), class "chat-message mine chat-source", attribute "tabindex" "-1" ]
                                [ Html.strong [] [ text label ], dialogue editing paths body, Images.gallery images ]
                    in
                    { turn = turn + 1, sends = sends, placed = Set.empty, rows = ( turnId name (turn + 1), owner ) :: List.reverse (refs turn placed) ++ rows }

                -- Follow-ups do not advance proposal or source turn numbers.
                Followup item located ->
                    { turn = turn, sends = sends + 1, placed = placed, rows = ( "send-" ++ String.fromInt (sends + 1), followup item located ) :: rows }

                Reply blocks ->
                    let
                        ( before, rest ) =
                            leadingSummaries blocks

                        dividers =
                            List.map (\b -> ( "summary-" ++ b.at, compactedDivider )) before

                        key =
                            "reply-" ++ String.fromInt turn ++ "-" ++ String.fromInt sends

                        chief =
                            Keyed.node "article" [ class "chat-message" ]
                                (( "label", Html.strong [] [ text "Chief" ] ) :: reply here name editing paths rest)
                    in
                    { turn = turn, sends = sends
                    , placed = List.filterMap (.content >> .activity >> proposalVersion >> Maybe.andThen here.proposal) blocks |> List.foldl (.slot >> Set.insert) placed
                    , rows = if List.isEmpty rest then dividers ++ rows else ( key, chief ) :: dividers ++ rows
                    }

        shown =
            List.foldl append { turn = d.omitted.turns, sends = d.omitted.followups, rows = [], placed = Set.empty }
                (List.foldr (collect d.omitted.messages hit) [] (List.indexedMap Tuple.pair messages))
    in
    Keyed.node "div" [] (List.reverse shown.rows ++ refs shown.turn shown.placed)


-- One before the chief has said anything isn't part of what it said.
leadingSummaries : List Located -> ( List Located, List Located )
leadingSummaries blocks =
    case blocks of
        b :: rest ->
            if b.content.kind == "SUMMARY" then
                Tuple.mapFirst ((::) b) (leadingSummaries rest)

            else
                ( [], blocks )

        [] ->
            ( [], [] )


compactedDivider : Html msg
compactedDivider =
    div [ class "chat-divider" ] [ text "Context compacted" ]


article : Bool -> String -> List (Html msg) -> Html msg
article mine label content =
    Html.article [ class "chat-message", classList [ ( "mine", mine ) ] ]
        (Html.strong [] [ text label ] :: content)


-- at is the block's position in the whole conversation, as a key.
type alias Located =
    { hit : Maybe Api.ConversationHit, at : String, content : Api.Block }


dialogue : Bool -> Related.Index -> Located -> Html Msg
dialogue editing paths b =
    case b.hit of
        Just _ ->
            div [ class "prose" ] (Search.highlight b.hit b.content.text)

        Nothing ->
            Lazy.lazy3 prose editing paths b.content.text


type Row
    = Input String (Maybe Api.FabEvent) Located (List Images.Image)
    | Followup Api.Transcript Located
    | Reply (List Located)


{-| A turn starts with the owner's input, or a Fab event. Subsequent USER messages carrying
results are part of the same reply, as are all the assistant steps.
-}
collect : Int -> Maybe Api.ConversationHit -> ( Int, Api.Transcript ) -> List Row -> List Row
collect omitted selected ( i, item ) rows =
    let
        role =
            String.toUpper item.role

        add ( j, b ) rest =
            let
                hit =
                    selected |> Maybe.andThen (\h -> if h.message == i && h.block == j then Just h else Nothing)

                located =
                    Located hit (String.fromInt (omitted + i) ++ "." ++ String.fromInt j) b
            in
            if role == "USER" && b.kind == "TEXT" then
                if item.sendState /= "" then
                    Followup item located :: rest

                else
                    Input item.turnState item.event located item.images :: rest

            else if List.member b.kind [ "TEXT", "THINKING" ] && String.trim b.text == "" then
                rest

            else
                case rest of
                    (Reply blocks) :: tail ->
                        Reply (located :: blocks) :: tail

                    _ ->
                        Reply [ located ] :: rest
    in
    if role == "SYSTEM" then
        rows

    else if role == "SUMMARY" then
        add ( 0, Api.Block "SUMMARY" "" "" "" "" False Nothing Nothing ) rows

    else if List.isEmpty item.blocks then
        add ( 0, Api.Block "TEXT" item.text "" "" "" False Nothing Nothing ) rows

    else
        List.foldr add rows (List.indexedMap Tuple.pair item.blocks)


type alias Entry =
    { block : Located, results : List Located }


proposalVersion : Maybe Api.ToolActivity -> Maybe String
proposalVersion activityInfo =
    case activityInfo of
        Just (Api.Proposed version _) -> Just version
        _ -> Nothing


-- What stands in the thread for a call, besides its details.
type alias Here =
    { asked : Api.Block -> Maybe (Html Msg)
    , proposal : String -> Maybe Api.Proposal
    , reference : String -> List Api.Proposal -> Html Msg
    }


nothingHere : Here
nothingHere =
    Here (always Nothing) (always Nothing) (\_ _ -> Ui.none)


{-| What a run of calls proposed, one line each however often it was changed.
-}
proposed : Here -> List Entry -> List (Html Msg)
proposed here entries =
    let
        add entry seen =
            case entry.block.content.activity of
                Just (Api.Proposed version revised) ->
                    case here.proposal version of
                        Just p ->
                            if List.any (\( _, x ) -> x.slot == p.slot) seen then seen else seen ++ [ ( revised, p ) ]

                        Nothing ->
                            seen

                _ ->
                    seen

        ( again, first ) =
            List.foldl add [] entries |> List.partition Tuple.first

        line verb ps =
            if List.isEmpty ps then [] else [ here.reference verb (List.map Tuple.second ps) ]
    in
    line "Proposed" first ++ line "Updated" again


{-| Pair within the reply before splitting at prose. Record the position of
an actual call, not just its name: results can arrive out of order. Unmatched
blocks stay visible and don't invent calls.
-}
reply : Here -> String -> Bool -> Related.Index -> List Located -> List ( String, Html Msg )
reply here name editing paths blocks =
    let
        pair ( i, located ) ( calls, matches, entries ) =
            let
                b =
                    located.content

                keep =
                    ( i, located ) :: entries
            in
            if b.kind == "TOOL_CALL" && b.callId /= "" then
                ( Dict.insert b.callId i calls, matches, keep )

            else if b.kind == "TOOL_RESULT" then
                case Dict.get b.callId calls of
                    Just index ->
                        ( calls, Dict.update index (\old -> Just (located :: Maybe.withDefault [] old)) matches, entries )

                    Nothing ->
                        ( calls, matches, keep )

            else
                ( calls, matches, keep )

        ( _, results, reversed ) =
            List.foldl pair ( Dict.empty, Dict.empty, [] ) (List.indexedMap Tuple.pair blocks)

        flush pending rows =
            case pending of
                [] ->
                    rows

                { block } :: _ ->
                    List.indexedMap (\i row -> ( "work-" ++ block.at ++ "-" ++ String.fromInt i, row )) (proposed here pending ++ activity name editing paths pending) ++ rows

        render ( i, b ) ( pending, rows ) =
            if b.content.kind == "TEXT" then
                ( [], ( b.at, dialogue editing paths b ) :: flush pending rows )

            else if b.content.kind == "SUMMARY" then
                ( [], ( b.at, compactedDivider ) :: flush pending rows )

            else
                let
                    entry = Entry b (Dict.get i results |> Maybe.withDefault [] |> List.reverse)
                in
                case here.asked b.content of
                    Just doc -> ( [ entry ], ( b.at, doc ) :: flush pending rows )
                    Nothing -> ( entry :: pending, rows )

        ( first, rest ) =
            List.foldl render ( [], [] ) reversed
    in
    flush first rest


count : Int -> String -> String
count n noun =
    String.fromInt n ++ " " ++ noun ++ (if n == 1 then "" else "s")


actionRow : Bool -> Related.Index -> String -> String -> String -> Html Msg
actionRow editing paths verb path target =
    let
        row label object =
            div [ class "chat-action" ] [ Ui.icon Icon.check, text (label ++ " · "), object ]

        -- The icon names the target, but not what was answered there.
        shortLabel =
            case String.words verb of
                [ action, noun ] -> if noun == target then action else verb
                _ -> verb
    in
    case Related.actionLink editing paths path target of
        Just link ->
            row shortLabel link

        Nothing ->
            row verb (text path)


activity : String -> Bool -> Related.Index -> List Entry -> List (Html Msg)
activity name editing paths entries =
    let
        calls =
            List.filter (\entry -> entry.block.content.kind == "TOOL_CALL") entries

        classify entry ( changes, counts, other ) =
            case entry.block.content.activity of
                Just (Api.Changed verb path target) ->
                    ( actionRow editing paths verb path target :: changes, counts, other )

                Just (Api.Read kind) ->
                    ( changes, Dict.update kind (Maybe.withDefault 0 >> (+) 1 >> Just) counts, other )

                Just (Api.Proposed _ _) ->
                    ( changes, counts, other )

                _ ->
                    ( changes, counts, other + 1 )

        ( actions, reads, remaining ) =
            List.foldr classify ( [], Dict.empty, 0 ) calls

        summary =
            if Dict.isEmpty reads && List.isEmpty actions && remaining > 0 then
                "Worked through " ++ count remaining "tool call"

            else if Dict.isEmpty reads && remaining == 0 then
                "Tool details"

            else
                let
                    byKind =
                        Dict.toList reads |> List.map (\( kind, n ) -> count n kind)
                in
                [ if List.isEmpty byKind then "" else "Read " ++ String.join ", " byKind
                , if remaining == 0 then "" else count remaining "other tool call"
                ]
                    |> List.filter ((/=) "")
                    |> String.join " · "

        errors =
            entries
                |> List.concatMap (\entry -> entry.block :: entry.results)
                |> List.filter (\b -> b.content.kind == "TOOL_RESULT" && b.content.errored)
                |> List.length

        details =
            List.map (entryView name) entries
    in
    if List.isEmpty calls then
        details

    else
        actions
            ++ [ Html.details [ class "chat-activity" ]
                    (Html.summary [ onClick (Reading name False) ]
                        [ Ui.icon Icon.chevronRight
                        , text summary
                        , Ui.when (errors > 0) (span [ class "errored" ] [ text (" · " ++ count errors "error") ])
                        ]
                        :: details
                    )
               ]


entryView : String -> Entry -> Html Msg
entryView name { block, results } =
    let
        literal b =
            let
                hit =
                    if Maybe.map .kind b.hit == Just "tool" then Nothing else b.hit
            in
            Html.pre [] (Search.highlight hit (String.join "\n" (List.filter ((/=) "") [ b.content.arguments, b.content.text ])))

        nameHit =
            if Maybe.map .kind block.hit == Just "tool" then block.hit else Nothing

        detail kind label body =
            Html.details [ class ("chat-detail " ++ kind) ]
                (Html.summary [ onClick (Reading name False) ] (Ui.icon Icon.chevronRight :: Search.highlight nameHit label) :: body)

        output result =
            div []
                [ if result.content.errored then span [ class "errored" ] [ text "Error" ] else text "Result"
                , literal result
                ]

        tool =
            if block.content.toolName == "" then "Tool call" else block.content.toolName
    in
    case block.content.kind of
        "THINKING" ->
            detail "reasoning" "Reasoning" [ literal block ]

        "TOOL_CALL" ->
            let
                failed =
                    List.any (.content >> .errored) results
            in
            detail (if failed then "errored" else "")
                (if failed then tool ++ " · Error" else tool)
                (if tool == "answerPrompt" then
                    [ div [] [ text (if List.isEmpty results then "No result recorded" else "Private prompt") ] ]

                 else if List.isEmpty results then
                    [ div [] [ text "Arguments", literal block ], div [] [ text "No result recorded" ] ]

                 else
                    div [] [ text "Arguments", literal block ] :: List.map output results
                )

        "TOOL_RESULT" ->
            detail (if block.content.errored then "errored" else "")
                ((if block.content.errored then "Error " else "Result ") ++ block.content.callId)
                [ literal block ]

        _ ->
            detail "" block.content.kind [ literal block ]
