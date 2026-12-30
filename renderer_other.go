//go:build !darwin && !windows && !linux

package player

import (
	"errors"
	"fmt"
	"runtime"

	"github.com/egoist/mygo/native"

	"github.com/arixbit/mygo-player/internal/mpv"
)

func defaultVOOptions() [][2]string { return [][2]string{{"vo", "libmpv"}} }

func defaultHWDec() HWDecMode { return HWDecAutoSafe }

func defaultAudioOutput() string { return "" }

func newRenderer(_ *mpv.Client, _ func(), _ func(error)) (*native.Texture, frameRenderer, error) {
	return nil, nil, fmt.Errorf("player: renderer not implemented on %s: %w", runtime.GOOS, errors.ErrUnsupported)
}
