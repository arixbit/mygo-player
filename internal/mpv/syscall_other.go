//go:build !((darwin || linux || windows) && (amd64 || arm64))

package mpv

import (
	"unsafe"

	"github.com/egoist/mygo/ffi"
)

type libSyms struct{}

func bindFastSyms(_ *ffi.Library, _ *libSyms) {}

func callFree(p unsafe.Pointer)                                   { fns.Free(p) }
func callFreeNodeContents(n *Node)                                { fns.FreeNodeContents(n) }
func callGetProperty(h uintptr, name string, format int32, out unsafe.Pointer) int32 {
	return fns.GetProperty(h, name, format, out)
}
func callGetPropertyStr(h uintptr, name string) unsafe.Pointer    { return fns.GetPropertyStr(h, name) }
func callSetProperty(h uintptr, name string, format int32, value unsafe.Pointer) int32 {
	return fns.SetProperty(h, name, format, value)
}
func callSetPropertyStr(h uintptr, name, value string) int32      { return fns.SetPropertyStr(h, name, value) }
func callCommand(h uintptr, args **byte) int32                    { return fns.Command(h, args) }
func callCommandNode(h uintptr, args, result *Node) int32         { return fns.CommandNode(h, args, result) }
func callWakeup(h uintptr)                                        { fns.Wakeup(h) }
func callRenderContextUpdate(rctx uintptr) uint64                 { return fns.RenderContextUpdate(rctx) }
func callRenderContextRender(rctx uintptr, params *RenderParam) int32 {
	return fns.RenderContextRender(rctx, params)
}
func callRenderContextReportSwap(rctx uintptr)                    { fns.RenderContextReportSwap(rctx) }
