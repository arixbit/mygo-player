package player

import (
	"strings"
	"time"
)

// copyBackWatch belongs to the event loop. It samples existing time-pos
// notifications, so no timer, extra goroutine or per-frame mpv query is needed.
type copyBackWatch struct {
	next     time.Time
	last     time.Time
	frames   uint64
	drops    int64
	slow     int
	disabled bool
}

func copyBackCandidate(s Snapshot, target string) bool {
	return s.State == StatePlaying && s.Seekable && !s.Paused && !s.Buffering && !s.Seeking && !s.EOF &&
		s.Speed == 1 && s.CurrentHWDec == string(HWDecD3D11VACopy) &&
		(s.VideoWidth == 3840 || s.VideoWidth == 4096) && s.VideoHeight == 2160 &&
		target != "" && !strings.Contains(target, "://") &&
		!strings.HasPrefix(target, `\\`) && !strings.HasPrefix(target, "//")
}

func (w *copyBackWatch) observe(now time.Time, frames uint64, drops int64) bool {
	elapsed := now.Sub(w.last)
	// Discard gaps, counter resets and isolated slow seconds. Render time
	// alone misses frames discarded by mpv before it calls the renderer.
	if !w.last.IsZero() && elapsed >= time.Second && elapsed < 2*time.Second &&
		frames >= w.frames && float64(frames-w.frames) < 45*elapsed.Seconds() && drops > w.drops {
		w.slow++
	} else {
		w.slow = 0
	}
	w.last, w.frames, w.drops = now, frames, drops
	return w.slow >= 2
}

func (w *copyBackWatch) check(p *Player, now time.Time) {
	if w.disabled || now.Before(w.next) {
		return
	}
	if w.next.IsZero() {
		// Allow startup, seek and decoder reconfiguration to settle.
		w.next = now.Add(3 * time.Second)
		return
	}
	w.next = now.Add(time.Second)
	if !p.cmdMu.TryLock() {
		w.last = time.Time{}
		return
	}
	var switchErr error
	defer func() {
		p.cmdMu.Unlock()
		if log := p.opts.OnLog; switchErr != nil && log != nil {
			log("warn", "player", "D3D11 software fallback: "+switchErr.Error())
		}
	}()
	if p.closing.Load() || !p.autoFallback || p.fellBack ||
		!copyBackCandidate(p.loadSnap(), p.lastTarget) {
		w.last = time.Time{}
		return
	}

	c := p.client
	if w.last.IsZero() {
		fps, ok := c.TryGetPropertyFloat64("container-fps")
		codec, err := c.GetPropertyString("video-format")
		if !ok || err != nil {
			return
		}
		if fps < 59 || fps > 61 || codec != "h264" {
			w.disabled = true
			return
		}
	}
	drops, ok := c.TryGetPropertyInt64("frame-drop-count")
	if !ok || !w.observe(now, p.FramesRendered(), drops) {
		return
	}
	// A seek or pause can already be queued before the matching event.
	for _, key := range []string{"seeking", "pause", "paused-for-cache", "demuxer-via-network"} {
		if yes, err := c.GetPropertyFlag(key); err != nil || yes {
			w.last = time.Time{}
			return
		}
	}
	if mode, err := c.GetPropertyString("hwdec"); err != nil || mode != string(HWDecAutoCopy) {
		return
	}
	w.disabled = true
	switchErr = p.switchDecoderPausedLocked(HWDecNone)
	p.recordCopyBackLocked(switchErr)
}

func (p *Player) recordCopyBackLocked(switchErr error) {
	// Restore a successful write on the next Open even if seek or resume failed.
	p.fellBack = p.configuredHWDec == HWDecNone
	p.fallbackPending = p.fellBack && switchErr == nil
}

// Only a hwdec-current notification can confirm activation. A seek can start
// while the previous decoder is still reported or the property is unavailable.
func (p *Player) confirmCopyBack(current string) {
	if current != string(HWDecNone) {
		return
	}
	p.cmdMu.Lock()
	confirmed := p.fallbackPending && p.fellBack
	p.fallbackPending = false
	p.cmdMu.Unlock()
	if log := p.opts.OnLog; confirmed && log != nil && !p.closing.Load() {
		log("info", "player", "Switched to software decoding after sustained D3D11 frame drops")
	}
}
