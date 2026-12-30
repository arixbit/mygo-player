package player

import (
	"image"
	"image/color"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/native"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type stubRenderer struct {
	mu            sync.Mutex
	src           ui.ImageSource
	viewportW     int
	viewportH     int
	viewportCalls int
	videoW        int
	videoH        int
	redrawCalls   int
	frames        uint64
	closed        bool
}

func (s *stubRenderer) SetViewportSize(w, h int) bool {
	s.mu.Lock()
	changed := s.viewportW != w || s.viewportH != h
	s.viewportW = w
	s.viewportH = h
	s.viewportCalls++
	s.mu.Unlock()
	return changed
}

func (s *stubRenderer) SetVideoSize(w, h int) {
	s.mu.Lock()
	s.videoW = w
	s.videoH = h
	s.mu.Unlock()
}

func (s *stubRenderer) RequestRedraw() {
	s.mu.Lock()
	s.redrawCalls++
	s.mu.Unlock()
}

func (s *stubRenderer) FramesRendered() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.frames
}

func (s *stubRenderer) FrameSize() (w, h int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.videoW, s.videoH
}

func (s *stubRenderer) ImageSource() ui.ImageSource {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.src
}

func (s *stubRenderer) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

func (s *stubRenderer) setSource(src ui.ImageSource, w, h int) {
	s.mu.Lock()
	s.src = src
	s.videoW = w
	s.videoH = h
	s.frames++
	s.mu.Unlock()
}

func (s *stubRenderer) lastViewport() (w, h, calls int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.viewportW, s.viewportH, s.viewportCalls
}

type pacedTestRenderer struct {
	stubRenderer
	cadence iosFrameCadence
	now     time.Time
}

func (r *pacedTestRenderer) needsWindowFrame() bool { return r.now.Before(r.cadence.until) }

func TestViewSamplesHighRateVideoBetweenNotifications(t *testing.T) {
	const tick = time.Second / 60
	r := &pacedTestRenderer{now: time.Unix(1, 0)}
	p := &Player{renderer: r, snap: Snapshot{State: StatePlaying}}
	hidden := ui.NewSignal(false)
	tt := ui.NewTester(func() { View(p).Style(style.Size(style.Fill)).Hidden(hidden) }, 8, 8)

	for i := range 61 {
		r.now = r.now.Add(tick)
		r.cadence.presented(r.now)
		want := color.RGBA{R: uint8(i + 1), A: 255}
		r.setSource(makeSplitBitmap(8, 8, want, want), 8, 8)
		if i < 2 || i%3 == 0 {
			p.notifyFrame()
		}
		tt.Advance(tick)
		if got := tt.Image().RGBAAt(4, 4); got != want {
			t.Fatalf("refresh %d showed %+v, want %+v", i, got, want)
		}
	}

	r.now = r.now.Add(3 * tick)
	tt.Advance(tick)
	if tt.FrameRequested() {
		t.Fatal("stalled producer kept requesting window frames")
	}

	for range 2 {
		r.now = r.now.Add(tick)
		r.cadence.presented(r.now)
		p.notifyFrame()
		tt.Advance(tick)
	}
	if !tt.FrameRequested() {
		t.Fatal("window did not resume sampling when surfaces arrived again")
	}
	hidden.Set(true)
	p.notifyFrame()
	tt.Advance(tick)
	if tt.FrameRequested() {
		t.Fatal("hidden video kept requesting window frames")
	}
	hidden.Set(false)
	for _, state := range []State{StatePaused, StateBuffering} {
		p.snap.State = state
		p.publishSnapLocked()
		p.notifyFrame()
		tt.Advance(tick)
		if tt.FrameRequested() {
			t.Fatalf("window still animating while %v", state)
		}
	}
	// Slow video continues to sample on individual Present notifications.
	p.snap.State = StatePlaying
	p.publishSnapLocked()
	for range 4 {
		r.now = r.now.Add(time.Second / 24)
		r.cadence.presented(r.now)
		p.notifyFrame()
		tt.Advance(time.Second / 24)
	}
	if tt.FrameRequested() {
		t.Fatal("24 fps video kept requesting window frames")
	}
}

func makeSplitBitmap(w, h int, top, bottom color.RGBA) *ui.Bitmap {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		c := top
		if y >= h/2 {
			c = bottom
		}
		for x := range w {
			img.SetRGBA(x, y, c)
		}
	}
	return ui.NewBitmap(img)
}

