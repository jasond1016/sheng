package ui

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"sheng/internal/app"
	"sheng/internal/domain"
)

// CompactView renders the slim floating AlwaysOnTop companion caption overlay.
func CompactView(ctrl *app.Controller) {
	c := ui.Current()
	st := ctrl.State
	tbReader := c.TitleBar()

	recentSegments := ui.NewMemoFunc(func() []*app.SegmentItem {
		all := st.Segments.Get()
		f := st.SpeakerFilter.Get()
		filtered := make([]*app.SegmentItem, 0, len(all))
		for _, item := range all {
			if f == domain.FilterMe && item.Speaker != domain.SpeakerMe {
				continue
			}
			if f == domain.FilterOther && item.Speaker != domain.SpeakerOther {
				continue
			}
			filtered = append(filtered, item)
		}
		const maxVisible = 2
		if len(filtered) > maxVisible {
			filtered = filtered[len(filtered)-maxVisible:]
		}
		out := make([]*app.SegmentItem, len(filtered))
		copy(out, filtered)
		return out
	}, app.SameSegmentIDs)

	hasAnyCaption := ui.NewMemo(func() bool {
		return len(recentSegments.Get()) > 0 || st.InterimMe.Get() != "" || st.InterimOther.Get() != ""
	})

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Overflow(s.Clip)).Children(func() {
		// Compact draggable top strip
		ui.Row().Style(
			s.Direction(s.Horizontal),
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.BorderWidth(0, 0, 1, 0),
			s.BorderColor(s.Palette.Border),
			s.NoShrink(true),
			s.Dynamic(func() s.Attr {
				tb := tbReader.Get()
				h := max(36, tb.Height)
				pl := max(10, tb.Left+6)
				pr := max(10, tb.Right+8)
				return s.Of(s.Height(h), s.Padding(0, pr, 0, pl))
			}),
		).Children(func() {
			ui.Button(func() string {
				if st.Starting.Get() {
					return "启动中..."
				}
				if st.Recording.Get() {
					return fmt.Sprintf("■ %s", formatDuration(st.Elapsed.Get()))
				}
				return "● 开始"
			}).
				Label(func() string {
					if st.Recording.Get() {
						return "停止转录"
					}
					return "开始转录"
				}).
				Disabled(st.Starting).
				Style(
					s.Padding(3, 10),
					s.Radius(10),
					s.BorderWidth(0),
					s.FontSize(11.5),
					s.FontWeight(s.Semibold),
					s.NoWrap(true),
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

			ui.ButtonBase().
				Label("切换显示模式").
				Tooltip("切换双语 / 原文 / 译文").
				Style(compactBarBtnStyle).
				OnClick(ctrl.CycleDisplayMode).
				Children(func() {
					ui.Text(func() string { return st.DisplayMode.Get().Label() }).Style(s.NoWrap(true))
				})

			ui.Spacer().DragWindow().Style(s.Height(s.Fill), s.MinWidth(16))

			ui.ButtonBase().
				Label("退出悬浮模式").
				Tooltip("返回完整窗口 (Ctrl+M)").
				Style(compactBarBtnStyle).
				OnClick(func() { ctrl.SetCompactMode(false) }).
				Children(func() {
					ui.Text("展开").Style(s.NoWrap(true))
				})
		})

		// Live floating caption canvas
		ui.Column().Style(compactCaptionWrapStyle).Children(func() {
			ui.Show(func() bool { return !hasAnyCaption.Get() }, func() {
				ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					ui.Text(func() string {
						if st.Recording.Get() {
							return "正在聆听麦克风与系统音频..."
						}
						return "点击「开始」或按 Space 开启悬浮实时字幕"
					}).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted), s.MaxLines(1), s.Ellipsis("end"))
				})
			}, func() {
				ui.Dynamic(func() {
					for _, it := range recentSegments.Get() {
						compactSegmentLine(ctrl, it)
					}
				})

				ui.Show(func() bool { return st.InterimOther.Get() != "" }, func() {
					compactInterimLine(ctrl, domain.SpeakerOther, st.InterimOther, st.InterimOtherTrans, OtherAccent)
				})
				ui.Show(func() bool { return st.InterimMe.Get() != "" }, func() {
					compactInterimLine(ctrl, domain.SpeakerMe, st.InterimMe, st.InterimMeTrans, MeAccent)
				})
			})
		})

		// Slim waveform & status footer
		ui.Row().Style(compactFooterStyle).Children(func() {
			compactChannelPill(ctrl, domain.SpeakerMe, "麦克风通道", MeAccent)
			ChannelWaveformCompact(st, domain.SpeakerMe)

			ui.Box().Style(s.Width(1), s.Height(14), s.Background(s.Palette.Border))

			compactChannelPill(ctrl, domain.SpeakerOther, "系统音频通道", OtherAccent)
			ChannelWaveformCompact(st, domain.SpeakerOther)

			ui.Spacer()

			ui.Box().Style(
				s.Width(6),
				s.Height(6),
				s.Radius(3),
				s.NoShrink(true),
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
			ui.Text(st.EngineName).Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.NoWrap(true), s.Ellipsis("end"))
		})
	})
}

