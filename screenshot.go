package player

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math/bits"
	"strings"
)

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

	var raw any
	err := p.withCommand(func() error {
		var err error
		raw, err = p.client.CommandNode("screenshot-raw", string(m))
		return err
	})
	if err != nil {
		return nil, err
	}
	return decodeScreenshotNode(raw)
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
	if !bgr && stride == int64(rowBytes) {
		if opaque {
			fillOpaqueAlpha(pix)
		}
		return img, nil
	}
	var alphaMask uint32
	if opaque {
		alphaMask = 0xff000000
	}
	const redBlueMask = 0x00ff00ff
	const greenAlphaMask = 0xff00ff00
	for y := range int(h) {
		offset := int(int64(y) * stride)
		src := data[offset : offset+rowBytes]
		dst := pix[y*rowBytes : (y+1)*rowBytes]
		if bgr {
			for x := 0; x < rowBytes; x += 4 {
				// Read the entire pixel before writing an overlapping row.
				pixel := binary.LittleEndian.Uint32(src[x:])
				rb := bits.RotateLeft32(pixel&redBlueMask, 16)
				binary.LittleEndian.PutUint32(dst[x:], rb|pixel&greenAlphaMask|alphaMask)
			}
		} else {
			copy(dst, src)
			if opaque {
				fillOpaqueAlpha(dst)
			}
		}
	}
	return img, nil
}
