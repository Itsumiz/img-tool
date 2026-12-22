package engine

import (
	"context"
	"os/exec"
	"testing"
)

func needFFmpeg(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
}

func TestSniffFormat(t *testing.T) {
	pngRaw := testPNG(t, 8, 8, false)
	if got := SniffFormat(pngRaw); got != "png" {
		t.Fatalf("sniff png = %q", got)
	}
	if got := SniffFormat([]byte("BMxxxx")); got != "bmp" {
		t.Fatalf("sniff bmp = %q", got)
	}
	if got := SniffFormat([]byte("RIFF\x00\x00\x00\x00WEBP")); got != "webp" {
		t.Fatalf("sniff webp = %q", got)
	}
	if got := SniffFormat([]byte("garbage!")); got != "" {
		t.Fatalf("sniff garbage = %q", got)
	}
}

func TestConvertFormats(t *testing.T) {
	needFFmpeg(t)
	raw := testPNG(t, 64, 48, false)
	for _, format := range ConvertFormats {
		r, err := ConvertImage(raw, format, 82)
		if err != nil {
			t.Fatalf("convert png->%s: %v", format, err)
		}
		if r.Ext != format || r.W != 64 || r.H != 48 {
			t.Fatalf("convert png->%s: ext=%s %dx%d", format, r.Ext, r.W, r.H)
		}
		if got := SniffFormat(r.Bytes); got != map[string]string{"jpg": "jpeg"}[format] && got != format {
			t.Fatalf("convert png->%s: sniffed %q", format, got)
		}
		// round-trip back to png (decode path for webp/bmp/avif/gif)
		back, err := ConvertImage(r.Bytes, "png", 82)
		if err != nil {
			t.Fatalf("convert %s->png: %v", format, err)
		}
		if back.W != 64 || back.H != 48 {
			t.Fatalf("convert %s->png dims %dx%d", format, back.W, back.H)
		}
	}
}

func TestConvertJpegToPngNative(t *testing.T) {
	raw := testPNG(t, 32, 32, false)
	jpg, err := ConvertImage(raw, "jpg", 90)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ConvertImage(jpg.Bytes, "png", 90)
	if err != nil {
		t.Fatal(err)
	}
	if back.Format != "jpeg" {
		t.Fatalf("source format = %q", back.Format)
	}
}

func TestTargetDims(t *testing.T) {
	dw, dh, already := TargetDims(640, 480, 2560)
	if already || dw != 2560 || dh != 1920 {
		t.Fatalf("640x480->2K = %dx%d already=%v", dw, dh, already)
	}
	dw, dh, already = TargetDims(480, 640, 1920)
	if already || dw != 1440 || dh != 1920 {
		t.Fatalf("480x640->1080p = %dx%d already=%v", dw, dh, already)
	}
	if _, _, already = TargetDims(3000, 2000, 2560); !already {
		t.Fatal("3000 wide should already meet 2K")
	}
}

func TestUpscaleToTargetLanczos(t *testing.T) {
	raw := testPNG(t, 320, 240, false)
	r, err := UpscaleToTarget(context.Background(), raw, 2560, false, 90, "jpg")
	if err != nil {
		t.Fatal(err)
	}
	if r.W != 2560 || r.H != 1920 {
		t.Fatalf("upscale to 2K dims %dx%d", r.W, r.H)
	}
	if _, err := UpscaleToTarget(context.Background(), raw, 320, false, 90, "jpg"); err == nil {
		t.Fatal("target below source should error, not downscale")
	}
}

func TestIsVideoSniff(t *testing.T) {
	if !IsVideoSniff([]byte("\x1a\x45\xdf\xa3xxxx")) {
		t.Fatal("EBML should sniff as video")
	}
	if IsVideoSniff([]byte("garbage-data")) {
		t.Fatal("garbage should not sniff as video")
	}
}