func compactSegmentLine(ctrl *app.Controller, item *app.SegmentItem) {
	st := ctrl.State
	isMe := item.Speaker == domain.SpeakerMe
	accent := OtherAccent
	badgeBg := OtherTint
	if isMe {
		accent = MeAccent
		badgeBg = MeTint
	}

	ui.Row().Key(item.ID).Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Align(s.Stretch), s.Gap(8)).Children(func() {
		ui.Box().Style(s.Width(3), s.MinHeight(16), s.Radius(2), s.Background(accent), s.NoShrink(true))
		ui.Text(item.Speaker.Label()).Style(
			s.FontSize(10.5),
			s.FontWeight(s.Semibold),
			s.TextColor(accent),
			s.Padding(1, 6),
			s.Radius(99),
			s.Background(badgeBg),
			s.NoShrink(true),
			s.AlignSelf(s.Start),
			s.MarginTop(2),
		)
		ui.Column().Style(s.Grow(1), s.Gap(1), s.Overflow(s.Clip)).Children(func() {
			ui.Show(func() bool {
				return st.DisplayMode.Get() != domain.DisplayTranslation || item.Translation.Get() == ""
			}, func() {
				ui.Text(item.Text).Style(s.FontSize(13.5), s.LineHeight(1.35), s.TextColor(s.Palette.Text), s.MaxLines(2), s.Ellipsis("end"))
			})
			ui.Show(func() bool {
				return st.DisplayMode.Get() != domain.DisplayOriginal && item.Translation.Get() != ""
			}, func() {
				ui.Text(item.Translation).Style(s.FontSize(12), s.LineHeight(1.35), s.TextColor(s.Palette.TextMuted), s.MaxLines(2), s.Ellipsis("end"))
			})
			ui.Show(func() bool {
				return st.DisplayMode.Get() != domain.DisplayOriginal && item.Translating.Get()
			}, func() {
				ui.Text("翻译中...").Style(s.FontSize(11), s.TextColor(s.Palette.TextMuted), s.Italic(true))
			})
		})
	})
}

func compactInterimLine(ctrl *app.Controller, speaker domain.Speaker, textSig, transSig *ui.Signal[string], accent s.Color) {
	st := ctrl.State
	ui.Column().Style(s.Width(s.Fill), s.Gap(1), s.Overflow(s.Clip)).Children(func() {
		ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Box().Style(s.Width(6), s.Height(6), s.Radius(3), s.Background(accent), s.NoShrink(true))
			ui.Text(func() string {
				return speaker.Label() + "：" + textSig.Get()
			}).Style(s.FontSize(12.5), s.TextColor(s.Palette.TextMuted), s.Italic(true), s.MaxLines(1), s.Ellipsis("end"), s.Grow(1))
		})
		ui.Show(func() bool {
			return st.DisplayMode.Get() != domain.DisplayOriginal && transSig.Get() != ""
		}, func() {
			ui.Text(transSig).Style(s.FontSize(11.5), s.TextColor(s.Palette.TextMuted), s.PaddingLeft(12), s.MaxLines(1), s.Ellipsis("end"))
		})
	})
}

func compactChannelPill(ctrl *app.Controller, speaker domain.Speaker, label string, accent s.Color) {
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
		Label(label).
		Style(
			s.Direction(s.Horizontal),
			s.Align(s.Center),
			s.Gap(4),
			s.Padding(2, 6),
			s.Radius(8),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(s.Palette.SurfaceHover)),
		).
		OnClick(func() { ctrl.ToggleChannel(speaker) }).
		Children(func() {
			ui.Box().Style(
				s.Width(6),
				s.Height(6),
				s.Radius(3),
				s.Dynamic(func() s.Attr {
					if !enabledSig.Get() || mutedSig.Get() {
						return s.Background(s.Palette.BorderStrong)
					}
					if metricsSig.Get().Speaking || st.Recording.Get() {
						return s.Background(accent)
					}
					return s.Background(s.Palette.TextMuted)
				}),
			)
			ui.Text(speaker.Label()).Style(
				s.FontSize(11.5),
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
