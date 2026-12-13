//go:build ios

package mpv

import (
	"os"
	"path/filepath"

	"github.com/arixbit/mygo-player/internal/mobilempv"
)

func preparePlatformLib() (string, error) {
	if rt, err := mobilempv.NewRuntime(); err == nil {
		if path, err := rt.Prepare(); err == nil && path != "" {
			return path, nil
		}
	}
	if exe, err := os.Executable(); err == nil {
		fwDir := filepath.Join(filepath.Dir(exe), "Frameworks")
		for _, rel := range []string{
			filepath.Join("Libmpv.framework", "Libmpv"),
			filepath.Join("libmpv.framework", "libmpv"),
			filepath.Join("mpv.framework", "mpv"),
		} {
			p := filepath.Join(fwDir, rel)
			if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
				return p, nil
			}
		}
	}
	return "", nil
}

func bindPlatformBareLib(_ string, _ *libFuncs, _ *libSyms) (func(string) uintptr, error) {
	return nil, nil
}

// Loaded once, alongside the other render context functions in Load.
var renderContextGetInfo uintptr

func postLoadPlatform(resolve func(string) uintptr) {
	renderContextGetInfo = resolve("mpv_render_context_get_info")
}
