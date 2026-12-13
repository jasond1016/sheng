package ui

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"sheng/internal/app"
	"sheng/internal/domain"
	"sheng/internal/export"
)

// RootView builds the main focus-first transcription window.
func RootView(ctrl *app.Controller) {
	c := ui.Current()
	ctrl.BindUI(c)
	ui.OnCleanup(func() {
		ctrl.UnbindUI(c)
	})

	// Enumerate audio hardware and load saved secrets off the main thread once UI context is bound.
	go ctrl.RefreshDevices()
	go ctrl.LoadSecretsAsync()

	st := ctrl.State
	vibrant := c.Vibrancy()
	c.Root().Style(s.Dynamic(func() s.Attr {
		if vibrant.Get() {
			return s.Background(s.Transparent)
		}
		return s.Background(s.Palette.Background)
	}))

	ui.Watch(st.SessionTitle.Get, func(next, prev string) {
		if prev != "" && next != prev && !ctrl.IsSyncingSession() {
			ctrl.RenameCurrentSession(next)
		}
	})

	ui.ToastViewport(func(v ui.Element) {
		v.Style(s.AlignSelf(s.Center), s.Dynamic(func() s.Attr {
			if st.CompactMode.Get() {
				return s.MarginTop(36)
			}
			return s.MarginTop(48)
		}))
	})

	// Keyboard shortcuts
	ui.Shortcut(0, ui.KeySpace, func() {
		if !c.FocusTakesText() && !st.SettingsOpen.Peek() {
			ctrl.ToggleRecording()
		}
	})
	ui.Shortcut(ui.Cmd, ui.KeyM, func() {
		ctrl.ToggleCompactMode()
	})
	ui.Shortcut(ui.Cmd, ui.KeyB, func() {
		if !st.CompactMode.Peek() {
			st.SidebarOpen.Update(func(v bool) bool { return !v })
		}
	})
	ui.Shortcut(ui.Cmd, ui.KeyF, func() {
		if !st.CompactMode.Peek() {
			st.FindOpen.Set(true)
		}
	})
	ui.Shortcut(ui.Cmd, ui.KeyN, func() {
		ctrl.NewSession()
	})
	ui.Shortcut(ui.Cmd, ui.KeyComma, func() {
		if st.CompactMode.Peek() {
			ctrl.SetCompactMode(false)
		}
		ctrl.SyncSettingsSignals()
		go ctrl.LoadSecretsAsync()
		st.SettingsOpen.Update(func(v bool) bool { return !v })
	})
	ui.Shortcut(ui.Cmd, ui.KeyT, func() {
		ctrl.TogglePinned()
	})

	ui.Show(st.CompactMode, func() {
		CompactView(ctrl)
	}, func() {
		fullWorkspace(ctrl)
	})

	SettingsDialog(ctrl)
}

func fullWorkspace(ctrl *app.Controller) {
	st := ctrl.State
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		titleBar(ctrl)

		ui.Row().Style(s.Direction(s.Horizontal), s.Grow(1), s.Width(s.Fill), s.Overflow(s.Clip)).Children(func() {
			ui.Show(st.SidebarOpen, func() {
				SidebarPanel(ctrl)
			})

			ui.Column().Style(s.Grow(1), s.Height(s.Fill), s.Overflow(s.Clip)).Children(func() {
				TranscriptStage(ctrl)
				FloatingDock(ctrl)
			})
		})
	})
}

