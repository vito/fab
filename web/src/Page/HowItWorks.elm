module Page.HowItWorks exposing (Model, Msg, init, update, view)

{-| Local-only illustration. Keep these scenes and routes in step with the
product; see web/e2e/tests/lifecycle.spec.mjs and the lifecycle walkthrough in
.agents/skills/fab-ui/SKILL.md.
-}

import Api exposing (Note)
import Dict
import Html exposing (Html, button, div, h1, span, strong, text)
import Html.Attributes exposing (attribute, class, classList, disabled, style, title)
import Html.Events exposing (onClick)
import Icon
import Json.Encode as Encode
import Needs
import NoteRef
import NoteView
import NoteReader
import Page.Conversations as Chat
import Process
import Svg
import Svg.Attributes as S
import Task
import Time
import Ui exposing (Tone(..))


type Scene
    = Conversations
    | Scopes
    | Notes
    | Inspect Note
    | Schema Note Bool
    | Unblock
    | Anatomy
    | Workstreams


-- Stills, not a second factory. A frame without an automatic successor
-- stays put until the reader acts on the card or switches scenarios.


type Step
    = Intake
    | Build
    | CleanBuild
    | Block
    | Repair
    | Pass
    | Opening String
    | Draft String
    | Merged
    | Done
    | Reopened
    | Failed
    | Abandoned
    | Waiting
    | Resumed String
    | Capped
    | Incomplete
    | Closed


type alias Model =
    { scene : Scene
    , formatPick : String
    , builderPick : String
    , answer : String
    , connections : Bool
    , history : Bool
    , frames : List Step
    , paused : Bool
    , inspecting : Maybe String
    , accepted : Bool
    , edit : Maybe String
    , proposal : Note
    , repo : String
    , scope : String
    , generation : Int
    }


init : Model
init =
    { scene = Conversations, answer = "", formatPick = question.recommended, builderPick = "", connections = False, history = False
    , frames = [], paused = False, inspecting = Nothing, accepted = False
    , edit = Nothing, proposal = export, repo = "", scope = "atlas", generation = 0
    }


type Msg
    = Choose Model
    | Elapsed Int Step


automatic : Step -> Maybe Step
automatic step =
    case step of
        Intake -> Just Build
        Build -> Just Block
        CleanBuild -> Just Pass
        Block -> Just Repair
        Repair -> Just Pass
        Pass -> Just (Opening "PASS")
        Opening result -> Just (Draft result)
        Merged -> Just Done
        Reopened -> Just Pass
        Resumed _ -> Just Pass
        _ -> Nothing


advance : Model -> Step -> Model
advance m target =
    { m | scene = Workstreams, frames = target :: m.frames }


update : Msg -> Model -> ( Model, Cmd Msg )
update msg current =
    let
        show target =
            let
                m = { target | generation = current.generation + 1 }
            in
            case ( m.scene, m.frames ) of
                ( Workstreams, step :: _ ) ->
                    case automatic step of
                        Just next ->
                            if not m.paused && m.inspecting == Nothing then
                                ( m, Process.sleep 3400 |> Task.perform (always (Elapsed m.generation next)) )
                            else
                                ( m, Cmd.none )

                        Nothing -> ( m, Cmd.none )

                _ -> ( m, Cmd.none )
    in
    case msg of
        Choose target -> show target
        Elapsed generation next ->
            if current.generation == generation then
                show (advance current next)
            else
                ( current, Cmd.none )


export : Note
export =
    { id = "atlas/export", scope = "atlas", kind = "TASK", text = "Export orders", status = "OPEN"
    , rev = 1, by = "AGENT", agent = "", images = [], files = [], answeredQuestion = "", labels = [], citation = "", links = [], evidenceUrls = Dict.empty, evidence = [], options = [], recommended = ""
    , createdAtRaw = "", createdAt = 60000, updatedAt = 60000, design = False, workstream = False, ready = False
    , blocking = False, blocked = False, blockedOn = [], blockedBy = [], context = [], blocks = [], leverage = 0
    }


question : Note
question =
    { export | id = "atlas/export/format", scope = export.id, kind = "QUESTION", blocking = True, design = True
        , text = "Which format?", options = [ "CSV", "JSON" ], recommended = "CSV" }


sample : Note
sample =
    { export | id = "atlas/export/sample", scope = export.id, kind = "RESULT"
        , text = "3 of 120 sample orders were cancelled.", evidence = [ "check:sample" ] }


cancelledId : String
cancelledId =
    "atlas/export/cancelled"


exampleBranch : Model -> String
exampleBranch m =
    "fab/atlas/export/1-" ++ Ui.slug (taskAt m).text


builderQuestion : Model -> Note
builderQuestion m =
    { question | id = cancelledId, text = "Include cancelled orders?", options = [ "Yes", "No" ], recommended = ""
        , labels = [ "branch:" ++ exampleBranch m ] }


answeredNote : Note -> String -> Note
answeredNote n choice =
    { n | kind = "DECISION", rev = 2, by = "USER", text = choice, answeredQuestion = n.text, blocking = False, design = False, options = [], recommended = "" }


-- The timeline is newest first. All four chapters look at this same
-- snapshot, including when scrubbing back through the example.
builderNote : Model -> Maybe Note
builderNote m =
    let
        cancelled = builderQuestion m
        find frames =
            case frames of
                Waiting :: _ -> Just cancelled
                Resumed choice :: _ -> Just (answeredNote cancelled choice)
                _ :: rest -> find rest
                [] -> Nothing
    in
    find m.frames


taskAt : Model -> Note
taskAt m =
    let
        -- Jumping ahead previews a recorded task without accepting a draft.
        original = if m.accepted then m.proposal else export
        -- Choosing a repo changes the labels, so adoption writes a revision.
        n = { original | by = "USER", labels = [ "repo:" ++ m.repo ], rev = if List.member Reopened m.frames then 4 else 2 }
        evidence = (pulls m.frames).merged |> List.map (\num -> m.repo ++ "#" ++ String.fromInt num)
    in
    case m.frames of
        Done :: _ -> { n | status = "DONE", rev = n.rev + 1, evidence = evidence }
        Abandoned :: _ -> { n | status = "DROPPED", rev = n.rev + 1 }
        Waiting :: _ -> { n | blocked = True, blockedOn = [ cancelledId ] }
        [] -> { original | ready = m.answer /= "", blocked = m.answer == "", blockedOn = if m.answer == "" then [ question.id ] else [] }
        _ -> n


