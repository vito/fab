module NoteRef exposing (link, mark, pair, read, row)

import Api
import Html exposing (Html, a, span, text)
import Html.Attributes exposing (attribute, class, href, title)
import Svg
import Svg.Attributes as S


-- Ticket and report: Phosphor Icons (fill). MIT notice in static/style.css.
mark : String -> Html msg
mark kind =
    let
        svg size paths =
            Svg.svg [ S.viewBox ("0 0 " ++ size ++ " " ++ size), S.fill "currentColor", S.class "note-mark", attribute "role" "img", attribute "aria-label" kind ] paths

        path d =
            Svg.path [ S.d d ] []
    in
    case String.toUpper kind of
        "TASK" ->
            svg "256" [ path "M232,104a8,8,0,0,0,8-8V64a16,16,0,0,0-16-16H32A16,16,0,0,0,16,64V96a8,8,0,0,0,8,8,24,24,0,0,1,0,48,8,8,0,0,0-8,8v32a16,16,0,0,0,16,16H224a16,16,0,0,0,16-16V160a8,8,0,0,0-8-8,24,24,0,0,1,0-48ZM32,167.2a40,40,0,0,0,0-78.4V64H88V192H32Z" ]

        "RESULT" ->
            svg "256" [ path "M213.66,82.34l-56-56A8,8,0,0,0,152,24H56A16,16,0,0,0,40,40V216a16,16,0,0,0,16,16H200a16,16,0,0,0,16-16V88A8,8,0,0,0,213.66,82.34ZM160,176H96a8,8,0,0,1,0-16h64a8,8,0,0,1,0,16Zm0-32H96a8,8,0,0,1,0-16h64a8,8,0,0,1,0,16Zm-8-56V44l44,44Z" ]

        "QUESTION" ->
            svg "24"
                [ path "M12 1C-1 1-1 14 4 18l-2 5 7-2C25 24 29 1 12 1Z"
                , Svg.path [ S.d "M9.2 8.5a3 3 0 1 1 4.6 2.6Q12 12 12 13.2M12 16.6v.1", S.fill "none", S.stroke "var(--surface)", S.strokeWidth "2", S.strokeLinecap "round" ] []
                ]

        "DECISION" ->
            svg "24"
                [ Svg.g [ S.transform "translate(14.3 8.7) rotate(42)" ]
                    [ Svg.rect [ S.x "-6", S.y "-3.7", S.width "12", S.height "7.4" ] []
                    , Svg.rect [ S.x "-7", S.y "-5", S.width "2.6", S.height "10", S.rx "1" ] []
                    , Svg.rect [ S.x "4.4", S.y "-5", S.width "2.6", S.height "10", S.rx "1" ] []
                    , Svg.rect [ S.x "-1.7", S.y "3", S.width "3.4", S.height "13", S.rx "1.5" ] []
                    ]
                , Svg.rect [ S.x "12", S.y "20", S.width "11", S.height "2.4", S.rx "1.2" ] []
                ]

        _ ->
            text ""


-- Non-interactive so selection buttons, headings and previews can share it.
pair : String -> String -> Html msg
pair kind path =
    span [ class "note-ref mono", title (kind ++ " " ++ path) ]
        [ mark kind, span [ class "note-path" ] [ text path ] ]


read : String -> List (Html.Attribute msg) -> List (Html msg) -> Html msg
read path attrs =
    a (href (Api.readHref path) :: attrs)


link : String -> String -> Html msg
link kind path =
    read path [] [ pair kind path ]


row : String -> String -> List (Html msg) -> Html msg
row kind path lines =
    span [ class "note-line-text" ] (pair kind path :: lines)
