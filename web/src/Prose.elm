module Prose exposing (lead, markdown, note, noteSummary, prose, scopeTitle, summary, summaryText, task, titleText)

import Api
import Html exposing (Html, a, div, span, text)
import Html.Attributes exposing (attribute, class, href)
import Html.Lazy
import Markdown.Block as Block
import Markdown.Html
import Markdown.Parser
import Markdown.Renderer as Markdown
import Regex
import Related
import Ui
import Url


-- Match ValidWorkstreamPath in scopes.go, excluding branch-like segments (1-slug).
reportPath : Regex.Regex
reportPath =
    Regex.fromString "^/r/(?:(?![0-9]+-)[a-z0-9]+(?:[._-][a-z0-9]+)*/)+report\\.html$"
        |> Maybe.withDefault Regex.never


markdown : String -> Html msg
markdown =
    Html.Lazy.lazy (prose False (Related.index []))


{-| Only a TASK has a title. Parse it separately so the first body line
can't turn it into a setext heading or join its paragraph.
-}
titleInlines : String -> List Block.Inline
titleInlines title =
    case Markdown.Parser.parse title of
        Ok [ Block.Heading _ inline ] ->
            inline

        Ok [ Block.Paragraph inline ] ->
            inline

        _ ->
            -- A title starting with e.g. "1. " isn't a list.
            case Markdown.Parser.parse ("## " ++ title) of
                Ok [ Block.Heading _ inline ] ->
                    inline

                _ ->
                    [ Block.Text title ]


titleText : String -> String
titleText title =
    case Block.extractInlineText (titleInlines title) of
        "" ->
            title

        plain ->
            plain


task : Bool -> String -> String -> Html msg
task =
    Html.Lazy.lazy3 taskView


taskView : Bool -> String -> String -> Html msg
taskView editing title body =
    div [ class "task-prose" ]
        [ render editing (Related.index []) title (Just [ Block.Heading Block.H2 (titleInlines title) ])
        , if body == "" then Ui.none else prose editing (Related.index []) body
        ]


note : Bool -> Api.Note -> Html msg
note =
    Html.Lazy.lazy2 noteView


noteView : Bool -> Api.Note -> Html msg
noteView editing n =
    if n.answeredQuestion /= "" then
        text n.text

    else if n.kind == "TASK" then
        case String.lines (String.trim n.text) of
            title :: rest ->
                task editing (String.trim title) (String.trim (String.join "\n" rest))

            [] ->
                Ui.none

    else
        prose editing (Related.index []) n.text


{-| Plain text for compact rows, including inside buttons and links. Extract
before clipping so a cut through a link or emphasis doesn't expose its syntax.
-}
summary : String -> String
summary source =
    case Markdown.Parser.parse source |> Result.map lead |> Result.withDefault "" of
        "" ->
            firstLine source

        plain ->
            firstLine plain


lead : List Block.Block -> String
lead blocks =
    case blocks of
        Block.Heading _ inline :: _ ->
            Block.extractInlineText inline

        Block.Paragraph inline :: _ ->
            Block.extractInlineText inline

        Block.BlockQuote children :: _ ->
            lead children

        Block.UnorderedList _ (Block.ListItem _ children :: _) :: _ ->
            lead children

        Block.OrderedList _ _ (children :: _) :: _ ->
            lead children

        Block.CodeBlock code :: _ ->
            -- A scope title may only have the opening fence.
            case String.trim code.body of
                "" ->
                    "Code block"

                body ->
                    body

        Block.Table columns _ :: _ ->
            String.join " · " (List.map (.label >> Block.extractInlineText) columns)

        _ :: rest ->
            lead rest

        [] ->
            ""


firstLine : String -> String
firstLine source =
    String.lines source |> List.head |> Maybe.withDefault ""


noteSummary : Api.Note -> String
noteSummary n =
    if n.answeredQuestion /= "" then
        n.text

    else if n.kind == "TASK" then
        titleText (firstLine n.text)

    else
        summary n.text


