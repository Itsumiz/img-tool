// Kat's Img Tool — native desktop image/video tool (Go + Fyne).
// Shrink, convert formats, upscale (Lanczos or Real-ESRGAN AI),
// convert/compress/upscale video. Upload to img.lextion.xyz for a
// 24h link (auto-copied) or save locally.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"katimg/engine"
)

//go:embed icon.png
var iconPNG []byte

const uploadURL = "https://img.lextion.xyz/upload"

// ---------- shared upload ----------
func uploadBytes(data []byte, filename string) (link, view string, err error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return "", "", err
	}
	if _, err := fw.Write(data); err != nil {
		return "", "", err
	}
	// already processed locally: tell server not to resize, q95 so its
	// re-encode loses to our bytes and it keeps them as-is
	mw.WriteField("maxw", "0")
	mw.WriteField("q", "95")
	mw.WriteField("fmt", "auto")
	if strings.HasSuffix(strings.ToLower(filename), ".mp4") {
		mw.WriteField("shrunk", "1") // already compressed locally, host as-is
	}
	mw.Close()
	req, err := http.NewRequest("POST", uploadURL, &body)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := (&http.Client{Timeout: 300 * time.Second}).Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return "", "", fmt.Errorf("upload failed: %s", strings.TrimSpace(string(raw)))
	}
	var d struct {
		URL  string `json:"url"`
		View string `json:"view"`
	}
	if err := json.Unmarshal(raw, &d); err != nil || d.URL == "" {
		return "", "", fmt.Errorf("bad upload response")
	}
	return d.URL, d.View, nil
}

// uploadFile streams a file (mp4) without loading it into RAM.
func uploadFile(path, filename string) (string, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		fw, err := mw.CreateFormFile("file", filename)
		if err == nil {
			_, err = io.Copy(fw, f)
		}
		if err == nil {
			mw.WriteField("maxw", "0")
			mw.WriteField("q", "95")
			mw.WriteField("fmt", "auto")
			mw.WriteField("shrunk", "1")
			err = mw.Close()
		}
		pw.CloseWithError(err)
	}()
	req, err := http.NewRequest("POST", uploadURL, pr)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := (&http.Client{Timeout: 300 * time.Second}).Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return "", "", fmt.Errorf("upload failed: %s", strings.TrimSpace(string(raw)))
	}
	var d struct {
		URL  string `json:"url"`
		View string `json:"view"`
	}
	if err := json.Unmarshal(raw, &d); err != nil || d.URL == "" {
		return "", "", fmt.Errorf("bad upload response")
	}
	return d.URL, d.View, nil
}

func isVideoPath(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp4", ".mov", ".mkv", ".webm", ".m4v":
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 12)
	io.ReadFull(f, head)
	return engine.IsVideoSniff(head)
}

func pctText(orig, size int64) string {
	p := engine.SavedPct(orig, size)
	if p >= 0 {
		return fmt.Sprintf("%d%% smaller", p)
	}
	return fmt.Sprintf("%d%% bigger", -p)
}

// parseScale: "1"|"2"|"4"|"ai2"|"ai4" -> (factor, ai)
func parseScale(s string) (int, bool) {
	switch strings.ToLower(s) {
	case "2":
		return 2, false
	case "4":
		return 4, false
	case "ai2":
		return 2, true
	case "ai4":
		return 4, true
	}
	return 1, false
}

func extFormat(path string) string {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	if ext == "jpeg" {
		ext = "jpg"
	}
	return ext
}

// ---------- CLI modes (also used for testing) ----------
const usageText = `Kat's Img Tool — shrink / convert / upscale images, convert video.

usage:
  katimg [file]                                  open the app
  katimg --shrink in out [maxw q fmt scale]      shrink image or mp4
  katimg --upload in [maxw q fmt scale]          shrink + 24h link
  katimg --convert in out [fmt q]                format convert (png/jpg/webp/bmp/gif/avif)
  katimg --upscale in out target [ai] [q fmt]    target: 1080p|2k|4k|2|4
  katimg --video in out [q target]               mp4/mov/mkv/webm/gif, target: original|1080p|2k|4k
  katimg --frame in out [seconds]                extract a frame as png
  (scale: 1|2|4|ai2|ai4)
keys: Ctrl+V paste · Ctrl+O open · Ctrl+S save · Ctrl+U upload`

