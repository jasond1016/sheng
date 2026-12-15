package ui

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"sheng/internal/app"
	"sheng/internal/domain"
)

// TranscriptStage renders the welcome empty state, in-session FindBar,
// virtualized auto-scrolling transcript list, scroll-to-bottom pill, and live interim bar.
func TranscriptStage(ctrl *app.Controller) {
	st := ctrl.State

	filtered := ui.NewMemoFunc(func() []*app.SegmentItem {
		all := st.Segments.Get()
		f := st.SpeakerFilter.Get()
		if f == domain.FilterAll {
			return all
		}
		out := make([]*app.SegmentItem, 0, len(all))
		for _, item := range all {
			if f == domain.FilterMe && item.Speaker == domain.SpeakerMe {
				out = append(out, item)
			} else if f == domain.FilterOther && item.Speaker == domain.SpeakerOther {
				out = append(out, item)
			}
		}
		return out
	}, app.SameSegmentIDs)

	findMatches := ui.NewMemoFunc(func() []int {
		if !st.FindOpen.Get() {
			return nil
		}
		q := strings.ToLower(strings.TrimSpace(st.FindQuery.Get()))
		if q == "" {
			return nil
		}
		rows := filtered.Get()
		var out []int
		for i, item := range rows {
			if strings.Contains(strings.ToLower(item.Text.Get()), q) ||
				strings.Contains(strings.ToLower(item.Translation.Get()), q) {
				out = append(out, i)
			}
		}
		return out
	}, slices.Equal)

	activeFindID := ui.NewMemo(func() string {
		if !st.FindOpen.Get() {
			return ""
		}
		matches := findMatches.Get()
		cur := st.FindCurrent.Get()
		rows := filtered.Get()
		if cur >= 0 && cur < len(matches) && matches[cur] < len(rows) {
			return rows[matches[cur]].ID
		}
		return ""
	})

	hasSessionData := ui.NewMemo(func() bool {
		return len(st.Segments.Get()) > 0 || st.InterimMe.Get() != "" || st.InterimOther.Get() != ""
	})

	ui.Column().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Overflow(s.Clip)).Children(func() {
		ui.Show(st.FindOpen, func() {
			ui.Row().Style(findBarWrapStyle).Children(func() {
				ui.FindBar(st.FindOpen, st.FindQuery, func() int { return len(findMatches.Get()) }, st.FindCurrent)
			})
		})

		ui.Show(func() bool { return !hasSessionData.Get() }, func() {
			emptyStage(ctrl)
		}, func() {
			ui.ZStack().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Overflow(s.Clip)).Children(func() {
				var list *ui.ListElement[*app.SegmentItem, string]
				list = ui.List(filtered, func(item *app.SegmentItem) string {
					return item.ID
				}, func(item *app.SegmentItem, _ ui.ListRow) {
					segmentRow(ctrl, item, activeFindID)
				}).
					EstimatedRowHeight(78).
					FollowEnd().
					FollowAnimation(ui.Smooth).
					Label("转录字幕列表").
					Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(8, 0))

				ui.Effect(func() {
					if !st.FindOpen.Get() {
						return
					}
					matches := findMatches.Get()
					cur := st.FindCurrent.Get()
					if cur >= 0 && cur < len(matches) {
						list.ScrollTo(matches[cur], s.Center, ui.Smooth)
					}
				})

				ui.Effect(func() {
					focusID := st.FocusSegmentID.Get()
					if focusID == "" {
						return
					}
					rows := filtered.Get()
					for i, item := range rows {
						if item.ID == focusID {
							list.ScrollTo(i, s.Center, ui.Smooth)
							return
						}
					}
				})

				ui.Show(func() bool { return len(filtered.Get()) == 0 }, func() {
					ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
						ui.Text("当前说话人筛选条件下暂无字幕").Style(mutedTextStyle)
					})
				})

				ui.Show(func() bool { return len(filtered.Get()) > 0 && !list.AtEnd() }, func() {
					ui.Button("回到底部 ↓").
						Style(scrollBottomBtnStyle).
						OnClick(list.ScrollToEnd)
				})
			})

			ui.Show(func() bool { return st.InterimOther.Get() != "" || st.InterimMe.Get() != "" }, func() {
				interimBar(ctrl)
			})
		})
	})
}

func emptyStage(ctrl *app.Controller) {
	st := ctrl.State
	ui.Column().Style(emptyWrapStyle).Children(func() {
		ui.Text("拾声 · Sheng Live").Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(MeAccent))
		ui.Text("专注实时转录").Style(emptyTitleStyle)
		ui.Text("点击下方「开始转录」或按 Space 键，同时采集麦克风（我）与系统音频（对方）").Style(emptyDescStyle)

		ui.Row().Style(s.Direction(s.Horizontal), s.Gap(8), s.Align(s.Center), s.PaddingTop(4)).Children(func() {
			ui.Row().Style(emptyChipStyle).Children(func() {
				ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(MeAccent))
				ui.Text(func() string {
					if st.MicEnabled.Get() {
						return "麦克风 · 我（已就绪）"
					}
					return "麦克风 · 已关闭"
				}).Style(s.TextColor(s.Palette.TextMuted))
			})
			ui.Row().Style(emptyChipStyle).Children(func() {
				ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(OtherAccent))
				ui.Text(func() string {
					if st.SysEnabled.Get() {
						return "系统音频 · 对方（已就绪）"
					}
					return "系统音频 · 已关闭"
				}).Style(s.TextColor(s.Palette.TextMuted))
			})
		})

		ui.Show(func() bool { return st.ASRProvider.Get() == string(domain.ASRProviderMock) }, func() {
			ui.Button("插入演示对话").
				Style(s.MarginTop(6)).
				OnClick(ctrl.InsertDemoDialogue)
		})
	})
}