-- Reopening a closed PR keeps its number. Opening a replacement or
-- steering after a merge needs a new one. Done confirms the merge, even
-- when jumping straight to the “Steer after merge” scenario.
pulls : List Step -> { number : Int, merged : List Int }
pulls frames =
    case frames of
        [] -> { number = 42, merged = [] }
        step :: rest ->
            let
                prior = pulls rest
                fresh = { prior | number = prior.number + 1 }
            in
            case ( step, rest ) of
                ( Opening _, Closed :: _ ) -> fresh
                ( Reopened, _ ) -> fresh
                ( Done, _ ) -> { prior | merged = prior.merged ++ [ prior.number ] }
                _ -> prior


formatNote : Model -> Note
formatNote m =
    if m.answer == "" then question else answeredNote question m.answer


view : Model -> { title : String, body : List (Html Msg) }
view m =
    let
        work = { m | scene = Workstreams }

        tab label active target =
            button [ classList [ ( "selected", active ) ], onClick target, pressed active ] [ text label ]
        working = m.scene == Workstreams
        aside title_ body =
            Html.details [ class "card small", style "padding" "12px 16px", style "margin-bottom" "10px" ]
                (Html.summary [] [ strong [] [ text title_ ] ] :: body)
        verb icon name does =
            Html.p [] [ Ui.icon icon, strong [] [ text (" " ++ name) ], text (" " ++ does) ]
        onward label target = Ui.btn "ghost" [ class "onward", onClick target ] [ text ("Next: " ++ label), Ui.icon Icon.arrowRight ]
    in
    { title = "How it works · fab"
    , body =
        [ Html.map Choose <|
            div [ class "guide" ]
                [ div [ class "guide-nav" ]
                    [ h1 [] [ text "How it works" ]
                    , div [ class "chapters" ]
                        [ tab "Conversations" (m.scene == Conversations) { m | scene = Conversations }
                        , tab "Scopes" (m.scene == Scopes) { m | scene = Scopes }
                        , tab "Notes" (not working && not (List.member m.scene [ Conversations, Scopes ])) { m | scene = Notes }
                        , tab "Workstreams" working work
                        ]
                    , div [ class "row" ] [ text (if m.scene /= Conversations && not m.accepted then "Local preview" else "Local example"), Ui.btn "ghost" [ onClick init, attribute "aria-label" "Reset example", title "Reset example" ] [ Ui.icon Icon.refreshCw ] ]
                    ]
                , div [ class "paper" ]
                    [ case m.scene of
                        Conversations -> conversation m
                        Scopes -> scopes m
                        Notes -> kinds m
                        Inspect n -> inspector m n Nothing
                        Schema n previous -> inspector m n (Just previous)
                        Unblock -> pair m
                        Anatomy -> inspector m (formatNote m) Nothing
                        Workstreams ->
                            case m.frames of
                                [] -> launch m
                                step :: _ -> graph m step
                    ]
                , case m.scene of
                    Conversations ->
                        div []
                            [ onward "Scopes" { m | scene = Scopes }
                            , aside "Can the chief come back when the work needs it?"
                                [ verb Icon.eye "A watch" "is the chief’s reason to return to a workstream. Whenever the work can’t go on by itself, Fab starts a turn here that says where it stopped and why: Build waiting for an answer, Gate at its repair limit, Deliver waiting for your merge. The same watch carries on through answers, repairs and retries until the work is Done or Abandoned. Reviews, repairs and other steps Fab can take itself don’t bring the chief back. Close the page or keep talking."
                                , Html.p [] [ text "The chief can watch without asking, and you can cancel any watch. An event is not a request from you: with Keep going off, the chief reports and recommends. Each such turn is a line in the conversation’s entry in the list, saying what had happened by then, until you write there or dismiss them. Dismissing means you have caught up: proposals stay listed until you decide each, and nothing else changes." ]
                                , verb Icon.zap "Keep going" "is your switch, in the message box, for the whole conversation. You can start one with it on. On, its chief can decide, answer questions, and start, steer or notify work anywhere in Fab without asking you first. The switch changes what the chief may do, not when it comes back. Set the goal and the limits in chat: “just these two”, “stop if either blocks”."
                                , Html.p [] [ text "Its decisions are recorded as the chief’s, with the reason, and never as yours. Merging, permission prompts, secrets, abandoning, accepting a final BLOCK and confirming that a write didn’t happen stay with you. Switching off stops further decisions at once, even mid-turn. Watches and work already started carry on." ]
                                , Html.p [] [ text "If a turn here fails or is interrupted, Fab doesn’t try again by itself, whatever the switch says. Events wait until you Retry or write, and that turn finishes." ]
                                ]
                            ]
                    Scopes -> onward "Notes" { m | scene = Notes }
                    Notes -> onward "Workstreams" work
                    Workstreams ->
                        div []
                            [ aside "Something changed while work is underway: Note, Notify or Steer?"
                                [ verb Icon.notebookPen "Note" "remembers. Later work in its scope finds it. Writing a note doesn’t tell running agents. Answering a question is different: it records a decision and can steer unfinished work, including work waiting on the answer."
                                , verb Icon.bell "Notify" "gives context. “Cloud checks are down: ignore only those failures.” Running agents get it with their next step, and later agents of the same workstream start with it, until you withdraw it or the work is done. It wakes nobody and changes no brief, phase or review. Nothing waits for it, so an agent about to finish may never see it."
                                , verb Icon.navigation "Steer" "redirects. It changes the brief, reaches the builder and can return the work to Build for another review."
                                ]
                            , aside "What if a review finding still matters after delivery?"
                                [ Html.p [] [ text "PASS and merge don’t erase findings. Each is a past observation, not a current diagnosis. FIXED is the builder’s claim; a later review can mark it resolved or answered, or reopen it." ]
                                , Html.p [] [ text "Link a finding to existing work or promote it to a new TASK. Only a TASK can enter Ready. Creating one doesn’t start it or reopen the original workstream." ]
                                ]
                            ]

                    Unblock -> Ui.when (m.answer /= "") (onward "Workstreams" { m | scene = Workstreams })
                    _ -> Ui.none
                ]
        ]
    }


