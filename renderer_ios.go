//go:build ios

package player

/*
#cgo CFLAGS: -x objective-c -fobjc-arc -Wno-deprecated-declarations
#cgo LDFLAGS: -framework OpenGLES -framework CoreVideo -framework CoreFoundation -framework IOSurface

#include <stdint.h>
#include <CoreFoundation/CoreFoundation.h>
#include <CoreVideo/CoreVideo.h>
#include <IOSurface/IOSurfaceRef.h>
#include <OpenGLES/EAGL.h>
#include <OpenGLES/ES3/gl.h>
#include <OpenGLES/ES3/glext.h>

static uintptr_t mygo_ios_eagl_create(void) {
	EAGLContext *ctx = [[EAGLContext alloc] initWithAPI:kEAGLRenderingAPIOpenGLES3];
	if (ctx == nil) {
		ctx = [[EAGLContext alloc] initWithAPI:kEAGLRenderingAPIOpenGLES2];
	}
	if (ctx == nil) {
		return 0;
	}
	return (uintptr_t)CFBridgingRetain(ctx);
}

static int mygo_ios_eagl_set_current(uintptr_t ctxRef) {
	if (ctxRef == 0) {
		return [EAGLContext setCurrentContext:nil] ? 1 : 0;
	}
	EAGLContext *ctx = (__bridge EAGLContext *)(void *)ctxRef;
	return [EAGLContext setCurrentContext:ctx] ? 1 : 0;
}

static void mygo_ios_eagl_destroy(uintptr_t ctxRef) {
	if (ctxRef != 0) {
		CFRelease((CFTypeRef)(void *)ctxRef);
	}
}

static int32_t mygo_ios_cv_tex_cache_create(uintptr_t ctxRef, uintptr_t *cacheOut) {
	EAGLContext *ctx = (__bridge EAGLContext *)(void *)ctxRef;
	CVOpenGLESTextureCacheRef cache = NULL;
	CVReturn rc = CVOpenGLESTextureCacheCreate(kCFAllocatorDefault, NULL, ctx, NULL, &cache);
	if (rc == kCVReturnSuccess && cache != NULL) {
		*cacheOut = (uintptr_t)cache;
	}
	return (int32_t)rc;
}

static void mygo_ios_cv_tex_cache_flush(uintptr_t cacheRef) {
	if (cacheRef != 0) {
		CVOpenGLESTextureCacheFlush((CVOpenGLESTextureCacheRef)(void *)cacheRef, 0);
	}
}

static void mygo_ios_cv_tex_cache_release(uintptr_t cacheRef) {
	if (cacheRef != 0) {
		CFRelease((CFTypeRef)(void *)cacheRef);
	}
}

// Creates an IOSurface-backed BGRA CVPixelBuffer, binds it to an OpenGL ES
// texture via CVOpenGLESTextureCache, and attaches it to an FBO.
// Using C here guarantees exact Apple ARM64/x86_64 ABI stack layout for
// CVOpenGLESTextureCacheCreateTextureFromImage's 12 parameters.
static int32_t mygo_ios_create_slot(
	uintptr_t cacheRef,
	int32_t width,
	int32_t height,
	uintptr_t *surfaceOut,
	uintptr_t *pixelBufferOut,
	uintptr_t *cvTexOut,
	uint32_t *texOut,
	uint32_t *fboOut
) {
	CFDictionaryRef empty = CFDictionaryCreate(
		kCFAllocatorDefault, NULL, NULL, 0,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks
	);
	if (empty == NULL) {
		return -1;
	}
	const void *keys[2] = {
		kCVPixelBufferIOSurfacePropertiesKey,
		kCVPixelBufferOpenGLESCompatibilityKey,
	};
	const void *vals[2] = {
		empty,
		kCFBooleanTrue,
	};
	CFDictionaryRef attrs = CFDictionaryCreate(
		kCFAllocatorDefault, keys, vals, 2,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks
	);
	CFRelease(empty);
	if (attrs == NULL) {
		return -2;
	}

	CVPixelBufferRef pb = NULL;
	CVReturn rc = CVPixelBufferCreate(
		kCFAllocatorDefault,
		(size_t)width,
		(size_t)height,
		kCVPixelFormatType_32BGRA,
		attrs,
		&pb
	);
	CFRelease(attrs);
	if (rc != kCVReturnSuccess || pb == NULL) {
		return (int32_t)(rc != 0 ? rc : -3);
	}

	IOSurfaceRef surf = CVPixelBufferGetIOSurface(pb);
	if (surf == NULL) {
		CVPixelBufferRelease(pb);
		return -4;
	}

	CVOpenGLESTextureRef cvTex = NULL;
	rc = CVOpenGLESTextureCacheCreateTextureFromImage(
		kCFAllocatorDefault,
		(CVOpenGLESTextureCacheRef)(void *)cacheRef,
		pb,
		NULL,
		GL_TEXTURE_2D,
		GL_RGBA,
		(GLsizei)width,
		(GLsizei)height,
		GL_BGRA_EXT,
		GL_UNSIGNED_BYTE,
		0,
		&cvTex
	);
	if (rc != kCVReturnSuccess || cvTex == NULL) {
		CVPixelBufferRelease(pb);
		return (int32_t)(rc != 0 ? rc : -5);
	}

	GLenum target = CVOpenGLESTextureGetTarget(cvTex);
	GLuint tex = CVOpenGLESTextureGetName(cvTex);
	glBindTexture(target, tex);
	glTexParameteri(target, GL_TEXTURE_MIN_FILTER, GL_LINEAR);
	glTexParameteri(target, GL_TEXTURE_MAG_FILTER, GL_LINEAR);
	glTexParameteri(target, GL_TEXTURE_WRAP_S, GL_CLAMP_TO_EDGE);
	glTexParameteri(target, GL_TEXTURE_WRAP_T, GL_CLAMP_TO_EDGE);

	GLuint fbo = 0;
	glGenFramebuffers(1, &fbo);
	glBindFramebuffer(GL_FRAMEBUFFER, fbo);
	glFramebufferTexture2D(GL_FRAMEBUFFER, GL_COLOR_ATTACHMENT0, target, tex, 0);
	GLenum status = glCheckFramebufferStatus(GL_FRAMEBUFFER);
	glBindFramebuffer(GL_FRAMEBUFFER, 0);
	glBindTexture(target, 0);
	if (status != GL_FRAMEBUFFER_COMPLETE) {
		glDeleteFramebuffers(1, &fbo);
		CFRelease(cvTex);
		CVPixelBufferRelease(pb);
		return -6;
	}

	CFRetain(surf);
	*surfaceOut = (uintptr_t)surf;
	*pixelBufferOut = (uintptr_t)pb;
	*cvTexOut = (uintptr_t)cvTex;
	*texOut = (uint32_t)tex;
	*fboOut = (uint32_t)fbo;
	return 0;
}

static void mygo_ios_destroy_slot(uintptr_t surfaceRef, uintptr_t pbRef, uintptr_t cvTexRef, uint32_t fbo) {
	if (fbo != 0) {
		GLuint id = (GLuint)fbo;
		glDeleteFramebuffers(1, &id);
	}
	if (cvTexRef != 0) {
		CFRelease((CFTypeRef)(void *)cvTexRef);
	}
	if (pbRef != 0) {
		CVPixelBufferRelease((CVPixelBufferRef)(void *)pbRef);
	}
	if (surfaceRef != 0) {
		CFRelease((CFTypeRef)(void *)surfaceRef);
	}
}
*/
import "C"

