//go:build darwin && !ios

package player

import (
	"errors"
	"fmt"
	"image"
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

	"github.com/arixbit/mygo-player/internal/mpv"
)

// macOS CGL / OpenGL / IOSurface / CoreFoundation constants verified against MacOSX.sdk.
const (
	kCGLPFANoRecovery            int32 = 72
	kCGLPFAAccelerated           int32 = 73
	kCGLPFAAllowOfflineRenderers int32 = 96
	kCGLPFAOpenGLProfile         int32 = 99
	kCGLOGLPVersion32Core        int32 = 0x3200

	glRGBA                    uint32 = 0x1908
	glRGBA8                   uint32 = 0x8058
	glBGRA                    uint32 = 0x80E1
	glUnsignedInt8888Rev      uint32 = 0x8367
	glRenderer                uint32 = 0x1F01
	glLinear                  int32  = 0x2601
	glClampToEdge             int32  = 0x812F
	glTextureMagFilter        uint32 = 0x2800
	glTextureMinFilter        uint32 = 0x2801
	glTextureWrapS            uint32 = 0x2802
	glTextureWrapT            uint32 = 0x2803
	glTextureRectangle        uint32 = 0x84F5
	glFramebuffer             uint32 = 0x8D40
	glColorAttachment0        uint32 = 0x8CE0
	glFramebufferComplete     uint32 = 0x8CD5
	glSyncGPUCommandsComplete uint32 = 0x9117
	glSyncFlushCommandsBit    uint32 = 0x00000001
	glAlreadySignaled         uint32 = 0x911A
	glConditionSatisfied      uint32 = 0x911C
	kCFNumberSInt32Type       int64  = 3
	kCVPixelFormatTypeBGRA    int32  = 0x42475241 // 'BGRA'

	// native.Texture retains pending + shown + 3 in-flight surfaces (= 5 max),
	// so 6 slots guarantees a free IOSurfaceIsInUse == 0 slot in steady state.
	surfacePoolCap = 6
	// During rapid live window resizing, keep transient allocations small so
	// intermediate pixel sizes do not churn 6 IOSurfaces/FBOs per drag frame.
	transientPoolCap   = 3
	resizeBurstWindow  = 150 * time.Millisecond
	maxRetiredSlots    = 6
	fenceWaitTimeoutNS = uint64(2 * time.Second)
)

func defaultHWDec() HWDecMode { return HWDecAutoSafe }

func defaultAudioOutput() string { return "" }

var apiTypeOpenGL = []byte("opengl\x00")

var darwinGL struct {
	once sync.Once
	err  error

	glHandle uintptr

	cglChoosePixelFormat  func(attribs *int32, pix *uintptr, npix *int32) int32
	cglDestroyPixelFormat func(pix uintptr) int32
	cglCreateContext      func(pix uintptr, share uintptr, ctx *uintptr) int32
	cglDestroyContext     func(ctx uintptr) int32
	cglSetCurrentContext  func(ctx uintptr) int32
	cglTexImageIOSurface  uintptr // 9-arg C call invoked via purego.SyscallN

	glGenFramebuffers        func(n int32, ids *uint32)
	glDeleteFramebuffers     func(n int32, ids *uint32)
	glBindFramebuffer        func(target uint32, fbo uint32)
	glFramebufferTexture2D   func(target, attachment, textarget uint32, tex uint32, level int32)
	glCheckFramebufferStatus func(target uint32) uint32
	glGenTextures            func(n int32, ids *uint32)
	glDeleteTextures         func(n int32, ids *uint32)
	glBindTexture            func(target uint32, tex uint32)
	glTexParameteri          func(target, pname uint32, param int32)
	glFlush                  func()
	glFinish                 func()
	glFenceSync              func(condition, flags uint32) uintptr
	glClientWaitSync         func(sync uintptr, flags uint32, timeout uint64) uint32
	glDeleteSync             func(sync uintptr)
	glGetString              func(name uint32) uintptr

	cfNumberCreate     func(alloc uintptr, typ int64, val unsafe.Pointer) uintptr
	cfDictionaryCreate func(alloc uintptr, keys, vals unsafe.Pointer, num int64, keyCB, valCB uintptr) uintptr
	cfRetain           func(cf uintptr) uintptr
	cfRelease          func(cf uintptr)
	cfDictKeyCB        uintptr
	cfDictValCB        uintptr

	ioSurfaceCreate  func(props uintptr) uintptr
	ioSurfaceIsInUse func(surf uintptr) uint8
	keyWidth         uintptr
	keyHeight        uintptr
	keyBytesPerElem  uintptr
	keyPixelFormat   uintptr

	// Direct symbol addresses for zero-reflect per-frame and screenshot syscalls.
	symGLFlush            uintptr
	symGLFinish           uintptr
	symGLFenceSync        uintptr
	symGLClientWaitSync   uintptr
	symGLDeleteSync       uintptr
	symCFRetain           uintptr
	symCFRelease          uintptr
	symIOSurfaceIsInUse   uintptr
	symIOSurfaceLock      uintptr
	symIOSurfaceUnlock    uintptr
	symIOSurfaceBaseAddr  uintptr
	symIOSurfaceRowBytes  uintptr
	symIOSurfaceWidth     uintptr
	symIOSurfaceHeight    uintptr
	symIOSurfacePixelFmt  uintptr
	symIOSurfaceIncUse    uintptr
	symIOSurfaceDecUse    uintptr

	getProcAddrCB uintptr
}

