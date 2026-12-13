//go:build android

package mpv

import (
	"unsafe"

	"github.com/ebitengine/purego"
)

// LC_NUMERIC in Android Bionic <locale.h> is 4 (unlike glibc's 1).
const lcNumeric = 4

func loadSetlocale() func(int32, unsafe.Pointer) unsafe.Pointer {
	lib, err := purego.Dlopen("libc.so", purego.RTLD_NOW|purego.RTLD_GLOBAL)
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
