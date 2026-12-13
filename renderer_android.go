//go:build android

package player

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/native"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/mygo-player/internal/mobilempv"
	"github.com/arixbit/mygo-player/internal/mpv"
)

var (
	androidFontsOnce   sync.Once
	androidFontsDir    string
	androidFontsFamily string
)

// prepareAndroidFontsDir builds a minimal symlink directory containing a single
// comprehensive CJK+Latin Android system font so libass (built without
// fontconfig) renders English, Chinese, Japanese, and Korean subtitles crisply
// without scanning all 250+ files in /system/fonts. Linking one broad fallback
// font and pairing it with sub-font=<family> ensures ASS styles requesting
// missing fonts (e.g. Arial, Roboto, Microsoft YaHei) fall back cleanly to the
// broad CJK+Latin font under sub-font-provider=none without tofu boxes.
func prepareAndroidFontsDir() (dir, family string) {
	androidFontsOnce.Do(func() {
		d := filepath.Join(os.TempDir(), "mygo-player-fonts")
		if err := os.MkdirAll(d, 0o755); err != nil {
			return
		}
		// Clean any stale symlinks from older versions so only the chosen
		// broad-coverage font sits in this directory.
		if entries, err := os.ReadDir(d); err == nil {
			for _, e := range entries {
				_ = os.Remove(filepath.Join(d, e.Name()))
			}
		}
		candidates := []struct {
			file   string
			family string
		}{
			{"NotoSansCJK-Regular.ttc", "Noto Sans CJK SC"},
			{"DroidSansChinese.ttf", "Droid Sans Fallback"},
			{"DroidSansFallback.ttf", "Droid Sans Fallback"},
			{"Roboto-Regular.ttf", "Roboto"},
			{"RobotoStatic-Regular.ttf", "Roboto"},
			{"DroidSans.ttf", "Roboto"},
		}
		for _, c := range candidates {
			src := filepath.Join("/system/fonts", c.file)
			if info, err := os.Stat(src); err != nil || info.IsDir() {
				continue
			}
			dst := filepath.Join(d, c.file)
			if err := os.Symlink(src, dst); err == nil {
				androidFontsDir = d
				androidFontsFamily = c.family
				break
			}
		}
	})
	return androidFontsDir, androidFontsFamily
}

// Android starts with vo=null until the SurfaceView Surface is mounted by
// ui.NativeView, then transitions seamlessly to zero-copy vo=gpu with
// gpu-context=android + OpenGL ES + MediaCodec hardware decoding.
func defaultVOOptions() [][2]string {
	opts := [][2]string{
		{"vo", "null"},
		{"gpu-context", "android"},
		{"gpu-api", "opengl"},
		{"opengl-es", "yes"},
		{"hwdec-codecs", "all"},
		// Decode ahead so a slow MediaCodec dequeue needn't stall presentation.
		// Keep the queue small because each frame holds a decoder output buffer.
		{"vd-queue-enable", "yes"},
		{"vd-queue-max-samples", "2"},
		// Mobile tile GPUs (Adreno/Mali) avoid expensive 16-bit float FBO
		// bandwidth and dithering passes by rendering directly in 8-bit RGBA.
		{"fbo-format", "rgba8"},
		{"dither", "no"},
	}
	if dir, family := prepareAndroidFontsDir(); dir != "" {
		opts = append(opts,
			[2]string{"sub-font-provider", "none"},
			[2]string{"sub-fonts-dir", dir},
			[2]string{"sub-font", family},
		)
	}
	return opts
}

func defaultHWDec() HWDecMode { return HWDecMediaCodec }

func defaultAudioOutput() string { return "" }

// androidRenderer embeds a hardware-composited Android SurfaceView via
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

	if width > 0 && height > 0 {
		_ = r.client.SetPropertyString("android-surface-size", fmt.Sprintf("%dx%d", width, height))
	}
	_ = r.client.SetPropertyInt64("wid", surfaceRef)
	_ = r.client.SetPropertyString("vo", "gpu")
	r.frames.Add(1)
	if r.onFrame != nil {
		r.onFrame()
	}
}

// OnSizeChanged implements mobilempv.SurfaceCallbacks.
func (r *androidRenderer) OnSizeChanged(width int, height int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.frameW.Store(int32(width))
	r.frameH.Store(int32(height))
	if width > 0 && height > 0 && r.surfaceRef != 0 {
		_ = r.client.SetPropertyString("android-surface-size", fmt.Sprintf("%dx%d", width, height))
	}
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
	// Android SurfaceView sizes the Surface directly from layout.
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
