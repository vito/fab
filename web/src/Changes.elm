module Changes exposing (Diff, changed, compare, del, gone, ins, lines, plain, was)

{-| What changed between two versions of a document, as documents again: the
later one with its changed passages marked, and both with each edit in place.
The marks are nodes that no Markdown source can produce.
-}

import Array exposing (Array)
import Dict
import Markdown.Block as Block exposing (Block, Inline)
import Regex
import Set


type alias Diff =
    { count : Int -- changed passages
    , rewritten : Bool -- too little of the text is left to compare
    , marked : List Block
    , edits : List Block
    }


{-| Element names and link destinations of the marks.
-}
changed : String
changed =
    "\u{0000}changed"


was : String
was =
    "\u{0000}was"


gone : String
gone =
    "\u{0000}gone"


lines : String
lines =
    "\u{0000}lines"


ins : String
ins =
    "\u{0000}ins"


del : String
del =
    "\u{0000}del"


compare : List Block -> List Block -> Diff
compare before after =
    let
        found =
            blocks before after

        -- Adding to a short text, or cutting a long one, replaces nothing.
        smaller =
            min (size before) (size after)
    in
    { count = found.count
    , rewritten = found.count > 0 && toFloat found.kept < 0.3 * toFloat smaller
    , marked = found.marked
    , edits = found.edits
    }


type alias Found a =
    { count : Int, kept : Int, marked : List a, edits : List a }


element : String -> List Block -> Block
element name =
    Block.HtmlBlock << Block.HtmlElement name []


blocks : List Block -> List Block -> Found Block
blocks =
    sequence
        { similar = similarBlocks
        , size = \b -> size [ b ]
        , change = changeBlock
        , mark = \b -> element changed [ b ]
        , added = \b -> element changed [ tint ins b ]
        , removed = \b -> element was [ tint del b ]
        , gone = element gone []
        }


type alias Rules a =
    { similar : a -> a -> Bool
    , size : a -> Int
    , change : a -> a -> Found a
    , mark : a -> a
    , added : a -> a
    , removed : a -> a
    , gone : a
    }


{-| Align two lists. What isn't in both is one passage if it reads as an edit
of what was there, and otherwise a removal and an addition.
-}
sequence : Rules a -> List a -> List a -> Found a
sequence rules before after =
    let
        none =
            Found 0 0 [] []

        append x found =
            { count = found.count + x.count, kept = found.kept + x.kept, marked = found.marked ++ x.marked, edits = found.edits ++ x.edits }

        removed xs =
            { none | edits = List.map rules.removed xs }

        replace olds news found =
            case news of
                [] ->
                    append (removed olds) found

                new :: rest ->
                    case splitAt (\old -> rules.similar old new) olds of
                        Just ( skipped, old, left ) ->
                            replace left rest (found |> append (removed skipped) |> append (rules.change old new))

                        Nothing ->
                            replace olds rest (append { none | marked = [ rules.mark new ], edits = [ rules.added new ] } found)

        -- A replaced passage is one change, not two.
        run olds news =
            let
                found =
                    replace olds news none

                pairs =
                    List.length (List.filter (\new -> List.any (\old -> rules.similar old new) olds) news)
            in
            if List.isEmpty news then
                { found | count = List.length olds, marked = [ rules.gone ] }

            else
                { found | count = found.count + max 0 (max (List.length olds) (List.length news) - pairs) }

        ( aligned, tail ) =
            align before after
    in
    List.foldl (\( olds, news, kept ) found -> found |> append (if List.isEmpty olds && List.isEmpty news then none else run olds news) |> append { none | kept = rules.size kept, marked = [ kept ], edits = [ kept ] })
        none
        aligned
        |> (case tail of
                ( [], [] ) ->
                    identity

                ( olds, news ) ->
                    append (run olds news)
           )


