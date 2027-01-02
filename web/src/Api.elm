module Api exposing
    ( Activity
    , getActivity
    , Agent
    , AgentDetail
    , AlwaysAllowed
    , Block
    , ToolActivity(..)
    , block
    , CatalogModel
    , ModelChoice
    , Models
    , modelChoice
    , models
    , engineModels
    , Defaults
    , getDefaults
    , getGitHub
    , connectTangled
    , removeTangled
    , saveDefaultModels
    , Choice
    , ChoiceOption
    , Cloud
    , Conversation
    , ConversationDetail
    , ConversationView
    , Related
    , Proposal
    , Operation(..)
    , DraftContent
    , DraftVersion
    , Steer
    , SteerContent
    , SteerTarget
    , Readiness
    , getDraftVersions
    , markSeen
    , proposalContent
    , proposalPath
    , reviewProposal
    , reviewSteer
    , revisesText
    , proposalReadiness
    , ConversationAction(..)
    , getConversations
    , ConversationHit
    , SearchResults
    , searchConversations
    , getConversation
    , getRelated
    , renameConversation
    , chooseConversationModel
    , Organization(..)
    , ThreadSettings
    , organizeConversation
    , switchKeepGoing
    , cancelWatch
    , Links
    , Entry
    , noEntry
    , Stop
    , Update
    , Told
    , WorkLine
    , ProposalLine
    , Through
    , dismissUpdates
    , undoDismissal
    , Watch
    , FabEvent
    , Wake
    , Outcome
    , OutcomePull
    , Delegation
    , Delegated
    , actOnConversation
    , DeleteAgent
    , DeleteBranch
    , DeleteCounts
    , DeleteNote
    , DeletePreview
    , DeletePull
    , DeleteResult
    , DeleteWorkstream
    , EngineSession
    , Error
    , FeedEntry
    , Finding
    , getFindings
    , followUp
    , Grant
    , Need
    , NeedItem(..)
    , Note
    , NoteAnswered
    , NoteHistory
    , Prompt
    , PromptAnswer(..)
    , ChiefPrompts
    , getChiefPrompts
    , DraftDiff
    , DraftFile
    , InHouse
    , Pull
    , getDraftDiff
    , Diffstat
    , getDiffstat
    , held
    , pull
    , Question
    , Queue
    , Ready
    , Report
    , Requester
    , Rounds
    , rounds
    , displayGateRound
    , Rule
    , Rules
    , Scope
    , ScopeLink
    , SendResult
    , Sessions
    , Summary
    , TokenUsage
    , UsageGroup
    , AgentUsage
    , UsageCall
    , StreamUsage
    , UsageConfig
    , UsageSummary
    , getUsage
    , usageHref
    , Transcript
    , Workstream
    , WorkstreamDetail
    , WsSession
    , agentUrl
    , agentVerb
    , alwaysAllow
    , answerNote
    , answerPrompt
    , answerQuestion
    , Opening
    , OpeningText
    , openPull
    , askAgain
    , changedPreview
    , cloudUrl
    , conversationUrl
    , createWorkstream
    , startAccepted
    , deleteFor
    , deletePreview
    , escape
    , forgetGrant
    , getAgent
    , getBrief
    , getNeeds
    , getNote
    , getNotes
    , getPromptQueues
    , getReady
    , getResolvedPrompts
    , getRules
    , getGrants
    , getModels
    , getScopes
    , moveScope
    , getSessions
    , getWorkstream
    , getWorkstreams
    , getWorkstreamsIn
    , sendToAgent
    , steer
    , Notification
    , Notified
    , notify
    , withdrawNotification
    , previewUpgrade
    , AbandonPreview
    , previewAbandon
    , abandon
    , tick
    , changeModels
    , changeStages
    , upgradeSession
    , SessionEngine
    , wsHref
    , scopeHref
    , isKnowledge
    , revisionKey
    , notesHref
    , Dependency
    , readHref
    , hasBody
    , short
    , role
    )

{-| fab's /v1 API: what the UI reads and writes, nothing a TUI couldn't.
Ids that are paths ("fab/notes/dogfood") are one escaped segment in API
URLs; pages take the real path.
-}

import Images
import Dict exposing (Dict)
import Http
import Json.Decode as D exposing (Decoder)
import Json.Encode as E
import Url
import Url.Builder as B
import When



-- ERRORS


{-| What a failed call says: its status, fab's "error", and the raw body
(a 409 from a deletion carries the new preview).
-}
type alias Error =
    { status : Int
    , message : String
    , body : String
    }


expect : (Result Error a -> msg) -> Decoder a -> Http.Expect msg
expect toMsg decoder =
    Http.expectStringResponse toMsg <|
        \resp ->
            case resp of
                Http.GoodStatus_ meta body ->
                    D.decodeString decoder body
                        |> Result.mapError (\e -> { status = meta.statusCode, message = D.errorToString e, body = body })

                Http.BadStatus_ meta body ->
                    Err
                        { status = meta.statusCode
                        , message =
                            D.decodeString (D.field "error" D.string) body
                                |> Result.withDefault (String.fromInt meta.statusCode ++ " " ++ meta.statusText)
                        , body = body
                        }

                Http.BadUrl_ u ->
                    Err { status = 0, message = "bad URL: " ++ u, body = "" }

                Http.Timeout_ ->
                    Err { status = 0, message = "timed out", body = "" }

                Http.NetworkError_ ->
                    Err { status = 0, message = "fab is unreachable", body = "" }


get : String -> Decoder a -> (Result Error a -> msg) -> Cmd msg
get url decoder toMsg =
    Http.get { url = url, expect = expect toMsg decoder }


post : String -> E.Value -> Decoder a -> (Result Error a -> msg) -> Cmd msg
post url body decoder toMsg =
    Http.post { url = url, body = Http.jsonBody body, expect = expect toMsg decoder }


getText : String -> (Result Error String -> msg) -> Cmd msg
getText url toMsg =
    Http.get
        { url = url
        , expect =
            Http.expectStringResponse toMsg <|
                \resp ->
                    case resp of
                        Http.GoodStatus_ _ body ->
                            Ok body

                        Http.BadStatus_ meta body ->
                            Err { status = meta.statusCode, message = body, body = body }

                        _ ->
                            Err { status = 0, message = "fab is unreachable", body = "" }
        }


{-| escape makes an id one URL segment: its slashes escaped.
-}
escape : String -> String
escape =
    Url.percentEncode


query : List ( String, String ) -> String
query params =
    B.toQuery (List.filterMap (\( k, v ) -> if v == "" then Nothing else Just (B.string k v)) params)



-- LINKS


{-| wsHref is a workstream's page, at its path: /ws/fab/notes/dogfood.
-}
wsHref : String -> String
wsHref id =
    "/ws/" ++ (String.split "/" id |> List.map Url.percentEncode |> String.join "/")


{-| scopeHref focuses a branch in Notes.
-}
scopeHref : String -> String
scopeHref path =
    notesHref [ ( "scope", path ) ]


notesHref : List ( String, String ) -> String
notesHref params =
    "/notes" ++ query params


-- Keep filters, scope and workstream path when opening a reader.
readHref : String -> String
readHref path =
    "#note=" ++ Url.percentEncode path


hasBody : String -> Bool
hasBody =
    String.trim >> String.contains "\n"


{-| cloudUrl is the Dagger Cloud link to a trace (and a span in it), as
the dagger CLI builds it; Nothing without a Cloud org or a trace.
-}
cloudUrl : Maybe Cloud -> String -> String -> Maybe String
cloudUrl links traceId spanId =
    case links of
        Just c ->
            if c.org == "" || traceId == "" then
                Nothing

            else
                Just
                    ((if c.url == "" then
                        "https://dagger.cloud"

                      else
                        stripSlashes c.url
                     )
                        ++ "/"
                        ++ Url.percentEncode c.org
                        ++ "/traces/"
                        ++ Url.percentEncode traceId
                        ++ (if spanId == "" then
                                ""

                            else
                                "?span=" ++ Url.percentEncode spanId
                           )
                    )

        Nothing ->
            Nothing


{-| agentUrl is the link to an agent's transcript in its own trace: Cloud
selects the agent whose handle ?agent= names, where a loop span can lead to
its parent's spawn call. With no handle, just the trace.
-}
agentUrl : Maybe Cloud -> { a | traceId : String, handle : String } -> Maybe String
agentUrl links ag =
    cloudUrl links ag.traceId ""
        |> Maybe.map
            (\url ->
                if ag.handle == "" then
                    url

                else
                    url ++ "?agent=" ++ Url.percentEncode ag.handle
            )


{-| Conversation targets a bare span fragment, not the trace viewer's
?span= zoom. With no usable span, offer just the trace.
-}
conversationUrl : Maybe Cloud -> String -> String -> Maybe { url : String, anchored : Bool }
conversationUrl links traceId spanId =
    cloudUrl links traceId ""
        |> Maybe.map
            (\url ->
                if String.length spanId == 16 && spanId /= "0000000000000000" && String.all Char.isHexDigit spanId then
                    { url = url ++ "?viewMode=conversation#" ++ String.toLower spanId, anchored = True }

                else
                    { url = url, anchored = False }
            )


stripSlashes : String -> String
stripSlashes s =
    if String.endsWith "/" s then
        stripSlashes (String.dropRight 1 s)

    else
        s


short : String -> String
short handle =
    if String.length handle > 14 then
        String.left 12 handle ++ "…"

    else
        handle


role : { a | role : String, unit : String } -> String
role a =
    String.join " " (List.filter ((/=) "") [ withDefault "agent" a.role, a.unit ])


withDefault : String -> String -> String
withDefault d s =
    if s == "" then
        d

    else
        s



-- DECODING HELPERS


opt : String -> Decoder a -> a -> Decoder a
opt name decoder default =
    D.oneOf [ D.field name (D.nullable decoder) |> D.map (Maybe.withDefault default), D.succeed default ]


str : String -> Decoder String
str name =
    opt name D.string ""


int : String -> Decoder Int
int name =
    opt name D.int 0


bool : String -> Decoder Bool
bool name =
    opt name D.bool False


strs : String -> Decoder (List String)
strs name =
    opt name (D.list D.string) []


time : String -> Decoder Int
time name =
    opt name (D.map When.parse D.string) 0


maybeTime : String -> Decoder (Maybe Int)
maybeTime name =
    opt name (D.map (When.parse >> Just) D.string) Nothing


{-| andMap applies a decoder to a decoder of a function: records of any
size.
-}
andMap : Decoder a -> Decoder (a -> b) -> Decoder b
andMap =
    D.map2 (|>)



-- WORKSTREAMS


type alias Workstream =
    { id : String
    , title : String
    , brief : String
    , repo : String
    , base : String
    , phase : String
    , error : String
    , createdAt : Int
    , updatedAt : Int
    , models : Models
    , modelUncertain : Bool
    , waitingOn : List String
    , stages : List String

    -- The version pinned for its Dagger Cloud engine, "" on the default one.
    , enginePin : String
    }


workstream : Decoder Workstream
workstream =
    D.succeed Workstream
        |> andMap (str "id")
        |> andMap (str "title")
        |> andMap (str "brief")
        |> andMap (str "repo")
        |> andMap (str "base")
        |> andMap (str "phase")
        |> andMap (str "error")
        |> andMap (time "createdAt")
        |> andMap (time "updatedAt")
        |> andMap (opt "models" models engineModels)
        |> andMap (bool "modelUncertain")
        |> andMap (strs "waitingOn")
        |> andMap (strs "stages")
        |> andMap (str "enginePin")


