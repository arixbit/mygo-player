package player

import (
	"errors"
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
	onFrame       func()
	onRenderError func(error)

	mu         sync.Mutex
	closed     bool
	surfaceRef int64
	attachErr  error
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
	r.surfaceRef = surfaceRef
	sizeErr := r.resizeLocked(width, height)
	r.attachErr = r.client.SetPropertyInt64("wid", surfaceRef)
	if r.attachErr == nil {
		r.attachErr = r.client.SetPropertyString("vo", "gpu")
	}
	r.reportLocked(sizeErr)
	attached := r.attachErr == nil
	if attached {
		r.frames.Add(1)
	}
	r.mu.Unlock()

	if attached && r.onFrame != nil {
		r.onFrame()
	}
}

func (r *androidSurface) OnSizeChanged(width, height int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed && r.surfaceRef != 0 {
		r.reportLocked(r.resizeLocked(width, height))
	}
}

func (r *androidSurface) reportLocked(err error) {
	if r.onRenderError == nil {
		return
	}
	// A successful delayed resize cannot repair a failed wid/vo attachment.
	if r.attachErr != nil {
		err = r.attachErr
	}
	if err != nil {
		err = fmt.Errorf("player: Android SurfaceView: %w", err)
	}
	r.onRenderError(err)
}

func (r *androidSurface) resizeLocked(width, height int) error {
	r.cancelLocked()
	r.frameW.Store(int32(width))
	r.frameH.Store(int32(height))
	if width <= 0 || height <= 0 {
		return nil
	}
	r.size = fmt.Sprintf("%dx%d", width, height)
	err := r.client.SetPropertyString("android-surface-size", r.size)
	r.scheduleLocked(false)
	return err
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
		var err error
		if rearm {
			// mpv may ignore another 0x0 after the previous refresh.
			err = r.client.SetPropertyString("android-surface-size", r.size)
		}
		r.reportLocked(errors.Join(err, r.client.SetPropertyString("android-surface-size", "0x0")))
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
		r.attachErr = errors.Join(r.client.SetPropertyString("vo", "null"), r.client.SetPropertyInt64("wid", 0))
		r.reportLocked(nil)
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
