package main

import (
	"fmt"
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	player "github.com/arixbit/mygo-player"
)

// controlBar is the floating bar of playback controls: the seek bar above,
// volume on the left, transport in the middle, and what the media offers
// (speed, audio tracks, subtitles) with full screen on the right. Controls
// that the window has no room for, or that would do nothing for this media,
// are left out rather than squeezed or disabled.
func (a *demoApp) controlBar() {
	hidden := func() bool { return !a.chrome.Get() }
	ui.Row().Key("hud-wrap").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(margin),
		style.PaddingX(margin), style.Justify(style.Center)).PassThrough(true).Children(func() {
		hud := ui.Column().Key("hud").Direction(ui.LeftToRight).Style(style.Grow(1), style.MaxWidth(760), style.Padding(10, 14), style.Gap(4),
			style.Radius(18), style.Background(hudSurface), style.BorderWidth(1), style.BorderColor(hudHairline),
			style.Shadow(style.BoxShadow{Y: 10, Blur: 36, Color: hudShadow}), chromeMotion(a.chrome.Get, 12)).
			KeepFocus().IgnoreInput(hidden).AccessHidden(hidden).Label("Playback controls")
		hover := ui.NewSignal(false)
		hud.OnHover(hover.Set)
		ui.Watch(func() bool { return a.chrome.Get() && (hover.Get() || hud.FocusWithin()) }, func(hot, _ bool) {
			a.hudHot = hot
			a.updateChrome()
		})
		hud.Children(func() {
			ui.Show(func() bool { return a.state.Get().has }, func() {
				a.seekRow()
				ui.DynamicOn(a.buttons, a.buttonRow)
			})
		})
	})
}

func (a *demoApp) seekRow() {
	width := func() float32 { return pick(a.state.Get().duration >= time.Hour, 56, 40) }
	clock := style.Of(style.FontSize(12), style.FontFeatures("tnum"), style.TextColor(hudMuted), style.SingleLine(true))
	ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
		ui.Text(func() string { return formatClock(secs(a.position.Get()), a.state.Get().duration >= time.Hour) }).Style(clock, style.Width(width))
		a.seekBar()
		ui.Text(func() string {
			d := a.state.Get()
			if !d.canSeek {
				return ""
			}
			return formatRemaining(secs(a.position.Get()), d.duration)
		}).Style(clock, style.Width(func() float32 { return width() + 6 }), style.TextAlign(style.End))
	})
}

type seekMarkers struct {
	duration time.Duration
	chapters []player.Chapter
	cached   []player.CacheRange
}

const trackPad = 6

func (a *demoApp) seekBar() {
	ui.Box().Key("seek-wrap").Style(style.Grow(1), style.Height(20)).Children(func() {
		dur := func() float64 { return max(a.state.Get().duration.Seconds(), 0.001) }
		bar := ui.SliderBase(a.position, 0, dur).Key("seek").Style(style.Size(style.Fill), style.PaddingX(trackPad)).
			Label("Playback position").Disabled(func() bool { return !a.state.Get().canSeek })
		held, hover := ui.NewSignal(false), ui.NewSignal(false)
		px := ui.NewSignal(float32(0))
		bar.OnHover(hover.Set).OnPointerMove(func(x, y float32) { px.Set(x) })
		// OnPointer runs before SliderBase writes the new value. Capture
		// lasts off the bar too, up to the final exact seek.
		bar.OnPointer(func(e ui.PointerEvent) {
			if e.Button != 0 {
				return
			}
			px.Set(e.X)
			switch e.Kind {
			case ui.PointerPress:
				held.Set(true)
				a.poke()
			case ui.PointerRelease, ui.PointerCancel:
				held.Set(false)
				if a.scrubbing {
					a.scrubbing = false
					a.finishSeek()
				}
			}
		})
		bar.OnChange(func() {
			a.scrubPos = a.position.Peek()
			if !held.Peek() {
				a.finishSeek()
				return
			}
			a.scrubbing = true
			now := a.now()
			if now.Sub(a.lastScrubSeek) >= scrubSeekEvery {
				a.lastScrubSeek = now
				a.seekFast(a.scrubPos)
			}
			a.updateChrome()
		})
		hot := func() bool { return a.state.Get().canSeek && (hover.Get() || held.Get() || bar.Focused()) }
		frac := func() float32 {
			if !a.state.Get().canSeek {
				return 0
			}
			return float32(min(max(a.position.Get()/dur(), 0), 1))
		}
		drawTrack(bar, hot, frac, func() style.Color { return hudText }, a.seekData)
		ui.Show(func() bool { return a.state.Get().canSeek && (hover.Get() || held.Get()) }, func() {
			fraction := func() float32 {
				if held.Get() {
					return frac()
				}
				return min(max((px.Get()-trackPad)/max(1, bar.Bounds().W-2*trackPad), 0), 1)
			}
			x := func() float32 { return trackPad + (bar.Bounds().W-2*trackPad)*fraction() }
			ui.Text(func() string {
				at := secs(float64(fraction()) * dur())
				tip := formatClock(at, dur() >= 3600)
				if ch := chapterAt(a.seekData.Get().chapters, at); ch != "" {
					tip += " · " + ch
				}
				return tip
			}).Key("seek-tip").Style(style.Position(style.Absolute), style.Left(x), style.Bottom(24), style.TranslatePercent(-50, 0),
				style.Padding(3, 7), style.Radius(7), style.Background(tipSurface), style.FontSize(12), style.FontFeatures("tnum"),
				style.TextColor(hudText), style.SingleLine(true), tipTransition).IgnoreInput(true).AccessHidden(true)
		})
	})
}

