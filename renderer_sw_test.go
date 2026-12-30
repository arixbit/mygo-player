package player

import (
	"image"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/mygo-player/internal/mpv"
)

func fillNV12Split(buf *swFrameBuf, w, h int, topY, topCb, topCr, botY, botCb, botCr byte) {
	buf.ensureNV12(w, h, defaultYUVMatrix(w, h), false)
	yPlane := buf.yuv.Planes[0]
	uvPlane := buf.yuv.Planes[1]
	stride := buf.yuv.Strides[0]
	for y := range h {
		yv := topY
		if y >= h/2 {
			yv = botY
		}
		row := yPlane[y*stride : y*stride+w]
		for x := range w {
			row[x] = yv
		}
	}
	ch := (h + 1) / 2
	cw := (w + 1) / 2
	for y := range ch {
		cb, cr := topCb, topCr
		if y >= ch/2 {
			cb, cr = botCb, botCr
		}
		row := uvPlane[y*stride : y*stride+2*cw]
		for x := range cw {
			row[2*x] = cb
			row[2*x+1] = cr
		}
	}
}

func TestSWRendererDoubleBufferNV12UpdateYUV(t *testing.T) {
	r := &swRenderer{displayedIdx: -1, readyIdx: -1}

	// BT.601 limited-range YCbCr approximations:
	//   Pure Red  (255,0,0) -> Y=81, Cb=90,  Cr=240
	//   Pure Blue (0,0,255) -> Y=41, Cb=240, Cr=110
	idx0 := r.acquireWriteIndex()
	if idx0 != 0 {
		t.Fatalf("first acquireWriteIndex = %d, want 0", idx0)
	}
	fillNV12Split(&r.bufs[idx0], 64, 64, 81, 90, 240, 41, 240, 110)
	r.publishWriteIndex(idx0, 64, 64)

	p := &Player{renderer: r}
	tt := ui.NewTester(func() {
		View(p).Style(s.Size(s.Fill))
	}, 64, 64)
	tt.Frame()

	topC := tt.Image().RGBAAt(32, 16)
	botC := tt.Image().RGBAAt(32, 48)
	if topC.R < 200 || topC.G > 40 || topC.B > 40 {
		t.Fatalf("NV12 frame 1 top expected RED, got %+v", topC)
	}
	if botC.B < 200 || botC.R > 40 || botC.G > 40 {
		t.Fatalf("NV12 frame 1 bottom expected BLUE, got %+v", botC)
	}

	// Next write must use the alternate double-buffer slot so displayed slot 0
	// stays untouched while the UI holds it.
	idx1 := r.acquireWriteIndex()
	if idx1 != 1 {
		t.Fatalf("second acquireWriteIndex = %d, want 1", idx1)
	}
	fillNV12Split(&r.bufs[idx1], 64, 64, 41, 240, 110, 81, 90, 240)
	r.publishWriteIndex(idx1, 64, 64)
	p.notifyFrame()

	tt.Frame()
	topC2 := tt.Image().RGBAAt(32, 16)
	botC2 := tt.Image().RGBAAt(32, 48)
	if topC2.B < 200 || topC2.R > 40 || topC2.G > 40 {
		t.Fatalf("NV12 frame 2 top expected BLUE, got %+v", topC2)
	}
	if botC2.R < 200 || botC2.G > 40 || botC2.B > 40 {
		t.Fatalf("NV12 frame 2 bottom expected RED, got %+v", botC2)
	}
}

