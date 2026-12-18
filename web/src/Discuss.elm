module Discuss exposing (link, linkWith, past, pastWith)

import Html exposing (Html, a, text)
import Html.Attributes exposing (class, href, title)
import Icon
import Ui
import Url.Builder as B


link : String -> String -> Html msg
link =
    linkWith []


linkWith : List (Html.Attribute msg) -> String -> String -> Html msg
linkWith attrs kind ref =
    a
        ([ class "link-btn"
        , href (B.absolute [ "conversations" ] [ B.string "kind" kind, B.string "ref" ref ])
        , title ("Open a new conversation draft about this " ++ kind ++ ". Nothing is sent.")
        ] ++ attrs)
        [ Ui.icon Icon.messageCircle, text "Discuss" ]


past : String -> Html msg
past =
    pastWith []


pastWith : List (Html.Attribute msg) -> String -> Html msg
pastWith attrs path =
    a ([ class "link-btn", href (B.absolute [ "conversations" ] [ B.string "path" path ]), title "Find past discussions of this path" ] ++ attrs)
        [ Ui.icon Icon.history, text "Discussions" ]
