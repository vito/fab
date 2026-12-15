module Prose exposing (markdown, prose)

import Api
import Html exposing (Html, a, div, span, text)
import Html.Attributes exposing (attribute, class, href)
import Html.Lazy
import Markdown.Block as Block
import Markdown.Html
import Markdown.Parser
import Markdown.Renderer as Markdown
import Related
import Ui
import Url


markdown : String -> Html msg
markdown =
    Html.Lazy.lazy (prose False (Related.index []))


{-| Render to Elm nodes, never HTML strings. The default renderer has no
allowed HTML tags. Unsupported markup falls back to literal text.
-}
prose : Bool -> Related.Index -> String -> Html msg
prose editing paths body =
    let
        base =
            Markdown.defaultHtmlRenderer

        link info children =
            case Url.fromString info.destination of
                Just _ ->
                    -- Only absolute HTTP(S) links, and only on explicit navigation.
                    a [ href info.destination, attribute "rel" "noreferrer noopener", attribute "target" "_blank" ] children

                Nothing ->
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
            , unorderedList = \items enabled -> base.unorderedList (List.map (\(Block.ListItem task kids) -> Block.ListItem task (childrenOf enabled kids)) items)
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

        -- elm-markdown merges inline tokens recursively. Bound both the input
        -- and potential tokens before parsing: a dense JSON paste can otherwise
        -- overflow the JS stack instead of returning a parse error.
        delimiter c =
            String.contains (String.fromChar c) "[]`*_~<>\n\u{000D}"
    in
    if String.length body > 32768 || String.length (String.filter delimiter body) > 512 then
        Ui.textLines body

    else
        case Markdown.Parser.parse body |> Result.toMaybe |> Maybe.andThen (Markdown.render renderer >> Result.toMaybe) of
            Just (first :: rest) ->
                div [ class "prose markdown" ] (childrenOf True (first :: rest))

            _ ->
                -- Even a successful parse can consume a whole log line as a
                -- link definition, or discard an HTML comment.
                Ui.textLines body