func TestSWRendererDoubleBufferRGBA(t *testing.T) {
	r := &swRenderer{displayedIdx: -1, readyIdx: -1}

	fillSolid := func(w, h int, cr, cg, cb byte) {
		idx := r.acquireWriteIndex()
		rgba, stride := r.bufs[idx].ensureRGBA(w, h)
		if int(stride) != 4*w || rgba.Stride != 4*w {
			t.Fatalf("stride=%d rgba.Stride=%d want %d", stride, rgba.Stride, 4*w)
		}
		if uintptr(unsafe.Pointer(&rgba.Pix[0]))%swBufAlign != 0 {
			t.Fatalf("RGBA buffer not %d-byte aligned", swBufAlign)
		}
		for i := 0; i < len(rgba.Pix); i += 4 {
			rgba.Pix[i], rgba.Pix[i+1], rgba.Pix[i+2], rgba.Pix[i+3] = cr, cg, cb, 255
		}
		r.publishWriteIndex(idx, w, h)
	}

	p := &Player{renderer: r}
	builds := 0
	tt := ui.NewTester(func() {
		builds++
		View(p).Style(s.Size(s.Fill))
	}, 64, 48)
	defer tt.Close()
	if got := tt.Image().RGBAAt(32, 24); got.R != 0 || got.G != 0 || got.B != 0 || got.A != 255 {
		t.Fatalf("before first frame expected black, got %+v", got)
	}

	fillSolid(48, 32, 255, 0, 0)
	done := make(chan struct{})
	go func() {
		p.notifyFrame()
		close(done)
	}()
	<-done
	if r.bitmap != nil || !tt.FrameRequested() {
		t.Fatal("worker must schedule the UI to consume the first frame")
	}
	tt.Frame()
	first := r.bitmap
	if first == nil {
		t.Fatal("UI did not consume the first frame")
	}
	if got := tt.Image().RGBAAt(32, 24); got.R < 220 || got.B > 20 {
		t.Fatalf("RGBA frame 1 expected RED, got %+v", got)
	}

	// Resize + color flip in second slot.
	fillSolid(64, 48, 0, 0, 255)
	p.notifyFrame()
	if w, h := r.FrameSize(); w != 64 || h != 48 {
		t.Fatalf("FrameSize = %dx%d, want 64x48", w, h)
	}
	tt.Frame()
	if got := tt.Image().RGBAAt(32, 24); got.B < 220 || got.R > 20 {
		t.Fatalf("RGBA frame 2 expected BLUE, got %+v", got)
	}
	if r.bitmap != first || builds != 1 || tt.FrameRequested() {
		t.Fatalf("bitmap reused=%v, builds=%d, pending=%v", r.bitmap == first, builds, tt.FrameRequested())
	}

	// A previous window can paint the shared bitmap, but only the newest
	// window may consume the pending frame and update that bitmap.
	current := ui.NewTester(func() { View(p).Style(s.Size(s.Fill)) }, 64, 48)
	defer current.Close()
	fillSolid(64, 48, 255, 0, 0)
	p.notifyFrame()
	if tt.FrameRequested() || !current.FrameRequested() {
		t.Fatal("frame notification must only wake the latest view")
	}
	tt.Resize(32, 24)
	if got := tt.Image().RGBAAt(16, 12); got.B < 220 || r.readyIdx < 0 {
		t.Fatalf("old view should still show blue and leave red pending: pixel=%v ready=%d", got, r.readyIdx)
	}
	current.Frame()
	tt.Resize(64, 48)
	if got := tt.Image().RGBAAt(32, 24); got.R < 220 || r.readyIdx != -1 {
		t.Fatalf("old view did not share the newly displayed red frame: pixel=%v ready=%d", got, r.readyIdx)
	}
}

func TestFillOpaqueAlpha(t *testing.T) {
	// Cover full batches, leftover pixels, and slices without aligned starts.
	for pixels := 0; pixels <= 17; pixels++ {
		pix := make([]byte, 4*pixels+1)[1:]
		for i := range pix {
			pix[i] = byte(i)
		}

		fillOpaqueAlpha(pix)

		for i, got := range pix {
			want := byte(i)
			if i%4 == 3 {
				want = 255
			}
			if got != want {
				t.Fatalf("%d pixels: byte %d = %d, want %d", pixels, i, got, want)
			}
		}
	}
}

func BenchmarkFillOpaqueAlpha4K(b *testing.B) {
	pix := make([]byte, 3840*2160*4)
	fillOpaqueAlpha(pix)
	b.SetBytes(int64(len(pix)))
	b.ReportAllocs()
	for b.Loop() {
		fillOpaqueAlpha(pix)
	}
}