type alias Agent =
    { handle : String
    , ws : String
    , role : String
    , unit : String
    , state : String
    , error : String
    , waiting : Bool
    , name : String
    , traceId : String
    , spanId : String
    , createdAt : Int
    , updatedAt : Int
    }


agent : Decoder Agent
agent =
    D.succeed Agent
        |> andMap (str "handle")
        |> andMap (str "ws")
        |> andMap (str "role")
        |> andMap (str "unit")
        |> andMap (str "state")
        |> andMap (str "error")
        |> andMap (bool "waiting")
        |> andMap (str "name")
        |> andMap (str "traceId")
        |> andMap (str "spanId")
        |> andMap (time "createdAt")
        |> andMap (time "updatedAt")


{-| Pull is a pull request (or the branch for one) from the factory's
state.
-}
type alias Pull =
    { repo : String
    , branch : String
    , base : String
    , layer : Int
    , title : String
    , number : Int
    , url : String
    , state : String
    , draft : Bool
    , inHouse : Maybe InHouse
    }


{-| InHouse is what fab keeps from the project until review: the commit under
review and its description, and the commit the pull request shows ("" until
fab opens it).
-}
type alias InHouse =
    { held : Bool
    , head : String
    , shown : String
    , fork : String
    , body : String
    }


{-| A draft fab holds: no forge has a pull request for it.
-}
held : Pull -> Bool
held pr =
    Maybe.map .held pr.inHouse == Just True


inHouse : Decoder (Maybe InHouse)
inHouse =
    bool "inHouse"
        |> D.andThen
            (\yes ->
                if yes then
                    D.map5 InHouse
                        (D.map2 (\number key -> number == 0 && key /= "") (int "number") (str "draftKey"))
                        (str "head")
                        (str "shown")
                        (str "headRepo")
                        (str "body")
                        |> D.map Just

                else
                    D.succeed Nothing
            )


pull : Decoder Pull
pull =
    D.succeed Pull
        |> andMap (str "repo")
        |> andMap (str "branch")
        |> andMap (str "base")
        |> andMap (int "layer")
        |> andMap (str "title")
        |> andMap (int "number")
        |> andMap (str "url")
        |> andMap (str "state")
        |> andMap (bool "draft")
        |> andMap inHouse


{-| DraftDiff is what a commit no forge shows yet changes. The patch is only
in getDraftDiff's answer.
-}
type alias DraftDiff =
    { head : String
    , files : List DraftFile
    , hasPatch : Bool
    , patch : String
    }


type alias DraftFile =
    { path : String, kind : String, added : Int, removed : Int }


draftDiff : Decoder DraftDiff
draftDiff =
    D.map4 DraftDiff
        (str "head")
        (opt "files" (D.list (D.map4 DraftFile (str "path") (str "kind") (int "added") (int "removed"))) [])
        (bool "hasPatch")
        (str "patch")


getDraftDiff : String -> (Result Error DraftDiff -> msg) -> Cmd msg
getDraftDiff ws =
    get ("/v1/workstreams/" ++ escape ws ++ "/diff") draftDiff


{-| Diffstat is how much the builder at work has changed so far.
-}
type alias Diffstat =
    { builder : String, files : Int, added : Int, removed : Int }


{-| Nothing if no builder is at work.
-}
getDiffstat : String -> (Result Error (Maybe Diffstat) -> msg) -> Cmd msg
getDiffstat ws =
    get ("/v1/workstreams/" ++ escape ws ++ "/diffstat")
        (D.map2 (\builder -> Maybe.map (\make -> make builder))
            (str "builder")
            (D.field "diffstat" (D.nullable (D.map3 (\files added removed builder -> Diffstat builder files added removed) (int "files") (int "added") (int "removed"))))
        )


type alias Rounds =
    { build : Int
    , gate : Int
    , hasGateWork : Bool
    }


rounds : Decoder Rounds
rounds =
    D.map3 Rounds
        (opt "round" (int "build") 0)
        (opt "round" (int "gate") 0)
        (D.oneOf [ D.field "hasGateWork" D.bool, opt "gateWork" (D.succeed True) False ])


{-| Only a checkpoint means another attempt has started. Gate can also
be waiting for an answer about the last recorded round.
-}
displayGateRound : String -> Rounds -> Int
displayGateRound phase r =
    if phase == "gate" && r.hasGateWork then
        r.gate + 1

    else
        r.gate


{-| ScopeLink describes a cross-scope blockedBy or context edge that brought
a workstream outside the focused scope into its rollup.
-}
type alias ScopeLink =
    { kind : String
    , direction : String
    , source : String
    , target : String
    }


scopeLink : Decoder ScopeLink
scopeLink =
    D.map4 ScopeLink
        (str "kind")
        (str "direction")
        (str "source")
        (str "target")


{-| Summary is a workstream as the board lists it.
-}
type alias Summary =
    { ws : Workstream
    , openQuestions : Int
    , prompts : Int
    , agents : List Agent
    , prs : List Pull
    , round : Rounds
    , verdicts : Dict Int String
    , publication : String
    , stack : String
    , blocked : Bool
    , blockedOn : List String
    , scopeLinks : List ScopeLink
    }


summary : Decoder Summary
summary =
    D.succeed Summary
        |> andMap workstream
        |> andMap (int "openQuestions")
        |> andMap (int "prompts")
        |> andMap (opt "agents" (D.list agent) [])
        |> andMap (opt "prs" (D.list pull) [])
        |> andMap rounds
        |> andMap (opt "gates" (D.list (D.map2 Tuple.pair (int "round") (str "verdict"))) [] |> D.map Dict.fromList)
        |> andMap (str "publication")
        |> andMap (str "stack")
        |> andMap (bool "blocked")
        |> andMap (strs "blockedOn")
        |> andMap (opt "scopeLinks" (D.list scopeLink) [])


getWorkstreams : (Result Error (List Summary) -> msg) -> Cmd msg
getWorkstreams =
    get "/v1/workstreams" (D.field "workstreams" (D.list summary))


getWorkstreamsIn : String -> (Result Error (List Summary) -> msg) -> Cmd msg
getWorkstreamsIn inScope =
    get ("/v1/workstreams" ++ query [ ( "scope", inScope ) ]) (D.field "workstreams" (D.list summary))


createWorkstream :
    { title : String, repo : String, base : String, path : String, brief : String, unique : Bool, stages : List String, prs : List String, models : List ( String, ModelChoice ), cloud : Bool }
    -> (Result Error Workstream -> msg)
    -> Cmd msg
createWorkstream w =
    post "/v1/workstreams"
        (E.object <|
            [ ( "title", E.string w.title )
            , ( "repo", E.string w.repo )
            , ( "base", E.string w.base )
            , ( "path", E.string w.path )
            , ( "brief", E.string w.brief )
            , ( "unique", E.bool w.unique )
            , ( "stages", E.list E.string w.stages )
            , ( "prs", E.list E.string w.prs )
            , ( "engine", E.string (if w.cloud then "cloud" else "default") )

            -- Only the overrides: fab fills in its defaults.
            , ( "models", E.object (List.map (Tuple.mapSecond (modelFields >> E.object)) w.models) )
            ]
        )
        (D.field "workstream" workstream)


type alias ModelChoice =
    { model : String, provider : String, effort : String }


modelChoice : Decoder ModelChoice
modelChoice =
    D.map3 ModelChoice (str "model") (str "provider") (str "effort")


modelFields : ModelChoice -> List ( String, E.Value )
modelFields route =
    [ ( "model", route.model ), ( "provider", route.provider ), ( "effort", route.effort ) ]
        |> List.filter (Tuple.second >> (/=) "")
        |> List.map (Tuple.mapSecond E.string)


{-| Models are the choices for a workstream's agents: the builder, the gate's
finders and editor, and the reporter.
-}
type alias Models =
    { build : ModelChoice, gate : ModelChoice, report : ModelChoice }


engineModels : Models
engineModels =
    Models (ModelChoice "" "" "") (ModelChoice "" "" "") (ModelChoice "" "" "")


models : Decoder Models
models =
    D.map3 Models (D.field "build" modelChoice) (D.field "gate" modelChoice) (D.field "report" modelChoice)


encodeModels : Models -> E.Value
encodeModels m =
    E.object (List.map (Tuple.mapSecond (modelFields >> E.object)) [ ( "build", m.build ), ( "gate", m.gate ), ( "report", m.report ) ])


{-| Defaults are what a new workstream starts with. cloudEngine is the version
Dagger Cloud engines are pinned to, or why none can be asked for. tangled is
the handle of the account connected there, "" if none is. automatic are the
repositories where fab opens pull requests without asking.
-}
type alias Defaults =
    { models : Models, cloudEngine : Result String String, tangled : String, automatic : List String }


getDefaults : (Result Error Defaults -> msg) -> Cmd msg
getDefaults =
    get "/v1/settings"
        (D.map4 Defaults
            (D.field "models" models)
            (opt "cloudEngine" (D.oneOf [ D.map Ok (D.field "version" D.string), D.map Err (D.field "error" D.string) ]) (Err ""))
            tangledHandle
            (opt "automaticOpening" automaticOpening [])
        )


automaticOpening : Decoder (List String)
automaticOpening =
    D.list (D.field "repo" D.string)


{-| Ask again before opening pull requests on a repository. Returns the others.
-}
askAgain : String -> (Result Error (List String) -> msg) -> Cmd msg
askAgain repo toMsg =
    Http.request
        { method = "DELETE"
        , headers = []
        , url = "/v1/settings/automatic-opening"
        , body = Http.jsonBody (E.object [ ( "repo", E.string repo ) ])
        , expect = expect toMsg (D.field "automaticOpening" automaticOpening)
        , timeout = Nothing
        , tracker = Nothing
        }


tangledHandle : Decoder String
tangledHandle =
    D.at [ "tangled", "handle" ] D.string


{-| The login gh has on fab's machine, "" if none, or why it can't be told.
-}
getGitHub : (Result Error (Result String String) -> msg) -> Cmd msg
getGitHub =
    get "/v1/settings/github" (D.oneOf [ D.map Err (D.field "error" D.string), D.map Ok (D.field "login" D.string) ])


connectTangled : { handle : String, password : String } -> (Result Error String -> msg) -> Cmd msg
connectTangled account toMsg =
    post "/v1/settings/tangled" (E.object [ ( "handle", E.string account.handle ), ( "password", E.string account.password ) ]) tangledHandle toMsg


removeTangled : (Result Error String -> msg) -> Cmd msg
removeTangled toMsg =
    Http.request
        { method = "DELETE"
        , headers = []
        , url = "/v1/settings/tangled"
        , body = Http.jsonBody (E.object [])
        , expect = expect toMsg tangledHandle
        , timeout = Nothing
        , tracker = Nothing
        }


saveDefaultModels : Models -> (Result Error Models -> msg) -> Cmd msg
saveDefaultModels m =
    post "/v1/settings/models" (encodeModels m) (D.field "models" models)


{-| CatalogModel is a model a workstream's agents can be given: model and
provider are what the workstream records (provider "" when Dagger infers
it from the name); group is the provider it is listed under.
-}
type alias CatalogModel =
    { model : String
    , provider : String
    , group : String
    , groupName : String
    , name : String
    , contextWindow : Int
    , inputPrice : Float
    , outputPrice : Float
    , recommended : Bool
    , efforts : List String
    }


