//go:build windows

package mpv

import (
	"syscall"
	"unsafe"
)

const lcNumeric = 4 // LC_NUMERIC in Windows UCRT <locale.h>

func loadSetlocale() func(int32, unsafe.Pointer) unsafe.Pointer {
	dll, err := syscall.LoadDLL("ucrtbase.dll")
	if err != nil {
		return nil
	}
	proc, err := dll.FindProc("setlocale")
	if err != nil {
		return nil
	}
	return func(category int32, locale unsafe.Pointer) unsafe.Pointer {
		r, _, _ := proc.Call(uintptr(category), uintptr(locale))
		return *(*unsafe.Pointer)(unsafe.Pointer(&r))
	}
}