func cliShrink(args []string) int {
	mode := args[0]
	if len(args) < 2 || (mode == "--shrink" && len(args) < 3) {
		fmt.Fprintln(os.Stderr, usageText)
		return 2
	}
	rest := args[2:]
	out := ""
	if mode == "--shrink" {
		out, rest = args[2], args[3:]
	}
	maxW, q, format := 1920, 82, "auto"
	if len(rest) > 0 {
		maxW, _ = strconv.Atoi(rest[0])
	}
	if len(rest) > 1 {
		q, _ = strconv.Atoi(rest[1])
	}
	if len(rest) > 2 {
		format = rest[2]
	}
	scale, ai := 1, false
	if len(rest) > 3 {
		scale, ai = parseScale(rest[3])
	}
	if isVideoPath(args[1]) {
		return cliVideoShrink(mode, args[1], out, maxW, q, scale)
	}
	raw, err := os.ReadFile(args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	r, err := processImage(raw, maxW, q, format, scale, ai)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("%s %dx%d -> %s %dx%d %s (%s)\n",
		engine.Human(int64(len(raw))), r.OrigW, r.OrigH,
		engine.Human(int64(len(r.Bytes))), r.W, r.H, r.Ext,
		pctText(int64(len(raw)), int64(len(r.Bytes))))
	if mode == "--shrink" {
		if err := os.WriteFile(out, r.Bytes, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println(out)
		return 0
	}
	link, _, err := uploadBytes(r.Bytes, "img."+r.Ext)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(link)
	return 0
}

// processImage is the shrink/upscale-by-factor path shared by CLI + UI.
func processImage(raw []byte, maxW, q int, format string, scale int, ai bool) (*engine.Result, error) {
	if ai && scale > 1 {
		aiPNG, err := engine.UpscaleAI(context.Background(), raw, scale)
		if err != nil {
			return nil, err
		}
		capW := 0
		if cfg, _, cerr := engine.DecodeConfigImage(raw); cerr == nil {
			capW = cfg.Width * scale
		}
		r, err := engine.Shrink(aiPNG, capW, q, format)
		if err != nil {
			return nil, err
		}
		if cfg, _, cerr := engine.DecodeConfigImage(raw); cerr == nil {
			r.OrigW, r.OrigH = cfg.Width, cfg.Height
		}
		r.Scale = float64(scale)
		return r, nil
	}
	return engine.ShrinkScale(raw, maxW, q, format, scale)
}

func cliVideoShrink(mode, in, out string, maxW, q, scale int) int {
	info, err := engine.ProbeVideo(context.Background(), in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	dst := out
	if mode == "--upload" {
		tmp, err := os.CreateTemp("", "katimg-*.mp4")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		dst = tmp.Name()
		tmp.Close()
		defer os.Remove(dst)
	}
	ow, oh, err := engine.CompressVideoScale(context.Background(), in, dst, info, maxW, q, 0, scale)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	orig, _ := os.Stat(in)
	comp, _ := os.Stat(dst)
	fmt.Printf("%s %dx%d %.0fs -> %s %dx%d mp4 (%s)\n",
		engine.Human(orig.Size()), info.W, info.H, info.Duration,
		engine.Human(comp.Size()), ow, oh,
		pctText(orig.Size(), comp.Size()))
	if mode == "--shrink" {
		fmt.Println(dst)
		return 0
	}
	link, _, err := uploadFile(dst, "clip.mp4")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(link)
	return 0
}

func cliConvert(args []string) int {
	if len(args) < 3 {
		fmt.Fprintln(os.Stderr, usageText)
		return 2
	}
	in, out := args[1], args[2]
	format, q := extFormat(out), 90
	if len(args) > 3 {
		format = strings.ToLower(args[3])
	}
	if len(args) > 4 {
		q, _ = strconv.Atoi(args[4])
	}
	raw, err := os.ReadFile(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	r, err := engine.ConvertImage(raw, format, q)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := os.WriteFile(out, r.Bytes, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("%s %dx%d %s -> %s %s\n", engine.Human(int64(len(raw))), r.W, r.H,
		r.Format, engine.Human(int64(len(r.Bytes))), r.Ext)
	fmt.Println(out)
	return 0
}

func cliUpscale(args []string) int {
	if len(args) < 4 {
		fmt.Fprintln(os.Stderr, usageText)
		return 2
	}
	in, out, target := args[1], args[2], strings.ToLower(args[3])
	ai, q, format := false, 90, "auto"
	for _, a := range args[4:] {
		switch {
		case a == "ai":
			ai = true
		case a == "auto" || a == "jpg" || a == "png" || a == "webp" || a == "bmp" || a == "gif" || a == "avif":
			format = a
		default:
			if n, err := strconv.Atoi(a); err == nil {
				q = n
			}
		}
	}
	raw, err := os.ReadFile(in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var r *engine.Result
	if long := engine.PresetLongEdge(target); long > 0 {
		r, err = engine.UpscaleToTarget(context.Background(), raw, long, ai, q, format)
	} else if target == "2" || target == "4" {
		scale, _ := strconv.Atoi(target)
		r, err = processImage(raw, 0, q, format, scale, ai)
	} else {
		fmt.Fprintln(os.Stderr, "target must be 1080p|2k|4k|2|4")
		return 2
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := os.WriteFile(out, r.Bytes, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("%s %dx%d -> %s %dx%d %s (%.2fx%s)\n",
		engine.Human(int64(len(raw))), r.OrigW, r.OrigH,
		engine.Human(int64(len(r.Bytes))), r.W, r.H, r.Ext, r.Scale,
		map[bool]string{true: " ai", false: ""}[ai])
	fmt.Println(out)
	return 0
}

func cliVideo(args []string) int {
	if len(args) < 3 {
		fmt.Fprintln(os.Stderr, usageText)
		return 2
	}
	in, out := args[1], args[2]
	q, targetLong := 82, 0
	for _, a := range args[3:] {
		if long := engine.PresetLongEdge(strings.ToLower(a)); long > 0 {
			targetLong = long
		} else if n, err := strconv.Atoi(a); err == nil {
			q = n
		}
	}
	info, err := engine.ProbeVideo(context.Background(), in)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	format := extFormat(out)
	lastPct := -1
	ow, oh, err := engine.ConvertVideo(context.Background(), in, out, info, engine.VideoOpts{
		Format: format, Quality: q, TargetLong: targetLong,
		Progress: func(p float64) {
			if pct := int(p * 100); pct != lastPct && pct%10 == 0 {
				lastPct = pct
				fmt.Fprintf(os.Stderr, "\r%d%%", pct)
			}
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Fprintln(os.Stderr)
	orig, _ := os.Stat(in)
	comp, _ := os.Stat(out)
	fmt.Printf("%s %dx%d %.0fs -> %s %dx%d %s (%s)\n",
		engine.Human(orig.Size()), info.W, info.H, info.Duration,
		engine.Human(comp.Size()), ow, oh, format,
		pctText(orig.Size(), comp.Size()))
	fmt.Println(out)
	return 0
}

// ---------- theme: clean dark editor ----------
type maidTheme struct{}

func (maidTheme) Color(name fyne.ThemeColorName, _ fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameBackground:
		return color.NRGBA{0x11, 0x11, 0x11, 0xff}
	case theme.ColorNameForeground:
		return color.NRGBA{0xe6, 0xe6, 0xe6, 0xff}
	case theme.ColorNamePrimary:
		return color.NRGBA{0xf2, 0xf2, 0xf2, 0xff}
	case theme.ColorNameButton:
		return color.NRGBA{0x1c, 0x1c, 0x1c, 0xff}
	case theme.ColorNameInputBackground:
		return color.NRGBA{0x16, 0x16, 0x16, 0xff}
	case theme.ColorNameInputBorder, theme.ColorNameSeparator:
		return color.NRGBA{0x26, 0x26, 0x26, 0xff}
	case theme.ColorNameHover:
		return color.NRGBA{0xff, 0xff, 0xff, 0x14}
	case theme.ColorNameFocus:
		return color.NRGBA{0x8a, 0x8a, 0x8a, 0xff}
	case theme.ColorNameDisabled:
		return color.NRGBA{0x5c, 0x5c, 0x5c, 0xff}
	case theme.ColorNamePlaceHolder:
		return color.NRGBA{0x8a, 0x8a, 0x8a, 0xff}
	case theme.ColorNameScrollBar:
		return color.NRGBA{0x33, 0x33, 0x33, 0xff}
	case theme.ColorNameShadow:
		return color.NRGBA{0, 0, 0, 0x66}
	case theme.ColorNameMenuBackground, theme.ColorNameOverlayBackground, theme.ColorNameHeaderBackground:
		return color.NRGBA{0x16, 0x16, 0x16, 0xff}
	case theme.ColorNameSelection:
		return color.NRGBA{0xff, 0xff, 0xff, 0x22}
	}
	return theme.DefaultTheme().Color(name, theme.VariantDark)
}
func (maidTheme) Font(style fyne.TextStyle) fyne.Resource {
	return theme.DefaultTheme().Font(style)
}
func (maidTheme) Icon(name fyne.ThemeIconName) fyne.Resource {
	return theme.DefaultTheme().Icon(name)
}
func (maidTheme) Size(name fyne.ThemeSizeName) float32 {
	switch name {
	case theme.SizeNameText:
		return 12
	case theme.SizeNameCaptionText:
		return 11
	case theme.SizeNameHeadingText:
		return 13
	case theme.SizeNameSubHeadingText:
		return 12
	case theme.SizeNamePadding:
		return 4
	case theme.SizeNameInnerPadding:
		return 6
	case theme.SizeNameSeparatorThickness:
		return 1
	case theme.SizeNameInputRadius, theme.SizeNameSelectionRadius:
		return 6
	}
	return theme.DefaultTheme().Size(name)
}

// ---------- app state ----------
const (
	modeShrink  = "Shrink"
	modeConvert = "Convert"
	modeUpscale = "Upscale"
	modeVideo   = "Video"
)

type ui struct {
	win fyne.Window

	mu         sync.Mutex
	mode       string
	raw        []byte
	name       string
	result     *engine.Result
	videoPath  string
	videoInfo  *engine.VideoInfo
	resultPath string // video output file
	resultExt  string
	origSize   int64
	vidCancel  context.CancelFunc
	imgCancel  context.CancelFunc
	gen        int
	debounce   *time.Timer
	lastOpts   string
	aiCacheKey string
	aiCachePNG []byte

	preview     *canvas.Image
	placeholder *widget.Label
	stats       *widget.Label
	status      *widget.Label
	linkEntry   *widget.Entry
	fileTab     *widget.Label
	progress    *widget.ProgressBar
	progressInf *widget.ProgressBarInfinite

	modeRadio   *widget.RadioGroup
	controlRows map[string]fyne.CanvasObject

	// shrink
	maxW       *widget.Select
	format     *widget.Select
	quality    *widget.Slider
	qualityVal *widget.Label
	// convert
	convFormat *widget.Select
	// upscale
	upEngine *widget.Select // Lanczos | AI
	upTarget *widget.Select // 2× 4× 1080p 2K 4K
	upFormat *widget.Select
	// video
	vidFormat *widget.Select
	vidSize   *widget.Select // original | 1080p | 2K | 4K | width 1280 | width 800

	uploadBtn *widget.Button
	saveBtn   *widget.Button
	copyBtn   *widget.Button
}

func (u *ui) setStatus(s string) {
	fyne.Do(func() { u.status.SetText(s) })
}

func (u *ui) setProgress(p float64) {
	fyne.Do(func() {
		u.progressInf.Hide()
		u.progress.Show()
		u.progress.SetValue(p)
	})
}

func (u *ui) setBusy(busy bool) {
	fyne.Do(func() {
		if busy {
			u.progress.Hide()
			u.progressInf.Show()
			u.progressInf.Start()
		} else {
			u.progressInf.Stop()
			u.progressInf.Hide()
			u.progress.Hide()
		}
	})
}

func (u *ui) setMode(mode string) {
	u.mu.Lock()
	isVideo := u.videoPath != ""
	if isVideo && mode != modeVideo {
		mode = modeVideo
	}
	if !isVideo && u.raw != nil && mode == modeVideo {
		mode = modeShrink
	}
	u.mode = mode
	u.mu.Unlock()
	fyne.Do(func() {
		if u.modeRadio.Selected != mode {
			u.modeRadio.SetSelected(mode)
		}
		for m, row := range u.controlRows {
			if m == mode {
				row.Show()
			} else {
				row.Hide()
			}
		}
	})
	u.recompute()
}

func (u *ui) load(raw []byte, name string) {
	if len(raw) >= 12 && engine.IsVideoSniff(raw[:12]) {
		if len(raw) > 500<<20 {
			u.setStatus("too big — video max 500MB")
			return
		}
		ext := extFormat(name)
		if ext == "" {
			ext = "mp4"
		}
		tmp, err := os.CreateTemp("", "katimg-in-*."+ext)
		if err != nil {
			u.setStatus("could not stage video")
			return
		}
		tmp.Write(raw)
		tmp.Close()
		u.loadVideoPath(tmp.Name(), name)
		return
	}
	if len(raw) > 64<<20 {
		u.setStatus("too big — max 64MB")
		return
	}
	u.mu.Lock()
	u.raw, u.name, u.result, u.lastOpts, u.aiCacheKey, u.aiCachePNG = raw, name, nil, "", "", nil
	u.videoPath, u.videoInfo, u.resultPath = "", nil, ""
	mode := u.mode
	u.mu.Unlock()
	fyne.Do(func() {
		u.linkEntry.SetText("")
		u.placeholder.Hide()
		u.status.SetText("loaded " + name)
		u.fileTab.SetText(name)
	})
	if mode == modeVideo {
		u.setMode(modeShrink)
	} else {
		u.recompute()
	}
}

func (u *ui) loadPath(path string) {
	if isVideoPath(path) {
		if st, err := os.Stat(path); err == nil && st.Size() > 500<<20 {
			u.setStatus("too big — video max 500MB")
			return
		}
		u.loadVideoPath(path, filepath.Base(path))
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		u.setStatus("could not read " + filepath.Base(path))
		return
	}
	u.load(raw, filepath.Base(path))
}

func (u *ui) loadVideoPath(path, name string) {
	go func() {
		info, err := engine.ProbeVideo(context.Background(), path)
		if err != nil {
			u.setStatus("not a valid video")
			return
		}
		st, _ := os.Stat(path)
		u.mu.Lock()
		u.raw, u.result, u.lastOpts = nil, nil, ""
		u.videoPath, u.videoInfo, u.resultPath, u.name = path, info, "", name
		if st != nil {
			u.origSize = st.Size()
		}
		u.mu.Unlock()
		fyne.Do(func() {
			u.linkEntry.SetText("")
			u.placeholder.Hide()
			u.status.SetText("loaded " + name)
			u.fileTab.SetText(name)
		})
		if thumb, err := engine.VideoThumbnail(context.Background(), path); err == nil {
			if img, _, derr := image.Decode(bytes.NewReader(thumb)); derr == nil {
				fyne.Do(func() {
					u.preview.Image = img
					u.preview.Refresh()
				})
			}
		}
		u.setMode(modeVideo)
	}()
}

// recompute runs the current mode on the loaded file (debounced,
// previous job cancelled). Never blocks the UI thread.
func (u *ui) recompute() {
	u.mu.Lock()
	mode, isVideo, raw := u.mode, u.videoPath != "", u.raw
	if u.debounce != nil {
		u.debounce.Stop()
	}
	u.gen++
	gen := u.gen
	u.mu.Unlock()
	if isVideo {
		u.recomputeVideo(gen)
		return
	}
	if raw == nil {
		return
	}
	q := int(u.quality.Value)
	// snapshot widget state on the UI goroutine-ish (selects are cheap)
	maxW := map[string]int{"1920": 1920, "1280": 1280, "800": 800, "original": 0}[u.maxW.Selected]
	shrinkFmt := u.format.Selected
	convFmt := u.convFormat.Selected
	upAI := u.upEngine.Selected == "AI"
	upTarget := u.upTarget.Selected
	upFmt := u.upFormat.Selected

	optsKey := fmt.Sprintf("%s|%d|%d|%s|%s|%v|%s|%s", mode, maxW, q, shrinkFmt, convFmt, upAI, upTarget, upFmt)
	u.mu.Lock()
	// quality doesn't affect png/bmp: skip heavy re-encode on slider drags
	if u.result != nil && (u.result.Ext == "png" || u.result.Ext == "bmp") &&
		strings.HasPrefix(u.lastOpts, mode+"|") && u.lastOpts != "" {
		prev := strings.Split(u.lastOpts, "|")
		cur := strings.Split(optsKey, "|")
		same := len(prev) == len(cur)
		for i := range cur {
			if i == 2 {
				continue // quality
			}
			if same && prev[i] != cur[i] {
				same = false
			}
		}
		if same {
			u.mu.Unlock()
			return
		}
	}
	if u.imgCancel != nil {
		u.imgCancel()
	}
	delay := 250 * time.Millisecond
	if mode == modeUpscale && upAI {
		delay = 600 * time.Millisecond
	}
	u.debounce = time.AfterFunc(delay, func() {
		ctx, cancel := context.WithCancel(context.Background())
		u.mu.Lock()
		u.imgCancel = cancel
		u.mu.Unlock()
		defer cancel()

		var r *engine.Result
		var err error
		switch mode {
		case modeConvert:
			r, err = engine.ConvertImage(raw, convFmt, q)
		case modeUpscale:
			if long := engine.PresetLongEdge(strings.ToLower(upTarget)); long > 0 {
				if upAI {
					u.setBusy(true)
					u.setStatus("AI upscaling to " + upTarget + "… (GPU, can take a bit)")
				}
				r, err = engine.UpscaleToTarget(ctx, raw, long, upAI, q, upFmt)
				u.setBusy(false)
			} else {
				scale, _ := parseScale(strings.ReplaceAll(upTarget, "×", ""))
				if upAI {
					u.setBusy(true)
					u.setStatus("AI upscaling… (GPU, can take a bit)")
					r, err = u.aiProcess(ctx, raw, scale, q, upFmt)
					u.setBusy(false)
				} else {
					r, err = engine.ShrinkScale(raw, 0, q, upFmt, scale)
				}
			}
		default: // shrink
			r, err = engine.ShrinkScale(raw, maxW, q, shrinkFmt, 1)
		}

		u.mu.Lock()
		if gen != u.gen {
			u.mu.Unlock()
			return
		}
		if err == nil {
			u.result = r
			u.lastOpts = optsKey
		}
		u.mu.Unlock()
		fyne.Do(func() {
			if err != nil {
				u.status.SetText(err.Error())
				return
			}
			if img, _, derr := engine.DecodeImage(r.Bytes); derr == nil {
				u.preview.Image = img
				u.preview.Refresh()
			}
			u.stats.SetText(fmt.Sprintf("%s · %d×%d · %s  →  %s · %d×%d · %s  (%s)",
				engine.Human(int64(len(raw))), r.OrigW, r.OrigH, r.Format,
				engine.Human(int64(len(r.Bytes))), r.W, r.H, r.Ext,
				pctText(int64(len(raw)), int64(len(r.Bytes)))))
			u.status.SetText("ready")
			u.uploadBtn.Enable()
			u.saveBtn.Enable()
		})
	})
	u.mu.Unlock()
}

// aiProcess is processImage with the AI result cached per input+scale.
func (u *ui) aiProcess(ctx context.Context, raw []byte, scale, q int, format string) (*engine.Result, error) {
	key := fmt.Sprintf("%d|%d", len(raw), scale)
	u.mu.Lock()
	cached := u.aiCachePNG
	if u.aiCacheKey != key {
		cached = nil
	}
	u.mu.Unlock()
	if cached == nil {
		var err error
		cached, err = engine.UpscaleAI(ctx, raw, scale)
		if err != nil {
			return nil, err
		}
		u.mu.Lock()
		u.aiCacheKey, u.aiCachePNG = key, cached
		u.mu.Unlock()
	}
	capW := 0
	if cfg, _, cerr := engine.DecodeConfigImage(raw); cerr == nil {
		capW = cfg.Width * scale
	}
	r, err := engine.Shrink(cached, capW, q, format)
	if err != nil {
		return nil, err
	}
	if cfg, _, cerr := engine.DecodeConfigImage(raw); cerr == nil {
		r.OrigW, r.OrigH = cfg.Width, cfg.Height
	}
	r.Scale = float64(scale)
	return r, nil
}

func (u *ui) recomputeVideo(gen int) {
	q := int(u.quality.Value)
	format := u.vidFormat.Selected
	size := u.vidSize.Selected
	u.mu.Lock()
	if u.vidCancel != nil {
		u.vidCancel()
	}
	path, info, origSize := u.videoPath, u.videoInfo, u.origSize
	u.debounce = time.AfterFunc(600*time.Millisecond, func() {
		ctx, cancel := context.WithCancel(context.Background())
		u.mu.Lock()
		u.vidCancel = cancel
		u.mu.Unlock()
		defer cancel()
		tmp, err := os.CreateTemp("", "katimg-out-*."+format)
		if err != nil {
			return
		}
		dst := tmp.Name()
		tmp.Close()

		opts := engine.VideoOpts{Format: format, Quality: q,
			Progress: func(p float64) { u.setProgress(p) }}
		switch size {
		case "1080p", "2K", "4K":
			opts.TargetLong = engine.PresetLongEdge(strings.ToLower(size))
			u.setStatus("upscaling video to " + size + "…")
		case "width 1280":
			opts.WidthCap = 1280
			u.setStatus("compressing video…")
		case "width 800":
			opts.WidthCap = 800
			u.setStatus("compressing video…")
		default:
			u.setStatus("converting video…")
		}
		ow, oh, err := engine.ConvertVideo(ctx, path, dst, info, opts)

		u.mu.Lock()
		stale := gen != u.gen
		if err == nil && !stale {
			u.resultPath = dst
			u.resultExt = format
		}
		u.mu.Unlock()
		if stale {
			os.Remove(dst)
			return
		}
		fyne.Do(func() {
			u.progress.Hide()
			if err != nil {
				u.status.SetText(err.Error())
				return
			}
			comp, _ := os.Stat(dst)
			var compSize int64
			if comp != nil {
				compSize = comp.Size()
			}
			u.stats.SetText(fmt.Sprintf("%s · %d×%d · %.0fs  →  %s · %d×%d · %s  (%s)",
				engine.Human(origSize), info.W, info.H, info.Duration,
				engine.Human(compSize), ow, oh, format,
				pctText(origSize, compSize)))
			u.status.SetText("ready")
			u.saveBtn.Enable()
			if format == "mp4" {
				u.uploadBtn.Enable()
			} else {
				u.uploadBtn.Disable()
				u.status.SetText("ready · upload is mp4-only, save instead")
			}
		})
	})
	u.mu.Unlock()
}

// batchConvert converts many dropped images beside their originals.
func (u *ui) batchConvert(paths []string) {
	format := u.convFormat.Selected
	q := int(u.quality.Value)
	go func() {
		done, failed := 0, 0
		for i, path := range paths {
			u.setStatus(fmt.Sprintf("converting %d/%d…", i+1, len(paths)))
			u.setProgress(float64(i) / float64(len(paths)))
			raw, err := os.ReadFile(path)
			if err == nil {
				var r *engine.Result
				r, err = engine.ConvertImage(raw, format, q)
				if err == nil {
					base := strings.TrimSuffix(path, filepath.Ext(path))
					out := base + "-converted." + r.Ext
					for n := 1; ; n++ {
						if _, serr := os.Stat(out); os.IsNotExist(serr) {
							break
						}
						out = fmt.Sprintf("%s-converted-%d.%s", base, n, r.Ext)
					}
					err = os.WriteFile(out, r.Bytes, 0o644)
				}
			}
			if err != nil {
				failed++
			} else {
				done++
			}
		}
		u.setProgress(1)
		fyne.Do(func() {
			u.progress.Hide()
			u.status.SetText(fmt.Sprintf("batch done: %d converted to %s, %d failed", done, format, failed))
		})
	}()
}

func (u *ui) doFrame() {
	u.mu.Lock()
	path, info, name := u.videoPath, u.videoInfo, u.name
	u.mu.Unlock()
	if path == "" {
		return
	}
	at := 1.0
	if info != nil && info.Duration > 0 && info.Duration < 2 {
		at = info.Duration / 2
	}
	go func() {
		pngBytes, err := engine.ExtractFrame(context.Background(), path, at)
		if err != nil {
			u.setStatus(err.Error())
			return
		}
		base := strings.TrimSuffix(name, filepath.Ext(name))
		u.load(pngBytes, base+"-frame.png")
	}()
}

func (u *ui) current() (*engine.Result, string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.result, u.name
}

func (u *ui) doUpload() {
	u.mu.Lock()
	vidPath, vidName, vidExt := u.resultPath, u.name, u.resultExt
	u.mu.Unlock()
	if vidPath != "" {
		if vidExt != "mp4" {
			u.setStatus("upload is mp4-only — save instead")
			return
		}
		u.uploadBtn.Disable()
		u.setStatus("uploading mp4…")
		go func() {
			base := strings.TrimSuffix(vidName, filepath.Ext(vidName))
			if base == "" {
				base = "clip"
			}
			link, _, err := uploadFile(vidPath, base+".mp4")
			fyne.Do(func() {
				u.uploadBtn.Enable()
				if err != nil {
					u.status.SetText(err.Error())
					return
				}
				u.linkEntry.SetText(link)
				u.copyText(link)
				u.status.SetText("link copied · deletes in 24h")
			})
		}()
		return
	}
	r, name := u.current()
	if r == nil {
		return
	}
	u.uploadBtn.Disable()
	u.setStatus("uploading…")
	go func() {
		base := strings.TrimSuffix(name, filepath.Ext(name))
		if base == "" {
			base = "img"
		}
		link, _, err := uploadBytes(r.Bytes, base+"."+r.Ext)
		fyne.Do(func() {
			u.uploadBtn.Enable()
			if err != nil {
				u.status.SetText(err.Error())
				return
			}
			u.linkEntry.SetText(link)
			u.copyText(link)
			u.status.SetText("link copied · deletes in 24h")
		})
	}()
}

func (u *ui) copyText(s string) {
	if s == "" {
		return
	}
	if cmd := exec.Command("wl-copy", s); cmd.Run() == nil {
		return
	}
	u.win.Clipboard().SetContent(s)
}

func (u *ui) saveSuffix() string {
	u.mu.Lock()
	mode := u.mode
	u.mu.Unlock()
	switch mode {
	case modeConvert:
		return "-converted"
	case modeUpscale:
		return "-up-" + strings.ToLower(strings.ReplaceAll(u.upTarget.Selected, "×", "x"))
	case modeVideo:
		if u.vidSize.Selected == "1080p" || u.vidSize.Selected == "2K" || u.vidSize.Selected == "4K" {
			return "-up-" + strings.ToLower(u.vidSize.Selected)
		}
		return "-converted"
	}
	return "-shrunk"
}

func (u *ui) doSave() {
	u.mu.Lock()
	vidPath, vidName, vidExt := u.resultPath, u.name, u.resultExt
	u.mu.Unlock()
	if vidPath != "" {
		base := strings.TrimSuffix(vidName, filepath.Ext(vidName))
		if base == "" {
			base = "clip"
		}
		d := dialog.NewFileSave(func(w fyne.URIWriteCloser, err error) {
			if err != nil || w == nil {
				return
			}
			defer w.Close()
			f, err := os.Open(vidPath)
			if err != nil {
				u.setStatus("save failed")
				return
			}
			defer f.Close()
			if _, err := io.Copy(w, f); err != nil {
				u.setStatus("save failed")
				return
			}
			u.setStatus("saved " + w.URI().Name())
		}, u.win)
		d.SetFileName(base + u.saveSuffix() + "." + vidExt)
		if home, err := os.UserHomeDir(); err == nil {
			if l, err := storage.ListerForURI(storage.NewFileURI(filepath.Join(home, "Videos"))); err == nil {
				d.SetLocation(l)
			}
		}
		d.Show()
		return
	}
	r, name := u.current()
	if r == nil {
		return
	}
	base := strings.TrimSuffix(name, filepath.Ext(name))
	if base == "" {
		base = "img"
	}
	d := dialog.NewFileSave(func(w fyne.URIWriteCloser, err error) {
		if err != nil || w == nil {
			return
		}
		defer w.Close()
		if _, err := w.Write(r.Bytes); err != nil {
			u.setStatus("save failed")
			return
		}
		u.setStatus("saved " + w.URI().Name())
	}, u.win)
	d.SetFileName(base + u.saveSuffix() + "." + r.Ext)
	if home, err := os.UserHomeDir(); err == nil {
		if l, err := storage.ListerForURI(storage.NewFileURI(filepath.Join(home, "Pictures"))); err == nil {
			d.SetLocation(l)
		}
	}
	d.Show()
}

func (u *ui) doOpen() {
	d := dialog.NewFileOpen(func(rc fyne.URIReadCloser, err error) {
		if err != nil || rc == nil {
			return
		}
		defer rc.Close()
		u.loadPath(rc.URI().Path())
	}, u.win)
	d.SetFilter(storage.NewExtensionFileFilter([]string{
		".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".avif",
		".mp4", ".mov", ".mkv", ".webm", ".m4v"}))
	d.Show()
}

// pasteImage reads an image (or a file URI) from the Wayland clipboard.
func (u *ui) pasteImage() {
	go func() {
		types, _ := exec.Command("wl-paste", "--list-types").Output()
		for _, t := range []string{"image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp"} {
			if strings.Contains(string(types), t) {
				out, err := exec.Command("wl-paste", "--type", t).Output()
				if err == nil && len(out) > 0 {
					ext := strings.TrimPrefix(t, "image/")
					if ext == "jpeg" {
						ext = "jpg"
					}
					u.load(out, "pasted."+ext)
					return
				}
			}
		}
		if strings.Contains(string(types), "text/uri-list") {
			out, err := exec.Command("wl-paste", "--type", "text/uri-list").Output()
			if err == nil {
				for _, line := range strings.Split(string(out), "\n") {
					line = strings.TrimSpace(line)
					if strings.HasPrefix(line, "file://") {
						if parsed, perr := url.Parse(line); perr == nil {
							u.loadPath(parsed.Path)
							return
						}
					}
				}
			}
		}
		u.setStatus("no image in clipboard")
	}()
}

func main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "--shrink", "--upload":
			os.Exit(cliShrink(args))
		case "--convert":
			os.Exit(cliConvert(args))
		case "--upscale":
			os.Exit(cliUpscale(args))
		case "--video":
			os.Exit(cliVideo(args))
		case "--frame":
			os.Exit(cliFrame(args))
		case "--help", "-h":
			fmt.Println(usageText)
			return
		}
	}

	a := app.NewWithID("xyz.lextion.katimg")
	a.Settings().SetTheme(maidTheme{})
	a.SetIcon(fyne.NewStaticResource("icon.png", iconPNG))
	w := a.NewWindow("Kat's Img Tool")
	w.Resize(fyne.NewSize(750, 540))

	u := &ui{win: w, mode: modeShrink, controlRows: map[string]fyne.CanvasObject{}}
	u.preview = &canvas.Image{FillMode: canvas.ImageFillContain}
	u.preview.SetMinSize(fyne.NewSize(320, 240))
	u.placeholder = widget.NewLabelWithStyle(
		"drop image or video here\nCtrl+V paste · Ctrl+O open",
		fyne.TextAlignCenter, fyne.TextStyle{})
	u.stats = widget.NewLabel("png / jpg / gif / webp / bmp / avif · mp4 / mov / mkv / webm")
	u.status = widget.NewLabel("ready")
	u.linkEntry = widget.NewEntry()
	u.linkEntry.SetPlaceHolder("link (24h, auto-copied)")
	u.progress = widget.NewProgressBar()
	u.progress.Hide()
	u.progressInf = widget.NewProgressBarInfinite()
	u.progressInf.Hide()

	// shared quality slider
	u.qualityVal = widget.NewLabel("82")
	u.quality = widget.NewSlider(40, 95)
	u.quality.Step = 1
	u.quality.Value = 82
	u.quality.OnChanged = func(v float64) {
		u.qualityVal.SetText(strconv.Itoa(int(v)))
		u.recompute()
	}
	qualityBox := container.NewBorder(nil, nil, widget.NewLabel("q"), u.qualityVal, u.quality)

	sel := func(opts []string, def string) *widget.Select {
		s := widget.NewSelect(opts, func(string) { u.recompute() })
		s.SetSelected(def)
		return s
	}
	labeled := func(label string, obj fyne.CanvasObject) fyne.CanvasObject {
		return container.NewBorder(nil, nil, widget.NewLabel(label), nil, obj)
	}

	u.maxW = sel([]string{"1920", "1280", "800", "original"}, "1920")
	u.format = sel([]string{"auto", "jpg", "png", "webp", "avif"}, "auto")
	u.convFormat = sel([]string{"png", "jpg", "webp", "bmp", "gif", "avif"}, "png")
	u.upEngine = sel([]string{"Lanczos", "AI"}, "AI")
	u.upTarget = sel([]string{"2×", "4×", "1080p", "2K", "4K"}, "2K")
	u.upFormat = sel([]string{"auto", "jpg", "png", "webp"}, "auto")
	u.vidFormat = sel([]string{"mp4", "mov", "mkv", "webm", "gif"}, "mp4")
	u.vidSize = sel([]string{"original", "1080p", "2K", "4K", "width 1280", "width 800"}, "original")

	u.uploadBtn = widget.NewButton("▶ Upload", u.doUpload)
	u.saveBtn = widget.NewButton("Save", u.doSave)
	u.copyBtn = widget.NewButton("Copy", func() {
		u.copyText(u.linkEntry.Text)
		u.setStatus("link copied")
	})
	u.uploadBtn.Disable()
	u.saveBtn.Disable()
	openBtn := widget.NewButton("Open", u.doOpen)
	pasteBtn := widget.NewButton("Paste", u.pasteImage)
	frameBtn := widget.NewButton("Frame", u.doFrame)

	u.controlRows[modeShrink] = container.NewBorder(nil, nil,
		container.NewHBox(labeled("width", u.maxW), labeled("fmt", u.format)),
		u.saveBtn, qualityBox)
	u.controlRows[modeConvert] = container.NewBorder(nil, nil,
		container.NewHBox(labeled("to", u.convFormat),
			widget.NewLabel("drop many = batch beside originals")),
		u.saveBtn, qualityBox)
	u.controlRows[modeUpscale] = container.NewBorder(nil, nil,
		container.NewHBox(labeled("engine", u.upEngine), labeled("to", u.upTarget), labeled("fmt", u.upFormat)),
		u.saveBtn, qualityBox)
	u.controlRows[modeVideo] = container.NewBorder(nil, nil,
		container.NewHBox(labeled("to", u.vidFormat), labeled("size", u.vidSize), frameBtn),
		u.saveBtn, qualityBox)
	controls := container.NewStack(
		u.controlRows[modeShrink], u.controlRows[modeConvert],
		u.controlRows[modeUpscale], u.controlRows[modeVideo])
	for m, row := range u.controlRows {
		if m != modeShrink {
			row.Hide()
		}
	}

	u.modeRadio = widget.NewRadioGroup(
		[]string{modeShrink, modeConvert, modeUpscale, modeVideo},
		func(s string) {
			if s != "" {
				u.setMode(s)
			}
		})
	u.modeRadio.Horizontal = true
	u.modeRadio.Required = true
	u.modeRadio.SetSelected(modeShrink)

	u.fileTab = widget.NewLabelWithStyle("untitled", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	tabBg := canvas.NewRectangle(color.NRGBA{0x1e, 0x1e, 0x1e, 0xff})
	tabBg.CornerRadius = 6
	tab := container.NewStack(tabBg, container.NewPadded(u.fileTab))
	topBar := container.NewBorder(nil, nil,
		container.NewHBox(widget.NewLabel("Kat's Img Tool"), tab),
		container.NewHBox(openBtn, pasteBtn, u.uploadBtn), nil)

	bg := canvas.NewRectangle(color.NRGBA{0x0d, 0x0d, 0x0d, 0xff})
	bg.CornerRadius = 6
	bg.StrokeColor = color.NRGBA{0x26, 0x26, 0x26, 0xff}
	bg.StrokeWidth = 1
	previewPanel := container.NewStack(bg, u.preview, container.NewCenter(u.placeholder))

	linkRow := container.NewBorder(nil, nil, nil, u.copyBtn, u.linkEntry)
	statusBar := container.NewBorder(nil, nil, u.status, u.stats, nil)

	content := container.NewBorder(
		container.NewVBox(topBar, u.modeRadio, widget.NewSeparator()),
		container.NewVBox(controls, u.progress, u.progressInf, linkRow, widget.NewSeparator(), statusBar),
		nil, nil, previewPanel)
	w.SetContent(content)

	w.SetOnDropped(func(_ fyne.Position, uris []fyne.URI) {
		if len(uris) == 0 {
			return
		}
		u.mu.Lock()
		mode := u.mode
		u.mu.Unlock()
		if len(uris) > 1 && mode == modeConvert {
			paths := make([]string, 0, len(uris))
			for _, uri := range uris {
				if !isVideoPath(uri.Path()) {
					paths = append(paths, uri.Path())
				}
			}
			if len(paths) > 0 {
				u.batchConvert(paths)
				return
			}
		}
		u.loadPath(uris[0].Path())
	})
	shortcut := func(key fyne.KeyName, fn func()) {
		w.Canvas().AddShortcut(&desktop.CustomShortcut{KeyName: key, Modifier: fyne.KeyModifierControl},
			func(fyne.Shortcut) { fn() })
	}
	shortcut(fyne.KeyV, u.pasteImage)
	shortcut(fyne.KeyO, u.doOpen)
	shortcut(fyne.KeyS, u.doSave)
	shortcut(fyne.KeyU, u.doUpload)

	if len(args) > 0 {
		go u.loadPath(args[0])
	}
	w.ShowAndRun()
}

func cliFrame(args []string) int {
	if len(args) < 3 {
		fmt.Fprintln(os.Stderr, usageText)
		return 2
	}
	at := 1.0
	if len(args) > 3 {
		at, _ = strconv.ParseFloat(args[3], 64)
	}
	pngBytes, err := engine.ExtractFrame(context.Background(), args[1], at)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := os.WriteFile(args[2], pngBytes, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if cfg, _, err := engine.DecodeConfigImage(pngBytes); err == nil {
		fmt.Printf("frame %dx%d %s\n", cfg.Width, cfg.Height, engine.Human(int64(len(pngBytes))))
	}
	fmt.Println(args[2])
	return 0
}
