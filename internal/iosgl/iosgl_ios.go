//go:build ios

// Package iosgl owns the iOS EAGL and CoreVideo calls used by the renderer.
package iosgl

/*
#cgo CFLAGS: -x objective-c -fobjc-arc -Wno-deprecated-declarations
#cgo LDFLAGS: -framework OpenGLES -framework CoreVideo -framework CoreFoundation -framework CoreText -framework IOSurface

#include <stdint.h>
#include <stdlib.h>
#include <CoreFoundation/CoreFoundation.h>
#include <CoreText/CoreText.h>
#include <CoreVideo/CoreVideo.h>
#include <IOSurface/IOSurfaceRef.h>
#include <OpenGLES/EAGL.h>
#include <OpenGLES/EAGLIOSurface.h>
#include <OpenGLES/ES3/gl.h>
#include <OpenGLES/ES3/glext.h>
#include <TargetConditionals.h>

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

static CFDictionaryRef mygo_ios_pixel_buffer_attributes(void) {
	CFDictionaryRef empty = CFDictionaryCreate(
		kCFAllocatorDefault, NULL, NULL, 0,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks
	);
	if (empty == NULL) {
		return NULL;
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
	return attrs;
}

static GLuint mygo_ios_framebuffer(GLenum target, GLuint tex) {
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
		return 0;
	}
	return fbo;
}

// A direct GLES texture can outlive a single render without keeping a
// CVPixelBuffer (and its IOSurface use count) alive. Fall back to transient
// Core Video bindings if the driver cannot leave the surface recyclable.
static GLuint mygo_ios_surface_texture(IOSurfaceRef surface, int32_t width, int32_t height, GLuint *texOut) {
#if TARGET_OS_SIMULATOR
	(void)surface;
	(void)width;
	(void)height;
	(void)texOut;
	return 0;
#else
	GLuint tex = 0;
	glGenTextures(1, &tex);
	if (!tex) {
		return 0;
	}
	glBindTexture(GL_TEXTURE_2D, tex);
	BOOL ok = [[EAGLContext currentContext] texImageIOSurface:surface
		target:GL_TEXTURE_2D internalFormat:GL_RGBA width:width height:height
		format:GL_BGRA_EXT type:GL_UNSIGNED_BYTE plane:0];
	GLuint fbo = ok ? mygo_ios_framebuffer(GL_TEXTURE_2D, tex) : 0;
	if (!fbo || IOSurfaceIsInUse(surface)) {
		glBindTexture(GL_TEXTURE_2D, 0);
		glDeleteFramebuffers(1, &fbo);
		glDeleteTextures(1, &tex);
		return 0;
	}
	*texOut = tex;
	return fbo;
#endif
}

// The pool owns the storage, not a persistent pixel buffer. Core Video marks
// an IOSurface in use for as long as a pixel buffer wraps it.
static int32_t mygo_ios_new_surface(int32_t width, int32_t height, uintptr_t *surfaceOut,
	GLuint *texOut, GLuint *fboOut) {
	CFDictionaryRef attrs = mygo_ios_pixel_buffer_attributes();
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

	CFRetain(surf);
	CVPixelBufferRelease(pb);
	*surfaceOut = (uintptr_t)surf;
	*fboOut = mygo_ios_surface_texture(surf, width, height, texOut);
	return 0;
}

static void mygo_ios_release_surface(uintptr_t surfaceRef, GLuint tex, GLuint fbo) {
	glDeleteFramebuffers(1, &fbo);
	glDeleteTextures(1, &tex);
	if (surfaceRef != 0) {
		CFRelease((IOSurfaceRef)(void *)surfaceRef);
	}
}

static int32_t mygo_ios_bind_surface(uintptr_t cacheRef, uintptr_t surfaceRef, int32_t width,
	int32_t height, uintptr_t *pbOut, uintptr_t *cvTexOut, uint32_t *fboOut) {
	CFDictionaryRef attrs = mygo_ios_pixel_buffer_attributes();
	if (attrs == NULL) {
		return -2;
	}
	CVPixelBufferRef pb = NULL;
	CVReturn rc = CVPixelBufferCreateWithIOSurface(kCFAllocatorDefault,
		(IOSurfaceRef)(void *)surfaceRef, attrs, &pb);
	CFRelease(attrs);
	if (rc != kCVReturnSuccess || pb == NULL) {
		return (int32_t)(rc != 0 ? rc : -3);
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
	GLuint fbo = mygo_ios_framebuffer(target, tex);
	if (fbo == 0) {
		CFRelease(cvTex);
		CVPixelBufferRelease(pb);
		return -6;
	}

	*pbOut = (uintptr_t)pb;
	*cvTexOut = (uintptr_t)cvTex;
	*fboOut = (uint32_t)fbo;
	return 0;
}

static void mygo_ios_unbind_surface(uintptr_t cacheRef, uintptr_t pbRef, uintptr_t cvTexRef, uint32_t fbo) {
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
	mygo_ios_cv_tex_cache_flush(cacheRef);
}

static int mygo_ios_copy_font_path(CTFontRef font, char *buf, size_t bufLen) {
	if (font == NULL || buf == NULL || bufLen == 0) {
		return 0;
	}
	CFURLRef url = (CFURLRef)CTFontCopyAttribute(font, kCTFontURLAttribute);
	if (url == NULL) {
		return 0;
	}
	CFStringRef path = CFURLCopyFileSystemPath(url, kCFURLPOSIXPathStyle);
	CFRelease(url);
	if (path == NULL) {
		return 0;
	}
	Boolean ok = CFStringGetCString(path, buf, (CFIndex)bufLen, kCFStringEncodingUTF8);
	CFRelease(path);
	return ok ? 1 : 0;
}

static int mygo_ios_resolve_font_path(const char *name, int fallbackCJK, char *buf, size_t bufLen) {
	if (name == NULL || buf == NULL || bufLen == 0) {
		return 0;
	}
	CFStringRef cfName = CFStringCreateWithCString(kCFAllocatorDefault, name, kCFStringEncodingUTF8);
	if (cfName == NULL) {
		return 0;
	}
	CTFontRef font = CTFontCreateWithName(cfName, 16.0, NULL);
	CFRelease(cfName);
	if (font == NULL) {
		return 0;
	}
	if (fallbackCJK) {
		// UTF-8 for "中文测试"
		static const char sampleUTF8[] = "\xE4\xB8\xAD\xE6\x96\x87\xE6\xB5\x8B\xE8\xAF\x95";
		CFStringRef sample = CFStringCreateWithCString(kCFAllocatorDefault, sampleUTF8, kCFStringEncodingUTF8);
		if (sample != NULL) {
			CTFontRef fb = CTFontCreateForString(font, sample, CFRangeMake(0, CFStringGetLength(sample)));
			CFRelease(sample);
			if (fb != NULL) {
				CFRelease(font);
				font = fb;
			}
		}
	}
	int ok = mygo_ios_copy_font_path(font, buf, bufLen);
	CFRelease(font);
	return ok;
}
*/
import "C"
import "unsafe"