func (a *demoApp) finishSeek() {
	a.holdUntil = a.now().Add(seekHold)
	a.seek(a.scrubPos)
	a.poke()
}

func chapterAt(chapters []player.Chapter, at time.Duration) string {
	var title string
	for _, ch := range chapters {
		if ch.Start <= at {
			title = ch.Title
		} else {
			break
		}
	}
	return title
}

func tipSurface() style.Color {
	c := ui.Current()
	if c.Preferences().ReduceTransparency {
		return style.RGB(20, 20, 24)
	}
	return style.RGBA(20, 20, 24, 0.92)
}

// Both sliders share the same track. Only the seek bar has cache ranges
// and chapter marks. Explicitly repaint when an input to Draw changes.
func drawTrack(bar ui.Element, hot func() bool, fraction func() float32, color func() style.Color, data *ui.Signal[seekMarkers]) {
	growth := ui.AnimateTo(func() float32 { return pick(hot(), 1, 0) }, motionTrack)
	var frac float32
	var fill style.Color
	ui.Effect(func() {
		growth.Get()
		frac, fill = fraction(), color()
		if data != nil {
			data.Get()
		}
		bar.Repaint()
	})
	bar.Draw(func(p *ui.Painter, r ui.Rect) {
		knob := growth.Peek()
		th := 4 + 2*knob

		const pad = trackPad
		var markers seekMarkers
		if data != nil {
			markers = data.Peek()
		}
		dur, cached, chapters := markers.duration.Seconds(), markers.cached, markers.chapters
		x0, w := r.X+pad, r.W-2*pad
		cy := r.Y + r.H/2
		p.Fill(ui.Rect{X: x0, Y: cy - th/2, W: w, H: th}, hudTrack, th/2)
		if dur > 0 {
			for _, cr := range cached {
				sf := float32(min(max(cr.Start.Seconds()/dur, 0), 1))
				ef := float32(min(max(cr.End.Seconds()/dur, 0), 1))
				if ef > sf {
					p.Fill(ui.Rect{X: x0 + w*sf, Y: cy - th/2, W: max(w*(ef-sf), th), H: th}, hudCache, th/2)
				}
			}
		}
		if frac > 0 {
			p.Fill(ui.Rect{X: x0, Y: cy - th/2, W: max(w*frac, th), H: th}, fill, th/2)
		}
		if dur > 0 {
			for _, ch := range chapters {
				if ch.Start <= 0 {
					continue
				}
				cf := float32(ch.Start.Seconds() / dur)
				if cf > 0.01 && cf < 0.99 {
					p.Fill(ui.Rect{X: x0 + w*cf - 1, Y: cy - th/2, W: 2, H: th}, style.RGBA(0, 0, 0, 0.55), 0)
				}
			}
		}
		if knob > 0.01 {
			d := 12 * knob
			p.Fill(ui.Rect{X: x0 + w*frac - d/2, Y: cy - d/2, W: d, H: d}, style.RGB(255, 255, 255), d/2)
		}
	})
}