splitAt : (a -> Bool) -> List a -> Maybe ( List a, a, List a )
splitAt found list =
    case list of
        [] ->
            Nothing

        x :: rest ->
            if found x then
                Just ( [], x, rest )

            else
                splitAt found rest |> Maybe.map (\( before, y, after ) -> ( x :: before, y, after ))


similarBlocks : Block -> Block -> Bool
similarBlocks a b =
    case ( a, b ) of
        ( Block.UnorderedList _ _, Block.UnorderedList _ _ ) ->
            True

        ( Block.OrderedList _ _ _, Block.OrderedList _ _ _ ) ->
            True

        ( Block.Table old _, Block.Table new _ ) ->
            List.length old == List.length new

        ( Block.BlockQuote old, Block.BlockQuote new ) ->
            alike old new

        ( Block.Heading _ _, Block.Heading _ _ ) ->
            alike [ a ] [ b ]

        ( Block.Paragraph _, Block.Paragraph _ ) ->
            alike [ a ] [ b ]

        ( Block.CodeBlock _, Block.CodeBlock _ ) ->
            True

        _ ->
            False


alike : List Block -> List Block -> Bool
alike a b =
    let
        words list =
            tokenize (plain list) |> List.filter (String.trim >> (/=) "") |> Set.fromList

        ( x, y ) =
            ( words a, words b )
    in
    toFloat (2 * Set.size (Set.intersect x y)) > 0.35 * toFloat (Set.size x + Set.size y)


changeBlock : Block -> Block -> Found Block
changeBlock old new =
    let
        whole edited kept =
            { count = 1, kept = kept, marked = [ element changed [ new ] ], edits = [ element changed [ edited ] ] }

        nested rebuild found =
            { count = found.count, kept = found.kept, marked = [ rebuild found.marked ], edits = [ rebuild found.edits ] }
    in
    case ( old, new ) of
        ( Block.Paragraph a, Block.Paragraph b ) ->
            let
                ( edited, kept ) =
                    inlines a b
            in
            whole (Block.Paragraph edited) kept

        ( Block.Heading _ a, Block.Heading level b ) ->
            let
                ( edited, kept ) =
                    inlines a b
            in
            whole (Block.Heading level edited) kept

        ( Block.BlockQuote a, Block.BlockQuote b ) ->
            nested Block.BlockQuote (blocks a b)

        ( Block.UnorderedList _ a, Block.UnorderedList spacing b ) ->
            nested (Block.UnorderedList spacing) (sequence (itemRules (Block.ListItem Block.NoTask) (\(Block.ListItem _ kids) -> kids) (\(Block.ListItem task _) -> Block.ListItem task)) a b)

        ( Block.OrderedList _ _ a, Block.OrderedList spacing start b ) ->
            nested (Block.OrderedList spacing start) (sequence (itemRules identity identity (always identity)) a b)

        ( Block.Table head a, Block.Table header b ) ->
            let
                columns =
                    List.map2 (\x y -> inlines x.label y.label) head header

                rows =
                    sequence rowRules a b
            in
            whole (Block.Table (List.map2 (\y ( label, _ ) -> { y | label = label }) header columns) rows.edits)
                (rows.kept + List.sum (List.map Tuple.second columns))

        ( Block.CodeBlock a, Block.CodeBlock b ) ->
            let
                ( edited, kept ) =
                    code a.body b.body
            in
            whole (element lines [ Block.Paragraph edited ]) kept

        _ ->
            whole new 0


itemRules : (List Block -> item) -> (item -> List Block) -> (item -> List Block -> item) -> Rules item
itemRules make children with =
    { similar = \a b -> alike (children a) (children b)
    , size = children >> size
    , change =
        \a b ->
            let
                found =
                    blocks (children a) (children b)
            in
            if found.count == 0 then
                -- Only its checkbox.
                { count = 1, kept = found.kept, marked = [ with b [ element changed (children b) ] ], edits = [ with b [ element changed (children b) ] ] }

            else
                { count = found.count, kept = found.kept, marked = [ with b found.marked ], edits = [ with b found.edits ] }
    , mark = \b -> with b [ element changed (children b) ]
    , added = \b -> with b [ element changed (List.map (tint ins) (children b)) ]
    , removed = \a -> with a [ element was (List.map (tint del) (children a)) ]
    , gone = make [ element gone [] ]
    }


