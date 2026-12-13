package ui

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"sheng/internal/app"
	"sheng/internal/domain"
)

// FloatingDock renders the centered bottom control capsule containing the start/stop button,
// dual-channel toggle & waveforms, upward device pickers, and ASR engine status pill.
func FloatingDock(ctrl *app.Controller) {
	st := ctrl.State
	micPopOpen := ui.NewSignal(false)
	sysPopOpen := ui.NewSignal(false)

	ui.Column().Style(dockOuterStyle).Children(func() {
		ui.Row().Style(dockCapsuleStyle).Children(func() {
			// Primary Start/Stop capsule button
			ui.Button(func() string {
				if st.Starting.Get() {
					return "启动中..."
				}
				if st.Recording.Get() {
					return fmt.Sprintf("■ 停止  %s", formatDuration(st.Elapsed.Get()))
				}
				return "● 开始转录"
			}).
				Key("toggle-record").
				Label(func() string {
					if st.Recording.Get() {
						return "停止转录"
					}
					return "开始转录"
				}).
				Disabled(st.Starting).
				Style(
					s.Padding(7, 15),
					s.Radius(14),
					s.BorderWidth(0),
					s.FontWeight(s.Semibold),
					s.FontSize(13),
					s.Dynamic(func() s.Attr {
						if st.Recording.Get() {
							return s.Of(
								s.Background(LiveRed),
								s.TextColor(s.Hex("#FFFFFF")),
								s.Hover(s.Background(LiveRedHover)),
							)
						}
						return s.Of(
							s.Background(s.Palette.Accent),
							s.TextColor(s.Palette.AccentText),
							s.Hover(s.Background(s.Palette.AccentHover)),
							s.Pressed(s.Background(s.Palette.AccentPressed)),
						)
					}),
				).
				OnClick(ctrl.ToggleRecording)

			ui.Box().Style(dockDividerStyle)

			// Mic ("我") channel control + waveform + device picker
			channelToggleChip(ctrl, domain.SpeakerMe, "麦克风通道", MeAccent)
			ChannelWaveform(st, domain.SpeakerMe)
			var micAnchor ui.Element
			micAnchor = ui.Button("▾").
				Label("选择麦克风设备").
				Tooltip("选择麦克风设备").
				Style(pickerBtnStyle).
				OnClick(func() { micPopOpen.Set(!micPopOpen.Peek()) })
			ui.Popover(micAnchor, micPopOpen, func(panel ui.Element) {
				devicePopover(ctrl, panel, false, micPopOpen)
			}, ui.Placement{Side: ui.SideTop, Align: s.Center, Offset: 10})

			ui.Box().Style(dockDividerStyle)

			// System ("对方") channel control + waveform + device picker
			channelToggleChip(ctrl, domain.SpeakerOther, "系统音频通道", OtherAccent)
			ChannelWaveform(st, domain.SpeakerOther)
			var sysAnchor ui.Element
			sysAnchor = ui.Button("▾").
				Label("选择系统音频设备").
				Tooltip("选择系统音频设备").
				Style(pickerBtnStyle).
				OnClick(func() { sysPopOpen.Set(!sysPopOpen.Peek()) })
			ui.Popover(sysAnchor, sysPopOpen, func(panel ui.Element) {
				devicePopover(ctrl, panel, true, sysPopOpen)
			}, ui.Placement{Side: ui.SideTop, Align: s.Center, Offset: 10})

			ui.Box().Style(dockDividerStyle)

			// Engine status pill
			ui.ButtonBase().
				Label("ASR 引擎设置").
				Tooltip("配置语音识别与翻译服务").
				Style(
					s.Padding(5, 9),
					s.Radius(11),
					s.Gap(6),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(s.Palette.SurfaceHover)),
				).
				OnClick(func() {
					ctrl.SyncSettingsSignals()
					go ctrl.LoadSecretsAsync()
					st.SettingsOpen.Set(true)
				}).
				Children(func() {
					ui.Box().Style(
						s.Width(7),
						s.Height(7),
						s.Radius(4),
						s.Dynamic(func() s.Attr {
							switch st.ConnState.Get() {
							case domain.ConnConnected:
								return s.Background(s.Palette.Success)
							case domain.ConnConnecting, domain.ConnReconnecting:
								return s.Background(s.Palette.Warning)
							case domain.ConnError:
								return s.Background(s.Palette.Danger)
							default:
								return s.Background(s.Palette.TextMuted)
							}
						}),
					)
					ui.Text(st.EngineName).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.NoWrap(true))
				})
		})
	})
}

