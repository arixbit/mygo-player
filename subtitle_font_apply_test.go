package player

import (
	"bytes"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/arixbit/mygo-player/internal/mpv"
)

func TestLateSubtitleFontOnPausedASS(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("uses macOS system fonts")
	}
	ffmpeg := requireLibMPVAndFFmpeg(t)
	cjk := "/System/Library/Fonts/Hiragino Sans GB.ttc"
	attachment := "/System/Library/Fonts/Supplemental/Courier New.ttf"
	for _, path := range []string{cjk, attachment} {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			t.Skipf("fixture font unavailable: %s", path)
		}
	}
	const family = "Hiragino Sans GB W3"
	const script = `[Script Info]
ScriptType: v4.00+
PlayResX: 320
PlayResY: 180
[V4+ Styles]
Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding
Style: Default,PingFang SC,20,&HFFFFFF,&HFFFFFF,&H0,&H0,0,0,0,0,100,100,0,0,1,0,0,2,10,10,10,1
[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:00.00,0:00:10.00,Default,,0,0,0,,中文字幕测试
Dialogue: 0,0:00:00.00,0:00:10.00,Default,,0,0,0,,{\an8\fnCourier New}Attached font
`
	tmp := t.TempDir()
	sub, video := filepath.Join(tmp, "zh.ass"), filepath.Join(tmp, "sample.mkv")
	if err := os.WriteFile(sub, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=black:s=320x180:r=24:d=4", "-i", sub,
		"-c:v", "libx264", "-c:s", "ass", "-attach", attachment,
		"-metadata:s:t:0", "mimetype=application/x-truetype-font", video).CombinedOutput()
	if err != nil {
		t.Fatalf("generate ASS fixture: %v: %s", err, out)
	}

	// The null VO still supports screenshot-raw and requires no window server.
	open := func(t *testing.T, fontDir, fallback, provider string) *Player {
		t.Helper()
		c, err := mpv.Create()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.TerminateDestroy)
		for k, v := range map[string]string{
			"config": "no", "vo": "null", "ao": "null", "hwdec": "no", "pause": "yes",
			"start": "1", "sid": "1", "sub-font-provider": provider,
			"sub-fonts-dir": fontDir, "sub-font": fallback, "secondary-sub-visibility": "no",
		} {
			if err := c.SetOptionString(k, v); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Initialize(); err != nil {
			t.Fatal(err)
		}
		if err := c.Command("loadfile", video); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 4*time.Second, "first paused ASS frame", func() bool {
			text, _ := c.GetPropertyString("sub-text")
			pts, ok := c.TryGetPropertyFloat64("time-pos")
			return text != "" && ok && pts >= 1
		})
		return &Player{client: c}
	}
	screenshot := func(t *testing.T, p *Player, mode ScreenshotMode) *image.RGBA {
		t.Helper()
		img, err := p.Screenshot(mode)
		if err != nil {
			t.Fatal(err)
		}
		return img
	}
	property := func(t *testing.T, p *Player, k string) string {
		t.Helper()
		v, err := p.client.GetPropertyString(k)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	for _, provider := range []string{"none", "auto"} {
		t.Run(provider, func(t *testing.T) {
			p := open(t, t.TempDir(), "Courier New", provider)
			settings := []string{"sid", "secondary-sid", "sub-visibility", "secondary-sub-visibility", "sub-font-provider", "pause", "time-pos"}
			original := make(map[string]string)
			for _, k := range settings {
				original[k] = property(t, p, k)
			}
			base := screenshot(t, p, ScreenshotVideo)
			before := screenshot(t, p, ScreenshotSubtitles)
			split := base.Stride * base.Bounds().Dy() / 2
			if bytes.Equal(before.Pix[:split], base.Pix[:split]) {
				t.Fatal("attached font did not render the English line before installation")
			}
			dir := t.TempDir()
			if err := os.Symlink(cjk, filepath.Join(dir, "fallback.ttc")); err != nil {
				t.Fatal(err)
			}
			reference := screenshot(t, open(t, dir, family, provider), ScreenshotSubtitles)
			if provider == "none" && bytes.Equal(reference.Pix[split:], before.Pix[split:]) {
				t.Fatal("missing-font and preinstalled-font Chinese lines unexpectedly match")
			}
			if err := p.withCommand(func() error { return p.applySubtitleFontLocked(dir, family) }); err != nil {
				t.Fatal(err)
			}
			// mpv redraws asynchronously after SetPropertyString returns. Poll
			// mpv directly so a transitional frame cannot populate the Player's
			// paused screenshot cache before we check its invalidation.
			waitFor(t, 2*time.Second, "paused frame with rebuilt subtitle renderer", func() bool {
				var matches bool
				err := p.client.WithCommandNode([]string{"screenshot-raw", "subtitles"}, func(n mpv.Node) error {
					img, err := decodeScreenshotRawNode(n)
					matches = err == nil && bytes.Equal(img.Pix[split:], reference.Pix[split:])
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
				return matches
			})
			after := screenshot(t, p, ScreenshotSubtitles)
			if !bytes.Equal(after.Pix[split:], reference.Pix[split:]) {
				t.Fatal("paused screenshot cache still contains the previous Chinese line")
			}
			if !bytes.Equal(after.Pix[:split], before.Pix[:split]) {
				t.Fatal("applying fallback changed the embedded attachment's English line")
			}
			for _, k := range settings {
				if got := property(t, p, k); got != original[k] {
					t.Errorf("%s changed from %q to %q", k, original[k], got)
				}
			}
		})
	}
}
