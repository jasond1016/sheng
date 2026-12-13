package resources

import _ "embed"

// ShengLiveIconPNG holds the embedded application icon PNG bytes for 拾声 · Sheng Live.
//
//go:embed icon.png
var ShengLiveIconPNG []byte

// ShengKeyIconPNG holds the embedded application icon PNG bytes for 落字 · Sheng Key.
//
//go:embed sheng-key.png
var ShengKeyIconPNG []byte

// AppIconPNG aliases ShengLiveIconPNG for backward compatibility with existing callers.
var AppIconPNG = ShengLiveIconPNG
