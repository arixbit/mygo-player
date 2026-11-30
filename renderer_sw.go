package player

import (
	"fmt"
	"image"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/egoist/mygo/ui"

	"github.com/arixbit/mygo-player/internal/mpv"
)

const (
	maxRenderDim = 7680
	swBufAlign   = 64
)

var (
	apiTypeSW = []byte("sw\x00")
	swFmtNV12 = []byte("nv12\x00")
	// Use "rgb0" instead of "rgba": both share the exact [R,G,B,X] 4-byte pixel
	// layout, but "rgba" has MP_IMGFLAG_ALPHA which causes mpv's sub/draw_bmp.c
	// to require zimg for premul/unpremul when blending subtitles/OSD (failing
	// with "Failed rendering OSD." on LGPL builds without zimg). "rgb0" takes
	// mpv's fast 8-bit direct OSD/subtitle blending path, and we stamp alpha=255
	// afterwards for MyGo's image.RGBA.
	swFmtRGB0 = []byte("rgb0\x00")
)

type swFormatMode int32

const (
	swFormatAuto swFormatMode = iota
	swFormatNV12
	swFormatRGBA
)

func (m swFormatMode) String() string {
	switch m {
	case swFormatNV12:
		return "nv12"
	case swFormatRGBA:
		return "rgba"
	default:
		return "auto"
	}
}

// swFrameBuf holds one slot of the double-buffered software render target.
// Backing memory is 64-byte aligned for SIMD scaling/conversion inside libmpv
// and reused across frames of matching dimensions.
type swFrameBuf struct {
	mode swFormatMode
	w, h int

	raw  []byte
	rgba *image.RGBA
	yuv  ui.YUVImage
}

func (b *swFrameBuf) ensureAlignedBytes(need int) []byte {
	if need <= 0 {
		return nil
	}
	if cap(b.raw) < need+swBufAlign {
		b.raw = make([]byte, need+swBufAlign)
	} else {
		b.raw = b.raw[:need+swBufAlign]
	}
	base := uintptr(unsafe.Pointer(&b.raw[0]))
	off := int((swBufAlign - (base & (swBufAlign - 1))) & (swBufAlign - 1))
	return b.raw[off : off+need]
}

// ensureRGBA prepares a tightly packed 4*w stride RGBA buffer so
// ui.Bitmap.Update takes Pix without copying.
func (b *swFrameBuf) ensureRGBA(w, h int) (*image.RGBA, uintptr) {
	stride := w * 4
	need := stride * h
	if b.mode == swFormatRGBA && b.rgba != nil && b.w == w && b.h == h && len(b.rgba.Pix) == need {
		return b.rgba, uintptr(stride)
	}
	pix := b.ensureAlignedBytes(need)
	b.mode = swFormatRGBA
	b.w, b.h = w, h
	b.yuv = ui.YUVImage{}
	b.rgba = &image.RGBA{
		Pix:    pix,
		Stride: stride,
		Rect:   image.Rect(0, 0, w, h),
	}
	return b.rgba, uintptr(stride)
}

// ensureNV12 prepares a contiguous 64-byte-stride NV12 buffer (luma followed
// by interleaved CbCr chroma) for zero-copy ui.Bitmap.UpdateYUV presentation.
func (b *swFrameBuf) ensureNV12(w, h int, matrix ui.YUVMatrix, fullRange bool) (unsafe.Pointer, uintptr) {
	stride := alignUp(w, swBufAlign)
	ySize := stride * h
	uvSize := stride * ((h + 1) / 2)
	need := ySize + uvSize
	if b.mode == swFormatNV12 && b.w == w && b.h == h &&
		len(b.yuv.Planes[0]) == ySize && len(b.yuv.Planes[1]) == uvSize &&
		b.yuv.Strides[0] == stride {
		b.yuv.Matrix = matrix
		b.yuv.FullRange = fullRange
		return unsafe.Pointer(&b.yuv.Planes[0][0]), uintptr(stride)
	}
	pix := b.ensureAlignedBytes(need)
	b.mode = swFormatNV12
	b.w, b.h = w, h
	b.rgba = nil
	b.yuv = ui.YUVImage{
		Format: ui.NV12,
		Width:  w,
		Height: h,
		Planes: [3][]byte{
			pix[:ySize],
			pix[ySize : ySize+uvSize],
			nil,
		},
		Strides:   [3]int{stride, stride, 0},
		Matrix:    matrix,
		FullRange: fullRange,
	}
	return unsafe.Pointer(&pix[0]), uintptr(stride)
}

