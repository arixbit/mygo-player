package player

import "time"

// HWDecMode controls hardware video decoding in libmpv.
type HWDecMode string

const (
	// HWDecAutoSafe enables safe zero-copy hardware decoding (VideoToolbox on
	// macOS) and falls back to software decoding for unsupported streams.
	HWDecAutoSafe HWDecMode = "auto-safe"
	// HWDecAutoCopy enables safe copy-back hardware decoding (such as D3D11VA on
	// Windows, VA-API/NVDEC on Linux, or VideoToolbox copy-back on macOS) and
	// falls back to software decoding for unsupported streams. Default on Windows
	// and Linux.
	HWDecAutoCopy HWDecMode = "auto-copy"
	// HWDecVideoToolbox explicitly requests Apple VideoToolbox zero-copy decoding.
	HWDecVideoToolbox HWDecMode = "videotoolbox"
	// HWDecVideoToolboxCopy requests VideoToolbox decoding with copy-back.
	// This is the default on iOS.
	HWDecVideoToolboxCopy HWDecMode = "videotoolbox-copy"
	// HWDecD3D11VACopy explicitly requests Windows D3D11VA hardware decoding with copy-back.
	HWDecD3D11VACopy HWDecMode = "d3d11va-copy"
	// HWDecVAAPICopy explicitly requests Linux VA-API hardware decoding with copy-back.
	HWDecVAAPICopy HWDecMode = "vaapi-copy"
	// HWDecMediaCodec explicitly requests Android MediaCodec zero-copy hardware decoding.
	HWDecMediaCodec HWDecMode = "mediacodec"
	// HWDecMediaCodecCopy requests Android MediaCodec hardware decoding with copy-back.
	HWDecMediaCodecCopy HWDecMode = "mediacodec-copy"
	// HWDecNone disables hardware decoding (software decoding only).
	HWDecNone HWDecMode = "no"
)

// Keep NV12 as-is. P010 copy-back frames have a color cast on iOS GLES.
// Excluding the big-endian alternative lets FFmpeg negotiate native planar
// 10-bit YUV without forcing all inputs through a fixed pixel format.
const iosVideoFormatFilter = "noformat=pix_fmts=p010le|yuv420p10be"

// QualityProfile selects a built-in video scaling and HDR tone-mapping preset.
// GPU-only options (such as libplacebo scalers and debanding) are applied on a
// best-effort basis so software-only libmpv builds ignore them cleanly.
type QualityProfile string

const (
	// QualityDefault enables balanced defaults: audio pitch correction on
	// speed changes, automatic HDR-to-SDR tone mapping, and automatic subtitle
	// charset detection.
	QualityDefault QualityProfile = ""
	// QualityFast favors lower GPU/CPU load (bilinear scaling, no debanding).
	QualityFast QualityProfile = "fast"
	// QualityBalanced enables sharp spline36/mitchell scaling and spline HDR
	// tone mapping with automatic peak detection.
	QualityBalanced QualityProfile = "balanced"
	// QualityHigh enables spline36/mitchell scaling, debanding, spline HDR
	// tone mapping, and automatic display ICC color management where supported.
	QualityHigh QualityProfile = "high"
)

// ScreenshotMode controls what layers Player.Screenshot captures.
type ScreenshotMode string

const (
	// ScreenshotSubtitles captures the video frame with subtitles rendered on
	// top (default).
	ScreenshotSubtitles ScreenshotMode = "subtitles"
	// ScreenshotVideo captures the raw video frame without subtitles or OSD.
	ScreenshotVideo ScreenshotMode = "video"
	// ScreenshotWindow captures libmpv's rendered frame, including scaling,
	// letterboxing and subtitles, before View adds any outer black bars.
	ScreenshotWindow ScreenshotMode = "window"
)

// Chapter describes a named timeline marker reported by libmpv.
type Chapter struct {
	Index int
	Title string
	Start time.Duration
}

// CacheRange represents a contiguous buffered time span in the demuxer cache.
type CacheRange struct {
	Start time.Duration
	End   time.Duration
}

// PlaybackStats holds on-demand technical telemetry queried via Player.Stats.
type PlaybackStats struct {
	FileFormat      string
	VideoCodec      string
	VideoWidth      int
	VideoHeight     int
	VideoFPS        float64
	EstimatedFPS    float64
	VideoBitrate    int64
	PixelFormat     string
	HWPixelFormat   string
	HWDec           string
	ColorMatrix     string
	ColorPrimaries  string
	ColorTransfer   string
	ColorLevels     string
	HDR             bool
	AudioCodec      string
	AudioChannels   int
	AudioSampleRate int
	AudioBitrate    int64
	DroppedFrames   int64
	DecoderDrops    int64
	AVSync          time.Duration
	CacheDuration   time.Duration
	CacheBytes      int64
	CacheSpeed      int64
}

