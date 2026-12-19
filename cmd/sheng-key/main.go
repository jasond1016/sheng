package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"sheng/internal/asr"
	"sheng/internal/audio"
	"sheng/internal/domain"
	"sheng/internal/ptt"
	"sheng/internal/ptt/win32"
	"sheng/internal/translate"
	"sheng/internal/trayicon"
	"sheng/resources"
)

const (
	singleInstanceMutexName = `Local\ShengKey_SingleInstance`
	hudWidth                = 380
	hudHeight               = 56
)

func main() {
	lock, acquired, err := win32.AcquireSingleInstance(singleInstanceMutexName)
	if err != nil {
		log.Printf("warning: failed to acquire single-instance mutex: %v", err)
		return
	}
	if !acquired {
		return
	}
	defer lock.Release()

	mygo.App.SetName("sheng-key")

	icons, iconErr := trayicon.BuildSet(resources.ShengKeyIconPNG)
	if iconErr != nil {
		log.Printf("warning: failed to prepare tray icons: %v", iconErr)
	}

	store := ptt.NewFileStore("")
	secrets := ptt.NewKeyringSecrets()
	capturer := audio.NewDualCapturer(nil)
	injector := win32.NewInjector()
	hook := win32.NewKeyboardHook()

	hudState := ptt.NewHUDState()
	settingsVM := ptt.NewSettingsVM()

	var (
		engine      *ptt.Engine
		tray        *mygo.Tray
		hudWin      *mygo.Window
		settingsWin *mygo.Window

		quitting    atomic.Bool
		cleanupOnce sync.Once
		hookDone    = make(chan struct{})
		hookLoopWG  sync.WaitGroup
	)

	var (
		itemStatus       *mygo.MenuItem
		itemModeDictate  *mygo.MenuItem
		itemModeTrans    *mygo.MenuItem
		langMenuItems    = map[string]*mygo.MenuItem{}
		lastTrayPhase    ptt.Phase
		lastTraySummary  string
		trayStatusInited bool
	)

	syncTrayFromConfig := func(cfg ptt.Config) {
		if itemModeDictate != nil {
			itemModeDictate.SetChecked(cfg.DefaultMode == ptt.ModeDictate)
		}
		if itemModeTrans != nil {
			itemModeTrans.SetChecked(cfg.DefaultMode == ptt.ModeTranslate)
		}
		for code, item := range langMenuItems {
			if item != nil {
				item.SetChecked(cfg.Translate.TargetLang == code)
			}
		}
		if itemStatus != nil {
			itemStatus.SetLabel(cfg.Summary())
		}
		if tray != nil && engine != nil && engine.Snapshot().Phase == ptt.PhaseIdle {
			tray.SetToolTip("落字 · Sheng Key · " + cfg.Summary())
		}
	}

	updateHookKeys := func(cfg ptt.Config) {
		dVK, _ := ptt.KeyVK(cfg.DictateKey)
		tVK, _ := ptt.KeyVK(cfg.TranslateKey)
		hook.UpdateKeys(dVK, tVK)
	}

	syncSettingsFromEngine := func() {
		if engine == nil {
			return
		}
		cfg := engine.Config()
		asrKey := secrets.GetASRAPIKey()
		trKey := secrets.GetTranslateAPIKey()
		settingsVM.SyncFromConfig(cfg, asrKey, trKey)
	}

	refreshMicDevices := func() {
		go func() {
			devs, devErr := capturer.Devices()
			if devErr != nil || settingsWin == nil {
				return
			}
			settingsWin.Update(func() {
				settingsVM.MicDevices.Set(devs)
			})
		}()
	}

	openSettings := func() {
		if settingsWin == nil {
			return
		}
		syncSettingsFromEngine()
		settingsVM.StatusText.Set("")
		refreshMicDevices()
		if !settingsWin.IsVisible() {
			settingsWin.Show()
		}
		if settingsWin.IsMinimized() {
			settingsWin.Restore()
		}
		settingsWin.Focus()
	}

	engine = ptt.NewEngine(ptt.EngineOptions{
		Capturer: capturer,
		Injector: injector,
		Store:    store,
		Secrets:  secrets,
		OnCancelActiveChange: func(active bool) {
			hook.SetCancelActive(active)
		},
		OnStateChange: func(snap ptt.Snapshot) {
			if hudWin == nil {
				return
			}
			hudWin.Update(func() {
				hudState.ApplySnapshot(snap)

				cfg := engine.Config()
				shouldShow := snap.Visible && cfg.ShowHUD
				if shouldShow {
					if !hudWin.IsVisible() {
						positionHUDBottomCenter(hudWin)
						hudWin.Show()
					}
				} else if hudWin.IsVisible() {
					hudWin.Hide()
				}

				if !trayStatusInited || snap.Phase != lastTrayPhase || snap.ConfigSummary != lastTraySummary {
					trayStatusInited = true
					lastTrayPhase = snap.Phase
					lastTraySummary = snap.ConfigSummary
					updateTrayForSnapshot(tray, itemStatus, icons, snap)
				}
			})
		},
	})

	cleanup := func() {
		cleanupOnce.Do(func() {
			close(hookDone)
			_ = hook.Stop()
			hookLoopWG.Wait()
			injector.Close()
			engine.Shutdown()
			if tray != nil {
				tray.Destroy()
				tray = nil
			}
		})
	}

	mygo.App.WhenReady(func() {
		var hudPos *mygo.Point
		if initX, initY, ok := computeHUDBottomCenter(); ok {
			hudPos = &mygo.Point{X: initX, Y: initY}
		}
		hudWin = mygo.NewWindow(mygo.WindowOptions{
			Title:             "落字 · Sheng Key",
			Width:             hudWidth,
			Height:            hudHeight,
			Position:          hudPos,
			Hidden:            true,
			Frameless:         true,
			Transparent:       true,
			BackgroundColor:   "transparent",
			Panel:             true,
			DisableFocus:      true,
			DisableShadow:     true,
			DisableResize:     true,
			DisableMinimize:   true,
			DisableMaximize:   true,
			IgnoreMouseEvents: true,
			Content:           ui.View(func() { ptt.HUDView(hudState) }),
		})

		settingsWin = mygo.NewWindow(mygo.WindowOptions{
			Title:     "落字 · Sheng Key 设置",
			Width:     520,
			Height:    640,
			MinWidth:  460,
			MinHeight: 460,
			Hidden:    true,
			Vibrancy:  mygo.VibrancyMica,
			Content:   ui.View(func() { ptt.SettingsView(settingsVM) }),
		})
		if len(icons.Window) > 0 {
			_ = settingsWin.SetIcon(icons.Window)
		}
		settingsWin.OnClose(func(e *mygo.CloseEvent) {
			if !quitting.Load() {
				e.PreventDefault()
				settingsWin.Hide()
			}
		})

		mygo.App.OnWindowAllClosed(func() {
			if quitting.Load() {
				mygo.App.Quit()
			}
		})
		mygo.App.OnBeforeQuit(func(_ *mygo.QuitEvent) {
			quitting.Store(true)
			cleanup()
		})

		// Wire SettingsVM actions.
		settingsVM.OnCancel = func() {
			syncSettingsFromEngine()
			settingsWin.Hide()
		}
		settingsVM.OnRefreshDevices = func() {
			settingsVM.StatusOK.Set(true)
			settingsVM.StatusText.Set("正在刷新麦克风列表...")
			refreshMicDevices()
		}
		settingsVM.OnImportFromMain = func() {
			res, impErr := store.ImportFromMain(settingsVM.BuildConfig())
			if impErr != nil {
				settingsVM.StatusOK.Set(false)
				settingsVM.StatusText.Set("读取拾声配置失败: " + impErr.Error())
				return
			}
			if !res.Found {
				settingsVM.StatusOK.Set(false)
				settingsVM.StatusText.Set("未找到拾声 (Sheng Live) 配置（preferences.json）")
				return
			}

			mainASRKey, mainTrKey := secrets.ReadMainSecrets()
			asrKey := mainASRKey
			if asrKey == "" {
				asrKey = settingsVM.ASRAPIKey.Peek()
			}
			trKey := mainTrKey
			if trKey == "" {
				trKey = settingsVM.TransAPIKey.Peek()
			}
			settingsVM.SyncFromConfig(res.Config, asrKey, trKey)

			msg := "已导入拾声 (Sheng Live) 配置，点击「保存并生效」写入 config.json"
			if res.ASRSkippedReason != "" {
				msg += "（" + res.ASRSkippedReason + "）"
			}
			settingsVM.StatusOK.Set(true)
			settingsVM.StatusText.Set(msg)
		}
		settingsVM.OnSave = func(cfg ptt.Config, asrKey, transKey string) {
			if err := secrets.SetASRAPIKey(asrKey); err != nil {
				settingsVM.StatusOK.Set(false)
				settingsVM.StatusText.Set("保存 ASR API Key 失败: " + err.Error())
				return
			}
			if err := secrets.SetTranslateAPIKey(transKey); err != nil {
				settingsVM.StatusOK.Set(false)
				settingsVM.StatusText.Set("保存翻译 API Key 失败: " + err.Error())
				return
			}
			savedCfg, saveErr := engine.SaveConfig(cfg)
			if saveErr != nil {
				settingsVM.StatusOK.Set(false)
				settingsVM.StatusText.Set("保存落字设置失败: " + saveErr.Error())
				return
			}
			updateHookKeys(savedCfg)
			syncSettingsFromEngine()
			syncTrayFromConfig(savedCfg)
			settingsWin.Hide()
			engine.ShowNotice("落字设置已保存", false, 1200*time.Millisecond)
		}
		settingsVM.OnTestASR = func() {
			draftCfg := settingsVM.BuildConfig()
			draftASRKey := strings.TrimSpace(settingsVM.ASRAPIKey.Peek())
			settingsVM.Testing.Set(true)
			settingsVM.StatusOK.Set(true)
			settingsVM.StatusText.Set("正在测试 ASR 连接...")

			go func() {
				var msg string
				ok := false
				if draftCfg.ASR.Provider == "" || draftCfg.ASR.Provider == domain.ASRProviderMock {
					msg = "请选择 SenseVoice / Qwen3-ASR / Cohere Transcribe 2 HTTP 服务"
				} else if asr.ResolveTransport(draftCfg.ASR) == "ws" {
					msg = "落字 (Sheng Key) 仅支持 HTTP 识别接口（SenseVoice / Qwen3-ASR / Cohere Transcribe 2）"
				} else {
					eng, err := asr.NewEngine(draftCfg.ASR, draftASRKey)
					if err != nil {
						msg = err.Error()
					} else {
						ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
						err = eng.Ping(ctx)
						cancel()
						if err != nil {
							msg = "ASR 连接失败: " + err.Error()
						} else {
							ok = true
							msg = fmt.Sprintf("ASR 连接正常（%s）", draftCfg.ASR.Provider.Label())
						}
					}
				}
				settingsWin.Update(func() {
					settingsVM.Testing.Set(false)
					settingsVM.StatusOK.Set(ok)
					settingsVM.StatusText.Set(msg)
				})
			}()
		}
		settingsVM.OnTestTranslate = func() {
			draftCfg := settingsVM.BuildConfig()
			draftTrKey := strings.TrimSpace(settingsVM.TransAPIKey.Peek())
			settingsVM.Testing.Set(true)
			settingsVM.StatusOK.Set(true)
			settingsVM.StatusText.Set("正在测试翻译连接...")

			go func() {
				var msg string
				ok := false
				if draftCfg.Translate.Provider == "" || draftCfg.Translate.Provider == domain.TranslateProviderDisabled {
					msg = "当前未启用翻译服务"
				} else {
					tr, err := translate.NewTranslator(draftCfg.Translate, draftTrKey)
					if err != nil {
						msg = err.Error()
					} else if tr == nil {
						msg = "当前未启用翻译服务"
					} else {
						ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
						err = tr.Ping(ctx)
						cancel()
						if err != nil {
							msg = "翻译连接失败: " + err.Error()
						} else {
							ok = true
							msg = fmt.Sprintf("翻译连接正常（%s → %s）", draftCfg.Translate.Provider.Label(), ptt.TargetLangLabel(draftCfg.Translate.TargetLang))
						}
					}
				}
				settingsWin.Update(func() {
					settingsVM.Testing.Set(false)
					settingsVM.StatusOK.Set(ok)
					settingsVM.StatusText.Set(msg)
				})
			}()
		}

		// Build System Tray.
		initCfg := engine.Config()
		itemStatus = &mygo.MenuItem{
			ID:       "sheng-key-status",
			Label:    initCfg.Summary(),
			Disabled: true,
		}
		setDefaultMode := func(mode ptt.Mode) {
			cfg := engine.Config()
			cfg.DefaultMode = mode
			savedCfg, saveErr := engine.SaveConfig(cfg)
			if saveErr != nil {
				engine.ShowNotice("切换模式失败: "+saveErr.Error(), true, 2*time.Second)
				return
			}
			syncSettingsFromEngine()
			syncTrayFromConfig(savedCfg)
			engine.ShowNotice("默认模式: "+mode.Label(), false, 1100*time.Millisecond)
		}
		itemModeDictate = &mygo.MenuItem{
			ID:      "mode-dictate",
			Label:   "主热键模式：原语听写",
			Type:    mygo.MenuItemRadio,
			Checked: initCfg.DefaultMode == ptt.ModeDictate,
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				setDefaultMode(ptt.ModeDictate)
			},
		}
		itemModeTrans = &mygo.MenuItem{
			ID:      "mode-translate",
			Label:   "主热键模式：语音翻译上屏",
			Type:    mygo.MenuItemRadio,
			Checked: initCfg.DefaultMode == ptt.ModeTranslate,
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				setDefaultMode(ptt.ModeTranslate)
			},
		}

		setTargetLang := func(code string) {
			cfg := engine.Config()
			cfg.Translate.TargetLang = code
			savedCfg, saveErr := engine.SaveConfig(cfg)
			if saveErr != nil {
				engine.ShowNotice("切换目标语言失败: "+saveErr.Error(), true, 2*time.Second)
				return
			}
			syncSettingsFromEngine()
			syncTrayFromConfig(savedCfg)
			engine.ShowNotice("翻译目标语言: "+ptt.TargetLangLabel(code), false, 1100*time.Millisecond)
		}

		langSpecs := []struct {
			code  string
			label string
		}{
			{"zh-CN", "简体中文"},
			{"en", "English"},
			{"ja", "日本語"},
			{"ko", "한국어"},
		}
		langSubmenu := make([]*mygo.MenuItem, 0, len(langSpecs))
		for _, ls := range langSpecs {
			code := ls.code
			item := &mygo.MenuItem{
				ID:      "lang-" + code,
				Label:   ls.label,
				Type:    mygo.MenuItemRadio,
				Checked: initCfg.Translate.TargetLang == code,
				Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
					setTargetLang(code)
				},
			}
			langMenuItems[code] = item
			langSubmenu = append(langSubmenu, item)
		}

		trayMenu := mygo.NewMenu([]*mygo.MenuItem{
			itemStatus,
			mygo.Separator(),
			itemModeDictate,
			itemModeTrans,
			{
				ID:      "target-lang",
				Label:   "翻译目标语言",
				Submenu: langSubmenu,
			},
			mygo.Separator(),
			{
				ID:    "import-main-config",
				Label: "从拾声 (Sheng Live) 导入配置",
				Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
					res, impErr := store.ImportFromMain(engine.Config())
					if impErr != nil {
						engine.ShowNotice("读取拾声配置失败: "+impErr.Error(), true, 2500*time.Millisecond)
						return
					}
					if !res.Found {
						engine.ShowNotice("未找到拾声 (Sheng Live) 配置", true, 2*time.Second)
						return
					}
					mainASRKey, mainTrKey := secrets.ReadMainSecrets()
					if mainASRKey != "" {
						_ = secrets.SetASRAPIKey(mainASRKey)
					}
					if mainTrKey != "" {
						_ = secrets.SetTranslateAPIKey(mainTrKey)
					}
					savedCfg, saveErr := engine.SaveConfig(res.Config)
					if saveErr != nil {
						engine.ShowNotice("保存导入配置失败: "+saveErr.Error(), true, 2500*time.Millisecond)
						return
					}
					updateHookKeys(savedCfg)
					syncSettingsFromEngine()
					syncTrayFromConfig(savedCfg)
					if res.ASRSkippedReason != "" {
						engine.ShowNotice(res.ASRSkippedReason, false, 2400*time.Millisecond)
						return
					}
					engine.ShowNotice("已从拾声 (Sheng Live) 导入配置", false, 1400*time.Millisecond)
				},
			},
			{
				ID:    "open-settings",
				Label: "落字设置...",
				Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
					openSettings()
				},
			},
			mygo.Separator(),
			{
				ID:    "quit-sheng-key",
				Label: "退出 落字 (Sheng Key)",
				Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
					quitting.Store(true)
					mygo.App.Quit()
				},
			},
		})

		var trayErr error
		tray, trayErr = mygo.NewTray(mygo.TrayOptions{
			ID:      "sheng-key",
			Icon:    icons.Idle,
			ToolTip: "落字 · Sheng Key · " + initCfg.Summary(),
			Menu:    trayMenu,
		})
		if trayErr != nil {
			log.Printf("warning: failed to create Sheng Key tray: %v", trayErr)
			tray = nil
		} else {
			tray.OnClick(func() {
				openSettings()
			})
		}

		syncSettingsFromEngine()
		refreshMicDevices()

		dVK, _ := ptt.KeyVK(initCfg.DictateKey)
		tVK, _ := ptt.KeyVK(initCfg.TranslateKey)
		if hookErr := hook.Start(dVK, tVK); hookErr != nil {
			log.Printf("warning: failed to install WH_KEYBOARD_LL hook: %v", hookErr)
			engine.ShowNotice("全局键盘钩子安装失败: "+hookErr.Error(), true, 4*time.Second)
		} else {
			hookLoopWG.Add(1)
			go func() {
				defer hookLoopWG.Done()
				for {
					select {
					case <-hookDone:
						return
					case ev := <-hook.Events():
						switch ev.Kind {
						case win32.EventTriggerDown:
							engine.HandleTriggerDown(ev.Secondary)
						case win32.EventTriggerUp:
							engine.HandleTriggerUp()
						case win32.EventCancel:
							engine.HandleCancel()
						}
					}
				}
			}()
		}
	})

	defer cleanup()

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