func TestViewNilPlayer(t *testing.T) {
	tt := ui.NewTester(func() {
		View(nil).Style(style.Size(style.Fill))
	}, 120, 80)
	tt.Frame()

	img := tt.Image()
	if img == nil {
		t.Fatal("tt.Image() returned nil")
	}
	if b := img.Bounds(); b.Dx() != 120 || b.Dy() != 80 {
		t.Fatalf("rendered bounds = %dx%d, want 120x80", b.Dx(), b.Dy())
	}
	for _, pt := range [][2]int{{0, 0}, {60, 40}, {119, 79}} {
		got := img.RGBAAt(pt[0], pt[1])
		if got.R != 0 || got.G != 0 || got.B != 0 || got.A != 255 {
			t.Fatalf("pixel (%d,%d) = %+v, want opaque black (0,0,0,255)", pt[0], pt[1], got)
		}
	}
}

func TestViewBindsInvalidateHook(t *testing.T) {
	stub := &stubRenderer{}
	p := &Player{
		renderer: stub,
		snap:     Snapshot{State: StatePlaying},
	}

	tt := ui.NewTester(func() {
		View(p).Style(style.Size(style.Fill))
	}, 160, 120)
	tt.Frame()

	p.mu.RLock()
	hasInv := p.invalidate != nil
	p.mu.RUnlock()
	if !hasInv {
		t.Fatal("expected View to bind view repaint hook onto Player")
	}
	if tt.FrameRequested() {
		t.Fatal("expected FrameRequested() == false immediately after Frame()")
	}

	p.notifyFrame()
	if !tt.FrameRequested() {
		t.Fatal("expected p.notifyFrame() to trigger view repaint (FrameRequested() == true)")
	}

	tt.Frame()
	if tt.FrameRequested() {
		t.Fatal("expected FrameRequested() == false after settling invalidated frame")
	}
}

func TestViewCleanupAndReplacement(t *testing.T) {
	r := &stubRenderer{}
	p := &Player{renderer: r}
	view := func() { View(p).Style(style.Size(style.Fill)) }
	old := ui.NewTester(view, 8, 8)
	stale := p.invalidate
	stale() // queued before replacement
	current := ui.NewTester(view, 16, 16)
	old.Frame()
	if w, h, _ := r.lastViewport(); w != 16 || h != 16 {
		t.Fatalf("queued callback restored stale viewport %dx%d", w, h)
	}
	old.Resize(12, 12)
	if w, h, _ := r.lastViewport(); w != 16 || h != 16 {
		t.Fatalf("old resize restored stale viewport %dx%d", w, h)
	}
	old.Close()
	stale()
	if old.FrameRequested() {
		t.Fatal("detached callback posted to old window")
	}
	p.notifyFrame()
	if !current.FrameRequested() {
		t.Fatal("old cleanup detached the new window")
	}
	current.Frame()
	last := p.invalidate
	current.Close()
	if p.invalidate != nil {
		t.Fatal("closed window left its repaint hook on the player")
	}
	last()
	p.notifyFrame()
	if current.FrameRequested() {
		t.Fatal("notification posted after cleanup")
	}
}

type windowTextureRenderer struct {
	stubRenderer
	tex   *native.Texture
	reads int
}

func (r *windowTextureRenderer) needsWindowFrame() bool { return true }

func (r *windowTextureRenderer) windowImageSource() ui.ImageSource {
	r.reads++
	return r.tex
}

func TestViewSamplesWindowTexture(t *testing.T) {
	// As on iOS, the window source differs from the public ImageSource.
	// Clear wakes only watchers registered through Texture.Frame.
	r := &windowTextureRenderer{tex: native.NewTexture()}
	p := &Player{renderer: r}
	tt := ui.NewTester(func() { View(p).Style(style.Size(style.Fill)) }, 8, 8)
	defer tt.Close()
	for range 2 {
		if tt.FrameRequested() {
			t.Fatal("idle texture kept the window awake")
		}
		r.tex.Clear()
		if !tt.FrameRequested() {
			t.Fatal("window texture was not sampled")
		}
		tt.Frame()
	}
}

