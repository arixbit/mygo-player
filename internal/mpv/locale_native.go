//go:build (darwin && !ios) || (linux && !android) || windows

package mpv

import (
	"sync"
	"unsafe"
)

var (
	numericSetlocale = sync.OnceValue(loadSetlocale)
	cLocale          = [...]byte{'C', 0}
	// setlocale is not thread-safe and players may be created concurrently.
	localeMu sync.Mutex
)

// ensureNumericLocale sets LC_NUMERIC to "C" before mpv_create and mpv_initialize.
func ensureNumericLocale() {
	if setlocale := numericSetlocale(); setlocale != nil {
		localeMu.Lock()
		setlocale(lcNumeric, unsafe.Pointer(&cLocale[0]))
		localeMu.Unlock()
	}
}

// numericLocale returns the current LC_NUMERIC locale name ("" if unknown).
func numericLocale() string {
	setlocale := numericSetlocale()
	if setlocale == nil {
		return ""
	}
	localeMu.Lock()
	defer localeMu.Unlock()
	return GoString(setlocale(lcNumeric, nil))
}
