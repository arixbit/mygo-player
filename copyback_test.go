package player

import (
	"testing"
	"time"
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
