//go:build windows || (linux && !android)

package player

import (
	"runtime"

	"github.com/egoist/mygo/native"

	"github.com/arixbit/mygo-player/internal/mpv"
)

func defaultVOOptions() [][2]string { return [][2]string{{"vo", "libmpv"}} }

func defaultHWDec() HWDecMode { return HWDecAutoCopy }

func defaultAudioOutput() string {
	if runtime.GOOS == "windows" {
		return "wasapi"
	}
	return ""
}

func newRenderer(client *mpv.Client, onFrame func(), onRenderError func(error)) (*native.Texture, frameRenderer, error) {
	r, err := newSWRenderer(client, onFrame, onRenderError)
	if err != nil {
		return nil, nil, err
	}
	return nil, r, nil
}
