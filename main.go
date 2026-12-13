package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"sheng/internal/app"
	"sheng/internal/audio"
	"sheng/internal/config"
	"sheng/internal/export"
	"sheng/internal/storage"
	appui "sheng/internal/ui"
)

func main() {
	mygo.App.SetName("sheng-live")
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}

	idleIcon, recIcon, winIcon, iconErr := buildTrayIcons(embeddedAppIconPNG)
	if iconErr != nil {
		log.Printf("warning: failed to prepare tray/window icons: %v", iconErr)
	}

	store := config.NewPreferencesStore()
	capturer := audio.NewDualCapturer(nil)
	ctrl := app.NewController(store, capturer, nil)

	var (
		repo        *storage.SQLiteRepo
		tray        *mygo.Tray
		quitting    atomic.Bool
		cleanupOnce sync.Once
	)

	cleanup := func() {
		cleanupOnce.Do(func() {
			mygo.GlobalShortcut.UnregisterAll()
			if tray != nil {
				tray.Destroy()
				tray = nil
			}
			ctrl.Shutdown()
			if repo != nil {
				_ = repo.Close()
				repo = nil
			}
		})
	}

	mygo.App.WhenReady(func() {
		ctrl.SetSecretStore(config.NewKeyringSecretStore())

		dataDir, err := mygo.App.Path(mygo.PathUserData)
		if err != nil {
			dataDir = os.TempDir()
		}
		dbPath := filepath.Join(dataDir, "transcripts.db")
		repo, err = storage.OpenSQLite(context.Background(), dbPath)
		if err != nil {
			log.Printf("warning: failed to open history sqlite db (%s): %v", dbPath, err)
		} else {
			ctrl.SetRepository(repo)
		}

		win := mygo.NewWindow(mygo.WindowOptions{
			Title:          "拾声 · Sheng Live",
			Width:          960,
			Height:         660,
			MinWidth:       680,
			MinHeight:      440,
			TitleBarStyle:  mygo.TitleBarHidden,
			TitleBarHeight: 42,
			Vibrancy:       mygo.VibrancyMica,
			StateKey:       "main",
			Content: ui.View(func() {
				appui.RootView(ctrl)
			}),
		})
		if len(winIcon) > 0 {
			_ = win.SetIcon(winIcon)
		}

		showAndFocus := func() {
			if !win.IsVisible() {
				win.Show()
			}
			if win.IsMinimized() {
				win.Restore()
			}
			win.Focus()
		}

		mygo.App.OnSecondInstance(func(_ []string, _ string) {
			showAndFocus()
		})

		// Window geometry and AlwaysOnTop persistence for Compact Floating Caption Mode
		savedNormalW, savedNormalH := 960, 660
		savedNormalPinned := false

		var itemCompact *mygo.MenuItem
		itemToggleRec := &mygo.MenuItem{
			ID:          "toggle-transcribe",
			Label:       "开始实时转录",
			Accelerator: ctrl.GlobalHotkeyText(),
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				ctrl.TriggerGlobalHotkey()
			},
		}
		itemCompact = &mygo.MenuItem{
			ID:      "compact-mode",
			Label:   "悬浮字幕模式",
			Type:    mygo.MenuItemCheckbox,
			Checked: false,
			Click: func(it *mygo.MenuItem, _ *mygo.Window) {
				showAndFocus()
				ctrl.SetCompactMode(it.IsChecked())
			},
		}
		itemShow := &mygo.MenuItem{
			ID:    "show-main",
			Label: "显示主窗口",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				showAndFocus()
			},
		}
		itemQuit := &mygo.MenuItem{
			ID:    "quit-app",
			Label: "退出 拾声 (Sheng Live)",
			Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
				quitting.Store(true)
				mygo.App.Quit()
			},
		}

		trayMenu := mygo.NewMenu([]*mygo.MenuItem{
			itemToggleRec,
			itemCompact,
			mygo.Separator(),
			itemShow,
			mygo.Separator(),
			itemQuit,
		})

		var trayErr error
		tray, trayErr = mygo.NewTray(mygo.TrayOptions{
			ID:      "sheng-live",
			Icon:    idleIcon,
			ToolTip: "拾声 · Sheng Live · 就绪",
			Menu:    trayMenu,
		})
		if trayErr != nil {
			log.Printf("warning: failed to create system tray: %v", trayErr)
			tray = nil
		} else {
			tray.OnClick(func() {
				showAndFocus()
			})
		}

		ctrl.OnPinChange = func(pinned bool) {
			savedNormalPinned = pinned
			if !ctrl.State.CompactMode.Peek() {
				win.SetAlwaysOnTop(pinned)
			}
		}

		ctrl.OnCompactChange = func(compact bool) {
			if itemCompact != nil {
				itemCompact.SetChecked(compact)
			}
			if compact {
				if win.IsMaximized() {
					win.Unmaximize()
				}
				w, h := win.Size()
				if w >= 680 && h >= 440 {
					savedNormalW, savedNormalH = w, h
				}
				savedNormalPinned = ctrl.State.Pinned.Peek()
				win.SetMinimumSize(440, 148)
				win.SetSize(580, 196)
				win.SetAlwaysOnTop(true)
				showAndFocus()
				return
			}
			win.SetMinimumSize(680, 440)
			win.SetSize(savedNormalW, savedNormalH)
			win.SetAlwaysOnTop(savedNormalPinned)
		}

		ctrl.OnRecordingChange = func(recording bool) {
			if recording {
				itemToggleRec.SetLabel("停止实时转录")
				if tray != nil {
					tray.SetToolTip("拾声 · Sheng Live · 正在实时转录")
					if len(recIcon) > 0 {
						_ = tray.SetIcon(recIcon, false)
					}
				}
				return
			}
			itemToggleRec.SetLabel("开始实时转录")
			if tray != nil {
				tray.SetToolTip("拾声 · Sheng Live · 就绪")
				if len(idleIcon) > 0 {
					_ = tray.SetIcon(idleIcon, false)
				}
			}
		}

		// Global hotkey registration & temporary suspension while recording a new shortcut
		var activeHotkey, savedHotkey string
		applyGlobalHotkey := func(acc string) error {
			if activeHotkey != "" {
				mygo.GlobalShortcut.Unregister(activeHotkey)
				activeHotkey = ""
			}
			savedHotkey = acc
			if acc == "" {
				itemToggleRec.SetAccelerator("")
				return nil
			}
			err := mygo.GlobalShortcut.RegisterWith(acc, mygo.GlobalShortcutOptions{
				ID:          "toggle-transcribe",
				Description: "开始或停止实时语音转录",
			}, func() {
				ctrl.TriggerGlobalHotkey()
			})
			if err != nil {
				itemToggleRec.SetAccelerator("")
				return err
			}
			activeHotkey = acc
			itemToggleRec.SetAccelerator(acc)
			return nil
		}
		ctrl.OnHotkeyChange = applyGlobalHotkey
		ctrl.OnHotkeySuspend = func(suspended bool) {
			if suspended {
				if activeHotkey != "" {
					mygo.GlobalShortcut.Unregister(activeHotkey)
					activeHotkey = ""
				}
				return
			}
			if activeHotkey == "" && savedHotkey != "" {
				_ = applyGlobalHotkey(savedHotkey)
			}
		}
		if err := ctrl.ApplySavedHotkey(); err != nil {
			log.Printf("warning: failed to register global hotkey: %v", err)
		}

		ctrl.OnExportFile = func(format export.Format, suggestedName string, data []byte) {
			go func() {
				filterName, ext := export.FilterInfo(format)
				savePath, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
					Parent:      win,
					Title:       "导出转录记录",
					DefaultPath: suggestedName,
					Filters: []mygo.FileFilter{
						{Name: filterName, Extensions: []string{ext}},
					},
					CreateDirectories: true,
				})
				if err != nil {
					if !errors.Is(err, mygo.ErrCanceled) {
						ctrl.Toast("打开保存对话框失败: " + err.Error())
					}
					return
				}
				if savePath == "" {
					return
				}
				if err := os.WriteFile(savePath, data, 0o644); err != nil {
					ctrl.Toast("写入文件失败: " + err.Error())
					return
				}
				ctrl.Toast("已导出至 " + filepath.Base(savePath))
			}()
		}

		win.OnClose(func(e *mygo.CloseEvent) {
			if !quitting.Load() && ctrl.CloseToTray() && tray != nil {
				e.PreventDefault()
				win.Hide()
				return
			}
			quitting.Store(true)
			cleanup()
		})

		mygo.App.OnBeforeQuit(func(_ *mygo.QuitEvent) {
			quitting.Store(true)
			cleanup()
		})

		mygo.App.OnWindowAllClosed(func() {
			if quitting.Load() || !ctrl.CloseToTray() || tray == nil {
				mygo.App.Quit()
			}
		})
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
