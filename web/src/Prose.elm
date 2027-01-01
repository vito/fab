module Prose exposing (changed, compact, compactString, compare, heading, inlineText, lead, markdown, note, noteSummary, prose, scopeTitle, summary, summaryText, task, titleText, visibleText)

import Api
import Changes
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


type Destination
    = Outside
    | Inside
    | Nowhere


-- A Markdown destination is a link as written, or not at all. Absolute
-- HTTP(S) links and private HTML reports open outside the app. No link leads
-- to another scheme, to other files of a workstream (/r/) or to the API
-- (/v1/, where a GET can open a session).
leadsTo : String -> Destination
leadsTo url =
    let
        before mark =
            String.split mark >> List.head >> Maybe.withDefault ""

        raw =
            url |> before "#" |> before "?"

        -- Malformed escapes lead nowhere.
        path =
            Url.percentDecode raw |> Maybe.withDefault "//"

        -- Past the "/", "./" and "../" that it starts with.
        names parts =
            case parts of
                first :: rest ->
                    if List.member first [ "", ".", ".." ] then names rest else parts

                [] ->
                    []

        named =
            names (String.split "/" path)

        unsafe =
            String.startsWith "//" path
                || String.any (\c -> c == '\\' || Char.toCode c < 0x20) path
                || String.contains ":" (before "/" path)
                || List.member (List.head named) [ Just "r", Just "v1" ]
                -- To a browser, a/../r/x is r/x.
                || List.any (\name -> name == "." || name == "..") named
    in
    if Url.fromString url /= Nothing || Regex.contains reportPath raw then
        Outside

    else if url == "" || unsafe then
        Nowhere

    else
        Inside


markdown : String -> Html msg
markdown =
    Html.Lazy.lazy (prose False (Related.index []))


-- TASK titles are headings even without a blank line. Keep the document
-- together so a definition in the body can resolve a link in the title.
taskBlocks : String -> String -> Maybe (List Block.Block)
taskBlocks title body =
    let
        first =
            if String.startsWith "#" title then
                case Markdown.Parser.parse title of
                    Ok [ Block.Heading _ _ ] ->
                        title

                    _ ->
                        "## " ++ title

            else
                "## " ++ title
    in
    case Markdown.Parser.parse (first ++ "\n\n" ++ body) of
        Ok (Block.Heading _ inline :: rest) ->
            Just (Block.Heading Block.H2 inline :: rest)

        _ ->
            Nothing


titleInlines : String -> String -> List Block.Inline
titleInlines title body =
    case taskBlocks title (if String.contains "[" title && String.contains "]:" body then body else "") of
        Just (Block.Heading _ inline :: _) ->
            inline

        _ ->
            [ Block.Text title ]


-- A compact label has no styling to distinguish deleted words from live
-- instructions. Walk inside links and emphasis before extracting its text.
inlineText : List Block.Inline -> String
inlineText inlines =
    let
        omit inline =
            case inline of
                Block.Strikethrough _ ->
                    Block.Text ""

                _ ->
                    inline
    in
    case Block.walkInlines omit (Block.Paragraph inlines) of
        Block.Paragraph kept ->
            let
                plain =
                    Block.extractInlineText kept
            in
            if kept == inlines then
                plain

            else if String.trim plain == "" then
                "Deleted text"

            else
                String.trim (String.replace "  " " " plain)

        _ ->
            ""


titleText : String -> String -> String
titleText title body =
    inlineText (titleInlines title body)


heading : String -> String -> Html msg
heading =
    Html.Lazy.lazy2 headingView


headingView : String -> String -> Html msg
headingView title body =
    let
        base =
            renderer False (Related.index [])

        inline children enabled =
            span [ class "markdown" ] (List.map (\child -> child enabled) children)
    in
    case Markdown.render { base | paragraph = inline } [ Block.Paragraph (titleInlines title body) ] of
        Ok [ content ] ->
            content True

        _ ->
            text title


task : Bool -> String -> String -> Html msg
task =
    Html.Lazy.lazy3 taskView


taskView : Bool -> String -> String -> Html msg
taskView editing title body =
    div [ class "task-prose" ]
        [ render editing (Related.index []) (title ++ "\n" ++ body) (taskBlocks title body) ]


taskParts : String -> ( String, String )
taskParts source =
    case String.lines source of
        title :: rest ->
            ( String.trim title, String.join "\n" rest )

        [] ->
            ( "", "" )


note : Bool -> Api.Note -> Html msg
note editing n =
    if n.answeredQuestion /= "" then
        text n.text

    else if n.kind == "TASK" then
        let
            ( title, body ) = taskParts n.text
        in
        task editing title body

    else
        Html.Lazy.lazy2 document editing n.text


