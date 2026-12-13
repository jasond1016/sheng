package ui

import (
	mygoaudio "github.com/egoist/mygo/audio"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"sheng/internal/app"
	"sheng/internal/audio"
	"sheng/internal/domain"
)

// ChannelWaveform renders a compact, GPU-drawn rolling audio waveform for one speaker track.
func ChannelWaveform(st *app.AppState, speaker domain.Speaker) {
	channelWaveformSized(st, speaker, 104, 26, 26)
}

// ChannelWaveformCompact renders an extra-slim GPU-drawn rolling waveform for floating caption mode.
func ChannelWaveformCompact(st *app.AppState, speaker domain.Speaker) {
	channelWaveformSized(st, speaker, 64, 18, 16)
}

func channelWaveformSized(st *app.AppState, speaker domain.Speaker, width, height float32, bars int) {
	isMe := speaker == domain.SpeakerMe
	enabledSig := st.SysEnabled
	mutedSig := st.SysMuted
	metricsSig := st.SysMetrics
	baseColor := OtherAccent
	if isMe {
		enabledSig = st.MicEnabled
		mutedSig = st.MicMuted
		metricsSig = st.MicMetrics
		baseColor = MeAccent
	}

	var el ui.Element
	buf := make([]mygoaudio.Peak, 0, audio.WaveformBins)

	ui.Box().Ref(&el).
		Style(s.Width(width), s.Height(height), s.Radius(6), s.Padding(2, 4)).
		Draw(func(p *ui.Painter, bounds ui.Rect) {
			recording := st.Recording.Peek()
			enabled := enabledSig.Peek()
			muted := mutedSig.Peek()
			metrics := metricsSig.Peek()
			buf = st.CopyPeaks(speaker, buf)

			innerW := bounds.W - 4
			if innerW <= 0 || bounds.H <= 0 {
				return
			}
			step := innerW / float32(bars)
			barW := max(1.5, step*0.56)
			midY := bounds.Y + bounds.H/2

			if !enabled || muted || !recording || len(buf) == 0 {
				alpha := float32(0.24)
				if !enabled || muted {
					alpha = 0.12
				}
				idleCol := s.RGBA(128, 134, 148, alpha)
				for i := range bars {
					x := bounds.X + 2 + float32(i)*step + (step-barW)/2
					p.Fill(ui.Rect{X: x, Y: midY - 1, W: barW, H: 2}, idleCol, 1)
				}
				return
			}

			col := baseColor
			if !metrics.Speaking {
				if isMe {
					col = s.RGBA(79, 70, 229, 0.45)
				} else {
					col = s.RGBA(13, 148, 136, 0.45)
				}
			}

			usableH := max(4, bounds.H-4)
			for i := range bars {
				start := i * len(buf) / bars
				end := max(start+1, (i+1)*len(buf)/bars)
				if end > len(buf) {
					end = len(buf)
				}
				var amp float32
				for j := start; j < end; j++ {
					pk := buf[j]
					a := max(pk.Max, -pk.Min)
					if a > amp {
						amp = a
					}
				}
				if amp > 1 {
					amp = 1
				}
				h := max(2.5, amp*usableH)
				barCol := col
				if metrics.Clipped && amp > 0.9 {
					barCol = LiveRed
				}
				x := bounds.X + 2 + float32(i)*step + (step-barW)/2
				p.Fill(ui.Rect{X: x, Y: midY - h/2, W: barW, H: h}, barCol, 1.5)
			}
		})

	ui.Effect(func() {
		st.WaveTick.Get()
		st.Recording.Get()
		enabledSig.Get()
		mutedSig.Get()
		metricsSig.Get()
		el.Repaint()
	})
}