func computeHUDBottomCenter() (int, int, bool) {
	disp := mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint())
	if disp.WorkArea.Width <= 0 || disp.WorkArea.Height <= 0 {
		disp = mygo.Screen.PrimaryDisplay()
	}
	if disp.WorkArea.Width <= 0 || disp.WorkArea.Height <= 0 {
		return 0, 0, false
	}
	x := disp.WorkArea.X + (disp.WorkArea.Width-hudWidth)/2
	y := disp.WorkArea.Y + disp.WorkArea.Height - hudHeight - 28
	return x, y, true
}

func positionHUDBottomCenter(hudWin *mygo.Window) {
	if hudWin == nil {
		return
	}
	if x, y, ok := computeHUDBottomCenter(); ok {
		hudWin.SetBounds(mygo.Rectangle{
			X:      x,
			Y:      y,
			Width:  hudWidth,
			Height: hudHeight,
		})
	}
}

func updateTrayForSnapshot(tray *mygo.Tray, itemStatus *mygo.MenuItem, icons trayicon.Set, snap ptt.Snapshot) {
	if itemStatus != nil && snap.ConfigSummary != "" {
		itemStatus.SetLabel(snap.ConfigSummary)
	}
	if tray == nil {
		return
	}
	switch snap.Phase {
	case ptt.PhaseRecording:
		tray.SetToolTip("落字 · Sheng Key · 正在录音 (" + snap.Mode.Label() + ")")
		if len(icons.Recording) > 0 {
			_ = tray.SetIcon(icons.Recording, false)
		}
	case ptt.PhaseTranscribing, ptt.PhaseTranslating, ptt.PhasePasting:
		tray.SetToolTip("落字 · Sheng Key · " + snap.Message)
		if len(icons.Processing) > 0 {
			_ = tray.SetIcon(icons.Processing, false)
		}
	default:
		tip := "落字 · Sheng Key · 就绪"
		if snap.ConfigSummary != "" {
			tip = "落字 · Sheng Key · " + snap.ConfigSummary
		}
		tray.SetToolTip(tip)
		if len(icons.Idle) > 0 {
			_ = tray.SetIcon(icons.Idle, false)
		}
	}
}
