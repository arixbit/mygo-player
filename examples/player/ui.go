package main

import (
	"fmt"
	"math"
	"runtime"
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	player "github.com/arixbit/mygo-player"
)

// Colors of the controls over the picture. They are the same in light and
// dark appearance: the picture behind them is what they must stand out from.
var (
	hudText     = style.RGB(245, 245, 247)
	hudMuted    = style.RGBA(235, 235, 245, 0.62)
	hudTrack    = style.RGBA(255, 255, 255, 0.24)
	hudCache    = style.RGBA(255, 255, 255, 0.42)
	hudHover    = style.RGBA(255, 255, 255, 0.12)
	hudPressed  = style.RGBA(255, 255, 255, 0.2)
	hudHairline = style.RGBA(255, 255, 255, 0.1)
	hudDanger   = style.RGB(255, 105, 97)
	hudShadow   = style.RGBA(0, 0, 0, 0.35)
	transparent = style.Transparent
	stageBlack  = style.RGB(0, 0, 0)
)

// hudSurface is the fill of panels over the picture: translucent, unless
// the desktop asks for less transparency.
func hudSurface() style.Color {
	c := ui.Current()
	if c.Preferences().ReduceTransparency {
		return style.RGB(32, 32, 36)
	}
	return style.RGBA(30, 30, 34, 0.86)
}

// layout holds the sizes the window allows this frame.
type layout struct {
	w, h   float32
	margin float32 // from the window edges
	button float32 // control size: larger for touch
	panelW float32 // width of the control bar
}

func newLayout() layout {
	c := ui.Current()
	size := c.Size().Get()
	w, h := size.Width, size.Height
	l := layout{w: w, h: h, margin: 16, button: 36}
	if w < 480 {
		l.margin = 10
	}
	if c.Preferences().Pointer == ui.PointerCoarse {
		l.button = 44
	}
	l.panelW = min(w-2*l.margin, 760)
	return l
}

// Keep the clock and buffered ranges separate from the controls. A position
// notification neither rebuilds the video surface nor invalidates menus.
type displayState struct {
	subVisible                                                 bool
	has, failed, audioOnly, picture, loading, buffering        bool
	paused, ended, muted, subtitles, full, canSeek, multiAudio bool
	name, reason, file                                         string
	font                                                       player.SubtitleFontStatus
	duration                                                   time.Duration
	speed                                                      float64
}

func (a *demoApp) refresh() {
	s := a.p.Snapshot()
	now := a.now()
	has := a.hasMedia(s)
	d := displayState{
		subVisible: subtitlesOn(s), has: has, failed: a.target != "" && !has && s.State == player.StateError,
		loading: s.State == player.StateLoading, buffering: s.Buffering, paused: s.Paused, ended: s.State == player.StateEnded || s.EOF,
		muted: s.Muted, subtitles: a.subtitlesShown(s, now), full: a.fullScreen(), canSeek: seekable(s),
		name: a.name(s), duration: s.Duration, speed: s.Speed,
	}
	var audio int
	var video bool
	for _, tr := range s.Tracks {
		switch tr.Type {
		case player.TrackAudio:
			audio++
		case player.TrackVideo:
			video = true
		}
	}
	d.multiAudio = audio > 1
	if has {
		d.font = s.SubtitleFontStatus
	}
	if d.failed {
		d.file = mediaName("", a.target)
		d.reason = "This file can’t be played."
		if s.Err != nil {
			d.reason = friendlyError(s.Err)
		}
	}
	d.audioOnly = has && !d.loading && len(s.Tracks) > 0 && s.VideoWidth == 0 && !video
	if has && !d.loading && !d.audioOnly && s.RenderErr != nil {
		d.failed = true
		d.file = mediaName("", a.target)
		d.reason = friendlyError(s.RenderErr)
	}
	d.picture = has && s.VideoWidth > 0 && !d.loading && !d.failed
	if !has {
		a.hitClickDone, a.clickUndo = false, nil
		a.scrubbing, a.volDragging = false, false
		a.speedOpen.Set(false)
		a.audioOpen.Set(false)
		a.subOpen.Set(false)
		a.moreOpen.Set(false)
	}
	if !d.canSeek {
		a.scrubbing = false
	}
	pos := s.Position.Seconds()
	if !a.scrubbing && (!now.Before(a.holdUntil) || math.Abs(pos-a.scrubPos) < 0.75) {
		a.holdUntil = time.Time{}
	}
	if a.scrubbing || !a.holdUntil.IsZero() {
		pos = a.scrubPos
	}
	a.position.Set(pos)
	a.level.Set(a.volume(s, now))
	a.tracks.Set(s.Tracks)
	a.seekData.Set(seekMarkers{s.Duration, s.Chapters, s.CachedRanges})
	a.state.Set(d)
	a.updateChrome()
	a.syncWindow(s)
	for _, t := range a.pending {
		a.ctx.AddToast(t)
	}
	a.pending = nil
	if a.recent != "" && !a.opening && (s.State == player.StatePlaying || s.State == player.StatePaused) {
		path := a.recent
		a.recent = ""
		go func() { _ = mygo.App.AddRecentDocument(path) }()
	}
}

