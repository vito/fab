module Shared exposing (Shared)

{-| What every page sees: the navigation key, the clock, and what the owner
has typed to open pull requests with.
-}

import Browser.Navigation as Nav
import Opening
import When exposing (Clock)


type alias Shared =
    { key : Nav.Key
    , clock : Clock
    , openings : Opening.Store
    }