// barFit decides which controls the bar has room for, giving up the least
// needed first: the volume slider (the mute button stays), the skip buttons
// (the arrow keys stay), then the speed button, which moves into the More
// menu, as does the audio track button last of all.
type barFit struct{ volume, skip, speed, audio bool }

func fitBar(l layout, audioMenu bool) barFit {
	b := l.button
	for _, f := range []barFit{{true, true, true, true}, {false, true, true, true}, {false, false, true, true}, {false, false, false, true}, {false, false, false, false}} {
		left := b
		if f.volume {
			left += 2 + 88
		}
		right := 3 * b // subtitles, more, full screen
		if audioMenu && f.audio {
			right += b
		}
		if f.speed {
			right += b + 16
		}
		center := b + 6
		if f.skip {
			center = 3*b + 6 + 12
		}
		if 2*max(left, right)+center+28 <= l.panelW {
			return f
		}
	}
	return barFit{}
}

type buttonLayout struct {
	barFit
	size float32
}

// Rebuild this row only across breakpoints, never for clock ticks.
func (a *demoApp) buttons() buttonLayout {
	l, d := newLayout(), a.state.Get()
	fit := fitBar(l, d.multiAudio)
	fit.audio = fit.audio && d.multiAudio
	fit.skip = fit.skip && d.canSeek
	return buttonLayout{fit, l.button}
}

func (a *demoApp) buttonRow(fit buttonLayout) {
	b := fit.size
	center := style.Align(style.Center)
	side := style.Of(center, style.Width(0), style.Grow(1))
	ui.Row().Style(center).Children(func() {
		ui.Row().Style(side, style.Gap(2)).Children(func() { a.volumeControls(b, fit.volume) })
		ui.Row().Style(style.Gap(6), center).Children(func() {
			if fit.skip {
				iconButton("back", iconBack, "Back 5 Seconds", "Back 5 seconds (←)", b, 20).KeyShortcuts(0, ui.KeyLeft).
					OnClick(func() { a.skip(a.p.Snapshot(), -skipStep) })
			}
			icon := func() *ui.SVG {
				d := a.state.Get()
				if d.ended {
					return iconReplay
				}
				if d.paused {
					return iconPlay
				}
				return iconPause
			}
			label := func() string {
				switch icon() {
				case iconReplay:
					return "Replay"
				case iconPlay:
					return "Play"
				}
				return "Pause"
			}
			iconButton("play", icon, label, func() string { return label() + " (Space)" }, b+6, 24).
				Ref(&a.play).KeyShortcuts(0, ui.KeySpace).OnClick(a.togglePlay)
			if fit.skip {
				iconButton("forward", iconForward, "Forward 5 Seconds", "Forward 5 seconds (→)", b, 20).KeyShortcuts(0, ui.KeyRight).
					OnClick(func() { a.skip(a.p.Snapshot(), skipStep) })
			}
		})
		ui.Row().Style(side, style.Justify(style.End)).Children(func() {
			if fit.speed {
				a.speedMenu(b)
			}
			if fit.audio {
				a.audioMenu(b)
			}
			a.subtitleMenu(b)
			a.moreMenu(fit)
			icon := func() *ui.SVG {
				if a.state.Get().full {
					return iconExitFullScreen
				}
				return iconEnterFullScreen
			}
			label := func() string {
				if a.state.Get().full {
					return "Exit Full Screen"
				}
				return "Full Screen"
			}
			iconButton("fullscreen", icon, label, func() string { return label() + " (F)" }, b, 18).KeyShortcuts(0, ui.KeyF).OnClick(a.toggleFullScreen)
		})
	})
}

