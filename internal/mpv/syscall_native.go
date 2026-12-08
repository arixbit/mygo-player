//go:build (darwin || linux || windows) && (amd64 || arm64)

package mpv

import (
	"runtime"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/egoist/mygo/ffi"
)

type libSyms struct {
	free                uintptr
	freeNodeContents    uintptr
	getProperty         uintptr
	getPropertyStr      uintptr
	setProperty         uintptr
	setPropertyStr      uintptr
	command             uintptr
	commandNode         uintptr
	wakeup              uintptr
	renderContextUpdate uintptr
	renderContextRender uintptr
	renderContextSwap   uintptr
}

func bindFastSyms(lib *ffi.Library, out *libSyms) {
	if lib == nil {
		return
	}
	bindFastSymsFromResolver(func(name string) uintptr {
		addr, err := lib.Symbol(name)
		if err != nil {
			return 0
		}
		return addr
	}, out)
}

func bindFastSymsFromResolver(resolve func(string) uintptr, out *libSyms) {
	if resolve == nil || out == nil {
		return
	}
	*out = libSyms{
		free:                resolve("mpv_free"),
		freeNodeContents:    resolve("mpv_free_node_contents"),
		getProperty:         resolve("mpv_get_property"),
		getPropertyStr:      resolve("mpv_get_property_string"),
		setProperty:         resolve("mpv_set_property"),
		setPropertyStr:      resolve("mpv_set_property_string"),
		command:             resolve("mpv_command"),
		commandNode:         resolve("mpv_command_node"),
		wakeup:              resolve("mpv_wakeup"),
		renderContextUpdate: resolve("mpv_render_context_update"),
		renderContextRender: resolve("mpv_render_context_render"),
		renderContextSwap:   resolve("mpv_render_context_report_swap"),
	}
}

func callFree(p unsafe.Pointer) {
	if syms.free != 0 {
		purego.SyscallN(syms.free, uintptr(p))
		return
	}
	fns.Free(p)
}

func callFreeNodeContents(n *Node) {
	if syms.freeNodeContents != 0 {
		purego.SyscallN(syms.freeNodeContents, uintptr(unsafe.Pointer(n)))
		runtime.KeepAlive(n)
		return
	}
	fns.FreeNodeContents(n)
}

func callGetProperty(h uintptr, name string, format int32, out unsafe.Pointer) int32 {
	if syms.getProperty != 0 {
		var buf [128]byte
		var heapBuf []byte
		var cptr uintptr
		if len(name) < len(buf) {
			copy(buf[:], name)
			cptr = uintptr(unsafe.Pointer(&buf[0]))
		} else {
			heapBuf = make([]byte, len(name)+1)
			copy(heapBuf, name)
			cptr = uintptr(unsafe.Pointer(&heapBuf[0]))
		}
		r, _, _ := purego.SyscallN(syms.getProperty, h, cptr, uintptr(format), uintptr(out))
		if heapBuf != nil {
			runtime.KeepAlive(heapBuf)
		}
		return int32(r)
	}
	return fns.GetProperty(h, name, format, out)
}

func callGetPropertyStr(h uintptr, name string) unsafe.Pointer {
	if syms.getPropertyStr != 0 {
		var buf [128]byte
		var heapBuf []byte
		var cptr uintptr
		if len(name) < len(buf) {
			copy(buf[:], name)
			cptr = uintptr(unsafe.Pointer(&buf[0]))
		} else {
			heapBuf = make([]byte, len(name)+1)
			copy(heapBuf, name)
			cptr = uintptr(unsafe.Pointer(&heapBuf[0]))
		}
		r, _, _ := purego.SyscallN(syms.getPropertyStr, h, cptr)
		if heapBuf != nil {
			runtime.KeepAlive(heapBuf)
		}
		return *(*unsafe.Pointer)(unsafe.Pointer(&r))
	}
	return fns.GetPropertyStr(h, name)
}