// swRenderer renders libmpv frames via MPV_RENDER_API_TYPE_SW into a
// double-buffered backing store and presents them into a MyGo ui.Bitmap
// (preferring UpdateYUV NV12, falling back to Update RGBA).
type swRenderer struct {
	client  *mpv.Client
	onFrame func()

	renderWorker

	// Wait-free triple-buffer mailbox handoff between the render goroutine and
	// the UI thread. The worker always renders into a slot distinct from both
	// displayedIdx (held by UI/GPU) and readyIdx (latest completed frame), so a
	// completed frame is never cleared while the next frame is rendering.
	frameMu      sync.Mutex
	bufs         [3]swFrameBuf
	displayedIdx int
	readyIdx     int
	lastW        int
	lastH        int
	bitmap       *ui.Bitmap

	colorKnown  bool
	colorMatrix ui.YUVMatrix
	fullRange   bool

	activeFormat atomic.Int32
}

// SetColorSpace records libmpv's reported output color matrix and level range
// so NV12 presentation uses actual stream metadata instead of guessing by size.
func (r *swRenderer) SetColorSpace(matrix ui.YUVMatrix, known, fullRange bool) {
	r.frameMu.Lock()
	changed := r.colorKnown != known || r.colorMatrix != matrix || r.fullRange != fullRange
	r.colorKnown = known
	r.colorMatrix = matrix
	r.fullRange = fullRange
	r.frameMu.Unlock()
	if changed && swFormatMode(r.activeFormat.Load()) == swFormatNV12 {
		r.RequestRedraw()
	}
}

func (r *swRenderer) resolveColorSpace(w, h int) (ui.YUVMatrix, bool) {
	r.frameMu.Lock()
	known, matrix, full := r.colorKnown, r.colorMatrix, r.fullRange
	r.frameMu.Unlock()
	if known {
		return matrix, full
	}
	return defaultYUVMatrix(w, h), full
}

func newSWRenderer(client *mpv.Client, onFrame func()) (*swRenderer, error) {
	r := &swRenderer{
		client:       client,
		onFrame:      onFrame,
		displayedIdx: -1,
		readyIdx:     -1,
	}
	if err := r.start(true, r.run); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *swRenderer) FrameSize() (int, int) {
	r.frameMu.Lock()
	w, h := r.lastW, r.lastH
	r.frameMu.Unlock()
	return w, h
}

// ImageSource synchronizes the latest double-buffered frame into the UI-thread
// ui.Bitmap (via UpdateYUV for NV12 or Update for RGBA) and returns it.
func (r *swRenderer) ImageSource() ui.ImageSource {
	r.frameMu.Lock()
	if r.readyIdx >= 0 {
		idx := r.readyIdx
		r.readyIdx = -1
		r.displayedIdx = idx
		r.applyFrameToBitmapLocked(&r.bufs[idx])
	}
	bm := r.bitmap
	r.frameMu.Unlock()
	if bm == nil {
		return nil
	}
	return bm
}

