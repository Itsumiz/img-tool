package engine

import (
	"image"
	"image/color"
	"math"
	"runtime"
	"sync"
)

// MaxUpscalePixels caps upscaled output (matches imghost's 40MP input cap,
// so an upscaled file can always be hosted).
const MaxUpscalePixels = 40_000_000

// UpscaleDims returns output dims for scale (2 or 4), clamped so the
// output stays within maxPixels. effective is the real factor applied.
func UpscaleDims(w, h, scale, maxPixels int) (dw, dh int, effective float64) {
	if scale < 1 {
		scale = 1
	}
	dw, dh = w*scale, h*scale
	if int64(dw)*int64(dh) > int64(maxPixels) && w > 0 && h > 0 {
		f := math.Sqrt(float64(maxPixels) / float64(int64(w)*int64(h)))
		if f < 1 {
			f = 1
		}
		dw = int(float64(w) * f)
		dh = int(float64(h) * f)
	}
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}
	return dw, dh, float64(dw) / float64(w)
}

func lanczosKernel(x float64) float64 {
	if x == 0 {
		return 1
	}
	if x <= -3 || x >= 3 {
		return 0
	}
	px := math.Pi * x
	return 3 * math.Sin(px) * math.Sin(px/3) / (px * px)
}

type tapSet struct {
	start   int
	weights []float64
}

func makeTaps(srcN, dstN int) []tapSet {
	scale := float64(srcN) / float64(dstN)
	// widen kernel when downscaling so it anti-aliases
	ks := math.Max(1, scale)
	support := 3 * ks
	taps := make([]tapSet, dstN)
	for d := 0; d < dstN; d++ {
		center := (float64(d)+0.5)*scale - 0.5
		lo := int(math.Ceil(center - support))
		hi := int(math.Floor(center + support))
		var ws []float64
		var sum float64
		for s := lo; s <= hi; s++ {
			w := lanczosKernel((float64(s) - center) / ks)
			ws = append(ws, w)
			sum += w
		}
		if sum != 0 {
			for i := range ws {
				ws[i] /= sum
			}
		}
		taps[d] = tapSet{start: lo, weights: ws}
	}
	return taps
}

func clamp8(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(math.Round(v))
}

func parallelRows(n int, fn func(y int)) {
	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	if workers < 1 || n < 64 {
		for y := 0; y < n; y++ {
			fn(y)
		}
		return
	}
	var wg sync.WaitGroup
	jobs := make(chan int, workers*2)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for y := range jobs {
				fn(y)
			}
		}()
	}
	for y := 0; y < n; y++ {
		jobs <- y
	}
	close(jobs)
	wg.Wait()
}

// ResizeLanczos is a separable Lanczos-3 resample in non-premultiplied
// space (no dark halos around alpha edges). Used for 2x/4x upscale.
func ResizeLanczos(src image.Image, dw, dh int) image.Image {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	// normalize source to NRGBA once
	srcN := image.NewNRGBA(image.Rect(0, 0, sw, sh))
	parallelRows(sh, func(y int) {
		for x := 0; x < sw; x++ {
			srcN.SetNRGBA(x, y, color.NRGBAModel.Convert(src.At(sb.Min.X+x, sb.Min.Y+y)).(color.NRGBA))
		}
	})
	// horizontal pass: sw x sh -> dw x sh
	xt := makeTaps(sw, dw)
	tmp := image.NewNRGBA(image.Rect(0, 0, dw, sh))
	parallelRows(sh, func(y int) {
		row := srcN.Pix[y*srcN.Stride:]
		out := tmp.Pix[y*tmp.Stride:]
		for dx := 0; dx < dw; dx++ {
			t := xt[dx]
			var r, g, b, a float64
			for i, w := range t.weights {
				sx := t.start + i
				if sx < 0 {
					sx = 0
				} else if sx >= sw {
					sx = sw - 1
				}
				p := row[sx*4:]
				r += float64(p[0]) * w
				g += float64(p[1]) * w
				b += float64(p[2]) * w
				a += float64(p[3]) * w
			}
			o := out[dx*4:]
			o[0], o[1], o[2], o[3] = clamp8(r), clamp8(g), clamp8(b), clamp8(a)
		}
	})
	// vertical pass: dw x sh -> dw x dh
	yt := makeTaps(sh, dh)
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	parallelRows(dh, func(dy int) {
		t := yt[dy]
		out := dst.Pix[dy*dst.Stride:]
		for dx := 0; dx < dw; dx++ {
			var r, g, b, a float64
			for i, w := range t.weights {
				sy := t.start + i
				if sy < 0 {
					sy = 0
				} else if sy >= sh {
					sy = sh - 1
				}
				p := tmp.Pix[sy*tmp.Stride+dx*4:]
				r += float64(p[0]) * w
				g += float64(p[1]) * w
				b += float64(p[2]) * w
				a += float64(p[3]) * w
			}
			o := out[dx*4:]
			o[0], o[1], o[2], o[3] = clamp8(r), clamp8(g), clamp8(b), clamp8(a)
		}
	})
	return dst
}

// Sharpen applies a mild unsharp mask (amount ~0.35) to RGB; alpha kept.
// Takes the edge softness off a Lanczos upscale without ringing much.
func Sharpen(src image.Image, amount float64) image.Image {
	n, ok := src.(*image.NRGBA)
	if !ok {
		b := src.Bounds()
		n = image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				n.SetNRGBA(x, y, color.NRGBAModel.Convert(src.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA))
			}
		}
	}
	w, h := n.Bounds().Dx(), n.Bounds().Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	copy(dst.Pix, n.Pix)
	if w < 3 || h < 3 {
		return dst
	}
	parallelRows(h, func(y int) {
		yu, yd := y-1, y+1
		if yu < 0 {
			yu = 0
		}
		if yd >= h {
			yd = h - 1
		}
		for x := 0; x < w; x++ {
			xl, xr := x-1, x+1
			if xl < 0 {
				xl = 0
			}
			if xr >= w {
				xr = w - 1
			}
			// 3x3 gaussian blur (1 2 1 / 2 4 2 / 1 2 1) / 16
			for c := 0; c < 3; c++ {
				blur := (float64(n.Pix[yu*n.Stride+xl*4+c]) + 2*float64(n.Pix[yu*n.Stride+x*4+c]) + float64(n.Pix[yu*n.Stride+xr*4+c]) +
					2*float64(n.Pix[y*n.Stride+xl*4+c]) + 4*float64(n.Pix[y*n.Stride+x*4+c]) + 2*float64(n.Pix[y*n.Stride+xr*4+c]) +
					float64(n.Pix[yd*n.Stride+xl*4+c]) + 2*float64(n.Pix[yd*n.Stride+x*4+c]) + float64(n.Pix[yd*n.Stride+xr*4+c])) / 16
				orig := float64(n.Pix[y*n.Stride+x*4+c])
				dst.Pix[y*dst.Stride+x*4+c] = clamp8(orig + amount*(orig-blur))
			}
		}
	})
	return dst
}
