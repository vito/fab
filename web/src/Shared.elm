module Shared exposing (Shared)

{-| What every page sees: the navigation key and the clock.
-}

import Browser.Navigation as Nav
import When exposing (Clock)


type alias Shared =
    { key : Nav.Key
    , clock : Clock
    }