scopeTitle : Api.Scope -> Html msg
scopeTitle s =
    if s.answered then
        text s.title

    else if s.kind == "TASK" then
        text (titleText s.title)

    else
        summaryText s.title


summaryText : String -> Html msg
summaryText =
    Html.Lazy.lazy (summary >> text)


{-| Render to Elm nodes, never HTML strings. The default renderer has no
allowed HTML tags. Unsupported markup falls back to literal text.
-}
prose : Bool -> Related.Index -> String -> Html msg
prose editing paths body =
    render editing paths body (Markdown.Parser.parse body |> Result.toMaybe)


render : Bool -> Related.Index -> String -> Maybe (List Block.Block) -> Html msg
render editing paths body blocks =
    let
        base =
            Markdown.defaultHtmlRenderer

        link info children =
            if Url.fromString info.destination /= Nothing || Regex.contains reportPath info.destination then
                -- Open absolute HTTP(S) links and private HTML reports outside the app.
                a [ href info.destination, attribute "rel" "noreferrer noopener", attribute "target" "_blank" ] children

            else
                -- Allow local citations, not arbitrary relative URLs.
                case String.split "?turn=" info.destination of
                    [ path, number ] ->
                        let
                            name = String.dropLeft (String.length "/conversations/") path
                        in
                        if path == "/conversations/" ++ Api.escape name && name /= "" && String.all (\c -> Char.isAlphaNum c || c == '-') name && String.toInt number /= Nothing then
                            a (href info.destination :: Related.protect editing) children

                        else
                            span [] children

                    _ ->
                        span [] children

        -- Delay rendering until we know whether we're already inside a
        -- Markdown link. Never nest anchors or rewrite the Markdown source.
        childrenOf enabled =
            List.map (\child -> child enabled)

        wrap tag children enabled =
            tag (childrenOf enabled children)

        leaf content enabled =
            if enabled then Related.inline editing paths content else [ text content ]

        renderer =
            { text = \str enabled -> span [] (leaf str enabled)
            , codeSpan = \str enabled -> Html.code [] (leaf str enabled)
            , link = \info children _ -> link info (childrenOf False children)
            , image = \image _ -> text image.alt
            , paragraph = wrap base.paragraph
            , strong = wrap base.strong
            , emphasis = wrap base.emphasis
            , strikethrough = wrap base.strikethrough
            , heading = \h enabled -> base.heading { level = h.level, rawText = h.rawText, children = childrenOf enabled h.children }
            , blockQuote = wrap base.blockQuote
            , hardLineBreak = always base.hardLineBreak
            , thematicBreak = always base.thematicBreak
            , unorderedList = \items enabled -> base.unorderedList (List.map (\(Block.ListItem checkbox kids) -> Block.ListItem checkbox (childrenOf enabled kids)) items)
            , orderedList = \start items enabled -> Html.ol [ Html.Attributes.start start ] (List.map (childrenOf enabled >> Html.li []) items)
            , codeBlock = \code _ -> Html.pre [ class "chat-code" ] [ Html.code [] [ text code.body ] ]
            , table = \children enabled -> div [ class "chat-table" ] [ Html.table [] (childrenOf enabled children) ]
            , tableHeader = wrap base.tableHeader
            , tableBody = wrap base.tableBody
            , tableRow = wrap base.tableRow
            , tableCell = base.tableCell >> wrap
            , tableHeaderCell = base.tableHeaderCell >> wrap
            , html = Markdown.Html.oneOf []
            }
    in
    case blocks |> Maybe.andThen (Markdown.render renderer >> Result.toMaybe) of
        Just (first :: rest) ->
            div [ class "prose markdown" ] (childrenOf True (first :: rest))

        _ ->
            -- Even a successful parse can consume a whole log line as a
            -- link definition, or discard an HTML comment.
            Ui.textLines body