catalogModel : Decoder CatalogModel
catalogModel =
    D.succeed CatalogModel
        |> andMap (str "model")
        |> andMap (str "provider")
        |> andMap (str "group")
        |> andMap (str "groupName")
        |> andMap (str "name")
        |> andMap (int "contextWindow")
        |> andMap (opt "inputPrice" D.float 0)
        |> andMap (opt "outputPrice" D.float 0)
        |> andMap (bool "recommended")
        |> andMap (strs "efforts")


getModels : (Result Error (List CatalogModel) -> msg) -> Cmd msg
getModels =
    get "/v1/models" (D.field "models" (D.list catalogModel))


type alias Cloud =
    { org : String
    , url : String
    }


cloud : Decoder (Maybe Cloud)
cloud =
    D.nullable (D.map2 Cloud (str "org") (str "url"))


{-| SessionEngine is a Dagger Cloud engine: the version asked for, and what it
said it was.
-}
type alias SessionEngine =
    { pin : String, version : String, name : String }


type alias WsSession =
    { ws : String
    , traceId : String
    , housekeeping : Bool
    , startedAt : Int
    , endedAt : Maybe Int
    , engine : Maybe SessionEngine
    }


wsSession : Decoder WsSession
wsSession =
    D.map6 WsSession
        (str "ws")
        (str "traceId")
        (bool "housekeeping")
        (time "startedAt")
        (maybeTime "endedAt")
        (opt "engine" (D.nullable (D.map3 SessionEngine (str "pin") (str "version") (str "name"))) Nothing)


type alias Question =
    { instance : Int
    , id : String
    , ws : String
    , key : String
    , kind : String
    , text : String
    , options : List String
    , recommended : String
    , design : Bool
    , answer : Maybe String
    , askedAt : Int
    , closedAt : Maybe Int
    , opening : Maybe Opening
    }


{-| The draft an open question of kind "opening" would open, on someone
else's project. note is the owner's from the last time fab asked; automatic is
whether fab opens later ones there without asking, as set now; revision names
all of it.
-}
type alias Opening =
    { name : String
    , note : String
    , title : String
    , body : String
    , automatic : Bool
    , revision : String
    }


opening : Decoder Opening
opening =
    D.map6 Opening (str "name") (str "note") (str "title") (str "body") (bool "automatic") (str "revision")


question : Decoder Question
question =
    D.succeed Question
        |> andMap (int "instance")
        |> andMap (str "id")
        |> andMap (str "ws")
        |> andMap (str "key")
        |> andMap (str "kind")
        |> andMap (str "text")
        |> andMap (strs "options")
        |> andMap (str "recommended")
        |> andMap (bool "design")
        |> andMap (opt "answer" (D.map Just D.string) Nothing)
        |> andMap (time "askedAt")
        |> andMap (maybeTime "closedAt")
        |> andMap (opt "opening" (D.map Just opening) Nothing)


type alias Report =
    { name : String
    , url : String
    , at : Int
    , final : Bool
    , previous : Bool
    , result : Maybe Note
    }


report : Decoder Report
report =
    D.map6 Report (str "name") (str "url") (time "at")
        (D.field "final" D.bool)
        (D.field "previous" D.bool)
        (D.maybe (D.field "result" note))


type alias Activity =
    { key : String, at : String, id : String, title : String, from : String, to : String, state : String, question : String }


getActivity : (Result Error (List Activity) -> msg) -> Cmd msg
getActivity toMsg =
    let
        entry =
            D.map8 Activity (str "key") (str "at") (str "id") (str "title") (str "from") (str "to") (str "state") (str "question")
    in
    Http.request
        { method = "GET"
        , headers = []
        , url = "/v1/activity?live=1"
        , body = Http.emptyBody
        , expect = expect toMsg (D.list entry)
        , timeout = Just 5000
        , tracker = Nothing
        }


{-| FeedEntry is one change, as /v1/events streams it; data is kept as
JSON, read by what renders it.
-}
type alias FeedEntry =
    { seq : Int
    , ws : String
    , type_ : String
    , data : D.Value
    , at : Int
    , traceId : String
    , spanId : String
    }


feedEntry : Decoder FeedEntry
feedEntry =
    D.succeed FeedEntry
        |> andMap (int "seq")
        |> andMap (str "ws")
        |> andMap (str "type")
        |> andMap (opt "data" D.value E.null)
        |> andMap (time "at")
        |> andMap (str "traceId")
        |> andMap (str "spanId")


type alias WorkstreamDetail =
    { ws : Workstream
    , task : Maybe Note
    , origin : String
    , steers : List { text : String, byChief : Bool }
    , notifications : List Notification
    , notifyRefused : List String
    , resultsSince : Int
    , parents : List String
    , session : String
    , state : D.Value
    , delivery : D.Value
    , draftDiff : Maybe DraftDiff
    , agents : List Agent
    , questions : List Question
    , reports : List Report
    , log : List FeedEntry
    , cloud : Maybe Cloud
    , sessions : List WsSession
    , fabTrace : String
    }


workstreamDetail : Decoder WorkstreamDetail
workstreamDetail =
    D.succeed WorkstreamDetail
        |> andMap (D.field "workstream" workstream)
        |> andMap (opt "task" (D.map Just note) Nothing)
        |> andMap (str "origin")
        |> andMap (opt "steers" (D.list (D.map2 (\s by -> { text = s, byChief = by == "chief" }) (str "text") (str "by"))) [])
        |> andMap (opt "notifications" (D.list notification) [])
        |> andMap (strs "notifyRefused")
        |> andMap (time "resultsSince")
        |> andMap (strs "parents")
        |> andMap (str "session")
        |> andMap (opt "state" D.value E.null)
        |> andMap (opt "delivery" D.value E.null)
        |> andMap (opt "draftDiff" (D.map Just draftDiff) Nothing)
        |> andMap (opt "agents" (D.list agent) [])
        |> andMap (opt "questions" (D.list question) [])
        |> andMap (opt "reports" (D.list report) [])
        |> andMap (opt "log" (D.list feedEntry) [])
        |> andMap (opt "cloud" cloud Nothing)
        |> andMap (opt "sessions" (D.list wsSession) [])
        |> andMap (str "fabTrace")


getWorkstream : String -> (Result Error WorkstreamDetail -> msg) -> Cmd msg
getWorkstream id =
    get ("/v1/workstreams/" ++ escape id) workstreamDetail


steer : String -> String -> (Result Error () -> msg) -> Cmd msg
steer id text =
    post ("/v1/workstreams/" ++ escape id ++ "/steer") (E.object [ ( "text", E.string text ) ]) (D.succeed ())