pressed : Bool -> Html.Attribute msg
pressed yes =
    attribute "aria-pressed" (if yes then "true" else "false")


note : Note -> Html Model
note n =
    NoteReader.card n [] Ui.mono (revisionText n)


revisionText : Note -> Html msg
revisionText n =
    span [ class "muted" ] [ text ("rev " ++ String.fromInt n.rev ++ " · just now") ]


conversation : Model -> Html Model
conversation m =
    let
        task = m.proposal
        restart = task.text /= export.text && not (List.isEmpty m.frames)
        accept =
            if restart then
                { init | proposal = task, accepted = True, answer = m.answer }
            else
                { m | accepted = True }
        preview =
            case m.edit of
                Just draft ->
                    [ Html.input [ class "input", attribute "aria-label" "Task title", Html.Attributes.value draft, Html.Events.onInput (\s -> { m | edit = Just s }) ] []
                    , div [ class "row" ]
                        [ Ui.btn "primary" [ disabled (String.trim draft == ""), onClick { m | proposal = { task | text = String.trim draft }, edit = Nothing } ] [ text "Save draft" ]
                        , Ui.btn "ghost" [ onClick { m | edit = Nothing } ] [ text "Cancel" ] ] ]
                Nothing ->
                    [ div [ class "proposal-text" ] (NoteReader.fullContent True 0 task)
                    , Ui.when restart (div [ class "small muted" ] [ text ("New title clears run history · keeps " ++ m.answer) ])
                    , div [ class "row" ]
                        [ Ui.btn "primary" [ onClick accept ] [ text (if restart then "Accept & restart preview" else "Accept") ]
                        , Ui.btn "" [ onClick { m | edit = Just task.text } ] [ text "Edit" ] ] ]

        proposal =
            Html.article [ class "card proposal" ]
                (div [ class "small muted" ] [ text "Proposed note" ]
                    :: NoteRef.pair task.kind ("/" ++ task.id)
                    :: preview
                )
    in
    div [ class "exchange" ]
        [ Chat.article True "You" [ text "Customers keep asking for a way to export orders." ]
        , Chat.article False "Chief" [ text "Let’s capture that as a task in Atlas." ]
        , if m.accepted then
            div [ class "deferred", attribute "role" "status" ]
                [ div [ class "row saved" ] [ Ui.icon Icon.check, NoteRef.pair task.kind task.id, text (if List.isEmpty m.frames then "Accepted · task saved, not started" else "Accepted · task saved") ]
                , Chat.article False "Chief" [ text "Should it support CSV or JSON?" ]
                , Chat.article True "You" [ text "Not sure yet. Let’s decide that later." ]
                , div [ class "filed" ]
                    [ div [ class "row" ] [ Ui.icon Icon.bot, text "The chief proposes a blocking question. You choose “Save question for later”." ]
                    , note (taskAt m)
                    , div [ class "under-task" ] [ note (formatNote m) ]
                    , Ui.btn "ghost" [ onClick { m | scene = Scopes, scope = "export" } ] [ Ui.icon Icon.folderTree, text "See in Atlas", Ui.icon Icon.arrowRight ]
                    ]
                ]
          else proposal
        ]


utc : Note
utc =
    { export | id = "atlas/locale", kind = "DECISION", by = "USER", text = "Use UTC" }


scopes : Model -> Html Model
scopes m =
    let
        select name = { m | scope = name }
        importing = { export | id = "atlas/import", text = "Import CSV" }
        dates = { utc | id = "atlas/import/dates", text = "Skip blanks" }
        field icon name = Ui.btn "ghost" [ onClick (select name), pressed (m.scope == name) ] [ Ui.icon icon, Ui.mono name ]
        branch name task child =
            div [ class "branch", classList [ ( "recede", m.scope /= "atlas" && m.scope /= name ), ( "in-brief", m.scope == name ) ] ]
                [ div [ class "row" ] [ field Icon.folderOpen name, span [ class "small muted" ] [ text "Task + scope" ] ]
                , note task, note child
                , if name == "export" then Maybe.map note (builderNote m) |> Maybe.withDefault Ui.none else Ui.none
                ]
        line n = div [ class "row" ] [ NoteRef.pair n.kind n.id, text n.text ]
        ( chosen, detail ) = if m.scope == "export" then ( taskAt m, formatNote m ) else ( importing, dates )
    in
    div [ class "atlas" ]
        [ div [ class "scope-frame" ]
            [ field Icon.folderOpen "atlas"
            , div [ class "parent-note" ] [ note utc, Ui.when (m.scope /= "atlas") (span [] [ text "Inherited" ]) ]
            , div [ class "children" ] [ branch "export" (taskAt m) (formatNote m), branch "import" importing dates ]
            , Ui.when (m.scope == "export")
                (div [ class "external-wait" ]
                    [ NoteRef.pair "TASK" "docs/help", text (if chosen.status == "OPEN" then " waits for export" else " · Ready")
                    , div [ class "small muted" ] [ text "Explicit dependency" ] ])
            ]
        , if m.scope == "atlas" then
            div [ class "row choose-brief" ] [ text "Preview a brief", Ui.btn "" [ onClick (select "export") ] [ text "export" ], Ui.btn "" [ onClick (select "import") ] [ text "import" ] ]
          else
            div [ class "brief-preview" ]
                [ Html.h2 [] [ text chosen.text ]
                , div [ class "brief-sample card" ]
                    [ strong [] [ text "Brief · ", NoteRef.pair chosen.kind chosen.id ]
                    , line utc
                    , line detail
                    , Ui.when (m.scope == "export") (line sample)
                    , case ( m.scope, builderNote m ) of
                        ( "export", Just n ) -> line n
                        _ -> Ui.none
                    ]
                ]
        ]


