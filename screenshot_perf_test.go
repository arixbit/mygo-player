package player

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDecodeScreenshotPixelLayout(t *testing.T) {
	const w, h = 2, 3
	pixels := []byte{
		1, 2, 3, 4, 5, 6, 7, 8,
		9, 10, 11, 12, 13, 14, 15, 16,
		17, 18, 19, 20, 21, 22, 23, 24,
	}
	for _, tc := range []struct {
		format string
		want   []byte
	}{
		{"rgba", pixels},
		{"rgb0", []byte{1, 2, 3, 255, 5, 6, 7, 255, 9, 10, 11, 255, 13, 14, 15, 255, 17, 18, 19, 255, 21, 22, 23, 255}},
		{"BGRA", []byte{3, 2, 1, 4, 7, 6, 5, 8, 11, 10, 9, 12, 15, 14, 13, 16, 19, 18, 17, 20, 23, 22, 21, 24}},
		{"bgr0", []byte{3, 2, 1, 255, 7, 6, 5, 255, 11, 10, 9, 255, 15, 14, 13, 255, 19, 18, 17, 255, 23, 22, 21, 255}},
	} {
		for _, stride := range []int{w * 4, w*4 + 1, w*4 + 16} {
			t.Run(fmt.Sprintf("%s/stride=%d", tc.format, stride), func(t *testing.T) {
				data := bytes.Repeat([]byte{0xcc}, stride*(h-1)+w*4)
				for y := range h {
					copy(data[y*stride:y*stride+w*4], pixels[y*w*4:(y+1)*w*4])
				}
				img, err := decodeScreenshotNode(map[string]any{
					"w": int64(w), "h": int64(h), "stride": int64(stride), "format": tc.format, "data": data,
				})
				if err != nil {
					t.Fatal(err)
				}
				if img.Bounds() != image.Rect(0, 0, w, h) || img.Stride != w*4 || cap(img.Pix) != len(tc.want) {
					t.Fatalf("bounds=%v stride=%d cap=%d", img.Bounds(), img.Stride, cap(img.Pix))
				}
				if !bytes.Equal(img.Pix, tc.want) {
					t.Fatalf("pixels = %v, want %v", img.Pix, tc.want)
				}
			})
		}
	}
}

func TestDecodeScreenshotInvalidDimensions(t *testing.T) {
	for _, dims := range [][3]int64{
		{0, 1, 4}, {1, 1, 3}, {1, 2, 8}, {math.MaxInt64, 1, 8}, {1, 3, math.MaxInt64},
	} {
		img, err := decodeScreenshotNode(map[string]any{
			"w": dims[0], "h": dims[1], "stride": dims[2], "format": "bgr0", "data": make([]byte, 8),
		})
		if img != nil || err == nil {
			t.Fatalf("dimensions %v: image=%v, error=%v", dims, img, err)
		}
	}
}

func BenchmarkDecodeScreenshot4K(b *testing.B) {
	const w, h = 3840, 2160
	input := bytes.Repeat([]byte{19, 43, 71, 0}, w*h)
	data := make([]byte, len(input))
	raw := map[string]any{"w": int64(w), "h": int64(h), "stride": int64(w * 4), "format": "bgr0", "data": data}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		// Restore identical input outside the timed conversion because the
		// candidate takes ownership of the frame returned by the native call.
		b.StopTimer()
		copy(data, input)
		b.StartTimer()
		img, err := decodeScreenshotNode(raw)
		if err != nil || img.Pix[0] != 71 || img.Pix[2] != 19 || img.Pix[3] != 255 {
			b.Fatalf("invalid converted frame: %v", err)
		}
	}
}

func BenchmarkScreenshot4K(b *testing.B) {
	clip := os.Getenv("MYGO_PERF_FIXTURE")
	if clip == "" {
		b.Skip("set MYGO_PERF_FIXTURE to a local 3840x2160 video")
	}
	if !filepath.IsAbs(clip) {
		b.Fatal("MYGO_PERF_FIXTURE must be an absolute path to a local file")
	}
	info, err := os.Stat(clip)
	if err != nil {
		b.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		b.Fatal("MYGO_PERF_FIXTURE must point to a regular file")
	}
	disabled := false
	p, err := New(Options{AudioOutput: "null", PreventSleep: &disabled, PauseOnLockScreen: &disabled})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := p.Close(); err != nil {
			b.Error(err)
		}
	})
	if err := p.Open(clip, OpenOptions{Paused: true}); err != nil {
		b.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for p.FramesRendered() == 0 || p.Snapshot().State != StatePaused {
		if s := p.Snapshot(); s.Err != nil {
			b.Fatal(s.Err)
		}
		if time.Now().After(deadline) {
			b.Fatal("timed out waiting for the first paused frame")
		}
		time.Sleep(time.Millisecond)
	}
	want := image.Rect(0, 0, 3840, 2160)
	const stride = 3840 * 4
	capture := func() *image.RGBA {
		img, err := p.Screenshot(ScreenshotVideo)
		if err != nil {
			b.Fatal(err)
		}
		if img.Bounds() != want || img.Stride != stride || len(img.Pix) != stride*want.Dy() {
			b.Fatalf("screenshot bounds=%v stride=%d bytes=%d", img.Bounds(), img.Stride, len(img.Pix))
		}
		return img
	}
	first := capture()
	second := capture()
	digest := sha256.Sum256(first.Pix)
	first.Pix[0] ^= 0xff
	if sha256.Sum256(second.Pix) != digest || sha256.Sum256(capture().Pix) != digest {
		b.Fatal("mutating the first screenshot changed another capture of the paused frame")
	}
	b.Logf("paused frame RGBA SHA-256=%x stride=%d", digest, stride)

	b.ReportAllocs()
	for b.Loop() {
		capture()
	}
}
