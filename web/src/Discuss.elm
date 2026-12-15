module Discuss exposing (link, past)

import Html exposing (Html, a, text)
import Html.Attributes exposing (class, href, title)
import Icon
import Ui
import Url.Builder as B


link : String -> String -> Html msg
link kind ref =
    a
        [ class "link-btn"
        , href (B.absolute [ "conversations" ] [ B.string "kind" kind, B.string "ref" ref ])
        , title ("Open a new conversation draft about this " ++ kind ++ ". Nothing is sent.")
        ]
        [ Ui.icon Icon.messageCircle, text "Discuss" ]


past : String -> Html msg
past path =
    a [ class "link-btn", href (B.absolute [ "conversations" ] [ B.string "path" path ]), title "Find past discussions of this path" ]
        [ Ui.icon Icon.history, text "Discussions" ]