-- What the reader would show of these two texts of a note, compared. Text
-- that it shows as written, unrendered, is compared as written, and so are
-- two texts that read the same. The marked text is still the latest, rendered.
compare : String -> String -> String -> Changes.Diff
compare kind before after =
    let
        plain =
            renderer True (Related.index [])

        blocks source =
            if String.trim source == "" then
                Just []

            else
                (if kind == "TASK" then
                    let
                        ( title, body ) = taskParts source
                    in
                    taskBlocks title body

                 else
                    Markdown.Parser.parse source |> Result.toMaybe
                )
                    |> Maybe.andThen
                        (\found ->
                            case Markdown.render plain found of
                                Ok (_ :: _) ->
                                    Just found

                                _ ->
                                    Nothing
                        )

        written source =
            if source == "" then [] else [ Block.CodeBlock { body = source, language = Nothing } ]

        asWritten with =
            with (Changes.compare (written before) (written after))

        aside hidden shown =
            withoutComments shown ++ Block.Paragraph [ Block.Emphasis [ Block.Text "In the source, but not shown to a reader:" ] ] :: written (String.join "\n" hidden)
    in
    case ( blocks before, blocks after ) of
        ( Just old, Just new ) ->
            let
                ( was, is ) =
                    ( unread before old, unread after new )

                found =
                    if was == is then
                        Changes.compare old new

                    else
                        Changes.compare (aside was old) (aside is new)
            in
            if found.count > 0 || String.words before == String.words after then
                found

            else if List.map bare (unreadable before) /= List.map bare (unreadable after) then
                -- Hidden, though the same text is also in view somewhere.
                Changes.compare (aside (unreadable before) old) (aside (unreadable after) new)

            else
                -- Only how it's written. A builder gets the source, so that is
                -- a change, but the reader's text is the same.
                asWritten (\source -> { source | marked = new, rewritten = False })

        ( Nothing, Just new ) ->
            asWritten (\source -> { source | marked = if unread after new == [] then new else aside (unread after new) new })

        _ ->
            asWritten identity


-- What Markdown leaves out: link definitions, which "[INFO]: done" is too,
-- and comments. The same text can also be in view, such as in a code block.
unread : String -> List Block.Block -> List String
unread source blocks =
    let
        shown =
            bare (Changes.plain blocks)
    in
    List.filter (\s -> not (String.contains (bare s) shown)) (unreadable source)


bare : String -> String
bare =
    String.filter (\c -> not (List.member c [ '*', '_', '`' ]))


-- What looks like text that Markdown leaves out, wherever it is.
unreadable : String -> List String
unreadable source =
    let
        text_ match =
            case match.submatches of
                (Just definition) :: _ ->
                    definition

                _ ->
                    match.match
    in
    List.map text_ (Regex.find unreadPattern source)


unreadPattern : Regex.Regex
unreadPattern =
    Regex.fromStringWith { caseInsensitive = False, multiline = True }
        "<!--[\\s\\S]*?-->|^[ \\t>*+\\-\\d.)]*(\\[[^\\]\\n]+\\]:[ \\t]*(?:\\n[^\\n]+|[^\\n]*))"
        |> Maybe.withDefault Regex.never


withoutComments : List Block.Block -> List Block.Block
withoutComments =
    List.filter
        (\block ->
            case block of
                Block.HtmlBlock (Block.HtmlComment _) ->
                    False

                _ ->
                    True
        )


-- The marks in it are nodes no source can produce (see Changes).
changed : String -> List Block.Block -> Html msg
changed kind blocks =
    let
        base =
            renderer True (Related.index [])

        inside children enabled =
            List.map (\child -> child enabled) children

        mark name tag =
            Markdown.Html.tag name (\children enabled -> tag (inside children enabled))

        rules =
            { base
                | link =
                    \info children enabled ->
                        if info.destination == Changes.ins then
                            Html.ins [ class "diff" ] (inside children enabled)

                        else if info.destination == Changes.del then
                            Html.del [ class "diff" ] (inside children enabled)

                        else
                            base.link info children enabled
                , html =
                    Markdown.Html.oneOf
                        [ mark Changes.changed (div [ class "chg" ])
                        , mark Changes.was (div [ class "chg was" ])
                        , mark Changes.gone (div [ class "chg-gone", Html.Attributes.title "Something was removed here" ])
                        , mark Changes.lines (Html.pre [ class "chat-code" ])
                        ]
            }
    in
    case Markdown.render rules blocks of
        Ok shown ->
            div [ class (if kind == "TASK" then "task-prose" else "") ]
                [ div [ class "prose markdown" ] (inside shown True) ]

        Err message ->
            text message


