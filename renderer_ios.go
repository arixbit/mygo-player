//go:build ios

package player

import (
	"fmt"
	"image"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/egoist/mygo/ffi"
	"github.com/egoist/mygo/native"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/mygo-player/internal/iosgl"
	"github.com/arixbit/mygo-player/internal/mpv"
)

const (
	glRGBA8                   uint32 = 0x8058
	glSyncGPUCommandsComplete uint32 = 0x9117
	glSyncFlushCommandsBit    uint32 = 0x00000001
	glAlreadySignaled         uint32 = 0x911A
	glConditionSatisfied      uint32 = 0x911C
	kCVPixelFormatTypeBGRA    int32  = 0x42475241 // 'BGRA'
)

var (
	iosFontsOnce   sync.Once
	iosFontsDir    string
	iosFontsFamily string
	iosFontsDiag   string
)

func init() {
	platformInitLog = func() (string, string) {
		prepareIOSFontsDir()
		return "ios-fonts", iosFontsDiag
	}
}

// prepareIOSFontsDir locates a single readable system Simplified Chinese + Latin
// font on iOS that uses standard glyf or CFF/CFF2 outlines (explicitly rejecting
// Apple's iOS 18+ hvgl-only PingFangUI.ttc and Japanese-only HiraginoKakuGothic.ttc).
// If no qualifying font is found on disk, it returns empty strings so libass
// keeps its default CoreText provider and English ASS subtitles never regress.
func prepareIOSFontsDir() (dir, family string) {
	iosFontsOnce.Do(func() {
		d := filepath.Join(os.TempDir(), "mygo-player-fonts")
		if err := os.MkdirAll(d, 0o755); err != nil {
			iosFontsDiag = fmt.Sprintf("mkdir failed: %v", err)
			return
		}
		if entries, err := os.ReadDir(d); err == nil {
			for _, e := range entries {
				_ = os.Remove(filepath.Join(d, e.Name()))
			}
		}

		seen := make(map[string]struct{})
		var candidates []string
		addCandidate := func(p string) {
			if p == "" {
				return
			}
			if _, ok := seen[p]; ok {
				return
			}
			seen[p] = struct{}{}
			candidates = append(candidates, p)
		}

		// 1. Ask public CoreText for Simplified Chinese system font URLs (covers
		// dynamic MobileAsset paths across iOS versions without hardcoding UUIDs).
		for _, q := range []struct {
			name string
			fb   bool
		}{
			{"PingFang SC", false},
			{"Heiti SC", false},
			{"STHeitiSC-Light", false},
			{"STHeitiSC-Medium", false},
			{"Hiragino Sans GB", false},
			{"Songti SC", false},
			{"Kaiti SC", false},
			{"STSong", false},
			{"Arial Unicode MS", false},
			{"Helvetica", true},
		} {
			addCandidate(iosgl.ResolveFontPath(q.name, q.fb))
		}

		// 2. Well-known static iOS system Simplified Chinese font locations.
		for _, p := range []string{
			"/System/Library/Fonts/LanguageSupport/PingFang.ttc",
			"/System/Library/Fonts/Core/STHeiti-Medium.ttc",
			"/System/Library/Fonts/Core/STHeiti-Light.ttc",
			"/System/Library/Fonts/CoreAddition/STHeiti-Medium.ttc",
			"/System/Library/Fonts/CoreAddition/STHeiti-Light.ttc",
			"/System/Library/Fonts/Core/HiraginoSansGB-W3.ttc",
			"/System/Library/Fonts/Core/HiraginoSansGB-W6.ttc",
			"/System/Library/Fonts/CoreAddition/HiraginoSansGB-W3.ttc",
		} {
			addCandidate(p)
		}

		// 3. Shallow scan of /System/Library/Fonts and /System/Library/AssetsV2
		// for any large font file (safely ignoring sandbox EPERM).
		for _, root := range []struct {
			dir      string
			maxDepth int
		}{
			{"/System/Library/Fonts", 2},
			{"/System/Library/AssetsV2", 3},
		} {
			_ = filepath.WalkDir(root.dir, func(path string, entry fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if entry.IsDir() {
					rel, rerr := filepath.Rel(root.dir, path)
					if rerr == nil && rel != "." && strings.Count(rel, string(filepath.Separator)) >= root.maxDepth {
						return filepath.SkipDir
					}
					return nil
				}
				ext := strings.ToLower(filepath.Ext(entry.Name()))
				if ext != ".ttc" && ext != ".ttf" && ext != ".otf" {
					return nil
				}
				if info, serr := entry.Info(); serr == nil && info.Size() >= 512<<10 {
					addCandidate(path)
				}
				return nil
			})
		}

		var diagParts []string
		for _, src := range candidates {
			info, reason := inspectFontFileReason(src)
			base := filepath.Base(src)
			if reason != "" {
				if reason != "unreadable" {
					diagParts = append(diagParts, fmt.Sprintf("%s:%s", base, reason))
				}
				continue
			}
			if !info.HasCJK || !info.HasLatin || info.Family == "" {
				diagParts = append(diagParts, fmt.Sprintf("%s:skip(cjk=%v,lat=%v,fam=%q)", base, info.HasCJK, info.HasLatin, info.Family))
				continue
			}
			dst := filepath.Join(d, base)
			if err := os.Symlink(src, dst); err == nil {
				iosFontsDir = d
				iosFontsFamily = info.Family
				iosFontsDiag = fmt.Sprintf("selected %s family=%q (checked=%d)", src, info.Family, len(candidates))
				return
			}
		}
		if len(diagParts) > 12 {
			diagParts = append(diagParts[:12], fmt.Sprintf("+%d-more", len(diagParts)-12))
		}
		iosFontsDiag = fmt.Sprintf("no glyf/CFF SC font found (checked=%d, keeping CoreText): %s", len(candidates), strings.Join(diagParts, ", "))
	})
	return iosFontsDir, iosFontsFamily
}

