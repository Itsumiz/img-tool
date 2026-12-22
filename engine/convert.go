package engine

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Formats the converter can write. jpg/png are native Go; webp/bmp/
// gif/avif go through ffmpeg (libwebp/libaom present on Kaity's PC).
var ConvertFormats = []string{"png", "jpg", "webp", "bmp", "gif", "avif"}

// SniffFormat identifies an image by magic bytes: png|jpeg|gif|webp|
// bmp|avif, or "" when unknown.
func SniffFormat(raw []byte) string {
	switch {
	case len(raw) >= 8 && string(raw[:8]) == "\x89PNG\r\n\x1a\n":
		return "png"
	case len(raw) >= 3 && raw[0] == 0xff && raw[1] == 0xd8 && raw[2] == 0xff:
		return "jpeg"
	case len(raw) >= 6 && (string(raw[:6]) == "GIF87a" || string(raw[:6]) == "GIF89a"):
		return "gif"
	case len(raw) >= 12 && string(raw[:4]) == "RIFF" && string(raw[8:12]) == "WEBP":
		return "webp"
	case len(raw) >= 2 && string(raw[:2]) == "BM":
		return "bmp"
	case len(raw) >= 12 && string(raw[4:8]) == "ftyp" &&
		(strings.HasPrefix(string(raw[8:12]), "avif") || strings.HasPrefix(string(raw[8:12]), "avis")):
		return "avif"
	}
	return ""
}

// DecodeImage decodes png/jpeg/gif natively (gif = first frame) and
// webp/bmp/avif through ffmpeg. Returns image + source format.
func DecodeImage(raw []byte) (image.Image, string, error) {
	format := SniffFormat(raw)
	switch format {
	case "png":
		img, err := png.Decode(bytes.NewReader(raw))
		return img, format, err
	case "jpeg":
		img, err := jpeg.Decode(bytes.NewReader(raw))
		return img, format, err
	case "gif":
		img, err := gif.Decode(bytes.NewReader(raw))
		return img, format, err
	case "webp", "bmp", "avif":
		pngBytes, err := ffmpegImagePipe(raw, "png", 95)
		if err != nil {
			return nil, format, err
		}
		img, err := png.Decode(bytes.NewReader(pngBytes))
		return img, format, err
	}
	return nil, "", fmt.Errorf("not a supported image (png/jpg/gif/webp/bmp/avif)")
}

// DecodeConfigImage is image.DecodeConfig plus the ffmpeg formats.
func DecodeConfigImage(raw []byte) (image.Config, string, error) {
	if cfg, format, err := image.DecodeConfig(bytes.NewReader(raw)); err == nil {
		return cfg, format, nil
	}
	img, format, err := DecodeImage(raw)
	if err != nil {
		return image.Config{}, "", err
	}
	b := img.Bounds()
	return image.Config{Width: b.Dx(), Height: b.Dy()}, format, nil
}

func flattenWhite(img image.Image) image.Image {
	if !HasAlpha(img) {
		return img
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Over)
	return dst
}

// EncodeImage writes img as format (png|jpg|webp|bmp|gif|avif).
// quality 40..95 applies to lossy formats (jpg/webp/avif).
func EncodeImage(img image.Image, format string, quality int) ([]byte, string, error) {
	if quality < 1 {
		quality = 82
	}
	if quality > 100 {
		quality = 100
	}
	switch format {
	case "png":
		var buf bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&buf, img); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "png", nil
	case "jpg", "jpeg":
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, flattenWhite(img), &jpeg.Options{Quality: quality}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "jpg", nil
	case "webp", "bmp", "gif", "avif":
		// hand ffmpeg a PNG; it does the encode (palette for gif)
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", err
		}
		out, err := ffmpegImagePipe(buf.Bytes(), format, quality)
		return out, format, err
	}
	return nil, "", fmt.Errorf("unsupported format %q (png/jpg/webp/bmp/gif/avif)", format)
}

// ffmpegImagePipe converts image bytes to format via ffmpeg stdin/stdout.
func ffmpegImagePipe(raw []byte, format string, quality int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	args := []string{"-v", "error", "-nostdin", "-y", "-i", "pipe:0", "-frames:v", "1"}
	switch format {
	case "png":
		args = append(args, "-c:v", "png", "-f", "image2pipe")
	case "webp":
		args = append(args, "-c:v", "libwebp", "-quality", strconv.Itoa(quality),
			"-compression_level", "6", "-f", "webp")
	case "bmp":
		args = append(args, "-c:v", "bmp", "-f", "image2pipe")
	case "gif":
		args = append(args, "-vf", "split[a][b];[a]palettegen=stats_mode=diff[p];[b][p]paletteuse=dither=bayer",
			"-f", "gif")
	case "avif":
		// quality 95 -> crf 18, 82 -> 26, 40 -> 50
		crf := int(63 - 0.47*float64(quality))
		if crf < 10 {
			crf = 10
		}
		if crf > 55 {
			crf = 55
		}
		args = append(args, "-c:v", "libaom-av1", "-still-picture", "1",
			"-crf", strconv.Itoa(crf), "-b:v", "0", "-cpu-used", "6", "-f", "avif")
	default:
		return nil, fmt.Errorf("unsupported format %q", format)
	}
	// avif muxer needs a seekable file; everything else pipes fine
	var tmpOut string
	if format == "avif" {
		f, err := os.CreateTemp("", "katimg-*.avif")
		if err != nil {
			return nil, err
		}
		tmpOut = f.Name()
		f.Close()
		defer os.Remove(tmpOut)
		args = append(args, tmpOut)
	} else {
		args = append(args, "pipe:1")
	}
	cmd := exec.CommandContext(ctx, ffmpegBin(), args...)
	cmd.Stdin = bytes.NewReader(raw)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 200 {
			msg = msg[len(msg)-200:]
		}
		return nil, fmt.Errorf("ffmpeg %s encode failed: %v %s", format, err, msg)
	}
	if tmpOut != "" {
		data, err := os.ReadFile(tmpOut)
		if err != nil || len(data) == 0 {
			return nil, fmt.Errorf("ffmpeg %s encode produced nothing", format)
		}
		return data, nil
	}
	if out.Len() == 0 {
		return nil, fmt.Errorf("ffmpeg %s encode produced nothing", format)
	}
	return out.Bytes(), nil
}

// ConvertImage re-encodes raw as format at the same dimensions.
// No never-bigger guard: the user asked for this format.
func ConvertImage(raw []byte, format string, quality int) (*Result, error) {
	img, srcFormat, err := DecodeImage(raw)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if int64(w)*int64(h) > MaxPixels {
		return nil, fmt.Errorf("image dimensions too large")
	}
	out, ext, err := EncodeImage(img, format, quality)
	if err != nil {
		return nil, err
	}
	return &Result{Bytes: out, Ext: ext, W: w, H: h, Format: srcFormat,
		OrigW: w, OrigH: h, Scale: 1}, nil
}
