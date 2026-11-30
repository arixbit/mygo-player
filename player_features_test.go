package player

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPowerGuardLifecycle(t *testing.T) {
	var mu sync.Mutex
	ready := false
	var queue []func()
	type wakeEvent struct {
		kind    string // "acquire" or "release"
		reason  string
		display bool
	}
	var events []wakeEvent
	var lockCB, suspendCB func()
	lockOffCalled, suspendOffCalled := false, false

	hooks := powerHooks{
		ready: func() bool {
			mu.Lock()
			defer mu.Unlock()
			return ready
		},
		dispatch: func(fn func()) {
			mu.Lock()
			queue = append(queue, fn)
			mu.Unlock()
		},
		keepAwake: func(reason string, display bool) func() {
			mu.Lock()
			events = append(events, wakeEvent{kind: "acquire", reason: reason, display: display})
			mu.Unlock()
			return func() {
				mu.Lock()
				events = append(events, wakeEvent{kind: "release", reason: reason, display: display})
				mu.Unlock()
			}
		},
		onLockScreen: func(fn func()) func() {
			mu.Lock()
			lockCB = fn
			mu.Unlock()
			return func() {
				mu.Lock()
				lockOffCalled = true
				lockCB = nil
				mu.Unlock()
			}
		},
		onSuspend: func(fn func()) func() {
			mu.Lock()
			suspendCB = fn
			mu.Unlock()
			return func() {
				mu.Lock()
				suspendOffCalled = true
				suspendCB = nil
				mu.Unlock()
			}
		},
	}

	drain := func() {
		for {
			mu.Lock()
			if len(queue) == 0 {
				mu.Unlock()
				return
			}
			fn := queue[0]
			queue = queue[1:]
			mu.Unlock()
			fn()
		}
	}

	var pauses atomic.Int32
	pausedCh := make(chan struct{}, 4)
	g := newPowerGuard(hooks, true, true, func() {
		pauses.Add(1)
		pausedCh <- struct{}{}
	})

	// Before app is ready, setWake does not panic or queue work.
	g.setWake(wakeDisplay)
	drain()
	if len(events) != 0 {
		t.Fatalf("events before app ready = %+v, want none", events)
	}

	// Once app becomes ready, repeating setWake(wakeDisplay) schedules acquire.
	mu.Lock()
	ready = true
	mu.Unlock()
	g.setWake(wakeDisplay)
	drain()
	if len(events) != 1 || events[0].kind != "acquire" || !events[0].display {
		t.Fatalf("after video play: events = %+v, want single display acquire", events)
	}

	// Switch to audio-only: releases display assertion and acquires system-only.
	g.setWake(wakeSystem)
	drain()
	if len(events) != 3 || events[1].kind != "release" || !events[1].display ||
		events[2].kind != "acquire" || events[2].display {
		t.Fatalf("after audio switch: events = %+v", events)
	}

	// Lock screen and suspend trigger pause callback off-thread.
	mu.Lock()
	lcb, scb := lockCB, suspendCB
	mu.Unlock()
	lcb()
	scb()
	for range 2 {
		select {
		case <-pausedCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for lock/suspend pause trigger")
		}
	}
	if pauses.Load() != 2 {
		t.Fatalf("pauses = %d, want 2", pauses.Load())
	}

	// Closing releases active assertion and unregisters OS hooks.
	g.close()
	drain()
	if len(events) != 4 || events[3].kind != "release" {
		t.Fatalf("after close: events = %+v, want final release", events)
	}
	if !lockOffCalled || !suspendOffCalled {
		t.Fatalf("close did not unregister listeners: lock=%v suspend=%v", lockOffCalled, suspendOffCalled)
	}
}

func TestQualityProfilesAndCodepage(t *testing.T) {
	requireLibMPVAndFFmpeg(t)

	if _, err := New(Options{AudioOutput: "null", HWDec: HWDecNone, Quality: "invalid-profile"}); err == nil {
		t.Fatal("expected error for unknown QualityProfile")
	}

	for _, prof := range []QualityProfile{QualityDefault, QualityFast, QualityBalanced, QualityHigh} {
		p := newTestPlayer(t, Options{Quality: prof})
		pitch, err := p.GetPropertyString("audio-pitch-correction")
		if err != nil || pitch != "yes" {
			t.Fatalf("profile %q: audio-pitch-correction = %q, %v; want yes", prof, pitch, err)
		}
		cp, err := p.GetPropertyString("sub-codepage")
		if err != nil || cp != "auto" {
			t.Fatalf("profile %q: sub-codepage = %q, %v; want auto", prof, cp, err)
		}
		if err := p.SetSubtitleCodepage("gb18030"); err != nil {
			t.Fatalf("profile %q: SetSubtitleCodepage: %v", prof, err)
		}
		if got, _ := p.GetPropertyString("sub-codepage"); got != "gb18030" {
			t.Fatalf("profile %q: sub-codepage = %q, want gb18030", prof, got)
		}
		if err := p.SetSubtitleCodepage(""); err != nil {
			t.Fatalf("profile %q: SetSubtitleCodepage(empty): %v", prof, err)
		}
		if got, _ := p.GetPropertyString("sub-codepage"); got != "auto" {
			t.Fatalf("profile %q: reset sub-codepage = %q, want auto", prof, got)
		}
	}
}

