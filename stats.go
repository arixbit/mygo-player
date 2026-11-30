package player

import "strings"

// Stats queries live technical playback telemetry (codecs, frame rates, drops,
// hardware decoding, color/HDR metadata, audio format, A/V sync, and cache
// state) on demand without adding per-frame event overhead.
func (p *Player) Stats() (PlaybackStats, error) {
	var st PlaybackStats
	err := p.withCommand(func() error {
		c := p.client
		st.FileFormat, _ = c.GetPropertyString("file-format")
		st.VideoCodec, _ = c.GetPropertyString("video-codec")
		if v, err := c.GetPropertyInt64("video-params/dw"); err == nil {
			st.VideoWidth = int(v)
		}
		if v, err := c.GetPropertyInt64("video-params/dh"); err == nil {
			st.VideoHeight = int(v)
		}
		if v, err := c.GetPropertyFloat64("container-fps"); err == nil {
			st.VideoFPS = v
		}
		if v, err := c.GetPropertyFloat64("estimated-vf-fps"); err == nil {
			st.EstimatedFPS = v
		}
		if v, err := c.GetPropertyFloat64("video-bitrate"); err == nil && v > 0 {
			st.VideoBitrate = int64(v)
		}
		st.PixelFormat, _ = c.GetPropertyString("video-params/pixelformat")
		st.HWPixelFormat, _ = c.GetPropertyString("video-params/hw-pixelformat")
		st.HWDec, _ = c.GetPropertyString("hwdec-current")
		st.ColorMatrix, _ = c.GetPropertyString("video-params/colormatrix")
		st.ColorPrimaries, _ = c.GetPropertyString("video-params/primaries")
		st.ColorTransfer, _ = c.GetPropertyString("video-params/gamma")
		st.ColorLevels, _ = c.GetPropertyString("video-params/colorlevels")
		st.HDR = isHDRTransfer(st.ColorTransfer)

		st.AudioCodec, _ = c.GetPropertyString("audio-codec")
		if v, err := c.GetPropertyInt64("audio-params/channel-count"); err == nil {
			st.AudioChannels = int(v)
		}
		if v, err := c.GetPropertyInt64("audio-params/samplerate"); err == nil {
			st.AudioSampleRate = int(v)
		}
		if v, err := c.GetPropertyFloat64("audio-bitrate"); err == nil && v > 0 {
			st.AudioBitrate = int64(v)
		}

		if v, err := c.GetPropertyInt64("frame-drop-count"); err == nil {
			st.DroppedFrames = v
		}
		if v, err := c.GetPropertyInt64("decoder-frame-drop-count"); err == nil {
			st.DecoderDrops = v
		}
		if v, err := c.GetPropertyFloat64("avsync"); err == nil {
			st.AVSync = durationFromSeconds(v)
		}
		if v, err := c.GetPropertyFloat64("demuxer-cache-duration"); err == nil && v > 0 {
			st.CacheDuration = durationFromSeconds(v)
		}
		if v, err := c.GetPropertyInt64("cache-speed"); err == nil && v > 0 {
			st.CacheSpeed = v
		}
		if raw, err := c.GetPropertyNode("demuxer-cache-state"); err == nil {
			if m, ok := raw.(map[string]any); ok {
				if fw := asInt64(m["fw-bytes"]); fw > 0 {
					st.CacheBytes = fw
				}
			}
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
