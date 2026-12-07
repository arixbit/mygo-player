package player

import (
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/arixbit/mygo-player/internal/mpv"
	"github.com/egoist/mygo/ui"
)

func openBenchPlayer4K(b *testing.B, opts Options) *Player {
	b.Helper()
	clip := os.Getenv("MYGO_PERF_FIXTURE")
	if clip == "" {
		b.Skip("set MYGO_PERF_FIXTURE to a local 3840x2160 video")
	}
	if !filepath.IsAbs(clip) {
		b.Fatal("MYGO_PERF_FIXTURE must be an absolute path")
	}
	disabled := false
	if opts.AudioOutput == "" {
		opts.AudioOutput = "null"
	}
	opts.PreventSleep = &disabled
	opts.PauseOnLockScreen = &disabled

	p, err := New(opts)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := p.Close(); err != nil {
			b.Error(err)
		}
	})
	if err := p.Open(clip, OpenOptions{Paused: true}); err != nil {
		b.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for p.FramesRendered() == 0 || p.Snapshot().State != StatePaused {
		if s := p.Snapshot(); s.Err != nil {
			b.Fatal(s.Err)
		}
		if time.Now().After(deadline) {
			b.Fatal("timed out waiting for first paused frame")
		}
		time.Sleep(time.Millisecond)
	}
	return p
}

// BenchmarkSnapshot measures Player.Snapshot() with realistic media metadata
// (tracks, chapters, cached ranges), called on every UI render tick.
func BenchmarkSnapshot(b *testing.B) {
	p := &Player{
		snap: Snapshot{
			State:        StatePlaying,
			Position:     42 * time.Second,
			Duration:     2 * time.Hour,
			Volume:       80,
			Speed:        1.0,
			VideoWidth:   3840,
			VideoHeight:  2160,
			CurrentHWDec: "videotoolbox",
			MediaTitle:   "Big Buck Bunny 4K",
			Tracks: []Track{
				{ID: 1, Type: TrackVideo, Codec: "hevc", Width: 3840, Height: 2160, FPS: 60, Selected: true},
				{ID: 1, Type: TrackAudio, Lang: "jpn", Title: "Japanese 5.1", Codec: "aac", Channels: 6, SampleRate: 48000, Selected: true},
				{ID: 2, Type: TrackAudio, Lang: "eng", Title: "English 5.1", Codec: "aac", Channels: 6, SampleRate: 48000},
				{ID: 1, Type: TrackSub, Lang: "zh", Title: "Simplified Chinese", Codec: "ass", Selected: true},
				{ID: 2, Type: TrackSub, Lang: "eng", Title: "English", Codec: "srt"},
				{ID: 3, Type: TrackSub, Lang: "jpn", Title: "Japanese", Codec: "ass"},
			},
			Chapters: []Chapter{
				{Index: 0, Title: "Opening", Start: 0},
				{Index: 1, Title: "Part A", Start: 90 * time.Second},
				{Index: 2, Title: "Part B", Start: 12 * time.Minute},
				{Index: 3, Title: "Ending", Start: 22 * time.Minute},
			},
			CachedRanges: []CacheRange{
				{Start: 0, End: 120 * time.Second},
				{Start: 125 * time.Second, End: 300 * time.Second},
			},
		},
	}

	b.ReportAllocs()
	for b.Loop() {
		s := p.Snapshot()
		if len(s.Tracks) != 6 {
			b.Fatal("unexpected tracks")
		}
	}
}

func BenchmarkSnapshotParallel(b *testing.B) {
	p := &Player{
		snap: Snapshot{
			State: StatePlaying,
			Tracks: []Track{
				{ID: 1, Type: TrackVideo, Codec: "hevc", Selected: true},
				{ID: 1, Type: TrackAudio, Lang: "jpn", Selected: true},
				{ID: 1, Type: TrackSub, Lang: "zh", Selected: true},
			},
			Chapters: []Chapter{
				{Index: 0, Title: "Opening", Start: 0},
				{Index: 1, Title: "Main", Start: 90 * time.Second},
			},
			CachedRanges: []CacheRange{{Start: 0, End: 120 * time.Second}},
		},
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			s := p.Snapshot()
			if s.State != StatePlaying {
				b.Error("unexpected state")
			}
		}
	})
}