func defaultVOOptions() [][2]string {
	opts := [][2]string{
		{"vo", "libmpv"},
		// Mobile tile GPUs (Apple GPU via OpenGL ES-on-Metal) avoid expensive
		// 64-bit float FBO bandwidth and dithering passes by rendering in 8-bit RGBA.
		{"fbo-format", "rgba8"},
		{"dither", "no"},
		{"vf", iosVideoFormatFilter},
	}
	if dir, family := prepareIOSFontsDir(); dir != "" {
		opts = append(opts,
			[2]string{"sub-font-provider", "none"},
			[2]string{"sub-fonts-dir", dir},
			[2]string{"sub-font", family},
		)
	}
	return opts
}

// Direct VideoToolbox textures can distort NV12 chroma or fail to import
// P010 on iOS GLES. Keep hardware decoding and let mpv upload the planes.
func defaultHWDec() HWDecMode { return HWDecVideoToolboxCopy }

func defaultAudioOutput() string { return "" }

var apiTypeOpenGL = []byte("opengl\x00")

var iosGL struct {
	once sync.Once
	err  error

	glesHandle uintptr

	symGLFlush           uintptr
	symGLFinish          uintptr
	symGLFenceSync       uintptr
	symGLClientWaitSync  uintptr
	symGLDeleteSync      uintptr
	symCFRetain          uintptr
	symCFRelease         uintptr
	symIOSurfaceIsInUse  uintptr
	symIOSurfaceLock     uintptr
	symIOSurfaceUnlock   uintptr
	symIOSurfaceBaseAddr uintptr
	symIOSurfaceRowBytes uintptr
	symIOSurfacePixelFmt uintptr
	symIOSurfaceIncUse   uintptr
	symIOSurfaceDecUse   uintptr

	getProcAddrCB uintptr
}