func TestViewReplacedTextureWatcher(t *testing.T) {
	r := &windowTextureRenderer{tex: native.NewTexture()}
	p := &Player{renderer: r, snap: Snapshot{State: StatePlaying}}
	view := func() { View(p).Style(style.Size(style.Fill)) }
	old := ui.NewTester(view, 8, 8)
	defer old.Close()
	current := ui.NewTester(view, 16, 16)
	// The texture watcher may repaint the older window using the public
	// source, without going through the iOS sampling acknowledgement.
	blue := color.RGBA{B: 255, A: 255}
	r.setSource(makeSplitBitmap(8, 8, blue, blue), 8, 8)
	r.tex.Clear()
	current.Frame()
	_, _, before := r.lastViewport()
	reads := r.reads
	old.Frame()
	if old.FrameRequested() || !current.FrameRequested() {
		t.Error("only the latest view should request continued high-rate sampling")
	}
	if r.reads != reads {
		t.Error("old texture watcher used the owner's sampling acknowledgement")
	}
	if got := old.Image().RGBAAt(4, 4); got != blue {
		t.Errorf("older window painted %v, want shared source %v", got, blue)
	}
	if w, h, calls := r.lastViewport(); w != 16 || h != 16 || calls != before {
		t.Errorf("old texture watcher changed viewport to %dx%d, calls %d -> %d", w, h, before, calls)
	}
	current.Close()
	old.Resize(24, 24)
	if got := old.Image().RGBAAt(12, 12); got != blue {
		t.Errorf("lost shared frame after owner closed: %v", got)
	}
	if _, _, calls := r.lastViewport(); calls != before {
		t.Error("inactive view took ownership after active window closed")
	}
}

func TestViewUnmountClearsBinding(t *testing.T) {
	p := &Player{renderer: &stubRenderer{}}
	mounted := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		ui.Show(mounted, func() { View(p).Style(style.Size(style.Fill)) })
	}, 16, 16)
	defer tt.Close()
	stale := p.invalidate
	mounted.Set(false)
	tt.Frame()
	if p.invalidate != nil {
		t.Fatal("unmounted view kept its repaint callback")
	}
	mounted.Set(true)
	tt.Frame()
	stale()
	if tt.FrameRequested() {
		t.Fatal("stale callback posted after remount")
	}
	p.notifyFrame()
	if !tt.FrameRequested() {
		t.Fatal("remounted view lost its repaint callback")
	}
}

func TestViewRadiusClipsVideo(t *testing.T) {
	red := color.RGBA{R: 255, A: 255}
	green := color.RGBA{G: 255, A: 255}
	r := &stubRenderer{}
	p := &Player{renderer: r}
	tt := ui.NewTester(func() {
		ui.Box().Style(style.Size(style.Fill), style.Background(style.RGB(0, 255, 0))).Children(func() {
			View(p).Style(style.Size(style.Fill), style.Radius(12))
		})
	}, 32, 32)
	defer tt.Close()
	for _, want := range []color.RGBA{red, {B: 255, A: 255}} {
		r.setSource(makeSplitBitmap(32, 32, want, want), 32, 32)
		p.notifyFrame()
		tt.Frame()
		img := tt.Image()
		if got := img.RGBAAt(16, 16); got != want {
			t.Fatalf("center = %v, want %v", got, want)
		}
		for _, pt := range [][2]int{{0, 0}, {31, 0}, {0, 31}, {31, 31}} {
			if got := img.RGBAAt(pt[0], pt[1]); got != green {
				t.Fatalf("corner %v = %v, want background %v", pt, got, green)
			}
		}
	}
}

func TestViewReportsPhysicalViewportSizeEvenPixels(t *testing.T) {
	stub := &stubRenderer{}
	p := &Player{
		renderer: stub,
		snap:     Snapshot{State: StatePlaying},
	}

	// Start with odd logical dimensions at 1x scale: 161x121 -> 160x120.
	tt := ui.NewTester(func() {
		View(p).Style(style.Size(style.Fill))
	}, 161, 121)
	tt.Frame()

	w, h, calls := stub.lastViewport()
	if calls == 0 || w != 160 || h != 120 {
		t.Fatalf("1x odd viewport: got (%d,%d) calls=%d, want (160,120) calls>0", w, h, calls)
	}

	// HiDPI 2x scale: 160x120 DIP -> 320x240 physical pixels.
	tt.Resize(160, 120)
	tt.SetScale(2.0)
	tt.Frame()

	w, h, _ = stub.lastViewport()
	if w != 320 || h != 240 {
		t.Fatalf("2x viewport: got (%d,%d), want (320,240)", w, h)
	}

	// Fractional DPI 1.25x on 100x80 DIP -> 125x100 -> rounded down to even 124x100.
	tt.Resize(100, 80)
	tt.SetScale(1.25)
	tt.Frame()

	w, h, _ = stub.lastViewport()
	if w != 124 || h != 100 {
		t.Fatalf("1.25x fractional viewport: got (%d,%d), want (124,100)", w, h)
	}
}