func channelToggleChip(ctrl *app.Controller, speaker domain.Speaker, accessibleLabel string, accent s.Color) {
	st := ctrl.State
	enabledSig := st.SysEnabled
	mutedSig := st.SysMuted
	metricsSig := st.SysMetrics
	if speaker == domain.SpeakerMe {
		enabledSig = st.MicEnabled
		mutedSig = st.MicMuted
		metricsSig = st.MicMetrics
	}

	ui.ButtonBase().
		Label(accessibleLabel).
		Tooltip(func() string {
			if st.Recording.Get() {
				if mutedSig.Get() {
					return "点击取消静音"
				}
				return "点击静音此通道"
			}
			if enabledSig.Get() {
				return "点击关闭此声源"
			}
			return "点击启用此声源"
		}).
		Style(channelChipStyle).
		OnClick(func() { ctrl.ToggleChannel(speaker) }).
		Children(func() {
			ui.Box().Style(
				s.Width(7),
				s.Height(7),
				s.Radius(4),
				s.Dynamic(func() s.Attr {
					if !enabledSig.Get() || mutedSig.Get() {
						return s.Background(s.Palette.BorderStrong)
					}
					if metricsSig.Get().Speaking {
						return s.Background(accent)
					}
					if st.Recording.Get() {
						return s.Background(accent)
					}
					return s.Background(s.Palette.TextMuted)
				}),
			)
			ui.Text(speaker.Label()).Style(
				s.FontSize(12.5),
				s.FontWeight(s.Medium),
				s.NoWrap(true),
				s.Dynamic(func() s.Attr {
					if !enabledSig.Get() || mutedSig.Get() {
						return s.TextColor(s.Palette.TextMuted)
					}
					return s.TextColor(s.Palette.Text)
				}),
			)
		})
}

func devicePopover(ctrl *app.Controller, panel ui.Element, systemAudio bool, open *ui.Signal[bool]) {
	st := ctrl.State
	panel.Style(popoverMenuStyle)

	selectedSig := st.MicDeviceID
	defaultLabel := "系统默认麦克风"
	header := "麦克风输入设备"
	if systemAudio {
		selectedSig = st.SysDeviceID
		defaultLabel = "系统默认音频输出 (Loopback)"
		header = "系统音频输出设备"
	}

	ui.Text(header).Style(s.FontSize(11.5), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted), s.Padding(4, 10))

	ui.Dynamic(func() {
		currentID := selectedSig.Get()
		speaker := domain.SpeakerMe
		if systemAudio {
			speaker = domain.SpeakerOther
		}

		deviceChoiceRow(defaultLabel, currentID == "", func() {
			ctrl.SelectDevice(speaker, "")
			open.Set(false)
		})

		devs := st.Devices.Get()
		count := 0
		for _, dev := range devs {
			if dev.IsSystem != systemAudio {
				continue
			}
			count++
			d := dev
			name := d.Name
			if d.IsDefault {
				name += " · 默认"
			}
			deviceChoiceRow(name, currentID == d.ID, func() {
				ctrl.SelectDevice(speaker, d.ID)
				open.Set(false)
			})
		}
		if count == 0 {
			ui.Text("未检测到额外硬件设备").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.Padding(6, 10))
		}
	})

	ui.Divider()
	ui.Row().Style(popoverItemStyle).Role(ui.RoleMenuItem).Label("刷新设备列表").
		OnClick(func() {
			go ctrl.RefreshDevices()
		}).
		Children(func() {
			ui.Text("刷新设备列表").Style(s.FontSize(12.5), s.TextColor(s.Palette.Accent))
		})
}

func deviceChoiceRow(label string, active bool, onClick func()) {
	ui.Row().
		Style(popoverItemStyle, s.When(active, s.Background(s.Palette.SurfaceHover))).
		Role(ui.RoleMenuItem).
		Label(label).
		OnClick(onClick).
		Children(func() {
			ui.Text(label).Style(s.FontSize(12.5), s.Ellipsis("end"), s.MaxLines(1), s.Grow(1))
			if active {
				ui.Text("✓").Style(s.FontSize(12), s.TextColor(s.Palette.Accent), s.NoShrink(true))
			}
		})
}