// One timer for idle controls and optimistic values, even when playback
// is paused and no more player notifications arrive.
func (a *demoApp) updateChrome() {
	now := a.now()
	d := a.state.Peek()
	pinned := d.paused || d.ended || d.audioOnly || a.anyMenuOpen() || a.scrubbing || a.volDragging || a.hudHot || a.dragOver.Peek()
	hide := a.lastActivity.Add(hideChromeAfter)
	shown := d.has && (pinned || now.Before(hide))
	a.chrome.Set(shown)
	var next time.Time
	if !pinned && shown {
		next = hide
	}
	for _, until := range []time.Time{a.holdUntil, a.volHoldUntil, a.subHoldUntil} {
		if now.Before(until) && (next.IsZero() || until.Before(next)) {
			next = until
		}
	}
	if next == a.deadline {
		return
	}
	if a.cancelTimer != nil {
		a.cancelTimer()
		a.cancelTimer = nil
	}
	a.deadline = next
	if !next.IsZero() {
		a.cancelTimer = a.ctx.After(next.Sub(now), a.refresh)
	}
}

func (a *demoApp) poke() {
	a.lastActivity = a.now()
	a.updateChrome()
}

func (a *demoApp) view() {
	c := ui.Current()
	a.ctx = c
	a.state = ui.NewSignal(displayState{})
	a.tracks = ui.NewSignalFunc([]player.Track(nil), slices.Equal[[]player.Track])
	a.seekData = ui.NewSignalFunc(seekMarkers{}, func(a, b seekMarkers) bool {
		return a.duration == b.duration && slices.Equal(a.chapters, b.chapters) && slices.Equal(a.cached, b.cached)
	})
	a.position, a.level = ui.NewSignal(0.0), ui.NewSignal(0.0)
	a.chrome, a.dragOver = ui.NewSignal(false), ui.NewSignal(false)
	a.speedOpen, a.audioOpen = ui.NewSignal(false), ui.NewSignal(false)
	a.subOpen, a.moreOpen = ui.NewSignal(false), ui.NewSignal(false)
	sub := &subscription{ctx: c, refresh: a.refresh}
	a.feed.active.Store(sub)
	ui.OnCleanup(func() {
		a.feed.active.CompareAndSwap(sub, nil)
		if a.cancelTimer != nil {
			a.cancelTimer()
			a.cancelTimer = nil
		}
		a.deadline = time.Time{}
		a.ctx = nil
	})
	// Seed the view on mount and recheck idle state as menus open or close.
	ui.Watch(a.anyMenuOpen, func(open, _ bool) {
		if open {
			a.hitClickDone, a.clickUndo = false, nil
		}
		a.refresh()
	})
	a.shortcuts()
	bg := func() style.Color {
		d := a.state.Get()
		if d.has || d.failed {
			return stageBlack
		}
		return c.Theme().Background
	}
	stage := style.Of(style.Background(bg), ui.Animate(&ui.Transition{Animation: motionStage, Colors: true, Opacity: true}))
	cover := func() float32 { return pick(a.state.Get().picture, 0, 1) }
	root := ui.Box().Key("stage").Style(style.Size(style.Fill), stage)
	// A touch press can be preceded by a synthetic move in the same
	// dispatch. Let the tap decide whether to hide or reveal controls.
	movePending := false
	root.ObserveInput(func(e ui.InputEvent) {
		if e.Kind == ui.InputPointerDown {
			movePending = false
		}
	}).OnFileDrop(func(paths []string) { a.openPaths(paths, false) }).
		OnFileDragOver(func(over bool) { a.dragOver.Set(over); a.updateChrome() }).
		OnPointerMove(func(x, y float32) {
			if movePending {
				return
			}
			movePending = true
			c.Post(func() {
				if movePending && a.feed.active.Load() == sub {
					movePending = false
					a.poke()
				}
			})
		})
	root.Children(func() {
		a.canvas().Style(style.Size(style.Fill))
		layer := style.Of(style.Position(style.Absolute), style.Size(style.Fill))
		ui.Box().Key("cover").Style(layer, stage, style.Opacity(cover)).IgnoreInput(true)
		a.hitLayer()
		a.liftSubtitles()
		center := style.Of(layer, style.Align(style.Center), style.Justify(style.Center), style.Padding(margin))
		ui.Box().Key("center").Style(center).PassThrough(true).Children(func() {
			ui.Show(func() bool { d := a.state.Get(); return !d.has && !d.failed }, a.welcome)
			ui.Show(func() bool { return a.state.Get().audioOnly }, a.nowPlaying)
		})
		ui.Themed(func() *ui.Theme { return ui.DarkTheme().WithPreferences(c.Preferences()) }).Style(layer,
			style.Background(transparent)).PassThrough(true).Children(func() {
			ui.Box().Key("hud-center").Style(center).PassThrough(true).Children(func() {
				ui.Show(func() bool { return a.state.Get().failed }, a.errorCard)
				ui.Show(func() bool { d := a.state.Get(); return d.has && !d.failed && (d.loading || d.buffering) }, a.loadingPill)
			})
			ui.DynamicOn(func() player.SubtitleFontStatus { return a.state.Get().font }, func(status player.SubtitleFontStatus) {
				if !a.subtitleFontNotice(status) {
					a.titleBar()
				}
			})
			a.controlBar()
			ui.Show(func() bool { return a.state.Get().has && a.dragOver.Get() }, a.dropTarget)
		})
	})
	a.toasts()
}

