package player

import (
	"bytes"
	"crypto/sha256"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/arixbit/mygo-player/internal/mpv"
)

func TestPixelKernelsBitExactAgainstScalar(t *testing.T) {
	// Test small sizes (scalar tail, 16B, 64B boundaries) and large sizes (>256KiB parallel path).
	pixelCounts := []int{0, 1, 2, 3, 4, 5, 15, 16, 17, 31, 32, 33, 63, 64, 65, 1000, 100_000}
	for _, nPix := range pixelCounts {
		nBytes := nPix * 4
		for _, unalign := range []int{0, 1, 2, 3} {
			// 1. fillOpaqueAlpha
			raw := make([]byte, nBytes+unalign)[unalign:]
			want := make([]byte, nBytes)
			for i := range nBytes {
				v := byte((i*37 + 13) & 0xff)
				raw[i] = v
				if i%4 == 3 {
					want[i] = 0xff
				} else {
					want[i] = v
				}
			}
			fillOpaqueAlpha(raw)
			if !bytes.Equal(raw, want) {
				t.Fatalf("fillOpaqueAlpha(pix=%d, unalign=%d) mismatch", nPix, unalign)
			}

			// 2. swizzleBGRContiguous (both opaque=true BGR0 and opaque=false BGRA; in-place and out-of-place)
			for _, opaque := range []bool{false, true} {
				src := make([]byte, nBytes+unalign)[unalign:]
				wantSwiz := make([]byte, nBytes)
				for i := 0; i < nBytes; i += 4 {
					b, g, r, a := byte(i*3+1), byte(i*5+2), byte(i*7+3), byte(i*11+4)
					src[i], src[i+1], src[i+2], src[i+3] = b, g, r, a
					wantSwiz[i], wantSwiz[i+1], wantSwiz[i+2] = r, g, b
					if opaque {
						wantSwiz[i+3] = 0xff
					} else {
						wantSwiz[i+3] = a
					}
				}
				// Out-of-place
				dst := make([]byte, nBytes+unalign)[unalign:]
				swizzleBGRContiguous(dst, src, opaque)
				if !bytes.Equal(dst, wantSwiz) {
					t.Fatalf("swizzleBGRContiguous out-of-place(pix=%d, unalign=%d, opaque=%v) mismatch", nPix, unalign, opaque)
				}
				// In-place
				inPlace := append([]byte(nil), src...)
				swizzleBGRContiguous(inPlace, inPlace, opaque)
				if !bytes.Equal(inPlace, wantSwiz) {
					t.Fatalf("swizzleBGRContiguous in-place(pix=%d, unalign=%d, opaque=%v) mismatch", nPix, unalign, opaque)
				}
			}
		}
	}

	// 3. Strided non-overlapping parallel rows (both BGR and RGB, opaque and alpha-preserving)
	const w, h = 400, 300
	const rowBytes = w * 4
	const stride = rowBytes + 64 // padded rows like IOSurface bytesPerRow
	src := make([]byte, stride*h)
	for y := range h {
		for x := range w {
			off := y*stride + x*4
			src[off+0] = byte((x + y) & 0xff)
			src[off+1] = byte((x*2 + y) & 0xff)
			src[off+2] = byte((x + y*3) & 0xff)
			src[off+3] = byte((x ^ y) & 0xff)
		}
	}
	for _, bgr := range []bool{false, true} {
		for _, opaque := range []bool{false, true} {
			dst := make([]byte, rowBytes*h)
			swizzleRowsNonOverlapping(dst, src, h, rowBytes, stride, bgr, opaque)
			for y := range h {
				for x := range w {
					so := y*stride + x*4
					do := y*rowBytes + x*4
					r, g, b, a := src[so+0], src[so+1], src[so+2], src[so+3]
					if bgr {
						r, b = b, r
					}
					if opaque {
						a = 0xff
					}
					if dst[do] != r || dst[do+1] != g || dst[do+2] != b || dst[do+3] != a {
						t.Fatalf("strided(%v,%v) at (%d,%d): got (%d,%d,%d,%d) want (%d,%d,%d,%d)",
							bgr, opaque, x, y, dst[do], dst[do+1], dst[do+2], dst[do+3], r, g, b, a)
					}
				}
			}
		}
	}
}