func segmentRow(ctrl *app.Controller, item *app.SegmentItem, activeFindID *ui.Memo[string]) {
	c := ui.Current()
	st := ctrl.State
	isMe := item.Speaker == domain.SpeakerMe
	accent := OtherAccent
	badgeBg := OtherTint
	hoverBg := s.Palette.SurfaceHover
	if isMe {
		accent = MeAccent
		badgeBg = MeTint
		hoverBg = MeCardHover
	}

	ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Padding(3, 24)).Children(func() {
		ui.Row().Group().Style(
			segmentCardStyle,
			s.When(isMe, s.Background(MeCardBg), s.BorderColor(MeCardBorder)),
			s.Hover(s.Background(hoverBg)),
			s.Dynamic(func() s.Attr {
				if activeFindID.Get() == item.ID || st.FocusSegmentID.Get() == item.ID {
					return s.Of(
						s.Background(s.Palette.Selection),
						s.BorderColor(accent),
					)
				}
				return s.Attr{}
			}),
		).Children(func() {
			ui.Box().Style(s.Width(3), s.MinHeight(24), s.Radius(2), s.Background(accent), s.NoShrink(true))
			ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
				ui.Row().Style(s.Direction(s.Horizontal), s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Text(item.Speaker.Label()).Style(
						s.FontSize(11.5),
						s.FontWeight(s.Semibold),
						s.TextColor(accent),
						s.Padding(1, 7),
						s.Radius(99),
						s.Background(badgeBg),
					)
					ui.Text(formatMsOffset(item.StartMs)).Style(mutedMetaStyle)
					if item.Language != "" {
						ui.Text(strings.ToUpper(item.Language)).Style(langTagStyle)
					}
					if emo := emotionTagLabel(item.Emotion); emo != "" {
						ui.Text(emo).Style(langTagStyle)
					}
					ui.Spacer()
					ui.Button("重译").
						Label(fmt.Sprintf("重译第 %d 条", item.Seq)).
						Disabled(item.Translating).
						Style(copyBtnStyle).
						OnClick(func() {
							ctrl.RetranslateSegment(item.ID)
						})
					ui.Button("复制").
						Label(fmt.Sprintf("复制第 %d 条", item.Seq)).
						Style(copyBtnStyle).
						OnClick(func() {
							txt := item.Text.Peek()
							if tr := item.Translation.Peek(); tr != "" {
								txt += "\n" + tr
							}
							c.WriteClipboard(txt)
							c.Toast("已复制到剪贴板")
						})
				})

				ui.Show(func() bool {
					return st.DisplayMode.Get() != domain.DisplayTranslation || item.Translation.Get() == ""
				}, func() {
					ui.Text(item.Text).Style(originalTextStyle)
				})

				ui.Show(func() bool {
					return st.DisplayMode.Get() != domain.DisplayOriginal && item.Translation.Get() != ""
				}, func() {
					ui.Text(item.Translation).Style(translationTextStyle)
				})

				ui.Show(func() bool {
					return st.DisplayMode.Get() != domain.DisplayOriginal && item.Translating.Get()
				}, func() {
					ui.Text("翻译中...").Style(mutedMetaStyle, s.Italic(true))
				})

				ui.Show(func() bool {
					return st.DisplayMode.Get() != domain.DisplayOriginal && !item.Translating.Get() && item.TranslateErr.Get() != ""
				}, func() {
					ui.Text(item.TranslateErr).Style(s.FontSize(11.5), s.TextColor(s.Palette.Danger))
				})
			})
		})
	})
}

func emotionTagLabel(emotion string) string {
	switch strings.ToLower(strings.TrimSpace(emotion)) {
	case "", "neutral":
		return ""
	case "happy":
		return "开心"
	case "sad":
		return "低落"
	case "angry":
		return "激动"
	case "surprised":
		return "惊讶"
	case "fearful":
		return "紧张"
	case "disgusted":
		return "反感"
	default:
		return strings.ToUpper(emotion)
	}
}

func interimBar(ctrl *app.Controller) {
	st := ctrl.State
	ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Padding(4, 24, 4, 24), s.NoShrink(true)).Children(func() {
		ui.Column().Style(interimCardStyle).Children(func() {
			ui.Show(func() bool { return st.InterimOther.Get() != "" }, func() {
				ui.Column().Style(s.Gap(2)).Children(func() {
					ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Box().Style(s.Width(7), s.Height(7), s.Radius(4), s.Background(OtherAccent), s.NoShrink(true))
						ui.Text(func() string { return "对方：" + st.InterimOther.Get() }).
							Style(s.FontSize(13.5), s.TextColor(s.Palette.TextMuted), s.Italic(true))
					})
					ui.Show(func() bool {
						return st.DisplayMode.Get() != domain.DisplayOriginal && st.InterimOtherTrans.Get() != ""
					}, func() {
						ui.Text(st.InterimOtherTrans).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.PaddingLeft(15))
					})
				})
			})
			ui.Show(func() bool { return st.InterimMe.Get() != "" }, func() {
				ui.Column().Style(s.Gap(2)).Children(func() {
					ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Box().Style(s.Width(7), s.Height(7), s.Radius(4), s.Background(MeAccent), s.NoShrink(true))
						ui.Text(func() string { return "我：" + st.InterimMe.Get() }).
							Style(s.FontSize(13.5), s.TextColor(s.Palette.TextMuted), s.Italic(true))
					})
					ui.Show(func() bool {
						return st.DisplayMode.Get() != domain.DisplayOriginal && st.InterimMeTrans.Get() != ""
					}, func() {
						ui.Text(st.InterimMeTrans).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted), s.PaddingLeft(15))
					})
				})
			})
		})
	})
}
