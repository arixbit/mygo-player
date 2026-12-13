//go:build (darwin && !ios) || (linux && !android) || windows

package player

import (
	"github.com/arixbit/mygo-player/internal/desktopmpv"
	"github.com/arixbit/mygo-player/internal/mpv"
)

func init() {
	mpv.Configure(desktopmpv.Manifest, desktopmpv.Dir())
}