{-| Notification is context you gave a workstream, and the agents that have
it. It is active until withdrawn, replaced (by another's id, else 0) or
finished with the work.
-}
type alias Notification =
    { id : Int
    , text : String
    , createdAt : Int
    , withdrawnAt : Maybe Int
    , replacedBy : Int
    , finished : Bool
    , deliveries : List { handle : String, role : String, unit : String }
    }


notification : Decoder Notification
notification =
    D.map7 Notification (int "id") (str "text") (time "createdAt") (maybeTime "withdrawnAt") (int "replacedBy") (bool "finished")
        (opt "deliveries" (D.list (D.map3 (\handle r name -> { handle = handle, role = r, unit = name }) (str "handle") (str "role") (str "name"))) [])


{-| Notified is what became of a selection: the workstreams that took it, and
the finished ones, each with its phase.
-}
type alias Notified =
    { sent : List String, skipped : List ( String, String ) }


notify : { workstreams : List String, text : String, replaces : Int } -> (Result Error Notified -> msg) -> Cmd msg
notify n =
    post "/v1/notifications"
        (E.object [ ( "workstreams", E.list E.string n.workstreams ), ( "text", E.string n.text ), ( "replaces", E.int n.replaces ) ])
        (D.map2 Notified
            (opt "notifications" (D.list (str "ws")) [])
            (opt "skipped" (D.list (D.map2 Tuple.pair (str "ws") (str "reason"))) [])
        )


withdrawNotification : Int -> (Result Error () -> msg) -> Cmd msg
withdrawNotification id =
    post ("/v1/notifications/" ++ String.fromInt id ++ "/withdraw") (E.object []) (D.succeed ())


changeModels : String -> Models -> Models -> (Result Error Models -> msg) -> Cmd msg
changeModels id expected next =
    post ("/v1/workstreams/" ++ escape id ++ "/model")
        (E.object [ ( "expected", encodeModels expected ), ( "choice", encodeModels next ) ])
        models


{-| changeStages queues the choice: the factory applies it to where the
workstream is by then.
-}
changeStages : String -> List String -> (Result Error () -> msg) -> Cmd msg
changeStages id stages =
    post ("/v1/workstreams/" ++ escape id ++ "/stages") (E.object [ ( "stages", E.list E.string stages ) ]) (D.succeed ())


previewUpgrade : String -> (Result Error String -> msg) -> Cmd msg
previewUpgrade id =
    get ("/v1/workstreams/" ++ escape id ++ "/upgrade") (D.field "generation" D.string)


upgradeSession : String -> String -> (Result Error String -> msg) -> Cmd msg
upgradeSession id generation =
    post ("/v1/workstreams/" ++ escape id ++ "/upgrade") (E.object [ ( "generation", E.string generation ) ]) (str "traceId")


tick : String -> (Result Error () -> msg) -> Cmd msg
tick id =
    post ("/v1/workstreams/" ++ escape id ++ "/tick") (E.object []) (D.succeed ())



-- FACTORY TOKEN USAGE


usageHref : String -> String -> String
usageHref window ws =
    "/usage" ++ query [ ( "window", window ), ( "ws", ws ) ]


type alias UsageGroup =
    { uncached : Int, reads : Int, writes : Int, output : Int
    , calls : Int, missing : Int, agents : Int, covered : Int
    , warm : Int, warmInput : Int, compactions : Int
    }


type alias UsageCall =
    { uncached : Int, reads : Int, writes : Int, output : Int }


-- compactions: the calls in series, from 0, that wrote a summary.
type alias AgentUsage =
    { key : String, ws : String, created : String, role : String, round : String
    , total : UsageGroup, series : List (Maybe UsageCall), configured : Maybe UsageConfig
    , compactions : List Int
    }


type alias UsageConfig =
    { provider : String, model : String }


type alias StreamUsage =
    { total : UsageGroup, parts : List ( String, UsageGroup ), configured : Maybe UsageConfig, mixed : Bool }


type alias UsageSummary =
    { since : String, until : String, total : UsageGroup
    , streams : List ( String, StreamUsage )
    , agents : List AgentUsage
    , archives : Int, invalid : Int, omitted : Int, live : Int, unavailable : Int
    }


getUsage : String -> String -> (Result Error UsageSummary -> msg) -> Cmd msg
getUsage window ws =
    let
        group =
            D.succeed UsageGroup
                |> andMap (D.field "uncached" D.int)
                |> andMap (D.field "reads" D.int)
                |> andMap (D.field "writes" D.int)
                |> andMap (D.field "output" D.int)
                |> andMap (D.field "calls" D.int)
                |> andMap (D.field "missing" D.int)
                |> andMap (D.field "agents" D.int)
                |> andMap (D.field "covered" D.int)
                |> andMap (D.field "warm" D.int)
                |> andMap (D.field "warmInput" D.int)
                |> andMap (int "compactions")

        call =
            D.map4 UsageCall (D.index 0 D.int) (D.index 1 D.int) (D.index 2 D.int) (D.index 3 D.int)

        agentUsage =
            D.map8 AgentUsage (str "key") (str "ws") (str "created") (str "role") (str "round")
                (D.field "total" group) (D.field "series" (D.list (D.nullable call))) configured
                |> andMap (opt "compactions" (D.list D.int) [])

        configured =
            opt "configured" (D.map Just (D.map2 UsageConfig (str "provider") (str "model"))) Nothing

        stream =
            D.map4 StreamUsage (D.field "total" group) (D.field "parts" (D.keyValuePairs group)) configured (bool "mixed")

        usageSummary =
            D.succeed UsageSummary
                |> andMap (D.field "since" D.string)
                |> andMap (D.field "until" D.string)
                |> andMap (D.field "total" group)
                |> andMap (D.field "streams" (D.keyValuePairs stream))
                |> andMap (D.field "agents" (D.list agentUsage))
                |> andMap (D.field "archives" D.int)
                |> andMap (D.field "invalid" D.int)
                |> andMap (D.field "omitted" D.int)
                |> andMap (D.field "live" D.int)
                |> andMap (D.field "unavailable" D.int)
    in
    get ("/v1/token-usage/summary" ++ query [ ( "window", window ), ( "ws", ws ) ]) usageSummary



-- AGENTS


type alias TokenUsage =
    { input : Int
    , output : Int
    , cached : Int
    , total : Int
    }


tokenUsage : Decoder TokenUsage
tokenUsage =
    D.map4 TokenUsage (int "inputTokens") (int "outputTokens") (int "cachedTokenReads") (int "totalTokens")


type ToolActivity
    = Read String
    | Proposed String Bool -- its current version, and whether the draft already existed
    | Changed String String String


toolActivity : Decoder ToolActivity
toolActivity =
    D.oneOf
        [ D.map2 Proposed (D.field "proposal" D.string) (bool "revised")
        , D.map Read (D.field "read" D.string)
        , D.map3 Changed (D.field "verb" D.string) (D.field "path" D.string) (str "target")
        ]


-- A call that asked the owner to answer a question here, "presented" or
-- "recorded". Its live form may have since moved further down.
type alias Asked =
    { path : String, how : String, later : Bool }


type alias Block =
    { kind : String
    , text : String
    , toolName : String
    , callId : String
    , arguments : String
    , errored : Bool
    , activity : Maybe ToolActivity
    , asked : Maybe Asked
    }


block : Decoder Block
block =
    D.map8 Block
        (str "kind")
        (str "text")
        (str "toolName")
        (str "callId")
        (opt "arguments"
            (D.oneOf [ D.string, D.map (E.encode 0) D.value ])
            ""
        )
        (bool "errored")
        (opt "activity" (D.map Just toolActivity) Nothing)
        (D.maybe (D.field "activity" (D.map3 Asked (D.field "path" D.string) (D.field "question" D.string) (bool "later"))))


type alias Transcript =
    { role : String
    , text : String
    , blocks : List Block
    , usage : Maybe TokenUsage
    , turnState : String
    , images : List Images.Image
    , sendState : String
    , ref : String
    , event : Maybe FabEvent
    }


transcript : Decoder Transcript
transcript =
    D.map8 Transcript (str "role") (str "text") (opt "blocks" (D.list block) []) (opt "tokenUsage" (D.map Just tokenUsage) Nothing)
        (str "turnState") (opt "images" Images.decoder []) (str "sendState") (str "ref")
        |> andMap (opt "event" (D.map Just fabEvent) Nothing)


-- CONVERSATIONS


type alias Conversation =
    { id : String, title : String, state : String, choice : ModelChoice, updatedAt : Int, pending : Int, settings : ThreadSettings
    , keepGoing : Bool
    , watching : Int
    , automatic : Bool -- fab, not the owner, started the latest turn
    }


type alias ThreadSettings =
    { pinned : Bool, archived : Bool }


threadSettings : Decoder ThreadSettings
threadSettings =
    D.map2 ThreadSettings (bool "pinned") (bool "archived")


conversation : Decoder Conversation
conversation =
    D.map7 Conversation
        (D.field "id" D.string)
        (D.field "title" D.string)
        (D.field "state" D.string)
        modelChoice
        (D.field "updatedAt" (D.map When.parse D.string))
        (int "pending")
        threadSettings
        |> andMap (bool "keepGoing")
        |> andMap (int "watching")
        |> andMap (bool "automatic")


{-| What the list says of a conversation beyond its title and state: what
only the owner can settle, what happened while he was away, and the proposals
he hasn't decided. sidebar.go sums it up.
-}
type alias Entry =
    { need : Maybe Stop
    , updates : List Update -- each turn Fab started, oldest first
    , since : { dismissed : Bool, at : Int } -- when he dismissed what came before, or wrote
    , work : List WorkLine -- under way, or got somewhere no update tells of
    , proposals : List ProposalLine
    , through : Maybe Through -- what dismissing it clears
    }


noEntry : Entry
noEntry =
    Entry Nothing [] { dismissed = False, at = 0 } [] [] Nothing


-- kind: answer, permission, failed or interrupted.
type alias Stop =
    { kind : String, text : String, more : Int }


-- at: when the turn ended. state: idle, failed or interrupted.
type alias Update =
    { turn : Int, at : Int, state : String, items : List Told }


-- What had happened to a workstream by then, in a word or three. "to merge"
-- only while it still waits for that.
type alias Told =
    { workstream : String, outcome : String, at : Int, deleted : Bool }


-- state: running, review, merge, draft (left in fab), merged, done, question,
-- failed, stopped or deleted.
type alias WorkLine =
    { workstream : String, state : String, at : Int }


type alias ProposalLine =
    { slot : Int, path : String, at : Int }


-- As the server wrote the times: milliseconds would lose some of them.
type alias Through =
    { turn : Int, ended : String, started : String }


sidebar : Decoder Entry
sidebar =
    D.map6 Entry
        (opt "need" (D.map Just (D.map3 Stop (str "kind") (str "text") (int "more"))) Nothing)
        (opt "updates" (D.list updated) [])
        (opt "since" (D.map2 (\why at -> { dismissed = why == "dismissed", at = at }) (str "why") (time "at")) noEntry.since)
        (opt "work" (D.list (D.map3 WorkLine (str "workstream") (str "state") (time "at"))) [])
        (opt "proposals" (D.list (D.map3 ProposalLine (int "slot") (str "path") (time "at"))) [])
        (opt "through" (D.map Just (D.map3 Through (int "turn") (str "ended") (str "started"))) Nothing)


updated : Decoder Update
updated =
    D.map4 Update (int "turn") (time "at") (str "state") <|
        opt "items" (D.list (D.map4 Told (str "workstream") (str "outcome") (time "at") (bool "deleted"))) []


-- What woke a conversation, instead of a message from the owner.
type alias FabEvent =
    { keepGoing : Bool, at : Int, items : List Wake }


-- kind: watch, on, question, note or error. phase, label and at say where,
-- why and when the workstream stopped, which can be before the turn.
type alias Wake =
    { kind : String, watch : Int, workstream : String, phase : String, label : String, at : Int, reason : String, outcome : Maybe Outcome
    , now : String, id : String, text : String, options : List String, recommended : String, last : Bool
    }


-- As the step that ended the work, or left only the merge, made it.
-- reached: done, stopped or handoff.
type alias Outcome =
    { reached : String, reason : String, review : String, prs : List OutcomePull, evidence : List String }


type alias OutcomePull =
    { url : String, title : String, state : String, draft : Bool, owned : Bool, name : String }


fabEvent : Decoder FabEvent
fabEvent =
    let
        wake =
            D.map8 Wake (str "kind") (int "watch") (str "workstream") (str "phase") (str "label") (time "at") (str "reason") (opt "outcome" (D.map Just outcome) Nothing)
                |> andMap (str "now")
                |> andMap (str "id")
                |> andMap (str "text")
                |> andMap (strs "options")
                |> andMap (str "recommended")
                |> andMap (bool "last")
    in
    D.map3 FabEvent (bool "keepGoing") (time "at") (opt "items" (D.list wake) [])


outcome : Decoder Outcome
outcome =
    D.map5 Outcome (str "reached") (str "reason") (str "review")
        (opt "prs" (D.list (D.map6 OutcomePull (str "url") (str "title") (str "state") (bool "draft") (bool "owned") (str "name"))) [])
        (strs "evidence")


-- A chief's reason to come back whenever a workstream stops, until it ends.
-- ended: "", met, cancelled or deleted. delivered is the turn told how.
type alias Watch =
    { id : Int, turn : Int, workstream : String, title : String, reason : String, ended : String, outcome : Maybe Outcome, delivered : Int
    , returns : List WatchReturn
    }


type alias WatchReturn =
    { turn : Int, phase : String, label : String }


watch : Decoder Watch
watch =
    D.map8 Watch (int "id") (int "turn") (str "workstream") (str "title") (str "reason") (str "ended") (opt "outcome" (D.map Just outcome) Nothing) (int "delivered")
        |> andMap (opt "returns" (D.list (D.map3 WatchReturn (int "turn") (str "phase") (str "label"))) [])


-- A period with Keep going on (offAt is 0 if it still is), and what the
-- chief decided itself in it.
type alias Delegation =
    { onAt : Int, offAt : Int, actions : List Delegated }


type alias Delegated =
    { turn : Int, at : Int, verb : String, target : String, workstream : String, reason : String }


delegation : Decoder Delegation
delegation =
    D.map3 Delegation (time "onAt") (time "offAt")
        (opt "actions" (D.list (D.map6 Delegated (int "turn") (time "at") (str "verb") (str "target") (str "workstream") (str "reason"))) [])


type Operation
    = Draft
    | MoveNote String (List String) (List String)
    | DeleteNoteProposal
    | SteerWorkstream Steer


-- A message for an existing workstream, not a note: its proposal has an
-- empty note.
type alias Steer =
    { workstream : String, text : String, images : List Images.Image, event : Int }


type alias SteerContent =
    { text : String, images : List Images.Image }


steerDraft : Decoder Steer
steerDraft =
    D.map4 Steer (D.field "workstream" D.string) (D.field "text" D.string) (D.field "images" Images.decoder) (int "event")


-- What the owner reads of a proposal, at any of its versions.
type alias DraftContent =
    { note : Note, steer : Maybe SteerContent, to : String, reason : String }


draftContent : Decoder DraftContent
draftContent =
    D.map4 DraftContent (D.field "note" note)
        (opt "steer" (D.map Just (D.map2 SteerContent (D.field "text" D.string) (D.field "images" Images.decoder))) Nothing)
        (str "to")
        (str "reason")


proposalContent : Proposal -> DraftContent
proposalContent p =
    case p.operation of
        SteerWorkstream s ->
            DraftContent p.note (Just (SteerContent s.text s.images)) "" p.reason

        MoveNote to _ _ ->
            DraftContent p.note Nothing to p.reason

        _ ->
            DraftContent p.note Nothing "" p.reason


-- author is "chief", "owner" or "" if unknown; at is 0 if unknown.
type alias DraftVersion =
    { version : String, author : String, at : Int, content : DraftContent }


getDraftVersions : String -> Int -> (Result Error (List DraftVersion) -> msg) -> Cmd msg
getDraftVersions thread slot =
    conversationRequest ("/" ++ escape thread ++ "/proposals/" ++ String.fromInt slot ++ "/versions") Nothing
        (D.field "versions" (D.list (D.map4 DraftVersion (D.field "version" D.string) (str "author") (time "at") draftContent)))


markSeen : String -> Int -> String -> (Result Error () -> msg) -> Cmd msg
markSeen thread slot version =
    conversationRequest ("/" ++ escape thread ++ "/proposals/seen")
        (Just (E.object [ ( "slot", E.int slot ), ( "version", E.string version ) ]))
        (D.succeed ())


proposalPath : Proposal -> String
proposalPath p =
    case p.operation of
        SteerWorkstream s ->
            s.workstream

        _ ->
            p.note.id


type alias Proposal =
    { slot : Int, version : String, state : String, turns : List Int, base : Maybe Note, note : Note, prerequisite : String
    , operation : Operation, reason : String, withdrawal : String, suggested : List String, snapshot : String, startCandidate : Bool, acceptedFrom : String
    , draftMoves : List ( String, String ), ownerEdit : Bool
    , parentTask : String, parentSince : String
    , earlier : Bool -- drafted before the messages we have
    , edits : Int
    , editedAt : Int -- 0 if never, or unknown
    , seen : String -- the version the owner last had open
    , seenContent : Maybe DraftContent -- if it has changed since
    }


operation : Decoder Operation
operation =
    str "operation"
        |> D.andThen
            (\kind ->
                case kind of
                    "" ->
                        D.succeed Draft

                    "move" ->
                        D.field "move" (D.map3 MoveNote (D.field "to" D.string) (D.field "notes" (D.list D.string)) (D.field "references" (D.list D.string)))

                    "deletion" ->
                        D.succeed DeleteNoteProposal

                    "steer" ->
                        D.map SteerWorkstream (D.field "steer" steerDraft)

                    _ ->
                        D.fail "Unknown proposal operation"
            )


proposal : Decoder Proposal
proposal =
    D.map8 (Proposal -1) (D.field "version" D.string) (D.field "state" D.string)
        (D.field "turns" (D.list D.int)) (D.field "base" (D.nullable note)) (D.field "note" note) (str "prerequisite")
        operation (str "reason")
        |> andMap (str "withdrawal")
        |> andMap (D.oneOf [ D.field "suggested" (D.list D.string), D.succeed [] ])
        |> andMap (str "snapshot")
        |> andMap (bool "startCandidate")
        |> andMap (str "acceptedFrom")
        |> andMap (opt "draftMoves" (D.list (D.map2 Tuple.pair (str "from") (str "reason"))) [])
        |> andMap (bool "ownerEdit")
        |> andMap (str "parentTask")
        |> andMap (str "parentSince")
        |> andMap (bool "earlier")
        |> andMap (int "edits")
        |> andMap (time "editedAt")
        |> andMap (str "seen")
        |> andMap (opt "seenContent" (D.map Just draftContent) Nothing)


type alias Readiness =
    { cursor : String, reasons : Dict String String, targets : Dict String SteerTarget }


-- The workstream a pending steer was drafted for, as it is now. No phase
-- if it's gone, even if another has taken its path.
type alias SteerTarget =
    { path : String, title : String, phase : String, waiting : Bool }


proposalReadiness : String -> String -> (Result Error (Maybe Readiness) -> msg) -> Cmd msg
proposalReadiness thread cursor =
    conversationRequest ("/" ++ escape thread ++ "/proposals?readiness=" ++ escape cursor) Nothing
        (D.nullable
            (D.map3 Readiness
                (D.field "cursor" D.string)
                (D.field "reasons" (D.dict D.string))
                (opt "targets" (D.dict (D.map4 SteerTarget (str "path") (str "title") (str "phase") (bool "waiting"))) Dict.empty)
            )
        )


startAccepted : Proposal -> (Result Error Workstream -> msg) -> Cmd msg
startAccepted p =
    post "/v1/workstreams"
        (E.object [ ( "path", E.string p.note.id ), ( "acceptedVersion", E.string p.version ) ])
        (D.field "workstream" workstream)


revisesText : Proposal -> Bool
revisesText p =
    Maybe.map .text p.base /= Just p.note.text


reviewProposal : String -> String -> Proposal -> String -> (Result Error Proposal -> msg) -> Cmd msg
reviewProposal thread action p token =
    let
        n =
            p.note

        items =
            List.filter (String.trim >> (/=) "") >> E.list E.string

        fields =
            if action == "edit" && p.operation /= Draft then
                [ ( "kind", E.string n.kind ), ( "text", E.string n.text ) ]

            else if action == "edit" then
                [ ( "images", E.list Images.encode n.images )
                , ( "kind", E.string n.kind ), ( "text", E.string n.text )
                , ( "status", E.string n.status ), ( "by", E.string n.by )
                , ( "evidence", items n.evidence ), ( "labels", items n.labels )
                , ( "blockedBy", items n.blockedBy ), ( "context", items n.context ), ( "blocking", E.bool n.blocking )
                , ( "design", E.bool n.design ), ( "options", items n.options )
                , ( "recommended", E.string n.recommended )
                ]

            else
                []

        confirmation =
            case p.operation of
                Draft ->
                    if action == "accept" && p.parentTask /= "" then
                        [ ( "parentTask", E.string p.parentTask ), ( "parentSince", E.string p.parentSince ) ]
                    else
                        []

                MoveNote _ _ _ ->
                    if action == "accept" then
                        [ ( "operation", E.string "move" ), ( "revise", E.bool (revisesText p) ) ]
                    else
                        []

                DeleteNoteProposal ->
                    [ ( "operation", E.string "deletion" ), ( "token", E.string token ) ]

                SteerWorkstream _ ->
                    []

        payload =
            E.object
                ([ ( "version", E.string p.version )
                 , ( "rejected", E.list E.string (if action == "accept" then p.suggested else []) )
                 , ( "note", E.object (( "id", E.string n.id ) :: fields) )
                 ] ++ confirmation
                )
    in
    conversationRequest ("/" ++ escape thread ++ "/proposals/" ++ action) (Just payload) proposal


-- Send names the reviewed version, never replacement text. Repeating it is
-- safe: the server returns the original receipt.
reviewSteer : String -> String -> Proposal -> Steer -> (Result Error Proposal -> msg) -> Cmd msg
reviewSteer thread action p s =
    let
        ( path, fields ) =
            case action of
                "edit" ->
                    ( "edit", [ ( "text", E.string s.text ), ( "images", E.list Images.encode s.images ) ] )

                "reopen" ->
                    ( "send", [ ( "reopen", E.bool True ) ] )

                _ ->
                    ( action, [] )
    in
    conversationRequest ("/" ++ escape thread ++ "/steers/" ++ path)
        (Just (E.object ([ ( "version", E.string p.version ), ( "workstream", E.string s.workstream ) ] ++ fields)))
        proposal


-- phase is its workstream's, if it has one.
type alias Related =
    { turn : Int, path : String, kind : String, phase : Maybe String, relation : String, mentions : List String }


related : Decoder Related
related =
    D.map6 Related (int "turn") (str "path") (str "kind") (opt "phase" (D.map Just D.string) Nothing) (str "relation")
        (opt "mentions" (D.list D.string) [])


type alias ConversationDetail =
    { conversation : Conversation, messages : List Transcript, error : String, proposals : List Proposal, related : List Related, revision : String
    , omitted : Omitted
    , watches : List Watch
    , delegations : List Delegation
    , workstreams : List Related -- those its watches, decisions and Fab events name
    }


-- What the server left out before the messages it returned, to turn a
-- position in them into one in the whole conversation and back.
type alias Omitted =
    { turns : Int, messages : Int, gap : Int, followups : Int, committed : Int, related : Int }


conversationDetail : Decoder ConversationDetail
conversationDetail =
    D.map7 ConversationDetail (D.field "conversation" conversation) (D.field "messages" (D.list transcript)) (str "error")
        -- Append-only history: a slot stays with the proposal through
        -- revisions and settlement, even if the path is proposed again. It
        -- counts those left out too.
        (opt "proposals" (D.list (D.map2 (\slot p -> { p | slot = slot }) (opt "slot" D.int -1) proposal)) []
            |> D.map (List.indexedMap (\i p -> if p.slot < 0 then { p | slot = i } else p))
        )
        (opt "related" (D.list related) [])
        -- Retry must target the exact failure, without rounding the timestamp.
        (D.at [ "conversation", "updatedAt" ] D.string)
        (opt "omitted" (D.map6 Omitted (int "turns") (int "messages") (int "gap") (int "followups") (int "committed") (int "related")) (Omitted 0 0 0 0 0 0))
        |> andMap (opt "watches" (D.list watch) [])
        |> andMap (opt "grants" (D.list delegation) [])
        |> andMap (opt "workstreams" (D.list related) [])


{-| What the page needs of a conversation. Otherwise it starts at the last
compaction. omit is the most committed messages to leave out.
-}
type alias ConversationView =
    { omit : Maybe Int, turn : Int, hit : Maybe ConversationHit, slots : List Int }


viewQuery : ConversationView -> String
viewQuery v =
    let
        positive n =
            if n > 0 then String.fromInt n else ""
    in
    query
        [ ( "omit", Maybe.map String.fromInt v.omit |> Maybe.withDefault "" )
        , ( "turn", positive v.turn )
        , ( "message", Maybe.map (.message >> String.fromInt) v.hit |> Maybe.withDefault "" )
        , ( "followup", Maybe.map (.followup >> positive) v.hit |> Maybe.withDefault "" )
        , ( "slots", String.join "," (List.map String.fromInt v.slots) )
        ]


conversationRequest : String -> Maybe E.Value -> Decoder a -> (Result Error a -> msg) -> Cmd msg
conversationRequest path payload decoder toMsg =
    Http.request
        { method = if payload == Nothing then "GET" else "POST"
        , headers = []
        , url = "/v1/conversations" ++ path
        , body = Maybe.map Http.jsonBody payload |> Maybe.withDefault Http.emptyBody
        , expect = expect toMsg decoder
        , timeout = Just 20000
        , tracker = Nothing
        }


getConversations : (Result Error (List ( Conversation, Entry )) -> msg) -> Cmd msg
getConversations =
    conversationRequest "" Nothing (D.field "conversations" (D.list (D.map2 Tuple.pair conversation (opt "sidebar" sidebar noEntry))))


{-| key is the page's own, for undoing this dismissal and no other. The same
one sent twice dismisses once.
-}
dismissUpdates : String -> String -> Through -> (Result Error () -> msg) -> Cmd msg
dismissUpdates id key through =
    conversationRequest ("/" ++ escape id ++ "/updates/dismiss")
        (Just (E.object [ ( "key", E.string key ), ( "turn", E.int through.turn ), ( "ended", E.string through.ended ), ( "started", E.string through.started ) ]))
        (D.succeed ())


undoDismissal : String -> String -> (Result Error () -> msg) -> Cmd msg
undoDismissal id key =
    conversationRequest ("/" ++ escape id ++ "/updates/undo") (Just (E.object [ ( "key", E.string key ) ])) (D.succeed ())


type alias ConversationHit =
    { id : String, title : String, message : Int, block : Int, kind : String, before : String, match : String, after : String, followup : Int, turn : Int, relation : String }


type alias SearchResults =
    { hits : List ConversationHit, more : Bool }


searchConversations : String -> String -> Bool -> Int -> (Result Error SearchResults -> msg) -> Cmd msg
searchConversations term path activity offset =
    let
        hit =
            D.map8 ConversationHit
                (D.field "id" D.string) (D.field "title" D.string)
                (D.field "message" D.int) (D.field "block" D.int)
                (D.field "kind" D.string) (str "before") (D.field "match" D.string) (str "after")
                |> andMap (int "followup")
                |> andMap (int "turn")
                |> andMap (str "relation")

        params =
            query [ ( "q", term ), ( "path", path ), ( "activity", if activity then "true" else "" ), ( "offset", String.fromInt offset ) ]
    in
    conversationRequest ("/search" ++ params) Nothing
        (D.map2 SearchResults (D.field "hits" (D.list hit)) (D.field "more" D.bool))


getConversation : String -> ConversationView -> (Result Error ConversationDetail -> msg) -> Cmd msg
getConversation id window =
    conversationRequest ("/" ++ escape id ++ viewQuery window) Nothing conversationDetail


type alias Links =
    { related : List Related, workstreams : List Related }


{-| Every turn's links. The detail has those of the turns it returns.
-}
getRelated : String -> (Result Error Links -> msg) -> Cmd msg
getRelated id =
    conversationRequest ("/" ++ escape id ++ "/related") Nothing
        (D.map2 Links (D.field "related" (D.list related)) (opt "workstreams" (D.list related) []))


renameConversation : String -> String -> (Result Error String -> msg) -> Cmd msg
renameConversation id title =
    conversationRequest ("/" ++ escape id ++ "/rename") (Just (E.object [ ( "title", E.string title ) ])) (D.field "title" D.string)


chooseConversationModel : String -> ModelChoice -> (Result Error ModelChoice -> msg) -> Cmd msg
chooseConversationModel id route =
    conversationRequest ("/" ++ escape id ++ "/model") (Just (E.object (modelFields route))) modelChoice


type Organization
    = Pin Bool
    | Archive Bool


organizeConversation : String -> Organization -> (Result Error ThreadSettings -> msg) -> Cmd msg
organizeConversation id action =
    let
        field =
            case action of
                Pin flag ->
                    ( "pinned", E.bool flag )

                Archive flag ->
                    ( "archived", E.bool flag )
    in
    conversationRequest ("/" ++ escape id ++ "/organize") (Just (E.object [ field ])) threadSettings


{-| The owner's switch. No chief or builder has a way to it.
-}
switchKeepGoing : String -> Bool -> (Result Error () -> msg) -> Cmd msg
switchKeepGoing id on =
    conversationRequest ("/" ++ escape id ++ "/keep-going") (Just (E.object [ ( "on", E.bool on ) ])) (D.succeed ())


cancelWatch : String -> Int -> (Result Error () -> msg) -> Cmd msg
cancelWatch id number =
    conversationRequest ("/" ++ escape id ++ "/watches/" ++ String.fromInt number ++ "/cancel") (Just (E.object [])) (D.succeed ())


type ConversationAction
    = Create String ModelChoice Bool -- with Keep going on
    | Continue String String (Maybe Int)
    | Pause String
    | Resume String
    | Retry String String


actOnConversation : ConversationView -> List String -> ConversationAction -> (Result Error ConversationDetail -> msg) -> Cmd msg
actOnConversation window uploads action =
    let
        imageFields =
            if List.isEmpty uploads then
                []
            else
                [ ( "uploads", E.list (\url -> E.object
                    [ ( "type", E.string (if String.startsWith "data:image/png;" url then "image/png" else "image/jpeg") )
                    , ( "data", E.string (String.split "," url |> List.drop 1 |> List.head |> Maybe.withDefault "") )
                    ]) uploads ) ]
    in
    let
        send path fields =
            conversationRequest (path ++ viewQuery window) (Just (E.object fields)) conversationDetail
    in
    case action of
        Create text route keepGoing ->
            send "" (imageFields ++ (( "text", E.string text ) :: modelFields route)
                ++ (if keepGoing then [ ( "keepGoing", E.bool True ) ] else []))

        Continue id text pausedTurn ->
            send ("/" ++ escape id ++ "/messages")
                (imageFields ++ (( "text", E.string text ) :: (case pausedTurn of
                    Just n -> [ ( "pausedTurn", E.int n ) ]
                    Nothing -> []
                )))

        Pause id ->
            send ("/" ++ escape id ++ "/pause") []

        Resume id ->
            send ("/" ++ escape id ++ "/resume") []

        Retry id failedAt ->
            send ("/" ++ escape id ++ "/retry") [ ( "failedAt", E.string failedAt ) ]


-- AGENT DETAIL


type alias AgentDetail =
    { agent : Agent
    , liveState : String
    , liveError : String
    , messages : Maybe (List Transcript)
    , messagesError : String
    , lastReply : String
    , usage : Maybe TokenUsage
    , storedAt : Int
    }


agentDetail : Decoder AgentDetail
agentDetail =
    D.succeed AgentDetail
        |> andMap (D.field "agent" agent)
        |> andMap (opt "live" (str "state") "")
        |> andMap (opt "live" (str "error") "")
        |> andMap (opt "messages" (D.map Just (D.list transcript)) Nothing)
        |> andMap (str "messagesError")
        |> andMap (str "lastReply")
        |> andMap (opt "tokenUsage" (D.map Just tokenUsage) Nothing)
        |> andMap (time "storedAt")


getAgent : String -> (Result Error AgentDetail -> msg) -> Cmd msg
getAgent handle =
    get ("/v1/agents/" ++ escape handle) agentDetail


type alias SendResult =
    { ref : String, delivery : String, resumed : Bool, resumeError : String }


sendToAgent : String -> String -> Bool -> (Result Error SendResult -> msg) -> Cmd msg
sendToAgent handle text resume =
    post ("/v1/agents/" ++ escape handle ++ "/send")
        (E.object [ ( "text", E.string text ), ( "resume", E.bool resume ) ])
        (D.map4 SendResult (str "ref") (str "delivery") (bool "resumed") (str "resumeError"))


{-| agentVerb is "pause", "resume" or "stop"; it answers the agent's state.
-}
agentVerb : String -> String -> (Result Error String -> msg) -> Cmd msg
agentVerb verb handle =
    post ("/v1/agents/" ++ escape handle ++ "/" ++ verb) (E.object []) (str "state")



-- QUESTIONS AND PROMPTS


answerQuestion : Question -> String -> (Result Error () -> msg) -> Cmd msg
answerQuestion q answer =
    post ("/v1/questions/" ++ escape q.id ++ "/answer")
        (E.object [ ( "answer", E.string answer ), ( "expected", E.int q.instance ) ])
        (D.succeed ())


type alias OpeningText =
    { note : String, title : String, body : String }


{-| Open the pull request with this text, unless the draft is no longer the
one shown. automatic: whether to open later ones on this repository without asking.
-}
openPull : Question -> Opening -> OpeningText -> Bool -> (Result Error () -> msg) -> Cmd msg
openPull q draft said automatic =
    post ("/v1/questions/" ++ escape q.id ++ "/open")
        (E.object
            [ ( "instance", E.int q.instance )
            , ( "revision", E.string draft.revision )
            , ( "note", E.string said.note )
            , ( "title", E.string said.title )
            , ( "body", E.string said.body )
            , ( "automatic", E.bool automatic )
            ]
        )
        (D.succeed ())


type alias Requester =
    { agentName : String
    , agentHandle : String
    , module_ : String
    , moduleRef : String
    , function : String
    }


requester : Decoder Requester
requester =
    D.map5 Requester (str "agentName") (str "agentHandle") (str "module") (str "moduleRef") (str "function")


type alias ChoiceOption =
    { id : String
    , label : String
    , description : String
    }


type alias Choice =
    { choices : List ChoiceOption
    , default : String
    , recommended : String
    , allowOther : Bool
    , allowNotes : Bool
    }


choice : Decoder Choice
choice =
    D.map5 Choice
        (opt "choices" (D.list (D.map3 ChoiceOption (str "id") (str "label") (str "description"))) [])
        (str "default")
        (str "recommended")
        (bool "allowOther")
        (bool "allowNotes")


{-| Prompt is a prompt queued in a workstream's session, pending or (with
its resolution) resolved. Only its type's fields mean anything.
-}
type alias Prompt =
    { id : String
    , ws : String
    , type_ : String
    , kind : String
    , title : String
    , message : String
    , requester : Requester
    , traceId : String
    , spanId : String
    , createdAt : Int
    , boolDefault : Maybe Bool
    , stringDefault : String
    , multiline : Bool
    , choice : Choice
    , question : String
    , subject : String
    , danger : Bool
    , decisions : List String
    , resolution : String
    , answeredBy : String
    , answer : String
    , why : String
    }


