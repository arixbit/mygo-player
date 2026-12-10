package main

import (
	"fmt"
	"math"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	player "github.com/arixbit/mygo-player"
)

// Colors of the controls over the picture. They are the same in light and
// dark appearance: the picture behind them is what they must stand out from.
var (
	hudText     = ui.RGB(245, 245, 247)
	hudMuted    = ui.RGBA(235, 235, 245, 0.62)
	hudTrack    = ui.RGBA(255, 255, 255, 0.24)
	hudCache    = ui.RGBA(255, 255, 255, 0.42)
	hudHover    = ui.RGBA(255, 255, 255, 0.12)
	hudPressed  = ui.RGBA(255, 255, 255, 0.2)
	hudHairline = ui.RGBA(255, 255, 255, 0.1)
	hudDanger   = ui.RGB(255, 105, 97)
	hudShadow   = ui.RGBA(0, 0, 0, 0.35)
	transparent = ui.Transparent
	stageBlack  = ui.RGB(0, 0, 0)
)

// hudSurface is the fill of panels over the picture: translucent, unless
// the desktop asks for less transparency.
func hudSurface(c *ui.Context) ui.Color {
	if c.Preferences().ReduceTransparency {
		return ui.RGB(32, 32, 36)
	}
	return ui.RGBA(30, 30, 34, 0.86)
}

// layout holds the sizes the window allows this frame.
type layout struct {
	w, h   float32
	margin float32 // from the window edges
	button float32 // control size: larger for touch
	panelW float32 // width of the control bar
}