func initDarwinGL() error {
	darwinGL.once.Do(func() {
		open := func(path string) (uintptr, error) {
			h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
			if err != nil {
				return 0, fmt.Errorf("dlopen %s: %w", path, err)
			}
			return h, nil
		}
		gl, err := open("/System/Library/Frameworks/OpenGL.framework/OpenGL")
		if err != nil {
			darwinGL.err = err
			return
		}
		cf, err := open("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation")
		if err != nil {
			darwinGL.err = err
			return
		}
		io, err := open("/System/Library/Frameworks/IOSurface.framework/IOSurface")
		if err != nil {
			darwinGL.err = err
			return
		}
		darwinGL.glHandle = gl

		sym := func(lib uintptr, name string) (uintptr, error) {
			p, err := purego.Dlsym(lib, name)
			if err != nil {
				return 0, fmt.Errorf("dlsym %s: %w", name, err)
			}
			return p, nil
		}
		globalPtr := func(lib uintptr, name string) (uintptr, error) {
			p, err := sym(lib, name)
			if err != nil {
				return 0, err
			}
			return **(**uintptr)(unsafe.Pointer(&p)), nil
		}

		if darwinGL.cglTexImageIOSurface, err = sym(gl, "CGLTexImageIOSurface2D"); err != nil {
			darwinGL.err = err
			return
		}
		if darwinGL.cfDictKeyCB, err = sym(cf, "kCFTypeDictionaryKeyCallBacks"); err != nil {
			darwinGL.err = err
			return
		}
		if darwinGL.cfDictValCB, err = sym(cf, "kCFTypeDictionaryValueCallBacks"); err != nil {
			darwinGL.err = err
			return
		}
		if darwinGL.keyWidth, err = globalPtr(io, "kIOSurfaceWidth"); err != nil {
			darwinGL.err = err
			return
		}
		if darwinGL.keyHeight, err = globalPtr(io, "kIOSurfaceHeight"); err != nil {
			darwinGL.err = err
			return
		}
		if darwinGL.keyBytesPerElem, err = globalPtr(io, "kIOSurfaceBytesPerElement"); err != nil {
			darwinGL.err = err
			return
		}
		if darwinGL.keyPixelFormat, err = globalPtr(io, "kIOSurfacePixelFormat"); err != nil {
			darwinGL.err = err
			return
		}

		reg := func(fptr any, lib uintptr, name string) error {
			p, err := sym(lib, name)
			if err != nil {
				return err
			}
			purego.RegisterFunc(fptr, p)
			return nil
		}

		for _, item := range []struct {
			ptr  any
			lib  uintptr
			name string
		}{
			{&darwinGL.cglChoosePixelFormat, gl, "CGLChoosePixelFormat"},
			{&darwinGL.cglDestroyPixelFormat, gl, "CGLDestroyPixelFormat"},
			{&darwinGL.cglCreateContext, gl, "CGLCreateContext"},
			{&darwinGL.cglDestroyContext, gl, "CGLDestroyContext"},
			{&darwinGL.cglSetCurrentContext, gl, "CGLSetCurrentContext"},
			{&darwinGL.glGenFramebuffers, gl, "glGenFramebuffers"},
			{&darwinGL.glDeleteFramebuffers, gl, "glDeleteFramebuffers"},
			{&darwinGL.glBindFramebuffer, gl, "glBindFramebuffer"},
			{&darwinGL.glFramebufferTexture2D, gl, "glFramebufferTexture2D"},
			{&darwinGL.glCheckFramebufferStatus, gl, "glCheckFramebufferStatus"},
			{&darwinGL.glGenTextures, gl, "glGenTextures"},
			{&darwinGL.glDeleteTextures, gl, "glDeleteTextures"},
			{&darwinGL.glBindTexture, gl, "glBindTexture"},
			{&darwinGL.glTexParameteri, gl, "glTexParameteri"},
			{&darwinGL.glFlush, gl, "glFlush"},
			{&darwinGL.glFinish, gl, "glFinish"},
			{&darwinGL.glGetString, gl, "glGetString"},
			{&darwinGL.cfNumberCreate, cf, "CFNumberCreate"},
			{&darwinGL.cfDictionaryCreate, cf, "CFDictionaryCreate"},
			{&darwinGL.cfRetain, cf, "CFRetain"},
			{&darwinGL.cfRelease, cf, "CFRelease"},
			{&darwinGL.ioSurfaceCreate, io, "IOSurfaceCreate"},
			{&darwinGL.ioSurfaceIsInUse, io, "IOSurfaceIsInUse"},
		} {
			if err := reg(item.ptr, item.lib, item.name); err != nil {
				darwinGL.err = err
				return
			}
		}

		// Optional OpenGL 3.2 fence sync primitives (fallback to glFinish if unavailable).
		_ = reg(&darwinGL.glFenceSync, gl, "glFenceSync")
		_ = reg(&darwinGL.glClientWaitSync, gl, "glClientWaitSync")
		_ = reg(&darwinGL.glDeleteSync, gl, "glDeleteSync")

		// Resolve raw symbol addresses for zero-reflect hot-path syscalls.
		darwinGL.symGLFlush, _ = sym(gl, "glFlush")
		darwinGL.symGLFinish, _ = sym(gl, "glFinish")
		darwinGL.symGLFenceSync, _ = sym(gl, "glFenceSync")
		darwinGL.symGLClientWaitSync, _ = sym(gl, "glClientWaitSync")
		darwinGL.symGLDeleteSync, _ = sym(gl, "glDeleteSync")
		darwinGL.symCFRetain, _ = sym(cf, "CFRetain")
		darwinGL.symCFRelease, _ = sym(cf, "CFRelease")
		darwinGL.symIOSurfaceIsInUse, _ = sym(io, "IOSurfaceIsInUse")
		darwinGL.symIOSurfaceLock, _ = sym(io, "IOSurfaceLock")
		darwinGL.symIOSurfaceUnlock, _ = sym(io, "IOSurfaceUnlock")
		darwinGL.symIOSurfaceBaseAddr, _ = sym(io, "IOSurfaceGetBaseAddress")
		darwinGL.symIOSurfaceRowBytes, _ = sym(io, "IOSurfaceGetBytesPerRow")
		darwinGL.symIOSurfaceWidth, _ = sym(io, "IOSurfaceGetWidth")
		darwinGL.symIOSurfaceHeight, _ = sym(io, "IOSurfaceGetHeight")
		darwinGL.symIOSurfacePixelFmt, _ = sym(io, "IOSurfaceGetPixelFormat")
		darwinGL.symIOSurfaceIncUse, _ = sym(io, "IOSurfaceIncrementUseCount")
		darwinGL.symIOSurfaceDecUse, _ = sym(io, "IOSurfaceDecrementUseCount")

		// One permanent callback shared across all mpv render contexts.
		darwinGL.getProcAddrCB = purego.NewCallback(func(_ uintptr, namePtr uintptr) uintptr {
			if namePtr == 0 {
				return 0
			}
			name := ffi.GoString(*(*unsafe.Pointer)(unsafe.Pointer(&namePtr)))
			if name == "" {
				return 0
			}
			addr, err := purego.Dlsym(darwinGL.glHandle, name)
			if err != nil {
				return 0
			}
			return addr
		})
	})
	return darwinGL.err
}

