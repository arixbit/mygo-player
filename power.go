package player

import (
	"sync"

	"github.com/egoist/mygo"
)

type wakeMode uint8

const (
	wakeNone wakeMode = iota
	wakeSystem
	wakeDisplay
)

// powerHooks abstracts mygo.Power so unit tests can verify wake-assertion and
// lock-screen/suspend lifecycles without starting a native OS run loop.
type powerHooks struct {
	ready        func() bool
	dispatch     func(fn func())
	keepAwake    func(reason string, display bool) func()
	onLockScreen func(fn func()) func()
	onSuspend    func(fn func()) func()
	onResume     func(fn func()) func()
}

var defaultPowerHooks = powerHooks{
	ready:        mygo.App.IsReady,
	dispatch:     mygo.App.WhenReady,
	keepAwake:    mygo.Power.KeepAwake,
	onLockScreen: mygo.Power.OnLockScreen,
	onSuspend:    mygo.Power.OnSuspend,
	onResume:     mygo.Power.OnResume,
}

// powerGuard manages display/system wake assertions and lock/suspend pause
// subscriptions without ever blocking the player's event loop or Close().
type powerGuard struct {
	hooks             powerHooks
	preventSleep      bool
	pauseOnLockScreen bool
	onPause           func()

	mu           sync.Mutex
	desired      wakeMode
	active       wakeMode
	release      func()
	scheduled    bool
	closed       bool
	offLock      func()
	offSuspend   func()
	offBgSuspend func()
	offBgResume  func()
}

func newPowerGuard(hooks powerHooks, preventSleep, pauseOnLockScreen bool, onPause func()) *powerGuard {
	g := &powerGuard{
		hooks:             hooks,
		preventSleep:      preventSleep,
		pauseOnLockScreen: pauseOnLockScreen,
		onPause:           onPause,
	}
	if pauseOnLockScreen && onPause != nil {
		trigger := func() {
			g.mu.Lock()
			closed := g.closed
			g.mu.Unlock()
			if closed {
				return
			}
			// Run off MyGo's power dispatch thread so Pause never stalls UI/OS events.
			go onPause()
		}
		if hooks.onLockScreen != nil {
			g.offLock = hooks.onLockScreen(trigger)
		}
		if hooks.onSuspend != nil {
			g.offSuspend = hooks.onSuspend(trigger)
		}
	}
	return g
}

// watchBackground subscribes synchronous suspend/resume callbacks for platforms
// (such as iOS) where the OS blocks entering background until GPU submissions
// stop and invalidates hardware decoder sessions across background transitions.
func (g *powerGuard) watchBackground(onSuspend, onResume func()) {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	oldSuspend, oldResume := g.offBgSuspend, g.offBgResume
	g.offBgSuspend, g.offBgResume = nil, nil
	g.mu.Unlock()

	if oldSuspend != nil {
		oldSuspend()
	}
	if oldResume != nil {
		oldResume()
	}

	var offSuspend, offResume func()
	if onSuspend != nil && g.hooks.onSuspend != nil {
		offSuspend = g.hooks.onSuspend(func() {
			g.mu.Lock()
			closed := g.closed
			g.mu.Unlock()
			if !closed {
				onSuspend()
			}
		})
	}
	if onResume != nil && g.hooks.onResume != nil {
		offResume = g.hooks.onResume(func() {
			g.mu.Lock()
			closed := g.closed
			g.mu.Unlock()
			if !closed {
				onResume()
			}
		})
	}

	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		if offSuspend != nil {
			offSuspend()
		}
		if offResume != nil {
			offResume()
		}
		return
	}
	g.offBgSuspend = offSuspend
	g.offBgResume = offResume
	g.mu.Unlock()
}

func (g *powerGuard) setWake(mode wakeMode) {
	if g == nil || !g.preventSleep {
		return
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	if g.desired == mode && g.active == mode {
		g.mu.Unlock()
		return
	}
	g.desired = mode
	if g.scheduled {
		g.mu.Unlock()
		return
	}
	if g.hooks.ready == nil || !g.hooks.ready() {
		g.mu.Unlock()
		return
	}
	g.scheduled = true
	g.mu.Unlock()
	g.hooks.dispatch(g.apply)
}

func (g *powerGuard) apply() {
	g.mu.Lock()
	g.scheduled = false
	desired := g.desired
	if g.closed {
		desired = wakeNone
	}
	if desired == g.active {
		g.mu.Unlock()
		return
	}
	oldRelease := g.release
	g.release = nil
	g.active = wakeNone
	g.mu.Unlock()

	if oldRelease != nil {
		oldRelease()
	}
	if desired == wakeNone || g.hooks.keepAwake == nil {
		return
	}

	reason := "Audio playback"
	display := false
	if desired == wakeDisplay {
		reason = "Video playback"
		display = true
	}
	rel := g.hooks.keepAwake(reason, display)

	g.mu.Lock()
	if g.closed || g.desired != desired {
		needResync := !g.closed && g.desired != wakeNone && !g.scheduled && g.hooks.ready != nil && g.hooks.ready()
		if needResync {
			g.scheduled = true
		}
		g.mu.Unlock()
		if rel != nil {
			rel()
		}
		if needResync {
			g.hooks.dispatch(g.apply)
		}
		return
	}
	g.active = desired
	g.release = rel
	g.mu.Unlock()
}

func (g *powerGuard) close() {
	if g == nil {
		return
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.closed = true
	g.desired = wakeNone
	offLock, offSuspend := g.offLock, g.offSuspend
	offBgSuspend, offBgResume := g.offBgSuspend, g.offBgResume
	g.offLock, g.offSuspend = nil, nil
	g.offBgSuspend, g.offBgResume = nil, nil
	needRelease := g.active != wakeNone && !g.scheduled && g.hooks.ready != nil && g.hooks.ready()
	if needRelease {
		g.scheduled = true
	}
	g.mu.Unlock()

	if offLock != nil {
		offLock()
	}
	if offSuspend != nil {
		offSuspend()
	}
	if offBgSuspend != nil {
		offBgSuspend()
	}
	if offBgResume != nil {
		offBgResume()
	}
	if needRelease {
		g.hooks.dispatch(g.apply)
	}
}
