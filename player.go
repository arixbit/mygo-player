package player

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/egoist/mygo/native"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/mygo-player/internal/mpv"
)

// ErrClosed is returned when operations are invoked on a closed Player.
var ErrClosed = errors.New("player: closed")

type frameRenderer interface {
	SetViewportSize(w, h int) bool
	SetVideoSize(w, h int)
	RequestRedraw()
	FramesRendered() uint64
	FrameSize() (w, h int)
	ImageSource() ui.ImageSource
	Close()
}

type colorSpaceSetter interface {
	SetColorSpace(matrix ui.YUVMatrix, known, fullRange bool)
}

type maxSWDimSetter interface {
	SetMaxSWRenderDim(maxDim int)
}

type surfaceInvalidator interface {
	MarkSurfaceDirty()
}

type platformViewProvider interface {
	PlatformView() ui.PlatformView
}

// backgroundController is implemented by GPU renderers whose platform (iOS)
// forbids GPU submissions in the background and invalidates active hardware
// decoder sessions (e.g. VideoToolbox kVTInvalidSessionErr -12903) across
// background transitions.
type backgroundController interface {
	SetBackground(bg bool)
}

func (p *Player) markVisualDirty() {
	p.visualGen.Add(1)
	if inv, ok := p.renderer.(surfaceInvalidator); ok {
		inv.MarkSurfaceDirty()
	}
}

// Property observation userdata tokens.
const (
	propPause uint64 = iota + 1
	propTimePos
	propDuration
	propVolume
	propMute
	propSpeed
	propEOFReached
	propPausedForCache
	propSeeking
	propVideoDW
	propVideoDH
	propVideoRotation
	propHWDecCurrent
	propAID
	propSID
	propSubVisibility
	propSecondarySID
	propSecondarySubVis
	propTrackListCount
	propMediaTitle
	propSubDelay
	propAudioDelay
	propSubScale
	propSubPos
	propVideoRotate
	propPanscan
	propSeekable
	propChapter
	propChapterListCount
	propCacheDuration
	propColorMatrix
	propColorLevels
)

// posNotifyInterval throttles OnStateChange and view repaints caused
// solely by time-pos or cache updates. Snapshot().Position is still updated on
// every libmpv time-pos event; state changes and seeks notify immediately, and
// a throttled trailing update is always flushed so the last position is shown.
const posNotifyInterval = 100 * time.Millisecond

const cacheRangesRefreshInterval = 250 * time.Millisecond

const defaultReconnectLavfOpts = "reconnect=1,reconnect_streamed=1,reconnect_delay_max=5"

type observedProp struct {
	id     uint64
	name   string
	format mpv.Format
}

// observedProperties lists every libmpv property mirrored into Snapshot.
var observedProperties = []observedProp{
	{propPause, "pause", mpv.FormatFlag},
	{propTimePos, "time-pos", mpv.FormatDouble},
	{propDuration, "duration", mpv.FormatDouble},
	{propVolume, "volume", mpv.FormatDouble},
	{propMute, "mute", mpv.FormatFlag},
	{propSpeed, "speed", mpv.FormatDouble},
	{propEOFReached, "eof-reached", mpv.FormatFlag},
	{propPausedForCache, "paused-for-cache", mpv.FormatFlag},
	{propSeeking, "seeking", mpv.FormatFlag},
	{propVideoDW, "video-params/dw", mpv.FormatInt64},
	{propVideoDH, "video-params/dh", mpv.FormatInt64},
	// The display dimensions above precede file metadata and user rotation.
	{propVideoRotation, "video-params/rotate", mpv.FormatInt64},
	{propHWDecCurrent, "hwdec-current", mpv.FormatString},
	{propAID, "aid", mpv.FormatString},
	{propSID, "sid", mpv.FormatString},
	{propSubVisibility, "sub-visibility", mpv.FormatFlag},
	{propSecondarySID, "secondary-sid", mpv.FormatString},
	{propSecondarySubVis, "secondary-sub-visibility", mpv.FormatFlag},
	{propTrackListCount, "track-list/count", mpv.FormatInt64},
	{propMediaTitle, "media-title", mpv.FormatString},
	{propSubDelay, "sub-delay", mpv.FormatDouble},
	{propAudioDelay, "audio-delay", mpv.FormatDouble},
	{propSubScale, "sub-scale", mpv.FormatDouble},
	{propSubPos, "sub-pos", mpv.FormatDouble},
	// Keep receiving invalidations when rapid changes return to the last
	// observed value. SetVideoRotate also writes the snapshot synchronously.
	{propVideoRotate, "video-rotate", mpv.FormatNone},
	{propPanscan, "panscan", mpv.FormatDouble},
	{propSeekable, "seekable", mpv.FormatFlag},
	{propChapter, "chapter", mpv.FormatInt64},
	{propChapterListCount, "chapter-list/count", mpv.FormatInt64},
	{propCacheDuration, "demuxer-cache-duration", mpv.FormatDouble},
	{propColorMatrix, "video-out-params/colormatrix", mpv.FormatString},
	{propColorLevels, "video-out-params/colorlevels", mpv.FormatString},
}

// Player manages a libmpv playback instance rendered into MyGo's native UI
// scene graph (zero-copy native.Texture on macOS; double-buffered ui.Bitmap on
// Windows). Its methods are safe to call from any goroutine.
type Player struct {
	client   *mpv.Client
	tex      *native.Texture
	renderer frameRenderer

	opts            Options
	defaultHeaders  map[string]string
	defaultUA       string
	defaultReferrer string
	activeHeaders   map[string]string // guarded by cmdMu
	activeUA        string            // guarded by cmdMu
	activeReferrer  string            // guarded by cmdMu
	httpsBridge     *httpsBridge      // guarded by cmdMu
	download        atomic.Pointer[downloadMeter]

	subtitleFonts *subtitleFontSupport

	keepOpen         bool
	networkReconnect bool
	customLavfOpts   bool
	power            *powerGuard

	cmdMu           sync.Mutex // serializes open/close/option mutation with mpv
	closing         atomic.Bool
	closed          atomic.Bool
	configuredHWDec HWDecMode       // guarded by cmdMu; initial or SetHWDec mode
	autoFallback    bool            // guarded by cmdMu; only for the Windows default
	fellBack        bool            // guarded by cmdMu; restore auto-copy on next Open
	fallbackPending bool            // event loop only; waiting for hwdec-current after a Windows fallback
	bgDesired       atomic.Bool     // true while app is suspended in background
	needsHWDecReset atomic.Bool     // forces hardware decoder reinit on foreground resume
	iosSeekQueued   atomic.Bool     // a user seek has not yet reached mpv's play loop
	hwdecSuspended  bool            // guarded by cmdMu; true when hwdec was temporarily set to "no"
	savedHWDec      string          // guarded by cmdMu; hwdec mode to restore on foreground resume
	lastTarget      string          // guarded by cmdMu; reloaded by Play after keep-open=no EOF
	pendingEntry    int64           // guarded by cmdMu; awaiting this loadfile's START_FILE
	ssCache         screenshotCache // guarded by cmdMu; cleared on visual mutation/play/close
	statsMeta       statsMetaCache  // guarded by cmdMu; invalidated by statsMetaGen

	visualGen    atomic.Uint64 // bumped on any visual/playback/property mutation
	statsMetaGen atomic.Uint64 // bumped on any file/track/hwdec/reconfig mutation

	eventDone chan struct{}
	// releaseReady is closed by Close once the renderer is released, so the
	// mpv handle can be destroyed (render context must be freed first).
	releaseReady chan struct{}
	destroyOnce  sync.Once
	eventGID     atomic.Uint64 // goroutine ID of eventLoop

	// time-pos and cache notification throttling (see posNotifyInterval).
	lastNotify       atomic.Int64             // UnixNano of the last notifyUI
	lastCacheRefresh atomic.Int64             // UnixNano of the last demuxer-cache-state query
	posForce         atomic.Bool              // next time-pos notifies immediately (seek/open)
	posPending       atomic.Bool              // a throttled time-pos update awaits flushing
	renderNotice     atomic.Pointer[Snapshot] // delivered on the event loop
	videoAxesSwapped atomic.Bool              // effective rotation includes file metadata

	mu             sync.RWMutex
	bridgeToken    string // guarded by mu; excluded from user-facing titles and track names
	snap           Snapshot
	snapGen        atomic.Uint64            // seqlock guarding snapPtr + posNano pair
	snapPtr        atomic.Pointer[Snapshot] // lock-free RCU copy of snap
	posNano        atomic.Int64             // atomic mirror of snap.Position (0-alloc time-pos updates)
	fileLoaded     bool
	eofNotified    bool // OnEndFile already delivered for the current file's EOF
	colorMatrixStr string
	colorLevelsStr string
	viewID         uint64
	invalidate     func()
}

var platformInitLog func() (prefix, message string)