func BenchmarkSnapshotNoSlicesParallel(b *testing.B) {
	p := &Player{
		snap: Snapshot{
			State:        StatePlaying,
			Position:     42 * time.Second,
			Duration:     2 * time.Hour,
			VideoWidth:   3840,
			VideoHeight:  2160,
			CurrentHWDec: "videotoolbox",
		},
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			s := p.Snapshot()
			if s.State != StatePlaying {
				b.Error("unexpected state")
			}
		}
	})
}

func BenchmarkCurrentHWDecParallel(b *testing.B) {
	p := &Player{
		snap: Snapshot{
			State:        StatePlaying,
			CurrentHWDec: "videotoolbox",
			Tracks: []Track{
				{ID: 1, Type: TrackVideo, Selected: true},
				{ID: 1, Type: TrackAudio, Lang: "jpn", Selected: true},
				{ID: 1, Type: TrackSub, Lang: "zh", Selected: true},
			},
			Chapters:     []Chapter{{Index: 0, Title: "Opening"}},
			CachedRanges: []CacheRange{{Start: 0, End: 120 * time.Second}},
		},
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if p.CurrentHWDec() != "videotoolbox" {
				b.Error("unexpected hwdec")
			}
		}
	})
}

// BenchmarkHandlePropertyChangeTimePos measures the hot event-loop path
// for throttled time-pos updates (~30-60 Hz during playback).
func BenchmarkHandlePropertyChangeTimePos(b *testing.B) {
	p := &Player{
		fileLoaded: true,
		snap:       Snapshot{State: StatePlaying},
	}
	p.lastNotify.Store(time.Now().Add(time.Hour).UnixNano()) // stay throttled
	pos := 12.345
	ep := mpv.EventProperty{
		Format: mpv.FormatDouble,
		Data:   unsafe.Pointer(&pos),
	}
	b.ReportAllocs()
	for b.Loop() {
		pos += 0.016
		p.handlePropertyChange(propTimePos, &ep)
	}
}

// BenchmarkStats4K measures Player.Stats() against a real loaded 4K media instance.
func BenchmarkStats4K(b *testing.B) {
	p := openBenchPlayer4K(b, Options{})
	st, err := p.Stats()
	if err != nil || st.VideoWidth != 3840 {
		b.Fatalf("initial Stats failed: %+v err=%v", st, err)
	}
	b.ReportAllocs()
	for b.Loop() {
		st, err := p.Stats()
		if err != nil || st.VideoWidth != 3840 {
			b.Fatalf("Stats failed: %+v err=%v", st, err)
		}
	}
}

// BenchmarkSWRender4KFrame measures real libmpv MPV_RENDER_API_TYPE_SW frame rendering at 4K.
func BenchmarkSWRender4KFrame(b *testing.B) {
	clip := os.Getenv("MYGO_PERF_FIXTURE")
	if clip == "" {
		b.Skip("set MYGO_PERF_FIXTURE to a local 3840x2160 video")
	}
	client, err := mpv.Create()
	if err != nil {
		b.Fatal(err)
	}
	defer client.TerminateDestroy()
	for _, kv := range [][2]string{
		{"vo", "libmpv"},
		{"vid", "auto"},
		{"idle", "yes"},
		{"config", "no"},
		{"osd-level", "0"},
		{"hwdec", string(HWDecAutoCopy)},
		{"ao", "null"},
		{"keep-open", "yes"},
		{"pause", "yes"},
	} {
		if err := client.SetOptionString(kv[0], kv[1]); err != nil {
			b.Fatal(err)
		}
	}
	if err := client.Initialize(); err != nil {
		b.Fatal(err)
	}
	adv := int32(1)
	createParams := []mpv.RenderParam{
		{Type: mpv.RenderParamAPIType, Data: unsafe.Pointer(&apiTypeSW[0])},
		{Type: mpv.RenderParamAdvancedControl, Data: unsafe.Pointer(&adv)},
		{Type: mpv.RenderParamInvalid},
	}
	rctx, err := mpv.NewRenderContext(client, createParams)
	if err != nil {
		b.Fatal(err)
	}
	defer rctx.Free()

	if err := client.Command("loadfile", clip, "replace"); err != nil {
		b.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		ev := client.WaitEvent(0.01)
		if ev != nil && ev.ID == mpv.EventFileLoaded {
			break
		}
		if time.Now().After(deadline) {
			b.Fatal("timeout loading clip")
		}
	}
	// Wait for first decoded frame.
	var buf swFrameBuf
	pixelFmt := probeSWFormat(rctx)
	b.Logf("SW renderer probed pixelFmt=%s", pixelFmt)
	for {
		if (rctx.Update() & mpv.RenderUpdateFrame) != 0 {
			if pixelFmt == swFormatNV12 {
				if err := renderSWNV12(rctx, &buf, 3840, 2160, ui.BT709, false, false); err != nil {
					pixelFmt = swFormatRGBA
					_ = renderSWRGBA(rctx, &buf, 3840, 2160, false)
				}
			} else {
				_ = renderSWRGBA(rctx, &buf, 3840, 2160, false)
			}
			rctx.ReportSwap()
			break
		}
		if time.Now().After(deadline) {
			b.Fatal("timeout waiting for first SW frame")
		}
		time.Sleep(time.Millisecond)
	}
	b.Logf("SW renderer active pixelFmt=%s", pixelFmt)

	b.SetBytes(3840 * 2160 * 4)
	b.ReportAllocs()
	for b.Loop() {
		if pixelFmt == swFormatNV12 {
			if err := renderSWNV12(rctx, &buf, 3840, 2160, ui.BT709, false, false); err != nil {
				b.Fatal(err)
			}
		} else {
			if err := renderSWRGBA(rctx, &buf, 3840, 2160, false); err != nil {
				b.Fatal(err)
			}
		}
		rctx.ReportSwap()
	}
}