func margin() float32         { return newLayout().margin }
func availableWidth() float32 { l := newLayout(); return l.w - 2*l.margin }

func (a *demoApp) shortcuts() {
	c := ui.Current()
	ui.Shortcut(ui.Cmd, ui.KeyO, func() {
		if !c.FocusTakesText() && !c.ShortcutRepeated() {
			a.chooseVideo()
		}
	})
	for _, key := range []ui.Key{ui.KeySpace, ui.KeyK, ui.KeyLeft, ui.KeyRight, ui.KeyUp, ui.KeyDown, ui.KeyM, ui.KeyC, ui.KeyF, ui.KeyEscape} {
		// Android dispatches Back as Escape first. Registering a shortcut
		// consumes it even when the handler returns without doing anything.
		if runtime.GOOS == "android" && key == ui.KeyEscape {
			continue
		}
		ui.Shortcut(0, key, func() {
			if c.FocusTakesText() || !a.state.Peek().has || a.anyMenuOpen() {
				return
			}
			s, now := a.p.Snapshot(), a.now()
			switch key {
			case ui.KeyLeft:
				a.skip(s, -skipStep)
			case ui.KeyRight:
				a.skip(s, skipStep)
			case ui.KeyUp:
				a.changeVolume(s, volumeStep, now)
			case ui.KeyDown:
				a.changeVolume(s, -volumeStep, now)
			case ui.KeyEscape:
				if !a.fullScreen() {
					return
				}
				a.toggleFullScreen()
			default:
				if c.ShortcutRepeated() {
					return
				}
				switch key {
				case ui.KeySpace, ui.KeyK:
					a.togglePlay()
				case ui.KeyM:
					a.toggleMute(s, now)
				case ui.KeyC:
					a.toggleSubtitles(s, now)
				case ui.KeyF:
					a.toggleFullScreen()
				}
			}
			a.poke()
		})
	}
	// Leave Tab to normal focus traversal whenever the controls show.
	ui.Show(func() bool { return a.state.Get().has && !a.chrome.Get() }, func() {
		reveal := func() { a.poke(); c.Post(func() { a.play.Focus() }) }
		ui.Shortcut(0, ui.KeyTab, reveal)
		ui.Shortcut(ui.Shift, ui.KeyTab, reveal)
	})
}

