package player

import "github.com/arixbit/mygo-player/internal/mpv"

// SetLibraryPath overrides the libmpv shared library path before Load or New is
// called. Most applications should rely on desktop mygo-plugin.json, mobile
// packaging, or MYGO_NATIVE_MPV instead.
func SetLibraryPath(path string) {
	mpv.SetLibraryPath(path)
}

// LibraryPath returns the resolved path of the libmpv dynamic library.
func LibraryPath() (string, error) {
	return mpv.LibraryPath()
}

// Load checks for libmpv client API 2.x and binds the required symbols.
// New calls Load automatically. A failed load can be retried.
func Load() error {
	return mpv.Load()
}

// ClientAPIVersion returns the loaded libmpv client API major and minor version.
func ClientAPIVersion() (major, minor uint32, err error) {
	return mpv.ClientAPIVersion()
}
