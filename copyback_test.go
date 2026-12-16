package player

import (
	"errors"
	"testing"
	"time"
	"unsafe"

	"github.com/arixbit/mygo-player/internal/mpv"
)

func TestCopyBackRequiresConsecutiveSlowWindows(t *testing.T) {
	start := time.Unix(100, 0)
	var w copyBackWatch
	for i, sample := range []struct {
		ms     int
		frames uint64
		drops  int64
		want   bool
	}{
		{0, 100, 10, false},
		{1000, 130, 40, false},
		{2000, 175, 55, false}, // 45 fps breaks the streak
		{3000, 190, 55, false}, // low rate without drops
		{4000, 200, 105, false},
		{6500, 210, 155, false}, // sampling gap
		{7500, 220, 205, false},
		{8500, 230, 0, false},  // seek/reset
		{9600, 278, 15, false}, // 48 frames in 1.1 seconds
		{10600, 287, 66, true},
	} {
		if got := w.observe(start.Add(time.Duration(sample.ms)*time.Millisecond), sample.frames, sample.drops); got != sample.want {
			t.Fatalf("sample %d: got %v, want %v", i, got, sample.want)
		}
	}
}

func TestCopyBackCandidate(t *testing.T) {
	s := Snapshot{State: StatePlaying, Seekable: true, Speed: 1, CurrentHWDec: "d3d11va-copy", VideoWidth: 3840, VideoHeight: 2160}
	const path = "C:/video/clip.mkv"
	if !copyBackCandidate(s, path) {
		t.Fatal("eligible local video rejected")
	}
	for _, target := range []string{"", "https://example.org/movie", "http://127.0.0.1/bridge", "//server/share/movie", `\\server\share\file`} {
		if copyBackCandidate(s, target) {
			t.Errorf("accepted non-local target %q", target)
		}
	}
	for name, change := range map[string]func(*Snapshot){
		"paused":     func(x *Snapshot) { x.Paused = true },
		"loading":    func(x *Snapshot) { x.State = StateLoading },
		"buffering":  func(x *Snapshot) { x.Buffering = true },
		"unseekable": func(x *Snapshot) { x.Seekable = false },
		"speed":      func(x *Snapshot) { x.Speed = 2 },
		"eof":        func(x *Snapshot) { x.EOF = true },
		"software":   func(x *Snapshot) { x.CurrentHWDec = "no" },
		"smaller":    func(x *Snapshot) { x.VideoHeight = 1080 },
	} {
		x := s
		change(&x)
		if copyBackCandidate(x, path) {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestCopyBackConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mode      HWDecMode
		switchErr error
		cancel    bool
		wantLogs  int
	}{
		{"seek started", HWDecNone, nil, false, 1},
		{"write failed", HWDecAutoCopy, errors.New("write failed"), false, 0},
		{"seek timed out after write", HWDecNone, errors.New("seek timeout"), false, 0},
		{"resume failed", HWDecNone, errors.New("resume failed"), false, 0},
		{"superseded by Open or manual mode", HWDecNone, nil, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &Player{autoFallback: true, configuredHWDec: tc.mode}
			logs := 0
			p.opts.OnLog = func(level, prefix, text string) {
				if !p.cmdMu.TryLock() {
					t.Fatal("log callback under command lock")
				}
				p.cmdMu.Unlock()
				if level == "info" {
					logs++
				}
			}
			p.cmdMu.Lock()
			p.recordCopyBackLocked(tc.switchErr)
			p.cmdMu.Unlock()
			if p.fellBack != (tc.mode == HWDecNone) {
				t.Fatalf("restore on Open = %v after mode %q", p.fellBack, tc.mode)
			}
			notify := func(current string) {
				data := []byte(current + "\x00")
				ptr := unsafe.Pointer(&data[0])
				p.handlePropertyChange(propHWDecCurrent, &mpv.EventProperty{Format: mpv.FormatString, Data: unsafe.Pointer(&ptr)})
			}
			notify("d3d11va-copy")
			p.handlePropertyChange(propHWDecCurrent, &mpv.EventProperty{Format: mpv.FormatNone})
			notify("")
			if logs != 0 {
				t.Fatal("reported success without a confirmed software decoder")
			}
			if tc.cancel {
				p.fellBack = false
			}
			notify("no")
			notify("no")
			if logs != tc.wantLogs {
				t.Fatalf("success logs = %d, want %d", logs, tc.wantLogs)
			}
		})
	}
}
