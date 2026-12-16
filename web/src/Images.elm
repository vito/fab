module Images exposing (Image, decoder, encode, gallery, pinned)

import Html exposing (Html, button, div, img, span, text)
import Html.Attributes exposing (alt, attribute, class, src, type_)
import Json.Decode as D
import Json.Encode as E


type alias Image =
    { id : String, caption : String }


decoder : D.Decoder (List Image)
decoder =
    D.list (D.map2 Image (D.field "id" D.string) (D.field "caption" D.string))


encode : Image -> E.Value
encode image =
    E.object [ ( "id", E.string image.id ), ( "caption", E.string image.caption ) ]


pinned : Int -> List Image -> Html msg
pinned number images =
    case List.drop (number - 1) images of
        image :: _ ->
            let
                label =
                    "Image #" ++ String.fromInt number ++ " · " ++ image.caption
            in
            div [ class "pinned-image" ]
                [ button [ class "private-thumb", type_ "button", attribute "aria-label" ("View " ++ label) ]
                    [ img [ src ("/v1/images/" ++ image.id), alt label ] [] ]
                , div [] [ text label ]
                ]

        [] ->
            text "The cited image is unavailable."


gallery : List Image -> Html msg
gallery images =
    let
        thumbnail i image =
            let
                name =
                    String.fromInt (i + 1) ++ " · " ++ image.caption
            in
            button [ class "private-thumb", type_ "button", attribute "aria-label" ("View image " ++ name) ]
                [ img [ src ("/v1/images/" ++ image.id), attribute "loading" "lazy", alt image.caption ] []
                , span [] [ text name ]
                ]
    in
    if List.isEmpty images then
        text ""

    else
        div [ class "private-gallery" ] (List.indexedMap thumbnail images)