-- Search the same blocks as the reader. Flatten only after rendering so
-- clipping can't turn a deletion into an instruction or expose link URLs.
visibleText : String -> String -> String
visibleText kind source =
    let
        blocks =
            if kind == "TASK" then
                let
                    ( title, body ) = taskParts source
                in
                taskBlocks title body
            else
                Markdown.Parser.parse source |> Result.toMaybe

        lines = String.join "\n"
        plain =
            { text = identity, codeSpan = identity, link = always String.concat, image = .alt
            , paragraph = String.concat, strong = String.concat, emphasis = String.concat
            , strikethrough = always " ", heading = .children >> String.concat
            , blockQuote = lines, hardLineBreak = "\n", thematicBreak = ""
            , unorderedList = List.map (\(Block.ListItem _ kids) -> lines kids) >> lines
            , orderedList = \_ -> List.map lines >> lines
            , codeBlock = .body, table = lines, tableHeader = lines, tableBody = lines
            , tableRow = String.join " · ", tableCell = always String.concat, tableHeaderCell = always String.concat
            , html = Markdown.Html.oneOf []
            }
    in
    case blocks |> Maybe.andThen (Markdown.render plain >> Result.toMaybe) of
        Just (first :: rest) -> lines (first :: rest)
        _ -> source


document : Bool -> String -> Html msg
document editing =
    prose editing (Related.index [])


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
            inlineText inline

        Block.Paragraph inline :: _ ->
            inlineText inline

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
            String.join " · " (List.map (.label >> inlineText) columns)

        _ :: rest ->
            lead rest

        [] ->
            ""


firstLine : String -> String
firstLine source =
    String.lines source |> List.head |> Maybe.withDefault ""


noteSummary : Api.Note -> String
noteSummary n =
    compactString n.kind (n.answeredQuestion /= "") n.text


compactString : String -> Bool -> String -> String
compactString kind answered source =
    if answered then
        source

    else if kind == "TASK" then
        let
            ( title, body ) = taskParts source
        in
        titleText title body

    else
        summary source


-- The API decodes fresh records on every feed update. Key the lazy view
-- on the values that actually affect the preview, not record identity.
compact : String -> Bool -> String -> Html msg
compact =
    Html.Lazy.lazy3 (\kind answered source -> text (compactString kind answered source))


scopeTitle : Api.Scope -> Html msg
scopeTitle s =
    compact s.kind s.answered (if s.titleSource == "" then s.title else s.titleSource)


summaryText : String -> Html msg
summaryText =
    Html.Lazy.lazy (summary >> text)


{-| Render to Elm nodes, never HTML strings. The default renderer has no
allowed HTML tags. Unsupported markup falls back to literal text.
-}
prose : Bool -> Related.Index -> String -> Html msg
prose editing paths body =
    render editing paths body (Markdown.Parser.parse body |> Result.toMaybe)


renderer : Bool -> Related.Index -> Markdown.Renderer (Bool -> Html msg)
renderer editing paths =
    let
        base =
            Markdown.defaultHtmlRenderer

        link info children enabled =
            case if enabled then leadsTo info.destination else Nowhere of
                Outside ->
                    a [ href info.destination, attribute "rel" "noreferrer noopener", attribute "target" "_blank" ] children

                Inside ->
                    a (href info.destination :: Related.protect editing) children

                Nowhere ->
                    span [] children

        -- Delay rendering until we know whether we're already inside a
        -- Markdown link. Never nest anchors or rewrite the Markdown source.
        childrenOf enabled =
            List.map (\child -> child enabled)

        wrap tag children enabled =
            tag (childrenOf enabled children)

        leaf content enabled =
            if enabled then Related.inline editing paths content else [ text content ]

        config =
            { text = \str enabled -> span [] (leaf str enabled)
            , codeSpan = \str enabled -> Html.code [] (leaf str enabled)
            , link = \info children -> link info (childrenOf False children)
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
    config


render : Bool -> Related.Index -> String -> Maybe (List Block.Block) -> Html msg
render editing paths body blocks =
    case blocks |> Maybe.andThen (Markdown.render (renderer editing paths) >> Result.toMaybe) of
        Just (first :: rest) ->
            div [ class "prose markdown" ] (List.map (\child -> child True) (first :: rest))

        _ ->
            -- Even a successful parse can consume a whole log line as a
            -- link definition, or discard an HTML comment.
            Ui.textLines body