kinds : Model -> Html Model
kinds m =
    let
        item n meaning target =
            div [ class "kind-item" ]
                [ span [ class "icon-label" ] [ NoteRef.mark n.kind, strong [] [ text (String.left 1 n.kind ++ String.toLower (String.dropLeft 1 n.kind)) ], text (" · " ++ meaning) ]
                , note n
                , div [ class "kind-actions" ]
                    [ Ui.when n.blocking (Ui.btn "ghost" [ class "inspect-question", onClick { m | scene = Inspect n, inspecting = Nothing } ] [ text "Inspect" ])
                    , Ui.btn "ghost" [ onClick { m | scene = target, inspecting = Nothing } ] [ text (if n.kind == "QUESTION" then "Answer" else "Inspect"), Ui.icon Icon.arrowRight ]
                    ]
                ]
    in
    div [ class "kinds", classList [ ( "four", builderNote m == Nothing ) ] ]
        [ item (taskAt m) "Intended work" (Inspect (taskAt m))
        , if m.answer == "" then item question "Uncertainty" Unblock else item (formatNote m) "Your answer" Anatomy
        , item utc "Guidance" (Inspect utc)
        , item sample "What the task found" (Inspect sample)
        , case builderNote m of
            Just n -> item n "From the builder" (if n.blocking then Workstreams else Inspect n)
            Nothing -> Ui.none
        ]


inspector : Model -> Note -> Maybe Bool -> Html Model
inspector m n schema =
    let
        formatHistory = n.id == question.id && n.kind == "DECISION"
        toggle name active target =
            button [ classList [ ( "on", active ) ], pressed active, onClick { m | scene = target } ] [ text name ]
        switch name buttons =
            div [ class "segmented", attribute "role" "group", attribute "aria-label" name ] buttons
    in
    div [ class "note-inspector" ]
        [ switch "Presentation"
            [ toggle "Card" (schema == Nothing) (if formatHistory then Anatomy else Inspect n)
            , toggle "Schema" (schema /= Nothing) (Schema n False)
            ]
        , Ui.when (n.kind == "RESULT")
            (div [ class "hint" ] [ text "Each result gets its own path under the task. Revising the sample leaves the task unchanged." ])
        , case schema of
            Nothing ->
                if formatHistory then anatomy m else inspectNote m n

            Just previous ->
                let
                    prior = if n.id == cancelledId then builderQuestion m else question
                    shown = if previous then prior else n
                in
                div [ class "schema" ]
                    [ div [ class "schema-head" ]
                        [ NoteRef.pair shown.kind shown.id
                        , Ui.when (n.answeredQuestion /= "")
                            (switch "Revision"
                                [ toggle "1 · Question" previous (Schema n True)
                                , toggle "2 · Decision" (not previous) (Schema n False)
                                ])
                        ]
                    , noteSchema (not (List.isEmpty m.frames)) shown
                    ]
        ]


-- Mirror Note (notes.go) and the extra fields of NoteView (scopes.go).
-- Each revision shows the index at that point, not today's index on old text.
noteSchema : Bool -> Note -> Html msg
noteSchema started n =
    let
        task = n.kind == "TASK"
        openTask = task && n.status == "OPEN"
        blocks =
            if n.blocking then [ export.id ]
            else if openTask then [ "docs/help" ]
            else []
        -- The question holds up export (weight 3 with an idle builder,
        -- otherwise 1) and transitively docs/help (weight 1).
        leverage =
            if n.blocking then (if n.id == cancelledId then 4 else 2)
            else if openTask then 1
            else 0
        timestamp rev = Encode.string ("2026-01-01T12:0" ++ String.fromInt (rev - 1) ++ ":00Z")
        strings = Encode.list Encode.string
        field key kind hint value =
            Html.tr [ attribute "data-field" key ]
                [ Html.th [ attribute "scope" "row" ] [ Ui.mono key, Ui.when (hint /= "") (span [] [ text hint ]) ]
                , Html.td [] [ text kind ]
                , Html.td [] [ case value of
                                    Just json -> Ui.mono (Encode.encode 0 json)
                                    Nothing -> span [ class "muted" ] [ text "omitted" ]
                             ]
                ]
        required key kind hint value = field key kind hint (Just value)
        optional key kind hint present value = field key (kind ++ "?") hint (if present then Just value else Nothing)
        group label rows =
            Html.tbody []
                (Html.tr [] [ Html.th [ attribute "scope" "rowgroup", attribute "colspan" "3" ] [ text label ] ] :: rows)
    in
    Html.table [ class "card", attribute "aria-label" "Note schema" ]
        [ Html.thead [] [ Html.tr [] (List.map (\label -> Html.th [ attribute "scope" "col" ] [ text label ]) [ "Field", "Type · ? optional", "Example" ]) ]
        , group "Note · stored revision"
            [ required "id" "string" "" (Encode.string n.id)
            , required "rev" "integer" "" (Encode.int n.rev)
            , required "kind" "string" "" (Encode.string n.kind)
            , required "text" "string" "" (Encode.string n.text)
            , required "by" "string" "" (Encode.string n.by)
            , required "status" "string" "" (Encode.string n.status)
            , required "evidence" "string[]" "Required for DONE" (strings n.evidence)
            , required "labels" "string[]" "" (strings n.labels)
            , optional "agent" "string" "Answer recipient" (n.agent /= "") (Encode.string n.agent)
            , required "blockedBy" "string[]" "Task or question · explicit" (strings n.blockedBy)
            , required "context" "string[]" "Task or question · non-blocking" (strings n.context)
            , required "blocking" "boolean" "Question · holds up task" (Encode.bool n.blocking)
            , required "options" "string[]" "Question" (strings n.options)
            , optional "recommended" "string" "Question" (n.recommended /= "") (Encode.string n.recommended)
            , required "design" "boolean" "Question" (Encode.bool n.design)
            , required "createdAt" "RFC 3339" "" (timestamp 1)
            , required "updatedAt" "RFC 3339" "" (timestamp n.rev)
            ]
        , group "NoteView · computed at this step"
            [ required "scope" "string" "" (Encode.string n.scope)
            , optional "workstream" "boolean" "Task" (task && started) (Encode.bool True)
            , optional "ready" "boolean" "Task · can start" n.ready (Encode.bool True)
            , optional "blocked" "boolean" "" n.blocked (Encode.bool True)
            , required "blockedOn" "string[]" "Current blockers" (strings n.blockedOn)
            , required "blocks" "string[]" "Directly holds up" (strings blocks)
            , required "leverage" "integer" "" (Encode.int leverage)
            , optional "answeredQuestion" "string" "Answered decision" (n.answeredQuestion /= "") (Encode.string n.answeredQuestion)
            ]
        ]