// New creates and initializes a libmpv Player integrated with MyGo's UI.
func New(opts ...Options) (*Player, error) {
	var opt Options
	if len(opts) > 0 {
		opt = opts[0]
	}

	client, err := mpv.Create()
	if err != nil {
		return nil, err
	}

	ok := false
	defer func() {
		if !ok {
			client.TerminateDestroy()
		}
	}()

	// Required base configuration for embedded libmpv rendering in MyGo.
	keepOpen := true
	if opt.KeepOpen != nil {
		keepOpen = *opt.KeepOpen
	}
	networkReconnect := true
	if opt.NetworkReconnect != nil {
		networkReconnect = *opt.NetworkReconnect
	}
	preventSleep := true
	if opt.PreventSleep != nil {
		preventSleep = *opt.PreventSleep
	}
	pauseOnLock := true
	if opt.PauseOnLockScreen != nil {
		pauseOnLock = *opt.PauseOnLockScreen
	}
	hwdec := opt.HWDec
	if hwdec == "" {
		hwdec = defaultHWDec()
	}
	// Volume <= 0 means "default" (100) even with StartMuted, so unmuting a
	// muted-at-start player is audible; muting is applied via mute=yes.
	vol := opt.Volume
	if vol <= 0 {
		vol = 100
	}
	subCodepage := strings.TrimSpace(opt.SubtitleCodepage)
	if subCodepage == "" {
		subCodepage = "auto"
	}

	baseOpts := append([][2]string{}, defaultVOOptions()...)
	baseOpts = append(baseOpts,
		[2]string{"vid", "auto"},
		[2]string{"idle", "yes"},
		[2]string{"config", "no"},
		[2]string{"osd-level", "0"},
		[2]string{"input-default-bindings", "no"},
		[2]string{"input-vo-keyboard", "no"},
		[2]string{"sub-auto", "fuzzy"},
		[2]string{"sub-codepage", subCodepage},
		[2]string{"audio-pitch-correction", "yes"},
		[2]string{"hwdec", string(hwdec)},
		[2]string{"volume", strconv.FormatFloat(vol, 'f', 2, 64)},
	)
	if useHTTPSBridge {
		// The HLS demuxer sees a fast loopback connection. Avoid fetching
		// a second segment for every rendition before track selection.
		baseOpts = append(baseOpts, [2]string{"demuxer-lavf-o", "http_multiple=0"})
	}
	if keepOpen {
		baseOpts = append(baseOpts, [2]string{"keep-open", "yes"})
	} else {
		baseOpts = append(baseOpts, [2]string{"keep-open", "no"})
	}
	if opt.StartMuted {
		baseOpts = append(baseOpts, [2]string{"mute", "yes"})
	}
	if opt.Loop {
		baseOpts = append(baseOpts, [2]string{"loop-file", "inf"})
	}
	if langs := joinLangList(opt.PreferredAudioLangs); langs != "" {
		baseOpts = append(baseOpts, [2]string{"alang", langs})
	}
	if langs := joinLangList(opt.PreferredSubLangs); langs != "" {
		baseOpts = append(baseOpts, [2]string{"slang", langs})
	}
	ao := opt.AudioOutput
	if ao == "" {
		ao = defaultAudioOutput()
	}
	if ao != "" {
		baseOpts = append(baseOpts, [2]string{"ao", ao})
	}
	for _, kv := range baseOpts {
		if err := client.SetOptionString(kv[0], kv[1]); err != nil {
			return nil, fmt.Errorf("player: set option %s=%s: %w", kv[0], kv[1], err)
		}
	}

	// Best-effort disable built-in Lua script options when libmpv is built with
	// Lua enabled; minimal Lua-less libmpv builds return ErrOptionNotFound.
	if err := setBestEffortOptions(client, [][2]string{{"osc", "no"}, {"ytdl", "no"}}); err != nil {
		return nil, err
	}

	// Apply video quality / HDR tone-mapping preset (GPU-only options are
	// ignored cleanly on GL-less builds, and ExtraOptions below can override).
	if err := applyQualityProfile(client, opt.Quality); err != nil {
		return nil, err
	}

	// Apply extra options sorted for deterministic ordering.
	customLavfOpts := false
	if len(opt.ExtraOptions) > 0 {
		keys := slices.Sorted(maps.Keys(opt.ExtraOptions))
		for _, k := range keys {
			if k == "stream-lavf-o" {
				customLavfOpts = true
			}
			if k == "hwdec" {
				hwdec = HWDecMode(opt.ExtraOptions[k])
			}
			if err := client.SetOptionString(k, opt.ExtraOptions[k]); err != nil {
				return nil, fmt.Errorf("player: set extra option %s: %w", k, err)
			}
		}
	}

	fontSupport := newSubtitleFontSupport(opt, baseOpts)
	logLevel := opt.LogLevel
	if fontSupport != nil && fontSupport.hostLogLimit < 40 {
		logLevel = "info"
	}
	if logLevel != "" {
		if err := client.RequestLogMessages(logLevel); err != nil {
			return nil, fmt.Errorf("player: request log messages: %w", err)
		}
	}
	if opt.OnLog != nil && platformInitLog != nil {
		if pref, msg := platformInitLog(); msg != "" {
			opt.OnLog("info", pref, msg)
		}
	}

	if err := client.Initialize(); err != nil {
		return nil, fmt.Errorf("player: initialize libmpv: %w", err)
	}

	p := &Player{
		client:           client,
		subtitleFonts:    fontSupport,
		opts:             opt,
		keepOpen:         keepOpen,
		networkReconnect: networkReconnect,
		customLavfOpts:   customLavfOpts,
		configuredHWDec:  hwdec,
		autoFallback:     runtime.GOOS == "windows" && opt.HWDec == "" && opt.ExtraOptions["hwdec"] == "",
		releaseReady:     make(chan struct{}),
		defaultHeaders:   maps.Clone(opt.HTTPHeaders),
		defaultUA:        opt.UserAgent,
		defaultReferrer:  opt.Referrer,
		activeHeaders:    maps.Clone(opt.HTTPHeaders),
		activeUA:         opt.UserAgent,
		activeReferrer:   opt.Referrer,
		eventDone:        make(chan struct{}),
		snap: Snapshot{
			State:               StateIdle,
			Volume:              vol,
			Muted:               opt.StartMuted,
			Speed:               1.0,
			SubVisible:          true,
			SecondarySubVisible: true,
			SubScale:            1.0,
			SubPos:              100,
			Chapter:             -1,
		},
	}

	tex, renderer, err := newRenderer(client, p.notifyFrame, p.reportRenderError)
	if err != nil {
		return nil, err
	}
	p.tex = tex
	p.renderer = renderer
	if opt.MaxSWRenderDim != 0 {
		if capSetter, ok := renderer.(maxSWDimSetter); ok {
			capSetter.SetMaxSWRenderDim(opt.MaxSWRenderDim)
		}
	}

	if err := p.applyHTTPConfig(p.defaultHeaders, p.defaultUA, p.defaultReferrer); err != nil {
		renderer.Close()
		return nil, err
	}

	if err := p.observeProperties(); err != nil {
		renderer.Close()
		return nil, err
	}

	p.power = newPowerGuard(defaultPowerHooks, preventSleep, pauseOnLock, p.pauseIfPlaying)
	if bg, ok := renderer.(backgroundController); ok {
		p.power.watchBackground(
			p.onBackgroundResignActive,
			func() { p.onBackgroundSuspend(bg) },
			func() { p.onBackgroundResume(bg) },
		)
	}
	p.mu.Lock()
	p.publishSnapLocked()
	p.mu.Unlock()

	ok = true
	go p.eventLoop()
	return p, nil
}

func (p *Player) observeProperties() error {
	for _, o := range observedProperties {
		if err := p.client.ObserveProperty(o.id, o.name, o.format); err != nil {
			return fmt.Errorf("player: observe %s: %w", o.name, err)
		}
	}
	return nil
}

// Texture returns the zero-copy GPU native.Texture on macOS, or nil on
// platforms that present frames through ui.Bitmap (such as Windows). Prefer
// View(p) or ImageSource() for cross-platform UI rendering.
func (p *Player) Texture() *native.Texture {
	if p == nil {
		return nil
	}
	return p.tex
}

// ImageSource returns the ui.ImageSource for the current video frame
// (*native.Texture on macOS/iOS, *ui.Bitmap on Windows/Linux, or nil on
// platforms that render directly via a native platform view such as Android).
// Call it on the UI thread (typically via View(p)).
func (p *Player) ImageSource() ui.ImageSource {
	if p == nil || p.renderer == nil {
		return nil
	}
	return p.renderer.ImageSource()
}

func (p *Player) platformView() ui.PlatformView {
	if p == nil || p.renderer == nil {
		return nil
	}
	if pv, ok := p.renderer.(platformViewProvider); ok {
		return pv.PlatformView()
	}
	return nil
}

// FrameSize returns the pixel dimensions of the most recently rendered video
// frame on any supported platform.
func (p *Player) FrameSize() (width, height int) {
	if p == nil || p.renderer == nil {
		return 0, 0
	}
	return p.renderer.FrameSize()
}

// SetRenderSize sets the physical viewport in pixels. By default, image-backed
// renderers cap the longest side at the video's longest side before compositing.
// Pass (0, 0) to revert to the video's native resolution.
func (p *Player) SetRenderSize(width, height int) {
	if p == nil || p.closed.Load() || p.renderer == nil {
		return
	}
	if p.renderer.SetViewportSize(width, height) {
		p.visualGen.Add(1)
	}
}

// SetMaxSWRenderDim updates the longest-side pixel cap used by software
// renderers (Windows/Linux) while preserving the viewport aspect ratio.
// 0 uses the video's longest side (1920 until known), >0 sets an explicit
// pixel limit; <0 disables capping. It is a no-op on GPU-rendered platforms.
func (p *Player) SetMaxSWRenderDim(maxDim int) {
	if p == nil || p.closed.Load() || p.renderer == nil {
		return
	}
	if capSetter, ok := p.renderer.(maxSWDimSetter); ok {
		capSetter.SetMaxSWRenderDim(maxDim)
	}
}

// FramesRendered returns the total number of video frames rendered since creation.
func (p *Player) FramesRendered() uint64 {
	if p == nil || p.renderer == nil {
		return 0
	}
	return p.renderer.FramesRendered()
}

// publishSnapLocked publishes an immutable snapshot pointer for lock-free reads.
// Caller must hold p.mu (or be in New before exposing p).
func (p *Player) publishSnapLocked() {
	p.snapGen.Add(1)
	cp := p.snap
	p.posNano.Store(int64(cp.Position))
	p.snapPtr.Store(&cp)
	p.snapGen.Add(1)
}

// loadSnap returns the latest immutable Snapshot without taking p.mu on the
// steady-state path. Callers must NOT mutate the returned slices.
func (p *Player) loadSnap() Snapshot {
	for {
		gen := p.snapGen.Load()
		if gen&1 != 0 {
			runtime.Gosched()
			continue
		}
		ptr := p.snapPtr.Load()
		if ptr == nil {
			return p.initSnap()
		}
		pos := time.Duration(p.posNano.Load())
		if p.snapGen.Load() == gen {
			s := *ptr
			s.Position = pos
			return s
		}
	}
}

func (p *Player) initSnap() Snapshot {
	p.mu.Lock()
	if ptr := p.snapPtr.Load(); ptr != nil {
		s := *ptr
		s.Position = time.Duration(p.posNano.Load())
		p.mu.Unlock()
		return s
	}
	p.publishSnapLocked()
	s := p.snap
	p.mu.Unlock()
	return s
}

// Snapshot returns a consistent copy of the player's current playback state,
// tracks, chapters, and buffered cache ranges.
func (p *Player) Snapshot() Snapshot {
	s := p.loadSnap()
	if meter := p.download.Load(); meter != nil {
		s.DownloadSpeed = meter.speed(time.Now())
	}
	if len(s.Tracks) > 0 {
		s.Tracks = slices.Clone(s.Tracks)
	}
	if len(s.Chapters) > 0 {
		s.Chapters = slices.Clone(s.Chapters)
	}
	if len(s.CachedRanges) > 0 {
		s.CachedRanges = slices.Clone(s.CachedRanges)
	}
	return s
}

// Open submits a local path or URL for asynchronous playback. A non-nil
// return rejects the request and preserves the current media. A nil return
// means libmpv accepted the replacement and the previous media can stop.
// Loading and decoding can still fail. Check Snapshot.Err in OnStateChange
// or handle a non-nil error in OnEndFile.
//
// An accepted request clears the previous per-file fields, enters StateLoading
// and reflects OpenOptions.Paused. It does not wait for the first frame.
func (p *Player) Open(target string, opts ...OpenOptions) error {
	if target == "" {
		return errors.New("player: empty media target")
	}
	var opt OpenOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	return p.commandAndNotify(func() error { return p.openLocked(target, opt) })
}

