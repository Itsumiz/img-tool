package engine

import (
	"context"
	"fmt"
	"image"
	"math"
)

// Upscale presets by long edge. 2K = 2560, 4K = 3840.
var UpscalePresets = []struct {
	Name     string
	LongEdge int
}{
	{"1080p", 1920},
	{"2K", 2560},
	{"4K", 3840},
}

// PresetLongEdge maps "1080p"|"2k"|"4k" to a long edge, 0 if unknown.
func PresetLongEdge(name string) int {
	switch name {
	case "1080p", "1080":
		return 1920
	case "2k", "2K", "1440p":
		return 2560
	case "4k", "4K", "2160p":
		return 3840
	}
	return 0
}

// TargetDims returns dims scaled so the long edge hits targetLong.
// already=true when the source long edge is >= target (never downscale
// to a preset). Output is capped at MaxUpscalePixels.
func TargetDims(w, h, targetLong int) (dw, dh int, already bool) {
	long := w
	if h > long {
		long = h
	}
	if long >= targetLong || long <= 0 {
		return w, h, true
	}
	f := float64(targetLong) / float64(long)
	if int64(float64(w)*f)*int64(float64(h)*f) > MaxUpscalePixels {
		f = math.Sqrt(float64(MaxUpscalePixels) / float64(int64(w)*int64(h)))
	}
	dw = int(math.Round(float64(w) * f))
	dh = int(math.Round(float64(h) * f))
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}
	return dw, dh, false
}

// UpscaleToTarget upscales raw so its long edge reaches targetLong.
// ai=true uses Real-ESRGAN (ai2/ai4, whichever reaches, then a Lanczos
// settle to the exact target); ai=false is Lanczos+unsharp. If the
// source already meets the target it returns an error saying so —
// presets never downscale.
func UpscaleToTarget(ctx context.Context, raw []byte, targetLong int, ai bool, quality int, wantFmt string) (*Result, error) {
	cfg, format, err := DecodeConfigImage(raw)
	if err != nil {
		return nil, err
	}
	dw, dh, already := TargetDims(cfg.Width, cfg.Height, targetLong)
	if already {
		return nil, fmt.Errorf("already %d×%d — at or above the %dpx target, not downscaling",
			cfg.Width, cfg.Height, targetLong)
	}
	factor := float64(dw) / float64(cfg.Width)

	var img image.Image
	if ai {
		scale := 2
		if factor > 2.05 {
			scale = 4
		}
		aiPNG, err := UpscaleAI(ctx, raw, scale)
		if err != nil {
			return nil, err
		}
		aiImg, _, err := DecodeImage(aiPNG)
		if err != nil {
			return nil, err
		}
		// settle AI output (2x/4x, maybe capped) to the exact target;
		// Lanczos handles the remaining up or the down-to-target.
		img = ResizeLanczos(aiImg, dw, dh)
	} else {
		src, _, err := DecodeImage(raw)
		if err != nil {
			return nil, err
		}
		img = Sharpen(ResizeLanczos(src, dw, dh), 0.35)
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
	return &Result{Bytes: out, Ext: ext, W: dw, H: dh, Format: format,
		OrigW: cfg.Width, OrigH: cfg.Height, Scale: factor}, nil
}