leader : String -> NoteReader.Field -> Html msg
leader revision field =
    let
        label side copy = span [ class ("leader " ++ side) ] [ text copy ]
    in
    case field of
        NoteReader.Path -> label "path" "Unique path"
        NoteReader.Content -> label "content" "Content"
        NoteReader.Kind -> label "kind" "Kind"
        NoteReader.Author -> label "author" "Author"
        NoteReader.Revision -> label "history-label" revision


inspectNote : Model -> Note -> Html Model
inspectNote m n =
    div [ class "anatomy" ]
        [ div [ class "latest" ]
            [ NoteReader.annotatedCard (leader "Revision") n [] Ui.mono (revisionText n)
            ]
        , if n.blocking then
            Ui.btn "ghost" [ class "to-task", onClick { m | scene = if n.id == cancelledId then Workstreams else Unblock } ] [ text "Answer", Ui.icon Icon.arrowRight ]
          else if n.id == cancelledId || not (List.isEmpty m.frames) then
            Ui.btn "ghost" [ class "to-task", onClick { m | scene = Workstreams } ] [ text "View workstream", Ui.icon Icon.arrowRight ]
          else
            Ui.btn "ghost" [ class "to-task", onClick { m | scene = Unblock } ] [ text (if m.answer == "" then "See the question" else "See ready task"), Ui.icon Icon.arrowRight ]
        ]


formatQuestion : Model -> Html Model
formatQuestion m =
    Needs.questionNote { zone = Time.utc, now = 60000 } question (NoteRef.pair question.kind question.id)
        [ Needs.choices question.id question.options question.recommended (Just m.formatPick) (\a -> { m | formatPick = a })
            Ui.none { m | answer = m.formatPick } (m.formatPick == "")
        ]


pair : Model -> Html Model
pair m =
    let
        asking = m.answer == ""
        taskNote = taskAt m
        ready = Api.Ready export.id 1 60000 "atlas" taskNote.text "" "" [] [ "docs/help" ] 1 1 60000
        docs = { export | id = "docs/help", text = "Document exports", blocked = True, blockedBy = [ export.id ], blockedOn = [ export.id ] }
        locale = { export | id = "atlas/locale", kind = "DECISION", by = "USER", text = "Use UTC" }
    in
    div [ class "pair", classList [ ( "linked", m.connections ) ] ]
        [ Ui.when m.connections
            (div [ class "inherited" ] [ note locale, span [] [ text "inherited from atlas" ] ])
        , div [ class "task-slot", attribute "role" "status" ]
            [ if asking then
                note taskNote
              else
                NoteView.readyCard ready (text "Not started")
                    { m | scene = Workstreams }
            ]
        , div [ class "tether", classList [ ( "resolved", not asking ) ] ]
            [ span [] (if asking then [ text "blocked by" ] else [ Ui.icon Icon.zap, text "Unblocked" ]) ]
        , div [ class "answer-slot" ]
            [ if asking then
                formatQuestion m
              else
                NoteReader.card (formatNote m) [] Ui.mono
                    (div [ class "row" ] [ Ui.btn "ghost" [ onClick { m | scene = Anatomy } ] [ Ui.icon Icon.history, text "rev 2 · just now", Ui.icon Icon.chevronRight ], Needs.answeredLabel ])
            ]
        , Ui.when m.connections
            (div [ class "dependent" ] [ span [] [ text "waits for atlas/export" ], note docs ])
        , Ui.when m.connections (connections asking)
        , Ui.btn "ghost" [ onClick { m | connections = not m.connections }, pressed m.connections, class "links-toggle" ]
            [ Ui.icon Icon.folderTree, text (if m.connections then "Hide connections" else "Show connections") ]
        ]


connections : Bool -> Html msg
connections asking =
    div [ class "scope-tree" ]
        [ Ui.iconLabel Icon.messageCircle "Conversations"
        , div [ class "row" ] [ Ui.icon Icon.bot, text "The chief proposes a blocking question. You choose “Save question for later”." ]
        , div [ class "tree-root" ]
            [ Ui.iconLabel Icon.folderOpen "atlas"
            , div [] [ NoteRef.pair "DECISION" "locale", text " · inherited" ]
            , div [] [ NoteRef.pair "TASK" "export"
                , div [] [ NoteRef.pair (if asking then "QUESTION" else "DECISION") "format" ] ]
            , div [ class "muted" ] [ Ui.icon Icon.folder, Ui.mono "import/dates", text " · outside brief" ]
            ]
        ]


anatomy : Model -> Html Model
anatomy m =
    div [ class "anatomy", classList [ ( "spread", m.history ) ] ]
        [ div [ class "prev-rev" ] [ note question ]
        , div [ class "latest" ]
            [ NoteReader.annotatedCard (leader "History") (formatNote m) [] Ui.mono
                (div [ class "row" ] [ Ui.btn "" [ onClick { m | history = not m.history }, pressed m.history ]
                    [ Ui.icon Icon.history, text "rev 2 · just now", Ui.icon Icon.chevronDown ] ])
            ]
        , Ui.btn "ghost" [ class "to-task", onClick { m | scene = if List.isEmpty m.frames then Unblock else Workstreams } ] [ text "Back to task", Ui.icon Icon.arrowRight ]
        ]


launch : Model -> Html Model
launch m =
    if m.answer == "" then
        div [ class "launch" ]
            [ note (taskAt m)
            , div [ class "tether" ] [ span [] [ text "blocked by" ] ]
            , formatQuestion m
            ]
    else
        composer m


composer : Model -> Html Model
composer m =
    div [ class "launch" ]
        [ note (taskAt m)
        , div [ class "tether" ] [ span [] [ text "prefills title & path" ] ]
        , div [ class "ready-card" ]
            [ strong [] [ text "Start a workstream" ]
            , Ui.mono export.id
            , div [] [ text (taskAt m).text ]
            , Html.label [ class "row" ]
                [ text "Repo"
                , Html.select [ class "select", Html.Events.onInput (\repo -> { m | repo = repo }) ]
                    [ Html.option [ attribute "value" "", Html.Attributes.selected (m.repo == "") ] [ text "Choose repo" ]
                    , Html.option [ Html.Attributes.selected (m.repo == "sample/atlas") ] [ text "sample/atlas" ]
                    ]
                , Ui.icon Icon.gitBranch, Ui.mono "main"
                ]
            , div [ class "small muted" ]
                [ text "Runs Build → Gate → Deliver. Choose Build alone for mechanical work, or Gate alone to review existing PRs." ]
            , div [ class "row" ]
                [ Ui.btn "ghost" [ onClick { m | scene = Unblock } ] [ text "Cancel" ]
                , Ui.btn "primary" [ disabled (m.repo == ""), onClick { m | frames = [ Intake ], paused = False, inspecting = Nothing } ] [ Ui.icon Icon.play, text "Start" ]
                ]
            ]
        ]