func (p *Player) openLocked(target string, opt OpenOptions) (err error) {
	if _, err := parseBridgeTarget(target); err != nil {
		return err
	}
	for _, sub := range opt.Subtitles {
		if _, err := parseBridgeTarget(sub); err != nil {
			return err
		}
	}
	headers := mergeHeaders(p.defaultHeaders, opt.Headers)
	ua := p.defaultUA
	if opt.UserAgent != "" {
		ua = opt.UserAgent
	}
	ref := p.defaultReferrer
	if opt.Referrer != "" {
		ref = opt.Referrer
	}

	// Prepare the bridge and all subtitle URLs before mutating mpv. A failed
	// registration must leave the previous stream and its meter running.
	if p.httpsBridge != nil {
		finish := p.httpsBridge.beginOpen()
		defer func() { finish(err == nil) }()
	} else {
		defer func() {
			if err != nil && p.httpsBridge != nil {
				p.httpsBridge.Close()
				p.httpsBridge = nil
				p.mu.Lock()
				p.bridgeToken = ""
				p.mu.Unlock()
			}
		}()
	}
	var network *mediaNetwork
	if opt.NetworkAcceleration && isHTTPURL(target) {
		network = newMediaNetwork()
	}
	loadTarget, err := p.proxyTargetLocked(target, headers, ua, ref, network)
	if err != nil {
		return err
	}
	subs := opt.Subtitles
	if useHTTPSBridge && len(subs) > 0 {
		subs = make([]string, len(opt.Subtitles))
		for i, sub := range opt.Subtitles {
			subs[i], err = p.proxyTargetLocked(sub, headers, ua, ref, nil)
			if err != nil {
				return err
			}
		}
	}

	start := "none"
	if opt.StartTime > 0 {
		start = strconv.FormatFloat(opt.StartTime.Seconds(), 'f', 3, 64)
	}
	props := []string{"http-header-fields", "user-agent", "referrer", "start", "sub-files", "pause"}
	reconnect := p.networkReconnect && !p.customLavfOpts
	if reconnect {
		props = append(props, "stream-lavf-o")
	}
	if p.fellBack {
		props = append(props, "hwdec")
	}
	err = p.client.WithPropertyRollback(props, func() error {
		if err := p.applyHTTPConfig(headers, ua, ref); err != nil {
			return err
		}
		if reconnect {
			lavf := ""
			if isHTTPURL(loadTarget) {
				lavf = defaultReconnectLavfOpts
			}
			if err := p.client.SetPropertyString("stream-lavf-o", lavf); err != nil {
				return err
			}
		}
		if err := p.client.SetPropertyString("start", start); err != nil {
			return err
		}
		if err := p.client.SetPropertyStringList("sub-files", subs); err != nil {
			return err
		}
		if p.fellBack {
			if err := p.client.SetPropertyString("hwdec", string(HWDecAutoCopy)); err != nil {
				return err
			}
		}
		if err := p.client.SetPropertyFlag("pause", opt.Paused); err != nil {
			return err
		}
		result, err := p.client.CommandNode("loadfile", loadTarget, "replace")
		if err != nil {
			return err
		}
		entry, _ := result.(map[string]any)
		p.pendingEntry = asInt64(entry["playlist_entry_id"])
		return nil
	})
	if err != nil {
		return err
	}

	p.activeHeaders, p.activeUA, p.activeReferrer = headers, ua, ref
	p.lastTarget = loadTarget
	if network != nil {
		p.download.Store(&network.meter)
	} else {
		p.download.Store(nil)
	}
	if p.fellBack {
		p.configuredHWDec = HWDecAutoCopy
		p.fellBack = false
	}
	p.restoreSuspendedHWDecLocked()
	p.markVisualDirty()
	p.statsMetaGen.Add(1)
	p.ssCache = screenshotCache{}
	p.statsMeta = statsMetaCache{}
	p.cancelSubtitleFontLocked()
	p.mu.Lock()
	p.fileLoaded = false
	p.resetMediaLocked()
	p.snap.State = StateLoading
	p.snap.Paused = opt.Paused
	p.publishSnapLocked()
	p.mu.Unlock()
	p.posForce.Store(true)
	return nil
}

// resetMediaLocked clears every per-file Snapshot field. Caller holds p.mu.
func (p *Player) resetMediaLocked() {
	p.iosSeekQueued.Store(false)
	p.snap.EOF = false
	p.snap.Position = 0
	p.snap.Duration = 0
	p.snap.Seekable = false
	p.snap.Buffering = false
	p.snap.Seeking = false
	p.snap.MediaTitle = ""
	p.snap.VideoWidth = 0
	p.snap.VideoHeight = 0
	p.snap.AudioTrackID = 0
	p.snap.SubTrackID = 0
	p.snap.SecondarySubTrackID = 0
	p.snap.Tracks = nil
	p.snap.Chapter = -1
	p.snap.Chapters = nil
	p.snap.CacheDuration = 0
	p.snap.CachedRanges = nil
	p.snap.Err = nil
	p.colorMatrixStr = ""
	p.colorLevelsStr = ""
}

// Play starts or resumes playback. If playback reached EOF it restarts from
// the beginning: with KeepOpen (default) it seeks back to 0; with
// KeepOpen=false (file already unloaded) it reloads the last opened target.
func (p *Player) Play() error {
	return p.withCommand(p.playLocked)
}

// playLocked is Play. Caller holds cmdMu.
func (p *Player) playLocked() error {
	p.restoreSuspendedHWDecLocked()
	p.markVisualDirty()
	p.ssCache = screenshotCache{}
	p.mu.RLock()
	eof := p.snap.EOF
	loaded := p.fileLoaded
	p.mu.RUnlock()
	if eof {
		p.posForce.Store(true)
		if !loaded && p.lastTarget != "" {
			_ = p.client.SetPropertyString("start", "none")
			if err := p.client.SetPropertyFlag("pause", false); err != nil {
				return err
			}
			return p.client.Command("loadfile", p.lastTarget, "replace")
		}
		if err := p.client.Command("seek", "0", "absolute"); err != nil {
			return err
		}
		// No longer at the end, before libmpv reports it, so a TogglePause
		// right after this pauses the replay instead of replaying again.
		p.mu.Lock()
		p.snap.EOF = false
		p.recomputeStateLocked()
		p.publishSnapLocked()
		p.mu.Unlock()
	}
	return p.client.SetPropertyFlag("pause", false)
}

// Pause pauses playback.
func (p *Player) Pause() error {
	return p.withCommand(func() error {
		p.markVisualDirty()
		p.ssCache = screenshotCache{}
		return p.client.SetPropertyFlag("pause", true)
	})
}

// TogglePause switches between playing and paused states. When playback is
// paused or has reached EOF it calls Play (which restarts ended media). It
// decides from libmpv's current pause state rather than the asynchronously
// updated Snapshot, so calls made in quick succession each flip it.
func (p *Player) TogglePause() error {
	p.cmdMu.Lock()
	defer p.cmdMu.Unlock()
	if p.closed.Load() {
		return ErrClosed
	}
	p.markVisualDirty()
	p.ssCache = screenshotCache{}
	paused, err := p.client.GetPropertyFlag("pause")
	if err != nil {
		return err
	}
	p.mu.RLock()
	eof := p.snap.EOF
	p.mu.RUnlock()
	if paused || eof {
		return p.playLocked()
	}
	return p.client.SetPropertyFlag("pause", true)
}

// Stop stops playback and returns the player to idle, clearing every per-file
// Snapshot field (EOF, position, duration, buffering, title, video size,
// track IDs, tracks and error).
func (p *Player) Stop() error {
	return p.commandAndNotify(func() error {
		p.markVisualDirty()
		p.statsMetaGen.Add(1)
		p.ssCache = screenshotCache{}
		p.statsMeta = statsMetaCache{}
		p.cancelSubtitleFontLocked()
		if err := p.client.Command("stop"); err != nil {
			return err
		}
		p.pendingEntry = 0
		p.stopAccelerationLocked()
		p.mu.Lock()
		p.fileLoaded = false
		p.resetMediaLocked()
		p.snap.State = StateIdle
		p.publishSnapLocked()
		p.mu.Unlock()
		return nil
	})
}

// Seek seeks to an exact absolute playback timestamp. For responsive scrubbing
// while a seek bar is dragged, call SeekFast during the drag and Seek on release.
func (p *Player) Seek(pos time.Duration) error {
	return p.positionCommand("seek", strconv.FormatFloat(max(pos, 0).Seconds(), 'f', 3, 64), "absolute+exact")
}

// SeekFast seeks to the nearest keyframe at pos ("absolute+keyframes"),
// avoiding full-GOP decoding stalls during interactive timeline scrubbing.
// Pair with Seek(pos) when the user releases the scrubber to land accurately.
func (p *Player) SeekFast(pos time.Duration) error {
	return p.positionCommand("seek", strconv.FormatFloat(max(pos, 0).Seconds(), 'f', 3, 64), "absolute+keyframes")
}

// SeekRelative seeks forward (positive) or backward (negative) by delta.
func (p *Player) SeekRelative(delta time.Duration) error {
	return p.positionCommand("seek", strconv.FormatFloat(delta.Seconds(), 'f', 3, 64), "relative")
}

// Chapters returns all chapters reported by libmpv for the current file.
func (p *Player) Chapters() []Chapter {
	chs := p.loadSnap().Chapters
	if len(chs) == 0 {
		return nil
	}
	return slices.Clone(chs)
}

// SeekChapter jumps to the zero-based chapter index in the current media.
func (p *Player) SeekChapter(index int) error {
	if index < 0 {
		return fmt.Errorf("player: chapter index %d must be >= 0", index)
	}
	return p.withCommand(func() error {
		p.markVisualDirty()
		p.ssCache = screenshotCache{}
		p.posForce.Store(true)
		return p.client.SetPropertyInt64("chapter", int64(index))
	})
}

// NextChapter advances to the next chapter in the current media.
func (p *Player) NextChapter() error {
	return p.positionCommand("add", "chapter", "1")
}

// PrevChapter jumps to the previous chapter in the current media.
func (p *Player) PrevChapter() error {
	return p.positionCommand("add", "chapter", "-1")
}

// SetVolume sets playback volume (typically 0..100).
func (p *Player) SetVolume(v float64) error {
	if v < 0 {
		v = 0
	}
	return p.withCommand(func() error { return p.client.SetPropertyFloat64("volume", v) })
}

// SetMuted mutes or unmutes audio output.
func (p *Player) SetMuted(muted bool) error {
	return p.withCommand(func() error { return p.client.SetPropertyFlag("mute", muted) })
}

// ToggleMute mutes or unmutes audio output based on libmpv's current state
// (not the asynchronously updated Snapshot), so calls made in quick
// succession each flip it. When unmuting a player whose volume is 0, it also
// restores an audible volume (50), so that unmuting is never silent.
func (p *Player) ToggleMute() error {
	p.cmdMu.Lock()
	defer p.cmdMu.Unlock()
	if p.closed.Load() {
		return ErrClosed
	}
	muted, err := p.client.GetPropertyFlag("mute")
	if err != nil {
		return err
	}
	if muted {
		if vol, err := p.client.GetPropertyFloat64("volume"); err == nil && vol <= 0 {
			if err := p.client.SetPropertyFloat64("volume", 50); err != nil {
				return err
			}
		}
	}
	return p.client.SetPropertyFlag("mute", !muted)
}

// SetSpeed sets the playback rate multiplier (e.g. 0.5, 1.0, 1.5, 2.0).
func (p *Player) SetSpeed(rate float64) error {
	p.cmdMu.Lock()
	defer p.cmdMu.Unlock()
	if p.closed.Load() {
		return ErrClosed
	}
	if rate <= 0 {
		return errors.New("player: speed must be > 0")
	}
	return p.client.SetPropertyFloat64("speed", rate)
}

// SetLoop enables or disables infinite looping of the current file.
func (p *Player) SetLoop(loop bool) error {
	if loop {
		return p.SetPropertyString("loop-file", "inf")
	}
	return p.SetPropertyString("loop-file", "no")
}

// Tracks returns all tracks reported by libmpv for the current file.
func (p *Player) Tracks() []Track {
	tr := p.loadSnap().Tracks
	if len(tr) == 0 {
		return nil
	}
	return slices.Clone(tr)
}

// AudioTracks returns all audio tracks in the current media.
func (p *Player) AudioTracks() []Track {
	return filterTracks(p.loadSnap().Tracks, TrackAudio)
}

// SubtitleTracks returns all embedded and external subtitle tracks in the current media.
func (p *Player) SubtitleTracks() []Track {
	return filterTracks(p.loadSnap().Tracks, TrackSub)
}

// VideoTracks returns all video tracks in the current media.
func (p *Player) VideoTracks() []Track {
	return filterTracks(p.loadSnap().Tracks, TrackVideo)
}

// SelectAudioTrack switches to the audio track with the given mpv track ID.
func (p *Player) SelectAudioTrack(id int64) error {
	return p.changeTracks(func() error { return p.client.SetPropertyInt64("aid", id) }, false)
}

// DisableAudioTrack disables audio playback ("aid=no").
func (p *Player) DisableAudioTrack() error {
	return p.changeTracks(func() error { return p.client.SetPropertyString("aid", "no") }, false)
}

// SelectSubtitleTrack switches to the embedded or external subtitle track with
// the given mpv track ID and ensures subtitle visibility is enabled.
func (p *Player) SelectSubtitleTrack(id int64) error {
	return p.changeTracks(func() error {
		if err := p.client.SetPropertyInt64("sid", id); err != nil {
			return err
		}
		_ = p.client.SetPropertyFlag("sub-visibility", true)
		return nil
	}, true)
}