func TestSWColorSpaceAndRenderSizeCap(t *testing.T) {
	cases := []struct {
		in   string
		want ui.YUVMatrix
		ok   bool
	}{
		{"bt.601", ui.BT601, true},
		{"smpte-170m", ui.BT601, true},
		{"bt.709", ui.BT709, true},
		{"BT.2020-NCL", ui.BT2020, true},
		{"auto", 0, false},
		{"", 0, false},
	}
	for _, tc := range cases {
		got, ok := parseMPVColorMatrix(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseMPVColorMatrix(%q) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
	if !parseMPVColorLevels("full") || !parseMPVColorLevels("PC") || parseMPVColorLevels("limited") || parseMPVColorLevels("") {
		t.Fatal("parseMPVColorLevels returned unexpected range")
	}

	r := &swRenderer{displayedIdx: -1, readyIdx: -1}
	m, full := r.resolveColorSpace(640, 360)
	if m != ui.BT601 || full {
		t.Fatalf("default SD color space = (%v, %v), want (BT601, false)", m, full)
	}
	r.SetColorSpace(ui.BT2020, true, true)
	m, full = r.resolveColorSpace(640, 360)
	if m != ui.BT2020 || !full {
		t.Fatalf("explicit color space = (%v, %v), want (BT2020, true)", m, full)
	}

	// Automatic sizing uses the source once known. An explicit cap can still
	// request a larger buffer, for example for high-resolution subtitles.
	sizeCases := []struct {
		name        string
		target, vid renderSize
		maxDim      int
		want        renderSize
	}{
		{"small viewport untouched", renderSize{320, 240}, renderSize{640, 480}, 0, renderSize{320, 240}},
		{"SD on 4K", renderSize{3840, 2160}, renderSize{640, 360}, 0, renderSize{640, 360}},
		{"720p on 4K", renderSize{3840, 2160}, renderSize{1280, 720}, 0, renderSize{1280, 720}},
		{"unknown source", renderSize{3840, 2160}, renderSize{}, 0, renderSize{1920, 1080}},
		{"explicit upscale", renderSize{3840, 2160}, renderSize{640, 360}, 1920, renderSize{1920, 1080}},
		{"4K video keeps 4K", renderSize{3840, 2160}, renderSize{3840, 2160}, 0, renderSize{3840, 2160}},
		{"4K video explicit 1080p cap", renderSize{3840, 2160}, renderSize{3840, 2160}, 1920, renderSize{1920, 1080}},
		{"uncapped (-1) keeps 4K for 720p", renderSize{3840, 2160}, renderSize{1280, 720}, -1, renderSize{3840, 2160}},
		{"square HiDPI preserves 1:1", renderSize{2400, 2400}, renderSize{1280, 720}, 0, renderSize{1280, 1280}},
	}
	for _, tc := range sizeCases {
		got := capRenderSize(tc.target, tc.vid, tc.maxDim, true)
		if got != tc.want {
			t.Errorf("%s: capRenderSize(%+v, %+v, %d) = %+v, want %+v", tc.name, tc.target, tc.vid, tc.maxDim, got, tc.want)
		}
	}
}

func TestRenderWorkerSourceSize(t *testing.T) {
	for _, software := range []bool{false, true} {
		r := &renderWorker{software: software}
		r.SetViewportSize(5120, 2880)
		r.SetVideoSize(1280, 720)
		if got := r.targetSize(); got != (renderSize{1280, 720}) {
			t.Errorf("software=%v: 720p on 5K = %v", software, got)
		}
		r.SetViewportSize(10240, 5760)
		if got := r.targetSize(); got != (renderSize{1280, 720}) {
			t.Errorf("software=%v: aspect changed at the safety limit: %v", software, got)
		}
		r.SetViewportSize(5120, 2880)
		r.SetVideoSize(3840, 2160)
		if got := r.targetSize(); got != (renderSize{3840, 2160}) {
			t.Errorf("software=%v: 4K on 5K = %v", software, got)
		}
		r.SetViewportSize(0, 0)
		if got := r.targetSize(); got != (renderSize{3840, 2160}) {
			t.Errorf("software=%v: native size = %v", software, got)
		}
		r.SetViewportSize(2160, 3840)
		r.SetVideoSize(540, 960)
		if got := r.targetSize(); got != (renderSize{540, 960}) {
			t.Errorf("software=%v: portrait = %v", software, got)
		}
	}
}

// TestIntegrationSWRendererRealLibmpv verifies the exact Windows SW rendering
// path (MPV_RENDER_API_TYPE_SW + NV12 probe / RGBA fallback + double-buffered
// ui.Bitmap + singleton update callback) against a real libmpv library on both
// macOS and Windows.
func TestIntegrationSWRendererRealLibmpv(t *testing.T) {
	subtitlePixels := func(rgba *image.RGBA) int {
		// Scan lower third where SRT subtitle renders over solid BLUE (0,0,255).
		count := 0
		for y := 160; y < 240; y++ {
			for x := 20; x < 300; x++ {
				c := rgba.RGBAAt(x, y)
				if c.R >= 180 && c.G >= 180 && c.B >= 180 && c.A == 255 {
					count++
				}
			}
		}
		return count
	}
	ffmpeg := requireLibMPVAndFFmpeg(t)
	tmp := t.TempDir()
	mkvPath, _ := generateTestMKV(t, ffmpeg, tmp)

	for cycle := range 2 {
		client, err := mpv.Create()
		if err != nil {
			t.Fatalf("cycle %d: mpv.Create: %v", cycle, err)
		}
		for _, kv := range [][2]string{
			{"vo", "libmpv"},
			{"vid", "auto"},
			{"sid", "1"},
			{"idle", "yes"},
			{"config", "no"},
			{"osd-level", "0"},
			{"hwdec", string(HWDecAutoCopy)},
			{"ao", "null"},
			{"keep-open", "yes"},
		} {
			if err := client.SetOptionString(kv[0], kv[1]); err != nil {
				client.TerminateDestroy()
				t.Fatalf("cycle %d: set option %s=%s: %v", cycle, kv[0], kv[1], err)
			}
		}
		if err := client.RequestLogMessages("warn"); err != nil {
			client.TerminateDestroy()
			t.Fatalf("cycle %d: RequestLogMessages: %v", cycle, err)
		}
		if err := client.Initialize(); err != nil {
			client.TerminateDestroy()
			t.Fatalf("cycle %d: mpv.Initialize: %v", cycle, err)
		}

		// Drain mpv events in background to catch OSD/subtitle rendering warnings.
		var osdFailed atomic.Bool
		evStop := make(chan struct{})
		evDone := make(chan struct{})
		go func() {
			defer close(evDone)
			for {
				select {
				case <-evStop:
					return
				default:
				}
				ev := client.WaitEvent(0.05)
				if ev == nil || ev.ID == mpv.EventNone {
					continue
				}
				if ev.ID == mpv.EventShutdown {
					return
				}
				if ev.ID == mpv.EventLogMessage && ev.Data != nil {
					lm := (*mpv.LogMessageEvent)(ev.Data)
					prefix, text := mpv.GoString(lm.Prefix), mpv.GoString(lm.Text)
					t.Logf("cycle %d [mpv:%s:%s] %s", cycle, mpv.GoString(lm.Level), prefix, text)
					if prefix == "osd" && contains(text, "Failed rendering OSD") {
						osdFailed.Store(true)
					}
				}
			}
		}()
		stopEvents := func() {
			close(evStop)
			client.Wakeup()
			<-evDone
		}

		p := &Player{}
		var frameNotifies atomic.Uint64
		r, err := newSWRenderer(client, func() {
			frameNotifies.Add(1)
			p.notifyFrame()
		}, p.reportRenderError)
		if err != nil {
			stopEvents()
			client.TerminateDestroy()
			t.Fatalf("cycle %d: newSWRenderer: %v", cycle, err)
		}

		p.renderer = r
		r.SetViewportSize(320, 240)
		if err := client.Command("loadfile", mkvPath, "replace"); err != nil {
			r.Close()
			stopEvents()
			client.TerminateDestroy()
			t.Fatalf("cycle %d: loadfile: %v", cycle, err)
		}

		// Wait until playback has actually loaded and decoded frames (not just
		// an initial idle clear frame).
		waitFor(t, 8*time.Second, "SW renderer decoded video frame", func() bool {
			w, h := r.FrameSize()
			dur, err := client.GetPropertyFloat64("duration")
			return err == nil && dur > 0 && r.FramesRendered() > 2 && frameNotifies.Load() > 2 && w == 320 && h == 240
		})
		t.Logf("cycle %d: swRenderer activeFormat=%s frames=%d",
			cycle, swFormatMode(r.activeFormat.Load()), r.FramesRendered())

		// Inspect raw SW buffer bytes before UI compositing to verify R,G,B,A
		// directly AND verify embedded SRT subtitles are actually blended onto
		// the lower blue region (non-blue bright text pixels, no OSD warning).
		var subPixels int
		r.frameMu.Lock()
		inspectIdx := r.readyIdx
		if inspectIdx < 0 {
			inspectIdx = r.displayedIdx
		}
		if inspectIdx >= 0 && r.bufs[inspectIdx].rgba != nil {
			rgba := r.bufs[inspectIdx].rgba
			rawTop := rgba.RGBAAt(160, 50)
			rawBot := rgba.RGBAAt(160, 140)
			t.Logf("cycle %d: raw SW RGBA top=%+v bot=%+v", cycle, rawTop, rawBot)
			subPixels = subtitlePixels(rgba)
		}
		r.frameMu.Unlock()
		t.Logf("cycle %d: detected %d bright subtitle pixels in lower third", cycle, subPixels)

		tt := ui.NewTester(func() {
			View(p).Style(s.Size(s.Fill))
		}, 320, 240)
		tt.Frame()
		img := tt.Image()
		topC := img.RGBAAt(160, 50)
		botC := img.RGBAAt(160, 140)
		if topC.R < 180 || topC.G > 60 || topC.B > 60 {
			r.Close()
			stopEvents()
			client.TerminateDestroy()
			t.Fatalf("cycle %d: SW renderer top expected RED, got %+v", cycle, topC)
		}
		if botC.B < 180 || botC.R > 60 || botC.G > 60 {
			r.Close()
			stopEvents()
			client.TerminateDestroy()
			t.Fatalf("cycle %d: SW renderer bottom expected BLUE, got %+v", cycle, botC)
		}
		if osdFailed.Load() {
			r.Close()
			stopEvents()
			client.TerminateDestroy()
			t.Fatalf("cycle %d: libmpv reported 'Failed rendering OSD' (subtitles failed to blend)", cycle)
		}
		if shown := subtitlePixels(img); subPixels == 0 || shown == 0 {
			r.Close()
			stopEvents()
			client.TerminateDestroy()
			t.Fatalf("cycle %d: missing embedded subtitle pixels in lower third: raw=%d view=%d", cycle, subPixels, shown)
		}

		// Pause and verify viewport resize re-renders cleanly into the new size.
		if err := client.SetPropertyFlag("pause", true); err != nil {
			r.Close()
			stopEvents()
			client.TerminateDestroy()
			t.Fatalf("cycle %d: pause: %v", cycle, err)
		}
		tt.Resize(640, 480)
		waitFor(t, 4*time.Second, "SW renderer resize 640x480", func() bool {
			w, h := r.FrameSize()
			if w != 640 || h != 480 {
				return false
			}
			tt.Frame()
			w, h = r.bitmap.Size()
			return w == 640 && h == 480 && tt.Image().RGBAAt(320, 100).R >= 180
		})

		// Regression guard for mpv 7a94ec57: non-square video rotated 90/270
		// must render cleanly on MPV_RENDER_API_TYPE_SW without hitting
		// mp_image_crop's assertion (x1 <= img->w && y1 <= img->h).
		for _, rot := range []string{"90", "270", "0"} {
			before := r.FramesRendered()
			if err := client.SetPropertyString("video-rotate", rot); err != nil {
				r.Close()
				stopEvents()
				client.TerminateDestroy()
				t.Fatalf("cycle %d: set video-rotate=%s: %v", cycle, rot, err)
			}
			r.RequestRedraw()
			waitFor(t, 4*time.Second, "SW renderer frame after rotate "+rot, func() bool {
				return r.FramesRendered() > before
			})
		}

		tt.Close()
		r.Close()
		stopEvents()
		client.TerminateDestroy()
	}
}
