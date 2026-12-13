package player

import (
	"testing"
	"time"
)

func TestIOSFrameDeliveryBurst(t *testing.T) {
	start := time.Now()
	var d iosFrameDelivery
	d.offer(start.Add(-time.Second/60), 9, 90, true)
	if d.offer(start, 10, 100, true) || !d.offer(start.Add(4*time.Millisecond), 11, 200, true) {
		t.Fatal("expected the second ordinary frame to wait for display")
	}
	serial := d.serial
	if d.take(serial) != 11 || d.take(serial) != 0 {
		t.Fatal("the display callback must publish the second frame once")
	}
}

func TestIOSFrameDeliveryInvalidation(t *testing.T) {
	start := time.Now()
	for _, boundary := range []string{"reset", "new frame"} {
		t.Run(boundary, func(t *testing.T) {
			var d iosFrameDelivery
			d.offer(start.Add(-time.Second/60), 9, 90, true)
			d.offer(start, 10, 100, true)
			d.offer(start.Add(4*time.Millisecond), 11, 200, true)
			stale := d.serial
			if boundary == "reset" {
				d.reset()
				d.offer(start.Add(time.Second-time.Second/60), 9, 90, true)
			} else if d.offer(start.Add(6*time.Millisecond), 12, 300, true) {
				t.Fatal("third arrival must go directly to the texture")
			}
			// Slot addresses can recur after a seek, resize or background switch.
			d.offer(start.Add(time.Second), 10, 100, true)
			if !d.offer(start.Add(time.Second+4*time.Millisecond), 11, 200, true) {
				t.Fatal("new pair did not wait")
			}
			if d.take(stale) != 0 || d.take(d.serial) != 11 {
				t.Fatal("stale callback consumed a new frame")
			}
		})
	}
}

func TestIOSFrameDeliveryPassthrough(t *testing.T) {
	start := time.Now()
	for _, tt := range []struct {
		name                          string
		first, second                 int64
		ordinaryFirst, ordinarySecond bool
		gap                           time.Duration
	}{
		{"redraw", 100, 200, true, false, time.Millisecond},
		{"after redraw", 100, 200, false, true, time.Millisecond},
		{"missing deadline", 0, 200, true, true, time.Millisecond},
		{"repeated deadline", 100, 100, true, true, time.Millisecond},
		{"reverse order", 200, 100, true, true, time.Millisecond},
		{"normal cadence", 100, 200, true, true, time.Second / 60},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var d iosFrameDelivery
			d.offer(start.Add(-time.Second/60), 9, 90, true)
			d.offer(start, 1, tt.first, tt.ordinaryFirst)
			if d.offer(start.Add(tt.gap), 2, tt.second, tt.ordinarySecond) {
				t.Fatal("unexpected deferred presentation")
			}
		})
	}
}

func TestIOSFrameDeliveryAlreadySampled(t *testing.T) {
	var d iosFrameDelivery
	start := time.Now()
	d.offer(start, 9, 90, true)
	d.offer(start.Add(20*time.Millisecond), 10, 100, true)
	d.sampled = true
	if d.offer(start.Add(23*time.Millisecond), 11, 200, true) {
		t.Fatal("a preceding frame already sampled by View needs no extra refresh")
	}
}

func TestIOSFrameDeliveryProtectsReleasedSuccessor(t *testing.T) {
	var d iosFrameDelivery
	start := time.Now()
	d.lastSample = start
	d.offer(start, 1, 100, true)
	d.offer(start.Add(24*time.Millisecond), 2, 200, true)
	if !d.offer(start.Add(28*time.Millisecond), 3, 300, true) {
		t.Fatal("the unsampled preceding frame needs a refresh")
	}
	d.sampled = true
	d.lastSample = start.Add(34 * time.Millisecond)
	if d.take(d.serial) != 3 {
		t.Fatal("expected the successor after the first sample")
	}
	// The new frame arrives at the normal source interval, but the texture
	// has only just acquired its predecessor after the previous display pass.
	if !d.offer(start.Add(44*time.Millisecond), 4, 400, true) {
		t.Fatal("overwrote the released successor before View sampled it")
	}
}

func TestIOSFrameDeliveryConsecutiveShortIntervals(t *testing.T) {
	var d iosFrameDelivery
	start := time.Now()
	d.offer(start, 1, 100, true)
	d.offer(start.Add(22*time.Millisecond), 2, 200, true)
	d.sampled = true
	d.lastSample = start.Add(23 * time.Millisecond)
	if d.offer(start.Add(26*time.Millisecond), 3, 300, true) {
		t.Fatal("the previous frame was already sampled")
	}
	if !d.offer(start.Add(32*time.Millisecond), 4, 400, true) {
		t.Fatal("View still needs the unsampled frame from the first short interval")
	}
}

func TestIOSFrameDelivery120Hz(t *testing.T) {
	var d iosFrameDelivery
	now := time.Now()
	for i := 0; i < 100; i++ {
		d.lastSample = now
		if d.offer(now, uintptr(i+1), int64(i+1), true) {
			t.Fatal("normal 120 fps cadence should pass through")
		}
		if i%2 == 0 {
			now = now.Add(8400 * time.Microsecond)
		} else {
			now = now.Add(8200 * time.Microsecond)
		}
	}
}