// DisableSubtitleTrack turns off subtitle track selection ("sid=no").
func (p *Player) DisableSubtitleTrack() error {
	return p.changeTracks(func() error { return p.client.SetPropertyString("sid", "no") }, true)
}

// SetSubtitleVisible toggles subtitle rendering without changing the selected track.
func (p *Player) SetSubtitleVisible(visible bool) error {
	return p.withCommand(func() error {
		p.cancelSubtitleFontLocked()
		p.markVisualDirty()
		p.ssCache = screenshotCache{}
		if err := p.client.SetPropertyFlag("sub-visibility", visible); err != nil {
			return err
		}
		p.renderer.RequestRedraw()
		return nil
	})
}

// SelectSecondarySubtitleTrack enables a second simultaneous subtitle track
// (displayed at the top of the frame, useful for bilingual subtitles) and
// ensures secondary subtitle visibility is enabled.
func (p *Player) SelectSecondarySubtitleTrack(id int64) error {
	return p.changeTracks(func() error {
		if err := p.client.SetPropertyInt64("secondary-sid", id); err != nil {
			return err
		}
		_ = p.client.SetPropertyFlag("secondary-sub-visibility", true)
		return nil
	}, true)
}

// DisableSecondarySubtitleTrack turns off the secondary subtitle track
// ("secondary-sid=no").
func (p *Player) DisableSecondarySubtitleTrack() error {
	return p.changeTracks(func() error { return p.client.SetPropertyString("secondary-sid", "no") }, true)
}

// SetSecondarySubtitleVisible toggles secondary subtitle rendering without
// changing the selected secondary track.
func (p *Player) SetSecondarySubtitleVisible(visible bool) error {
	return p.withCommand(func() error {
		p.cancelSubtitleFontLocked()
		p.markVisualDirty()
		p.ssCache = screenshotCache{}
		if err := p.client.SetPropertyFlag("secondary-sub-visibility", visible); err != nil {
			return err
		}
		p.renderer.RequestRedraw()
		return nil
	})
}

// SetPreferredAudioLangs sets ordered ISO 639 language codes used by libmpv
// when automatically selecting an audio track (e.g. "jpn", "ja", "eng").
func (p *Player) SetPreferredAudioLangs(langs ...string) error {
	return p.SetPropertyString("alang", joinLangList(langs))
}

// SetPreferredSubLangs sets ordered ISO 639 language codes used by libmpv when
// automatically selecting a subtitle track (e.g. "zh", "chs", "sc", "eng").
func (p *Player) SetPreferredSubLangs(langs ...string) error {
	return p.SetPropertyString("slang", joinLangList(langs))
}

// SetSubtitleCodepage sets the character encoding libmpv uses when decoding
// non-UTF-8 external subtitles ("auto" for automatic uchardet detection, or an
// explicit iconv charset such as "gb18030", "big5", or "shift_jis").
func (p *Player) SetSubtitleCodepage(codepage string) error {
	cp := strings.TrimSpace(codepage)
	if cp == "" {
		cp = "auto"
	}
	return p.SetPropertyString("sub-codepage", cp)
}

// AddSubtitleFile attaches an external subtitle file (SRT, ASS/SSA, WebVTT, SUP, etc.).
// By default flag is SubtitleSelect so the added subtitle is immediately active.
func (p *Player) AddSubtitleFile(path string, flags ...SubtitleFlag) error {
	if path == "" {
		return errors.New("player: empty subtitle path")
	}
	flag := SubtitleSelect
	if len(flags) > 0 && flags[0] != "" {
		flag = flags[0]
	}
	return p.changeTracks(func() error {
		subTarget, err := p.proxyTargetLocked(path, p.activeHeaders, p.activeUA, p.activeReferrer, nil)
		if err != nil {
			return err
		}
		if err := p.client.Command("sub-add", subTarget, string(flag)); err != nil {
			return err
		}
		if flag == SubtitleSelect {
			_ = p.client.SetPropertyFlag("sub-visibility", true)
		}
		return nil
	}, true)
}

func (p *Player) changeTracks(change func() error, redraw bool) error {
	return p.commandAndNotify(func() error {
		p.markVisualDirty()
		p.statsMetaGen.Add(1)
		p.ssCache = screenshotCache{}
		if redraw {
			p.cancelSubtitleFontLocked()
		}
		if err := change(); err != nil {
			return err
		}
		p.refreshTracks()
		if redraw {
			p.renderer.RequestRedraw()
		}
		return nil
	})
}

func (p *Player) withCommand(fn func() error) error {
	p.cmdMu.Lock()
	defer p.cmdMu.Unlock()
	if p.closed.Load() {
		return ErrClosed
	}
	return fn()
}

// commandAndNotify notifies observers outside cmdMu so callbacks may call Player methods.
func (p *Player) commandAndNotify(fn func() error) error {
	err := p.withCommand(fn)
	if err == nil {
		p.notifyUI()
	}
	return err
}

// SetHTTPHeaders sets default HTTP headers applied to subsequent network streams.
// Special headers "User-Agent" and "Referer"/"Referrer" are automatically mapped
// to libmpv's dedicated user-agent and referrer properties.
func (p *Player) SetHTTPHeaders(headers map[string]string) error {
	p.cmdMu.Lock()
	defer p.cmdMu.Unlock()
	if p.closed.Load() {
		return ErrClosed
	}
	p.defaultHeaders = maps.Clone(headers)
	p.activeHeaders = maps.Clone(headers)
	return p.applyHTTPConfig(p.defaultHeaders, p.defaultUA, p.defaultReferrer)
}

// SetUserAgent sets the default HTTP User-Agent applied to network streams.
func (p *Player) SetUserAgent(ua string) error {
	p.cmdMu.Lock()
	defer p.cmdMu.Unlock()
	if p.closed.Load() {
		return ErrClosed
	}
	p.defaultUA = ua
	p.activeUA = ua
	return p.applyHTTPConfig(p.defaultHeaders, p.defaultUA, p.defaultReferrer)
}

// SetReferrer sets the default HTTP Referer header applied to network streams.
func (p *Player) SetReferrer(ref string) error {
	p.cmdMu.Lock()
	defer p.cmdMu.Unlock()
	if p.closed.Load() {
		return ErrClosed
	}
	p.defaultReferrer = ref
	p.activeReferrer = ref
	return p.applyHTTPConfig(p.defaultHeaders, p.defaultUA, p.defaultReferrer)
}

// SetHWDec dynamically updates the hardware decoding mode (e.g. HWDecAutoSafe,
// HWDecAutoCopy, HWDecVideoToolbox, HWDecD3D11VACopy, HWDecNone).
// On iOS, switching during playback requires a seekable source or a cached
// playback position. Otherwise it returns an error wrapping errors.ErrUnsupported.
func (p *Player) SetHWDec(mode HWDecMode) error {
	useDefault := mode == ""
	if mode == "" {
		mode = defaultHWDec()
	}
	return p.withCommand(func() error {
		if p.hwdecSuspended {
			if mode == HWDecNone {
				p.hwdecSuspended = false
				p.savedHWDec = ""
				p.needsHWDecReset.Store(false)
			} else {
				p.configuredHWDec = mode
				p.savedHWDec = string(mode)
				return nil
			}
		}
		if runtime.GOOS == "ios" && !p.bgDesired.Load() {
			return p.switchIOSHWDecLocked(mode)
		}
		if err := p.applyHWDecLocked(mode); err != nil {
			return err
		}
		p.autoFallback = runtime.GOOS == "windows" && useDefault
		p.fellBack = false
		return nil
	})
}

func (p *Player) applyHWDecLocked(mode HWDecMode) error {
	p.markVisualDirty()
	p.statsMetaGen.Add(1)
	p.ssCache = screenshotCache{}
	if err := p.client.SetPropertyString("hwdec", string(mode)); err != nil {
		return err
	}
	p.configuredHWDec = mode
	return nil
}

// mpv reinitializes the decoder before it seeks back to the current frame.
// Hold playback until that seek starts, or VideoToolbox can receive packets
// without their reference frames and fall back to software (-12909).
func (p *Player) switchIOSHWDecLocked(mode HWDecMode) (err error) {
	c := p.client
	s := p.loadSnap()
	if s.VideoWidth == 0 || s.EOF {
		return p.applyHWDecLocked(mode)
	}
	if cur, _ := c.GetPropertyString("hwdec"); cur == string(mode) {
		return nil
	}
	// A previous seek needs a valid video timestamp before another decoder
	// reinit can target it. Otherwise playback jumps to the next keyframe.
	if err := p.waitDecoderSeekLocked(false); err != nil {
		return err
	}
	// Without a keyframe to rewind to, reinit discards the working decoder
	// and playback can stall until the next keyframe arrives.
	seekable, err := c.GetPropertyFlag("seekable")
	if err != nil {
		return err
	}
	if !seekable {
		raw, _ := c.GetPropertyNode("demuxer-cache-state")
		pts, ok := c.TryGetPropertyFloat64("time-pos")
		pos := durationFromSeconds(pts)
		if !ok || !slices.ContainsFunc(parseCacheRanges(raw), func(r CacheRange) bool {
			return r.Start <= pos && pos < r.End
		}) {
			return fmt.Errorf("player: cannot switch decoder outside the seekable range: %w", errors.ErrUnsupported)
		}
	}
	return p.switchDecoderPausedLocked(mode)
}

// mpv may feed non-keyframes to the new decoder before its internal seek.
// Keep playback paused until the seek starts, preserving a user pause.
func (p *Player) switchDecoderPausedLocked(mode HWDecMode) (err error) {
	c := p.client
	paused, err := c.GetPropertyFlag("pause")
	if err != nil {
		return err
	}
	if !paused {
		if err := c.SetPropertyFlag("pause", true); err != nil {
			return err
		}
		defer func() {
			if resumeErr := c.SetPropertyFlag("pause", false); resumeErr != nil {
				err = errors.Join(err, resumeErr)
			}
		}()
	}
	if err := p.applyHWDecLocked(mode); err != nil {
		return err
	}
	return p.waitDecoderSeekLocked(true)
}

// Read mpv directly: SetHWDec may itself be called from the event goroutine.
func (p *Player) waitDecoderSeekLocked(starting bool) error {
	deadline := time.Now().Add(500 * time.Millisecond)
	for !p.closing.Load() {
		// Sample the queue first. EventSeek may arrive during the property read.
		queued := p.iosSeekQueued.Load()
		seeking, err := p.client.GetPropertyFlag("seeking")
		if err != nil {
			return err
		}
		if starting {
			if seeking {
				return nil
			}
			// A short seek can finish between reads. A readable property lets
			// us release the pause, but does not confirm the new decoder.
			if _, err := p.client.GetPropertyString("hwdec-current"); err == nil {
				return nil
			}
		} else if seeking {
			p.iosSeekQueued.Store(false)
		} else if !queued {
			// Reinitializing while a user seek is still queued would
			// replace its target with the previous video timestamp.
			return nil
		}
		if time.Now().After(deadline) {
			p.iosSeekQueued.Store(false)
			return errors.New("player: timed out waiting for decoder seek")
		}
		time.Sleep(2 * time.Millisecond)
	}
	return ErrClosed
}

// CurrentHWDec returns the active hardware decoder reported by libmpv
// (for example "videotoolbox", or "" / "no" when software decoding is active).
func (p *Player) CurrentHWDec() string {
	return p.loadSnap().CurrentHWDec
}

// SetPropertyString is an escape hatch for setting an arbitrary libmpv property.
func (p *Player) SetPropertyString(name, value string) error {
	return p.withCommand(func() error {
		fontOption := name == "sub-font" || name == "sub-fonts-dir" || name == "sub-font-provider"
		if fontOption || name == "sid" || name == "secondary-sid" || name == "sub-visibility" || name == "secondary-sub-visibility" {
			p.cancelSubtitleFontLocked()
		}
		p.markVisualDirty()
		p.statsMetaGen.Add(1)
		p.ssCache = screenshotCache{}
		if err := p.client.SetPropertyString(name, value); err != nil {
			return err
		}
		if name == "hwdec" || name == "options/hwdec" {
			p.autoFallback, p.fellBack = false, false
		}
		if fontOption {
			p.finishSubtitleFontWatchLocked()
		}
		return nil
	})
}

