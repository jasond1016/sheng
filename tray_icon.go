package main

import (
	"sheng/internal/trayicon"
	"sheng/resources"
)

var embeddedAppIconPNG = resources.AppIconPNG

// buildTrayIcons downscales the embedded high-resolution app icon into Windows-friendly
// 32x32 tray icons (idle and live-recording with a red status dot) plus a 64x64 window icon.
func buildTrayIcons(srcPNG []byte) (idlePNG, recordingPNG, windowPNG []byte, err error) {
	set, err := trayicon.BuildSet(srcPNG)
	if err != nil {
		return nil, nil, nil, err
	}
	return set.Idle, set.Recording, set.Window, nil
}
