//go:build ios && cgo

package mpv

/*
#include <stdint.h>

// mpv_render_context_get_info takes its mpv_render_param by value. Let the
// compiler pass the aggregate according to the ABI of the device or simulator.
typedef struct { int type; void *data; } mygo_render_param;
typedef struct { uint64_t flags; int64_t target_time; } mygo_render_frame_info;
typedef struct mpv_render_context mpv_render_context;
typedef int (*mygo_render_get_info)(mpv_render_context *, mygo_render_param);

static int mygo_next_frame_info(uintptr_t fn, uintptr_t ctx, mygo_render_frame_info *info) {
	const mygo_render_param param = {11, info}; // MPV_RENDER_PARAM_NEXT_FRAME_INFO
	return ((mygo_render_get_info)fn)((mpv_render_context *)ctx, param);
}
*/
import "C"

// NextFrameInfo queries the pending frame immediately before Render. The
// target is mpv's raw display deadline, suitable for comparing consecutive
// targets. A successful query can have RenderFramePresent clear.
func (r *RenderContext) NextFrameInfo() (flags uint64, target int64, ok bool) {
	if r == nil || r.handle == 0 || renderContextGetInfo == 0 {
		return 0, 0, false
	}
	var info C.mygo_render_frame_info
	if C.mygo_next_frame_info(C.uintptr_t(renderContextGetInfo), C.uintptr_t(r.handle), &info) < 0 {
		return 0, 0, false
	}
	return uint64(info.flags), int64(info.target_time), true
}