phase : Step -> String
phase step =
    case step of
        Intake -> "intake"
        Build -> "build"
        CleanBuild -> "build"
        Block -> "gate"
        Repair -> "build"
        Pass -> "gate"
        Opening _ -> "deliver"
        Draft _ -> "deliver"
        Merged -> "deliver"
        Done -> "done"
        Reopened -> "build"
        Failed -> "failed"
        Abandoned -> "abandoned"
        Waiting -> "build"
        Resumed _ -> "build"
        Capped -> "gate"
        Incomplete -> "gate"
        Closed -> "deliver"


-- One spatial map. Inspecting a station pauses the example and isolates
-- just its outbound arrows, including the failure fan-in and retries.


type alias Edge =
    { from : String, to : String, curve : String, cause : String }


edges : List Edge
edges =
    [ Edge "intake" "build" "M170 77 V115" "Launch builder (new PR, linear stack, or seeded PRs)"
    , Edge "intake" "gate" "M215 58 H256 Q273 58 273 75 V193 Q273 210 256 210 H214" "Build is off: review existing PRs"
    , Edge "intake" "failed" "M125 58 H64 Q46 58 46 76 V272" "Launch fails"
    , Edge "build" "gate" "M170 153 V191" "Unblocked handoff of a real PR or one linear stack"
    , Edge "build" "done" "M214 134 H303 Q320 134 320 151 V369 Q320 386 303 386 H214" "Gate is off: builder submits, PRs stay unreviewed · Or an agreed answer or design, with cited results and a private report"
    , Edge "build" "failed" "M126 134 H64 Q46 134 46 152 V272" "Build fails · missing handoff without a wait"
    , Edge "gate" "build" "M126 210 H45 Q28 210 28 193 V151 Q28 134 45 134 H126" "Automatic kick-back ×2 · Keep fixing · Steer"
    , Edge "gate" "deliver" "M170 229 V275" "PASS · No code to review · Mark ready anyway · Leave as draft"
    , Edge "gate" "done" "M214 210 H272 Q289 210 289 227 V369 Q289 386 272 386 H214" "Deliver is off: PASS · Finish with findings · Finish without a verdict · Or you turn off Gate. PRs stay as they are"
    , Edge "gate" "failed" "M126 210 H64 Q46 210 46 228 V272" "Review fails"
    , Edge "deliver" "failed" "M119 294 H93" "Delivery fails"
    , Edge "deliver" "build" "M221 294 H303 Q320 294 320 277 V151 Q320 134 303 134 H214" "Steer"
    , Edge "deliver" "gate" "M190 275 V229" "Reviewed again unasked: GitHub retargeted a PR because the one below it merged, or an adopted PR was never reviewed"
    , Edge "deliver" "done" "M170 313 V367" "Every owned PR merged · External-only updates verified · Or you turn off Deliver"
    , Edge "done" "build" "M214 386 H303 Q320 386 320 369 V151 Q320 134 303 134 H214" "Steer reopens the task, or adds a build to one that only reviewed. Answering a note alone leaves it Done."
    , Edge "failed" "build" "M22 272 V151 Q22 121 45 121 H126" "Retry launch or build · Steer with builder on record"
    , Edge "failed" "gate" "M46 272 V228 Q46 210 64 210 H126" "Retry review or hand off a saved BLOCK for repair · Accept a change someone else made and review it"
    , Edge "build" "abandoned" "M126 134 H18 Q4 134 4 150 V340 Q4 353 20 353 H55 V365" "Abandon while waiting on a blocking question"
    , Edge "gate" "abandoned" "M126 210 H20 Q4 210 4 226 V340 Q4 353 20 353 H55 V365" "Abandon after third BLOCK"
    , Edge "deliver" "abandoned" "M148 313 Q148 350 90 350 V365" "Abandon · optionally close owned drafts (external PRs untouched)"
    , Edge "failed" "abandoned" "M46 313 V365" "Abandon instead of Retry"
    , Edge "failed" "deliver" "M93 294 H119" "Retry delivery"
    ]


stay : String -> String
stay here =
    case here of
        "intake" -> "Runs Build, Gate and Deliver unless you choose fewer. Change the remaining stages any time before Done, even while the builder works. Steer adds to the brief."
        "build" -> "Publish a real draft early and repair it in place. On a forge without drafts, or on someone else’s project, push the branch and keep the draft in fab. Hand off one PR or one linear stack. Blocking questions wait for answers. Saving a result alone doesn’t finish the task."
        "gate" -> "Review changed code and recheck open Build blockers. With neither, skip review without marking drafts ready. Third BLOCK: you decide. INCOMPLETE: rerun the gate."
        "deliver" -> "Check the PRs are still the reviewed commits against the same target; the target itself may move. If they build on other PRs, even another workstream’s, confirm GitHub has them as one stack or ask you. Mark eligible drafts ready without waiting for CI. On a forge without drafts, open the PR now, or give it the reviewed commit. On someone else’s project, you open the PR, with a note of your own if you like, unless you told fab not to ask there. Already-ready PRs stay ready. Only you merge."
        "done" -> "Without Deliver, open PRs are the intended outcome, and dependents unblock. If Gate was off, nothing was reviewed and fab says so. The reporter may still be writing."
        "abandoned" -> "TASK dropped · history stays · no Retry or Steer"
        _ -> "Awaiting Retry or Abandon · TASK still open"