func (a *demoApp) hitLayer() {
	c := ui.Current()
	hit := ui.Box().Key("hit").Style(style.Position(style.Absolute), style.Size(style.Fill), style.Cursor(func() style.CursorShape {
		if a.state.Get().has && !a.chrome.Get() && c.Preferences().Hover() {
			return style.CursorNone
		}
		return style.CursorDefault
	})).AccessHidden(true)
	// OnScroll on the stage would also defer taps on overlay buttons
	// and replay a pointer move that reveals the controls.
	hit.OnScroll(func(ui.ScrollEvent) bool { a.poke(); return false })
	// A popover dismisses before the underlying button sees PointerPress.
	// Remember the menu during capture so this click only dismisses it.
	armed := false
	hit.ObserveInput(func(ev ui.InputEvent) {
		if ev.Kind == ui.InputPointerDown {
			armed = !a.anyMenuOpen()
		}
	})
	hit.OnPointer(func(ev ui.PointerEvent) {
		if !a.state.Peek().has || ev.Button != 0 {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Pointer != ui.PointerTouch {
				a.poke()
			}
		case ui.PointerCancel:
			armed = false
			a.hitClickDone, a.clickUndo = false, nil
		case ui.PointerRelease:
			size := c.Size().Get()
			if !armed || ev.X < 0 || ev.Y < 0 || ev.X > size.Width || ev.Y > size.Height {
				a.hitClickDone, a.clickUndo = false, nil
				return
			}
			armed = false
			if ev.Pointer == ui.PointerTouch {
				if a.chrome.Peek() {
					a.lastActivity = time.Time{}
					a.updateChrome()
				} else {
					a.poke()
				}
				return
			}
			a.poke()
			if ev.Clicks > 1 && a.hitClickDone {
				a.hitClickDone = false
				if a.clickUndo != nil && a.clickUndoGen == a.openGen {
					a.undoPictureToggle()
				}
				a.toggleFullScreen()
				return
			}
			a.pictureToggle()
		}
	})
}

func (a *demoApp) liftSubtitles() {
	on := ui.NewMemo(func() bool { return a.state.Get().subVisible })
	pos := ui.NewAnimated(100, motionChromeIn)
	ui.Watch(func() float32 {
		if !on.Get() || !a.chrome.Get() {
			return 100
		}
		l := newLayout()
		if l.h <= 0 {
			return 100
		}
		hud := l.margin + 2*10 + 20 + 4 + l.button + 8
		return 100 - float32(math.Ceil(float64(hud/l.h*100)))
	}, func(v, _ float32) {
		if !on.Get() || a.subPosSet == 0 {
			pos.Jump(v)
		} else if v == 100 {
			pos.Animate(v, motionChromeOut)
		} else {
			pos.Set(v)
		}
	})
	ui.Watch(func() int {
		if !on.Get() {
			return 100
		}
		return int(math.Round(float64(pos.Get())))
	}, func(v, _ int) {
		if v != a.subPosSet && (a.subPosSet != 0 || on.Get()) {
			a.subPosSet = v
			a.applySubPos(max(0, min(v, 150)))
		}
	})
}

func (a *demoApp) welcome() {
	c := ui.Current()
	border := func() style.Color {
		if a.dragOver.Get() {
			return c.Theme().Accent
		}
		return c.Theme().Border
	}
	iconColor := func() style.Color {
		if a.dragOver.Get() {
			return c.Theme().Accent
		}
		return c.Theme().TextMuted
	}
	icon := func() *ui.SVG {
		if a.dragOver.Get() {
			return iconDrop
		}
		return iconFilm
	}
	title := func() string {
		if a.dragOver.Get() {
			return "Drop to Play"
		}
		return "Drop a Video Here"
	}
	scale := ui.AnimateTo(func() float32 { return pick(a.dragOver.Get(), 1.03, 1) }, motionPress)
	card := ui.Column().Key("welcome").Style(style.Align(style.Center), style.Justify(style.Center), style.Gap(10),
		style.Padding(32, 40), style.Radius(20), style.MaxWidth(func() float32 { return min(440, availableWidth()) }),
		style.BorderWidth(1.5), style.BorderColor(border), style.BorderStyle(style.Dashed), overlayTransition, ui.LivePose(ui.AnimatedPose{Scale: scale}))
	card.Children(func() {
		ui.Icon(icon).Style(style.FontSize(44), style.TextColor(iconColor)).ContentTransition(contentSwap)
		ui.Text(title).Style(style.FontSize(20), style.FontWeight(style.Bold), style.TextColor(style.Palette.Text),
			style.TextAlign(style.Center)).ContentTransition(contentSwap)
		ui.Text("MKV, MP4, WebM and more. Subtitles with the same name load on their own.").
			Style(style.TextColor(style.Palette.TextMuted), style.TextAlign(style.Center))
		ui.Row().Style(style.Gap(10), style.Align(style.Center), style.Margin(8, 0, 0, 0)).Children(func() {
			b := ui.PrimaryButton("Choose Video…").Key("choose").KeyShortcuts(ui.Cmd, ui.KeyO)
			b.OnClick(a.chooseVideo)
			ui.Text(shortcutLabel("O")).Style(style.FontSize(12), style.TextColor(style.Palette.TextMuted), style.FontFeatures("tnum"))
		})
	})
}