rowRules : Rules (List (List Inline))
rowRules =
    let
        text =
            List.map Block.Paragraph
    in
    { similar = \a b -> alike (text a) (text b)
    , size = text >> size
    , change =
        \a b ->
            let
                cells =
                    List.map2 inlines a b
            in
            Found 1 (List.sum (List.map Tuple.second cells)) [ b ] [ List.map Tuple.first cells ]
    , mark = identity
    , added = List.map (tintInlines ins)
    , removed = List.map (tintInlines del)
    , gone = []
    }


tint : String -> Block -> Block
tint kind block =
    case block of
        Block.Paragraph content ->
            Block.Paragraph (tintInlines kind content)

        Block.Heading level content ->
            Block.Heading level (tintInlines kind content)

        Block.BlockQuote kids ->
            Block.BlockQuote (List.map (tint kind) kids)

        Block.UnorderedList spacing items ->
            Block.UnorderedList spacing (List.map (\(Block.ListItem task kids) -> Block.ListItem task (List.map (tint kind) kids)) items)

        Block.OrderedList spacing start items ->
            Block.OrderedList spacing start (List.map (List.map (tint kind)) items)

        Block.Table header rows ->
            Block.Table (List.map (\h -> { h | label = tintInlines kind h.label }) header) (List.map (List.map (tintInlines kind)) rows)

        Block.CodeBlock { body } ->
            element lines [ Block.Paragraph (tintInlines kind [ Block.Text body ]) ]

        _ ->
            block


tintInlines : String -> List Inline -> List Inline
tintInlines kind content =
    if List.isEmpty content then
        []

    else
        [ Block.Link kind Nothing content ]



-- WORDS


{-| A word where it stands: inside which emphasis and links.
-}
type alias Word =
    { text : String, around : List Around, whole : Maybe Inline }


type Around
    = Strong
    | Emphasis
    | Struck
    | Linked String (Maybe String)


flatten : List Around -> List Inline -> List Word
flatten around =
    List.concatMap
        (\inline ->
            case inline of
                Block.Text s ->
                    List.map (\w -> Word w around Nothing) (tokenize s)

                Block.Strong kids ->
                    flatten (around ++ [ Strong ]) kids

                Block.Emphasis kids ->
                    flatten (around ++ [ Emphasis ]) kids

                Block.Strikethrough kids ->
                    flatten (around ++ [ Struck ]) kids

                Block.Link url title kids ->
                    flatten (around ++ [ Linked url title ]) kids

                Block.CodeSpan s ->
                    [ Word s around (Just inline) ]

                _ ->
                    [ Word (Block.extractInlineText [ inline ]) around (Just inline) ]
        )


assemble : List Word -> List Inline
assemble words =
    case words of
        [] ->
            []

        first :: _ ->
            case first.around of
                outer :: _ ->
                    let
                        ( inside, rest ) =
                            takeWhile (\w -> List.head w.around == Just outer) words
                    in
                    wrap outer (assemble (List.map (\w -> { w | around = List.drop 1 w.around }) inside)) :: assemble rest

                [] ->
                    case first.whole of
                        Just inline ->
                            inline :: assemble (List.drop 1 words)

                        Nothing ->
                            let
                                ( texts, rest ) =
                                    takeWhile (\w -> List.isEmpty w.around && w.whole == Nothing) words
                            in
                            Block.Text (String.concat (List.map .text texts)) :: assemble rest


wrap : Around -> List Inline -> Inline
wrap around =
    case around of
        Strong ->
            Block.Strong

        Emphasis ->
            Block.Emphasis

        Struck ->
            Block.Strikethrough

        Linked url title ->
            Block.Link url title


