//go:build ios

package iosgl

/*
#cgo LDFLAGS: -framework Foundation -framework QuartzCore
#include <stdint.h>
void mygo_ios_after_current_frame(uintptr_t handle);
void mygo_ios_after_display_frame(uintptr_t handle);
*/
import "C"

import "runtime/cgo"

// AfterCurrentFrame posts fn to the main queue. Call it while the UI is
// sampling a texture to keep the next publication out of the current draw.
func AfterCurrentFrame(fn func()) {
	C.mygo_ios_after_current_frame(C.uintptr_t(cgo.NewHandle(fn)))
}

// AfterDisplayFrame runs fn once on the main queue after the display-link
// callbacks for a new refresh. If refreshes stop, a 20 ms timeout wakes the
// caller as soon as the main queue can run. It never waits on the caller.
func AfterDisplayFrame(fn func()) {
	C.mygo_ios_after_display_frame(C.uintptr_t(cgo.NewHandle(fn)))
}

//export mygo_ios_display_frame_done
func mygo_ios_display_frame_done(token C.uintptr_t) {
	h := cgo.Handle(token)
	fn := h.Value().(func())
	h.Delete()
	fn()
}
