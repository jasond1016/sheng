package trayicon

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
)

// Set holds pre-scaled PNG icons for system tray states and application windows.
type Set struct {
	Idle       []byte
	Recording  []byte
	Processing []byte
	Window     []byte
}

// BuildSet downscales srcPNG into Windows-friendly 32x32 tray icons (idle, recording with a red badge,
// and processing with an amber badge) plus a 64x64 window icon.
func BuildSet(srcPNG []byte) (Set, error) {
	src, err := png.Decode(bytes.NewReader(srcPNG))
	if err != nil {
		return Set{}, fmt.Errorf("decode app icon png: %w", err)
	}

	idleImg := resizeNRGBA(src, 32, 32)
	recImg := cloneNRGBA(idleImg)
	drawBadgeDot(recImg, color.NRGBA{R: 239, G: 68, B: 68, A: 255})
	procImg := cloneNRGBA(idleImg)
	drawBadgeDot(procImg, color.NRGBA{R: 245, G: 158, B: 11, A: 255})
	winImg := resizeNRGBA(src, 64, 64)

	var out Set
	if out.Idle, err = encodePNG(idleImg); err != nil {
		return Set{}, err
	}
	if out.Recording, err = encodePNG(recImg); err != nil {
		return Set{}, err
	}
	if out.Processing, err = encodePNG(procImg); err != nil {
		return Set{}, err
	}
	if out.Window, err = encodePNG(winImg); err != nil {
		return Set{}, err
	}
	return out, nil
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func cloneNRGBA(src *image.NRGBA) *image.NRGBA {
	dst := image.NewNRGBA(src.Rect)
	copy(dst.Pix, src.Pix)
	return dst
}

// resizeNRGBA area-averages src into a w x h NRGBA image (clean downscale for high-res icons).
func resizeNRGBA(src image.Image, w, h int) *image.NRGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	if sw <= 0 || sh <= 0 || w <= 0 || h <= 0 {
		return dst
	}

	for dy := range h {
		sy0 := sb.Min.Y + dy*sh/h
		sy1 := sb.Min.Y + (dy+1)*sh/h
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		if sy1 > sb.Max.Y {
			sy1 = sb.Max.Y
		}
		for dx := range w {
			sx0 := sb.Min.X + dx*sw/w
			sx1 := sb.Min.X + (dx+1)*sw/w
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			if sx1 > sb.Max.X {
				sx1 = sb.Max.X
			}
			var rSum, gSum, bSum, aSum uint64
			var count uint64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					r, g, b, a := src.At(sx, sy).RGBA()
					rSum += uint64(r)
					gSum += uint64(g)
					bSum += uint64(b)
					aSum += uint64(a)
					count++
				}
			}
			if count == 0 {
				continue
			}
			aAvg := aSum / count
			if aAvg == 0 {
				dst.SetNRGBA(dx, dy, color.NRGBA{})
				continue
			}
			// Convert premultiplied 16-bit averages back to non-premultiplied 8-bit NRGBA.
			r8 := uint8(min(255, (rSum/count)*255/aAvg))
			g8 := uint8(min(255, (gSum/count)*255/aAvg))
			b8 := uint8(min(255, (bSum/count)*255/aAvg))
			a8 := uint8(aAvg >> 8)
			dst.SetNRGBA(dx, dy, color.NRGBA{R: r8, G: g8, B: b8, A: a8})
		}
	}
	return dst
}

// drawBadgeDot blends a crisp anti-aliased status badge onto the bottom-right of a 32x32 icon.
func drawBadgeDot(img *image.NRGBA, dotColor color.NRGBA) {
	const (
		cx        = 24.0
		cy        = 24.0
		haloR     = 6.8
		dotR      = 5.4
		aaHalfWid = 0.6
	)
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			dist := math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy)
			if dist > haloR+aaHalfWid {
				continue
			}
			// Outer white ring for dark/light taskbar contrast.
			haloCov := clamp01((haloR + aaHalfWid - dist) / (2 * aaHalfWid))
			blendOver(img, x, y, color.NRGBA{R: 255, G: 255, B: 255, A: uint8(math.Round(haloCov * 255))})

			if dist <= dotR+aaHalfWid {
				dotCov := clamp01((dotR + aaHalfWid - dist) / (2 * aaHalfWid))
				c := dotColor
				c.A = uint8(math.Round(dotCov * float64(dotColor.A)))
				blendOver(img, x, y, c)
			}
		}
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func blendOver(img *image.NRGBA, x, y int, src color.NRGBA) {
	if src.A == 0 {
		return
	}
	dst := img.NRGBAAt(x, y)
	sa := float64(src.A) / 255.0
	da := float64(dst.A) / 255.0
	outA := sa + da*(1-sa)
	if outA <= 0 {
		img.SetNRGBA(x, y, color.NRGBA{})
		return
	}
	outR := (float64(src.R)*sa + float64(dst.R)*da*(1-sa)) / outA
	outG := (float64(src.G)*sa + float64(dst.G)*da*(1-sa)) / outA
	outB := (float64(src.B)*sa + float64(dst.B)*da*(1-sa)) / outA
	img.SetNRGBA(x, y, color.NRGBA{
		R: uint8(math.Round(outR)),
		G: uint8(math.Round(outG)),
		B: uint8(math.Round(outB)),
		A: uint8(math.Round(outA * 255)),
	})
}