prompt : Decoder Prompt
prompt =
    D.succeed Prompt
        |> andMap (str "id")
        |> andMap (str "ws")
        |> andMap (str "type")
        |> andMap (str "kind")
        |> andMap (str "title")
        |> andMap (str "message")
        |> andMap (opt "requester" requester (Requester "" "" "" "" ""))
        |> andMap (str "traceId")
        |> andMap (str "spanId")
        |> andMap (time "createdAt")
        |> andMap (opt "boolean" (D.map Just (D.field "default" D.bool)) Nothing)
        |> andMap (opt "string" (str "default") "")
        |> andMap
            (D.oneOf
                [ D.field "string" (bool "multiline")
                , D.field "secret" (bool "multiline")
                , D.succeed False
                ]
            )
        |> andMap (opt "choice" choice (Choice [] "" "" False False))
        |> andMap (opt "approval" (str "question") "")
        |> andMap (opt "approval" (str "subject") "")
        |> andMap (opt "approval" (bool "danger") False)
        |> andMap (opt "approval" (strs "decisions") [])
        |> andMap (str "resolution")
        |> andMap (str "answeredBy")
        |> andMap (str "answer")
        |> andMap (str "why")


{-| The live prompts a conversation's latest turn waits on. Restoring ones
aren't among them until the session supplies them again.
-}
type alias ChiefPrompts =
    { turn : Int
    , restoring : Bool
    , prompts : List Prompt
    }