-- Scenario shortcuts enter partway through the same illustration. Fill in
-- the lead-in for the drawing only, not for Previous frame or note history.
trail : List Step -> List ( Step, Step )
trail frames =
    let
        before first =
            case first of
                Intake -> []
                Failed -> [ Build, Intake ]
                Closed -> [ Draft "PASS", Pass, CleanBuild, Intake ]
                Done -> [ Merged, Draft "PASS", Pass, CleanBuild, Intake ]
                Capped -> [ Repair, Block, Repair, Block, Build, Intake ]
                Block -> [ Build, Intake ]
                Incomplete -> [ Build, Intake ]
                _ -> [ Intake ]

        steps =
            case List.reverse frames of
                first :: _ -> frames ++ before first
                [] -> []
    in
    List.map2 Tuple.pair (List.drop 1 steps) steps
        |> List.filter (\( from, to ) -> phase from /= phase to)


-- The newest traversal determines each label, even across waits in the
-- same phase. In particular, a draft needn't mean the gate passed.
pathLabel : ( Step, Step ) -> Html msg
pathLabel transition =
    let
        label position copy = span [ class ("path-label " ++ position) ] [ text copy ]
    in
    case transition of
        ( Capped, Abandoned ) -> label "stop" "Abandon"
        ( Failed, Abandoned ) -> label "abandon" "Abandon"
        ( Closed, Abandoned ) -> label "abandon" "Abandon"
        ( _, Failed ) -> label "failure" "Build failed"
        ( Failed, CleanBuild ) -> label "loop" "Retry"
        ( Capped, Repair ) -> label "loop" "Kick back"
        ( Block, Repair ) -> label "loop" "BLOCK"
        ( Capped, Opening _ ) -> label "override" "Owner choice · BLOCK"
        ( Incomplete, Opening _ ) -> label "override" "No verdict · deliver"
        ( Pass, _ ) -> label "pass" "PASS"
        ( Merged, Done ) -> label "merge" "Fab sees merge"
        ( Done, Reopened ) -> label "steer-label" "Steer"
        _ -> Ui.none


graph : Model -> Step -> Html Model
graph m step =
    let
        here = Maybe.withDefault (phase step) m.inspecting
        failed = here == "failed"
        inspecting = m.inspecting /= Nothing
        focus key = { m | inspecting = Just key }
        node key x y =
            button [ class "station", classList [ ( "active", here == key ) ], style "left" x, style "top" y
                , attribute "data-phase" key, pressed (here == key), onClick (focus key), title ("Routes from " ++ Ui.phaseLabel key) ] [ Ui.phasePill key ]
        outgoing = List.filter (\edge -> edge.from == here) edges
        history = trail m.frames
        traversal edge =
            List.filter (\( from, to ) -> phase from == edge.from && phase to == edge.to) history |> List.head
        visible = if inspecting then outgoing else List.filter (\edge -> traversal edge /= Nothing) edges
        labels = if inspecting then [] else List.filterMap traversal visible |> List.map pathLabel
        retry = List.member ( Failed, CleanBuild ) history
        route e =
            Svg.path [ S.d e.curve, S.class (e.from ++ "-" ++ e.to), S.markerEnd "url(#tip)", attribute "data-from" e.from, attribute "data-to" e.to ] []
        scenario label target =
            button [ onClick { m | frames = [ target ], inspecting = Nothing, paused = False }, classList [ ( "on", List.reverse m.frames |> List.head |> (==) (Just target) ) ] ] [ text label ]
        inspect edge =
            button [ class "cause", onClick (focus edge.to), attribute "data-destination" edge.to ] [ span [] [ text edge.cause ], Ui.icon Icon.arrowRight, Ui.phasePill edge.to ]
    in
    div [ class "map" ]
        [ div [ class "track" ] [ div [ class "origin" ] [ note (taskAt m) ] ]
        , div [ class "track", classList [ ( "kick", step == Repair ), ( "retry", retry && step == CleanBuild ), ( "steering", step == Reopened ), ( "inspecting", inspecting ) ] ]
            [ div [ class "drawing" ]
                ([ Svg.svg [ S.viewBox "0 0 360 410", S.width "360", S.height "410", attribute "aria-hidden" "true" ]
                    (Svg.defs []
                        [ Svg.marker [ S.id "tip", S.markerWidth "7", S.markerHeight "7", S.refX "6", S.refY "3", S.orient "auto" ]
                            [ Svg.path [ S.d "M0 0 L6 3 L0 6Z", S.fill "context-stroke" ] [] ] ]
                     :: Svg.path [ S.d "M170 0 V39", S.markerEnd "url(#tip)" ] []
                     :: List.map route visible)
                , node "intake" "170px" "58px"
                , node "build" "170px" "134px"
                , node "gate" "170px" "210px"
                , node "deliver" "170px" "294px"
                , node "done" "170px" "386px"
                , Ui.when (here == "abandoned" || inspecting) (node "abandoned" "58px" "386px")
                , Ui.when (failed || retry || inspecting || List.member ( Failed, Abandoned ) history) (node "failed" "46px" "294px")
                , span [ class "path-label start" ] [ text "Start" ]
                ] ++ labels)
            , div [ class ("pointer at-" ++ here) ]
                [ if inspecting then
                    div [ class "card activity-card routes" ]
                        ([ div [ class "row" ] [ strong [] [ text "Routes from" ], Ui.phasePill here ] ]
                            ++ List.map inspect outgoing
                            ++ [ div [ class "hold" ] [ Ui.icon Icon.pause, text (stay here) ] ])
                  else
                    activity m step
                ]
            ]
        , playback m step
        , div [ class "scenarios" ]
            [ scenario "Happy path" CleanBuild
            , scenario "Review blocks" Block
            , scenario "Waiting on you" Waiting
            , scenario "Failure" Failed
            , scenario "Steer after merge" Done
            , scenario "Third BLOCK" Capped
            , scenario "No verdict" Incomplete
            , scenario "PR closed" Closed
            ]
        ]


playback : Model -> Step -> Html Model
playback m step =
    let
        control label icon target =
            Ui.btn "ghost" [ onClick (Maybe.withDefault m target), disabled (target == Nothing), title label, attribute "aria-label" label ] [ Ui.icon icon ]
        back =
            case m.frames of
                _ :: last :: rest -> Just { m | frames = last :: rest, paused = True }
                _ -> Nothing
        forward = Maybe.map (\next -> advance { m | paused = True } next) (automatic step)
        inspecting = m.inspecting /= Nothing
    in
    div [ class "playback" ]
        [ if inspecting then Ui.none else
            div [ class "row" ]
                [ control "Previous frame" Icon.chevronRight back
                , control (if m.paused then "Play" else "Pause") (if m.paused then Icon.play else Icon.pause)
                    (Maybe.map (always { m | paused = not m.paused }) forward)
                , control "Next frame" Icon.chevronRight forward
                ]
        , Ui.btn "ghost" [ onClick { m | inspecting = if inspecting then Nothing else Just (phase step) }, pressed inspecting ]
            [ Ui.icon Icon.navigation, text (if inspecting then "Back to example" else "Explore routes") ]
        ]


