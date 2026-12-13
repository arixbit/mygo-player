package player

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/egoist/mygo"
)

// SubtitleFontStatus describes an outstanding iOS subtitle font request.
// The zero value means no action is needed.
type SubtitleFontStatus string

const (
	SubtitleFontLoading       SubtitleFontStatus = "loading"
	SubtitleFontNeedsDownload SubtitleFontStatus = "needs-download"
	SubtitleFontFailed        SubtitleFontStatus = "failed"
)

type subtitleFontSupport struct {
	load         func(context.Context, bool, *subtitleFontTrace) (string, string, error)
	hostLogLimit int32
	logs         chan subtitleFontLog
	// The event loop reads hidden when publishing the user's visibility setting.
	hidden   atomic.Uint64
	pending  *subtitleFontRequest // guarded by cmdMu
	finished bool                 // guarded by cmdMu
}

type subtitleFontRequest struct {
	cancel context.CancelFunc
}

func newSubtitleFontSupport(opt Options, base [][2]string) *subtitleFontSupport {
	if runtime.GOOS != "ios" {
		return nil
	}
	for _, kv := range base {
		if kv[0] == "sub-fonts-dir" {
			return nil
		}
	}
	for _, key := range []string{"sub-font", "sub-fonts-dir", "sub-font-provider"} {
		if _, custom := opt.ExtraOptions[key]; custom {
			return nil
		}
	}
	limit := int32(100) // Other libmpv log modes are requested unchanged.
	switch opt.LogLevel {
	case "", "no":
		limit = 0
	case "fatal":
		limit = 10
	case "error":
		limit = 20
	case "warn":
		limit = 30
	}
	f := &subtitleFontSupport{load: loadIOSSubtitleFont, hostLogLimit: limit}
	if opt.OnLog != nil && limit >= 20 {
		f.logs = make(chan subtitleFontLog, 4)
	}
	return f
}

var errFontDownloadConsent = errors.New("subtitle font download needs confirmation")

func loadIOSSubtitleFont(ctx context.Context, confirmed bool, trace *subtitleFontTrace) (string, string, error) {
	start := time.Now()
	base, err := os.UserCacheDir()
	if err != nil {
		trace.stage("cache", "failed", start, -1)
		return "", "", err
	}
	cache := filepath.Join(base, "mygo-player")
	if dir, family, ok := cachedSubtitleFont(ctx, cache); ok {
		trace.stage("cache", "hit", start, -1)
		return dir, family, nil
	}
	trace.stage("cache", "miss", start, -1)
	if !confirmed {
		if !mygo.App.IsReady() {
			return "", "", errFontDownloadConsent
		}
		// A transfer may wait behind another player, or the route may change
		// between fetching the license and fetching the font.
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		defer cancel(nil)
		checkNetwork := func(net mygo.NetworkStatus) {
			if !net.Online || net.Metered {
				cancel(errFontDownloadConsent)
			}
		}
		off := mygo.Network.OnChanged(checkNetwork)
		defer off()
		checkNetwork(mygo.Network.Status())
		if err := context.Cause(ctx); err != nil {
			return "", "", err
		}
	}
	dir, family, err := ensureSubtitleFont(ctx, cache, trace)
	if err != nil && context.Cause(ctx) != nil {
		err = context.Cause(ctx)
	}
	return dir, family, err
}

// Match libass's final fallback failure, not its earlier search for another face.
func missingHanGlyph(msg string) rune {
	rest, ok := strings.CutPrefix(msg, "fontselect: failed to find any fallback with glyph 0x")
	if !ok {
		return 0
	}
	code, _, ok := strings.Cut(rest, " for font:")
	if !ok {
		return 0
	}
	n, err := strconv.ParseUint(code, 16, 32)
	if err != nil || !unicode.Is(unicode.Han, rune(n)) {
		return 0
	}
	return rune(n)
}

func (p *Player) onMissingSubtitleGlyph(glyph rune) {
	p.cmdMu.Lock()
	f := p.subtitleFonts
	if p.closing.Load() || f.finished || f.pending != nil {
		p.cmdMu.Unlock()
		return
	}
	// A log message may have queued up before a track switch. Match it to
	// the text of a currently visible cue rather than guessing from its language.
	var hidden uint64
	for _, track := range []struct {
		text, visible string
		prop          uint64
	}{
		{"sub-text", "sub-visibility", propSubVisibility},
		{"secondary-sub-text", "secondary-sub-visibility", propSecondarySubVis},
	} {
		cue, _ := p.client.GetPropertyString(track.text)
		if !strings.ContainsRune(cue, glyph) {
			continue
		}
		visible, _ := p.client.GetPropertyFlag(track.visible)
		if visible && p.client.SetPropertyFlag(track.visible, false) == nil {
			hidden |= 1 << track.prop
		}
	}
	if hidden == 0 {
		p.cmdMu.Unlock()
		return
	}
	f.hidden.Store(hidden)
	f.pending = &subtitleFontRequest{}
	p.startSubtitleFontLocked(false)
	p.cmdMu.Unlock()
	p.notifyUI()
}