// GetPropertyString is an escape hatch for querying an arbitrary libmpv property.
func (p *Player) GetPropertyString(name string) (string, error) {
	p.cmdMu.Lock()
	defer p.cmdMu.Unlock()
	if p.closed.Load() {
		return "", ErrClosed
	}
	value, err := p.client.GetPropertyString(name)
	if name == "media-title" && p.httpsBridge != nil {
		value = bridgeDisplayName(value, p.httpsBridge.token)
	}
	return value, err
}

// --- Audio/video & subtitle fine-tuning ---

// tune applies a validated property change under cmdMu, mirrors it into the
// Snapshot immediately (libmpv's property observation keeps it in sync
// afterwards), optionally requests a redraw of the current frame, and
// notifies observers outside cmdMu.
func (p *Player) tune(apply func() error, update func(*Snapshot), redraw bool) error {
	return p.commandAndNotify(func() error {
		if err := apply(); err != nil {
			return err
		}
		if redraw {
			p.markVisualDirty()
			p.ssCache = screenshotCache{}
		}
		if update != nil {
			p.mu.Lock()
			update(&p.snap)
			p.publishSnapLocked()
			p.mu.Unlock()
		}
		if redraw && p.renderer != nil {
			p.renderer.RequestRedraw()
		}
		return nil
	})
}

// SetSubtitleDelay shifts subtitle timing by d (positive shows subtitles
// later). Mirrored in Snapshot().SubDelay.
func (p *Player) SetSubtitleDelay(d time.Duration) error {
	return p.tune(func() error {
		return p.client.SetPropertyFloat64("sub-delay", d.Seconds())
	}, func(s *Snapshot) { s.SubDelay = d }, true)
}

// SetAudioDelay shifts audio relative to video by d (positive delays audio).
// Mirrored in Snapshot().AudioDelay.
func (p *Player) SetAudioDelay(d time.Duration) error {
	return p.tune(func() error {
		return p.client.SetPropertyFloat64("audio-delay", d.Seconds())
	}, func(s *Snapshot) { s.AudioDelay = d }, false)
}

// SetSubtitleScale sets the subtitle font scale factor (must be > 0 and
// <= 100; default 1.0). Mirrored in Snapshot().SubScale.
func (p *Player) SetSubtitleScale(scale float64) error {
	return p.tune(func() error {
		if math.IsNaN(scale) || scale <= 0 || scale > 100 {
			return fmt.Errorf("player: subtitle scale %v out of range (0, 100]", scale)
		}
		return p.client.SetPropertyFloat64("sub-scale", scale)
	}, func(s *Snapshot) { s.SubScale = scale }, true)
}

// SetSubtitlePos sets the vertical subtitle position in percent of the screen
// height (0 = top, 100 = bottom (default), up to 150 to push below the
// picture). Mirrored in Snapshot().SubPos.
func (p *Player) SetSubtitlePos(pos int) error {
	return p.tune(func() error {
		if pos < 0 || pos > 150 {
			return fmt.Errorf("player: subtitle position %d out of range [0, 150]", pos)
		}
		return p.client.SetPropertyString("sub-pos", strconv.Itoa(pos))
	}, func(s *Snapshot) { s.SubPos = pos }, true)
}

// SetVideoRotate rotates the video clockwise by deg, which must be 0, 90, 180
// or 270. Mirrored in Snapshot().VideoRotate. Arbitrary angles are not
// supported by this API; use SetPropertyString("video-rotate", ...) instead.
func (p *Player) SetVideoRotate(deg int) error {
	return p.tune(func() error {
		switch deg {
		case 0, 90, 180, 270:
		default:
			return fmt.Errorf("player: video rotation %d not one of 0, 90, 180, 270", deg)
		}
		return p.client.SetPropertyString("video-rotate", strconv.Itoa(deg))
	}, func(s *Snapshot) { s.VideoRotate = deg }, true)
}

// SetPanscan crops the video to fill the View's aspect ratio: 0 (default)
// letterboxes the whole picture, 1 fills the viewport completely (cropping
// edges). Values must be within [0, 1]. With cropping enabled libmpv uses
// the viewport aspect ratio so subtitles stay inside the visible area.
// Mirrored in Snapshot().Panscan.
func (p *Player) SetPanscan(v float64) error {
	return p.tune(func() error {
		if math.IsNaN(v) || v < 0 || v > 1 {
			return fmt.Errorf("player: panscan %v out of range [0, 1]", v)
		}
		return p.client.SetPropertyFloat64("panscan", v)
	}, func(s *Snapshot) { s.Panscan = v }, true)
}

// FrameStep pauses playback and advances exactly one video frame.
func (p *Player) FrameStep() error {
	return p.positionCommand("frame-step")
}

// FrameBackStep pauses playback and steps back exactly one video frame
// (requires a seekable source; it is slower than FrameStep).
func (p *Player) FrameBackStep() error {
	return p.positionCommand("frame-back-step")
}

func (p *Player) positionCommand(args ...string) error {
	return p.withCommand(func() error {
		p.markVisualDirty()
		p.ssCache = screenshotCache{}
		p.posForce.Store(true)
		isSeek := runtime.GOOS == "ios" && args[0] == "seek"
		if isSeek {
			p.iosSeekQueued.Store(true)
		}
		err := p.client.Command(args...)
		if isSeek && err != nil {
			p.iosSeekQueued.Store(false)
		}
		return err
	})
}

// Close shuts down the render context, event loop, and libmpv instance cleanly.
//
// Close is idempotent and safe to call from any goroutine, including from
// inside OnStateChange / OnEndFile / OnLog callbacks running on the player's
// event goroutine. In that case Close returns immediately after stopping the
// renderer; the libmpv handle is destroyed as soon as the callback returns and
// the event loop unwinds, so no libmpv call ever touches a freed handle.
func (p *Player) Close() error {
	if p == nil {
		return nil
	}
	onEvent := p.onEventGoroutine()
	if !p.closing.CompareAndSwap(false, true) {
		if !onEvent {
			<-p.releaseReady
			<-p.eventDone
			p.destroy()
		}
		return nil
	}

	p.mu.Lock()
	p.invalidate = nil
	p.mu.Unlock()

	p.cmdMu.Lock()
	p.closed.Store(true)
	p.cancelSubtitleFontLocked()
	p.markVisualDirty()
	p.statsMetaGen.Add(1)
	p.ssCache = screenshotCache{}
	p.statsMeta = statsMetaCache{}
	if p.power != nil {
		p.power.close()
	}
	// Per libmpv contract: free render context BEFORE terminating mpv_handle.
	if p.renderer != nil {
		p.renderer.Close()
	}
	p.client.Wakeup()
	p.cmdMu.Unlock()
	close(p.releaseReady)

	if onEvent {
		// The event loop is blocked in our caller; it exits and destroys the
		// mpv handle once the callback returns.
		return nil
	}
	<-p.eventDone
	p.destroy()
	return nil
}

// destroy terminates the mpv handle exactly once. Callers must ensure the
// renderer is closed and the event loop no longer uses the handle.
func (p *Player) destroy() {
	p.destroyOnce.Do(func() {
		p.cmdMu.Lock()
		p.client.TerminateDestroy()
		p.download.Store(nil)
		if p.httpsBridge != nil {
			p.httpsBridge.Close()
			p.httpsBridge = nil
		}
		p.cmdMu.Unlock()
	})
}

func (p *Player) stopAccelerationLocked() {
	if p.download.Swap(nil) != nil {
		p.httpsBridge.ResetSession()
	}
}

// Android requires the bridge for HTTP(S). Other platforms opt in per media.
// Caller holds p.cmdMu.
func (p *Player) proxyTargetLocked(target string, headers map[string]string, ua, ref string, network *mediaNetwork) (string, error) {
	if (!useHTTPSBridge && network == nil) || !isHTTPURL(target) {
		return target, nil
	}
	if p.httpsBridge == nil {
		b, err := newHTTPSBridge(nil)
		if err != nil {
			return "", err
		}
		b.isLoading = func() bool { return p.loadSnap().State == StateLoading }
		p.httpsBridge = b
	}
	p.mu.Lock()
	p.bridgeToken = p.httpsBridge.token
	p.mu.Unlock()
	return p.httpsBridge.register(strings.TrimSpace(target), headers, ua, ref, network)
}

// libmpv may substitute its input URL for a missing media or subtitle title.
func bridgeDisplayName(value, token string) string {
	if token == "" || !strings.Contains(value, token) {
		return value
	}
	name, _ := externalName(value)
	if strings.Contains(name, token) {
		return ""
	}
	return name
}

func (p *Player) onEventGoroutine() bool {
	gid := p.eventGID.Load()
	return gid != 0 && gid == curGoroutineID()
}

// curGoroutineID parses the current goroutine ID from runtime.Stack. It is
// only used on the Close path to detect re-entrant calls from callbacks.
func curGoroutineID() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	b := bytes.TrimPrefix(buf[:n], []byte("goroutine "))
	var id uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			break
		}
		id = id*10 + uint64(c-'0')
	}
	return id
}

func (p *Player) notifyFrame() {
	if p.closing.Load() {
		return
	}
	p.mu.RLock()
	inv := p.invalidate
	p.mu.RUnlock()
	if inv != nil {
		inv()
	}
}

// A callback can call Close, which waits for the render worker. Publish the
// diagnostic here but always dispatch callbacks from the event loop.
func (p *Player) reportRenderError(err error) {
	p.mu.Lock()
	if p.closing.Load() || (p.snap.RenderErr == nil) == (err == nil) {
		p.mu.Unlock()
		return
	}
	p.snap.RenderErr = err
	p.publishSnapLocked()
	// Preserve a diagnostic for OnLog even if the next frame succeeds
	// before the event loop wakes. OnStateChange reads the live snapshot.
	if err != nil {
		p.renderNotice.Store(p.snapPtr.Load())
	} else {
		p.renderNotice.CompareAndSwap(nil, p.snapPtr.Load())
	}
	p.mu.Unlock()
	p.client.Wakeup()
}

func (p *Player) notifyUI() {
	p.lastNotify.Store(time.Now().UnixNano())
	p.posPending.Store(false)
	if p.closing.Load() {
		return
	}
	p.syncPower()
	p.mu.RLock()
	inv := p.invalidate
	onChange := p.opts.OnStateChange
	p.mu.RUnlock()
	if inv != nil {
		inv()
	}
	if onChange != nil {
		onChange()
	}
}

func (p *Player) syncPower() {
	if p.power == nil {
		return
	}
	p.mu.RLock()
	state := p.snap.State
	hasVideo := p.snap.VideoWidth > 0 || hasVideoTrack(p.snap.Tracks)
	p.mu.RUnlock()

	mode := wakeNone
	if state == StatePlaying && !p.closing.Load() {
		if hasVideo {
			mode = wakeDisplay
		} else {
			mode = wakeSystem
		}
	}
	p.power.setWake(mode)
}

func (p *Player) pauseIfPlaying() {
	if p.closing.Load() {
		return
	}
	if p.Snapshot().State == StatePlaying {
		_ = p.Pause()
	}
}

func (p *Player) onBackgroundResignActive() {
	if p.closing.Load() {
		return
	}
	// iOS begins revoking VideoToolbox sessions (-12911 / -12903) as soon as
	// willResignActive fires, before didEnterBackground arrives. Tear down the
	// hardware decoder session immediately so mpv never feeds packets into a
	// revoked session or skips forward to the next keyframe.
	p.bgDesired.Store(true)
	p.needsHWDecReset.Store(true)
	go p.suspendHWDec()
}