func (r *swRenderer) applyFrameToBitmapLocked(f *swFrameBuf) {
	if f == nil || f.w <= 0 || f.h <= 0 {
		return
	}
	switch f.mode {
	case swFormatNV12:
		if r.bitmap == nil {
			r.bitmap = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
		}
		yuv := f.yuv
		r.bitmap.UpdateYUV(&yuv)
	case swFormatRGBA:
		if f.rgba == nil {
			return
		}
		if r.bitmap == nil {
			r.bitmap = ui.NewBitmap(f.rgba)
		} else {
			r.bitmap.Update(f.rgba)
		}
	}
}

// acquireWriteIndex picks a buffer slot distinct from both displayedIdx (held
// by the UI thread) and readyIdx (latest completed frame awaiting presentation).
func (r *swRenderer) acquireWriteIndex() int {
	r.frameMu.Lock()
	idx := 0
	for i := range len(r.bufs) {
		if i != r.displayedIdx && i != r.readyIdx {
			idx = i
			break
		}
	}
	r.frameMu.Unlock()
	return idx
}

func (r *swRenderer) publishWriteIndex(idx, w, h int) {
	r.frameMu.Lock()
	r.readyIdx = idx
	r.lastW, r.lastH = w, h
	r.frameMu.Unlock()
}

func (r *swRenderer) run(ready chan<- error) {
	adv := int32(1)
	createParams := []mpv.RenderParam{
		{Type: mpv.RenderParamAPIType, Data: unsafe.Pointer(&apiTypeSW[0])},
		{Type: mpv.RenderParamAdvancedControl, Data: unsafe.Pointer(&adv)},
		{Type: mpv.RenderParamInvalid},
	}
	rctx, err := mpv.NewRenderContext(r.client, createParams)
	runtime.KeepAlive(&adv)
	if err != nil {
		ready <- fmt.Errorf("player: create mpv SW render context: %w", err)
		return
	}
	defer rctx.Free()

	pixelFmt := probeSWFormat(rctx)
	r.activeFormat.Store(int32(pixelFmt))

	// Uses internal/mpv's singleton purego.NewCallback trampoline routed by ID.
	rctx.SetUpdateCallback(r.signalWake)
	ready <- nil

	r.renderFrames(rctx, func(w, h int, blockTarget bool) bool {
		writeIdx := r.acquireWriteIndex()
		buf := &r.bufs[writeIdx]

		var renderErr error
		if pixelFmt == swFormatNV12 {
			matrix, fullRange := r.resolveColorSpace(w, h)
			renderErr = renderSWNV12(rctx, buf, w, h, matrix, fullRange, blockTarget)
			if renderErr != nil {
				// Libmpv rejected NV12 during actual frame conversion; permanently
				// fall back to RGBA and immediately retry this frame.
				pixelFmt = swFormatRGBA
				r.activeFormat.Store(int32(pixelFmt))
				renderErr = renderSWRGBA(rctx, buf, w, h, false)
			}
		} else {
			renderErr = renderSWRGBA(rctx, buf, w, h, blockTarget)
		}

		if renderErr != nil {
			return false
		}
		r.publishWriteIndex(writeIdx, w, h)
		return true
	}, r.onFrame)
}

// probeSWFormat checks whether the loaded libmpv accepts NV12 for
// MPV_RENDER_API_TYPE_SW (preferred for ui.Bitmap.UpdateYUV) and otherwise
// selects RGBA (for ui.Bitmap.Update).
func probeSWFormat(rctx *mpv.RenderContext) swFormatMode {
	var probe swFrameBuf
	if err := renderSWNV12(rctx, &probe, 4, 4, ui.BT601, false, false); err == nil {
		return swFormatNV12
	}
	return swFormatRGBA
}

