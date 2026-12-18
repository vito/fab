module Discuss exposing (origin, past, pastWith)

import Html exposing (Html, a, text)
import Html.Attributes exposing (class, href, title)
import Icon
import Ui
import Url.Builder as B


origin : List (Html.Attribute msg) -> String -> Html msg
origin attrs url =
    Ui.when (url /= "")
        (a ([ class "link-btn", href url, title "Go to the turn that proposed this note" ] ++ attrs)
            [ Ui.icon Icon.messageCircle, text "Original conversation" ]
        )


past : String -> Html msg
past =
    pastWith []


pastWith : List (Html.Attribute msg) -> String -> Html msg
pastWith attrs path =
    a ([ class "link-btn", href (B.absolute [ "conversations" ] [ B.string "path" path ]), title "Find past discussions of this path" ] ++ attrs)
        [ Ui.icon Icon.history, text "Discussions" ]