func (a *demoApp) errorCard() {
	reason := func() string { return a.state.Get().reason }
	ui.Column().Key("error").Style(style.Align(style.Center), style.Justify(style.Center), style.Gap(8),
		style.Padding(24, 28), style.Radius(18), style.MaxWidth(func() float32 { return min(440, availableWidth()) }),
		style.Background(hudSurface), style.BorderWidth(1), style.BorderColor(hudHairline),
		style.Shadow(style.BoxShadow{Y: 12, Blur: 40, Color: hudShadow}), overlayTransition).Children(func() {
		ui.Icon(iconAlert).Style(style.FontSize(32), style.TextColor(hudDanger))
		ui.Text(func() string {
			if a.state.Get().has {
				return "Can’t Display Video"
			}
			return "Can’t Play This Video"
		}).Style(style.FontSize(17), style.FontWeight(style.Bold), style.TextColor(hudText), style.TextAlign(style.Center))
		ui.Text(func() string { return a.state.Get().file }).Style(style.FontSize(13), style.TextColor(hudText),
			style.TextAlign(style.Center), style.SingleLine(true)).TruncateMiddle()
		ui.Text(reason).Style(style.FontSize(13), style.TextColor(hudMuted), style.TextAlign(style.Center))
		b := ui.PrimaryButton("Choose Another Video…").Key("choose-other").Style(style.Margin(8, 0, 0, 0))
		b.OnClick(a.chooseVideo)
	})
}

func (a *demoApp) loadingPill() {
	label := func() string {
		if a.state.Get().loading {
			return "Loading…"
		}
		return "Buffering…"
	}
	ui.Row().Key("loading").Style(style.Gap(10), style.Align(style.Center), style.Padding(10, 16), style.Radius(999),
		style.Background(hudSurface), style.BorderWidth(1), style.BorderColor(hudHairline), loadingTransition).
		IgnoreInput(true).Children(func() {
		ui.Spinner().Style(style.Width(16), style.Height(16))
		ui.Text(label).Style(style.FontSize(13), style.TextColor(hudText)).ContentTransition(contentSwap)
	})
}

// subtitleFontNotice uses the title's corner so the action stays reachable
// while the playback controls are hidden and leaves the subtitles in view.
func (a *demoApp) subtitleFontNotice(status player.SubtitleFontStatus) bool {
	var message, action string
	switch status {
	case player.SubtitleFontNeedsDownload:
		message, action = "Chinese subtitle font needed", "Download"
	case player.SubtitleFontLoading:
		message = "Preparing subtitle font…"
	case player.SubtitleFontFailed:
		message, action = "Subtitle font download failed", "Retry"
	default:
		return false
	}
	ui.Row().Key("subtitle-font").Style(style.Position(style.Absolute), style.Top(margin), style.Left(margin),
		style.MaxWidth(availableWidth), style.Align(style.Center), style.Gap(10), style.Padding(6, 12), style.Radius(12),
		style.Background(hudSurface), style.BorderWidth(1), style.BorderColor(hudHairline)).Children(func() {
		if action == "" {
			ui.Spinner().Style(style.Width(16), style.Height(16))
		}
		ui.Text(message).Style(style.Shrink(1), style.FontSize(13), style.TextColor(hudText))
		if action != "" {
			label := fmt.Sprintf("%s (%.1f MB)", action, float64(player.SubtitleFontDownloadBytes)/1e6)
			ui.PrimaryButton(label).Key("download-font").Style(style.MinHeight(func() float32 { return newLayout().button })).OnClick(func() {
				a.run("", a.p.DownloadSubtitleFont, func(err error) { a.fail("Couldn’t download the subtitle font", err) })
			})
		}
	})
	return true
}

