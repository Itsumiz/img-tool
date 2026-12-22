package engine

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"strings"
)

// VideoFormats the converter can write.
var VideoFormats = []string{"mp4", "mov", "mkv", "webm", "gif"}

// IsVideoSniff reports whether head looks like mp4/mov (ftyp) or
// mkv/webm (EBML). Extension + ffprobe remain the real check.
func IsVideoSniff(head []byte) bool {
	if IsMP4(head) {
		return true
	}
	if len(head) >= 12 && string(head[4:8]) == "ftyp" && strings.HasPrefix(string(head[8:12]), "qt") {
		return true // mov
	}
	return len(head) >= 4 && head[0] == 0x1a && head[1] == 0x45 && head[2] == 0xdf && head[3] == 0xa3
}

type VideoOpts struct {
	Format     string // mp4|mov|mkv|webm|gif
	Quality    int    // app slider 40..95 -> CRF
	TargetLong int    // upscale long edge to this (0 = off, never downscale)
	WidthCap   int    // downscale width cap (0 = off); ignored when upscaling
	Progress   func(float64)
}

// ConvertVideo transcodes in -> out in the chosen container/codec:
// mp4/mov/mkv = h264+aac, webm = vp9+opus, gif = palette gif (15fps).
// Returns output dims.
func ConvertVideo(ctx context.Context, in, out string, info *VideoInfo, opts VideoOpts) (int, int, error) {
	format := strings.ToLower(opts.Format)
	if format == "" {
		format = "mp4"
	}
	ow, oh := info.W, info.H
	upscale := false
	if opts.TargetLong > 0 {
		if dw, dh, already := TargetDims(info.W, info.H, opts.TargetLong); !already {
			// video cap: 4K long edge is the preset max already
			ow, oh, upscale = dw, dh, true
		}
	}
	if !upscale && opts.WidthCap > 0 && info.W > opts.WidthCap {
		ow = opts.WidthCap
		oh = int(math.Round(float64(info.H) * float64(opts.WidthCap) / float64(info.W)))
	}
	if format == "gif" && ow > 960 && !upscale {
		oh = int(math.Round(float64(oh) * 960 / float64(ow)))
		ow = 960
	}
	// h264/vp9 want even dims
	ow -= ow % 2
	oh -= oh % 2
	if ow < 2 {
		ow = 2
	}
	if oh < 2 {
		oh = 2
	}

	args := []string{"-v", "error", "-nostdin", "-y", "-i", in,
		"-map", "0:v:0"}
	if format != "gif" {
		args = append(args, "-map", "0:a:0?")
	}
	var vf []string
	if ow != info.W || oh != info.H {
		vf = append(vf, fmt.Sprintf("scale=%d:%d:flags=lanczos", ow, oh))
		if upscale {
			vf = append(vf, "unsharp=5:5:0.6:5:5:0.0")
		}
	}
	switch format {
	case "mp4", "mov", "mkv":
		if len(vf) > 0 {
			args = append(args, "-vf", strings.Join(vf, ","))
		}
		args = append(args,
			"-c:v", "libx264", "-preset", "veryfast",
			"-crf", strconv.Itoa(CRFForQuality(opts.Quality)),
			"-pix_fmt", "yuv420p", "-profile:v", "high",
			"-x264-params", "rc-lookahead=20")
		if info.HasAudio {
			args = append(args, "-c:a", "aac", "-b:a", "96k", "-ac", "2")
		} else {
			args = append(args, "-an")
		}
		if format != "mkv" {
			args = append(args, "-movflags", "+faststart")
		}
	case "webm":
		if len(vf) > 0 {
			args = append(args, "-vf", strings.Join(vf, ","))
		}
		crf := CRFForQuality(opts.Quality) + 8 // vp9 crf scale runs higher
		if crf > 55 {
			crf = 55
		}
		args = append(args,
			"-c:v", "libvpx-vp9", "-crf", strconv.Itoa(crf), "-b:v", "0",
			"-deadline", "good", "-cpu-used", "2", "-row-mt", "1",
			"-pix_fmt", "yuv420p")
		if info.HasAudio {
			args = append(args, "-c:a", "libopus", "-b:a", "96k", "-ac", "2")
		} else {
			args = append(args, "-an")
		}
	case "gif":
		vf = append([]string{"fps=15"}, vf...)
		args = append(args, "-vf",
			strings.Join(vf, ",")+",split[a][b];[a]palettegen=stats_mode=diff[p];[b][p]paletteuse=dither=bayer",
			"-an", "-loop", "0")
	default:
		return 0, 0, fmt.Errorf("unsupported video format %q (mp4/mov/mkv/webm/gif)", format)
	}
	args = append(args, "-progress", "pipe:1", "-nostats", out)

	cmd := exec.CommandContext(ctx, ffmpegBin(), args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, 0, fmt.Errorf("ffmpeg start failed: %v", err)
	}
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		line := sc.Text()
		if opts.Progress != nil && info.Duration > 0 && strings.HasPrefix(line, "out_time_ms=") {
			us, _ := strconv.ParseFloat(strings.TrimPrefix(line, "out_time_ms="), 64)
			p := us / 1e6 / info.Duration
			if p > 1 {
				p = 1
			}
			if p >= 0 {
				opts.Progress(p)
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return 0, 0, ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 200 {
			msg = msg[len(msg)-200:]
		}
		return 0, 0, fmt.Errorf("video convert failed: %v %s", err, msg)
	}
	if opts.Progress != nil {
		opts.Progress(1)
	}
	return ow, oh, nil
}

// ExtractFrame grabs one full-resolution frame as PNG bytes.
func ExtractFrame(ctx context.Context, path string, atSeconds float64) ([]byte, error) {
	if atSeconds < 0 {
		atSeconds = 0
	}
	out, err := exec.CommandContext(ctx, ffmpegBin(),
		"-v", "error", "-nostdin",
		"-ss", strconv.FormatFloat(atSeconds, 'f', 2, 64), "-i", path,
		"-frames:v", "1", "-c:v", "png", "-f", "image2pipe", "pipe:1").Output()
	if err != nil || len(out) == 0 {
		return nil, fmt.Errorf("frame extract failed")
	}
	return out, nil
}
