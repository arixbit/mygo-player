package player

import (
	"errors"
	"fmt"
	"image"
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
	w := int(asInt64(m["w"]))
	h := int(asInt64(m["h"]))
	stride := int(asInt64(m["stride"]))
	format := strings.ToLower(asString(m["format"]))
	data, _ := m["data"].([]byte)
	if w <= 0 || h <= 0 || stride < w*4 || len(data) < stride*(h-1)+w*4 {
		return nil, fmt.Errorf("player: invalid screenshot dimensions %dx%d (stride=%d, bytes=%d)", w, h, stride, len(data))
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	switch format {
	case "bgr0", "bgra":
		opaque := format == "bgr0"
		for y := range h {
			src := data[y*stride : y*stride+w*4]
			dst := img.Pix[y*img.Stride : y*img.Stride+w*4]
			for x := 0; x < w*4; x += 4 {
				dst[x] = src[x+2]
				dst[x+1] = src[x+1]
				dst[x+2] = src[x]
				if opaque {
					dst[x+3] = 0xff
				} else {
					dst[x+3] = src[x+3]
				}
			}
		}
	case "rgb0", "rgba":
		opaque := format == "rgb0"
		for y := range h {
			src := data[y*stride : y*stride+w*4]
			dst := img.Pix[y*img.Stride : y*img.Stride+w*4]
			copy(dst, src)
			if opaque {
				fillOpaqueAlpha(dst)
			}
		}
	default:
		return nil, fmt.Errorf("player: unsupported screenshot pixel format %q", format)
	}
	return img, nil
}