getChiefPrompts : String -> (Result Error ChiefPrompts -> msg) -> Cmd msg
getChiefPrompts id =
    conversationRequest ("/" ++ escape id ++ "/prompts") Nothing
        (D.map3 ChiefPrompts (D.field "turn" D.int) (bool "restoring") (D.field "prompts" (D.list prompt)))


type PromptAnswer
    = AnswerBool Bool
    | AnswerString String
    | AnswerSecret String
    | AnswerChoice { id : String, other : String, notes : String }
    | AnswerApproval String


answerPrompt : Prompt -> PromptAnswer -> (Result Error () -> msg) -> Cmd msg
answerPrompt p answer =
    let
        body =
            case answer of
                AnswerBool b ->
                    [ ( "boolean", E.bool b ) ]

                AnswerString s ->
                    [ ( "string", E.string s ) ]

                AnswerSecret s ->
                    [ ( "secret", E.string s ) ]

                AnswerChoice c ->
                    [ ( "choice"
                      , E.object
                            (List.filter (\( _, v ) -> v /= E.string "")
                                [ ( "id", E.string c.id ), ( "other", E.string c.other ), ( "notes", E.string c.notes ) ]
                            )
                      )
                    ]

                AnswerApproval d ->
                    [ ( "approval", E.string d ) ]
    in
    post ("/v1/prompts/" ++ escape p.ws ++ "/" ++ escape p.id) (E.object body) (D.succeed ())