func TestViewKeepsPictureResolutionInTallViewport(t *testing.T) {
	r := &stubRenderer{}
	p := &Player{renderer: r, snap: Snapshot{VideoWidth: 1280, VideoHeight: 720}}
	tt := ui.NewTester(func() { View(p).Style(style.Size(style.Fill)) }, 440, 860)
	defer tt.Close()
	tt.SetScale(3)
	tt.Frame()
	if w, h, _ := r.lastViewport(); w != 1280 || h != 720 {
		t.Fatalf("720p in a tall window: rendering at %dx%d loses picture detail to the black bars", w, h)
	}
	p.mu.Lock()
	p.snap.Panscan = 1
	p.publishSnapLocked()
	p.mu.Unlock()
	p.notifyUI()
	tt.Frame()
	if w, h, _ := r.lastViewport(); w != 1320 || h != 2580 {
		t.Fatalf("panscan needs the original viewport, got %dx%d", w, h)
	}
}

func TestViewSoftwareSizeOverride(t *testing.T) {
	sw := &swRenderer{}
	p := &Player{renderer: sw}
	snap := Snapshot{VideoWidth: 1280, VideoHeight: 720}
	for _, limit := range []int{1920, -1, 0} {
		p.SetMaxSWRenderDim(limit)
		w, h := p.viewRenderSize(960, 1920, &snap)
		want := renderSize{960, 1920}
		if limit == 0 {
			want = renderSize{960, 540}
		}
		if got := (renderSize{w, h}); got != want {
			t.Errorf("limit %d: got %v, want %v", limit, got, want)
		}
	}
}

func TestViewZeroSizeDoesNotReportViewport(t *testing.T) {
	stub := &stubRenderer{}
	p := &Player{
		renderer: stub,
		snap:     Snapshot{State: StatePlaying},
	}

	tt := ui.NewTester(func() {
		ui.Box().Style(style.Size(style.Fill)).Children(func() {
			View(p).Style(style.Width(0), style.Height(0))
		})
	}, 160, 120)
	tt.Frame()

	if w, h, calls := stub.lastViewport(); calls != 0 {
		t.Fatalf("zero-sized View called SetViewportSize(%d,%d) %d times, want 0", w, h, calls)
	}
}

func TestViewOverlayCompositing(t *testing.T) {
	red := color.RGBA{R: 255, G: 0, B: 0, A: 255}
	blue := color.RGBA{R: 0, G: 0, B: 255, A: 255}

	stub := &stubRenderer{}
	stub.setSource(makeSplitBitmap(160, 120, red, blue), 160, 120)
	p := &Player{
		renderer: stub,
		snap:     Snapshot{State: StatePlaying},
	}

	tt := ui.NewTester(func() {
		ui.Box().Style(style.Size(style.Fill)).Children(func() {
			View(p).Style(style.Size(style.Fill))
			ui.Box().Style(style.Position(style.Absolute), style.Left(70), style.Top(50), style.Width(20), style.Height(20), style.Background(style.RGB(0, 255, 0)))
			ui.Text("Overlay HUD").Style(style.Position(style.Absolute), style.Left(8), style.Top(8), style.TextColor(style.RGB(255, 255, 255)))
		})
	}, 160, 120)
	tt.Frame()

	if !tt.HasText("Overlay HUD") {
		t.Fatal("expected overlay text 'Overlay HUD' to be present in scene")
	}
	img := tt.Image()
	topC := img.RGBAAt(120, 25)
	botC := img.RGBAAt(120, 95)
	midC := img.RGBAAt(80, 60)
	if topC.R < 220 || topC.G > 20 || topC.B > 20 {
		t.Fatalf("frame 1 top expected RED, got %+v", topC)
	}
	if botC.B < 220 || botC.R > 20 || botC.G > 20 {
		t.Fatalf("frame 1 bottom expected BLUE, got %+v", botC)
	}
	if midC.G < 220 || midC.R > 20 || midC.B > 20 {
		t.Fatalf("frame 1 center overlay expected GREEN, got %+v", midC)
	}

	// Swap frame to inverted colors, notify UI, and confirm frame + overlay re-composite cleanly.
	stub.setSource(makeSplitBitmap(160, 120, blue, red), 160, 120)
	p.notifyFrame()
	if !tt.FrameRequested() {
		t.Fatal("expected FrameRequested() after frame update")
	}
	tt.Frame()

	img2 := tt.Image()
	topC2 := img2.RGBAAt(120, 25)
	botC2 := img2.RGBAAt(120, 95)
	midC2 := img2.RGBAAt(80, 60)
	if topC2.B < 220 || topC2.R > 20 || topC2.G > 20 {
		t.Fatalf("frame 2 top expected BLUE, got %+v", topC2)
	}
	if botC2.R < 220 || botC2.G > 20 || botC2.B > 20 {
		t.Fatalf("frame 2 bottom expected RED, got %+v", botC2)
	}
	if midC2.G < 220 || midC2.R > 20 || midC2.B > 20 {
		t.Fatalf("frame 2 center overlay expected GREEN, got %+v", midC2)
	}
}

