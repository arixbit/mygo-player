package main

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// The player's motion language. Every state change in the UI uses one of
// these tokens, so the same kind of change always moves the same way:
//
//   - Things the user does over and over (hover, press, icon swaps, values
//     changing) are the fastest and lightest.
//   - Chrome (the control bar, the cursor, subtitles making room) comes in
//     quickly and leaves slowly, so it never feels like it was snatched away.
//   - Overlays (the welcome card, loading, errors, drop target, toasts) fade
//     and scale a few percent from where they sit, explaining that they
//     belong to the stage rather than flying in from elsewhere.
//
// Positions and scales snap while the desktop asks for less motion (MyGo
// does this for every Animation/Transition); fades and colors still ease,
// which is what Apple's guidelines recommend. Values that only fade are
// marked NonMotion so they keep easing too.
var (
	// easeOutSoft decelerates like UIKit's default spring without bounce:
	// quick to respond, gentle to settle.
	easeOutSoft = ui.CubicBezier(0.2, 0.8, 0.2, 1)
	// easeInOutSoft is used for things leaving on their own (not in
	// response to a press), which should not draw attention.
	easeInOutSoft = ui.CubicBezier(0.4, 0, 0.2, 1)

	// motionHover tints a control under the pointer.
	motionHover = ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut, Oklab: true, NonMotion: true}
	// motionPress squeezes a control while pressed and springs it back; a
	// spring keeps its velocity when clicked again mid-flight.
	motionPress = ui.Animation{Spring: ui.SpringOptions{Duration: 220 * time.Millisecond, Bounce: 0.15}}
	// motionTrack grows the seek and volume tracks under the pointer.
	motionTrack = ui.Animation{Spring: ui.SpringOptions{Duration: 200 * time.Millisecond}}

	// motionChromeIn and motionChromeOut show and hide the control bar.
	motionChromeIn  = ui.Animation{Duration: 200 * time.Millisecond, Ease: easeOutSoft}
	motionChromeOut = ui.Animation{Duration: 360 * time.Millisecond, Ease: easeInOutSoft}

	// motionStage cross-fades the stage between the welcome screen and the
	// video, and fades the picture in once its first frame is ready.
	motionStage = ui.Animation{Duration: 280 * time.Millisecond, Ease: easeOutSoft, NonMotion: true}

	// contentSwap swaps an icon or a label in place (play ⇄ pause, volume
	// levels, subtitles on/off): the old one shrinks away as the new grows.
	contentSwap = ui.ContentTransition{Animation: ui.Animation{Spring: ui.SpringOptions{Duration: 240 * time.Millisecond}}}
)

// Numeric transitions infer the direction from the old and new digits.
var numericSwap = ui.ContentTransition{Numeric: true, Animation: contentSwap.Animation}

func overlayMotion(anim ui.Animation, exit time.Duration, enterPose, exitPose style.Transform, flip bool) style.Attr {
	return style.Of(style.Enter(style.Opacity(0), style.Pose(enterPose)), style.Exit(style.Opacity(0), style.Pose(exitPose)),
		ui.Animate(&ui.Transition{Animation: anim, ExitDuration: exit, ExitDelay: -1, ExitEase: ui.EaseIn, Flip: flip,
			Pose: true, Opacity: true, Colors: true, Size: true, Position: true, Shadow: true}))
}

var (
	overlayTransition = overlayMotion(ui.Animation{Duration: 220 * time.Millisecond, Ease: easeOutSoft}, 160*time.Millisecond,
		style.Transform{Scale: 0.96}, style.Transform{Scale: 0.98}, false)
	// Brief stalls should not flash the spinner.
	loadingTransition = overlayMotion(ui.Animation{Duration: 220 * time.Millisecond, Ease: easeOutSoft, Delay: 300 * time.Millisecond}, 160*time.Millisecond,
		style.Transform{Scale: 0.9}, style.Transform{Scale: 0.96}, false)
	popoverTransition = overlayMotion(ui.Animation{Duration: 180 * time.Millisecond, Ease: easeOutSoft}, 120*time.Millisecond,
		style.Transform{Scale: 0.95, Y: 6}, style.Transform{Scale: 0.97, Y: 3}, true)
	toastTransition = overlayMotion(ui.Animation{Spring: ui.SpringOptions{Duration: 320 * time.Millisecond, Bounce: 0.05}}, 160*time.Millisecond,
		style.Transform{Y: -12, Scale: 0.98}, style.Transform{Y: -6, Scale: 0.98}, false)
	// Keep the preview directly under the pointer.
	tipTransition = style.Of(style.Enter(style.Opacity(0), style.Translate(0, 4), style.Scale(0.96)),
		style.Exit(style.Opacity(0), style.Translate(0, 2), style.Scale(0.98)),
		ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut}, ExitDuration: 100 * time.Millisecond, Colors: true, Pose: true, Opacity: true}))
)

// The title and controls move in opposite directions as they fade.
func chromeMotion(shown func() bool, offset float32) style.Attr {
	visible := ui.Animate(&ui.Transition{Animation: motionChromeIn, Opacity: true, Pose: true})
	hidden := style.Of(style.Opacity(0), style.Translate(0, offset),
		ui.Animate(&ui.Transition{Animation: motionChromeOut, Opacity: true, Pose: true}))
	return style.Dynamic(func() style.Attr {
		if shown() {
			return visible
		}
		return hidden
	})
}