getResolvedPrompts : String -> (Result Error (List Prompt) -> msg) -> Cmd msg
getResolvedPrompts ws =
    get ("/v1/prompts" ++ query [ ( "resolved", "1" ), ( "limit", "20" ), ( "ws", ws ) ]) (D.field "prompts" (D.list prompt))


type alias AlwaysAllowed =
    { toml : String
    , path : String
    , scope : String
    , ruleName : String
    , error : String
    }


{-| alwaysAllow previews (or, with save, writes) the fab.toml rule that
would answer prompts like p.
-}
alwaysAllow : Prompt -> String -> Bool -> (Result Error AlwaysAllowed -> msg) -> Cmd msg
alwaysAllow p ruleScope save =
    post ("/v1/prompts/" ++ escape p.ws ++ "/" ++ escape p.id ++ "/rule")
        (E.object [ ( "scope", E.string ruleScope ), ( "save", E.bool save ) ])
        (D.map5 AlwaysAllowed (str "toml") (str "path") (str "scope") (opt "rule" (str "name") "") (str "error"))



-- NOTES


type alias NoteLink =
    { ref : String, id : String, rev : Int, image : Int, kind : String }


type alias NoteFile =
    { name : String, size : Int, mediaType : String, caption : String, sha256 : String }


type alias Note =
    { citation : String
    , files : List NoteFile
    , links : List NoteLink
    , evidenceUrls : Dict String String
    , images : List Images.Image
    , answeredQuestion : String
    , id : String
    , rev : Int
    , kind : String
    , text : String
    , by : String
    , status : String
    , evidence : List String
    , options : List String
    , recommended : String
    , design : Bool
    , labels : List String
    , agent : String
    , blocking : Bool
    , createdAtRaw : String
    , createdAt : Int
    , updatedAt : Int
    , scope : String
    , workstream : Bool
    , ready : Bool
    , blocked : Bool
    , blockedOn : List String
    , blockedBy : List String
    , context : List String
    , blocks : List String
    , leverage : Int
    }


note : Decoder Note
note =
    D.succeed Note
        |> andMap (str "citation")
        |> andMap (opt "files" (D.list (D.map5 NoteFile (str "name") (int "size") (str "type") (str "caption") (str "sha256"))) [])
        |> andMap (opt "links" (D.list (D.map5 NoteLink (str "ref") (str "id") (int "rev") (int "image") (str "kind"))) [])
        |> andMap (opt "evidenceUrls" (D.dict D.string) Dict.empty)
        |> andMap (opt "images" Images.decoder [])
        |> andMap (str "answeredQuestion")
        |> andMap (str "id")
        |> andMap (int "rev")
        |> andMap (str "kind")
        |> andMap (str "text")
        |> andMap (str "by")
        |> andMap (str "status")
        |> andMap (strs "evidence")
        |> andMap (strs "options")
        |> andMap (str "recommended")
        |> andMap (bool "design")
        |> andMap (strs "labels")
        |> andMap (str "agent")
        |> andMap (bool "blocking")
        |> andMap (str "createdAt")
        |> andMap (time "createdAt")
        |> andMap (time "updatedAt")
        |> andMap (str "scope")
        |> andMap (bool "workstream")
        |> andMap (bool "ready")
        |> andMap (bool "blocked")
        |> andMap (strs "blockedOn")
        |> andMap (strs "blockedBy")
        |> andMap (strs "context")
        |> andMap (strs "blocks")
        |> andMap (int "leverage")


type alias Finding =
    { ref : String, ws : String, phase : String, claim : String, status : String, severity : String
    , last : String, detail : String, tasks : List String, suggested : List String
    , first : Int, response : String, checked : Int, open : Bool
    }


getFindings : String -> (Result Error ( List Finding, List String ) -> msg) -> Cmd msg
getFindings params =
    let
        row =
            D.succeed Finding
                |> andMap (D.field "ref" D.string)
                |> andMap (D.field "ws" D.string)
                |> andMap (D.field "phase" D.string)
                |> andMap (D.field "claim" D.string)
                |> andMap (D.field "status" D.string)
                |> andMap (D.field "severity" D.string)
                |> andMap (D.field "last" D.string)
                |> andMap (D.field "detail" D.string)
                |> andMap (D.field "tasks" (D.list D.string))
                |> andMap (D.field "suggested" (D.list D.string))
                |> andMap (int "first")
                |> andMap (str "response")
                |> andMap (int "checked")
                |> andMap (bool "open")
    in
    get ("/v1/findings" ++ params) (D.map2 Tuple.pair (D.field "findings" (D.list row)) (D.field "gaps" (D.list D.string)))


followUp : String -> String -> String -> String -> List String -> (Result Error String -> msg) -> Cmd msg
followUp ref action task brief rejected =
    post "/v1/findings"
        (E.object [ ( "rejected", E.list E.string rejected ), ( "ref", E.string ref ), ( "action", E.string action ), ( "task", E.string task ), ( "text", E.string brief ) ]) D.string


getNotes : List ( String, String ) -> (Result Error (List Note) -> msg) -> Cmd msg
getNotes params =
    get ("/v1/notes" ++ query params) (D.field "notes" (D.list note))


type alias Dependency =
    { id : String, kind : String, title : String, blockers : Int, via : String, viaKind : String }


dependencies : String -> Decoder (List Dependency)
dependencies field =
    opt field (D.list (D.map6 Dependency (str "id") (str "kind") (str "title") (int "blockers") (str "via") (str "viaKind"))) []


type alias NoteHistory =
    { note : Note
    , blockers : List Dependency
    , waiting : List Dependency
    , history : List Note
    , pinned : Bool
    , image : Int
    , revisionCitation : String
    , origin : String
    }


getNote : String -> (Result Error NoteHistory -> msg) -> Cmd msg
getNote id =
    get ("/v1/notes/" ++ escape id)
        (D.map8 NoteHistory (D.field "note" note) (dependencies "blockers") (dependencies "waiting")
            (opt "history" (D.list note) []) (bool "pinned") (int "image") (str "revisionCitation") (str "origin"))


{-| NoteAnswered is where an answer to a QUESTION note went.
-}
type alias NoteAnswered =
    { steered : List String
    , unblocked : List String
    , ready : List String
    , sentTo : List String
    }


answerNote : Note -> String -> (Result Error NoteAnswered -> msg) -> Cmd msg
answerNote n answer =
    post ("/v1/notes/" ++ escape n.id ++ "/answer")
        (E.object
            [ ( "answer", E.string answer )
            , ( "expected", E.object [ ( "rev", E.int n.rev ), ( "createdAt", E.string n.createdAtRaw ) ] )
            ]
        )
        (D.map4 NoteAnswered (strs "steered") (strs "unblocked") (strs "ready") (strs "sentTo"))


getBrief : List ( String, String ) -> (Result Error String -> msg) -> Cmd msg
getBrief params =
    getText ("/v1/brief" ++ B.toQuery (List.map (\( k, v ) -> B.string k v) params))



-- NEEDS, READY, SCOPES


type NeedItem
    = NeedQuestion Question
    | NeedNote Note
    | NeedPrompt (Maybe Cloud) Prompt


type alias Need =
    { id : String
    , ws : String
    , at : Int
    , leverage : Int
    , blocks : List String
    , waiting : Int
    , idle : List String
    , item : NeedItem
    , urgent : Bool
    }


need : Maybe Cloud -> Bool -> Decoder Need
need links urgent =
    D.succeed Need
        |> andMap (str "id")
        |> andMap (str "ws")
        |> andMap (time "at")
        |> andMap (int "leverage")
        |> andMap (strs "blocks")
        |> andMap (int "waiting")
        |> andMap (strs "idle")
        |> andMap
            (D.field "kind" D.string
                |> D.andThen
                    (\k ->
                        case k of
                            "question" ->
                                D.map NeedQuestion (D.field "question" question)

                            "note" ->
                                D.map NeedNote (D.field "note" note)

                            "prompt" ->
                                D.map (NeedPrompt links) (D.field "prompt" prompt)

                            _ ->
                                D.fail ("unknown need " ++ k)
                    )
            )
        |> andMap (D.succeed urgent)


getNeeds : String -> (Result Error (List Need) -> msg) -> Cmd msg
getNeeds inScope =
    get ("/v1/needs" ++ query [ ( "scope", inScope ) ])
        (opt "cloud" cloud Nothing
            |> D.andThen
                (\links ->
                    D.map2 (++)
                        (D.field "needs" (D.list (need links True)))
                        (opt "otherQuestions" (D.list (need links False)) [])
                )
        )


isKnowledge : Note -> Bool
isKnowledge n =
    n.kind == "DECISION" || n.kind == "RESULT"


revisionKey : { a | rev : Int, updatedAt : Int } -> String
revisionKey n =
    String.fromInt n.rev ++ "-" ++ String.fromInt n.updatedAt


type alias Ready =
    { id : String
    , rev : Int
    , updatedAt : Int
    , scope : String
    , title : String
    , brief : String
    , briefIndent : String
    , repos : List String
    , unblocks : List String
    , waiting : Int
    , leverage : Int
    , at : Int
    }


ready : Decoder Ready
ready =
    D.succeed Ready
        |> andMap (str "id")
        |> andMap (int "rev")
        |> andMap (time "updatedAt")
        |> andMap (str "scope")
        |> andMap (str "title")
        |> andMap (str "brief")
        |> andMap (str "briefIndent")
        |> andMap (strs "repos")
        |> andMap (strs "unblocks")
        |> andMap (int "waiting")
        |> andMap (int "leverage")
        |> andMap (time "at")


getReady : String -> (Result Error (List Ready) -> msg) -> Cmd msg
getReady inScope =
    get ("/v1/ready" ++ query [ ( "scope", inScope ) ]) (D.field "ready" (D.list ready))


type alias Scope =
    { path : String
    , depth : Int
    , kind : String
    , status : String
    , title : String
    , titleSource : String
    , origin : String
    , hasBody : Bool
    , answered : Bool
    , phase : String
    , ready : Bool
    , blocked : Bool
    , questions : Int
    , blocking : Int
    , tasks : Int
    , blockedTasks : Int
    , done : Int
    , decisions : Int
    , workstreams : Int
    , leverage : Int
    }


scope : Decoder Scope
scope =
    D.succeed Scope
        |> andMap (str "path")
        |> andMap (int "depth")
        |> andMap (str "kind")
        |> andMap (str "status")
        |> andMap (str "title")
        |> andMap (str "titleSource")
        |> andMap (str "origin")
        |> andMap (bool "hasBody")
        |> andMap (bool "answered")
        |> andMap (str "phase")
        |> andMap (bool "ready")
        |> andMap (bool "blocked")
        |> andMap (int "questions")
        |> andMap (int "blocking")
        |> andMap (int "tasks")
        |> andMap (int "blockedTasks")
        |> andMap (int "done")
        |> andMap (int "decisions")
        |> andMap (int "workstreams")
        |> andMap (int "leverage")


getScopes : (Result Error (List Scope) -> msg) -> Cmd msg
getScopes =
    get "/v1/scopes" (D.field "scopes" (D.list scope))


moveScope : String -> String -> (Result Error String -> msg) -> Cmd msg
moveScope from to =
    post ("/v1/scopes/" ++ escape from ++ "/move") (E.object [ ( "to", E.string to ) ]) (str "to")



