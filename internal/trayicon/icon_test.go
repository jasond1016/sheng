package trayicon

import (
	"bytes"
	"image/png"
	"testing"

	"sheng/resources"
)

func TestBuildSet(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{name: "sheng-live", data: resources.ShengLiveIconPNG},
		{name: "sheng-key", data: resources.ShengKeyIconPNG},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			set, err := BuildSet(tc.data)
			if err != nil {
				t.Fatalf("BuildSet(%s): %v", tc.name, err)
			}
			if len(set.Idle) == 0 || len(set.Recording) == 0 || len(set.Processing) == 0 || len(set.Window) == 0 {
				t.Fatalf("expected non-empty icon outputs")
			}
			if bytes.Equal(set.Idle, set.Recording) || bytes.Equal(set.Idle, set.Processing) || bytes.Equal(set.Recording, set.Processing) {
				t.Fatalf("expected distinct PNG bytes for idle, recording, and processing states")
			}

			for state, data := range map[string][]byte{
				"idle":       set.Idle,
				"recording":  set.Recording,
				"processing": set.Processing,
			} {
				cfg, err := png.DecodeConfig(bytes.NewReader(data))
				if err != nil {
					t.Fatalf("decode %s png: %v", state, err)
				}
				if cfg.Width != 32 || cfg.Height != 32 {
					t.Fatalf("expected %s icon 32x32, got %dx%d", state, cfg.Width, cfg.Height)
				}
			}

			winCfg, err := png.DecodeConfig(bytes.NewReader(set.Window))
			if err != nil {
				t.Fatalf("decode window png: %v", err)
			}
			if winCfg.Width != 64 || winCfg.Height != 64 {
				t.Fatalf("expected window icon 64x64, got %dx%d", winCfg.Width, winCfg.Height)
			}
		})
	}
}