type surfaceSlot struct {
	surface uintptr
	tex     uint32
	fbo     uint32
}

type darwinRenderer struct {
	client *mpv.Client
	tex    *native.Texture

	renderWorker

	lastMu      sync.Mutex
	lastSurface uintptr // retained IOSurfaceRef of latest completed frame
	lastW       int
	lastH       int
	// dirtyGen is bumped on any mutation that can change the rendered frame;
	// renderedGen records the dirtyGen snapshot observed BEFORE rctx.Render
	// began. ReadLastSurfaceRGBA only succeeds when renderedGen == dirtyGen,
	// closing any race with an in-flight render of an older frame.
	dirtyGen    atomic.Uint64
	renderedGen atomic.Uint64
}

func (r *darwinRenderer) MarkSurfaceDirty() {
	r.dirtyGen.Add(1)
}

func (r *darwinRenderer) SetViewportSize(w, h int) {
	if r.renderWorker.setSize(&r.viewport, w, h) {
		r.dirtyGen.Add(1)
	}
}

func (r *darwinRenderer) SetVideoSize(w, h int) {
	if r.renderWorker.setSize(&r.video, w, h) {
		r.dirtyGen.Add(1)
	}
}

func (r *darwinRenderer) RequestRedraw() {
	r.dirtyGen.Add(1)
	r.renderWorker.RequestRedraw()
}