-- SESSIONS, QUEUES, RULES, GRANTS


type alias EngineSession =
    { traceId : String
    , title : String
    , state : String
    , startedAt : Int
    , expiresAt : Int
    , goneAt : Int
    }


type alias Sessions =
    { sessions : List EngineSession
    , cloud : Maybe Cloud
    , wsSessions : List WsSession
    , fabTrace : String
    }


getSessions : List ( String, String ) -> (Result Error Sessions -> msg) -> Cmd msg
getSessions params =
    get ("/v1/sessions" ++ query params)
        (D.map4 Sessions
            (opt "sessions"
                (D.list
                    (D.map6 EngineSession (str "traceID") (str "title") (str "state") (time "startedAt") (time "expiresAt") (time "goneAt"))
                )
                []
            )
            (opt "cloud" cloud Nothing)
            (opt "wsSessions" (D.list wsSession) [])
            (str "fabTrace")
        )


type alias Queue =
    { ws : String
    , state : String
    , detail : String
    , since : Int
    }


getPromptQueues : (Result Error (List Queue) -> msg) -> Cmd msg
getPromptQueues =
    get "/v1/prompt-queues" (D.field "queues" (D.list (D.map4 Queue (str "ws") (str "state") (str "detail") (time "since"))))


type alias Rule =
    { name : String
    , type_ : String
    , kind : String
    , subject : List String
    , module_ : String
    , moduleRef : String
    , function : String
    , answer : String
    }


type alias Rules =
    { path : String
    , rules : List Rule
    , error : String
    }


getRules : (Result Error Rules -> msg) -> Cmd msg
getRules =
    get "/v1/prompt-rules"
        (D.map3 Rules
            (str "path")
            (opt "rules"
                (D.list
                    (D.succeed Rule
                        |> andMap (str "name")
                        |> andMap (str "type")
                        |> andMap (str "kind")
                        |> andMap (opt "subject" (D.oneOf [ D.list D.string, D.map List.singleton D.string ]) [])
                        |> andMap (str "module")
                        |> andMap (str "moduleRef")
                        |> andMap (str "function")
                        |> andMap (opt "answer" (D.oneOf [ D.string, D.map (E.encode 0) D.value ]) "")
                    )
                )
                []
            )
            (str "error")
        )


type alias Grant =
    { key : String
    , decision : String
    , kind : String
    , subject : String
    , module_ : String
    , ws : String
    , grantedAt : Int
    }


getGrants : (Result Error (List Grant) -> msg) -> Cmd msg
getGrants =
    get "/v1/prompt-grants"
        (D.field "grants"
            (D.list
                (D.succeed Grant
                    |> andMap (str "persistentKey")
                    |> andMap (str "decision")
                    |> andMap (str "kind")
                    |> andMap (str "subject")
                    |> andMap (str "module")
                    |> andMap (str "ws")
                    |> andMap (time "grantedAt")
                )
            )
        )


forgetGrant : String -> (Result Error () -> msg) -> Cmd msg
forgetGrant key =
    post "/v1/prompt-grants/forget" (E.object [ ( "persistentKey", E.string key ) ]) (D.succeed ())



-- DELETION


type alias DeleteCounts =
    Dict String Int


type alias DeleteNote =
    { id : String
    , kind : String
    , status : String
    , revisions : Int
    , title : String
    , workstream : Bool
    }


type alias DeleteAgent =
    { handle : String
    , role : String
    , state : String
    , live : Bool
    }


type alias DeleteWorkstream =
    { id : String
    , title : String
    , phase : String
    , held : Bool
    , stepping : Bool
    , agents : List DeleteAgent
    , sessions : Int
    , prompts : Int
    , pendingPrompts : List String
    , questions : Int
    , openQuestions : Int
    , files : List String
    }


type alias DeletePull =
    { repo : String
    , number : Int
    , url : String
    , branch : String
    , state : String
    , draft : Bool
    , closable : Bool
    }


deletePullDecoder : Decoder DeletePull
deletePullDecoder =
    D.succeed DeletePull
        |> andMap (str "repo")
        |> andMap (int "number")
        |> andMap (str "url")
        |> andMap (str "branch")
        |> andMap (str "state")
        |> andMap (bool "draft")
        |> andMap (bool "closable")


type alias AbandonPreview =
    { token : String, pulls : List DeletePull, questions : List String, shared : List String }


previewAbandon : String -> (Result Error AbandonPreview -> msg) -> Cmd msg
previewAbandon id =
    get ("/v1/workstreams/" ++ escape id ++ "/abandon")
        (D.map4 AbandonPreview (D.field "token" D.string) (D.field "pulls" (D.list deletePullDecoder)) (strs "questions") (strs "shared"))


abandon : String -> AbandonPreview -> Bool -> Maybe ( Question, String ) -> (Result Error () -> msg) -> Cmd msg
abandon id preview closeDraftPRs reply =
    let
        fields =
            case reply of
                Nothing -> []
                Just ( q, answer ) -> [ ( "question", E.string q.key ), ( "expected", E.int q.instance ), ( "answer", E.string answer ) ]
    in
    post ("/v1/workstreams/" ++ escape id ++ "/abandon")
        (E.object (( "token", E.string preview.token ) :: ( "closeDraftPRs", E.bool closeDraftPRs ) :: fields))
        (D.succeed ())


type alias DeleteBranch =
    { name : String
    , deletable : Bool
    , why : String
    }


type alias DeletePreview =
    { kind : String
    , root : String
    , token : String
    , historyNotice : String
    , notes : List DeleteNote
    , workstreams : List DeleteWorkstream
    , grants : List Grant
    , rules : List { name : String, kind : String }
    , references : List String
    , githubChecked : Bool
    , githubError : String
    , pulls : List DeletePull
    , branches : List DeleteBranch
    , counts : DeleteCounts
    }


deletePreviewDecoder : Decoder DeletePreview
deletePreviewDecoder =
    let
        citation =
            D.map5
                (\source rev target targetRev image ->
                    source ++ " · rev " ++ String.fromInt rev
                        ++ " will lose access to " ++ target ++ " · rev " ++ String.fromInt targetRev
                        ++ (if image > 0 then " · image #" ++ String.fromInt image else "")
                )
                (str "id") (int "rev") (str "target") (int "targetRev") (int "image")

        refs =
            D.map4 (\edges contexts labels citations -> edges ++ contexts ++ labels ++ citations)
                (opt "blockedBy"
                    (D.list (D.map2 (\id drops -> id ++ " stops waiting on " ++ String.join ", " drops) (str "id") (strs "drops")))
                    []
                )
                (opt "context"
                    (D.list (D.map2 (\id drops -> id ++ " loses context " ++ String.join ", " drops) (str "id") (strs "drops")))
                    []
                )
                (opt "labelled" (D.list (D.map2 (\id l -> id ++ " loses its label " ++ l) (str "id") (str "label"))) [])
                (opt "citations" (D.list citation) [])

        gh =
            opt "github"
                (D.map4 (\c e p b -> { checked = c, error = e, pulls = p, branches = b })
                    (bool "checked")
                    (str "error")
                    (opt "pulls" (D.list deletePullDecoder) [])
                    (opt "branches" (D.list (D.map3 DeleteBranch (str "name") (bool "deletable") (str "why"))) [])
                )
                { checked = False, error = "", pulls = [], branches = [] }
    in
    D.map2 (\f g -> f g.checked g.error g.pulls g.branches)
        (D.succeed DeletePreview
            |> andMap (str "kind")
            |> andMap (str "root")
            |> andMap (str "token")
            |> andMap (str "historyNotice")
            |> andMap
                (opt "notes"
                    (D.list (D.map6 DeleteNote (str "id") (str "kind") (str "status") (int "revisions") (str "title") (bool "workstream")))
                    []
                )
            |> andMap
                (opt "workstreams"
                    (D.list
                        (D.succeed DeleteWorkstream
                            |> andMap (str "id")
                            |> andMap (str "title")
                            |> andMap (str "phase")
                            |> andMap (bool "held")
                            |> andMap (bool "stepping")
                            |> andMap (opt "agents" (D.list (D.map4 DeleteAgent (str "handle") (str "role") (str "state") (bool "live"))) [])
                            |> andMap (int "sessions")
                            |> andMap (int "prompts")
                            |> andMap (strs "pendingPrompts")
                            |> andMap (int "questions")
                            |> andMap (int "openQuestions")
                            |> andMap (strs "files")
                        )
                    )
                    []
                )
            |> andMap
                (opt "grants"
                    (D.list
                        (D.succeed Grant
                            |> andMap (str "persistentKey")
                            |> andMap (str "decision")
                            |> andMap (str "kind")
                            |> andMap (str "subject")
                            |> andMap (str "module")
                            |> andMap (str "ws")
                            |> andMap (time "grantedAt")
                        )
                    )
                    []
                )
            |> andMap (opt "rules" (D.list (D.map2 (\n k -> { name = n, kind = k }) (str "name") (str "kind"))) [])
            |> andMap refs
        )
        gh
        |> andMap (opt "counts" (D.dict D.int) Dict.empty)


type alias DeleteResult =
    { counts : DeleteCounts
    , closed : List String
    , deletedBranches : List String
    , errors : List String
    }


deleteUrl : String -> String -> String
deleteUrl kind root =
    (case kind of
        "workstream" ->
            "/v1/workstreams/"

        "scope" ->
            "/v1/scopes/"

        _ ->
            "/v1/notes/"
    )
        ++ escape root


{-| changedPreview is the preview a refused deletion (409, the set changed)
carries: what would go now.
-}
changedPreview : Error -> Maybe DeletePreview
changedPreview e =
    D.decodeString (D.field "preview" deletePreviewDecoder) e.body |> Result.toMaybe


deletePreview : String -> String -> (Result Error DeletePreview -> msg) -> Cmd msg
deletePreview kind root toMsg =
    Http.request
        { method = "DELETE"
        , headers = []
        , url = deleteUrl kind root ++ "?preview=1"
        , body = Http.jsonBody (E.object [])
        , expect = expect toMsg (D.field "preview" deletePreviewDecoder)
        , timeout = Nothing
        , tracker = Nothing
        }


{-| deleteFor deletes what the preview named. A 409 carries the new
preview in the error's body: decode it with `Api.changedPreview`.
-}
deleteFor : DeletePreview -> { closeDraftPRs : Bool, deleteBranches : Bool } -> (Result Error DeleteResult -> msg) -> Cmd msg
deleteFor p o toMsg =
    Http.request
        { method = "DELETE"
        , headers = []
        , url = deleteUrl p.kind p.root
        , body =
            Http.jsonBody
                (E.object
                    [ ( "token", E.string p.token )
                    , ( "closeDraftPRs", E.bool o.closeDraftPRs )
                    , ( "deleteBranches", E.bool o.deleteBranches )
                    ]
                )
        , expect =
            expect toMsg
                (D.field "result"
                    (D.map4 DeleteResult
                        (opt "deleted" (opt "counts" (D.dict D.int) Dict.empty) Dict.empty)
                        (opt "closed" (D.list (D.map2 (\r n -> r ++ "#" ++ String.fromInt n) (str "repo") (int "number"))) [])
                        (opt "deletedBranches" (D.list (str "name")) [])
                        (strs "errors")
                    )
                )
        , timeout = Nothing
        , tracker = Nothing
        }