func TestScreenshotCacheConsistencyAndInvalidation(t *testing.T) {
	ffmpeg := requireLibMPVAndFFmpeg(t)
	mkvPath, _ := generateTestMKV(t, ffmpeg, t.TempDir())

	p := newTestPlayer(t, Options{})
	if err := p.Open(mkvPath, OpenOptions{Paused: true}); err != nil {
		t.Fatalf("Open: %v", err)
	}
	waitFor(t, 8*time.Second, "paused first frame", func() bool {
		w, h := p.FrameSize()
		return p.FramesRendered() > 0 && w > 0 && h > 0 && p.Snapshot().State == StatePaused
	})

	// 1. Two consecutive paused screenshots must have identical SHA-256 and
	// be mutation-isolated.
	img1, err := p.Screenshot(ScreenshotVideo)
	if err != nil {
		t.Fatalf("Screenshot 1: %v", err)
	}
	sum1 := sha256.Sum256(img1.Pix)
	img1.Pix[0] ^= 0xff

	img2, err := p.Screenshot(ScreenshotVideo)
	if err != nil {
		t.Fatalf("Screenshot 2: %v", err)
	}
	if sum2 := sha256.Sum256(img2.Pix); sum2 != sum1 {
		t.Fatalf("paused cache mutated or inconsistent: %x != %x", sum2, sum1)
	}

	// 2. Toggling subtitles must invalidate ScreenshotSubtitles cache and change pixels.
	// Seek slightly forward after selecting subtitle track 1 so libmpv decodes
	// the subtitle packet deterministically while paused.
	if err := p.SelectSubtitleTrack(1); err != nil {
		t.Fatalf("SelectSubtitleTrack(1): %v", err)
	}
	beforeSub := p.FramesRendered()
	if err := p.Seek(500 * time.Millisecond); err != nil {
		t.Fatalf("Seek(500ms): %v", err)
	}
	waitFor(t, 4*time.Second, "subtitle track rendered at 500ms", func() bool {
		return p.FramesRendered() > beforeSub && p.Snapshot().Position >= 400*time.Millisecond
	})
	subOn, err := p.Screenshot(ScreenshotSubtitles)
	if err != nil {
		t.Fatalf("Screenshot(subtitles on): %v", err)
	}
	sumSubOn := sha256.Sum256(subOn.Pix)

	beforeHide := p.FramesRendered()
	if err := p.SetSubtitleVisible(false); err != nil {
		t.Fatalf("SetSubtitleVisible(false): %v", err)
	}
	waitFor(t, 4*time.Second, "subtitle hidden rendered", func() bool {
		return p.FramesRendered() > beforeHide
	})
	subOff, err := p.Screenshot(ScreenshotSubtitles)
	if err != nil {
		t.Fatalf("Screenshot(subtitles off): %v", err)
	}
	sumSubOff := sha256.Sum256(subOff.Pix)
	if sumSubOn == sumSubOff {
		t.Fatal("ScreenshotSubtitles returned identical pixels after hiding subtitles (stale cache)")
	}

	// 3. Rotating video 90 degrees clockwise must invalidate ScreenshotWindow
	// (top RED / bottom BLUE rotates to right RED / left BLUE).
	p.SetRenderSize(320, 240)
	if err := p.SetVideoRotate(90); err != nil {
		t.Fatalf("SetVideoRotate(90): %v", err)
	}
	beforeRot := p.FramesRendered()
	p.renderer.RequestRedraw()
	waitFor(t, 4*time.Second, "rotate 90 rendered", func() bool {
		return p.Snapshot().VideoRotate == 90 && p.FramesRendered() > beforeRot
	})
	imgRot, err := p.Screenshot(ScreenshotWindow)
	if err != nil {
		t.Fatalf("Screenshot(window rotated): %v", err)
	}
	// In 320x240 letterboxed 90°-clockwise rotated frame: center-left is BLUE, center-right is RED.
	leftC := imgRot.RGBAAt(130, 120)
	rightC := imgRot.RGBAAt(190, 120)
	if leftC.B < 180 || leftC.R > 60 || rightC.R < 180 || rightC.B > 60 {
		t.Fatalf("rotated ScreenshotWindow left=%+v right=%+v, want left=BLUE right=RED", leftC, rightC)
	}

	// 4. Restore rotation=0 and verify ScreenshotWindow returns top RED / bottom BLUE.
	if err := p.SetVideoRotate(0); err != nil {
		t.Fatalf("SetVideoRotate(0): %v", err)
	}
	beforeUnrot := p.FramesRendered()
	p.renderer.RequestRedraw()
	waitFor(t, 4*time.Second, "rotate 0 rendered", func() bool {
		w, h := p.FrameSize()
		return p.Snapshot().VideoRotate == 0 && p.FramesRendered() > beforeUnrot && w == 320 && h == 240
	})
	imgWin, err := p.Screenshot(ScreenshotWindow)
	if err != nil {
		t.Fatalf("Screenshot(window): %v", err)
	}
	if imgWin.Bounds().Dx() != 320 || imgWin.Bounds().Dy() != 240 {
		t.Fatalf("window screenshot bounds = %v, want 320x240", imgWin.Bounds())
	}
	topC := imgWin.RGBAAt(160, 50)
	botC := imgWin.RGBAAt(160, 140)
	if topC.R < 180 || topC.G > 60 || topC.B > 60 || topC.A != 255 {
		t.Fatalf("ScreenshotWindow top = %+v, want RED", topC)
	}
	if botC.B < 180 || botC.R > 60 || botC.G > 60 || botC.A != 255 {
		t.Fatalf("ScreenshotWindow bot = %+v, want BLUE", botC)
	}

	// 5. Play() must immediately release cached screenshot memory.
	// First warm cache with ScreenshotVideo.
	if _, err := p.Screenshot(ScreenshotVideo); err != nil {
		t.Fatalf("Screenshot(video warm): %v", err)
	}
	// Repeating SetRenderSize with unchanged dimensions (as View.Draw does on
	// every UI repaint) must NOT invalidate the paused screenshot cache.
	genBefore := p.visualGen.Load()
	p.SetRenderSize(320, 240)
	if p.visualGen.Load() != genBefore {
		t.Fatal("SetRenderSize with unchanged dimensions bumped visualGen")
	}
	if err := p.Play(); err != nil {
		t.Fatalf("Play: %v", err)
	}
	p.cmdMu.Lock()
	leaked := p.ssCache.pix != nil
	p.cmdMu.Unlock()
	if leaked {
		t.Fatal("Play() did not release cached screenshot pixel buffer")
	}
}