func (a *demoApp) volumeControls(size float32, slider bool) {
	icon := func() *ui.SVG {
		if a.state.Get().muted || a.level.Get() <= 0 {
			return iconVolumeMuted
		}
		if a.level.Get() < 50 {
			return iconVolumeLow
		}
		return iconVolumeHigh
	}
	label := func() string {
		if icon() == iconVolumeMuted {
			return "Unmute"
		}
		return "Mute"
	}
	iconButton("mute", icon, label, func() string { return label() + " (M)" }, size, 20).KeyShortcuts(0, ui.KeyM).
		OnClick(func() { a.toggleMute(a.p.Snapshot(), a.now()) })
	if !slider {
		return
	}
	hover, held := ui.NewSignal(false), ui.NewSignal(false)
	bar := ui.SliderBase(a.level, 0, 100).Key("volume").Style(style.Width(88), style.Height(20), style.PaddingX(trackPad)).Label("Volume")
	bar.OnHover(hover.Set).OnPointer(func(e ui.PointerEvent) {
		if e.Button != 0 {
			return
		}
		switch e.Kind {
		case ui.PointerPress:
			a.volTarget = a.level.Peek()
			a.volDragging = true
		case ui.PointerRelease, ui.PointerCancel:
			a.volDragging = false
		default:
			return
		}
		held.Set(a.volDragging)
		a.poke()
	}).OnChange(func() { a.setVolume(a.p.Snapshot(), a.level.Peek(), a.now()); a.poke() })
	ui.OnCleanup(func() { a.volDragging = false })
	fill := ui.AnimateColorTo(func() style.Color {
		if a.state.Get().muted && !held.Get() {
			return hudMuted
		}
		return hudText
	}, motionHover)
	drawTrack(bar, func() bool { return hover.Get() || held.Get() || bar.Focused() }, func() float32 { return float32(a.level.Get() / 100) }, fill.Get, nil)
}

func (a *demoApp) speedMenu(size float32) {
	c := ui.Current()
	b := hudButton("speed", "Playback Speed", "Playback speed", size).Style(style.PaddingX(10))
	color := ui.AnimateColorTo(func() style.Color {
		if math.Abs(a.state.Get().speed-1) > 0.001 {
			return c.Theme().Accent
		}
		return hudText
	}, motionHover)
	b.Children(func() {
		ui.Text(func() string { return speedLabel(a.state.Get().speed) }).Style(style.FontSize(13), style.FontWeight(style.Bold), style.FontFeatures("tnum"),
			style.SingleLine(true), style.TextColor(color.Get)).ContentTransition(numericSwap)
	})
	b.PopoverMenuButton(func(m *ui.Menu) { a.speedItems(m, a.state.Get().speed) }, menuOptions(a.speedOpen))
}

// speedName names a speed in menus: "Normal" for 1×.
func speedName(rate float64) string {
	if math.Abs(rate-1) < 0.001 {
		return "Normal"
	}
	return speedLabel(rate)
}

// nextSpeed is the speed after rate in the menu's list, wrapping around.
func nextSpeed(rate float64) float64 {
	for _, spd := range speeds {
		if spd > rate+0.001 {
			return spd
		}
	}
	return speeds[0]
}

func (a *demoApp) speedItems(m *ui.Menu, speed float64) {
	for _, spd := range speeds {
		name := speedName(spd)
		m.Item(name).ID(fmt.Sprintf("speed-%g", spd)).Checked(math.Abs(speed-spd) < 0.001).OnClick(func() {
			a.setSpeed(spd)
		})
	}
}

// moreMenu holds what has no button of its own: choosing another video,
// which touch has no shortcut or drop for, and the speed and audio tracks
// when the bar is too narrow for their buttons.
func (a *demoApp) moreMenu(fit buttonLayout) {
	b := iconButton("more", iconMore, "More", "More", fit.size, 20)
	b.PopoverMenuButton(func(m *ui.Menu) {
		d, l := a.state.Get(), newLayout()
		speed := !fit.speed
		var audio []player.Track
		if !fit.audio && d.multiAudio {
			audio = filterByType(a.tracks.Get(), player.TrackAudio)
		}
		m.Item("Choose Video…").ID("more-open").Shortcut(ui.Cmd, ui.KeyO).OnClick(func() {
			a.chooseVideo()
		})
		// No submenus: a narrow window has no room beside the menu for one
		// to open. Sections of choices where the window is tall enough,
		// else one row each that steps to the next choice.
		if l.h >= 480 {
			if speed {
				m.Separator()
				m.Item("Playback Speed").ID("more-speed").Disabled(true)
				a.speedItems(m, d.speed)
			}
			if len(audio) > 0 {
				m.Separator()
				m.Item("Audio Track").ID("more-audio").Disabled(true)
				trackItems(m, audio, "aid", true, a.selectAudio)
			}
			return
		}
		if speed || len(audio) > 0 {
			m.Separator()
		}
		if speed {
			m.Item("Speed: " + speedName(d.speed)).ID("more-speed-next").OnClick(func() {
				a.setSpeed(nextSpeed(d.speed))
			})
		}
		if len(audio) > 0 {
			names := trackNames(audio)
			cur := 0
			for i, tr := range audio {
				if tr.Selected {
					cur = i
				}
			}
			m.Item("Audio: " + names[cur]).ID("more-audio-next").OnClick(func() {
				a.selectAudio(audio[(cur+1)%len(audio)].ID)
			})
		}
	}, menuOptions(a.moreOpen))
}

