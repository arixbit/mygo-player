//go:build darwin && !ios

package mpv

import (
	"unsafe"

	"github.com/ebitengine/purego"
)

const lcNumeric = 4 // LC_NUMERIC from macOS SDK <locale.h>

func loadSetlocale() func(int32, unsafe.Pointer) unsafe.Pointer {
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return nil
	}
	var setlocale func(int32, unsafe.Pointer) unsafe.Pointer
	purego.RegisterLibFunc(&setlocale, lib, "setlocale")
	return setlocale
}