func initIOSGL() error {
	iosGL.once.Do(func() {
		open := func(path string) (uintptr, error) {
			h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
			if err != nil {
				return 0, fmt.Errorf("dlopen %s: %w", path, err)
			}
			return h, nil
		}
		gles, err := open("/System/Library/Frameworks/OpenGLES.framework/OpenGLES")
		if err != nil {
			iosGL.err = err
			return
		}
		cf, err := open("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation")
		if err != nil {
			iosGL.err = err
			return
		}
		io, err := open("/System/Library/Frameworks/IOSurface.framework/IOSurface")
		if err != nil {
			iosGL.err = err
			return
		}
		iosGL.glesHandle = gles

		sym := func(lib uintptr, name string) uintptr {
			p, err := purego.Dlsym(lib, name)
			if err != nil {
				return 0
			}
			return p
		}

		iosGL.symGLFlush = sym(gles, "glFlush")
		iosGL.symGLFinish = sym(gles, "glFinish")
		iosGL.symGLFenceSync = sym(gles, "glFenceSync")
		iosGL.symGLClientWaitSync = sym(gles, "glClientWaitSync")
		iosGL.symGLDeleteSync = sym(gles, "glDeleteSync")
		iosGL.symCFRetain = sym(cf, "CFRetain")
		iosGL.symCFRelease = sym(cf, "CFRelease")
		iosGL.symIOSurfaceIsInUse = sym(io, "IOSurfaceIsInUse")
		iosGL.symIOSurfaceLock = sym(io, "IOSurfaceLock")
		iosGL.symIOSurfaceUnlock = sym(io, "IOSurfaceUnlock")
		iosGL.symIOSurfaceBaseAddr = sym(io, "IOSurfaceGetBaseAddress")
		iosGL.symIOSurfaceRowBytes = sym(io, "IOSurfaceGetBytesPerRow")
		iosGL.symIOSurfacePixelFmt = sym(io, "IOSurfaceGetPixelFormat")
		iosGL.symIOSurfaceIncUse = sym(io, "IOSurfaceIncrementUseCount")
		iosGL.symIOSurfaceDecUse = sym(io, "IOSurfaceDecrementUseCount")

		if iosGL.symGLFinish == 0 || iosGL.symCFRetain == 0 || iosGL.symCFRelease == 0 || iosGL.symIOSurfaceIsInUse == 0 || iosGL.symIOSurfaceIncUse == 0 || iosGL.symIOSurfaceDecUse == 0 {
			iosGL.err = fmt.Errorf("player: missing required iOS OpenGLES/IOSurface symbols")
			return
		}

		iosGL.getProcAddrCB = purego.NewCallback(func(_ uintptr, namePtr uintptr) uintptr {
			if namePtr == 0 {
				return 0
			}
			name := ffi.GoString(*(*unsafe.Pointer)(unsafe.Pointer(&namePtr)))
			if name == "" {
				return 0
			}
			addr, err := purego.Dlsym(iosGL.glesHandle, name)
			if err != nil {
				return 0
			}
			return addr
		})
	})
	return iosGL.err
}

type iosRenderer struct {
	client    *mpv.Client
	tex       *native.Texture
	viewImage ui.ImageSource

	renderWorker

	renderMu  sync.Mutex  // held around GLES render + fence sync so SetBackground(true) drains synchronously
	suspended atomic.Bool // true while app is in background; blocks all GLES submissions

	deliveryMu sync.Mutex // serializes texture publication with timeline and size changes
	delivery   iosFrameDelivery

	lastMu      sync.Mutex
	cadence     iosFrameCadence
	lastSurface uintptr
	lastW       int
	lastH       int
	dirtyGen    atomic.Uint64
	renderedGen atomic.Uint64
}

// SetBackground implements backgroundController. Entering background sets the
// suspended flag and synchronously waits for any in-flight GLES render + fence
// sync to complete so iOS never terminates the process for background GPU work.
func (r *iosRenderer) SetBackground(bg bool) {
	if bg {
		r.suspended.Store(true)
		r.renderMu.Lock()
		r.MarkSurfaceDirty()
		r.renderMu.Unlock()
		return
	}
	r.suspended.Store(false)
	r.RequestRedraw()
}

func (r *iosRenderer) MarkSurfaceDirty() {
	r.deliveryMu.Lock()
	r.dirtyGen.Add(1)
	r.delivery.reset()
	r.deliveryMu.Unlock()
}

func (r *iosRenderer) SetViewportSize(w, h int) bool {
	changed := r.renderWorker.SetViewportSize(w, h)
	if changed {
		r.MarkSurfaceDirty()
	}
	return changed
}

func (r *iosRenderer) SetVideoSize(w, h int) {
	if r.renderWorker.setSize(&r.video, w, h) {
		r.MarkSurfaceDirty()
	}
}

func (r *iosRenderer) RequestRedraw() {
	r.MarkSurfaceDirty()
	r.renderWorker.RequestRedraw()
}

