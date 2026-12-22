package engine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// AI upscale via Real-ESRGAN ncnn/Vulkan, when installed user-local
// (~/.local/opt/realesrgan/realesrgan-ncnn-vulkan + models/).
// Returns PNG bytes at scale x. ctx cancels (kills) the process.
func aiBin() (bin, modelDir string, ok bool) {
	if v := os.Getenv("KATIMG_REALESRGAN"); v != "" {
		if _, err := os.Stat(v); err == nil {
			return v, filepath.Join(filepath.Dir(v), "models"), true
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".local", "opt", "realesrgan", "realesrgan-ncnn-vulkan")
		if _, err := os.Stat(p); err == nil {
			return p, filepath.Join(filepath.Dir(p), "models"), true
		}
	}
	if p, err := exec.LookPath("realesrgan-ncnn-vulkan"); err == nil {
		return p, filepath.Join(filepath.Dir(p), "models"), true
	}
	return "", "", false
}

// AIAvailable reports whether the Real-ESRGAN binary is installed.
func AIAvailable() bool {
	_, _, ok := aiBin()
	return ok
}

func aiModel(modelDir string, scale int) string {
	// anime model suits Kaity's wallpapers; x2plus for 2x when present
	cands := []string{"realesrgan-x4plus-anime", "realesrgan-x4plus"}
	if scale == 2 {
		cands = []string{"realesrgan-x2plus", "realesrgan-x4plus-anime", "realesrgan-x4plus"}
	}
	for _, m := range cands {
		if _, err := os.Stat(filepath.Join(modelDir, m+".param")); err == nil {
			return m
		}
	}
	return cands[0]
}

// UpscaleAI runs Real-ESRGAN on raw image bytes, returns PNG bytes.
func UpscaleAI(ctx context.Context, raw []byte, scale int) ([]byte, error) {
	bin, modelDir, ok := aiBin()
	if !ok {
		return nil, fmt.Errorf("AI upscaler not installed (~/.local/opt/realesrgan)")
	}
	if scale != 2 && scale != 4 {
		scale = 4
	}
	dir, err := os.MkdirTemp("", "katimg-ai-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "in.png")
	out := filepath.Join(dir, "out.png")
	// normalize to PNG first (realesrgan wants png/jpg; gif unsupported)
	norm, err := Shrink(raw, 0, 95, "png")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(in, norm.Bytes, 0o644); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	model := aiModel(modelDir, scale)
	runScale := scale
	if scale == 2 && strings.Contains(model, "x4") {
		runScale = 4 // x4 model, caller downscales result to 2x
	}
	cmd := exec.CommandContext(ctx, bin,
		"-i", in, "-o", out,
		"-s", strconv.Itoa(runScale),
		"-m", modelDir, "-n", model,
		"-t", "256", "-f", "png")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 200 {
			msg = msg[len(msg)-200:]
		}
		return nil, fmt.Errorf("AI upscale failed: %v %s", err, msg)
	}
	return os.ReadFile(out)
}
