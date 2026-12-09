// Package desktopmpv holds the desktop mygo-plugin.json manifest for libmpv.
// Keeping it in a desktop-only package ensures `mygo build -platform ios` and
// `mygo build -platform android` do not try to package desktop FFI libraries
// alongside the mobile native module (internal/mobilempv).
package desktopmpv

import (
	_ "embed"
	"path/filepath"
	"runtime"
)

//go:embed mygo-plugin.json
var Manifest []byte

// Dir returns the directory of package desktopmpv when available at runtime.
func Dir() string {
	if _, file, _, ok := runtime.Caller(0); ok {
		return filepath.Dir(file)
	}
	return ""
}
