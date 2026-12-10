package player

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arixbit/mygo-player/internal/mpv"
)

func TestMissingSubtitleFontWorkflow(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("uses macOS Arial as a Latin-only test font")
	}
	video, chinese := generateTestMKV(t, requireLibMPVAndFFmpeg(t), t.TempDir())
	latinDir := t.TempDir()
	const arial = "/System/Library/Fonts/Supplemental/Arial.ttf"
	if _, err := os.Stat(arial); os.IsNotExist(err) {
		t.Skip("test font Arial is not installed")
	}
	if err := os.Symlink(arial, filepath.Join(latinDir, "Arial.ttf")); err != nil {
		t.Fatal(err)
	}
	client, err := mpv.Create()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.TerminateDestroy)
	for k, v := range map[string]string{
		"config": "no", "vo": "null", "ao": "null", "hwdec": "no",
		"sub-auto": "no", "sub-font-provider": "none", "sub-fonts-dir": latinDir, "sub-font": "Arial",
	} {
		if err := client.SetOptionString(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.RequestLogMessages("info"); err != nil {
		t.Fatal(err)
	}
	if err := client.Initialize(); err != nil {
		t.Fatal(err)
	}

	cjkDir := t.TempDir()
	if err := os.Symlink("/System/Library/Fonts/Hiragino Sans GB.ttc", filepath.Join(cjkDir, "Hiragino.ttc")); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	var retryStarted chan context.Context
	var finishRetry chan struct{}
	load := func(ctx context.Context, confirmed bool, _ *subtitleFontTrace) (string, string, error) {
		switch attempts.Add(1) {
		case 1:
			if confirmed {
				t.Error("first attempt unexpectedly confirmed")
			}
			return "", "", errFontDownloadConsent
		case 2:
			if !confirmed {
				t.Error("download started without confirmation")
			}
			return "", "", errors.New("offline")
		case 3:
			if !confirmed {
				t.Error("retry lost explicit confirmation")
			}
			retryStarted <- ctx
			<-finishRetry
			return latinDir, "Late font", nil
		case 4:
			// A fresh selection can now use the fully cached font.
			return cjkDir, "Hiragino Sans GB W3", nil
		default:
			return "", "", errors.New("unexpected extra font request")
		}
	}
	p := &Player{
		client: client, renderer: &stubRenderer{}, subtitleFonts: &subtitleFontSupport{load: load},
		releaseReady: make(chan struct{}), eventDone: make(chan struct{}),
	}
	if err := p.observeProperties(); err != nil {
		t.Fatal(err)
	}
	go p.eventLoop()
	t.Cleanup(func() { _ = p.Close() })
	if err := p.Open(video, OpenOptions{Paused: true, StartTime: time.Second}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "paused video", func() bool { return p.Snapshot().VideoWidth > 0 })
	if err := p.AddSubtitleFile(chinese, SubtitleSelect); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "Chinese subtitle cue", func() bool {
		cue, _ := client.GetPropertyString("sub-text")
		return strings.Contains(cue, "中文")
	})
	trackID, err := client.GetPropertyInt64("sid")
	if err != nil {
		t.Fatal(err)
	}
	// A null VO draws subtitles when capturing a frame. This produces the
	// real libass info event consumed by eventLoop, even with no host OnLog.
	if _, err := p.Screenshot(ScreenshotSubtitles); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "download confirmation", func() bool {
		return p.Snapshot().SubtitleFontStatus == SubtitleFontNeedsDownload
	})
	if visible, err := client.GetPropertyFlag("sub-visibility"); err != nil || visible || !p.Snapshot().SubVisible {
		t.Fatalf("font prompt: libmpv visible=%v (%v), user visible=%v", visible, err, p.Snapshot().SubVisible)
	}
	if err := p.DownloadSubtitleFont(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "retry after failed download", func() bool {
		return p.Snapshot().SubtitleFontStatus == SubtitleFontFailed
	})
	// Only the explicitly retried worker runs inside this bubble. Wait joins
	// its late completion before the assertions without racing the scheduler.
	synctest.Test(t, func(t *testing.T) {
		retryStarted, finishRetry = make(chan context.Context, 1), make(chan struct{})
		if err := p.DownloadSubtitleFont(); err != nil {
			t.Fatal(err)
		}
		ctx := <-retryStarted
		if p.Snapshot().SubtitleFontStatus != SubtitleFontLoading {
			t.Fatal("retry never entered the loading state")
		}
		if err := p.DownloadSubtitleFont(); err != nil {
			t.Fatal(err)
		}
		if err := p.DisableSubtitleTrack(); err != nil {
			t.Fatal(err)
		}
		if ctx.Err() != context.Canceled {
			t.Error("disabling subtitles did not cancel the transfer")
		}
		close(finishRetry)
		synctest.Wait()
	})
	sid, err := client.GetPropertyString("sid")
	if err != nil || sid != "no" || p.Snapshot().SubtitleFontStatus != "" || attempts.Load() != 3 {
		t.Fatalf("after cancellation: sid=%q (%v), status=%q, attempts=%d", sid, err, p.Snapshot().SubtitleFontStatus, attempts.Load())
	}
	if family, err := client.GetPropertyString("sub-font"); err != nil || family != "Arial" {
		t.Fatalf("stale download changed the font: family=%q (%v)", family, err)
	}

	if err := p.SelectSubtitleTrack(trackID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 4*time.Second, "new selection installs the font and restores visibility", func() bool {
		if _, err := p.Screenshot(ScreenshotSubtitles); err != nil {
			t.Fatal(err)
		}
		dir, _ := client.GetPropertyString("sub-fonts-dir")
		visible, _ := client.GetPropertyFlag("sub-visibility")
		return dir == cjkDir && visible && p.Snapshot().SubtitleFontStatus == ""
	})
	if attempts.Load() != 4 {
		t.Fatalf("load attempts after install = %d", attempts.Load())
	}
}