func (r *darwinRenderer) setLastSurface(surf uintptr, w, h int) {
	if surf != 0 {
		purego.SyscallN(darwinGL.symCFRetain, surf)
	}
	r.lastMu.Lock()
	old := r.lastSurface
	r.lastSurface = surf
	r.lastW = w
	r.lastH = h
	r.lastMu.Unlock()
	if old != 0 {
		purego.SyscallN(darwinGL.symCFRelease, old)
	}
}

// ReadLastSurfaceRGBA reads the latest fence-synced IOSurface directly from
// unified GPU/CPU memory into a tightly packed RGBA image without invoking
// libmpv's slow OpenGL glReadPixels screenshot path. Returns (nil, false) if
// no clean, up-to-date IOSurface is available.
func (r *darwinRenderer) ReadLastSurfaceRGBA() (*image.RGBA, bool) {
	dirty := r.dirtyGen.Load()
	if r.renderedGen.Load() != dirty || r.forceRedraw.Load() {
		return nil, false
	}
	if darwinGL.symIOSurfaceLock == 0 || darwinGL.symIOSurfaceUnlock == 0 ||
		darwinGL.symIOSurfaceBaseAddr == 0 || darwinGL.symIOSurfaceRowBytes == 0 ||
		darwinGL.symIOSurfacePixelFmt == 0 || darwinGL.symIOSurfaceIncUse == 0 ||
		darwinGL.symIOSurfaceDecUse == 0 {
		return nil, false
	}
	target := r.targetSize()
	r.lastMu.Lock()
	surf, w, h := r.lastSurface, r.lastW, r.lastH
	if surf != 0 {
		purego.SyscallN(darwinGL.symCFRetain, surf)
		purego.SyscallN(darwinGL.symIOSurfaceIncUse, surf)
	}
	r.lastMu.Unlock()
	if surf == 0 {
		return nil, false
	}
	defer func() {
		purego.SyscallN(darwinGL.symIOSurfaceDecUse, surf)
		purego.SyscallN(darwinGL.symCFRelease, surf)
	}()

	if w <= 0 || h <= 0 || (target.w > 0 && target.h > 0 && (w != target.w || h != target.h)) {
		return nil, false
	}
	fmtCode, _, _ := purego.SyscallN(darwinGL.symIOSurfacePixelFmt, surf)
	if int32(fmtCode) != kCVPixelFormatTypeBGRA {
		return nil, false
	}

	const kIOSurfaceLockReadOnly = 1
	if code, _, _ := purego.SyscallN(darwinGL.symIOSurfaceLock, surf, kIOSurfaceLockReadOnly, 0); int32(code) != 0 {
		return nil, false
	}
	defer purego.SyscallN(darwinGL.symIOSurfaceUnlock, surf, kIOSurfaceLockReadOnly, 0)

	base, _, _ := purego.SyscallN(darwinGL.symIOSurfaceBaseAddr, surf)
	stride, _, _ := purego.SyscallN(darwinGL.symIOSurfaceRowBytes, surf)
	rowBytes := w * 4
	if base == 0 || int(stride) < rowBytes {
		return nil, false
	}
	src := unsafe.Slice(*(**byte)(unsafe.Pointer(&base)), int(stride)*h)
	pix := make([]byte, rowBytes*h)
	swizzleRowsNonOverlapping(pix, src, h, rowBytes, int(stride), true, true)
	return &image.RGBA{Pix: pix, Stride: rowBytes, Rect: image.Rect(0, 0, w, h)}, true
}

