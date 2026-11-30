//go:build linux && !android

package mpv

import (
	"unsafe"

	"github.com/ebitengine/purego"
)

const lcNumeric = 1 // LC_NUMERIC in Linux glibc/musl <locale.h>

func loadSetlocale() func(int32, unsafe.Pointer) unsafe.Pointer {
	lib, err := purego.Dlopen("libc.so.6", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		lib = purego.RTLD_DEFAULT
	}
	symbol, err := purego.Dlsym(lib, "setlocale")
	if err != nil {
		return nil
	}
	var setlocale func(int32, unsafe.Pointer) unsafe.Pointer
	purego.RegisterFunc(&setlocale, symbol)
	return setlocale
}
