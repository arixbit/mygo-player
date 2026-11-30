package player

import (
	"sync"
	"sync/atomic"

	"github.com/arixbit/mygo-player/internal/mpv"
)

type renderSize struct{ w, h int }

// renderWorker coordinates viewport changes and mpv frame updates. The backend
// owns its render context and presents each frame on the render goroutine.
type renderWorker struct {
	wake chan struct{}
	stop chan struct{}
	done chan struct{}

	software    bool
	sizeMu      sync.Mutex
	viewport    renderSize
	video       renderSize
	forceRedraw atomic.Bool
	framesDrawn atomic.Uint64
}

func (r *renderWorker) start(software bool, run func(chan<- error)) error {
	r.software = software
	r.wake = make(chan struct{}, 1)
	r.stop = make(chan struct{})
	r.done = make(chan struct{})
	ready := make(chan error, 1)
	go func() {
		defer close(r.done)
		run(ready)
	}()
	err := <-ready
	if err != nil {
		<-r.done
	}
	return err
}

func (r *renderWorker) SetViewportSize(w, h int) { r.setSize(&r.viewport, w, h) }

func (r *renderWorker) SetVideoSize(w, h int) { r.setSize(&r.video, w, h) }

func (r *renderWorker) setSize(size *renderSize, w, h int) {
	if r.software {
		w, h = normalizeSWDim(w, h)
	} else {
		w, h = clampRenderDim(w), clampRenderDim(h)
	}
	next := renderSize{w, h}
	r.sizeMu.Lock()
	changed := *size != next
	*size = next
	r.sizeMu.Unlock()
	if changed {
		r.RequestRedraw()
	}
}

func (r *renderWorker) targetSize() renderSize {
	r.sizeMu.Lock()
	defer r.sizeMu.Unlock()
	if r.viewport.w > 0 && r.viewport.h > 0 {
		return r.viewport
	}
	return r.video
}

func (r *renderWorker) RequestRedraw() {
	r.forceRedraw.Store(true)
	r.signalWake()
}

func (r *renderWorker) FramesRendered() uint64 { return r.framesDrawn.Load() }

func (r *renderWorker) Close() {
	select {
	case <-r.stop:
		return
	default:
		close(r.stop)
	}
	r.signalWake()
	<-r.done
}

func (r *renderWorker) signalWake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *renderWorker) renderFrames(rctx *mpv.RenderContext, render func(w, h int, blockTarget bool) bool, onFrame func()) {
	var hasFrame, pendingFrame bool
	for {
		select {
		case <-r.stop:
			return
		case <-r.wake:
		}
		select {
		case <-r.stop:
			return
		default:
		}

		needRender := (rctx.Update() & mpv.RenderUpdateFrame) != 0
		forced := r.forceRedraw.Swap(false)
		pendingFrame = pendingFrame || needRender
		if !pendingFrame && !(forced && hasFrame) {
			continue
		}
		size := r.targetSize()
		if size.w <= 0 || size.h <= 0 || !render(size.w, size.h, !forced || needRender) {
			continue
		}
		rctx.ReportSwap()
		pendingFrame = false
		hasFrame = true
		r.framesDrawn.Add(1)
		if onFrame != nil {
			onFrame()
		}
	}
}