func (a *demoApp) audioMenu(size float32) {
	b := iconButton("audio", iconAudioTrack, "Audio Track", "Audio track", size, 20)
	b.PopoverMenuButton(func(m *ui.Menu) {
		trackItems(m, filterByType(a.tracks.Get(), player.TrackAudio), "aid", true, a.selectAudio)
	}, menuOptions(a.audioOpen))
}

func trackItems(m *ui.Menu, tracks []player.Track, prefix string, showSelected bool, selectTrack func(int64)) {
	names := trackNames(tracks)
	for i, tr := range tracks {
		m.Item(names[i]).ID(fmt.Sprintf("%s-%d", prefix, tr.ID)).Checked(showSelected && tr.Selected).OnClick(func() {
			selectTrack(tr.ID)
		})
	}
}

func (a *demoApp) subtitleMenu(size float32) {
	icon := func() *ui.SVG {
		if a.state.Get().subtitles {
			return iconSubtitlesOn
		}
		return iconSubtitlesOff
	}
	b := iconButton("subtitles", icon, "Subtitles", "Subtitles (C)", size, 20).KeyShortcuts(0, ui.KeyC)
	b.PopoverMenuButton(func(m *ui.Menu) {
		subs := filterByType(a.tracks.Get(), player.TrackSub)
		if len(subs) > 0 {
			on := a.state.Get().subtitles
			m.Item("Off").ID("sid-off").Checked(!on).OnClick(func() {
				s := a.p.Snapshot()
				if a.subtitlesShown(s, a.now()) {
					a.toggleSubtitles(s, a.now())
				}
			})
			trackItems(m, subs, "sid", on, func(id int64) { a.selectSubtitles(id, a.now()) })
			m.Separator()
		}
		m.Item("Add Subtitles…").ID("sid-add").OnClick(a.chooseSubtitles)
	}, menuOptions(a.subOpen))
}

func menuOptions(open *ui.Signal[bool]) ui.PopoverMenuButtonOptions {
	ui.OnCleanup(func() { open.Set(false) })
	return ui.PopoverMenuButtonOptions{
		Placement: ui.Placement{Side: ui.SideTop, Align: style.End},
		Open:      open,
		Panel:     style.Of(popoverTransition, style.MinWidth(180), style.Shadow(style.BoxShadow{Y: 6, Blur: 20, Color: style.RGBA(0, 0, 0, 0.18)})),
		Item:      style.Padding(6, 8),
		Separator: style.Margin(4, 8),
	}
}

func hudButton[L, T ui.StringValue](key string, label L, tip T, size float32) ui.Element {
	hover, press := ui.NewSignal(false), ui.NewSignal(false)
	bg := ui.AnimateColorTo(func() style.Color {
		if press.Get() {
			return hudPressed
		}
		if hover.Get() {
			return hudHover
		}
		return transparent
	}, motionHover)
	scale := ui.AnimateTo(func() float32 { return pick(press.Get(), 0.9, 1) }, motionPress)
	return ui.ButtonBase().Key(key).Style(style.Height(size), style.MinWidth(size), style.Radius(size/2),
		style.Align(style.Center), style.Justify(style.Center), style.Background(bg.Get), style.TextColor(hudText), style.Scale(scale.Get)).
		Label(label).Tooltip(tip).OnHover(hover.Set).OnPress(press.Set)
}

func iconButton[I ui.SVGValue, L, T ui.StringValue](key string, icon I, label L, tip T, size, iconSize float32) ui.Element {
	b := hudButton(key, label, tip, size).Style(style.Width(size))
	b.Children(func() { ui.Icon(icon).Style(style.FontSize(iconSize)).ContentTransition(contentSwap) })
	return b
}

func pick(cond bool, yes, no float32) float32 {
	if cond {
		return yes
	}
	return no
}

func secs(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }
