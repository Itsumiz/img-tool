package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// IsMP4 sniffs the ISO-BMFF ftyp box (bytes 4..8 == "ftyp").
func IsMP4(head []byte) bool {
	if len(head) < 12 || string(head[4:8]) != "ftyp" {
		return false
	}
	switch string(head[8:12]) {
	case "isom", "iso2", "iso3", "iso4", "iso5", "iso6", "avc1", "mp41", "mp42", "M4V ", "M4A ", "dash", "MSNV", "3gp4", "3gp5":
		return true
	}
	return false
}

// CRFForQuality maps the app's 40..95 quality slider to x264 CRF.
// 95 -> 24 (near-lossless-ish), 82 -> 28 (default, big saving), 40 -> 40.
func CRFForQuality(q int) int {
	crf := int(math.Round(51 - 0.28*float64(q)))
	if crf < 18 {
		crf = 18
	}
	if crf > 40 {
		crf = 40
	}
	return crf
}

type VideoInfo struct {
	W, H     int
	Duration float64 // seconds
	HasAudio bool
	Codec    string
}

func ffprobeBin() string {
	if p, err := exec.LookPath("ffprobe"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".local", "bin", "ffprobe")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "ffprobe"
}

func ffmpegBin() string {
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".local", "bin", "ffmpeg")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "ffmpeg"
}

// ProbeVideo validates a video and returns stream info.
func ProbeVideo(ctx context.Context, path string) (*VideoInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ffprobeBin(),
		"-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=width,height,codec_name",
		"-show_entries", "format=duration",
		"-of", "json", path).Output()
	if err != nil {
		return nil, fmt.Errorf("not a valid video")
	}
	var d struct {
		Streams []struct {
			Width     int    `json:"width"`
			Height    int    `json:"height"`
			CodecName string `json:"codec_name"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if json.Unmarshal(out, &d) != nil || len(d.Streams) == 0 || d.Streams[0].Width == 0 {
		return nil, fmt.Errorf("not a valid video")
	}
	dur, _ := strconv.ParseFloat(d.Format.Duration, 64)
	// audio presence (separate cheap probe)
	aout, _ := exec.CommandContext(ctx, ffprobeBin(),
		"-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=index", "-of", "csv=p=0", path).Output()
	return &VideoInfo{
		W: d.Streams[0].Width, H: d.Streams[0].Height,
		Duration: dur, HasAudio: len(strings.TrimSpace(string(aout))) > 0,
		Codec: d.Streams[0].CodecName,
	}, nil
}

// CompressVideo transcodes in -> out (mp4, h264+aac, faststart).
// maxW 0 = keep width. threads 0 = ffmpeg default. Returns output dims.
func CompressVideo(ctx context.Context, in, out string, info *VideoInfo, maxW, quality, threads int) (int, int, error) {
	return CompressVideoScale(ctx, in, out, info, maxW, quality, threads, 1)
}

// MaxVideoUpscalePixels caps upscaled video at 4K (encode time / file size).
const MaxVideoUpscalePixels = 3840 * 2160

// CompressVideoScale adds Lanczos upscale: scale 2 or 4 (maxW ignored,
// output capped at 4K, mild unsharp after scale). Returns output dims.
func CompressVideoScale(ctx context.Context, in, out string, info *VideoInfo, maxW, quality, threads, scale int) (int, int, error) {
	ow, oh := info.W, info.H
	args := []string{"-v", "error", "-nostdin", "-y", "-i", in,
		"-map", "0:v:0", "-map", "0:a:0?"}
	if scale > 1 {
		ow, oh, _ = UpscaleDims(info.W, info.H, scale, MaxVideoUpscalePixels)
		ow -= ow % 2
		oh -= oh % 2
		if ow < 2 {
			ow = 2
		}
		if oh < 2 {
			oh = 2
		}
		args = append(args, "-vf", fmt.Sprintf("scale=%d:%d:flags=lanczos,unsharp=5:5:0.6:5:5:0.0", ow, oh))
	} else if maxW > 0 && info.W > maxW {
		ow = maxW
		oh = int(math.Round(float64(info.H)*float64(maxW)/float64(info.W)/2)) * 2
		if oh < 2 {
			oh = 2
		}
		args = append(args, "-vf", fmt.Sprintf("scale=%d:%d:flags=lanczos", ow, oh))
	} else if info.W%2 == 1 || info.H%2 == 1 {
		ow, oh = info.W-info.W%2, info.H-info.H%2
		args = append(args, "-vf", fmt.Sprintf("scale=%d:%d", ow, oh))
	}
	args = append(args,
		"-c:v", "libx264", "-preset", "veryfast",
		"-crf", strconv.Itoa(CRFForQuality(quality)),
		"-pix_fmt", "yuv420p", "-profile:v", "high",
		"-x264-params", "rc-lookahead=20",
	)
	if threads > 0 {
		args = append(args, "-threads", strconv.Itoa(threads))
	}
	if info.HasAudio {
		args = append(args, "-c:a", "aac", "-b:a", "96k", "-ac", "2")
	} else {
		args = append(args, "-an")
	}
	args = append(args, "-movflags", "+faststart", out)
	cmd := exec.CommandContext(ctx, ffmpegBin(), args...)
	cmd.Stderr = &strings.Builder{}
	if err := cmd.Run(); err != nil {
		return 0, 0, fmt.Errorf("video compress failed: %v", err)
	}
	return ow, oh, nil
}

// RemuxFaststart stream-copies in -> out with moov atom up front
// (instant playback/seek when hosted). Cheap: no re-encode.
func RemuxFaststart(ctx context.Context, in, out string) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpegBin(),
		"-v", "error", "-nostdin", "-y", "-i", in,
		"-map", "0:v:0", "-map", "0:a:0?",
		"-c", "copy", "-movflags", "+faststart", out)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("remux failed: %v", err)
	}
	return nil
}

// VideoThumbnail extracts one frame as JPEG bytes for preview.
func VideoThumbnail(ctx context.Context, path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, ffmpegBin(),
		"-v", "error", "-nostdin", "-ss", "1", "-i", path,
		"-frames:v", "1", "-vf", "scale='min(960,iw)':-2",
		"-f", "image2pipe", "-c:v", "mjpeg", "-q:v", "4", "pipe:1").Output()
}
