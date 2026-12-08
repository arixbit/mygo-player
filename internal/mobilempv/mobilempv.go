// Package mobilempv provides the iOS and Android native packaging and surface
// bridge for libmpv via MyGo native modules. Desktop platforms never import
// this package and continue using zero-cgo mygo/ffi directly.
package mobilempv

import (
	"io"

	"github.com/egoist/mygo/native"
)

// Runtime prepares mobile OS media prerequisites (AVAudioSession on iOS;
// native library loading on Android) and reports the packaged libmpv shared
// library path when bundled by the mobile host.
//
//mygo:native
type Runtime interface {
	// Prepare initializes mobile audio/runtime hooks and returns the resolved
	// path to the packaged libmpv binary if available (empty string to fall
	// back to default lookup).
	Prepare() (string, error)
}

// SurfaceCallbacks receives Android TextureView surface lifecycle transitions
// from the native UI thread. OnDestroyed is synchronous: the native side waits
// for it to return before releasing the Android Surface / JNI global ref so
// libmpv's EGL/ANativeWindow context can detach cleanly without use-after-free.
type SurfaceCallbacks interface {
	OnAvailable(surfaceRef int64, width int, height int)
	OnSizeChanged(width int, height int)
	OnDestroyed()
}

// Surface is a hardware-accelerated native video surface view embedded into
// MyGo's UI via ui.NativeView on Android (zero-copy MediaCodec + OpenGL ES).
//
//mygo:native
type Surface interface {
	native.View
	io.Closer
	// Attach registers lifecycle callbacks for the underlying native surface.
	// If a surface is already available when Attach is called, OnAvailable is
	// invoked immediately. Closing the returned Closer detaches callbacks.
	Attach(cb SurfaceCallbacks) io.Closer
}
