package player

import (
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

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

	tt := ui.NewTester(func(c *ui.Context) {
		ui.Image(c, r.ImageSource()).Fill().Fit(ui.FillBox)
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

	fillSolid(48, 32, 255, 0, 0)
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Image(c, r.ImageSource()).Fill().Fit(ui.FillBox)
	}, 64, 48)
	tt.Frame()
	if got := tt.Image().RGBAAt(32, 24); got.R < 220 || got.B > 20 {
		t.Fatalf("RGBA frame 1 expected RED, got %+v", got)
	}

	// Resize + color flip in second slot.
	fillSolid(64, 48, 0, 0, 255)
	if w, h := r.FrameSize(); w != 64 || h != 48 {
		t.Fatalf("FrameSize = %dx%d, want 64x48", w, h)
	}
	tt.Frame()
	if got := tt.Image().RGBAAt(32, 24); got.B < 220 || got.R > 20 {
		t.Fatalf("RGBA frame 2 expected BLUE, got %+v", got)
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

	// Auto SW cap scales 4K HiDPI viewport down to 1080p for 720p video while
	// preserving aspect ratio, keeps native 4K for 4K video, and respects explicit
	// or uncapped overrides.
	sizeCases := []struct {
		name        string
		target, vid renderSize
		maxDim      int
		want        renderSize
	}{
		{"small viewport untouched", renderSize{640, 480}, renderSize{320, 240}, 0, renderSize{640, 480}},
		{"720p on 4K capped to 1080p", renderSize{3840, 2160}, renderSize{1280, 720}, 0, renderSize{1920, 1080}},
		{"4K video keeps 4K", renderSize{3840, 2160}, renderSize{3840, 2160}, 0, renderSize{3840, 2160}},
		{"4K video explicit 1080p cap", renderSize{3840, 2160}, renderSize{3840, 2160}, 1920, renderSize{1920, 1080}},
		{"uncapped (-1) keeps 4K for 720p", renderSize{3840, 2160}, renderSize{1280, 720}, -1, renderSize{3840, 2160}},
		{"square HiDPI preserves 1:1", renderSize{2400, 2400}, renderSize{1280, 720}, 0, renderSize{1920, 1920}},
	}
	for _, tc := range sizeCases {
		got := capSWRenderSize(tc.target, tc.vid, tc.maxDim)
		if got != tc.want {
			t.Errorf("%s: capSWRenderSize(%+v, %+v, %d) = %+v, want %+v", tc.name, tc.target, tc.vid, tc.maxDim, got, tc.want)
		}
	}
}

// TestIntegrationSWRendererRealLibmpv verifies the exact Windows SW rendering
// path (MPV_RENDER_API_TYPE_SW + NV12 probe / RGBA fallback + double-buffered
// ui.Bitmap + singleton update callback) against a real libmpv library on both
// macOS and Windows.
func TestIntegrationSWRendererRealLibmpv(t *testing.T) {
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

		var frameNotifies atomic.Uint64
		r, err := newSWRenderer(client, func() {
			frameNotifies.Add(1)
		})
		if err != nil {
			stopEvents()
			client.TerminateDestroy()
			t.Fatalf("cycle %d: newSWRenderer: %v", cycle, err)
		}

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
			// Scan lower third where SRT subtitle renders over solid BLUE (0,0,255).
			for y := 160; y < 240; y++ {
				for x := 20; x < 300; x++ {
					c := rgba.RGBAAt(x, y)
					if c.R >= 180 && c.G >= 180 && c.B >= 180 && c.A == 255 {
						subPixels++
					}
				}
			}
		}
		r.frameMu.Unlock()
		t.Logf("cycle %d: detected %d bright subtitle pixels in lower third", cycle, subPixels)

		tt := ui.NewTester(func(c *ui.Context) {
			ui.Image(c, r.ImageSource()).Fill().Fit(ui.Contain).Background(ui.RGB(0, 0, 0))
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
		if subPixels == 0 {
			r.Close()
			stopEvents()
			client.TerminateDestroy()
			t.Fatalf("cycle %d: expected embedded subtitle pixels blended in lower third, got 0", cycle)
		}

		// Pause and verify viewport resize re-renders cleanly into the new size.
		if err := client.SetPropertyFlag("pause", true); err != nil {
			r.Close()
			stopEvents()
			client.TerminateDestroy()
			t.Fatalf("cycle %d: pause: %v", cycle, err)
		}
		r.SetViewportSize(640, 480)
		waitFor(t, 4*time.Second, "SW renderer resize 640x480", func() bool {
			w, h := r.FrameSize()
			return w == 640 && h == 480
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

		r.Close()
		stopEvents()
		client.TerminateDestroy()
	}
}
