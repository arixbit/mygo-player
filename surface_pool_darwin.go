//go:build darwin

package player

import "time"

const (
	// Leave room for pending, shown, three in-flight surfaces, and a writer.
	surfacePoolCap = 6
	// During rapid live window resizing, keep transient allocations small so
	// intermediate pixel sizes do not churn 6 IOSurfaces/FBOs per drag frame.
	transientPoolCap   = 3
	resizeBurstWindow  = 150 * time.Millisecond
	maxRetiredSlots    = 6
	fenceWaitTimeoutNS = uint64(2 * time.Second)
)

type surfaceSlot struct {
	surface uintptr
	tex     uint32 // Persistent GL texture and FBO when supported.
	fbo     uint32
}

// surfacePool manages IOSurface+FBO slots for macOS and iOS GPU renderers,
// caching the previous size in standby (instant fullscreen/orientation reuse)
// and limiting transient allocations during rapid live resize bursts.
type surfacePool struct {
	create  func(w, h int) (*surfaceSlot, error)
	destroy func(*surfaceSlot)
	inUse   func(*surfaceSlot) bool
	// iOS may hold one additional frame until the next display tick. Let
	// its render worker retry if all slots are busy, even during a resize.
	requireFreeSlot bool

	activeW, activeH   int
	active             []*surfaceSlot
	standbyW, standbyH int
	standby            []*surfaceSlot
	retired            []*surfaceSlot
	rrIdx              int
	lastResize         time.Time
}

func newSurfacePool(create func(w, h int) (*surfaceSlot, error), destroy func(*surfaceSlot), inUse func(*surfaceSlot) bool) *surfacePool {
	return &surfacePool{create: create, destroy: destroy, inUse: inUse}
}

func (p *surfacePool) acquire(w, h int, now time.Time) (*surfaceSlot, error) {
	p.reclaimRetired()

	if p.activeW != w || p.activeH != h {
		if p.standbyW == w && p.standbyH == h && len(p.standby) > 0 {
			p.active, p.standby = p.standby, p.active
			p.activeW, p.standbyW = p.standbyW, p.activeW
			p.activeH, p.standbyH = p.standbyH, p.activeH
		} else {
			p.retireSlots(p.standby)
			p.standby, p.standbyW, p.standbyH = nil, 0, 0
			if len(p.active) > 0 {
				p.standby, p.standbyW, p.standbyH = p.active, p.activeW, p.activeH
			}
			p.active, p.activeW, p.activeH = nil, w, h
		}
		p.rrIdx = 0
		p.lastResize = now
	}

	for _, s := range p.active {
		if !p.inUse(s) {
			return s, nil
		}
	}

	capLimit := surfacePoolCap
	if !p.lastResize.IsZero() && now.Sub(p.lastResize) < resizeBurstWindow {
		capLimit = transientPoolCap
	}
	if p.requireFreeSlot {
		capLimit++
	}
	if len(p.active) < capLimit {
		s, err := p.create(w, h)
		if err != nil {
			return nil, err
		}
		p.active = append(p.active, s)
		return s, nil
	}

	if p.requireFreeSlot {
		return nil, nil
	}
	s := p.active[p.rrIdx%len(p.active)]
	p.rrIdx++
	return s, nil
}

func (p *surfacePool) retireSlots(slots []*surfaceSlot) {
	for _, s := range slots {
		if !p.inUse(s) {
			p.destroy(s)
		} else {
			p.retired = append(p.retired, s)
		}
	}
	for len(p.retired) > maxRetiredSlots {
		p.destroy(p.retired[0])
		p.retired = p.retired[1:]
	}
}

func (p *surfacePool) reclaimRetired() {
	if len(p.retired) == 0 {
		return
	}
	kept := p.retired[:0]
	for _, s := range p.retired {
		if !p.inUse(s) {
			p.destroy(s)
		} else {
			kept = append(kept, s)
		}
	}
	p.retired = kept
}

func (p *surfacePool) destroyAll() {
	for _, s := range p.active {
		p.destroy(s)
	}
	for _, s := range p.standby {
		p.destroy(s)
	}
	for _, s := range p.retired {
		p.destroy(s)
	}
	p.active, p.standby, p.retired = nil, nil, nil
	p.activeW, p.activeH, p.standbyW, p.standbyH = 0, 0, 0, 0
	p.rrIdx = 0
}
