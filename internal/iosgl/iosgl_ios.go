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

type Slot struct {
	Surface, PixelBuffer, CVTexture uintptr
	Texture, FBO                    uint32
}

func (c TextureCache) NewSlot(w, h int) (Slot, int32) {
	var surf, pb, cvTex C.uintptr_t
	var tex, fbo C.uint32_t
	rc := C.mygo_ios_create_slot(C.uintptr_t(c), C.int32_t(w), C.int32_t(h), &surf, &pb, &cvTex, &tex, &fbo)
	return Slot{uintptr(surf), uintptr(pb), uintptr(cvTex), uint32(tex), uint32(fbo)}, int32(rc)
}

func DestroySlot(surface, pixelBuffer, cvTexture uintptr, fbo uint32) {
	C.mygo_ios_destroy_slot(C.uintptr_t(surface), C.uintptr_t(pixelBuffer), C.uintptr_t(cvTexture), C.uint32_t(fbo))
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