// titleBar names what plays in full screen, where the window's title bar
// that names it otherwise is out of sight.
func (a *demoApp) titleBar() {
	shown := func() bool { return a.chrome.Get() && a.state.Get().full }
	ui.Row().Key("title").Style(style.Position(style.Absolute), style.Top(margin), style.Left(margin),
		style.MaxWidth(func() float32 { return newLayout().w * 0.6 }), style.Padding(8, 14), style.Radius(12),
		style.Background(hudSurface), style.BorderWidth(1), style.BorderColor(hudHairline)).
		IgnoreInput(true).AccessHidden(func() bool { return !shown() }).Style(chromeMotion(shown, -12)).Children(func() {
		ui.Text(func() string { return a.state.Get().name }).Style(style.FontSize(13), style.FontWeight(style.Bold),
			style.TextColor(hudText), style.SingleLine(true)).TruncateMiddle().ContentTransition(contentSwap)
	})
}

func (a *demoApp) dropTarget() {
	ui.Column().Key("drop").Style(style.Position(style.Absolute), style.Top(margin), style.Left(margin), style.Right(margin),
		style.Bottom(margin), style.Align(style.Center), style.Justify(style.Center), style.Gap(8), style.Padding(24),
		style.Radius(20), style.Background(scrim), style.BorderWidth(2), style.BorderColor(style.Palette.Accent),
		style.BorderStyle(style.Dashed)).IgnoreInput(true).
		Style(overlayTransition).Children(func() {
		ui.Icon(iconDrop).Style(style.FontSize(36), style.TextColor(hudText))
		ui.Text("Drop to Open").Style(style.FontSize(18), style.FontWeight(style.Bold), style.TextColor(hudText))
		ui.Text("A video replaces what’s playing. Subtitle files are added to it.").
			Style(style.FontSize(13), style.TextColor(hudMuted), style.TextAlign(style.Center))
	})
}

// nowPlaying names what plays when it has no picture, as music.
func (a *demoApp) nowPlaying() {
	ui.Column().Key("now-playing").Style(style.Align(style.Center), style.Justify(style.Center), style.Gap(12),
		style.MaxWidth(func() float32 { return min(480, availableWidth()) })).
		Style(overlayTransition).IgnoreInput(true).Children(func() {
		ui.Icon(iconMusic).Style(style.FontSize(56), style.TextColor(hudMuted))
		ui.Text(func() string { return a.state.Get().name }).Style(style.FontSize(20), style.FontWeight(style.Bold),
			style.TextColor(hudText), style.TextAlign(style.Center)).ContentTransition(contentSwap)
	})
}

// scrim darkens the picture under an overlay, opaque when the desktop
// asks for less transparency.
func scrim() style.Color {
	c := ui.Current()
	if c.Preferences().ReduceTransparency {
		return style.RGB(16, 16, 18)
	}
	return style.RGBA(0, 0, 0, 0.6)
}

func (a *demoApp) toasts() {
	ui.ToastViewportBase(func(viewport ui.Element) {
		viewport.Style(style.Justify(style.Start), style.Align(style.Center), style.Padding(16), style.Gap(8), style.Margin(0))
	}, func(t ui.ToastParts) {
		t.Root.Style(style.Direction(style.Horizontal), style.Gap(10), style.Align(style.Start), style.Padding(10, 14),
			style.Radius(14), style.MaxWidth(460),
			style.Background(hudSurface), style.BorderWidth(1), style.BorderColor(hudHairline),
			style.Shadow(style.BoxShadow{Y: 10, Blur: 30, Color: hudShadow}), toastTransition).Children(func() {
			if t.Type == "error" {
				ui.Icon(iconAlert).Style(style.FontSize(18), style.TextColor(hudDanger))
			}
			ui.Column().Style(style.Gap(2), style.Shrink(1)).Children(func() {
				ui.Text(t.Title).Style(style.FontSize(13), style.FontWeight(style.Bold), style.TextColor(hudText))
				if t.Description != "" {
					ui.Text(t.Description).Style(style.FontSize(12), style.TextColor(hudMuted))
				}
			})
		})
	})
}