// SubtitleFlag controls how AddSubtitleFile treats a newly added subtitle track.
type SubtitleFlag string

const (
	// SubtitleSelect loads and immediately activates the subtitle track (default).
	SubtitleSelect SubtitleFlag = "select"
	// SubtitleAuto loads the subtitle track without overriding an active track.
	SubtitleAuto SubtitleFlag = "auto"
	// SubtitleCached loads the subtitle track without selecting it.
	SubtitleCached SubtitleFlag = "cached"
)

// TrackType identifies the kind of media stream in a Track.
type TrackType string

const (
	TrackVideo TrackType = "video"
	TrackAudio TrackType = "audio"
	TrackSub   TrackType = "sub"
)

// Track describes a video, audio, or subtitle stream reported by libmpv.
type Track struct {
	ID               int64
	Type             TrackType
	SrcID            int64
	Title            string
	Lang             string
	Codec            string
	Selected         bool
	Default          bool
	Forced           bool
	External         bool
	ExternalFilename string
	Width            int
	Height           int
	FPS              float64
	Channels         int
	SampleRate       int
}

// State represents the playback lifecycle state of a Player.
type State int

const (
	StateIdle State = iota
	StateLoading
	StatePlaying
	StatePaused
	StateBuffering
	StateEnded
	StateError
)

func (s State) String() string {
	switch s {
	case StateIdle:
		return "idle"
	case StateLoading:
		return "loading"
	case StatePlaying:
		return "playing"
	case StatePaused:
		return "paused"
	case StateBuffering:
		return "buffering"
	case StateEnded:
		return "ended"
	case StateError:
		return "error"
	default:
		return "unknown"
	}
}

// Options configures a new Player created by New.
type Options struct {
	// HWDec configures hardware decoding. Defaults to HWDecVideoToolboxCopy
	// on iOS, HWDecAutoSafe on macOS, and HWDecAutoCopy on Windows and Linux.
	// On Windows, leaving HWDec empty allows a one-time software fallback
	// for sustained D3D11 frame drops in local, seekable 4K60 H.264 files.
	// Set HWDec explicitly (including HWDecAutoCopy) to opt out.
	HWDec HWDecMode
	// Quality selects a built-in scaling and HDR tone-mapping preset
	// (QualityDefault, QualityFast, QualityBalanced, QualityHigh).
	Quality QualityProfile
	// KeepOpen keeps the last frame visible when playback reaches EOF.
	// Defaults to true when KeepOpen is nil.
	KeepOpen *bool
	// Volume sets initial volume in [0, 100] (or higher for software boost).
	// Defaults to 100 when <= 0 (also with StartMuted, so unmuting is audible).
	Volume float64
	// StartMuted mutes audio on creation without changing Volume.
	StartMuted bool
	// Loop loops the current file indefinitely when true.
	Loop bool
	// PreferredAudioLangs sets ordered ISO 639 language codes for automatic
	// audio track selection (e.g. []string{"jpn", "ja", "eng"}).
	PreferredAudioLangs []string
	// PreferredSubLangs sets ordered ISO 639 language codes for automatic
	// subtitle track selection (e.g. []string{"zh", "chs", "sc", "chi", "eng"}).
	PreferredSubLangs []string
	// SubtitleCodepage sets libmpv's subtitle charset ("auto" by default,
	// which uses uchardet when built in; or explicit encodings like "gb18030").
	SubtitleCodepage string
	// NetworkReconnect automatically configures FFmpeg HTTP(S) reconnection
	// (reconnect=1,reconnect_streamed=1,reconnect_delay_max=5) for HTTP/HTTPS
	// URLs so brief network drops recover seamlessly. Defaults to true when nil.
	NetworkReconnect *bool
	// MaxSWRenderDim caps the longest rendered dimension (in pixels) for the
	// software render path (Windows/Linux). 0 (default) uses the video's
	// longest side (1920 until known). Positive values set an explicit cap.
	// Negative values disable the cap. The 7680 safety limit always applies.
	MaxSWRenderDim int
	// PreventSleep uses mygo.Power.KeepAwake while playback is active (keeping
	// the display awake for video, or the system awake for audio-only media)
	// when running inside a MyGo App. Defaults to true when nil.
	PreventSleep *bool
	// PauseOnLockScreen automatically pauses active playback when the screen
	// locks or the system suspends (via mygo.Power). Defaults to true when nil.
	PauseOnLockScreen *bool
	// HTTPHeaders sets default HTTP headers sent for network streams.
	HTTPHeaders map[string]string
	// UserAgent sets the default HTTP User-Agent for network streams.
	UserAgent string
	// Referrer sets the default HTTP Referer header for network streams.
	Referrer string
	// AudioOutput overrides mpv's "ao" option (e.g. "null" for headless tests).
	// Defaults to "wasapi" on Windows and mpv's native default on macOS
	// (CoreAudio) and Linux (PipeWire/PulseAudio/ALSA).
	AudioOutput string
	// LogLevel enables libmpv log callbacks ("fatal", "error", "warn", "info", "v", "debug").
	// Empty disables log message delivery.
	LogLevel string
	// ExtraOptions sets arbitrary libmpv options before mpv_initialize.
	// On iOS, setting "vf" replaces the default P010 color correction.
	ExtraOptions map[string]string
	// OnLog receives libmpv, rendering and iOS subtitle font diagnostics when LogLevel is set.
	// Runs on the player's background event goroutine.
	OnLog func(level, prefix, text string)
	// OnStateChange is invoked when playback state, tracks, metadata or RenderErr change.
	// Position-only updates are throttled to about one call per 100ms (the
	// Snapshot itself keeps full precision); state changes and seeks notify
	// immediately. Usually runs on the player's background event goroutine
	// (or the goroutine calling Open/Stop/track methods, after internal locks
	// are released). Calling any Player method, including Close, is safe.
	OnStateChange func()
	// OnEndFile is invoked when playback of a file ends (EOF, stop, or error).
	// With KeepOpen (default) the file stays loaded at EOF, so OnEndFile(nil)
	// is delivered once when EOF is first reached; replaying (Play/seek back)
	// or opening media re-arms it, and a later Stop/Open of the same ended
	// file does not report it again. Errors carry a readable libmpv message.
	// Runs on the player's background event goroutine; calling Close is safe.
	OnEndFile func(err error)
}