takeWhile : (a -> Bool) -> List a -> ( List a, List a )
takeWhile keep list =
    let
        go taken rest =
            case rest of
                x :: xs ->
                    if keep x then
                        go (x :: taken) xs

                    else
                        ( List.reverse taken, rest )

                [] ->
                    ( List.reverse taken, [] )
    in
    go [] list


{-| A path, a number or a hyphenated word is one word.
-}
wordPattern : Regex.Regex
wordPattern =
    let
        letter =
            "0-9A-Za-z_\\u00C0-\\u1FFF\\u2C00-\\uFFFF"
    in
    Regex.fromString ("[" ++ letter ++ "](?:[" ++ letter ++ "'’.,/:-]*[" ++ letter ++ "])?|\\s+|[\\s\\S]")
        |> Maybe.withDefault Regex.never


tokenize : String -> List String
tokenize =
    Regex.find wordPattern >> List.map .match


inlines : List Inline -> List Inline -> ( List Inline, Int )
inlines a b =
    weave (flatten [] a) (flatten [] b)


code : String -> String -> ( List Inline, Int )
code a b =
    let
        split =
            String.lines >> List.map (\s -> Word (s ++ "\n") [] Nothing)
    in
    weave (split (String.trimRight a)) (split (String.trimRight b))


{-| Both texts as one, and how much of the later one was already there.
-}
weave : List Word -> List Word -> ( List Inline, Int )
weave before after =
    let
        space w =
            String.trim w.text == "" && w.whole == Nothing

        ( aligned, tail ) =
            align before after

        -- A lone space between two changes reads better as part of them.
        join steps =
            case steps of
                ( a, b, k ) :: ( c, d, l ) :: rest ->
                    if space k && not (List.isEmpty a && List.isEmpty b) && not (List.isEmpty c && List.isEmpty d) then
                        join (( a ++ k :: c, b ++ k :: d, l ) :: rest)

                    else
                        ( a, b, k ) :: join (( c, d, l ) :: rest)

                _ ->
                    steps

        -- The end of the text is a step with nothing kept after it.
        end =
            Word "" [] Nothing

        edit kind words =
            let
                ( lead, rest ) =
                    takeWhile space words

                ( trail, core ) =
                    takeWhile space (List.reverse rest)
            in
            if List.isEmpty core then
                assemble lead

            else
                assemble lead ++ [ Block.Link kind Nothing (assemble (List.reverse core)) ] ++ assemble (List.reverse trail)

        steps_ =
            join (aligned ++ [ ( Tuple.first tail, Tuple.second tail, end ) ])

        -- Assemble what is kept in one go, so that it stays one text.
        flush kept out =
            if List.isEmpty kept then
                out

            else
                out ++ assemble (List.reverse kept)

        step ( olds, news, k ) ( kept, out ) =
            if List.isEmpty olds && List.isEmpty news then
                ( k :: kept, out )

            else
                ( [ k ], flush kept out ++ edit del olds ++ edit ins news )

        ( last, woven ) =
            List.foldl step ( [], [] ) steps_
    in
    ( flush (List.filter (\w -> w /= end) last) woven
    , List.sum (List.map (\( _, _, k ) -> if space k then 0 else String.length k.text) aligned)
    )



-- ALIGNMENT


{-| Each thing in both lists, with what was removed and added before it, and
then what was after the last. Too long to compare is changed whole.
-}
align : List a -> List a -> ( List ( List a, List a, a ), ( List a, List a ) )
align before after =
    let
        ( prefix, a, b ) =
            common [] before after

        ( suffix, reversedA, reversedB ) =
            common [] (List.reverse a) (List.reverse b)

        kept =
            List.map (\x -> ( [], [], x ))

        ( middle, ( olds, news ) ) =
            longest (List.reverse reversedA) (List.reverse reversedB)
    in
    case suffix of
        [] ->
            ( kept (List.reverse prefix) ++ middle, ( olds, news ) )

        first :: rest ->
            ( kept (List.reverse prefix) ++ middle ++ ( olds, news, first ) :: kept rest, ( [], [] ) )