func (p *Player) onBackgroundSuspend(bg backgroundController) {
	if p.closing.Load() {
		return
	}
	p.bgDesired.Store(true)
	p.needsHWDecReset.Store(true)
	// Synchronously drain any in-flight GPU work and block further background
	// GPU submissions before returning to the iOS background handler.
	bg.SetBackground(true)
	go p.suspendHWDec()
}

func (p *Player) suspendHWDec() {
	p.cmdMu.Lock()
	defer p.cmdMu.Unlock()
	if p.closed.Load() || !p.bgDesired.Load() || p.hwdecSuspended {
		return
	}
	if p.opts.PauseOnLockScreen == nil || *p.opts.PauseOnLockScreen {
		state := p.loadSnap().State
		if state == StatePlaying || state == StateBuffering {
			_ = p.client.SetPropertyFlag("pause", true)
		}
	}
	p.mu.RLock()
	loaded := p.fileLoaded
	p.mu.RUnlock()
	if !loaded {
		return
	}
	cur, _ := p.client.GetPropertyString("hwdec")
	if cur == "" {
		cur = string(p.configuredHWDec)
	}
	if cur == "" || cur == string(HWDecNone) {
		return
	}
	p.savedHWDec = cur
	p.hwdecSuspended = true
	p.markVisualDirty()
	p.statsMetaGen.Add(1)
	p.ssCache = screenshotCache{}
	// Release the active VideoToolbox session cleanly before iOS invalidates it.
	_ = p.client.SetPropertyString("hwdec", string(HWDecNone))
}

func (p *Player) onBackgroundResume(bg backgroundController) {
	if p.closing.Load() {
		return
	}
	p.bgDesired.Store(false)
	bg.SetBackground(false)
	go p.resumeHWDec()
}

func (p *Player) resumeHWDec() {
	p.cmdMu.Lock()
	defer p.cmdMu.Unlock()
	p.restoreSuspendedHWDecLocked()
}

// restoreSuspendedHWDecLocked rebuilds the hardware decoder chain after a
// background transition so VideoToolbox never feeds packets into an
// OS-invalidated session (-12903). Caller must hold p.cmdMu.
func (p *Player) restoreSuspendedHWDecLocked() {
	if p.closed.Load() || p.bgDesired.Load() {
		return
	}
	reset := p.needsHWDecReset.Swap(false)
	if !p.hwdecSuspended && !reset {
		return
	}
	p.mu.RLock()
	loaded := p.fileLoaded
	p.mu.RUnlock()

	if p.hwdecSuspended {
		restore := p.savedHWDec
		p.hwdecSuspended = false
		p.savedHWDec = ""
		if restore != "" {
			p.markVisualDirty()
			p.statsMetaGen.Add(1)
			p.ssCache = screenshotCache{}
			_ = p.client.SetPropertyString("hwdec", restore)
			if p.renderer != nil {
				p.renderer.RequestRedraw()
			}
		}
		return
	}

	// Background entered and resumed before suspendHWDec acquired cmdMu;
	// force a clean hwdec no -> restore cycle so the OS-invalidated
	// VideoToolbox session is recreated before decoding resumes.
	if !loaded {
		return
	}
	cur, _ := p.client.GetPropertyString("hwdec")
	if cur == "" {
		cur = string(p.configuredHWDec)
	}
	if cur == "" || cur == string(HWDecNone) {
		return
	}
	p.markVisualDirty()
	p.statsMetaGen.Add(1)
	p.ssCache = screenshotCache{}
	_ = p.client.SetPropertyString("hwdec", string(HWDecNone))
	_ = p.client.SetPropertyString("hwdec", cur)
	if p.renderer != nil {
		p.renderer.RequestRedraw()
	}
}

func (p *Player) applyHTTPConfig(headers map[string]string, ua, ref string) error {
	fields, effUA, effRef := splitHTTPHeaders(headers, ua, ref)
	if err := p.client.SetPropertyStringList("http-header-fields", fields); err != nil {
		return fmt.Errorf("player: set http-header-fields: %w", err)
	}
	if effUA == "" {
		effUA = "libmpv"
	}
	if err := p.client.SetPropertyString("user-agent", effUA); err != nil {
		return fmt.Errorf("player: set user-agent: %w", err)
	}
	if err := p.client.SetPropertyString("referrer", effRef); err != nil {
		return fmt.Errorf("player: set referrer: %w", err)
	}
	return nil
}

// cleanHeaderKey strips CR, LF and ':' (which would allow header injection or
// malformed "Key: Value" fields) and surrounding whitespace from a header name.
func cleanHeaderKey(k string) string {
	// Fast path: check if key is already clean (no CR, LF, ':', or outer whitespace).
	clean := true
	n := len(k)
	if n > 0 && (k[0] <= ' ' || k[n-1] <= ' ') {
		clean = false
	} else {
		for i := range n {
			c := k[i]
			if c == '\r' || c == '\n' || c == ':' || c >= 0x80 {
				clean = false
				break
			}
		}
	}
	if clean {
		return k
	}
	k = strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', ':':
			return -1
		}
		return r
	}, k)
	return strings.TrimSpace(k)
}

func stripCRLF(v string) string {
	if strings.IndexByte(v, '\r') < 0 && strings.IndexByte(v, '\n') < 0 {
		return v
	}
	return strings.ReplaceAll(strings.ReplaceAll(v, "\r", ""), "\n", "")
}

// mergeHeaders returns base overlaid with override, where override keys
// replace base keys case-insensitively (after key cleaning).
func mergeHeaders(base, override map[string]string) map[string]string {
	if len(override) == 0 {
		return maps.Clone(base)
	}
	out := make(map[string]string, len(base)+len(override))
	maps.Copy(out, base)
	for k, v := range override {
		ck := cleanHeaderKey(k)
		for ek := range out {
			if strings.EqualFold(cleanHeaderKey(ek), ck) {
				delete(out, ek)
			}
		}
		out[k] = v
	}
	return out
}

// splitHTTPHeaders separates standard headers into libmpv's http-header-fields
// list ("Key: Value") and maps User-Agent / Referer into libmpv's dedicated
// properties. Explicit ua / ref parameters take precedence over headers map.
// Keys are cleaned of CR/LF/':' and skipped when empty; values lose CR/LF.
func splitHTTPHeaders(headers map[string]string, ua, ref string) (fields []string, outUA, outRef string) {
	outUA = ua
	outRef = ref
	if len(headers) == 0 {
		return nil, outUA, outRef
	}
	var keyStack [8]string
	var keys []string
	if len(headers) <= len(keyStack) {
		keys = keyStack[:0]
	} else {
		keys = make([]string, 0, len(headers))
	}
	for k := range headers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		cleanKey := cleanHeaderKey(k)
		if cleanKey == "" {
			continue
		}
		v := stripCRLF(headers[k])
		switch {
		case strings.EqualFold(cleanKey, "user-agent"):
			if outUA == "" {
				outUA = v
			}
		case strings.EqualFold(cleanKey, "referer") || strings.EqualFold(cleanKey, "referrer"):
			if outRef == "" {
				outRef = v
			}
		default:
			if fields == nil {
				fields = make([]string, 0, len(keys))
			}
			fields = append(fields, cleanKey+": "+v)
		}
	}
	return fields, outUA, outRef
}

func (p *Player) eventLoop() {
	var watch copyBackWatch
	p.eventGID.Store(curGoroutineID())
	defer func() {
		if p.closing.Load() {
			<-p.releaseReady
			p.destroy()
		}
		close(p.eventDone)
	}()
	for {
		p.flushSubtitleFontLogs()
		if notice := p.renderNotice.Swap(nil); notice != nil && !p.closing.Load() {
			if err := notice.RenderErr; err != nil && p.opts.OnLog != nil {
				switch p.opts.LogLevel {
				case "", "no", "fatal":
				default:
					p.opts.OnLog("error", "render", err.Error())
				}
			}
			p.notifyUI()
		}
		if p.closing.Load() {
			return
		}
		timeout := -1.0
		if p.posPending.Load() {
			remain := posNotifyInterval - time.Duration(time.Now().UnixNano()-p.lastNotify.Load())
			if remain <= 0 {
				// Flush the throttled trailing time-pos update.
				p.notifyUI()
				continue
			}
			timeout = remain.Seconds()
		}
		ev := p.client.WaitEvent(timeout)
		if p.closing.Load() {
			return
		}
		if ev == nil {
			continue
		}
		switch ev.ID {
		case mpv.EventNone:
			continue
		case mpv.EventShutdown:
			return
		case mpv.EventLogMessage:
			if ev.Data != nil && (p.opts.OnLog != nil || p.subtitleFonts != nil) {
				lm := (*mpv.LogMessageEvent)(ev.Data)
				prefix := mpv.GoString(lm.Prefix)
				msg := strings.TrimRight(mpv.GoString(lm.Text), "\r\n")
				if p.subtitleFonts != nil && prefix == "sub/ass" {
					if glyph := missingHanGlyph(msg); glyph != 0 {
						p.onMissingSubtitleGlyph(glyph)
					}
				}
				if p.opts.OnLog != nil && (p.subtitleFonts == nil || lm.LogLevel <= p.subtitleFonts.hostLogLimit) {
					p.opts.OnLog(mpv.GoString(lm.Level), prefix, msg)
				}
			}
		case mpv.EventStartFile:
			// Open can still be publishing the accepted request. Ignore queued
			// starts for earlier entries when several opens happen in succession.
			p.cmdMu.Lock()
			if p.pendingEntry != 0 && ev.Data != nil && (*mpv.StartFileEvent)(ev.Data).PlaylistEntryID != p.pendingEntry {
				p.cmdMu.Unlock()
				continue
			}
			p.pendingEntry = 0
			p.markVisualDirty()
			p.statsMetaGen.Add(1)
			p.mu.Lock()
			p.fileLoaded = false
			p.eofNotified = false
			p.snap.State = StateLoading
			p.snap.Err = nil
			p.snap.EOF = false
			p.snap.Seeking = false
			p.publishSnapLocked()
			p.mu.Unlock()
			p.cmdMu.Unlock()
			p.posForce.Store(true)
			p.notifyUI()
		case mpv.EventFileLoaded:
			p.cmdMu.Lock()
			if p.pendingEntry != 0 {
				p.cmdMu.Unlock()
				continue
			}
			p.markVisualDirty()
			p.statsMetaGen.Add(1)
			seeking, seekingErr := p.client.GetPropertyFlag("seeking")
			p.mu.Lock()
			p.fileLoaded = true
			p.snap.Seeking = seekingErr == nil && seeking
			p.recomputeStateLocked()
			p.publishSnapLocked()
			p.mu.Unlock()
			p.cmdMu.Unlock()
			p.refreshTracks()
			p.refreshChapters()
			p.refreshCacheRanges(true)
			p.notifyUI()
		case mpv.EventSeek:
			if runtime.GOOS == "ios" {
				p.iosSeekQueued.Store(false)
			}
			p.markVisualDirty()
			// Deliver the post-seek position without throttling.
			p.posForce.Store(true)
			p.syncSeeking()
		case mpv.EventPlaybackRestart:
			p.markVisualDirty()
			// Deliver the post-seek position without throttling.
			p.posForce.Store(true)
			p.syncSeeking()
		case mpv.EventEndFile:
			p.handleEndFile(ev)
		case mpv.EventVideoReconfig:
			p.markVisualDirty()
			p.statsMetaGen.Add(1)
			if dw, err1 := p.client.GetPropertyInt64("video-params/dw"); err1 == nil && dw > 0 {
				if dh, err2 := p.client.GetPropertyInt64("video-params/dh"); err2 == nil && dh > 0 {
					p.mu.Lock()
					p.snap.VideoWidth = int(dw)
					p.snap.VideoHeight = int(dh)
					p.publishSnapLocked()
					p.mu.Unlock()
					p.renderer.SetVideoSize(int(dw), int(dh))
					p.notifyUI()
				}
			}
		case mpv.EventPropertyChange:
			if ev.Data != nil {
				p.handlePropertyChange(ev.ReplyUserdata, (*mpv.EventProperty)(ev.Data))
			}
		}
		if runtime.GOOS == "windows" && !p.closing.Load() {
			switch ev.ID {
			case mpv.EventStartFile, mpv.EventSeek, mpv.EventPlaybackRestart, mpv.EventVideoReconfig:
				watch = copyBackWatch{}
			case mpv.EventPropertyChange:
				switch ev.ReplyUserdata {
				case propPause, propPausedForCache, propSeeking, propSpeed, propHWDecCurrent:
					watch = copyBackWatch{}
				case propTimePos:
					watch.check(p, time.Now())
				}
			}
		}
	}
}