// OpenOptions configures per-file playback parameters passed to Player.Open.
type OpenOptions struct {
	// Headers overrides or supplements HTTP headers for this media source.
	// Per-open headers are automatically reset on subsequent Open calls.
	Headers map[string]string
	// UserAgent overrides the HTTP User-Agent for this media source.
	UserAgent string
	// Referrer overrides the HTTP Referer for this media source.
	Referrer string
	// StartTime seeks to the given position when opening the media.
	StartTime time.Duration
	// Paused opens the media paused on its first frame.
	Paused bool
	// Subtitles specifies external subtitle files to attach automatically.
	Subtitles []string
	// NetworkAcceleration routes this HTTP(S) media through the Go bridge
	// for bounded parallel range reads and HLS VOD prefetch. Off by default.
	// Leave off for live, metered or already proxied sources.
	NetworkAcceleration bool
}

// Snapshot is an immutable point-in-time summary of player state suitable for
// reading in UI view functions without taking locks repeatedly.
type Snapshot struct {
	// SubtitleFontStatus reports iOS fallback font preparation for the current subtitles.
	SubtitleFontStatus SubtitleFontStatus
	State              State
	Position           time.Duration
	Duration           time.Duration
	Volume             float64
	Muted              bool
	Speed              float64
	Paused             bool
	Buffering          bool
	// Seeking reports whether libmpv is resolving a seek before the target
	// frame is decoded. Position may already reflect the pending target while
	// Seeking is true.
	Seeking             bool
	EOF                 bool
	VideoWidth          int
	VideoHeight         int
	CurrentHWDec        string
	MediaTitle          string
	AudioTrackID        int64
	SubTrackID          int64
	SubVisible          bool
	SecondarySubTrackID int64
	SecondarySubVisible bool
	Tracks              []Track
	Chapter             int
	Chapters            []Chapter
	CacheDuration       time.Duration
	CachedRanges        []CacheRange
	// Err reports a media load or playback failure in StateError.
	Err error
	// RenderErr is the first error in an ongoing rendering failure. It clears
	// when output recovers. Audio and the playback state can continue meanwhile.
	RenderErr error

	// DownloadSpeed reports upstream body bytes read over the last second
	// (including prefetch), or zero when idle or acceleration is off.
	DownloadSpeed int64

	// SubDelay is the subtitle delay (see SetSubtitleDelay).
	SubDelay time.Duration
	// AudioDelay is the audio delay (see SetAudioDelay).
	AudioDelay time.Duration
	// SubScale is the subtitle scale factor (default 1.0).
	SubScale float64
	// SubPos is the vertical subtitle position in percent (default 100).
	SubPos int
	// VideoRotate is the clockwise video rotation in degrees.
	VideoRotate int
	// Panscan is the crop-to-fill amount in [0, 1] (see SetPanscan).
	Panscan float64
	// Seekable reports whether libmpv can seek in the current media (false
	// for most live streams, and until the file is loaded).
	Seekable bool
}
