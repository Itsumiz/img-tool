// Package engine is the exact imghost compression engine, shared by the
// desktop app: area-averaging downscale + JPEG/PNG re-encode, stdlib only.
package engine

import (
	"fmt"
	"image"
	"image/color"
	"math"
)

const MaxPixels = 40_000_000

type Result struct {
	Bytes  []byte
	Ext    string // jpg | png | webp | bmp | gif | avif
	W, H   int
	Format string // source format: jpeg | png | gif | webp | bmp | avif
	OrigW  int
	OrigH  int
	Scale  float64 // effective upscale factor (1 = none)
}

// Shrink decodes raw (png/jpeg/gif/webp/bmp/avif), downscales to maxW
// (0 = original), and re-encodes. wantFmt: auto|jpg|png|webp|bmp|gif|avif
// (auto keeps PNG only with alpha, else jpg).
// Never returns something bigger than the input when no resize happened.
func Shrink(raw []byte, maxW, quality int, wantFmt string) (*Result, error) {
	return ShrinkScale(raw, maxW, quality, wantFmt, 1)
}

// ShrinkScale is Shrink plus optional upscale: scale 2 or 4 Lanczos-3
// upscales (mild unsharp after), ignoring maxW, output capped at
// MaxUpscalePixels (effective factor in Result.Scale).
func ShrinkScale(raw []byte, maxW, quality int, wantFmt string, scale int) (*Result, error) {
	cfg, format, err := DecodeConfigImage(raw)
	if err != nil {
		return nil, err
	}
	if int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
		return nil, fmt.Errorf("image dimensions too large")
	}
	img, format, err := DecodeImage(raw)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	effective := 1.0
	if scale > 1 {
		dw, dh, eff := UpscaleDims(w, h, scale, MaxUpscalePixels)
		effective = eff
		if dw != w || dh != h {
			img = Sharpen(ResizeLanczos(img, dw, dh), 0.35)
			w, h = dw, dh
		}
	} else if maxW > 0 && w > maxW {
		nh := int(math.Round(float64(h) * float64(maxW) / float64(w)))
		if nh < 1 {
			nh = 1
		}
		img = ResizeArea(img, maxW, nh)
		w, h = maxW, nh
	}
	outFmt := wantFmt
	if outFmt == "" || outFmt == "auto" {
		outFmt = "jpg"
		if HasAlpha(img) {
			outFmt = "png"
		}
	}
	out, ext, err := EncodeImage(img, outFmt, quality)
	if err != nil {
		return nil, err
	}
	// never make it bigger: keep original if shrink lost and no resize happened
	if scale <= 1 && len(out) >= len(raw) && w == cfg.Width &&
		(wantFmt == "" || wantFmt == "auto") && (format == "jpeg" || format == "png") {
		out, ext = raw, ExtOf(format)
	}
	return &Result{Bytes: out, Ext: ext, W: w, H: h, Format: format, OrigW: cfg.Width, OrigH: cfg.Height, Scale: effective}, nil
}

func ExtOf(format string) string {
	if format == "jpeg" {
		return "jpg"
	}
	return format
}

func HasAlpha(img image.Image) bool {
	switch img.(type) {
	case *image.NRGBA, *image.RGBA, *image.NRGBA64, *image.RGBA64, *image.Alpha, *image.Alpha16:
	default:
		return false
	}
	b := img.Bounds()
	step := 1
	if b.Dx()*b.Dy() > 4_000_000 {
		step = 4
	}
	for y := b.Min.Y; y < b.Max.Y; y += step {
		for x := b.Min.X; x < b.Max.X; x += step {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0xffff {
				return true
			}
		}
	}
	return false
}

// ResizeArea: area-averaging downscale (good quality, no deps).
func ResizeArea(src image.Image, dw, dh int) image.Image {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	xRatio := float64(sw) / float64(dw)
	yRatio := float64(sh) / float64(dh)
	for dy := 0; dy < dh; dy++ {
		y0 := float64(dy) * yRatio
		y1 := y0 + yRatio
		for dx := 0; dx < dw; dx++ {
			x0 := float64(dx) * xRatio
			x1 := x0 + xRatio
			var r, g, bl, a, wsum float64
			for sy := int(y0); sy < int(math.Ceil(y1)) && sy < sh; sy++ {
				wy := math.Min(y1, float64(sy+1)) - math.Max(y0, float64(sy))
				if wy <= 0 {
					continue
				}
				for sx := int(x0); sx < int(math.Ceil(x1)) && sx < sw; sx++ {
					wx := math.Min(x1, float64(sx+1)) - math.Max(x0, float64(sx))
					if wx <= 0 {
						continue
					}
					wt := wx * wy
					cr, cg, cb, ca := src.At(sb.Min.X+sx, sb.Min.Y+sy).RGBA()
					r += float64(cr) * wt
					g += float64(cg) * wt
					bl += float64(cb) * wt
					a += float64(ca) * wt
					wsum += wt
				}
			}
			dst.SetRGBA(dx, dy, color.RGBA{
				uint8(r / wsum / 257), uint8(g / wsum / 257),
				uint8(bl / wsum / 257), uint8(a / wsum / 257),
			})
		}
	}
	return dst
}

func Human(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func SavedPct(orig, size int64) int {
	if orig <= 0 {
		return 0
	}
	return int(math.Round((1 - float64(size)/float64(orig)) * 100))
}
