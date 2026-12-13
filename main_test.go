package main

import (
	"bytes"
	"image/png"
	"testing"

	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/egoist/mygo/ui"

	"sheng/internal/app"
	"sheng/internal/asr"
	"sheng/internal/audio"
	"sheng/internal/config"
	"sheng/internal/domain"
	appui "sheng/internal/ui"
)

func TestBuildTrayIcons(t *testing.T) {
	idlePNG, recPNG, winPNG, err := buildTrayIcons(embeddedAppIconPNG)
	if err != nil {
		t.Fatalf("buildTrayIcons: %v", err)
	}
	if len(idlePNG) == 0 || len(recPNG) == 0 || len(winPNG) == 0 {
		t.Fatalf("expected non-empty PNG outputs: idle=%d rec=%d win=%d", len(idlePNG), len(recPNG), len(winPNG))
	}
	if bytes.Equal(idlePNG, recPNG) {
		t.Fatalf("expected recording tray icon to differ from idle icon (red live badge)")
	}

	for name, data := range map[string][]byte{"idle": idlePNG, "recording": recPNG} {
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("decode %s png: %v", name, err)
		}
		if cfg.Width != 32 || cfg.Height != 32 {
			t.Fatalf("expected %s tray icon 32x32, got %dx%d", name, cfg.Width, cfg.Height)
		}
	}
	winCfg, err := png.DecodeConfig(bytes.NewReader(winPNG))
	if err != nil {
		t.Fatalf("decode window png: %v", err)
	}
	if winCfg.Width != 64 || winCfg.Height != 64 {
		t.Fatalf("expected window icon 64x64, got %dx%d", winCfg.Width, winCfg.Height)
	}
}

func TestAppSmokeView(t *testing.T) {
	fb := audiocapture.NewFakeBackend(nil, nil)
	ctrl := app.NewController(
		config.NewMemoryStore(domain.DefaultConfig()),
		audio.NewDualCapturer(fb),
		asr.NewMockEngine(),
	)
	defer ctrl.Shutdown()

	tt := ui.NewTester(func() {
		appui.RootView(ctrl)
	}, 960, 660)

	if !tt.HasText("专注实时转录") {
		t.Fatalf("expected smoke view to render empty state, texts=%q", tt.Texts())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects: %v", se)
	}
}
