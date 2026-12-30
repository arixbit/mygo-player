package player

import (
	"math"
	"sync/atomic"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// View renders p's video frame inside MyGo's native UI (zero-copy Metal
// *native.Texture on macOS and iOS; zero-copy GPU ui.NativeView on Android;
// double-buffered *ui.Bitmap on Windows and Linux). Overlays painted after
// View — such as danmaku, HUD controls, and popovers — render cleanly on top.
//
// The newest View controls render size, frame pacing and player notifications.
// Older image-backed views can still paint the shared frame. Unmounting the
// newest View does not transfer control back to an older one.
//
// Size the returned element with View(p).Style(s.Size(s.Fill)). On image-backed
// platforms the compositor fits the rendered image and subtitles to the view.
// Use p.SetPanscan(1) for crop-to-fill.
func View(p *Player) ui.Element {
	black := s.Background(s.RGB(0, 0, 0))
	if p == nil {
		return ui.Box().Style(black)
	}
	if nv := p.platformView(); nv != nil {
		el := ui.NativeView(nv).Style(black)
		p.bindView(el)
		return el
	}
	paced, _ := p.renderer.(interface{ needsWindowFrame() bool })
	source := p.ImageSource
	if sampled, ok := p.renderer.(interface{ windowImageSource() ui.ImageSource }); ok {
		source = sampled.windowImageSource
	}
	// Painter.Image does not inherit the element's corner radii. Clip the
	// retained drawing child to the styled viewport, including its corners.
	var video ui.Element
	el := ui.Box().Style(black, s.Overflow(s.Clip)).Children(func() {
		video = ui.Box().Style(s.Size(s.Fill))
	})
	active := p.bindView(video)
	video.Draw(func(pt *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 || p.closing.Load() {
			return
		}
		if !active() {
			// A resize or texture wake can still paint a previous window.
			// Only the owner consumes pending buffers or acknowledges iOS frames.
			if sw, ok := p.renderer.(*swRenderer); ok {
				pt.Image(sw.bitmap, r, ui.Contain)
			} else {
				pt.Image(p.ImageSource(), r, ui.Contain)
			}
			return
		}
		// Sample in Draw on the UI thread, even when the bitmap or texture
		// pointer stays the same. RepaintNext repeats this same sampling path.
		pt.Image(source(), r, ui.Contain)
		snap := p.loadSnap()
		if paced != nil && snap.State == StatePlaying && paced.needsWindowFrame() {
			pt.RepaintNext()
		}
		scale := float64(pt.Scale())
		if scale <= 0 {
			scale = 1.0
		}
		pw := int(math.Round(float64(r.W) * scale))
		ph := int(math.Round(float64(r.H) * scale))
		pw, ph = p.viewRenderSize(pw, ph, &snap)
		// Round to even dimensions to keep video/GPU scaling clean.
		pw &^= 1
		ph &^= 1
		if pw > 0 && ph > 0 {
			p.SetRenderSize(pw, ph)
		}
	})
	return el
}

// On a tall phone, capping a letterboxed landscape frame by its longest
// side would spend most of the resolution on black bars. Let ui.Contain
// add those bars outside the texture. Panscan needs the full viewport shape.
func (p *Player) viewRenderSize(w, h int, snap *Snapshot) (int, int) {
	vw, vh := snap.VideoWidth, snap.VideoHeight
	if min(w, h, vw, vh) < 2 || snap.Panscan != 0 || max(w, h) <= max(vw, vh) {
		return w, h
	}
	if sw, ok := p.renderer.(*swRenderer); ok {
		sw.sizeMu.Lock()
		explicit := sw.maxSWDim != 0
		sw.sizeMu.Unlock()
		if explicit {
			return w, h
		}
	}
	if p.videoAxesSwapped.Load() {
		vw, vh = vh, vw
	}
	scale := min(1, float64(w)/float64(vw), float64(h)/float64(vh))
	return max(2, int(math.Round(float64(vw)*scale))), max(2, int(math.Round(float64(vh)*scale)))
}

// Coalesce worker notifications until the UI can take the newest frame.
// A replaced or unmounted view must neither repaint nor detach its successor.
func (p *Player) bindView(el ui.Element) func() bool {
	c := ui.Current()
	var pending atomic.Bool
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing.Load() {
		return func() bool { return false }
	}
	p.viewID++
	id := p.viewID
	active := func() bool {
		p.mu.RLock()
		defer p.mu.RUnlock()
		return p.viewID == id && p.invalidate != nil && !p.closing.Load()
	}
	p.invalidate = func() {
		if !active() || pending.Swap(true) {
			return
		}
		c.Post(func() {
			pending.Store(false)
			if active() {
				el.Repaint()
			}
		})
	}
	ui.OnCleanup(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.viewID == id {
			p.invalidate = nil
		}
	})
	return active
}

// iosFrameCadence uses actual surface submissions, including for HLS streams
// without a declared frame rate. The renderer protects it with lastMu.
type iosFrameCadence struct {
	last, until time.Time
}

func (f *iosFrameCadence) presented(now time.Time) {
	// Recognize 50/60 fps with a little scheduling jitter. Allow one late
	// surface, then let the next Present wake the window if the stream stalls.
	const interval = time.Second / 45
	if !f.last.IsZero() && now.Sub(f.last) <= interval {
		f.until = now.Add(2 * interval)
	}
	f.last = now
}