func (p *Player) handleEndFile(ev *mpv.Event) {
	var endErr error
	reason := mpv.EndFileEOF
	if ev.Data != nil {
		ef := (*mpv.EndFileEvent)(ev.Data)
		reason = ef.Reason
		if ef.Reason == mpv.EndFileError {
			endErr = &mpv.Error{Code: ef.Error, Op: "playback", Msg: mpv.ErrorString(ef.Error)}
		}
	}
	p.cmdMu.Lock()
	if p.pendingEntry != 0 && ev.Data != nil && (*mpv.EndFileEvent)(ev.Data).PlaylistEntryID != p.pendingEntry {
		// The old file ended after a replacement was accepted. Do not reset
		// the new snapshot, but preserve the old file's end notification.
		p.cmdMu.Unlock()
		if (endErr != nil || !p.eofNotified) && p.opts.OnEndFile != nil && !p.closing.Load() {
			p.opts.OnEndFile(endErr)
		}
		return
	}
	p.pendingEntry = 0
	p.cancelSubtitleFontLocked()
	p.markVisualDirty()
	p.statsMetaGen.Add(1)
	p.mu.Lock()
	// The KeepOpen EOF callback was already delivered for this file: do not
	// report the same ending again when it is later stopped or replaced.
	deliver := endErr != nil || !p.eofNotified
	p.fileLoaded = false
	p.snap.Seeking = false
	switch reason {
	case mpv.EndFileEOF:
		p.snap.EOF = true
		p.snap.State = StateEnded
		p.eofNotified = true
	case mpv.EndFileError:
		p.snap.Err = endErr
		p.snap.State = StateError
	case mpv.EndFileStop:
		p.resetMediaLocked()
		p.snap.State = StateIdle
	}
	p.publishSnapLocked()
	p.mu.Unlock()
	p.cmdMu.Unlock()
	p.notifyUI()
	if deliver && p.opts.OnEndFile != nil && !p.closing.Load() {
		p.opts.OnEndFile(endErr)
	}
}

func durationFromSeconds(sec float64) time.Duration {
	if math.IsNaN(sec) || math.IsInf(sec, 0) {
		return 0
	}
	return time.Duration(math.Round(sec*1e6)) * time.Microsecond
}

func (p *Player) syncSeeking() {
	seeking, err := p.client.GetPropertyFlag("seeking")
	if err != nil {
		seeking = false
	}
	p.mu.Lock()
	if !p.fileLoaded {
		seeking = false
	}
	changed := p.snap.Seeking != seeking
	if changed {
		p.snap.Seeking = seeking
		p.publishSnapLocked()
	}
	p.mu.Unlock()
	if changed {
		p.notifyUI()
	}
}

func (p *Player) handlePropertyChange(id uint64, ep *mpv.EventProperty) {
	if id == propSeeking {
		p.syncSeeking()
		return
	}
	if id == propPause {
		// Open may have rolled back a rejected replacement, or SetHWDec
		// may have restored a temporary pause. Sample the committed value
		// under cmdMu so queued intermediate events cannot overwrite it.
		changed := false
		err := p.withCommand(func() error {
			paused, err := p.client.GetPropertyFlag("pause")
			if err != nil {
				return err
			}
			p.mu.Lock()
			changed = p.snap.Paused != paused
			if changed {
				p.snap.Paused = paused
				p.recomputeStateLocked()
				p.publishSnapLocked()
			}
			p.mu.Unlock()
			return nil
		})
		if err == nil && changed {
			p.markVisualDirty()
			p.notifyUI()
		}
		return
	}
	if id == propVideoRotate {
		p.refreshVideoRotate()
		return
	}

	// Fast path for high-frequency time-pos updates: avoid publishing a new
	// heap *Snapshot on every tick by updating posNano atomically under p.mu.
	if id == propTimePos {
		changed := false
		p.mu.Lock()
		switch {
		case ep.Format == mpv.FormatDouble && ep.Data != nil && p.fileLoaded:
			pos := max(durationFromSeconds(*(*float64)(ep.Data)), 0)
			if pos != p.snap.Position {
				p.visualGen.Add(1)
			}
			p.snap.Position = pos
			p.posNano.Store(int64(pos))
			since := time.Duration(time.Now().UnixNano() - p.lastNotify.Load())
			if p.posForce.Swap(false) || since >= posNotifyInterval {
				changed = true
			} else {
				p.posPending.Store(true)
			}
		case ep.Format == mpv.FormatNone:
			if p.snap.Position != 0 {
				p.visualGen.Add(1)
			}
			p.snap.Position = 0
			p.posNano.Store(0)
			changed = true
		}
		p.mu.Unlock()
		if changed {
			p.notifyUI()
		}
		return
	}

	changed := false
	snapDirty := false
	tracksChanged := false
	chaptersChanged := false
	cacheChanged := false
	colorChanged := false
	eofReached := false
	visualDirty := false
	statsDirty := false
	var newW, newH int
	var colorMatrixStr, colorLevelsStr string
	isNone := ep.Format == mpv.FormatNone
	hasDouble := ep.Format == mpv.FormatDouble && ep.Data != nil
	hasFlag := ep.Format == mpv.FormatFlag && ep.Data != nil
	hasInt := ep.Format == mpv.FormatInt64 && ep.Data != nil
	hasStr := ep.Format == mpv.FormatString && ep.Data != nil

	p.mu.Lock()
	switch id {
	case propDuration:
		if hasDouble {
			p.snap.Duration = max(durationFromSeconds(*(*float64)(ep.Data)), 0)
			changed, snapDirty = true, true
		} else if isNone {
			p.snap.Duration = 0
			changed, snapDirty = true, true
		}
	case propVolume:
		if hasDouble {
			p.snap.Volume = *(*float64)(ep.Data)
			changed, snapDirty = true, true
		}
	case propMute:
		if hasFlag {
			p.snap.Muted = *(*int32)(ep.Data) != 0
			changed, snapDirty = true, true
		}
	case propSpeed:
		if hasDouble {
			p.snap.Speed = *(*float64)(ep.Data)
			changed, snapDirty = true, true
		}
	case propEOFReached:
		if hasFlag {
			eof := *(*int32)(ep.Data) != 0
			p.snap.EOF = eof
			if eof {
				p.snap.Seeking = false
				// KeepOpen keeps the file loaded at EOF, so no END_FILE event
				// fires: report the ending once via OnEndFile(nil).
				if p.keepOpen && p.fileLoaded && !p.eofNotified {
					p.eofNotified = true
					eofReached = true
				}
			} else if p.fileLoaded {
				// Replaying (seek back from EOF) re-arms the EOF callback.
				p.eofNotified = false
			}
			p.recomputeStateLocked()
			changed, snapDirty, visualDirty = true, true, true
		}
	case propSeekable:
		if hasFlag {
			p.snap.Seekable = *(*int32)(ep.Data) != 0
			changed, snapDirty = true, true
		} else if isNone {
			p.snap.Seekable = false
			changed, snapDirty = true, true
		}
	case propPausedForCache:
		if hasFlag {
			p.snap.Buffering = *(*int32)(ep.Data) != 0
			p.recomputeStateLocked()
			changed, snapDirty = true, true
		}
	case propVideoDW:
		if hasInt {
			p.snap.VideoWidth = int(*(*int64)(ep.Data))
			newW, newH = p.snap.VideoWidth, p.snap.VideoHeight
			changed, snapDirty, visualDirty, statsDirty = true, true, true, true
		} else if isNone {
			p.snap.VideoWidth = 0
			changed, snapDirty, visualDirty, statsDirty = true, true, true, true
		}
	case propVideoDH:
		if hasInt {
			p.snap.VideoHeight = int(*(*int64)(ep.Data))
			newW, newH = p.snap.VideoWidth, p.snap.VideoHeight
			changed, snapDirty, visualDirty, statsDirty = true, true, true, true
		} else if isNone {
			p.snap.VideoHeight = 0
			changed, snapDirty, visualDirty, statsDirty = true, true, true, true
		}
	case propVideoRotation:
		swapped := hasInt && *(*int64)(ep.Data)%180 == 90
		if p.videoAxesSwapped.Swap(swapped) != swapped {
			changed, visualDirty = true, true
		}
	case propHWDecCurrent:
		if hasStr {
			p.snap.CurrentHWDec = mpv.GoString(*(*unsafe.Pointer)(ep.Data))
			changed, snapDirty, statsDirty = true, true, true
		} else if isNone {
			p.snap.CurrentHWDec = ""
			changed, snapDirty, statsDirty = true, true, true
		}
	case propAID:
		if hasStr {
			p.snap.AudioTrackID = parseTrackID(mpv.GoString(*(*unsafe.Pointer)(ep.Data)))
			tracksChanged = true
			changed, snapDirty, statsDirty = true, true, true
		} else if isNone {
			p.snap.AudioTrackID = 0
			changed, snapDirty, statsDirty = true, true, true
		}
	case propSID:
		if hasStr {
			p.snap.SubTrackID = parseTrackID(mpv.GoString(*(*unsafe.Pointer)(ep.Data)))
			tracksChanged = true
			changed, snapDirty, visualDirty = true, true, true
		} else if isNone {
			p.snap.SubTrackID = 0
			changed, snapDirty, visualDirty = true, true, true
		}
	case propSubVisibility:
		if hasFlag {
			p.snap.SubVisible = *(*int32)(ep.Data) != 0 || p.fontTemporarilyHidden(propSubVisibility)
			changed, snapDirty, visualDirty = true, true, true
		}
	case propSecondarySID:
		if hasStr {
			p.snap.SecondarySubTrackID = parseTrackID(mpv.GoString(*(*unsafe.Pointer)(ep.Data)))
			tracksChanged = true
			changed, snapDirty, visualDirty = true, true, true
		} else if isNone {
			p.snap.SecondarySubTrackID = 0
			changed, snapDirty, visualDirty = true, true, true
		}
	case propSecondarySubVis:
		if hasFlag {
			p.snap.SecondarySubVisible = *(*int32)(ep.Data) != 0 || p.fontTemporarilyHidden(propSecondarySubVis)
			changed, snapDirty, visualDirty = true, true, true
		}
	case propTrackListCount:
		tracksChanged = true
		changed, statsDirty = true, true
	case propChapter:
		if hasInt {
			ch := int(*(*int64)(ep.Data))
			if ch < 0 {
				ch = -1
			}
			if p.snap.Chapter != ch {
				p.snap.Chapter = ch
				changed, snapDirty = true, true
			}
		} else if isNone && p.snap.Chapter != -1 {
			p.snap.Chapter = -1
			changed, snapDirty = true, true
		}
	case propChapterListCount:
		chaptersChanged = true
		changed = true
	case propCacheDuration:
		if hasDouble && p.fileLoaded {
			p.snap.CacheDuration = max(durationFromSeconds(*(*float64)(ep.Data)), 0)
			snapDirty = true
			cacheChanged = true
			since := time.Duration(time.Now().UnixNano() - p.lastNotify.Load())
			if since >= posNotifyInterval {
				changed = true
			} else {
				p.posPending.Store(true)
			}
		} else if isNone && p.snap.CacheDuration != 0 {
			p.snap.CacheDuration = 0
			p.snap.CachedRanges = nil
			changed, snapDirty = true, true
		}
	case propColorMatrix:
		next := ""
		if hasStr {
			next = mpv.GoString(*(*unsafe.Pointer)(ep.Data))
		}
		if next != p.colorMatrixStr {
			p.colorMatrixStr = next
			colorMatrixStr, colorLevelsStr = p.colorMatrixStr, p.colorLevelsStr
			colorChanged, visualDirty, statsDirty = true, true, true
		}
	case propColorLevels:
		next := ""
		if hasStr {
			next = mpv.GoString(*(*unsafe.Pointer)(ep.Data))
		}
		if next != p.colorLevelsStr {
			p.colorLevelsStr = next
			colorMatrixStr, colorLevelsStr = p.colorMatrixStr, p.colorLevelsStr
			colorChanged, visualDirty, statsDirty = true, true, true
		}
	case propMediaTitle:
		if hasStr {
			p.snap.MediaTitle = bridgeDisplayName(mpv.GoString(*(*unsafe.Pointer)(ep.Data)), p.bridgeToken)
			changed, snapDirty = true, true
		} else if isNone {
			p.snap.MediaTitle = ""
			changed, snapDirty = true, true
		}
	case propSubDelay:
		if hasDouble {
			p.snap.SubDelay = durationFromSeconds(*(*float64)(ep.Data))
			changed, snapDirty, visualDirty = true, true, true
		}
	case propAudioDelay:
		if hasDouble {
			p.snap.AudioDelay = durationFromSeconds(*(*float64)(ep.Data))
			changed, snapDirty = true, true
		}
	case propSubScale:
		if hasDouble {
			p.snap.SubScale = *(*float64)(ep.Data)
			changed, snapDirty, visualDirty = true, true, true
		}
	case propSubPos:
		if hasDouble {
			p.snap.SubPos = int(math.Round(*(*float64)(ep.Data)))
			changed, snapDirty, visualDirty = true, true, true
		}
	case propPanscan:
		if hasDouble {
			p.snap.Panscan = *(*float64)(ep.Data)
			changed, snapDirty, visualDirty = true, true, true
		}
	}
	if snapDirty {
		p.publishSnapLocked()
	}
	p.mu.Unlock()
	if id == propHWDecCurrent && hasStr && p.fallbackPending {
		p.confirmCopyBack(p.CurrentHWDec())
	}
	if visualDirty {
		p.markVisualDirty()
	}
	if statsDirty {
		p.statsMetaGen.Add(1)
	}

	if newW > 0 && newH > 0 {
		p.renderer.SetVideoSize(newW, newH)
	}
	if colorChanged {
		if cs, ok := p.renderer.(colorSpaceSetter); ok {
			matrix, known := parseMPVColorMatrix(colorMatrixStr)
			fullRange := parseMPVColorLevels(colorLevelsStr)
			cs.SetColorSpace(matrix, known, fullRange)
		}
	}
	if tracksChanged {
		p.refreshTracks()
	}
	if chaptersChanged {
		p.refreshChapters()
	}
	if cacheChanged {
		p.refreshCacheRanges(false)
	}
	if changed {
		p.notifyUI()
	}
	if eofReached && p.opts.OnEndFile != nil && !p.closing.Load() {
		p.opts.OnEndFile(nil)
	}
}