func (r *iosRenderer) setLastSurface(surf uintptr, w, h int) {
	if surf != 0 {
		purego.SyscallN(iosGL.symCFRetain, surf)
		purego.SyscallN(iosGL.symIOSurfaceIncUse, surf)
	}
	r.lastMu.Lock()
	if surf != 0 {
		r.cadence.presented(time.Now())
	}
	old := r.lastSurface
	r.lastSurface = surf
	r.lastW = w
	r.lastH = h
	r.lastMu.Unlock()
	if old != 0 {
		purego.SyscallN(iosGL.symIOSurfaceDecUse, old)
		purego.SyscallN(iosGL.symCFRelease, old)
	}
}

// submitSurface runs with deliveryMu held. setLastSurface has already pinned
// surface for the screenshot reader and for a possible deferred presentation.
func (r *iosRenderer) submitSurface(surface uintptr, target int64, ordinary bool) {
	now := time.Now()
	if !r.delivery.offer(now, surface, target, ordinary) {
		r.presentSurface(surface)
		return
	}
	serial := r.delivery.serial
	release := func() { r.releasePending(serial) }
	if r.delivery.observingView(now) {
		// View releases the successor after it takes this texture. A separate
		// display link can fire before the window actually samples it. Bound
		// the wait if the window leaves the screen during this pair.
		time.AfterFunc(20*time.Millisecond, release)
	} else {
		// A caller drawing the public native.Texture directly has no sample hook.
		iosgl.AfterDisplayFrame(release)
	}
}

// didSampleSurface runs under deliveryMu when View has taken the current
// texture. Publish a waiting successor after this paint has encoded its scene.
func (r *iosRenderer) didSampleSurface() {
	r.delivery.lastSample = time.Now()
	if r.delivery.sampled {
		return
	}
	r.delivery.sampled = true
	if r.delivery.pending != 0 {
		serial := r.delivery.serial
		iosgl.AfterCurrentFrame(func() { r.releasePending(serial) })
	}
}

func (r *iosRenderer) releasePending(serial uint64) {
	r.deliveryMu.Lock()
	defer r.deliveryMu.Unlock()
	if held := r.delivery.take(serial); held != 0 && !r.suspended.Load() {
		r.presentSurface(held)
	}
}

func (r *iosRenderer) presentSurface(surface uintptr) {
	purego.SyscallN(iosGL.symCFRetain, surface)
	r.tex.Present(surface) // transfers the retain to native.Texture
}

func (r *iosRenderer) needsWindowFrame() bool {
	r.lastMu.Lock()
	until := r.cadence.until
	r.lastMu.Unlock()
	return time.Now().Before(until)
}

// ReadLastSurfaceRGBA reads the latest fence-synced IOSurface directly from
// iOS unified GPU/CPU memory into a tightly packed RGBA image via NEON SIMD.
func (r *iosRenderer) ReadLastSurfaceRGBA() (*image.RGBA, bool) {
	dirty := r.dirtyGen.Load()
	if r.renderedGen.Load() != dirty || r.forceRedraw.Load() {
		return nil, false
	}
	if iosGL.symIOSurfaceLock == 0 || iosGL.symIOSurfaceUnlock == 0 ||
		iosGL.symIOSurfaceBaseAddr == 0 || iosGL.symIOSurfaceRowBytes == 0 ||
		iosGL.symIOSurfacePixelFmt == 0 || iosGL.symIOSurfaceIncUse == 0 ||
		iosGL.symIOSurfaceDecUse == 0 {
		return nil, false
	}
	target := r.targetSize()
	r.lastMu.Lock()
	surf, w, h := r.lastSurface, r.lastW, r.lastH
	if surf != 0 {
		purego.SyscallN(iosGL.symCFRetain, surf)
		purego.SyscallN(iosGL.symIOSurfaceIncUse, surf)
	}
	r.lastMu.Unlock()
	if surf == 0 {
		return nil, false
	}
	defer func() {
		purego.SyscallN(iosGL.symIOSurfaceDecUse, surf)
		purego.SyscallN(iosGL.symCFRelease, surf)
	}()

	if w <= 0 || h <= 0 || (target.w > 0 && target.h > 0 && (w != target.w || h != target.h)) {
		return nil, false
	}
	fmtCode, _, _ := purego.SyscallN(iosGL.symIOSurfacePixelFmt, surf)
	if int32(fmtCode) != kCVPixelFormatTypeBGRA {
		return nil, false
	}

	const kIOSurfaceLockReadOnly = 1
	if code, _, _ := purego.SyscallN(iosGL.symIOSurfaceLock, surf, kIOSurfaceLockReadOnly, 0); int32(code) != 0 {
		return nil, false
	}
	defer purego.SyscallN(iosGL.symIOSurfaceUnlock, surf, kIOSurfaceLockReadOnly, 0)

	base, _, _ := purego.SyscallN(iosGL.symIOSurfaceBaseAddr, surf)
	stride, _, _ := purego.SyscallN(iosGL.symIOSurfaceRowBytes, surf)
	rowBytes := w * 4
	if base == 0 || int(stride) < rowBytes {
		return nil, false
	}
	src := unsafe.Slice(*(**byte)(unsafe.Pointer(&base)), int(stride)*h)
	pix := make([]byte, rowBytes*h)
	swizzleRowsNonOverlapping(pix, src, h, rowBytes, int(stride), true, true)
	return &image.RGBA{Pix: pix, Stride: rowBytes, Rect: image.Rect(0, 0, w, h)}, true
}