common : List a -> List a -> List a -> ( List a, List a, List a )
common same xs ys =
    case ( xs, ys ) of
        ( x :: restX, y :: restY ) ->
            if x == y then
                common (y :: same) restX restY

            else
                ( same, xs, ys )

        _ ->
            ( same, xs, ys )


longest : List a -> List a -> ( List ( List a, List a, a ), ( List a, List a ) )
longest before after =
    if List.isEmpty before || List.isEmpty after || List.length before * List.length after > 400000 then
        ( [], ( before, after ) )

    else
        let
            -- Compare numbers in the table, not whole passages.
            number x ( known, out ) =
                case indexOf x 0 known of
                    Just i ->
                        ( known, i :: out )

                    Nothing ->
                        ( known ++ [ x ], List.length known :: out )

            ( names, codes ) =
                List.foldl number ( [], [] ) before |> Tuple.mapSecond List.reverse

            others =
                List.map (\y -> indexOf y 0 names |> Maybe.withDefault -1) after

            xs =
                Array.fromList before

            ys =
                Array.fromList after

            table =
                List.foldr (\x rows -> Array.fromList (row x others (List.head rows |> Maybe.withDefault Array.empty)) :: rows)
                    [ Array.repeat (List.length after + 1) 0 ]
                    codes
                    |> Array.fromList

            at i j =
                Array.get i table |> Maybe.andThen (Array.get j) |> Maybe.withDefault 0

            same i j =
                Array.get i xs /= Nothing && Array.get i xs == Array.get j ys

            walk i j olds news out =
                case ( Array.get i xs, Array.get j ys ) of
                    ( Just x, Just y ) ->
                        if same i j then
                            walk (i + 1) (j + 1) [] [] (( List.reverse olds, List.reverse news, y ) :: out)

                        else if at (i + 1) j >= at i (j + 1) then
                            walk (i + 1) j (x :: olds) news out

                        else
                            walk i (j + 1) olds (y :: news) out

                    ( Just x, Nothing ) ->
                        walk (i + 1) j (x :: olds) news out

                    ( Nothing, Just y ) ->
                        walk i (j + 1) olds (y :: news) out

                    ( Nothing, Nothing ) ->
                        ( List.reverse out, ( List.reverse olds, List.reverse news ) )
        in
        walk 0 0 [] [] []


row : Int -> List Int -> Array Int -> List Int
row x ys below =
    let
        under =
            Array.toList below

        step ( y, ( here, diagonal ) ) out =
            case out of
                right :: _ ->
                    (if x == y then diagonal + 1 else max here right) :: out

                [] ->
                    out
    in
    List.map2 Tuple.pair ys (List.map2 Tuple.pair under (List.drop 1 under))
        |> List.foldr step [ 0 ]


indexOf : a -> Int -> List a -> Maybe Int
indexOf x i list =
    case list of
        [] ->
            Nothing

        y :: rest ->
            if x == y then
                Just i

            else
                indexOf x (i + 1) rest



-- SIZE


size : List Block -> Int
size =
    plain >> String.words >> List.map String.length >> List.sum


plain : List Block -> String
plain =
    List.map
        (\block ->
            case block of
                Block.Paragraph content ->
                    Block.extractInlineText content

                Block.Heading _ content ->
                    Block.extractInlineText content

                Block.BlockQuote kids ->
                    plain kids

                Block.UnorderedList _ items ->
                    List.map (\(Block.ListItem _ kids) -> plain kids) items |> String.join "\n"

                Block.OrderedList _ _ items ->
                    List.map plain items |> String.join "\n"

                Block.Table header rows ->
                    List.map (.label >> Block.extractInlineText) header
                        ++ List.concatMap (List.map Block.extractInlineText) rows
                        |> String.join "\n"

                Block.CodeBlock { body } ->
                    body

                _ ->
                    ""
        )
        >> String.join "\n"