func (p *Player) refreshVideoRotate() {
	changed := false
	// Read and publish under the same command lock as SetVideoRotate so a
	// queued notification cannot overwrite a newer rotation.
	err := p.withCommand(func() error {
		raw, err := p.client.GetPropertyString("video-rotate")
		if err != nil {
			return err
		}
		deg := parseRotate(raw)
		p.mu.Lock()
		changed = p.snap.VideoRotate != deg
		p.snap.VideoRotate = deg
		if changed {
			p.publishSnapLocked()
		}
		p.mu.Unlock()
		if changed {
			p.markVisualDirty()
			p.ssCache = screenshotCache{}
		}
		return nil
	})
	if err == nil && changed {
		p.notifyUI()
	}
}

func parseRotate(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

func (p *Player) recomputeStateLocked() {
	if p.snap.Err != nil {
		p.snap.State = StateError
		return
	}
	if !p.fileLoaded {
		return
	}
	switch {
	case p.snap.EOF:
		p.snap.State = StateEnded
	case p.snap.Buffering:
		p.snap.State = StateBuffering
	case p.snap.Paused:
		p.snap.State = StatePaused
	default:
		p.snap.State = StatePlaying
	}
}

// refreshTracks re-reads track-list into the Snapshot. It never invokes user
// callbacks; callers notify (outside cmdMu) afterwards.
func (p *Player) refreshTracks() {
	raw, err := p.client.GetPropertyNode("track-list")
	if err != nil {
		return
	}
	tracks := parseTrackList(raw)
	var activeAudio, activeSub, activeSecSub int64
	if len(tracks) > 0 {
		// Read explicit sid / secondary-sid so dual-subtitle selection never
		// conflates the secondary track with the primary subtitle track, while
		// still verifying the ID is actually selected in the loaded track-list.
		var propSub, propSecSub int64
		if s, err := p.client.GetPropertyString("sid"); err == nil {
			propSub = parseTrackID(s)
		}
		if s, err := p.client.GetPropertyString("secondary-sid"); err == nil {
			propSecSub = parseTrackID(s)
		}
		for _, tr := range tracks {
			if !tr.Selected {
				continue
			}
			switch tr.Type {
			case TrackAudio:
				activeAudio = tr.ID
			case TrackSub:
				switch {
				case propSecSub != 0 && tr.ID == propSecSub:
					activeSecSub = tr.ID
				case propSub != 0 && tr.ID == propSub:
					activeSub = tr.ID
				case activeSub == 0:
					activeSub = tr.ID
				}
			}
		}
	}
	p.mu.Lock()
	if p.bridgeToken != "" {
		for i := range tracks {
			tracks[i].Title = bridgeDisplayName(tracks[i].Title, p.bridgeToken)
			tracks[i].ExternalFilename = bridgeDisplayName(tracks[i].ExternalFilename, p.bridgeToken)
		}
	}
	p.snap.Tracks = tracks
	p.snap.AudioTrackID = activeAudio
	p.snap.SubTrackID = activeSub
	p.snap.SecondarySubTrackID = activeSecSub
	p.publishSnapLocked()
	p.mu.Unlock()
}

func (p *Player) refreshChapters() {
	raw, err := p.client.GetPropertyNode("chapter-list")
	if err != nil {
		return
	}
	chapters := parseChapters(raw)
	cur := -1
	if ch, err := p.client.GetPropertyInt64("chapter"); err == nil && ch >= 0 {
		cur = int(ch)
	}
	p.mu.Lock()
	p.snap.Chapters = chapters
	if len(chapters) == 0 {
		p.snap.Chapter = -1
	} else {
		p.snap.Chapter = cur
	}
	p.publishSnapLocked()
	p.mu.Unlock()
}

func (p *Player) refreshCacheRanges(force bool) {
	now := time.Now().UnixNano()
	if !force {
		prev := p.lastCacheRefresh.Load()
		if time.Duration(now-prev) < cacheRangesRefreshInterval {
			return
		}
	}
	p.lastCacheRefresh.Store(now)

	raw, err := p.client.GetPropertyNode("demuxer-cache-state")
	if err != nil {
		return
	}
	ranges := parseCacheRanges(raw)
	p.mu.Lock()
	p.snap.CachedRanges = ranges
	p.publishSnapLocked()
	p.mu.Unlock()
}

func setBestEffortOptions(client *mpv.Client, opts [][2]string) error {
	for _, kv := range opts {
		if err := client.SetOptionString(kv[0], kv[1]); err != nil {
			var mpvErr *mpv.Error
			if !errors.As(err, &mpvErr) || mpvErr.Code != mpv.ErrOptionNotFound {
				return fmt.Errorf("player: set option %s=%s: %w", kv[0], kv[1], err)
			}
		}
	}
	return nil
}

func applyQualityProfile(client *mpv.Client, profile QualityProfile) error {
	var opts [][2]string
	switch profile {
	case QualityDefault:
		opts = [][2]string{
			{"tone-mapping", "auto"},
			{"hdr-compute-peak", "auto"},
		}
	case QualityFast:
		opts = [][2]string{
			{"scale", "bilinear"},
			{"cscale", "bilinear"},
			{"dscale", "bilinear"},
			{"deband", "no"},
			{"tone-mapping", "clip"},
		}
	case QualityBalanced:
		opts = [][2]string{
			{"scale", "spline36"},
			{"cscale", "spline36"},
			{"dscale", "mitchell"},
			{"deband", "no"},
			{"tone-mapping", "spline"},
			{"hdr-compute-peak", "auto"},
		}
	case QualityHigh:
		opts = [][2]string{
			{"scale", "spline36"},
			{"cscale", "spline36"},
			{"dscale", "mitchell"},
			{"deband", "yes"},
			{"tone-mapping", "spline"},
			{"hdr-compute-peak", "auto"},
			{"icc-profile-auto", "yes"},
		}
	default:
		return fmt.Errorf("player: unknown quality profile %q", profile)
	}
	return setBestEffortOptions(client, opts)
}

func joinLangList(langs []string) string {
	var cleaned []string
	for _, l := range langs {
		if s := strings.TrimSpace(l); s != "" {
			cleaned = append(cleaned, s)
		}
	}
	return strings.Join(cleaned, ",")
}

func isHTTPURL(target string) bool {
	lower := strings.ToLower(strings.TrimSpace(target))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func hasVideoTrack(tracks []Track) bool {
	for _, t := range tracks {
		if t.Type == TrackVideo {
			return true
		}
	}
	return false
}

func parseChapters(raw any) []Chapter {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	out := make([]Chapter, 0, len(items))
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, Chapter{
			Index: i,
			Title: asString(m["title"]),
			Start: max(durationFromSeconds(asFloat64(m["time"])), 0),
		})
	}
	return out
}

func parseCacheRanges(raw any) []CacheRange {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	items, ok := m["seekable-ranges"].([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	out := make([]CacheRange, 0, len(items))
	for _, item := range items {
		rm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		start := max(durationFromSeconds(asFloat64(rm["start"])), 0)
		end := max(durationFromSeconds(asFloat64(rm["end"])), 0)
		if end > start {
			out = append(out, CacheRange{Start: start, End: end})
		}
	}
	return out
}

func parseTrackList(raw any) []Track {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	tracks := make([]Track, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		t := Track{
			ID:               asInt64(m["id"]),
			Type:             TrackType(asString(m["type"])),
			SrcID:            asInt64(m["src-id"]),
			Title:            asString(m["title"]),
			Lang:             asString(m["lang"]),
			Codec:            asString(m["codec"]),
			Selected:         asBool(m["selected"]),
			Default:          asBool(m["default"]),
			Forced:           asBool(m["forced"]),
			External:         asBool(m["external"]),
			ExternalFilename: asString(m["external-filename"]),
			Width:            int(asInt64(m["demux-w"])),
			Height:           int(asInt64(m["demux-h"])),
			FPS:              asFloat64(m["demux-fps"]),
			Channels:         int(asInt64(m["demux-channel-count"])),
			SampleRate:       int(asInt64(m["demux-samplerate"])),
		}
		tracks = append(tracks, t)
	}
	return tracks
}

func filterTracks(tracks []Track, kind TrackType) []Track {
	var out []Track
	for _, t := range tracks {
		if t.Type == kind {
			out = append(out, t)
		}
	}
	return out
}

func parseTrackID(s string) int64 {
	if s == "" || s == "no" || s == "auto" {
		return 0
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func asInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	default:
		return 0
	}
}

func asFloat64(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	default:
		return 0
	}
}