func callSetProperty(h uintptr, name string, format int32, value unsafe.Pointer) int32 {
	if syms.setProperty != 0 {
		var buf [128]byte
		var heapBuf []byte
		var cptr uintptr
		if len(name) < len(buf) {
			copy(buf[:], name)
			cptr = uintptr(unsafe.Pointer(&buf[0]))
		} else {
			heapBuf = make([]byte, len(name)+1)
			copy(heapBuf, name)
			cptr = uintptr(unsafe.Pointer(&heapBuf[0]))
		}
		r, _, _ := purego.SyscallN(syms.setProperty, h, cptr, uintptr(format), uintptr(value))
		if heapBuf != nil {
			runtime.KeepAlive(heapBuf)
		}
		return int32(r)
	}
	return fns.SetProperty(h, name, format, value)
}

func callSetPropertyStr(h uintptr, name, value string) int32 {
	if syms.setPropertyStr != 0 {
		var nbuf [128]byte
		var nheap []byte
		var nptr uintptr
		if len(name) < len(nbuf) {
			copy(nbuf[:], name)
			nptr = uintptr(unsafe.Pointer(&nbuf[0]))
		} else {
			nheap = make([]byte, len(name)+1)
			copy(nheap, name)
			nptr = uintptr(unsafe.Pointer(&nheap[0]))
		}
		var vbuf [128]byte
		var vheap []byte
		var vptr uintptr
		if len(value) < len(vbuf) {
			copy(vbuf[:], value)
			vptr = uintptr(unsafe.Pointer(&vbuf[0]))
		} else {
			vheap = make([]byte, len(value)+1)
			copy(vheap, value)
			vptr = uintptr(unsafe.Pointer(&vheap[0]))
		}
		r, _, _ := purego.SyscallN(syms.setPropertyStr, h, nptr, vptr)
		if nheap != nil {
			runtime.KeepAlive(nheap)
		}
		if vheap != nil {
			runtime.KeepAlive(vheap)
		}
		return int32(r)
	}
	return fns.SetPropertyStr(h, name, value)
}

func callCommand(h uintptr, args **byte) int32 {
	if syms.command != 0 {
		r, _, _ := purego.SyscallN(syms.command, h, uintptr(unsafe.Pointer(args)))
		runtime.KeepAlive(args)
		return int32(r)
	}
	return fns.Command(h, args)
}

func callCommandNode(h uintptr, args, result *Node) int32 {
	if syms.commandNode != 0 {
		r, _, _ := purego.SyscallN(syms.commandNode, h, uintptr(unsafe.Pointer(args)), uintptr(unsafe.Pointer(result)))
		runtime.KeepAlive(args)
		runtime.KeepAlive(result)
		return int32(r)
	}
	return fns.CommandNode(h, args, result)
}

func callWakeup(h uintptr) {
	if syms.wakeup != 0 {
		purego.SyscallN(syms.wakeup, h)
		return
	}
	fns.Wakeup(h)
}

func callRenderContextUpdate(rctx uintptr) uint64 {
	if syms.renderContextUpdate != 0 {
		r, _, _ := purego.SyscallN(syms.renderContextUpdate, rctx)
		return uint64(r)
	}
	return fns.RenderContextUpdate(rctx)
}

func callRenderContextRender(rctx uintptr, params *RenderParam) int32 {
	if syms.renderContextRender != 0 {
		r, _, _ := purego.SyscallN(syms.renderContextRender, rctx, uintptr(unsafe.Pointer(params)))
		runtime.KeepAlive(params)
		return int32(r)
	}
	return fns.RenderContextRender(rctx, params)
}

func callRenderContextReportSwap(rctx uintptr) {
	if syms.renderContextSwap != 0 {
		purego.SyscallN(syms.renderContextSwap, rctx)
		return
	}
	fns.RenderContextReportSwap(rctx)
}
