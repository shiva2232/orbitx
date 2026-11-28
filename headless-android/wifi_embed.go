package headless

import _ "embed"

// WifiOnScript holds the embedded headless-android/wifi-on.sh helper.
//
//go:embed wifi-on.sh
var WifiOnScript []byte