func TestScreenshotWindowNeverStaleAfterImmediateOpen(t *testing.T) {
	ffmpeg := requireLibMPVAndFFmpeg(t)
	tmp := t.TempDir()
	redPath := filepath.Join(tmp, "red.mkv")
	greenPath := filepath.Join(tmp, "green.mkv")
	for _, spec := range [][2]string{
		{"red", redPath},
		{"green", greenPath},
	} {
		cmd := exec.Command(ffmpeg,
			"-y", "-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "color=c="+spec[0]+":s=320x240:r=24:d=2",
			"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
			spec[1],
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %s: %v\n%s", spec[0], err, out)
		}
	}

	p := newTestPlayer(t, Options{})
	p.SetRenderSize(320, 240)
	if err := p.Open(redPath, OpenOptions{Paused: true}); err != nil {
		t.Fatalf("Open red: %v", err)
	}
	waitFor(t, 8*time.Second, "red frame rendered", func() bool {
		return p.FramesRendered() > 0 && p.Snapshot().State == StatePaused
	})
	redImg, err := p.Screenshot(ScreenshotWindow)
	if err != nil {
		t.Fatalf("Screenshot red: %v", err)
	}
	if c := redImg.RGBAAt(160, 120); c.R < 180 || c.G > 60 {
		t.Fatalf("red clip center = %+v, want RED", c)
	}

	// Open a same-dimension green clip and call ScreenshotWindow immediately
	// once fileLoaded becomes true, WITHOUT waiting for FramesRendered().
	if err := p.Open(greenPath, OpenOptions{Paused: true}); err != nil {
		t.Fatalf("Open green: %v", err)
	}
	waitFor(t, 8*time.Second, "green file loaded", func() bool {
		return p.Snapshot().State == StatePaused
	})
	greenImg, err := p.Screenshot(ScreenshotWindow)
	if err != nil {
		t.Fatalf("Screenshot green immediately after Open: %v", err)
	}
	if c := greenImg.RGBAAt(160, 120); c.G < 100 || c.R > 60 {
		t.Fatalf("green clip center immediately after Open = %+v, want GREEN (stale red IOSurface!)", c)
	}
}

func TestStatsAudioOnlyMetadataNotCachedEmpty(t *testing.T) {
	ffmpeg := requireLibMPVAndFFmpeg(t)
	audioPath := filepath.Join(t.TempDir(), "tone.mka")
	cmd := exec.Command(ffmpeg,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=2",
		"-c:a", "aac", audioPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg audio: %v\n%s", err, out)
	}

	p := newTestPlayer(t, Options{})
	if err := p.Open(audioPath, OpenOptions{Paused: false}); err != nil {
		t.Fatalf("Open audio: %v", err)
	}

	// Hammer Stats() starting immediately after Open (before decoders finish)
	// and verify we eventually observe populated AudioCodec & AudioSampleRate
	// rather than permanently caching empty startup metadata.
	var last PlaybackStats
	waitFor(t, 8*time.Second, "audio-only Stats populated", func() bool {
		st, err := p.Stats()
		if err != nil {
			return false
		}
		last = st
		return st.FileFormat != "" && st.AudioCodec != "" && st.AudioSampleRate == 44100
	})
	// Once populated, subsequent Stats() calls must retain those exact values.
	st2, err := p.Stats()
	if err != nil {
		t.Fatalf("Stats second call: %v", err)
	}
	if st2.AudioCodec != last.AudioCodec || st2.AudioSampleRate != 44100 {
		t.Fatalf("cached Stats mismatch: got %+v, want codec=%q rate=44100", st2, last.AudioCodec)
	}
}

func TestSnapshotRCUMutationIsolationAndRace(t *testing.T) {
	p := &Player{
		fileLoaded: true,
		snap: Snapshot{
			State:        StatePlaying,
			CurrentHWDec: "videotoolbox",
			Tracks:       []Track{{ID: 1, Type: TrackAudio, Title: "Orig"}},
			Chapters:     []Chapter{{Index: 0, Title: "Ch0"}},
			CachedRanges: []CacheRange{{Start: 0, End: 10 * time.Second}},
		},
	}

	s1 := p.Snapshot()
	s1.Tracks[0].Title = "Mutated"
	s1.Chapters[0].Title = "Mutated"
	s1.CachedRanges[0].End = 999 * time.Second

	s2 := p.Snapshot()
	if s2.Tracks[0].Title != "Orig" || s2.Chapters[0].Title != "Ch0" || s2.CachedRanges[0].End != 10*time.Second {
		t.Fatalf("Snapshot slices not isolated from caller mutation: %+v", s2)
	}

	// Concurrent readers + time-pos writer under -race.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					s := p.Snapshot()
					_ = s.Position
					_ = p.CurrentHWDec()
					_ = p.AudioTracks()
				}
			}
		})
	}
	pos := 1.0
	ep := mpv.EventProperty{Format: mpv.FormatDouble, Data: unsafe.Pointer(&pos)}
	p.lastNotify.Store(time.Now().Add(time.Hour).UnixNano())
	for range 2000 {
		pos += 0.01
		p.handlePropertyChange(propTimePos, &ep)
	}
	close(stop)
	wg.Wait()
}