activity : Model -> Step -> Html Model
activity m step =
    let
        owner label target = Ui.btn "" [ onClick (advance { m | paused = False } target) ] [ Ui.icon Icon.user, text label ]
        head icon label badge = div [ class "row" ] [ Ui.icon icon, strong [ class "grow" ] [ text label ], badge ]
        turn = Ui.pill Orange [] [ text "Your turn" ]
        auto label = div [ class "automatic" ] [ Ui.icon Icon.factory, text label ]
        docs ready = div [ class "docs" ] [ Ui.mono "docs/help", if ready then Ui.pill Green [] [ text "Ready" ] else Ui.pill Red [] [ text "blocked" ] ]
        row fixed =
            if m.answer == "JSON" then
                Ui.mono (if fixed then "{\"total\": 42}" else "{\"total\": 42,}")
            else
                div [ class "sample" ]
                    [ div [] [ text "Customer" ], div [] [ text "Total" ]
                    , Ui.mono (if fixed then "\"Lee, Jo\"" else "Lee"), Ui.mono (if fixed then "42" else "Jo")
                    , Ui.when (not fixed) (Ui.mono "42") ]
        number = (pulls m.frames).number
        cancelled = builderQuestion m
        pr state = Ui.pullBadge span (Api.Pull m.repo (exampleBranch m) "main" 1 (taskAt m).text number "" state (step == Draft "Draft") Nothing)
        building = [ head Icon.bot "Builder" (Ui.pill Blue [] [ text "Working" ]), Ui.iconLabel Icon.notebookPen ("Brief · UTC · " ++ m.answer), Ui.mono ("+ export." ++ String.toLower m.answer), auto "Open draft, test & repair" ]
        review result = head Icon.shieldCheck "Review" (Ui.verdict result)
    in
    div [ class "card activity-card", attribute "role" "status", attribute "aria-atomic" "true" ]
        (case step of
            Intake -> [ head Icon.factory "Task adopted" (Ui.phasePill "intake"), Ui.mono export.id, Ui.mono "+ repo:sample/atlas", auto "Launch builder" ]
            Build -> building
            CleanBuild -> building
            Block -> [ review "BLOCK", strong [] [ text (if m.answer == "JSON" then "Trailing comma breaks JSON" else "A comma shifts the total") ], row False, auto "Automatic kick-back · 1 of 2" ]
            Repair -> [ head Icon.bot "Builder" (Ui.pill Blue [] [ text "Repair" ]), strong [] [ text (if m.answer == "JSON" then "Remove trailing comma" else "Quote the customer name") ], row True, auto "Push fix & recheck" ]
            Pass -> [ review "PASS", Ui.iconLabel Icon.check "Export test passed", auto "Verify reviewed PRs" ]
            Opening result -> [ head Icon.factory "Delivery" (Ui.pill Muted [] [ text result ]), auto (if result == "Draft" then "Keep draft · BLOCK" else "Mark ready on GitHub") ]
            Draft result ->
                [ head Icon.gitPullRequest (if result == "Draft" then "Draft" else "Ready for review") turn
                , div [ class "row" ] [ pr "OPEN", text result ]
                , Ui.when (result == "PASS")
                    (div [ class "small" ]
                        [ text "The gate found no in-scope merge blockers. The same standard applies to drafts. Repository checks and approvals still apply. Only you decide whether to merge. The final report explains the evidence; it isn’t a second verdict." ])
                , owner (if result == "Draft" then "Mark ready & merge on GitHub" else "Merge on GitHub") Merged
                ]
            Merged -> [ head Icon.gitMerge "Merged" (pr "MERGED"), auto "Check every PR" ]
            Done -> [ head Icon.circleCheck "Evidence saved" (pr "MERGED"), docs True, Ui.when (not (List.member Reopened m.frames)) (owner "Steer · add refunds" Reopened) ]
            Reopened -> [ head Icon.bot "Builder" (Ui.pill Blue [] [ text "Reopened" ]), Ui.iconLabel Icon.notebookPen "Brief · add refunds", Ui.iconLabel Icon.history ("#" ++ String.fromInt (number - 1) ++ " in history"), docs False, auto "Push & review" ]
            Failed -> [ head Icon.triangleAlert "Build failed" turn, docs False, div [ class "row" ] [ owner "Retry" CleanBuild, owner "Abandon" Abandoned ] ]
            Abandoned -> [ head Icon.circleStop "Task dropped" (Ui.pill Muted [] [ text "Not merged" ]), docs True ]
            Waiting ->
                [ head Icon.bot "Builder waiting" turn
                , div [ class "small muted" ] [ Ui.icon Icon.check, text " Read brief · Recorded a question" ]
                , Needs.questionNote { zone = Time.utc, now = 60000 }
                    cancelled (NoteRef.pair cancelled.kind cancelledId)
                    [ Needs.choices cancelledId cancelled.options "" (Just m.builderPick) (\a -> { m | builderPick = a }) Ui.none (advance { m | paused = False, builderPick = "" } (Resumed m.builderPick)) (m.builderPick == "") ]
                ]
            Resumed choice -> [ head Icon.bot "Builder resumed" Needs.answeredLabel, note (answeredNote cancelled choice), auto "Open draft, test & repair" ]
            Capped -> [ head Icon.shieldAlert "Third BLOCK" turn, owner "Keep fixing" Repair, owner "Mark ready anyway" (Opening "BLOCK"), owner "Leave as draft" (Opening "Draft"), owner "Abandon" Abandoned ]
            Incomplete -> [ head Icon.shieldAlert "No verdict" turn, owner "Rerun the gate" Pass ]
            Closed -> [ head Icon.gitPullRequestClosed "Closed unmerged" turn, pr "CLOSED", owner "Retry after reopening" (Draft "PASS"), owner "Abandon" Abandoned ]
        )
