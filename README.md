# Kat's Img Tool 🎀

Native desktop image/video tool for Kaity's PC — Go + Fyne, clean dark UI.
Drop / Ctrl+V paste / Open, tweak, then **Upload** for a 24h link
(img.lextion.xyz, auto-copied) or **Save** locally.

## Modes

- **Shrink** — area-averaging downscale + re-encode (same engine as
  img.lextion.xyz). Width 1920/1280/800/original, quality 40–95,
  format auto/jpg/png/webp/avif.
- **Convert** — format converter: png ↔ jpg ↔ webp ↔ bmp ↔ gif ↔ avif,
  quality slider for lossy formats. Drop many files at once to batch
  convert beside the originals (`name-converted.ext`).
- **Upscale** — Lanczos-3 + unsharp, or Real-ESRGAN AI (ncnn/Vulkan,
  anime model, `~/.local/opt/realesrgan`). Targets: 2× / 4× / 1080p /
  2K (2560 long edge) / 4K. Presets never downscale — if the source
  already meets the target it says so. AI runs 2×/4× then settles to
  the exact preset size.
- **Video** — mp4/mov/mkv/webm in; convert to mp4/mov/mkv (h264+aac) /
  webm (vp9+opus) / gif (palette, 15fps) via ffmpeg, compress with the
  quality slider (CRF), upscale to 1080p/2K/4K (Lanczos), width caps,
  progress bar, **Frame** button extracts a full-res frame as an image.
  Upload is mp4-only (the host's limit); other formats save locally.

Input images: png/jpg/gif/webp/bmp/avif (gif = first frame).
WebP/BMP/GIF/AVIF encode and WebP/BMP/AVIF decode go through ffmpeg;
png/jpg are native Go.

## CLI

```
katimg [file]                                  open the app
katimg --shrink in out [maxw q fmt scale]      shrink image or mp4
katimg --upload in [maxw q fmt scale]          shrink + 24h link
katimg --convert in out [fmt q]                format convert
katimg --upscale in out target [ai] [q fmt]    target: 1080p|2k|4k|2|4
katimg --video in out [q target]               target: original|1080p|2k|4k
(scale: 1|2|4|ai2|ai4)
```

Keys: Ctrl+V paste · Ctrl+O open · Ctrl+S save · Ctrl+U upload

## Build / install (PC)

Needs Go, ffmpeg/ffprobe, wl-clipboard. Optional: Real-ESRGAN
ncnn/Vulkan at `~/.local/opt/realesrgan` for AI upscale.

```
go build -trimpath -ldflags='-s -w' -o ~/.local/bin/katimg .
go test ./engine/
```

Installed as `~/.local/bin/katimg`, desktop entry
`~/.local/share/applications/katimg.desktop`, icon
`~/.local/share/icons/hicolor/512x512/apps/katimg.png`, Hyprland rule
floats it 750×540 centered (class `xyz.lextion.katimg`).
Formerly **imgshrink**.