import (
	"fmt"
	"image"
	"runtime"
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

const (
	glRGBA8                   uint32 = 0x8058
	glSyncGPUCommandsComplete uint32 = 0x9117
	glSyncFlushCommandsBit    uint32 = 0x00000001
	glAlreadySignaled         uint32 = 0x911A
	glConditionSatisfied      uint32 = 0x911C
	kCVPixelFormatTypeBGRA    int32  = 0x42475241 // 'BGRA'
)

func defaultVOOptions() [][2]string { return [][2]string{{"vo", "libmpv"}} }

func defaultHWDec() HWDecMode { return HWDecAutoSafe }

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

		if iosGL.symGLFinish == 0 || iosGL.symCFRetain == 0 || iosGL.symCFRelease == 0 || iosGL.symIOSurfaceIsInUse == 0 {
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
	client *mpv.Client
	tex    *native.Texture

	renderWorker

	lastMu      sync.Mutex
	lastSurface uintptr
	lastW       int
	lastH       int
	dirtyGen    atomic.Uint64
	renderedGen atomic.Uint64
}

func (r *iosRenderer) MarkSurfaceDirty() {
	r.dirtyGen.Add(1)
}

func (r *iosRenderer) SetViewportSize(w, h int) {
	if r.renderWorker.setSize(&r.viewport, w, h) {
		r.dirtyGen.Add(1)
	}
}

func (r *iosRenderer) SetVideoSize(w, h int) {
	if r.renderWorker.setSize(&r.video, w, h) {
		r.dirtyGen.Add(1)
	}
}

func (r *iosRenderer) RequestRedraw() {
	r.dirtyGen.Add(1)
	r.renderWorker.RequestRedraw()
}

func (r *iosRenderer) setLastSurface(surf uintptr, w, h int) {
	if surf != 0 {
		purego.SyscallN(iosGL.symCFRetain, surf)
	}
	r.lastMu.Lock()
	old := r.lastSurface
	r.lastSurface = surf
	r.lastW = w
	r.lastH = h
	r.lastMu.Unlock()
	if old != 0 {
		purego.SyscallN(iosGL.symCFRelease, old)
	}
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

func newRenderer(client *mpv.Client, _ func()) (*native.Texture, frameRenderer, error) {
	if err := initIOSGL(); err != nil {
		return nil, nil, fmt.Errorf("player: iOS OpenGLES/IOSurface init failed: %w", err)
	}
	tex := native.NewTexture()
	r := &iosRenderer{client: client, tex: tex}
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

func (r *iosRenderer) ImageSource() ui.ImageSource {
	return r.tex
}

func (r *iosRenderer) run(ready chan<- error) {
	// EAGLContext is thread-local; bind this goroutine to one OS thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	eaglCtx := uintptr(C.mygo_ios_eagl_create())
	if eaglCtx == 0 {
		ready <- fmt.Errorf("player: failed to create iOS EAGLContext")
		return
	}
	defer func() {
		C.mygo_ios_eagl_set_current(0)
		C.mygo_ios_eagl_destroy(C.uintptr_t(eaglCtx))
	}()

	if C.mygo_ios_eagl_set_current(C.uintptr_t(eaglCtx)) == 0 {
		ready <- fmt.Errorf("player: [EAGLContext setCurrentContext:] failed")
		return
	}

	var texCache C.uintptr_t
	if rc := C.mygo_ios_cv_tex_cache_create(C.uintptr_t(eaglCtx), &texCache); rc != 0 || texCache == 0 {
		ready <- fmt.Errorf("player: CVOpenGLESTextureCacheCreate failed (%d)", int32(rc))
		return
	}
	defer C.mygo_ios_cv_tex_cache_release(texCache)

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
			var surf, pb, cvTex C.uintptr_t
			var tex, fbo C.uint32_t
			rc := C.mygo_ios_create_slot(texCache, C.int32_t(w), C.int32_t(h), &surf, &pb, &cvTex, &tex, &fbo)
			if rc != 0 {
				return nil, fmt.Errorf("player: iOS IOSurface/FBO slot(%dx%d) failed (%d)", w, h, int32(rc))
			}
			return &surfaceSlot{
				surface:     uintptr(surf),
				pixelBuffer: uintptr(pb),
				cvTexture:   uintptr(cvTex),
				tex:         uint32(tex),
				fbo:         uint32(fbo),
			}, nil
		},
		func(s *surfaceSlot) {
			if s == nil {
				return
			}
			C.mygo_ios_destroy_slot(C.uintptr_t(s.surface), C.uintptr_t(s.pixelBuffer), C.uintptr_t(s.cvTexture), C.uint32_t(s.fbo))
			s.surface, s.pixelBuffer, s.cvTexture, s.tex, s.fbo = 0, 0, 0, 0, 0
			C.mygo_ios_cv_tex_cache_flush(texCache)
		},
		func(s *surfaceSlot) bool {
			res, _, _ := purego.SyscallN(iosGL.symIOSurfaceIsInUse, s.surface)
			return uint8(res) != 0
		},
	)
	defer func() {
		r.setLastSurface(0, 0, 0)
		rctx.Free()
		pool.destroyAll()
		C.mygo_ios_cv_tex_cache_flush(texCache)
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
		flipY = 0
		if err := rctx.Render(renderParams[:]); err != nil {
			return false
		}

		syncIOSRenderedFrame()

		purego.SyscallN(iosGL.symCFRetain, slot.surface)
		r.tex.Present(slot.surface)
		r.setLastSurface(slot.surface, w, h)
		r.renderedGen.Store(gen)
		return true
	}, nil)
}

func syncIOSRenderedFrame() {
	if iosGL.symGLFenceSync != 0 && iosGL.symGLClientWaitSync != 0 && iosGL.symGLDeleteSync != 0 {
		fence, _, _ := purego.SyscallN(iosGL.symGLFenceSync, uintptr(glSyncGPUCommandsComplete), 0)
		if fence != 0 {
			if iosGL.symGLFlush != 0 {
				purego.SyscallN(iosGL.symGLFlush)
			}
			status, _, _ := purego.SyscallN(iosGL.symGLClientWaitSync, fence, uintptr(glSyncFlushCommandsBit), uintptr(fenceWaitTimeoutNS))
			purego.SyscallN(iosGL.symGLDeleteSync, fence)
			if uint32(status) == glAlreadySignaled || uint32(status) == glConditionSatisfied {
				return
			}
		}
	}
	purego.SyscallN(iosGL.symGLFinish)
}
