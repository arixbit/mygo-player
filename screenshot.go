package player

import (
	"errors"
	"fmt"
	"image"
	"strings"
	"unsafe"

	"github.com/arixbit/mygo-player/internal/mpv"
)

type surfaceReader interface {
	ReadLastSurfaceRGBA() (*image.RGBA, bool)
}

type screenshotCache struct {
	valid    bool
	mode     ScreenshotMode
	gen      uint64
	frameNum int64
	timePos  float64
	w, h     int
	pix      []byte
}

// Screenshot captures the current video frame in memory as an *image.RGBA
// without writing any temporary files to disk. By default mode is
// ScreenshotSubtitles (video with subtitles blended on top).
func (p *Player) Screenshot(mode ...ScreenshotMode) (*image.RGBA, error) {
	m := ScreenshotSubtitles
	if len(mode) > 0 && mode[0] != "" {
		m = mode[0]
	}
	switch m {
	case ScreenshotSubtitles, ScreenshotVideo, ScreenshotWindow:
	default:
		return nil, fmt.Errorf("player: invalid screenshot mode %q", m)
	}

	var img *image.RGBA
	err := p.withCommand(func() error {
		// Fast path 1: verified paused unchanged frame cache.
		// Validates both Player's internal visual generation counter and
		// libmpv's live pause/frame/timestamp state before returning an
		// independent caller-owned copy via parallel memory copy.
		if cached, ok := p.tryPausedScreenshotCacheLocked(m); ok {
			img = cached
			return nil
		}

		genBefore := p.visualGen.Load()

		// Fast path 2: on macOS, ScreenshotWindow matches the fence-synced
		// OpenGL->IOSurface output bit-for-bit (0 diff bytes). Reading
		// directly from unified memory via IOSurfaceLock + NEON parallel
		// swizzle eliminates libmpv's ~50ms OpenGL glReadPixels stall even
		// on live changing frames without needing any cache copy.
		if m == ScreenshotWindow {
			p.mu.RLock()
			loaded := p.fileLoaded
			p.mu.RUnlock()
			if loaded {
				if sr, ok := p.renderer.(surfaceReader); ok {
					if surfImg, ok := sr.ReadLastSurfaceRGBA(); ok {
						img = surfImg
						return nil
					}
				}
			}
		}

		// Cold path: fused C-to-Go NEON+parallel swizzle directly from C
		// mpv_byte_array memory without allocating a Go map or copying the
		// raw 33MB buffer twice.
		var cmdArgs [2]string
		cmdArgs[0] = "screenshot-raw"
		cmdArgs[1] = string(m)
		err := p.client.WithCommandNode(cmdArgs[:], func(result mpv.Node) error {
			var derr error
			img, derr = decodeScreenshotRawNode(result)
			return derr
		})
		if err != nil {
			return err
		}
		p.storePausedScreenshotCacheLocked(m, genBefore, img)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return img, nil
}

// tryPausedScreenshotCacheLocked returns a fresh independent *image.RGBA copy
// if the player is paused on the exact same frame as the cached screenshot.
// Caller holds p.cmdMu.
func (p *Player) tryPausedScreenshotCacheLocked(m ScreenshotMode) (*image.RGBA, bool) {
	c := &p.ssCache
	if !c.valid {
		return nil, false
	}
	gen := p.visualGen.Load()
	if c.gen != gen {
		// Mark invalid but keep backing buffer for paused scrubbing reuse;
		// Play/Open/Stop/Close release c.pix immediately.
		c.valid = false
		return nil, false
	}
	if c.mode != m {
		return nil, false
	}
	paused, err := p.client.GetPropertyFlag("pause")
	if err != nil || !paused {
		p.ssCache = screenshotCache{}
		return nil, false
	}
	frameNum, okF := p.client.TryGetPropertyInt64("estimated-frame-number")
	timePos, okT := p.client.TryGetPropertyFloat64("time-pos")
	if !okF || !okT || frameNum != c.frameNum || timePos != c.timePos {
		c.valid = false
		return nil, false
	}
	pix := make([]byte, len(c.pix))
	copyBytesParallel(pix, c.pix)
	return &image.RGBA{
		Pix:    pix,
		Stride: c.w * 4,
		Rect:   image.Rect(0, 0, c.w, c.h),
	}, true
}

// storePausedScreenshotCacheLocked snapshots img into p.ssCache when the player
// is paused and no visual mutation occurred during capture. Caller holds p.cmdMu.
func (p *Player) storePausedScreenshotCacheLocked(m ScreenshotMode, genBefore uint64, img *image.RGBA) {
	if img == nil || len(img.Pix) == 0 {
		return
	}
	if p.visualGen.Load() != genBefore {
		return
	}
	paused, err := p.client.GetPropertyFlag("pause")
	if err != nil || !paused {
		return
	}
	frameNum, okF := p.client.TryGetPropertyInt64("estimated-frame-number")
	timePos, okT := p.client.TryGetPropertyFloat64("time-pos")
	if !okF || !okT {
		return
	}
	// Keep an owned private copy so caller mutations to img.Pix never affect the cache.
	buf := p.ssCache.pix
	if cap(buf) < len(img.Pix) {
		buf = make([]byte, len(img.Pix))
	} else {
		buf = buf[:len(img.Pix)]
	}
	copyBytesParallel(buf, img.Pix)
	b := img.Bounds()
	p.ssCache = screenshotCache{
		valid:    true,
		mode:     m,
		gen:      genBefore,
		frameNum: frameNum,
		timePos:  timePos,
		w:        b.Dx(),
		h:        b.Dy(),
		pix:      buf,
	}
}

// decodeScreenshotRawNode converts libmpv's C mpv_node screenshot-raw payload
// directly into a freshly allocated *image.RGBA in a single fused SIMD/parallel
// pass, avoiding an intermediate Go map and an extra full-frame byte copy.
func decodeScreenshotRawNode(root mpv.Node) (*image.RGBA, error) {
	if root.Format != mpv.FormatNodeMap {
		return nil, errors.New("player: screenshot-raw returned unexpected payload")
	}
	p := root.Ptr()
	if p == nil {
		return nil, errors.New("player: screenshot-raw returned unexpected payload")
	}
	list := (*mpv.NodeList)(p)
	if list.Num <= 0 || list.Values == nil || list.Keys == nil {
		return nil, errors.New("player: screenshot-raw returned unexpected payload")
	}

	var w, h, stride int64
	var format string
	var dataPtr unsafe.Pointer
	var dataLen int

	vals := unsafe.Slice(list.Values, int(list.Num))
	keys := unsafe.Slice(list.Keys, int(list.Num))
	for i := range vals {
		k := keys[i]
		v := vals[i]
		switch {
		case mpv.CStringEquals(k, "w"):
			w = nodeAsInt64(v)
		case mpv.CStringEquals(k, "h"):
			h = nodeAsInt64(v)
		case mpv.CStringEquals(k, "stride"):
			stride = nodeAsInt64(v)
		case mpv.CStringEquals(k, "format"):
			if v.Format == mpv.FormatString || v.Format == mpv.FormatOSDString {
				format = strings.ToLower(mpv.GoString(v.Ptr()))
			}
		case mpv.CStringEquals(k, "data"):
			if v.Format == mpv.FormatByteArray && v.Ptr() != nil {
				ba := (*mpv.ByteArray)(v.Ptr())
				dataPtr = ba.Data
				dataLen = int(ba.Size)
			}
		}
	}

	if w <= 0 || w > int64(dataLen)/4 || h <= 0 || stride < w*4 || h-1 > (int64(dataLen)-w*4)/stride || dataPtr == nil {
		return nil, fmt.Errorf("player: invalid screenshot dimensions %dx%d (stride=%d, bytes=%d)", w, h, stride, dataLen)
	}

	var bgr, opaque bool
	switch format {
	case "bgr0":
		bgr, opaque = true, true
	case "bgra":
		bgr, opaque = true, false
	case "rgb0":
		bgr, opaque = false, true
	case "rgba":
		bgr, opaque = false, false
	default:
		return nil, fmt.Errorf("player: unsupported screenshot pixel format %q", format)
	}

	rowBytes := int(w * 4)
	pixLen := rowBytes * int(h)
	pix := make([]byte, pixLen)
	src := unsafe.Slice((*byte)(dataPtr), dataLen)
	swizzleRowsNonOverlapping(pix, src, int(h), rowBytes, int(stride), bgr, opaque)
	return &image.RGBA{Pix: pix, Stride: rowBytes, Rect: image.Rect(0, 0, int(w), int(h))}, nil
}

func nodeAsInt64(n mpv.Node) int64 {
	switch n.Format {
	case mpv.FormatInt64:
		return n.Int64()
	case mpv.FormatDouble:
		return int64(n.Float64())
	default:
		return 0
	}
}

func decodeScreenshotNode(raw any) (*image.RGBA, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("player: screenshot-raw returned unexpected payload")
	}
	w := asInt64(m["w"])
	h := asInt64(m["h"])
	stride := asInt64(m["stride"])
	format := strings.ToLower(asString(m["format"]))
	data, _ := m["data"].([]byte)
	if w <= 0 || w > int64(len(data))/4 || h <= 0 || stride < w*4 || h-1 > (int64(len(data))-w*4)/stride {
		return nil, fmt.Errorf("player: invalid screenshot dimensions %dx%d (stride=%d, bytes=%d)", w, h, stride, len(data))
	}

	switch format {
	case "bgr0", "bgra", "rgb0", "rgba":
	default:
		return nil, fmt.Errorf("player: unsupported screenshot pixel format %q", format)
	}

	// CommandNode copies libmpv's byte array into an owned Go buffer. Compact
	// padded rows forward so the finished RGBA can reuse that storage.
	rowBytes := int(w * 4)
	pixLen := rowBytes * int(h)
	pix := data[:pixLen:pixLen]
	img := &image.RGBA{Pix: pix, Stride: rowBytes, Rect: image.Rect(0, 0, int(w), int(h))}
	bgr := format == "bgr0" || format == "bgra"
	opaque := format == "bgr0" || format == "rgb0"
	if stride == int64(rowBytes) {
		if bgr {
			swizzleBGRContiguous(pix, data[:pixLen], opaque)
		} else if opaque {
			fillOpaqueAlpha(pix)
		}
		return img, nil
	}
	// Strided in-place row compaction: rows overlap if processed out-of-order,
	// so iterate sequentially while using SIMD per row.
	for y := range int(h) {
		offset := int(int64(y) * stride)
		src := data[offset : offset+rowBytes]
		dst := pix[y*rowBytes : (y+1)*rowBytes]
		if bgr {
			swizzleBGRChunk(dst, src, opaque)
		} else {
			copy(dst, src)
			if opaque {
				fillOpaqueAlphaChunk(dst)
			}
		}
	}
	return img, nil
}
