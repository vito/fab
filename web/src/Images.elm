module Images exposing (Image, decoder, encode, gallery)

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
