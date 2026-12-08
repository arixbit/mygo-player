//go:build android

package player

import (
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/native"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/mygo-player/internal/mobilempv"
	"github.com/arixbit/mygo-player/internal/mpv"
)

// Android starts with vo=null until the TextureView Surface is mounted by
// ui.NativeView, then transitions seamlessly to zero-copy vo=gpu with
// gpu-context=android + OpenGL ES + MediaCodec hardware decoding.
func defaultVOOptions() [][2]string {
	return [][2]string{
		{"vo", "null"},
		{"gpu-context", "android"},
		{"gpu-api", "opengl"},
		{"opengl-es", "yes"},
		{"hwdec-codecs", "all"},
	}
}

func defaultHWDec() HWDecMode { return HWDecMediaCodec }

func defaultAudioOutput() string { return "" }

// androidRenderer embeds a hardware-accelerated Android TextureView via
// ui.NativeView and hands its JNI Surface global reference directly to
// libmpv's wid for zero-copy MediaCodec + OpenGL ES presentation.
type androidRenderer struct {
	client  *mpv.Client
	onFrame func()

	surface mobilempv.Surface
	attach  io.Closer

	mu         sync.Mutex
	closed     bool
	surfaceRef int64

	frameW atomic.Int32
	frameH atomic.Int32
	frames atomic.Uint64
}

func newRenderer(client *mpv.Client, onFrame func()) (*native.Texture, frameRenderer, error) {
	surf, err := mobilempv.NewSurface()
	if err != nil {
		return nil, nil, fmt.Errorf("player: create Android video surface: %w", err)
	}
	r := &androidRenderer{
		client:  client,
		onFrame: onFrame,
		surface: surf,
	}
	r.attach = surf.Attach(r)
	return nil, r, nil
}

// OnAvailable implements mobilempv.SurfaceCallbacks.
func (r *androidRenderer) OnAvailable(surfaceRef int64, width int, height int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || surfaceRef == 0 {
		return
	}
	r.surfaceRef = surfaceRef
	r.frameW.Store(int32(width))
	r.frameH.Store(int32(height))

	_ = r.client.SetPropertyInt64("wid", surfaceRef)
	_ = r.client.SetPropertyString("vo", "gpu")
	r.frames.Add(1)
	if r.onFrame != nil {
		r.onFrame()
	}
}

// OnSizeChanged implements mobilempv.SurfaceCallbacks.
func (r *androidRenderer) OnSizeChanged(width int, height int) {
	r.frameW.Store(int32(width))
	r.frameH.Store(int32(height))
}

// OnDestroyed implements mobilempv.SurfaceCallbacks synchronously so libmpv
// finishes tearing down vo=gpu and releasing ANativeWindow before Kotlin
// deletes the JNI global reference and releases the Android Surface.
func (r *androidRenderer) OnDestroyed() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.surfaceRef == 0 {
		return
	}
	r.surfaceRef = 0
	if !r.closed {
		_ = r.client.SetPropertyString("vo", "null")
		_ = r.client.SetPropertyInt64("wid", 0)
	}
}

func (r *androidRenderer) PlatformView() ui.PlatformView {
	r.mu.Lock()
	closed := r.closed
	surf := r.surface
	r.mu.Unlock()
	if closed {
		return nil
	}
	return surf
}

func (r *androidRenderer) SetViewportSize(w, h int) {
	// Android TextureView sizes the Surface directly from layout.
	if w > 0 && h > 0 && r.frameW.Load() == 0 {
		r.frameW.Store(int32(w))
		r.frameH.Store(int32(h))
	}
}

func (r *androidRenderer) SetVideoSize(w, h int) {
	if w > 0 && h > 0 && r.frameW.Load() == 0 {
		r.frameW.Store(int32(w))
		r.frameH.Store(int32(h))
	}
}

func (r *androidRenderer) RequestRedraw() {}

func (r *androidRenderer) FramesRendered() uint64 {
	return r.frames.Load()
}

func (r *androidRenderer) FrameSize() (int, int) {
	return int(r.frameW.Load()), int(r.frameH.Load())
}

func (r *androidRenderer) ImageSource() ui.ImageSource {
	return nil
}

func (r *androidRenderer) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	hadSurface := r.surfaceRef != 0
	r.surfaceRef = 0
	attach := r.attach
	r.attach = nil
	surf := r.surface
	r.surface = nil
	r.mu.Unlock()

	if hadSurface {
		_ = r.client.SetPropertyString("vo", "null")
		_ = r.client.SetPropertyInt64("wid", 0)
	}
	if attach != nil {
		_ = attach.Close()
	}
	if surf != nil {
		_ = surf.Close()
	}
}