func TestViewIdleAndClosedPlayerNoPanic(t *testing.T) {
	t.Run("idle without renderer", func(t *testing.T) {
		p := &Player{snap: Snapshot{State: StateIdle}}
		tt := ui.NewTester(func() {
			View(p).Style(style.Size(style.Fill))
		}, 120, 80)
		tt.Frame()

		got := tt.Image().RGBAAt(60, 40)
		if got.R != 0 || got.G != 0 || got.B != 0 || got.A != 255 {
			t.Fatalf("idle player background = %+v, want opaque black", got)
		}
	})

	t.Run("idle with nil frame source", func(t *testing.T) {
		stub := &stubRenderer{src: nil}
		p := &Player{
			renderer: stub,
			snap:     Snapshot{State: StateIdle},
		}
		tt := ui.NewTester(func() {
			View(p).Style(style.Size(style.Fill))
		}, 120, 80)
		tt.Frame()

		got := tt.Image().RGBAAt(60, 40)
		if got.R != 0 || got.G != 0 || got.B != 0 || got.A != 255 {
			t.Fatalf("idle nil-source background = %+v, want opaque black", got)
		}
		if w, h, calls := stub.lastViewport(); calls == 0 || w != 120 || h != 80 {
			t.Fatalf("idle viewport = (%d,%d) calls=%d, want (120,80) calls>0", w, h, calls)
		}
	})

	t.Run("closed player ignores viewport updates and frame notifications", func(t *testing.T) {
		stub := &stubRenderer{}
		p := &Player{
			renderer: stub,
			snap:     Snapshot{State: StateIdle},
		}
		p.closing.Store(true)
		p.closed.Store(true)

		tt := ui.NewTester(func() {
			View(p).Style(style.Size(style.Fill))
		}, 120, 80)
		tt.Frame()

		if w, h, calls := stub.lastViewport(); calls != 0 {
			t.Fatalf("closed player called SetViewportSize(%d,%d) %d times, want 0", w, h, calls)
		}
		p.notifyFrame()
		if tt.FrameRequested() {
			t.Fatal("closed player notifyFrame() should not invalidate window")
		}
	})
}

type stubPlatformView struct{ handle uintptr }

func (v stubPlatformView) NativeView() uintptr { return v.handle }

type stubPlatformRenderer struct {
	stubRenderer
	pv ui.PlatformView
}

func (s *stubPlatformRenderer) PlatformView() ui.PlatformView { return s.pv }

func TestViewPlatformViewBranch(t *testing.T) {
	stub := &stubPlatformRenderer{pv: stubPlatformView{handle: 0x1234}}
	p := &Player{
		renderer: stub,
		snap:     Snapshot{State: StatePlaying},
	}

	tt := ui.NewTester(func() {
		View(p).Style(style.Size(style.Fill))
	}, 160, 90)
	tt.Frame()

	// Platform-view-backed renderers (Android zero-copy SurfaceView) bind the
	// invalidate hook and render via ui.NativeView without sampling an image.
	if _, _, calls := stub.lastViewport(); calls != 0 {
		t.Fatalf("platform view renderer should not call SetViewportSize via Draw, got %d calls", calls)
	}
	p.notifyFrame()
	if !tt.FrameRequested() {
		t.Fatal("notifyFrame() did not trigger view repaint for platform view renderer")
	}
}