func titleBar(ctrl *app.Controller) {
	c := ui.Current()
	st := ctrl.State
	tbReader := c.TitleBar()

	ui.Row().Style(
		s.Direction(s.Horizontal),
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.BorderWidth(0, 0, 1, 0),
		s.BorderColor(s.Palette.Border),
		s.NoShrink(true),
		s.Dynamic(func() s.Attr {
			tb := tbReader.Get()
			h := max(44, tb.Height)
			pl := max(12, tb.Left+8)
			pr := max(12, tb.Right+10)
			return s.Of(s.Height(h), s.Padding(0, pr, 0, pl))
		}),
	).Children(func() {
		ui.ButtonBase().
			Label("切换历史侧栏").
			Tooltip("历史会话与全文搜索 (Ctrl+B)").
			Style(iconBtnStyle).
			OnClick(func() { st.SidebarOpen.Update(func(v bool) bool { return !v }) }).
			Children(func() { ui.Text("☰") })

		ui.EditableText(st.SessionTitle).
			Label("会话标题").
			Style(s.FontSize(14), s.FontWeight(s.Semibold), s.MaxWidth(240), s.NoWrap(true))

		ui.Spacer().DragWindow().Style(s.Height(s.Fill), s.MinWidth(16))

		// Speaker filter pills
		ui.Row().Style(filterGroupStyle).Children(func() {
			speakerFilterPill(ctrl, "全部", domain.FilterAll)
			speakerFilterPill(ctrl, "对方", domain.FilterOther)
			speakerFilterPill(ctrl, "我", domain.FilterMe)
		})

		// Display mode toggle (双语 / 原文 / 译文)
		ui.ButtonBase().
			Label("切换显示模式").
			Tooltip("切换双语 / 原文 / 译文").
			Style(ghostBtnStyle).
			OnClick(ctrl.CycleDisplayMode).
			Children(func() {
				ui.Text(func() string { return st.DisplayMode.Get().Label() }).Style(s.NoWrap(true))
			})

		// Export menu
		ui.PopoverMenuButton("导出", func(m *ui.Menu) {
			empty := len(st.Segments.Get()) == 0
			m.Item("复制全文 (Markdown)").Disabled(empty).OnClick(ctrl.CopyFullTranscript)
			m.Separator()
			m.Item("导出 Markdown (.md)").Disabled(empty).OnClick(func() { ctrl.ExportSession(export.FormatMarkdown) })
			m.Item("导出纯文本 (.txt)").Disabled(empty).OnClick(func() { ctrl.ExportSession(export.FormatText) })
			m.Item("导出字幕文件 (.srt)").Disabled(empty).OnClick(func() { ctrl.ExportSession(export.FormatSRT) })
			m.Item("导出结构化 JSON (.json)").Disabled(empty).OnClick(func() { ctrl.ExportSession(export.FormatJSON) })
		}).
			Label("导出").
			Tooltip("复制全文或导出为 Markdown / TXT / SRT / JSON").
			Style(s.BorderWidth(0), s.Background(s.Transparent), ghostBtnStyle)

		// Always-on-top toggle
		ui.ButtonBase().
			Label("置顶").
			Tooltip("窗口置顶 (Ctrl+T)").
			Style(
				ghostBtnStyle,
				s.Dynamic(func() s.Attr {
					if st.Pinned.Get() {
						return s.Of(s.Background(MeTint), s.TextColor(MeAccent))
					}
					return s.Attr{}
				}),
			).
			OnClick(ctrl.TogglePinned).
			Children(func() { ui.Text("置顶") })

		// Compact floating caption mode toggle
		ui.ButtonBase().
			Label("悬浮字幕").
			Tooltip("切换悬浮字幕模式 (Ctrl+M)").
			Style(ghostBtnStyle).
			OnClick(ctrl.ToggleCompactMode).
			Children(func() { ui.Text("悬浮").Style(s.NoWrap(true)) })

		// New session
		ui.ButtonBase().
			Label("新建").
			Tooltip("开启新会话 (Ctrl+N)").
			Disabled(func() bool { return st.Recording.Get() || st.Starting.Get() }).
			Style(ghostBtnStyle).
			OnClick(ctrl.NewSession).
			Children(func() { ui.Text("新建") })

		// Settings button
		ui.ButtonBase().
			Label("设置").
			Tooltip("设置 (Ctrl+,)").
			Style(ghostBtnStyle).
			OnClick(func() {
				ctrl.SyncSettingsSignals()
				go ctrl.LoadSecretsAsync()
				st.SettingsOpen.Set(true)
			}).
			Children(func() { ui.Text("设置") })
	})
}

func speakerFilterPill(ctrl *app.Controller, label string, filter domain.SpeakerFilter) {
	st := ctrl.State
	ui.ButtonBase().
		Label(label).
		Style(
			filterPillBase,
			s.Dynamic(func() s.Attr {
				if st.SpeakerFilter.Get() == filter {
					return s.Of(s.Background(s.Palette.Accent), s.TextColor(s.Palette.AccentText))
				}
				return s.TextColor(s.Palette.TextMuted)
			}),
		).
		OnClick(func() { ctrl.SetSpeakerFilter(filter) }).
		Children(func() { ui.Text(label).Style(s.NoWrap(true)) })
}
