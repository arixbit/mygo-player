package player

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// androidSurface serializes native callbacks and deferred resizes with VO
// teardown. Keep the JNI view outside this state so it can be tested on host.
type androidSurface struct {
	client interface {
		SetPropertyString(string, string) error
		SetPropertyInt64(string, int64) error
	}
	onFrame func()

	mu         sync.Mutex
	closed     bool
	surfaceRef int64
	size       string
	redraw     *time.Timer

	frameW atomic.Int32
	frameH atomic.Int32
	frames atomic.Uint64
}

func (r *androidSurface) OnAvailable(surfaceRef int64, width, height int) {
	r.mu.Lock()
	if r.closed || surfaceRef == 0 {
		r.mu.Unlock()
		return
	}
	if r.surfaceRef != 0 && r.surfaceRef != surfaceRef {
		r.detachLocked()
	}
	r.surfaceRef = surfaceRef
	r.resizeLocked(width, height)
	_ = r.client.SetPropertyInt64("wid", surfaceRef)
	_ = r.client.SetPropertyString("vo", "gpu")
	r.frames.Add(1)
	r.mu.Unlock()

	if r.onFrame != nil {
		r.onFrame()
	}
}

func (r *androidSurface) OnSizeChanged(width, height int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed && r.surfaceRef != 0 {
		r.resizeLocked(width, height)
	}
}

func (r *androidSurface) resizeLocked(width, height int) {
	r.cancelLocked()
	r.frameW.Store(int32(width))
	r.frameH.Store(int32(height))
	if width <= 0 || height <= 0 {
		return
	}
	r.size = fmt.Sprintf("%dx%d", width, height)
	_ = r.client.SetPropertyString("android-surface-size", r.size)
	r.scheduleLocked(false)
}

func (r *androidSurface) RequestRedraw() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size != "" && r.redraw == nil {
		r.scheduleLocked(true)
	}
}

// SurfaceView layout can precede the EGL buffer resize. Once layout settles,
// 0x0 makes mpv re-read ANativeWindow and redraw even without a new frame.
func (r *androidSurface) scheduleLocked(rearm bool) {
	var timer *time.Timer
	timer = time.AfterFunc(50*time.Millisecond, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		// Stop cannot retract a callback already waiting for the lock.
		if r.redraw != timer {
			return
		}
		r.redraw = nil
		if rearm {
			// mpv may ignore another 0x0 after the previous refresh.
			_ = r.client.SetPropertyString("android-surface-size", r.size)
		}
		_ = r.client.SetPropertyString("android-surface-size", "0x0")
	})
	r.redraw = timer
}

func (r *androidSurface) cancelLocked() {
	if r.redraw != nil {
		r.redraw.Stop()
		r.redraw = nil
	}
	r.size = ""
}

// OnDestroyed must finish detaching mpv before Kotlin releases the JNI ref.
func (r *androidSurface) OnDestroyed() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.detachLocked()
}

func (r *androidSurface) detachLocked() {
	r.cancelLocked()
	if r.surfaceRef != 0 {
		r.surfaceRef = 0
		_ = r.client.SetPropertyString("vo", "null")
		_ = r.client.SetPropertyInt64("wid", 0)
	}
}

func (r *androidSurface) close() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	r.closed = true
	r.detachLocked()
	return true
}
