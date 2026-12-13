//go:build darwin && !ios

package player

import (
	"testing"
	"time"
)

func TestIOSVideoFormatFilter(t *testing.T) {
	clip := genClip(t, requireLibMPVAndFFmpeg(t), "red.mp4", clipSpec{dur: 1})
	for _, tc := range []struct{ input, want string }{
		{"nv12", "nv12"},
		{"p010", "yuv420p10"},
		{"yuv420p", "yuv420p"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			// Simulate VideoToolbox copy-back or software output before the iOS filter.
			p := newTestPlayer(t, Options{ExtraOptions: map[string]string{
				"vf": "format=fmt=" + tc.input + "," + iosVideoFormatFilter,
			}})
			if err := p.Open(clip, OpenOptions{Paused: true}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 5*time.Second, "paused video frame", func() bool {
				s := p.Snapshot()
				return s.State == StatePaused && s.VideoWidth > 0 && p.FramesRendered() > 0
			})
			if got, err := p.GetPropertyString("video-out-params/pixelformat"); err != nil || got != tc.want {
				t.Fatalf("output format = %q, %v, want %q", got, err, tc.want)
			}
			im, err := p.Screenshot(ScreenshotWindow)
			if err != nil {
				t.Fatal(err)
			}
			c := im.RGBAAt(im.Bounds().Dx()/2, im.Bounds().Dy()/2)
			if c.R < 240 || c.G > 15 || c.B > 15 {
				t.Fatalf("expected red, got %v", c)
			}
		})
	}
}

func TestSurfacePoolRequiresFreeSlot(t *testing.T) {
	busy := map[*surfaceSlot]bool{}
	pool := newSurfacePool(
		func(w, h int) (*surfaceSlot, error) { return &surfaceSlot{}, nil },
		func(*surfaceSlot) {},
		func(s *surfaceSlot) bool { return busy[s] },
	)
	pool.requireFreeSlot = true
	start := time.Now()
	for _, phase := range []struct {
		now time.Time
		cap int
	}{{start, transientPoolCap + 1}, {start.Add(time.Second), surfacePoolCap + 1}} {
		for len(busy) < phase.cap {
			slot, err := pool.acquire(1280, 720, phase.now)
			if err != nil || slot == nil || busy[slot] {
				t.Fatalf("expected an unused slot, got %p, err=%v", slot, err)
			}
			busy[slot] = true
		}
		if s, err := pool.acquire(1280, 720, phase.now); s != nil || err != nil {
			t.Fatalf("exhausted pool returned %p, err=%v", s, err)
		}
	}
	released := pool.active[0]
	delete(busy, released)
	if s, err := pool.acquire(1280, 720, start.Add(time.Second)); s != released || err != nil {
		t.Fatalf("expected released slot %p, got %p, err=%v", released, s, err)
	}
}

func TestDarwinSurfacePoolStandbyReuseAndResizeBurstCap(t *testing.T) {
	var created, destroyed int
	inUse := map[*surfaceSlot]bool{}
	var nextID uintptr = 1

	pool := newSurfacePool(
		func(w, h int) (*surfaceSlot, error) {
			created++
			s := &surfaceSlot{surface: nextID, fbo: uint32(nextID)}
			nextID++
			return s, nil
		},
		func(s *surfaceSlot) {
			destroyed++
			delete(inUse, s)
		},
		func(s *surfaceSlot) bool {
			return inUse[s]
		},
	)

	t0 := time.Now()
	// Steady-state playback at windowed size: allocate 2 slots.
	s1, err := pool.acquire(1280, 720, t0)
	if err != nil {
		t.Fatal(err)
	}
	inUse[s1] = true
	s2, err := pool.acquire(1280, 720, t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	inUse[s2] = true
	if created != 2 {
		t.Fatalf("created = %d, want 2", created)
	}

	// Switch to fullscreen size: windowed slots move to standby, not destroyed.
	fs1, err := pool.acquire(2560, 1600, t0.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	inUse[fs1] = true
	if destroyed != 0 || created != 3 {
		t.Fatalf("after fullscreen switch: created=%d destroyed=%d, want 3/0", created, destroyed)
	}

	// Exit fullscreen back to windowed size: reuses standby with zero allocations.
	inUse[s1] = false
	reused, err := pool.acquire(1280, 720, t0.Add(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if reused != s1 || created != 3 {
		t.Fatalf("expected standby slot reuse (created=%d, want 3)", created)
	}

	// Rapid live-resize burst caps active transient allocations to transientPoolCap.
	burstStart := t0.Add(4 * time.Second)
	for i := range transientPoolCap + 3 {
		slot, err := pool.acquire(1400, 900, burstStart.Add(time.Duration(i)*10*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		inUse[slot] = true
	}
	if len(pool.active) != transientPoolCap {
		t.Fatalf("transient burst active slots = %d, want %d", len(pool.active), transientPoolCap)
	}

	// Once resize settles past resizeBurstWindow, steady-state cap grows up to surfacePoolCap.
	settled := burstStart.Add(resizeBurstWindow + 50*time.Millisecond)
	for range surfacePoolCap {
		slot, err := pool.acquire(1400, 900, settled)
		if err != nil {
			t.Fatal(err)
		}
		inUse[slot] = true
	}
	if len(pool.active) != surfacePoolCap {
		t.Fatalf("settled active slots = %d, want %d", len(pool.active), surfacePoolCap)
	}

	// Clean teardown destroys every slot ever created.
	pool.destroyAll()
	if destroyed != created {
		t.Fatalf("destroyed=%d != created=%d (leaked %d slots)", destroyed, created, created-destroyed)
	}
}
