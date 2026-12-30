package player

import (
	"fmt"
	"math"
	"sync"
	"sync/atomic"

	"github.com/arixbit/mygo-player/internal/mpv"
)

const unknownVideoMaxDim = 1920

type renderSize struct{ w, h int }

// renderWorker coordinates viewport changes and mpv frame updates. The backend
// owns its render context and presents each frame on the render goroutine.
type renderWorker struct {
	wake chan struct{}
	stop chan struct{}
	done chan struct{}

	software      bool
	sizeMu        sync.Mutex
	viewport      renderSize
	video         renderSize
	maxSWDim      int // 0 = source size, >0 = explicit longest-side cap, <0 = uncapped
	forceRedraw   atomic.Bool
	framesDrawn   atomic.Uint64
	onRenderError func(error)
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

func (r *renderWorker) SetViewportSize(w, h int) bool { return r.setSize(&r.viewport, w, h) }

func (r *renderWorker) SetVideoSize(w, h int) { r.setSize(&r.video, w, h) }

func (r *renderWorker) setSize(size *renderSize, w, h int) bool {
	if max(w, h) > maxRenderDim {
		// Clamp both dimensions together so very wide displays keep their aspect.
		bounded := capRenderSize(renderSize{w, h}, renderSize{}, maxRenderDim, r.software)
		w, h = bounded.w, bounded.h
	}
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
	return changed
}

func (r *renderWorker) SetMaxSWRenderDim(maxDim int) {
	r.sizeMu.Lock()
	changed := r.maxSWDim != maxDim
	r.maxSWDim = maxDim
	r.sizeMu.Unlock()
	if changed && r.software {
		r.RequestRedraw()
	}
}

func (r *renderWorker) targetSize() renderSize {
	r.sizeMu.Lock()
	vp, vid, capDim := r.viewport, r.video, r.maxSWDim
	r.sizeMu.Unlock()
	if vp.w <= 0 || vp.h <= 0 {
		vp = vid
	}
	if !r.software {
		capDim = 0
	}
	return capRenderSize(vp, vid, capDim, r.software)
}

// Keep the viewport aspect for panscan and subtitles. Let the compositor
// handle upscaling instead of allocating a screen-sized buffer for each frame.
func capRenderSize(target, video renderSize, maxDim int, software bool) renderSize {
	if target.w <= 0 || target.h <= 0 || maxDim < 0 {
		return target
	}
	limit := maxDim
	if limit == 0 {
		limit = max(video.w, video.h)
		if video.w <= 0 || video.h <= 0 {
			limit = unknownVideoMaxDim
		}
	}
	longest := max(target.w, target.h)
	if longest <= limit {
		return target
	}
	scale := float64(limit) / float64(longest)
	w := max(1, int(math.Round(float64(target.w)*scale)))
	h := max(1, int(math.Round(float64(target.h)*scale)))
	if software {
		w, h = normalizeSWDim(w, h)
	}
	return renderSize{w, h}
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

func (r *renderWorker) renderFrames(rctx *mpv.RenderContext, render func(w, h int, blockTarget bool) (bool, error), onFrame func()) {
	var hasFrame, pendingFrame, failed bool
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
		if size.w <= 0 || size.h <= 0 {
			continue
		}
		drawn, err := render(size.w, size.h, !forced || needRender)
		if err != nil {
			if !failed && r.onRenderError != nil {
				r.onRenderError(fmt.Errorf("player: render %dx%d: %w", size.w, size.h, err))
			}
			failed = true
			continue
		}
		if !drawn { // Suspended or temporarily out of free surfaces.
			continue
		}
		if failed && r.onRenderError != nil {
			r.onRenderError(nil)
		}
		failed = false
		rctx.ReportSwap()
		pendingFrame = false
		hasFrame = true
		r.framesDrawn.Add(1)
		if onFrame != nil {
			onFrame()
		}
	}
}
