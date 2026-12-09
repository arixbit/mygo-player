package player

import (
	"runtime"
	"sync"
	"testing"
	"time"
)

type fakeBackgroundCtrl struct {
	mu     sync.Mutex
	states []bool
}

func (f *fakeBackgroundCtrl) SetBackground(bg bool) {
	f.mu.Lock()
	f.states = append(f.states, bg)
	f.mu.Unlock()
}

func (f *fakeBackgroundCtrl) snapshot() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]bool, len(f.states))
	copy(cp, f.states)
	return cp
}

func TestPowerGuardWatchBackground(t *testing.T) {
	var mu sync.Mutex
	var suspendFns []func()
	var resumeFns []func()
	hooks := powerHooks{
		ready:     func() bool { return false },
		dispatch:  func(fn func()) { fn() },
		keepAwake: func(string, bool) func() { return func() {} },
		onSuspend: func(fn func()) func() {
			mu.Lock()
			idx := len(suspendFns)
			suspendFns = append(suspendFns, fn)
			mu.Unlock()
			return func() {
				mu.Lock()
				suspendFns[idx] = nil
				mu.Unlock()
			}
		},
		onResume: func(fn func()) func() {
			mu.Lock()
			idx := len(resumeFns)
			resumeFns = append(resumeFns, fn)
			mu.Unlock()
			return func() {
				mu.Lock()
				resumeFns[idx] = nil
				mu.Unlock()
			}
		},
	}

	g := newPowerGuard(hooks, false, false, nil)
	var events []string
	g.watchBackground(
		func() { events = append(events, "suspend") },
		func() { events = append(events, "resume") },
	)

	fire := func(list []func()) {
		mu.Lock()
		cp := append([]func(){}, list...)
		mu.Unlock()
		for _, fn := range cp {
			if fn != nil {
				fn()
			}
		}
	}

	fire(suspendFns)
	fire(resumeFns)
	if len(events) != 2 || events[0] != "suspend" || events[1] != "resume" {
		t.Fatalf("events = %v, want [suspend resume]", events)
	}

	g.close()
	fire(suspendFns)
	fire(resumeFns)
	if len(events) != 2 {
		t.Fatalf("events fired after close: %v", events)
	}
}

func TestBackgroundSuspendResumeRebuildsHWDec(t *testing.T) {
	if runtime.GOOS == "js" {
		t.Skip("no libmpv on wasm")
	}
	ffmpeg := requireLibMPVAndFFmpeg(t)
	videoPath, _ := generateTestMKV(t, ffmpeg, t.TempDir())

	p, err := New(Options{
		HWDec: HWDecAutoSafe,
		ExtraOptions: map[string]string{
			"fbo-format": "rgba8",
			"dither":     "no",
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer p.Close()

	if err := p.Open(videoPath); err != nil {
		t.Fatalf("Open: %v", err)
	}
	waitFor(t, 5*time.Second, "initial playback", func() bool {
		s := p.Snapshot()
		return s.State == StatePlaying && s.Position > 300*time.Millisecond
	})

	initialPos := p.Snapshot().Position
	bg := &fakeBackgroundCtrl{}

	// 1. Simulate iOS entering background: GLES paused synchronously, decoder suspended.
	p.onBackgroundSuspend(bg)
	waitFor(t, 3*time.Second, "hwdec suspended to no", func() bool {
		hw, _ := p.GetPropertyString("hwdec")
		return hw == "no"
	})

	// 2. Simulate returning to foreground and immediately resuming playback.
	p.onBackgroundResume(bg)
	if err := p.Play(); err != nil {
		t.Fatalf("Play after resume: %v", err)
	}
	waitFor(t, 5*time.Second, "continuous playback with restored hwdec after resume", func() bool {
		hw, _ := p.GetPropertyString("hwdec")
		s := p.Snapshot()
		return hw == string(HWDecAutoSafe) && s.State == StatePlaying && s.Position > initialPos+250*time.Millisecond
	})

	states := bg.snapshot()
	if len(states) != 2 || !states[0] || states[1] {
		t.Fatalf("SetBackground sequence = %v, want [true false]", states)
	}
	if err := p.Snapshot().Err; err != nil {
		t.Fatalf("unexpected playback error after resume: %v", err)
	}

	// 3. Simulate rapid suspend -> resume before suspend goroutine completes.
	pos2 := p.Snapshot().Position
	p.onBackgroundSuspend(bg)
	p.onBackgroundResume(bg)
	if err := p.Play(); err != nil {
		t.Fatalf("Play after rapid suspend/resume: %v", err)
	}
	waitFor(t, 5*time.Second, "playback after rapid suspend/resume", func() bool {
		hw, _ := p.GetPropertyString("hwdec")
		s := p.Snapshot()
		return hw == string(HWDecAutoSafe) && s.State == StatePlaying && s.Position > pos2+200*time.Millisecond
	})
}