func TestSeekFastAndNetworkReconnectCache(t *testing.T) {
	ffmpeg := requireLibMPVAndFFmpeg(t)
	clip := genClip(t, ffmpeg, "seekfast.mkv", clipSpec{dur: 6, fps: 24, gop: 24})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, clip)
	}))
	defer srv.Close()

	p := newTestPlayer(t, Options{})
	if err := p.Open(srv.URL + "/video.mkv"); err != nil {
		t.Fatalf("Open HTTP: %v", err)
	}
	waitFor(t, 8*time.Second, "HTTP stream playing with cache", func() bool {
		s := p.Snapshot()
		return s.State == StatePlaying && s.Duration > 0 && (s.CacheDuration > 0 || len(s.CachedRanges) > 0)
	})
	lavf, err := p.GetPropertyString("stream-lavf-o")
	if err != nil || !contains(lavf, "reconnect=1") {
		t.Fatalf("stream-lavf-o for HTTP = %q, %v; want reconnect=1", lavf, err)
	}

	if err := p.SeekFast(3 * time.Second); err != nil {
		t.Fatalf("SeekFast: %v", err)
	}
	waitFor(t, 4*time.Second, "SeekFast moved near 3s", func() bool {
		return p.Snapshot().Position >= 2*time.Second
	})

	// Opening a local file clears HTTP reconnect lavf options.
	if err := p.Open(clip, OpenOptions{Paused: true}); err != nil {
		t.Fatalf("Open local: %v", err)
	}
	waitFor(t, 6*time.Second, "local file paused", func() bool { return p.Snapshot().State == StatePaused })
	if lavfLocal, err := p.GetPropertyString("stream-lavf-o"); err == nil && lavfLocal != "" {
		t.Fatalf("stream-lavf-o for local file = %q, want empty", lavfLocal)
	}

	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.SeekFast(time.Second); !errors.Is(err, ErrClosed) {
		t.Fatalf("SeekFast after Close = %v, want ErrClosed", err)
	}
}

func generateChapterMKV(t *testing.T, ffmpeg string) string {
	t.Helper()
	dir := t.TempDir()
	metaPath := filepath.Join(dir, "chapters.ffmeta")
	meta := `;FFMETADATA1
[CHAPTER]
TIMEBASE=1/1000
START=0
END=2000
title=Opening

[CHAPTER]
TIMEBASE=1/1000
START=2000
END=4000
title=Main Story

[CHAPTER]
TIMEBASE=1/1000
START=4000
END=6000
title=Ending
`
	if err := os.WriteFile(metaPath, []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "chapters.mkv")
	cmd := exec.Command(ffmpeg,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=blue:s=240x160:r=24:d=6",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=6",
		"-i", metaPath,
		"-map_metadata", "2",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-g", "12",
		"-c:a", "aac", "-b:a", "64k",
		outPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg generate chapters MKV failed: %v\n%s", err, out)
	}
	return outPath
}

func TestChaptersNavigation(t *testing.T) {
	ffmpeg := requireLibMPVAndFFmpeg(t)
	mkv := generateChapterMKV(t, ffmpeg)

	p := newTestPlayer(t, Options{})
	if s := p.Snapshot(); s.Chapter != -1 || len(s.Chapters) != 0 {
		t.Fatalf("initial chapters = (%d, %v), want (-1, nil)", s.Chapter, s.Chapters)
	}
	if err := p.SeekChapter(-1); err == nil {
		t.Fatal("SeekChapter(-1) succeeded, want error")
	}

	if err := p.Open(mkv, OpenOptions{Paused: true}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	waitFor(t, 8*time.Second, "3 chapters loaded", func() bool {
		return len(p.Chapters()) == 3 && p.Snapshot().Chapter == 0
	})
	chs := p.Chapters()
	if chs[0].Title != "Opening" || chs[1].Title != "Main Story" || chs[2].Title != "Ending" {
		t.Fatalf("unexpected chapters: %+v", chs)
	}
	if chs[1].Start < 1900*time.Millisecond || chs[1].Start > 2100*time.Millisecond {
		t.Fatalf("chapter 1 start = %v, want ~2s", chs[1].Start)
	}

	if err := p.SeekChapter(2); err != nil {
		t.Fatalf("SeekChapter(2): %v", err)
	}
	waitFor(t, 4*time.Second, "chapter 2 active", func() bool { return p.Snapshot().Chapter == 2 })

	if err := p.PrevChapter(); err != nil {
		t.Fatalf("PrevChapter: %v", err)
	}
	waitFor(t, 4*time.Second, "chapter 1 active", func() bool { return p.Snapshot().Chapter == 1 })

	if err := p.NextChapter(); err != nil {
		t.Fatalf("NextChapter: %v", err)
	}
	waitFor(t, 4*time.Second, "chapter 2 active again", func() bool { return p.Snapshot().Chapter == 2 })

	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	if s := p.Snapshot(); s.Chapter != -1 || len(s.Chapters) != 0 {
		t.Fatalf("after Stop: chapter=%d chapters=%v, want -1/empty", s.Chapter, s.Chapters)
	}

	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"SeekChapter": p.SeekChapter(0),
		"NextChapter": p.NextChapter(),
		"PrevChapter": p.PrevChapter(),
	} {
		if !errors.Is(err, ErrClosed) {
			t.Errorf("%s after Close = %v, want ErrClosed", name, err)
		}
	}
}

func TestSecondarySubtitlesAndPreferredLangs(t *testing.T) {
	ffmpeg := requireLibMPVAndFFmpeg(t)
	mkvPath, extSubPath := generateTestMKV(t, ffmpeg, t.TempDir())

	// PreferredAudioLangs=["jpn"] should automatically select track 2 (Japanese 880Hz)
	// instead of track 1 (English 440Hz).
	p := newTestPlayer(t, Options{
		PreferredAudioLangs: []string{"jpn", "ja"},
		PreferredSubLangs:   []string{"eng", "en"},
	})
	if err := p.Open(mkvPath, OpenOptions{Paused: true, Subtitles: []string{extSubPath}}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	waitFor(t, 8*time.Second, "japanese audio and 2 subtitle tracks", func() bool {
		s := p.Snapshot()
		return s.AudioTrackID == 2 && len(filterTracks(s.Tracks, TrackSub)) == 2
	})

	// Select primary subtitle 1 and secondary subtitle 2 simultaneously:
	// SubTrackID must remain 1 while SecondarySubTrackID becomes 2.
	if err := p.SelectSubtitleTrack(1); err != nil {
		t.Fatalf("SelectSubtitleTrack(1): %v", err)
	}
	if err := p.SelectSecondarySubtitleTrack(2); err != nil {
		t.Fatalf("SelectSecondarySubtitleTrack(2): %v", err)
	}
	waitFor(t, 4*time.Second, "dual subtitles active", func() bool {
		s := p.Snapshot()
		return s.SubTrackID == 1 && s.SecondarySubTrackID == 2 && s.SecondarySubVisible
	})

	if err := p.SetSecondarySubtitleVisible(false); err != nil {
		t.Fatalf("SetSecondarySubtitleVisible(false): %v", err)
	}
	waitFor(t, 4*time.Second, "secondary sub hidden", func() bool { return !p.Snapshot().SecondarySubVisible })

	if err := p.DisableSecondarySubtitleTrack(); err != nil {
		t.Fatalf("DisableSecondarySubtitleTrack: %v", err)
	}
	waitFor(t, 4*time.Second, "secondary sub disabled while primary remains", func() bool {
		s := p.Snapshot()
		return s.SecondarySubTrackID == 0 && s.SubTrackID == 1
	})

	if err := p.SetPreferredAudioLangs("eng", "jpn"); err != nil {
		t.Fatalf("SetPreferredAudioLangs: %v", err)
	}
	if got, _ := p.GetPropertyString("alang"); got != "eng,jpn" {
		t.Fatalf("alang = %q, want eng,jpn", got)
	}
	if err := p.SetPreferredSubLangs("zh", "en"); err != nil {
		t.Fatalf("SetPreferredSubLangs: %v", err)
	}
	if got, _ := p.GetPropertyString("slang"); got != "zh,en" {
		t.Fatalf("slang = %q, want zh,en", got)
	}

	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"SelectSecondarySubtitleTrack":  p.SelectSecondarySubtitleTrack(1),
		"DisableSecondarySubtitleTrack": p.DisableSecondarySubtitleTrack(),
		"SetSecondarySubtitleVisible":   p.SetSecondarySubtitleVisible(true),
		"SetPreferredAudioLangs":        p.SetPreferredAudioLangs("en"),
		"SetPreferredSubLangs":          p.SetPreferredSubLangs("zh"),
		"SetSubtitleCodepage":           p.SetSubtitleCodepage("auto"),
	} {
		if !errors.Is(err, ErrClosed) {
			t.Errorf("%s after Close = %v, want ErrClosed", name, err)
		}
	}
}