func newRenderer(client *mpv.Client, _ func(), onRenderError func(error)) (*native.Texture, frameRenderer, error) {
	if err := initIOSGL(); err != nil {
		return nil, nil, fmt.Errorf("player: iOS OpenGLES/IOSurface init failed: %w", err)
	}
	tex := native.NewTexture()
	r := &iosRenderer{client: client, tex: tex, renderWorker: renderWorker{onRenderError: onRenderError}}
	r.viewImage = newSampledTexture(r, tex, tex.Frame)
	if err := r.start(false, r.run); err != nil {
		return nil, nil, err
	}
	return tex, r, nil
}

func (r *iosRenderer) FrameSize() (int, int) {
	if r.tex == nil {
		return 0, 0
	}
	w, h := r.tex.Size()
	return int(w), int(h)
}

func (r *iosRenderer) windowImageSource() ui.ImageSource { return r.viewImage }

func (r *iosRenderer) ImageSource() ui.ImageSource {
	return r.tex
}

func (r *iosRenderer) run(ready chan<- error) {
	// EAGLContext is thread-local; bind this goroutine to one OS thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	eaglCtx := iosgl.NewContext()
	if eaglCtx == 0 {
		ready <- fmt.Errorf("player: failed to create iOS EAGLContext")
		return
	}
	defer func() {
		iosgl.Context(0).SetCurrent()
		eaglCtx.Release()
	}()

	if !eaglCtx.SetCurrent() {
		ready <- fmt.Errorf("player: [EAGLContext setCurrentContext:] failed")
		return
	}

	texCache, rc := eaglCtx.NewTextureCache()
	if rc != 0 || texCache == 0 {
		ready <- fmt.Errorf("player: CVOpenGLESTextureCacheCreate failed (%d)", rc)
		return
	}
	defer texCache.Release()

	initParams := mpv.OpenGLInitParams{
		GetProcAddress: iosGL.getProcAddrCB,
	}
	adv := int32(1)
	createParams := []mpv.RenderParam{
		{Type: mpv.RenderParamAPIType, Data: unsafe.Pointer(&apiTypeOpenGL[0])},
		{Type: mpv.RenderParamOpenGLInitParams, Data: unsafe.Pointer(&initParams)},
		{Type: mpv.RenderParamAdvancedControl, Data: unsafe.Pointer(&adv)},
		{Type: mpv.RenderParamInvalid},
	}
	rctx, err := mpv.NewRenderContext(r.client, createParams)
	runtime.KeepAlive(&initParams)
	runtime.KeepAlive(&adv)
	if err != nil {
		ready <- fmt.Errorf("player: create mpv OpenGL ES render context: %w", err)
		return
	}

	pool := newSurfacePool(
		func(w, h int) (*surfaceSlot, error) {
			surface, texture, fbo, rc := iosgl.NewSurface(w, h)
			if rc != 0 {
				return nil, fmt.Errorf("player: iOS IOSurface(%dx%d) failed (%d)", w, h, rc)
			}
			return &surfaceSlot{surface: surface, tex: texture, fbo: fbo}, nil
		},
		func(s *surfaceSlot) { iosgl.ReleaseSurface(s.surface, s.tex, s.fbo) },
		func(s *surfaceSlot) bool {
			res, _, _ := purego.SyscallN(iosGL.symIOSurfaceIsInUse, s.surface)
			return uint8(res) != 0
		},
	)
	pool.requireFreeSlot = true
	var retry *time.Timer
	defer func() {
		if retry != nil {
			retry.Stop()
		}
		r.deliveryMu.Lock()
		r.delivery.reset()
		r.setLastSurface(0, 0, 0)
		r.deliveryMu.Unlock()
		rctx.Free()
		pool.destroyAll()
		texCache.Flush()
	}()

	rctx.SetUpdateCallback(r.signalWake)
	ready <- nil

	var fbo mpv.OpenGLFBO
	var flipY int32
	renderParams := [3]mpv.RenderParam{
		{Type: mpv.RenderParamOpenGLFBO, Data: unsafe.Pointer(&fbo)},
		{Type: mpv.RenderParamFlipY, Data: unsafe.Pointer(&flipY)},
		{Type: mpv.RenderParamInvalid},
	}

	r.renderFrames(rctx, func(w, h int, _ bool) (bool, error) {
		r.renderMu.Lock()
		defer r.renderMu.Unlock()
		if r.suspended.Load() {
			return false, nil
		}

		gen := r.dirtyGen.Load()

		slot, err := pool.acquire(w, h, time.Now())
		if err != nil {
			return false, err
		}

		if slot == nil {
			// A display reader can still own every slot. Retry without
			// blocking a background transition or losing a paused redraw.
			r.forceRedraw.Store(true)
			if retry == nil {
				retry = time.AfterFunc(4*time.Millisecond, r.signalWake)
			} else {
				retry.Reset(4 * time.Millisecond)
			}
			return false, nil
		}
		binding := iosgl.Binding{FBO: slot.fbo}
		if slot.fbo == 0 {
			var rc int32
			binding, rc = texCache.BindSurface(slot.surface, w, h)
			if rc != 0 {
				return false, fmt.Errorf("iOS bind IOSurface failed (%d)", rc)
			}
		}

		fbo = mpv.OpenGLFBO{
			FBO:            int32(binding.FBO),
			W:              int32(w),
			H:              int32(h),
			InternalFormat: int32(glRGBA8),
		}
		flipY = 0
		flags, target, ok := rctx.NextFrameInfo()
		err = rctx.Render(renderParams[:])
		syncIOSRenderedFrame()
		if slot.fbo == 0 {
			texCache.UnbindSurface(binding)
		}
		if err != nil {
			return false, fmt.Errorf("iOS OpenGL ES: %w", err)
		}

		r.deliveryMu.Lock()
		defer r.deliveryMu.Unlock()
		if r.suspended.Load() || r.dirtyGen.Load() != gen || r.targetSize() != (renderSize{w, h}) {
			r.renderWorker.RequestRedraw()
			return true, nil // mpv consumed the render, even though the timeline changed
		}
		r.setLastSurface(slot.surface, w, h)
		const frameKind = mpv.RenderFramePresent | mpv.RenderFrameRedraw | mpv.RenderFrameRepeat
		r.submitSurface(slot.surface, target, ok && flags&frameKind == mpv.RenderFramePresent)
		r.renderedGen.Store(gen)
		return true, nil
	}, nil)
}

func syncIOSRenderedFrame() {
	if iosGL.symGLFenceSync != 0 && iosGL.symGLClientWaitSync != 0 && iosGL.symGLDeleteSync != 0 {
		fence, _, _ := purego.SyscallN(iosGL.symGLFenceSync, uintptr(glSyncGPUCommandsComplete), 0)
		if fence != 0 {
			if iosGL.symGLFlush != 0 {
				purego.SyscallN(iosGL.symGLFlush)
			}
			// Limit the CPU-intensive fence wait to one 120 Hz refresh.
			// On timeout glFinish still completes the writes before Metal reads.
			const fenceWait = time.Second / 120
			status, _, _ := purego.SyscallN(iosGL.symGLClientWaitSync, fence, uintptr(glSyncFlushCommandsBit), uintptr(fenceWait))
			purego.SyscallN(iosGL.symGLDeleteSync, fence)
			if uint32(status) == glAlreadySignaled || uint32(status) == glConditionSatisfied {
				return
			}
		}
	}
	purego.SyscallN(iosGL.symGLFinish)
}
