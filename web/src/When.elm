module When exposing (Clock, ago, agoShort, duration, hour, local, parse)

{-| Times as the API sends them (RFC 3339, from Go's time.Time), and as
the UI says them: "5m ago", "3h 5m", "Dec 13, 14:02".
-}

import Time


{-| What a view needs to say a time: now, and where the reader is.
-}
type alias Clock =
    { now : Int
    , zone : Time.Zone
    }


{-| parse reads an RFC 3339 timestamp into milliseconds since the epoch; 0
if it can't.
-}
parse : String -> Int
parse s =
    let
        int a b =
            String.toInt (String.slice a b s)

        rest =
            String.dropLeft 19 s

        ( frac, zone ) =
            if String.startsWith "." rest then
                let
                    digits =
                        String.dropLeft 1 rest |> String.toList |> List.filter Char.isDigit |> String.fromList
                in
                ( digits, String.dropLeft (1 + String.length digits) rest )

            else
                ( "", rest )

        millis =
            String.toInt (String.left 3 (frac ++ "000")) |> Maybe.withDefault 0

        offset =
            if zone == "Z" || zone == "z" || zone == "" then
                Just 0

            else
                let
                    sign =
                        if String.startsWith "-" zone then
                            -1

                        else
                            1
                in
                Maybe.map2 (\h m -> sign * (h * 60 + m))
                    (String.toInt (String.slice 1 3 zone))
                    (String.toInt (String.slice 4 6 zone))
    in
    case [ int 0 4, int 5 7, int 8 10, int 11 13, int 14 16, int 17 19, offset ] of
        [ Just y, Just mo, Just d, Just h, Just mi, Just se, Just off ] ->
            ((daysFromCivil y mo d * 86400 + h * 3600 + mi * 60 + se - off * 60) * 1000) + millis

        _ ->
            0


daysFromCivil : Int -> Int -> Int -> Int
daysFromCivil y0 m d =
    let
        y =
            if m <= 2 then
                y0 - 1

            else
                y0

        era =
            (if y >= 0 then
                y

             else
                y - 399
            )
                // 400

        yoe =
            y - era * 400

        mp =
            modBy 12 (m + 9)

        doy =
            (153 * mp + 2) // 5 + d - 1

        doe =
            yoe * 365 + yoe // 4 - yoe // 100 + doy
    in
    era * 146097 + doe - 719468


{-| ago is how long before now t was: "just now", "45s ago", "12m ago",
"3h ago", "2d ago"; "" for no time.
-}
ago : Int -> Int -> String
ago now t =
    case agoShort now t of
        "" ->
            ""

        "now" ->
            "just now"

        s ->
            s ++ " ago"


{-| agoShort is ago without the "ago": "12m".
-}
agoShort : Int -> Int -> String
agoShort now t =
    if t == 0 then
        ""

    else
        let
            s =
                max 0 ((now - t) // 1000)
        in
        if s < 10 then
            "now"

        else if s < 60 then
            String.fromInt s ++ "s"

        else if s < 3600 then
            String.fromInt (s // 60) ++ "m"

        else if s < 86400 then
            String.fromInt (s // 3600) ++ "h"

        else
            String.fromInt (s // 86400) ++ "d"


{-| duration says a span of milliseconds: "45s", "12m", "3h 5m", "2d 4h".
-}
duration : Int -> String
duration ms =
    let
        s =
            max 0 (ms // 1000)

        m =
            s // 60

        h =
            m // 60

        d =
            h // 24

        with n unit =
            if n == 0 then
                ""

            else
                " " ++ String.fromInt n ++ unit
    in
    if s < 60 then
        String.fromInt s ++ "s"

    else if m < 60 then
        String.fromInt m ++ "m"

    else if h < 24 then
        String.fromInt h ++ "h" ++ with (modBy 60 m) "m"

    else
        String.fromInt d ++ "d" ++ with (modBy 24 h) "h"


{-| local says a time where the reader is: "Dec 13, 14:02".
-}
local : Time.Zone -> Int -> String
local zone t =
    if t == 0 then
        ""

    else
        let
            p =
                Time.millisToPosix t
        in
        month (Time.toMonth zone p) ++ " " ++ String.fromInt (Time.toDay zone p) ++ ", " ++ hour zone t


{-| hour is only the time of day: "14:02".
-}
hour : Time.Zone -> Int -> String
hour zone t =
    let
        p =
            Time.millisToPosix t

        two n =
            String.padLeft 2 '0' (String.fromInt n)
    in
    two (Time.toHour zone p) ++ ":" ++ two (Time.toMinute zone p)


month : Time.Month -> String
month m =
    case m of
        Time.Jan ->
            "Jan"

        Time.Feb ->
            "Feb"

        Time.Mar ->
            "Mar"

        Time.Apr ->
            "Apr"

        Time.May ->
            "May"

        Time.Jun ->
            "Jun"

        Time.Jul ->
            "Jul"

        Time.Aug ->
            "Aug"

        Time.Sep ->
            "Sep"

        Time.Oct ->
            "Oct"

        Time.Nov ->
            "Nov"

        Time.Dec ->
            "Dec"