type Context uintptr

func NewContext() Context {
	return Context(C.mygo_ios_eagl_create())
}

func (c Context) SetCurrent() bool {
	return C.mygo_ios_eagl_set_current(C.uintptr_t(c)) != 0
}

func (c Context) Release() {
	C.mygo_ios_eagl_destroy(C.uintptr_t(c))
}

type TextureCache uintptr

func (c Context) NewTextureCache() (TextureCache, int32) {
	var cache C.uintptr_t
	rc := C.mygo_ios_cv_tex_cache_create(C.uintptr_t(c), &cache)
	return TextureCache(cache), int32(rc)
}

func (c TextureCache) Flush() {
	C.mygo_ios_cv_tex_cache_flush(C.uintptr_t(c))
}

func (c TextureCache) Release() {
	C.mygo_ios_cv_tex_cache_release(C.uintptr_t(c))
}

// NewSurface returns pool storage and, when supported, a reusable texture and FBO.
// Both creation and release must run on the render thread with its context current.
func NewSurface(w, h int) (surface uintptr, tex, fbo uint32, rc int32) {
	var ref C.uintptr_t
	var texture, framebuffer C.GLuint
	status := C.mygo_ios_new_surface(C.int32_t(w), C.int32_t(h), &ref, &texture, &framebuffer)
	return uintptr(ref), uint32(texture), uint32(framebuffer), int32(status)
}

func ReleaseSurface(surface uintptr, tex, fbo uint32) {
	C.mygo_ios_release_surface(C.uintptr_t(surface), C.GLuint(tex), C.GLuint(fbo))
}

// Binding holds the GLES and Core Video views of a pool surface for one render.
type Binding struct {
	FBO                    uint32
	pixelBuffer, cvTexture uintptr
}

func (c TextureCache) BindSurface(surface uintptr, w, h int) (Binding, int32) {
	var pb, tex C.uintptr_t
	var fbo C.uint32_t
	rc := C.mygo_ios_bind_surface(C.uintptr_t(c), C.uintptr_t(surface), C.int32_t(w), C.int32_t(h), &pb, &tex, &fbo)
	return Binding{FBO: uint32(fbo), pixelBuffer: uintptr(pb), cvTexture: uintptr(tex)}, int32(rc)
}

// UnbindSurface releases producer references after the GLES fence has completed.
// IOSurfaceIsInUse can then distinguish a reader from the producer itself.
func (c TextureCache) UnbindSurface(b Binding) {
	C.mygo_ios_unbind_surface(C.uintptr_t(c), C.uintptr_t(b.pixelBuffer), C.uintptr_t(b.cvTexture), C.uint32_t(b.FBO))
}

// ResolveFontPath queries public CoreText for the on-disk file path of a named
// system font (or its CJK fallback font when fallbackCJK is true).
func ResolveFontPath(name string, fallbackCJK bool) string {
	cName := C.CString(name)
	defer C.free(unsafe.Pointer(cName))
	var buf [1024]C.char
	fb := C.int(0)
	if fallbackCJK {
		fb = 1
	}
	if C.mygo_ios_resolve_font_path(cName, fb, &buf[0], C.size_t(len(buf))) == 0 {
		return ""
	}
	return C.GoString(&buf[0])
}
