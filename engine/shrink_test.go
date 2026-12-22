package engine

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func testPNG(t *testing.T, w, h int, alpha bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a := uint8(255)
			if alpha && x < w/2 {
				a = 0
			}
			img.SetNRGBA(x, y, color.NRGBA{uint8(x % 256), uint8(y % 256), 128, a})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestShrinkResizeJPG(t *testing.T) {
	raw := testPNG(t, 800, 600, false)
	r, err := Shrink(raw, 400, 82, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if r.W != 400 || r.H != 300 || r.Ext != "jpg" {
		t.Fatalf("got %dx%d %s", r.W, r.H, r.Ext)
	}
}

func TestShrinkAlphaKeepsPNG(t *testing.T) {
	raw := testPNG(t, 200, 200, true)
	r, err := Shrink(raw, 100, 82, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if r.Ext != "png" {
		t.Fatalf("alpha auto should keep png, got %s", r.Ext)
	}
}

func TestShrinkRejectsGarbage(t *testing.T) {
	if _, err := Shrink([]byte("nope"), 100, 82, "auto"); err == nil {
		t.Fatal("expected error")
	}
}

func TestIsMP4(t *testing.T) {
	if !IsMP4([]byte("\x00\x00\x00\x18ftypmp42\x00\x00")) {
		t.Fatal("mp42 not detected")
	}
	if IsMP4([]byte("\x89PNG\r\n\x1a\n....")) {
		t.Fatal("png detected as mp4")
	}
	if IsMP4([]byte("ftyp")) {
		t.Fatal("short head detected")
	}
}

func TestCRFForQuality(t *testing.T) {
	if CRFForQuality(82) != 28 || CRFForQuality(95) != 24 || CRFForQuality(40) != 40 {
		t.Fatalf("crf map: 82->%d 95->%d 40->%d", CRFForQuality(82), CRFForQuality(95), CRFForQuality(40))
	}
}

func TestUpscale2x4x(t *testing.T) {
	raw := testPNG(t, 200, 100, false)
	for scale, want := range map[int][2]int{2: {400, 200}, 4: {800, 400}} {
		r, err := ShrinkScale(raw, 1920, 82, "auto", scale)
		if err != nil {
			t.Fatal(err)
		}
		if r.W != want[0] || r.H != want[1] || r.Scale != float64(scale) {
			t.Fatalf("scale %d: got %dx%d eff %.2f", scale, r.W, r.H, r.Scale)
		}
	}
}

func TestUpscaleClampsToCap(t *testing.T) {
	dw, dh, eff := UpscaleDims(4000, 3000, 4, MaxUpscalePixels)
	if int64(dw)*int64(dh) > MaxUpscalePixels {
		t.Fatalf("over cap: %dx%d", dw, dh)
	}
	if eff <= 1 || eff >= 4 {
		t.Fatalf("effective %.2f", eff)
	}
}

func TestUpscaleAlphaKeepsPNG(t *testing.T) {
	raw := testPNG(t, 100, 100, true)
	r, err := ShrinkScale(raw, 0, 82, "auto", 2)
	if err != nil {
		t.Fatal(err)
	}
	if r.Ext != "png" || r.W != 200 {
		t.Fatalf("got %s %dx%d", r.Ext, r.W, r.H)
	}
}

func TestLanczosSolidColor(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 10, 10))
	for y := 0; y < 10; y++ {
		for x := 0; x < 10; x++ {
			img.SetNRGBA(x, y, color.NRGBA{200, 50, 50, 255})
		}
	}
	out := ResizeLanczos(img, 40, 40).(*image.NRGBA)
	c := out.NRGBAAt(20, 20)
	if c.R < 195 || c.R > 205 || c.G < 45 || c.G > 55 || c.A != 255 {
		t.Fatalf("solid color drifted: %+v", c)
	}
}