func newRenderer(client *mpv.Client, _ func()) (*native.Texture, frameRenderer, error) {
	if err := initDarwinGL(); err != nil {
		return nil, nil, fmt.Errorf("player: macOS OpenGL/IOSurface init failed: %w", err)
	}
	tex := native.NewTexture()
	r := &darwinRenderer{client: client, tex: tex}
	if err := r.start(false, r.run); err != nil {
		return nil, nil, err
	}
	return tex, r, nil
}

func (r *darwinRenderer) FrameSize() (int, int) {
	if r.tex == nil {
		return 0, 0
	}
	w, h := r.tex.Size()
	return int(w), int(h)
}

func (r *darwinRenderer) ImageSource() ui.ImageSource {
	return r.tex
}

func (r *darwinRenderer) run(ready chan<- error) {
	// CGLContextObj is bound to the OS thread for the entire renderer lifetime.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	cglCtx, accelerated, err := createCGLContext()
	if err != nil {
		ready <- err
		return
	}
	defer func() {
		darwinGL.cglSetCurrentContext(0)
		darwinGL.cglDestroyContext(cglCtx)
	}()

	if code := darwinGL.cglSetCurrentContext(cglCtx); code != 0 {
		ready <- fmt.Errorf("player: CGLSetCurrentContext failed (%d)", code)
		return
	}

	softwareGL := !accelerated || isSoftwareGLRenderer()
	if softwareGL {
		// Apple Software OpenGL Renderer (used on headless macOS VMs without a
		// hardware GPU) miscompiles mpv's multi-pass LUT scaler shaders in its
		// LLVM GLSL JIT, producing white/black frames. Single-pass dumb mode
		// avoids the broken LUT FBO passes while keeping video + subtitle output
		// intact through IOSurface / native.Texture.
		_ = r.client.SetPropertyString("gpu-dumb-mode", "yes")
	}

	initParams := mpv.OpenGLInitParams{
		GetProcAddress: darwinGL.getProcAddrCB,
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
		ready <- fmt.Errorf("player: create mpv OpenGL render context: %w", err)
		return
	}

	pool := newSurfacePool(
		func(w, h int) (*surfaceSlot, error) { return createSlot(cglCtx, w, h) },
		destroySlot,
		func(s *surfaceSlot) bool {
			r, _, _ := purego.SyscallN(darwinGL.symIOSurfaceIsInUse, s.surface)
			return uint8(r) != 0
		},
	)
	defer func() {
		// Release retained screenshot reference BEFORE destroying GL pool & CGL context.
		r.setLastSurface(0, 0, 0)
		// Free mpv render context BEFORE destroying GL pool & CGL context.
		rctx.Free()
		pool.destroyAll()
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

	r.renderFrames(rctx, func(w, h int, _ bool) bool {
		// Snapshot dirtyGen BEFORE rendering so any concurrent Seek/Open/property
		// mutation during rctx.Render keeps renderedGen < dirtyGen.
		gen := r.dirtyGen.Load()

		slot, err := pool.acquire(w, h, time.Now())
		if err != nil {
			return false
		}

		fbo = mpv.OpenGLFBO{
			FBO:            int32(slot.fbo),
			W:              int32(w),
			H:              int32(h),
			InternalFormat: int32(glRGBA8),
		}
		// Keep FLIP_Y = 0: OpenGL FBO memory row 0 (NDC y = -1) maps directly
		// to IOSurface/Metal row 0 (top of image), so libmpv's default FBO
		// orientation is upright when sampled by MyGo's Metal renderer.
		flipY = 0
		err = rctx.Render(renderParams[:])
		if err != nil {
			return false
		}

		// Synchronize just this frame's GL commands via a GLsync fence on
		// hardware GPUs (or glFinish on Apple Software OpenGL Renderer / as
		// fallback) so IOSurface backing memory is complete before Metal or
		// CPU (IOSurfaceLock) reads it.
		syncRenderedFrame(softwareGL)

		// Present takes ownership of one CF reference to the IOSurfaceRef.
		purego.SyscallN(darwinGL.symCFRetain, slot.surface)
		r.tex.Present(slot.surface)
		r.setLastSurface(slot.surface, w, h)
		r.renderedGen.Store(gen)
		return true
	}, nil)
}

func syncRenderedFrame(softwareGL bool) {
	// Apple Software OpenGL Renderer reports glClientWaitSync as
	// GL_ALREADY_SIGNALED without committing its deferred rasterizer buffer
	// into the IOSurface backing store, so software contexts must glFinish.
	if !softwareGL && darwinGL.symGLFenceSync != 0 && darwinGL.symGLClientWaitSync != 0 && darwinGL.symGLDeleteSync != 0 {
		fence, _, _ := purego.SyscallN(darwinGL.symGLFenceSync, uintptr(glSyncGPUCommandsComplete), 0)
		if fence != 0 {
			// Explicitly flush so CGL always publishes FBO writes to the
			// IOSurface even when glClientWaitSync returns GL_ALREADY_SIGNALED.
			purego.SyscallN(darwinGL.symGLFlush)
			status, _, _ := purego.SyscallN(darwinGL.symGLClientWaitSync, fence, uintptr(glSyncFlushCommandsBit), uintptr(fenceWaitTimeoutNS))
			purego.SyscallN(darwinGL.symGLDeleteSync, fence)
			if uint32(status) == glAlreadySignaled || uint32(status) == glConditionSatisfied {
				return
			}
		}
	}
	purego.SyscallN(darwinGL.symGLFinish)
}

// surfacePool manages IOSurface+FBO slots for darwinRenderer, caching the
// previous size in standby (instant fullscreen <-> windowed reuse) and
// limiting transient allocations during rapid live window resize bursts.
type surfacePool struct {
	create  func(w, h int) (*surfaceSlot, error)
	destroy func(*surfaceSlot)
	inUse   func(*surfaceSlot) bool

	activeW, activeH   int
	active             []*surfaceSlot
	standbyW, standbyH int
	standby            []*surfaceSlot
	retired            []*surfaceSlot
	rrIdx              int
	lastResize         time.Time
}

func newSurfacePool(create func(w, h int) (*surfaceSlot, error), destroy func(*surfaceSlot), inUse func(*surfaceSlot) bool) *surfacePool {
	return &surfacePool{create: create, destroy: destroy, inUse: inUse}
}

func (p *surfacePool) acquire(w, h int, now time.Time) (*surfaceSlot, error) {
	p.reclaimRetired()

	if p.activeW != w || p.activeH != h {
		if p.standbyW == w && p.standbyH == h && len(p.standby) > 0 {
			p.active, p.standby = p.standby, p.active
			p.activeW, p.standbyW = p.standbyW, p.activeW
			p.activeH, p.standbyH = p.standbyH, p.activeH
		} else {
			p.retireSlots(p.standby)
			p.standby, p.standbyW, p.standbyH = nil, 0, 0
			if len(p.active) > 0 {
				p.standby, p.standbyW, p.standbyH = p.active, p.activeW, p.activeH
			}
			p.active, p.activeW, p.activeH = nil, w, h
		}
		p.rrIdx = 0
		p.lastResize = now
	}

	for _, s := range p.active {
		if !p.inUse(s) {
			return s, nil
		}
	}

	capLimit := surfacePoolCap
	if !p.lastResize.IsZero() && now.Sub(p.lastResize) < resizeBurstWindow {
		capLimit = transientPoolCap
	}
	if len(p.active) < capLimit {
		s, err := p.create(w, h)
		if err != nil {
			return nil, err
		}
		p.active = append(p.active, s)
		return s, nil
	}

	s := p.active[p.rrIdx%len(p.active)]
	p.rrIdx++
	return s, nil
}

func (p *surfacePool) retireSlots(slots []*surfaceSlot) {
	for _, s := range slots {
		if !p.inUse(s) {
			p.destroy(s)
		} else {
			p.retired = append(p.retired, s)
		}
	}
	for len(p.retired) > maxRetiredSlots {
		p.destroy(p.retired[0])
		p.retired = p.retired[1:]
	}
}

func (p *surfacePool) reclaimRetired() {
	if len(p.retired) == 0 {
		return
	}
	kept := p.retired[:0]
	for _, s := range p.retired {
		if !p.inUse(s) {
			p.destroy(s)
		} else {
			kept = append(kept, s)
		}
	}
	p.retired = kept
}

func (p *surfacePool) destroyAll() {
	for _, s := range p.active {
		p.destroy(s)
	}
	for _, s := range p.standby {
		p.destroy(s)
	}
	for _, s := range p.retired {
		p.destroy(s)
	}
	p.active, p.standby, p.retired = nil, nil, nil
	p.activeW, p.activeH, p.standbyW, p.standbyH = 0, 0, 0, 0
	p.rrIdx = 0
}

func createCGLContext() (uintptr, bool, error) {
	type candidate struct {
		attribs     []int32
		accelerated bool
	}
	tryAttribs := []candidate{
		{
			attribs: []int32{
				kCGLPFAOpenGLProfile, kCGLOGLPVersion32Core,
				kCGLPFAAccelerated,
				kCGLPFANoRecovery,
				kCGLPFAAllowOfflineRenderers,
				0,
			},
			accelerated: true,
		},
		{
			attribs: []int32{
				kCGLPFAOpenGLProfile, kCGLOGLPVersion32Core,
				kCGLPFAAllowOfflineRenderers,
				0,
			},
			accelerated: false,
		},
	}
	var pix uintptr
	var npix int32
	var lastCode int32
	var accelerated bool
	for _, c := range tryAttribs {
		lastCode = darwinGL.cglChoosePixelFormat(&c.attribs[0], &pix, &npix)
		runtime.KeepAlive(c.attribs)
		if lastCode == 0 && pix != 0 {
			accelerated = c.accelerated
			break
		}
	}
	if pix == 0 {
		return 0, false, fmt.Errorf("player: CGLChoosePixelFormat failed (%d)", lastCode)
	}
	defer darwinGL.cglDestroyPixelFormat(pix)

	var ctx uintptr
	if code := darwinGL.cglCreateContext(pix, 0, &ctx); code != 0 || ctx == 0 {
		return 0, false, fmt.Errorf("player: CGLCreateContext failed (%d)", code)
	}
	return ctx, accelerated, nil
}

func isSoftwareGLRenderer() bool {
	if darwinGL.glGetString == nil {
		return false
	}
	ptr := darwinGL.glGetString(glRenderer)
	if ptr == 0 {
		return false
	}
	name := ffi.GoString(*(*unsafe.Pointer)(unsafe.Pointer(&ptr)))
	return strings.Contains(strings.ToLower(name), "software")
}

func createIOSurfaceBGRA(w, h int) (uintptr, error) {
	makeNum := func(v int32) uintptr {
		return darwinGL.cfNumberCreate(0, kCFNumberSInt32Type, unsafe.Pointer(&v))
	}
	nW := makeNum(int32(w))
	nH := makeNum(int32(h))
	nBPE := makeNum(4)
	nFmt := makeNum(kCVPixelFormatTypeBGRA)
	defer func() {
		darwinGL.cfRelease(nW)
		darwinGL.cfRelease(nH)
		darwinGL.cfRelease(nBPE)
		darwinGL.cfRelease(nFmt)
	}()

	keys := [4]uintptr{
		darwinGL.keyWidth,
		darwinGL.keyHeight,
		darwinGL.keyBytesPerElem,
		darwinGL.keyPixelFormat,
	}
	vals := [4]uintptr{nW, nH, nBPE, nFmt}
	dict := darwinGL.cfDictionaryCreate(
		0,
		unsafe.Pointer(&keys[0]),
		unsafe.Pointer(&vals[0]),
		int64(len(keys)),
		darwinGL.cfDictKeyCB,
		darwinGL.cfDictValCB,
	)
	runtime.KeepAlive(&keys)
	runtime.KeepAlive(&vals)
	if dict == 0 {
		return 0, errors.New("player: CFDictionaryCreate returned NULL")
	}
	defer darwinGL.cfRelease(dict)

	surf := darwinGL.ioSurfaceCreate(dict)
	if surf == 0 {
		return 0, fmt.Errorf("player: IOSurfaceCreate(%dx%d) failed", w, h)
	}
	return surf, nil
}

func createSlot(cglCtx uintptr, w, h int) (*surfaceSlot, error) {
	surf, err := createIOSurfaceBGRA(w, h)
	if err != nil {
		return nil, err
	}

	var tex uint32
	darwinGL.glGenTextures(1, &tex)
	darwinGL.glBindTexture(glTextureRectangle, tex)
	darwinGL.glTexParameteri(glTextureRectangle, glTextureMinFilter, glLinear)
	darwinGL.glTexParameteri(glTextureRectangle, glTextureMagFilter, glLinear)
	darwinGL.glTexParameteri(glTextureRectangle, glTextureWrapS, glClampToEdge)
	darwinGL.glTexParameteri(glTextureRectangle, glTextureWrapT, glClampToEdge)

	code, _, _ := purego.SyscallN(
		darwinGL.cglTexImageIOSurface,
		cglCtx,
		uintptr(glTextureRectangle),
		uintptr(glRGBA),
		uintptr(w),
		uintptr(h),
		uintptr(glBGRA),
		uintptr(glUnsignedInt8888Rev),
		surf,
		0,
	)
	if int32(code) != 0 {
		darwinGL.glBindTexture(glTextureRectangle, 0)
		darwinGL.glDeleteTextures(1, &tex)
		darwinGL.cfRelease(surf)
		return nil, fmt.Errorf("player: CGLTexImageIOSurface2D(%dx%d) failed (%d)", w, h, int32(code))
	}

	var fbo uint32
	darwinGL.glGenFramebuffers(1, &fbo)
	darwinGL.glBindFramebuffer(glFramebuffer, fbo)
	darwinGL.glFramebufferTexture2D(glFramebuffer, glColorAttachment0, glTextureRectangle, tex, 0)
	status := darwinGL.glCheckFramebufferStatus(glFramebuffer)
	darwinGL.glBindFramebuffer(glFramebuffer, 0)
	darwinGL.glBindTexture(glTextureRectangle, 0)
	if status != glFramebufferComplete {
		darwinGL.glDeleteFramebuffers(1, &fbo)
		darwinGL.glDeleteTextures(1, &tex)
		darwinGL.cfRelease(surf)
		return nil, fmt.Errorf("player: FBO incomplete (0x%x) for %dx%d", status, w, h)
	}

	return &surfaceSlot{
		surface: surf,
		tex:     tex,
		fbo:     fbo,
	}, nil
}

func destroySlot(s *surfaceSlot) {
	if s == nil {
		return
	}
	if s.fbo != 0 {
		fbo := s.fbo
		darwinGL.glDeleteFramebuffers(1, &fbo)
		s.fbo = 0
	}
	if s.tex != 0 {
		tex := s.tex
		darwinGL.glDeleteTextures(1, &tex)
		s.tex = 0
	}
	if s.surface != 0 {
		darwinGL.cfRelease(s.surface)
		s.surface = 0
	}
}
