package player

import "time"

// iosFrameDelivery keeps at most one unpublished IOSurface. Its owner holds a
// use count on the newest rendered surface until the next offer or shutdown.
// The renderer serializes offers, resets and display callbacks.
type iosFrameDelivery struct {
	serial      uint64
	lastArrival time.Time
	lastSlow    time.Time
	lastSample  time.Time
	lastTarget  int64
	sampled     bool
	pending     uintptr
}

const iosBurstInterval = time.Second / 120

func (d *iosFrameDelivery) observingView(now time.Time) bool {
	return now.Sub(d.lastSample) < 50*time.Millisecond
}

// offer returns true when the preceding frame should get a display refresh
// before the new one replaces it. Isolated short gaps occur in 60 fps HLS.
// A sustained high-rate stream, redraw, or third arrival takes the latest frame.
func (d *iosFrameDelivery) offer(now time.Time, surface uintptr, target int64, ordinary bool) bool {
	gap := now.Sub(d.lastArrival)
	// A deferred frame can reach the texture just before the next input,
	// even at normal source cadence. When View is providing acknowledgments,
	// protect either member of the pair until the window has actually taken it.
	spaced := !d.lastSlow.IsZero() && d.lastSlow.Equal(d.lastArrival)
	protect := spaced && gap < iosBurstInterval
	if d.observingView(now) && now.Sub(d.lastSlow) < 50*time.Millisecond {
		protect = gap < 2*(time.Second/60)
	}
	wait := d.pending == 0 && !d.sampled && protect && d.lastTarget > 0 && ordinary &&
		target > d.lastTarget && gap >= 0
	d.serial++
	d.pending = 0
	// A normal 120 Hz source can alternate just above and below 8.33 ms.
	// Require a preceding slower interval before treating a short one as a burst.
	if !d.lastArrival.IsZero() && gap >= time.Second/80 {
		d.lastSlow = now
	}
	d.lastArrival = now
	d.lastTarget = 0
	if ordinary {
		d.lastTarget = target
	}
	if wait {
		d.pending = surface
	} else {
		d.sampled = false
	}
	return wait
}

func (d *iosFrameDelivery) take(serial uint64) uintptr {
	if d.serial != serial {
		return 0
	}
	surface := d.pending
	d.pending = 0
	if surface != 0 {
		d.sampled = false
	}
	return surface
}

func (d *iosFrameDelivery) reset() {
	*d = iosFrameDelivery{serial: d.serial + 1}
}