// BenchmarkScreenshot4KModes measures Screenshot across video/subtitles/window.
func BenchmarkScreenshot4KModes(b *testing.B) {
	p := openBenchPlayer4K(b, Options{})
	p.SetRenderSize(3840, 2160)
	// Wait for resize render
	before := p.FramesRendered()
	p.renderer.RequestRedraw()
	deadline := time.Now().Add(5 * time.Second)
	for p.FramesRendered() == before && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	for _, mode := range []ScreenshotMode{ScreenshotVideo, ScreenshotSubtitles, ScreenshotWindow} {
		b.Run(string(mode), func(b *testing.B) {
			img, err := p.Screenshot(mode)
			if err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(len(img.Pix)))
			b.ReportAllocs()
			for b.Loop() {
				img, err := p.Screenshot(mode)
				if err != nil || len(img.Pix) == 0 {
					b.Fatalf("Screenshot(%s) failed: %v", mode, err)
				}
			}
		})
	}

	// Uncached / Cold-path comparison: force cache invalidation every iteration
	// to prove true live-frame speedup separately from paused-frame caching.
	for _, mode := range []ScreenshotMode{ScreenshotVideo, ScreenshotWindow} {
		b.Run("uncached_"+string(mode), func(b *testing.B) {
			img, err := p.Screenshot(mode)
			if err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(len(img.Pix)))
			b.ReportAllocs()
			for b.Loop() {
				p.visualGen.Add(1)
				img, err := p.Screenshot(mode)
				if err != nil || len(img.Pix) == 0 {
					b.Fatalf("Screenshot(%s) failed: %v", mode, err)
				}
			}
		})
	}
}

// BenchmarkTrackDisplayName measures track display label generation.
func BenchmarkTrackDisplayName(b *testing.B) {
	tracks := []Track{
		{ID: 1, Type: TrackAudio, Lang: "jpn", Title: "Japanese 5.1 DTS-HD"},
		{ID: 2, Type: TrackSub, Lang: "zh-CN", Title: "Simplified Chinese", Forced: true},
		{ID: 3, Type: TrackSub, Lang: "eng", External: true, ExternalFilename: "https://cdn.example.com/subs/movie.en.srt?token=secret"},
		{ID: 4, Type: TrackSub, Lang: "und"},
	}
	b.ReportAllocs()
	for b.Loop() {
		for i := range tracks {
			_ = tracks[i].DisplayName()
		}
	}
}

// BenchmarkSplitHTTPHeaders measures header sanitization and splitting on Open.
func BenchmarkSplitHTTPHeaders(b *testing.B) {
	headers := map[string]string{
		"Authorization":   "Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig",
		"User-Agent":      "MyApp/2.0",
		"Referer":         "https://example.com/watch/123",
		"X-Custom-Header": "value-123",
		"Cookie":          "session=abcdef123456",
	}
	b.ReportAllocs()
	for b.Loop() {
		fields, _, _ := splitHTTPHeaders(headers, "", "")
		if len(fields) != 3 {
			b.Fatal("unexpected fields")
		}
	}
}