func newLayout(c *ui.Context) layout {
	w, h := c.Size()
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

func (a *demoApp) view(c *ui.Context) {
	now := c.Now()
	a.lastNow = now
	snap := a.p.Snapshot()
	a.syncWindow(snap)
	for _, t := range a.pending {
		c.AddToast(t)
	}
	a.pending = nil

	l := newLayout(c)
	has := a.hasMedia(snap)
	failed := a.target != "" && snap.State == player.StateError
	a.shortcuts(c, snap, has, now)

	root := ui.Box(c.Key("stage")).Fill()
	root.HandleInput(a.wakeChrome)
	if dropped := root.DroppedFiles(); len(dropped) > 0 {
		a.openPaths(dropped, false)
		snap = a.p.Snapshot()
		has = a.hasMedia(snap)
	}
	dragOver := root.FileDragOver()

	// The controls show while the user is doing something, and whenever
	// they are what the user needs: paused, ended, in a menu, dragging.
	// Audio alone has no picture to keep clear: its controls stay.
	audioOnly := has && snap.State != player.StateLoading && len(snap.Tracks) > 0 &&
		snap.VideoWidth == 0 && len(filterByType(snap.Tracks, player.TrackVideo)) == 0
	pinned := snap.Paused || snap.State == player.StateEnded || a.anyMenuOpen() ||
		a.scrubbing || a.volDragging || a.hudHot || dragOver || audioOnly
	idleFor := now.Sub(a.lastActivity)
	chrome := has && (pinned || idleFor < hideChromeAfter)
	if has && !pinned && chrome {
		c.After(hideChromeAfter - idleFor)
	}
	a.chromeShown = chrome
	if a.recent != "" && !a.opening && (snap.State == player.StatePlaying || snap.State == player.StatePaused) {
		path := a.recent
		a.recent = ""
		go func() { _ = mygo.App.AddRecentDocument(path) }() // it writes a file
	}

	bg := c.Theme().Background
	if has || failed {
		bg = stageBlack
	}
	bg = root.AnimateColor("bg", bg, motionStage)
	root.Background(bg)

	root.Children(func() {
		a.canvas(c).Fill()
		// The cover hides the black video surface until there is a
		// picture, and fades away to reveal its first frame.
		cover := float32(0)
		if has && snap.VideoWidth > 0 && snap.State != player.StateLoading {
			cover = 1
		}
		ui.Box(c.Key("cover")).Absolute().Fill().Background(bg).IgnoreInput(true).
			AnimatePose(ui.Pose{Fade: cover}, motionStage)

		a.hitLayer(c, has, chrome, l)
		a.liftSubtitles(c, root, snap, has, chrome, l)

		// Things in the middle of the stage.
		ui.Box(c.Key("center")).Absolute().Fill().Center().Padding(l.margin).PassThrough().Children(func() {
			switch {
			case !has && !failed:
				a.welcome(c, dragOver, l)
			case audioOnly:
				a.nowPlaying(c, snap, l)
			}
		})
		ui.Themed(c, a.hudTheme(c)).Absolute().Fill().Background(ui.Transparent).PassThrough().Children(func() {
			ui.Box(c.Key("hud-center")).Absolute().Fill().Center().Padding(l.margin).PassThrough().Children(func() {
				switch {
				case failed:
					a.errorCard(c, snap, l)
				case has && (snap.State == player.StateLoading || snap.Buffering):
					a.loadingPill(c, snap)
				}
			})
			if !has || !a.subtitleFontNotice(c, snap.SubtitleFontStatus, l) {
				a.titleBar(c, snap, has && chrome && a.fullScreen(), l)
			}
			a.controlBar(c, snap, has, chrome, now, l)
			if has && dragOver {
				a.dropTarget(c, l)
			}
		})
	})
	a.toasts(c)
}

// hudTheme is the dark theme the controls over the picture use, whatever
// the appearance, following the desktop's other preferences.
func (a *demoApp) hudTheme(c *ui.Context) *ui.Theme {
	prefs := c.Preferences()
	if a.dark == nil || prefs != a.darkPrefs {
		a.dark, a.darkPrefs = ui.DarkTheme().WithPreferences(prefs), prefs
	}
	return a.dark
}

func (a *demoApp) shortcuts(c *ui.Context, s player.Snapshot, has bool, now time.Time) {
	if c.FocusTakesText() {
		return
	}
	if c.Shortcut(ui.Cmd, ui.KeyO) && !c.ShortcutRepeated() {
		a.chooseVideo()
	}
	if !has || a.anyMenuOpen() {
		return
	}
	acted := true
	switch {
	case (c.Shortcut(0, ui.KeySpace) || c.Shortcut(0, ui.KeyK)) && !c.ShortcutRepeated():
		a.togglePlay()
	case c.Shortcut(0, ui.KeyLeft):
		a.skip(s, -skipStep)
	case c.Shortcut(0, ui.KeyRight):
		a.skip(s, skipStep)
	case c.Shortcut(0, ui.KeyUp):
		a.changeVolume(s, volumeStep, now)
	case c.Shortcut(0, ui.KeyDown):
		a.changeVolume(s, -volumeStep, now)
	case c.Shortcut(0, ui.KeyM) && !c.ShortcutRepeated():
		a.toggleMute(s, now)
	case c.Shortcut(0, ui.KeyC) && !c.ShortcutRepeated():
		a.toggleSubtitles(s, now)
	case c.Shortcut(0, ui.KeyF) && !c.ShortcutRepeated():
		a.toggleFullScreen()
	case a.fullScreen() && c.Shortcut(0, ui.KeyEscape):
		a.toggleFullScreen()
	case !a.chromeShown && (c.Shortcut(0, ui.KeyTab) || c.Shortcut(ui.Shift, ui.KeyTab)):
		// The controls are out of reach while hidden: Tab brings them
		// back with the focus on the play button.
		a.focusPlay = true
	default:
		acted = false
	}
	if acted {
		a.lastActivity = now // show what the key did
	}
}

func (a *demoApp) wakeChrome(ev ui.InputEvent) bool {
	if ev.Pointer == ui.PointerTouch {
		return false
	}
	switch ev.Kind {
	case ui.InputPointerMove, ui.InputScroll:
		wake := !a.chromeShown
		a.poke(ev.Time)
		return wake
	case ui.InputPointerDown:
		a.poke(ev.Time)
	}
	return false
}

// hitLayer takes pointer input on the picture. A click plays or pauses at
// once; a double click undoes that toggle and toggles full screen (like
// YouTube). Clicking while a menu is open only dismisses the menu. With
// touch, a tap shows or hides the controls.
func (a *demoApp) hitLayer(c *ui.Context, has, chrome bool, l layout) {
	hit := ui.Box(c.Key("hit")).Absolute().Fill().AccessHidden(true)
	if !has {
		a.hitClickDone, a.clickUndo = false, nil
		return
	}
	if !chrome && c.Preferences().Hover() {
		hit.Cursor(ui.CursorNone) // out of the picture's way with the controls
	}
	hit.HandleInput(func(ev ui.InputEvent) bool {
		switch ev.Kind {
		case ui.InputPointerMove, ui.InputScroll:
			return a.wakeChrome(ev)
		case ui.InputPointerDown:
			a.wakeChrome(ev)
			if ev.Button != 0 || a.anyMenuOpen() {
				a.hitClickDone, a.clickUndo = false, nil
				return false
			}
			return true
		case ui.InputPointerUp:
			if ev.Button != 0 {
				return false
			}
			inside := ev.X >= 0 && ev.Y >= 0 && ev.X <= l.w && ev.Y <= l.h
			if ev.Canceled || !inside {
				a.hitClickDone, a.clickUndo = false, nil
				return true
			}
			if ev.Pointer == ui.PointerTouch {
				if a.chromeShown {
					a.lastActivity = time.Time{}
				} else {
					a.lastActivity = ev.Time
				}
				return true
			}
			a.lastActivity = ev.Time
			if ev.Clicks > 1 && a.hitClickDone {
				a.hitClickDone = false
				if a.clickUndo != nil && a.clickUndoGen == a.openGen {
					a.undoPictureToggle()
				}
				a.toggleFullScreen()
				return true
			}
			a.pictureToggle()
			return true
		}
		return false
	})
}

// liftSubtitles moves subtitles up out of the way of the control bar while
// it shows, along with it, and back down as it hides.
func (a *demoApp) liftSubtitles(c *ui.Context, root ui.Element, s player.Snapshot, has, chrome bool, l layout) {
	target := float32(100)
	if has && chrome && l.h > 0 {
		hud := l.margin + 2*10 + 20 + 4 + l.button + 8
		target = 100 - float32(math.Ceil(float64(hud/l.h*100)))
	}
	anim := motionChromeIn
	if !chrome {
		anim = motionChromeOut
	}
	if !subtitlesOn(s) {
		// Nothing to move: leave libmpv alone until subtitles show (only
		// putting back a lift still applied), then place them at once.
		if a.subPosSet != 0 && a.subPosSet != 100 {
			a.subPosSet = 100
			a.applySubPos(100)
		}
		return
	}
	pos := int(math.Round(float64(root.AnimateTo("sub-pos", target, anim))))
	if pos != a.subPosSet {
		a.subPosSet = pos
		a.applySubPos(max(0, min(pos, 150)))
	}
}

func (a *demoApp) welcome(c *ui.Context, dragOver bool, l layout) {
	t := c.Theme()
	border, icon, iconColor, title := t.Border, iconFilm, t.TextMuted, "Drop a Video Here"
	scale := float32(1)
	if dragOver {
		border, icon, iconColor, title, scale = t.Accent, iconDrop, t.Accent, "Drop to Play", 1.03
	}
	card := ui.Column(c.Key("welcome")).Center().Gap(10).Padding(32, 40).Radius(20).
		MaxWidth(min(440, l.w-2*l.margin)).Border(1.5, border).BorderStyle(ui.BorderDashed).
		Transition(overlayTransition)
	card.AnimatePose(ui.Pose{Scale: scale}, motionPress)
	card.Children(func() {
		ui.Icon(c, icon).FontSize(44).TextColor(iconColor).ContentTransition(contentSwap)
		ui.Text(c, title).FontSize(20).Bold().TextColor(t.Text).TextAlign(ui.Center).ContentTransition(contentSwap)
		ui.Text(c, "MKV, MP4, WebM and more. Subtitles with the same name load on their own.").
			TextColor(t.TextMuted).TextAlign(ui.Center)
		ui.Row(c).Gap(10).AlignItems(ui.Center).Margin(8, 0, 0, 0).Children(func() {
			b := ui.PrimaryButton(c.Key("choose"), "Choose Video…").KeyShortcuts(ui.Cmd, ui.KeyO)
			if b.Clicked() {
				a.chooseVideo()
			}
			ui.Text(c, shortcutLabel("O")).FontSize(12).TextColor(t.TextMuted).FontFeatures("tnum")
		})
	})
}

func (a *demoApp) errorCard(c *ui.Context, s player.Snapshot, l layout) {
	reason := "This file can’t be played."
	if s.Err != nil {
		reason = friendlyError(s.Err)
	}
	ui.Column(c.Key("error")).Center().Gap(8).Padding(24, 28).Radius(18).
		MaxWidth(min(440, l.w-2*l.margin)).Background(hudSurface(c)).Border(1, hudHairline).
		Shadow(0, 12, 40, 0, hudShadow).Transition(overlayTransition).Children(func() {
		ui.Icon(c, iconAlert).FontSize(32).TextColor(hudDanger)
		ui.Text(c, "Can’t Play This Video").FontSize(17).Bold().TextColor(hudText).TextAlign(ui.Center)
		ui.Text(c, mediaName("", a.target)).FontSize(13).TextColor(hudText).TextAlign(ui.Center).SingleLine().TruncateMiddle()
		ui.Text(c, reason).FontSize(13).TextColor(hudMuted).TextAlign(ui.Center)
		b := ui.PrimaryButton(c.Key("choose-other"), "Choose Another Video…").Margin(8, 0, 0, 0)
		if b.Clicked() {
			a.chooseVideo()
		}
	})
}

func (a *demoApp) loadingPill(c *ui.Context, s player.Snapshot) {
	label := "Loading…"
	if s.State != player.StateLoading {
		label = "Buffering…"
	}
	ui.Row(c.Key("loading")).Gap(10).AlignItems(ui.Center).Padding(10, 16).Radius(999).
		Background(hudSurface(c)).Border(1, hudHairline).Transition(loadingTransition).
		IgnoreInput(true).Children(func() {
		ui.Spinner(c).Size(16, 16)
		ui.Text(c, label).FontSize(13).TextColor(hudText).ContentTransition(contentSwap)
	})
}

// subtitleFontNotice uses the title's corner so the action stays reachable
// while the playback controls are hidden and leaves the subtitles in view.
func (a *demoApp) subtitleFontNotice(c *ui.Context, status player.SubtitleFontStatus, l layout) bool {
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
	ui.Row(c.Key("subtitle-font")).Absolute().Top(l.margin).Left(l.margin).
		MaxWidth(l.w-2*l.margin).AlignItems(ui.Center).Gap(10).Padding(6, 12).
		Radius(12).Background(hudSurface(c)).Border(1, hudHairline).Children(func() {
		if action == "" {
			ui.Spinner(c).Size(16, 16)
		}
		ui.Text(c, message).Shrink(1).FontSize(13).TextColor(hudText)
		if action != "" {
			label := fmt.Sprintf("%s (%.1f MB)", action, float64(player.SubtitleFontDownloadBytes)/1e6)
			if ui.PrimaryButton(c.Key("download-font"), label).MinHeight(l.button).Clicked() {
				a.run("", a.p.DownloadSubtitleFont, func(err error) { a.fail("Couldn’t download the subtitle font", err) })
			}
		}
	})
	return true
}

// titleBar names what plays in full screen, where the window's title bar
// that names it otherwise is out of sight.
func (a *demoApp) titleBar(c *ui.Context, s player.Snapshot, shown bool, l layout) {
	pose, anim := ui.Pose{}, motionChromeIn
	if !shown {
		pose, anim = ui.Pose{Y: -12, Fade: 1}, motionChromeOut
	}
	ui.Row(c.Key("title")).Absolute().Top(l.margin).Left(l.margin).MaxWidth(l.w*0.6).
		Padding(8, 14).Radius(12).Background(hudSurface(c)).Border(1, hudHairline).
		IgnoreInput(true).AccessHidden(!shown).AnimatePose(pose, anim).Children(func() {
		ui.Text(c, a.name(s)).FontSize(13).Bold().TextColor(hudText).
			SingleLine().TruncateMiddle().ContentTransition(contentSwap)
	})
}

func (a *demoApp) dropTarget(c *ui.Context, l layout) {
	ui.Column(c.Key("drop")).Absolute().Top(l.margin).Left(l.margin).Right(l.margin).Bottom(l.margin).
		Center().Gap(8).Padding(24).Radius(20).Background(scrim(c)).
		Border(2, c.Theme().Accent).BorderStyle(ui.BorderDashed).IgnoreInput(true).
		Transition(overlayTransition).Children(func() {
		ui.Icon(c, iconDrop).FontSize(36).TextColor(hudText)
		ui.Text(c, "Drop to Open").FontSize(18).Bold().TextColor(hudText)
		ui.Text(c, "A video replaces what’s playing. Subtitle files are added to it.").
			FontSize(13).TextColor(hudMuted).TextAlign(ui.Center)
	})
}

// nowPlaying names what plays when it has no picture, as music.
func (a *demoApp) nowPlaying(c *ui.Context, s player.Snapshot, l layout) {
	ui.Column(c.Key("now-playing")).Center().Gap(12).MaxWidth(min(480, l.w-2*l.margin)).
		Transition(overlayTransition).IgnoreInput(true).Children(func() {
		ui.Icon(c, iconMusic).FontSize(56).TextColor(hudMuted)
		ui.Text(c, a.name(s)).FontSize(20).Bold().TextColor(hudText).
			TextAlign(ui.Center).ContentTransition(contentSwap)
	})
}

// scrim darkens the picture under an overlay, opaque when the desktop
// asks for less transparency.
func scrim(c *ui.Context) ui.Color {
	if c.Preferences().ReduceTransparency {
		return ui.RGB(16, 16, 18)
	}
	return ui.RGBA(0, 0, 0, 0.6)
}

func (a *demoApp) toasts(c *ui.Context) {
	ui.ToastViewportBase(c, func(viewport ui.Element, toasts []ui.Toast) {
		viewport.Justify(ui.Start).AlignItems(ui.Center).Padding(16).Gap(8)
		for _, t := range toasts {
			tp := ui.ToastBase(c, t)
			tp.Root.Row().Gap(10).AlignItems(ui.Start).Padding(10, 14).Radius(14).MaxWidth(460).
				Background(hudSurface(c)).Border(1, hudHairline).Shadow(0, 10, 30, 0, hudShadow).
				Transition(toastTransition).Children(func() {
				if t.Type == "error" {
					ui.Icon(c, iconAlert).FontSize(18).TextColor(hudDanger)
				}
				ui.Column(c).Gap(2).Shrink(1).Children(func() {
					ui.Text(c, t.Title).FontSize(13).Bold().TextColor(hudText)
					if t.Description != "" {
						ui.Text(c, t.Description).FontSize(12).TextColor(hudMuted)
					}
				})
			})
		}
	})
}
