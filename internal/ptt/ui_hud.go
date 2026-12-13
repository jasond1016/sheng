package ptt

import (
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	hudRootStyle = s.Of(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Background(s.Transparent),
		s.Padding(4, 8),
	)

	hudPillStyle = s.Of(
		s.Direction(s.Horizontal),
		s.Radius(22),
		s.Padding(8, 16),
		s.Gap(10),
		s.Align(s.Center),
		s.Background(s.RGBA(20, 22, 28, 0.94)),
		s.BorderWidth(1),
		s.BorderColor(s.RGBA(255, 255, 255, 0.14)),
	)

	hudLabelStyle = s.Of(
		s.FontSize(13),
		s.FontWeight(s.Semibold),
		s.TextColor(s.Hex("#F8FAFC")),
		s.NoWrap(true),
		s.MaxLines(1),
		s.Ellipsis("end"),
		s.MaxWidth(230),
	)

	hudEscHintStyle = s.Of(
		s.FontSize(11),
		s.TextColor(s.RGBA(248, 250, 252, 0.56)),
		s.NoWrap(true),
		s.NoShrink(true),
	)
)

// HUDView renders the floating, non-focusable bottom-center PTT status capsule.
func HUDView(st *HUDState) {
	ui.Current().Root().Style(s.Background(s.Transparent))
	ui.Row().Style(hudRootStyle).Children(func() {
		ui.Row().Style(hudPillStyle).Children(func() {
			ui.Box().Style(
				s.Width(10),
				s.Height(10),
				s.Radius(5),
				s.NoShrink(true),
				s.Dynamic(func() s.Attr {
					return s.Background(hudDotColor(st.Phase.Get(), st.Mode.Get()))
				}),
			)

			ui.Text(func() string {
				return hudPrimaryText(
					st.Phase.Get(),
					st.Mode.Get(),
					st.TargetLang.Get(),
					st.Elapsed.Get(),
					st.Message.Get(),
					st.PreviewText.Get(),
				)
			}).Style(hudLabelStyle)

			ui.Show(func() bool { return st.Phase.Get() == PhaseRecording }, func() {
				hudBarsCanvas(st)
				ui.Text("Esc 取消").Style(hudEscHintStyle)
			})
		})
	})
}

func hudBarsCanvas(st *HUDState) {
	var el ui.Element
	var bars [12]float32

	ui.Box().Ref(&el).
		Style(s.Width(58), s.Height(20), s.NoShrink(true)).
		Draw(func(p *ui.Painter, bounds ui.Rect) {
			st.CopyBars(&bars)

			innerW := bounds.W - 4
			if innerW <= 0 || bounds.H <= 0 {
				return
			}
			const count = 12
			step := innerW / count
			barW := max(2.0, step*0.56)
			midY := bounds.Y + bounds.H/2
			usableH := max(4.0, bounds.H-4)

			col := s.Hex("#F87171")
			if st.Mode.Peek() == ModeTranslate {
				col = s.Hex("#818CF8")
			}

			for i := range count {
				amp := bars[i]
				if amp < 0 {
					amp = 0
				} else if amp > 1 {
					amp = 1
				}
				h := max(3.0, amp*usableH)
				x := bounds.X + 2 + float32(i)*step + (step-barW)/2
				p.Fill(ui.Rect{X: x, Y: midY - h/2, W: barW, H: h}, col, 1.5)
			}
		})

	ui.Effect(func() {
		st.LevelTick.Get()
		st.Phase.Get()
		st.Mode.Get()
		el.Repaint()
	})
}

func hudDotColor(phase Phase, mode Mode) s.Color {
	switch phase {
	case PhaseRecording:
		if mode == ModeTranslate {
			return s.Hex("#6366F1")
		}
		return s.Hex("#EF4444")
	case PhaseTranscribing, PhaseTranslating, PhasePasting:
		return s.Hex("#F59E0B")
	case PhaseDone:
		return s.Hex("#22C55E")
	case PhaseError:
		return s.Hex("#F43F5E")
	default:
		return s.Hex("#94A3B8")
	}
}

func hudPrimaryText(phase Phase, mode Mode, targetLang string, elapsed time.Duration, message, preview string) string {
	switch phase {
	case PhaseRecording:
		if mode == ModeTranslate {
			return "翻译上屏 → " + shortTargetTag(targetLang) + " " + formatMMSS(elapsed)
		}
		return "原语听写 " + formatMMSS(elapsed)
	case PhaseTranscribing:
		return "正在识别..."
	case PhaseTranslating:
		return "正在翻译..."
	case PhasePasting:
		return "正在上屏..."
	case PhaseDone:
		if preview != "" && message != "" {
			return message + " · " + preview
		}
		if message != "" {
			return message
		}
		return "已完成"
	case PhaseCancelled:
		if message != "" {
			return message
		}
		return "已取消"
	case PhaseError:
		if message != "" {
			return message
		}
		return "操作失败"
	default:
		return "就绪"
	}
}

func shortTargetTag(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "zh-cn", "zh", "zh-hans":
		return "ZH"
	case "en", "en-us", "en-gb":
		return "EN"
	case "ja":
		return "JA"
	case "ko":
		return "KO"
	default:
		if code == "" {
			return "译"
		}
		return strings.ToUpper(code)
	}
}