func renderSWNV12(rctx *mpv.RenderContext, buf *swFrameBuf, w, h int, matrix ui.YUVMatrix, fullRange, blockForTargetTime bool) error {
	ptr, stride := buf.ensureNV12(w, h, matrix, fullRange)
	size := [2]int32{int32(w), int32(h)}
	var block int32
	if blockForTargetTime {
		block = 1
	}
	params := []mpv.RenderParam{
		{Type: mpv.RenderParamSWSize, Data: unsafe.Pointer(&size[0])},
		{Type: mpv.RenderParamSWFormat, Data: unsafe.Pointer(&swFmtNV12[0])},
		{Type: mpv.RenderParamSWStride, Data: unsafe.Pointer(&stride)},
		{Type: mpv.RenderParamSWPointer, Data: ptr},
		{Type: mpv.RenderParamBlockForTargetTime, Data: unsafe.Pointer(&block)},
		{Type: mpv.RenderParamInvalid},
	}
	err := rctx.Render(params)
	runtime.KeepAlive(&size)
	runtime.KeepAlive(&stride)
	runtime.KeepAlive(&block)
	runtime.KeepAlive(buf.raw)
	return err
}

func renderSWRGBA(rctx *mpv.RenderContext, buf *swFrameBuf, w, h int, blockForTargetTime bool) error {
	rgba, stride := buf.ensureRGBA(w, h)
	size := [2]int32{int32(w), int32(h)}
	var block int32
	if blockForTargetTime {
		block = 1
	}
	params := []mpv.RenderParam{
		{Type: mpv.RenderParamSWSize, Data: unsafe.Pointer(&size[0])},
		{Type: mpv.RenderParamSWFormat, Data: unsafe.Pointer(&swFmtRGB0[0])},
		{Type: mpv.RenderParamSWStride, Data: unsafe.Pointer(&stride)},
		{Type: mpv.RenderParamSWPointer, Data: unsafe.Pointer(&rgba.Pix[0])},
		{Type: mpv.RenderParamBlockForTargetTime, Data: unsafe.Pointer(&block)},
		{Type: mpv.RenderParamInvalid},
	}
	err := rctx.Render(params)
	runtime.KeepAlive(&size)
	runtime.KeepAlive(&stride)
	runtime.KeepAlive(&block)
	runtime.KeepAlive(buf.raw)
	if err == nil {
		fillOpaqueAlpha(rgba.Pix)
	}
	return err
}

func fillOpaqueAlpha(pix []byte) {
	// Set four alpha bytes per iteration without reading the RGB bytes.
	for len(pix) >= 16 {
		chunk := pix[:16]
		chunk[3] = 0xff
		chunk[7] = 0xff
		chunk[11] = 0xff
		chunk[15] = 0xff
		pix = pix[16:]
	}
	for i := 3; i < len(pix); i += 4 {
		pix[i] = 0xff
	}
}

func clampRenderDim(v int) int {
	return min(max(v, 0), maxRenderDim)
}

func normalizeSWDim(w, h int) (int, int) {
	w = clampRenderDim(w)
	h = clampRenderDim(h)
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	return max(w&^1, 2), max(h&^1, 2)
}

func alignUp(v, align int) int {
	return (v + align - 1) &^ (align - 1)
}

func defaultYUVMatrix(w, h int) ui.YUVMatrix {
	if w >= 1280 || h >= 720 {
		return ui.BT709
	}
	return ui.BT601
}

// parseMPVColorMatrix maps libmpv's colormatrix string (e.g. "bt.709",
// "bt.601", "bt.2020-ncl") to a MyGo ui.YUVMatrix.
func parseMPVColorMatrix(name string) (ui.YUVMatrix, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "bt.601", "smpte-170m", "bt.470bg", "fcc", "smpte-240m":
		return ui.BT601, true
	case "bt.709":
		return ui.BT709, true
	case "bt.2020-ncl", "bt.2020-cl", "bt.2020", "dolbyvision":
		return ui.BT2020, true
	default:
		return 0, false
	}
}

// parseMPVColorLevels maps libmpv's colorlevels string ("full"/"pc" vs
// "limited"/"tv") to ui.YUVImage.FullRange.
func parseMPVColorLevels(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "full", "pc":
		return true
	default:
		return false
	}
}