// DownloadSubtitleFont confirms a pending metered download or retries a failed
// request. The transfer runs in the background and applies to the active player.
func (p *Player) DownloadSubtitleFont() error {
	p.cmdMu.Lock()
	if p.closing.Load() {
		p.cmdMu.Unlock()
		return ErrClosed
	}
	f := p.subtitleFonts
	start := f != nil && f.pending != nil && f.pending.cancel == nil
	if start {
		p.startSubtitleFontLocked(true)
	}
	p.cmdMu.Unlock()
	if start {
		p.notifyUI()
	}
	return nil
}

func (p *Player) setSubtitleFontStatusLocked(status SubtitleFontStatus) {
	p.mu.Lock()
	p.snap.SubtitleFontStatus = status
	p.publishSnapLocked()
	p.mu.Unlock()
}

func (p *Player) startSubtitleFontLocked(confirmed bool) {
	f := p.subtitleFonts
	request := f.pending
	ctx, cancel := context.WithCancel(context.Background())
	request.cancel = cancel
	p.setSubtitleFontStatusLocked(SubtitleFontLoading)
	go func() {
		defer cancel()
		var trace *subtitleFontTrace
		if f.logs != nil {
			trace = &subtitleFontTrace{id: nextSubtitleFontAttempt.Add(1), started: time.Now(), confirmed: confirmed}
		}
		dir, family, err := f.load(ctx, confirmed, trace)
		p.cmdMu.Lock()
		if p.closing.Load() || f.pending != request {
			p.cmdMu.Unlock()
			if trace != nil && !p.closing.Load() {
				p.queueSubtitleFontLog(trace.complete(context.Canceled))
			}
			return
		}
		request.cancel = nil
		if err == nil {
			start := time.Now()
			err = p.applySubtitleFontLocked(dir, family)
			result := "ok"
			if err != nil {
				result = "failed"
			}
			trace.stage("apply", result, start, -1)
		}
		switch {
		case err == nil:
			p.finishSubtitleFontWatchLocked()
			p.cancelSubtitleFontLocked()
		case errors.Is(err, errFontDownloadConsent):
			p.setSubtitleFontStatusLocked(SubtitleFontNeedsDownload)
		default:
			p.setSubtitleFontStatusLocked(SubtitleFontFailed)
		}
		p.cmdMu.Unlock()
		if trace != nil {
			p.queueSubtitleFontLog(trace.complete(err))
		}
		p.notifyUI()
	}()
}

// Once the fallback is installed (or the host supplies its own), stop the
// extra info subscription used to detect missing glyphs.
func (p *Player) finishSubtitleFontWatchLocked() {
	f := p.subtitleFonts
	if f == nil || f.finished {
		return
	}
	f.finished = true
	if f.hostLogLimit < 40 {
		level := p.opts.LogLevel
		if level == "" {
			level = "no"
		}
		_ = p.client.RequestLogMessages(level)
	}
}

func (p *Player) fontTemporarilyHidden(id uint64) bool {
	return p.subtitleFonts != nil && p.subtitleFonts.hidden.Load()&(1<<id) != 0
}

// Called before changing selections or visibility, so late completions can
// never turn a subtitle back on after a user has disabled or replaced it.
func (p *Player) cancelSubtitleFontLocked() {
	f := p.subtitleFonts
	if f == nil || f.pending == nil {
		return
	}
	if f.pending.cancel != nil {
		f.pending.cancel()
	}
	f.pending = nil
	hidden := f.hidden.Swap(0)
	if !p.closed.Load() {
		if hidden&(1<<propSubVisibility) != 0 {
			_ = p.client.SetPropertyFlag("sub-visibility", true)
		}
		if hidden&(1<<propSecondarySubVis) != 0 {
			_ = p.client.SetPropertyFlag("secondary-sub-visibility", true)
		}
	}
	p.setSubtitleFontStatusLocked("")
}
