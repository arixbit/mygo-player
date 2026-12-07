package player

import "strings"

type statsMetaCache struct {
	valid           bool
	gen             uint64
	FileFormat      string
	VideoCodec      string
	VideoWidth      int
	VideoHeight     int
	VideoFPS        float64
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
}

// Stats queries live technical playback telemetry (codecs, frame rates, drops,
// hardware decoding, color/HDR metadata, audio format, A/V sync, and cache
// state) on demand without adding per-frame event overhead.
func (p *Player) Stats() (PlaybackStats, error) {
	var st PlaybackStats
	err := p.withCommand(func() error {
		c := p.client
		gen := p.statsMetaGen.Load()
		mc := &p.statsMeta
		if !mc.valid || mc.gen != gen {
			var next statsMetaCache
			next.FileFormat, _ = c.GetPropertyString("file-format")
			next.VideoCodec, _ = c.GetPropertyString("video-codec")
			if v, err := c.GetPropertyInt64("video-params/dw"); err == nil {
				next.VideoWidth = int(v)
			}
			if v, err := c.GetPropertyInt64("video-params/dh"); err == nil {
				next.VideoHeight = int(v)
			}
			if v, err := c.GetPropertyFloat64("container-fps"); err == nil {
				next.VideoFPS = v
			}
			next.PixelFormat, _ = c.GetPropertyString("video-params/pixelformat")
			next.HWPixelFormat, _ = c.GetPropertyString("video-params/hw-pixelformat")
			next.HWDec, _ = c.GetPropertyString("hwdec-current")
			next.ColorMatrix, _ = c.GetPropertyString("video-params/colormatrix")
			next.ColorPrimaries, _ = c.GetPropertyString("video-params/primaries")
			next.ColorTransfer, _ = c.GetPropertyString("video-params/gamma")
			next.ColorLevels, _ = c.GetPropertyString("video-params/colorlevels")
			next.HDR = isHDRTransfer(next.ColorTransfer)

			next.AudioCodec, _ = c.GetPropertyString("audio-codec")
			if v, err := c.GetPropertyInt64("audio-params/channel-count"); err == nil {
				next.AudioChannels = int(v)
			}
			if v, err := c.GetPropertyInt64("audio-params/samplerate"); err == nil {
				next.AudioSampleRate = int(v)
			}
			// Only cache once the file is loaded, active track decoders have
			// populated metadata, and no invalidation raced with our query.
			p.mu.RLock()
			loaded := p.fileLoaded
			var expectVideo, expectAudio bool
			for _, tr := range p.snap.Tracks {
				if !tr.Selected {
					continue
				}
				switch tr.Type {
				case TrackVideo:
					expectVideo = true
				case TrackAudio:
					expectAudio = true
				}
			}
			p.mu.RUnlock()
			ready := loaded && next.FileFormat != "" &&
				(next.VideoCodec != "" || next.AudioCodec != "") &&
				(!expectVideo || (next.VideoCodec != "" && next.VideoWidth > 0)) &&
				(!expectAudio || (next.AudioCodec != "" && next.AudioSampleRate > 0))
			if ready && p.statsMetaGen.Load() == gen {
				next.valid = true
				next.gen = gen
			}
			*mc = next
		}

		st.FileFormat = mc.FileFormat
		st.VideoCodec = mc.VideoCodec
		st.VideoWidth = mc.VideoWidth
		st.VideoHeight = mc.VideoHeight
		st.VideoFPS = mc.VideoFPS
		st.PixelFormat = mc.PixelFormat
		st.HWPixelFormat = mc.HWPixelFormat
		st.HWDec = mc.HWDec
		st.ColorMatrix = mc.ColorMatrix
		st.ColorPrimaries = mc.ColorPrimaries
		st.ColorTransfer = mc.ColorTransfer
		st.ColorLevels = mc.ColorLevels
		st.HDR = mc.HDR
		st.AudioCodec = mc.AudioCodec
		st.AudioChannels = mc.AudioChannels
		st.AudioSampleRate = mc.AudioSampleRate

		// Always query live dynamic playback telemetry fresh without error-path allocations.
		if v, ok := c.TryGetPropertyFloat64("estimated-vf-fps"); ok {
			st.EstimatedFPS = v
		}
		if v, ok := c.TryGetPropertyFloat64("video-bitrate"); ok && v > 0 {
			st.VideoBitrate = int64(v)
		}
		if v, ok := c.TryGetPropertyFloat64("audio-bitrate"); ok && v > 0 {
			st.AudioBitrate = int64(v)
		}
		if v, ok := c.TryGetPropertyInt64("frame-drop-count"); ok {
			st.DroppedFrames = v
		}
		if v, ok := c.TryGetPropertyInt64("decoder-frame-drop-count"); ok {
			st.DecoderDrops = v
		}
		if v, ok := c.TryGetPropertyFloat64("avsync"); ok {
			st.AVSync = durationFromSeconds(v)
		}
		if v, ok := c.TryGetPropertyFloat64("demuxer-cache-duration"); ok && v > 0 {
			st.CacheDuration = durationFromSeconds(v)
		}
		if v, ok := c.TryGetPropertyInt64("cache-speed"); ok && v > 0 {
			st.CacheSpeed = v
		}
		if fw, ok, err := c.GetPropertyNodeMapInt64("demuxer-cache-state", "fw-bytes"); err == nil && ok && fw > 0 {
			st.CacheBytes = fw
		}
		return nil
	})
	return st, err
}

func isHDRTransfer(gamma string) bool {
	switch strings.ToLower(strings.TrimSpace(gamma)) {
	case "pq", "hlg", "st2084", "arib-std-b67", "v-log", "s-log1", "s-log2", "dolbyvision":
		return true
	default:
		return false
	}
}