func TestScreenshotAndStats(t *testing.T) {
	ffmpeg := requireLibMPVAndFFmpeg(t)
	mkvPath, _ := generateTestMKV(t, ffmpeg, t.TempDir())

	p := newTestPlayer(t, Options{})
	if _, err := p.Screenshot("bogus"); err == nil {
		t.Fatal("Screenshot(bogus) succeeded, want error")
	}

	if err := p.Open(mkvPath, OpenOptions{Paused: true}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	waitFor(t, 8*time.Second, "first frame rendered", func() bool {
		w, h := p.FrameSize()
		return p.FramesRendered() > 0 && w > 0 && h > 0 && p.Snapshot().State == StatePaused
	})

	// Capture raw video screenshot and verify top RED / bottom BLUE pixels.
	img, err := p.Screenshot(ScreenshotVideo)
	if err != nil {
		t.Fatalf("Screenshot(video): %v", err)
	}
	if b := img.Bounds(); b.Dx() != 320 || b.Dy() != 240 {
		t.Fatalf("Screenshot(video) bounds = %dx%d, want 320x240", b.Dx(), b.Dy())
	}
	topC := img.RGBAAt(160, 50)
	botC := img.RGBAAt(160, 190)
	if topC.R < 180 || topC.G > 60 || topC.B > 60 || topC.A != 255 {
		t.Fatalf("Screenshot top pixel = %+v, want RED", topC)
	}
	if botC.B < 180 || botC.R > 60 || botC.G > 60 || botC.A != 255 {
		t.Fatalf("Screenshot bottom pixel = %+v, want BLUE", botC)
	}

	// Default mode (ScreenshotSubtitles) also succeeds.
	imgSub, err := p.Screenshot()
	if err != nil {
		t.Fatalf("Screenshot(default): %v", err)
	}
	if imgSub.Bounds().Empty() {
		t.Fatal("Screenshot(default) returned empty image")
	}

	// Query Stats and verify video/audio telemetry.
	st, err := p.Stats()
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	t.Logf("Stats: %+v", st)
	if st.VideoWidth != 320 || st.VideoHeight != 240 {
		t.Fatalf("Stats video size = %dx%d, want 320x240", st.VideoWidth, st.VideoHeight)
	}
	if st.VideoCodec == "" || st.AudioCodec == "" || st.FileFormat == "" {
		t.Fatalf("Stats missing format/codec metadata: %+v", st)
	}
	if st.AudioChannels != 1 || st.AudioSampleRate != 44100 {
		t.Fatalf("Stats audio = %dch %dHz, want 1ch 44100Hz", st.AudioChannels, st.AudioSampleRate)
	}
	if st.HDR {
		t.Fatalf("SDR fixture reported HDR=true (%+v)", st)
	}
	if !isHDRTransfer("pq") || !isHDRTransfer("hlg") || isHDRTransfer("bt.1886") {
		t.Fatal("isHDRTransfer classification mismatch")
	}

	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Screenshot(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Screenshot after Close = %v, want ErrClosed", err)
	}
	if _, err := p.Stats(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Stats after Close = %v, want ErrClosed", err)
	}
}

func TestParseCacheRangesAndChaptersHelpers(t *testing.T) {
	ranges := parseCacheRanges(map[string]any{
		"seekable-ranges": []any{
			map[string]any{"start": 0.0, "end": 12.5},
			map[string]any{"start": 20.0, "end": 20.0}, // zero-width skipped
			map[string]any{"start": 25.0, "end": 30.25},
		},
	})
	if len(ranges) != 2 || ranges[0].End != 12500*time.Millisecond || ranges[1].Start != 25*time.Second || ranges[1].End != 30250*time.Millisecond {
		t.Fatalf("parseCacheRanges = %+v", ranges)
	}

	chs := parseChapters([]any{
		map[string]any{"title": "Intro", "time": 0.0},
		map[string]any{"title": "Act I", "time": 90.5},
	})
	if len(chs) != 2 || chs[0].Index != 0 || chs[1].Title != "Act I" || chs[1].Start != 90500*time.Millisecond {
		t.Fatalf("parseChapters = %+v", chs)
	}
	if got := fmt.Sprintf("%s", joinLangList([]string{" jpn ", "", "en"})); got != "jpn,en" {
		t.Fatalf("joinLangList = %q, want jpn,en", got)
	}
}
