English | [中文文档](README_ZH.md)

# mygo-player

[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/plugins)

A native video player plugin for [MyGo](https://github.com/egoist/mygo), powered by libmpv (zero cgo on desktops, GPU rendering on macOS, iOS, and Android). Use it for MKV and other media formats, multiple audio and subtitle tracks, or streams that need authentication. MyGo's built-in `ui/video` is suitable for simple clips and web playback.

For the iOS frame-sharing path, resource reuse behavior, measured results, and compatibility fallbacks, see [iOS playback performance notes (Chinese)](docs/ios-playback-performance.md).

![Example player with subtitles and an audio track menu over a 4K video](docs/screenshot.webp)

Sample footage: *Big Buck Bunny* (© 2008 Blender Foundation, CC-BY 3.0).

## Install and run

Use the Go and MyGo versions in [go.mod](go.mod). Prebuilt LGPL-2.1+ libmpv is supported for macOS, Windows, Linux (amd64/arm64), iOS (arm64 / simulator), and Android (arm64-v8a / x86_64). `mygo dev` and `mygo build` discover desktop libraries through [internal/desktopmpv/mygo-plugin.json](internal/desktopmpv/mygo-plugin.json) and bundle mobile libraries via the `internal/mobilempv` native module. On iOS, the default is `VideoToolbox` copy-back decoding. OpenGL ES and Metal share the rendered frame through `IOSurface` without another copy. Android uses `MediaCodec` with a zero-copy OpenGL ES `SurfaceView`. Packages that import this plugin can also build for `js/wasm`, where `player.New` returns `errors.ErrUnsupported`.

This branch targets MyGo 1.0.0-beta.18. Run the example from this checkout. For MyGo 0.11.1, use [mygo-player v0.8.0](https://github.com/arixbit/mygo-player/tree/v0.8.0).

```bash
CGO_ENABLED=0 go run ./examples/player /path/to/video.mkv
```

In the example player, drop a video onto the window or choose one with Cmd+O on macOS or Ctrl+O on Windows and Linux. Drop a subtitle file onto a playing video to add it. Control tooltips show the other keyboard shortcuts.

## Embed a player

```go
package main

import (
	"log"

	player "github.com/arixbit/mygo-player"
	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func main() {
	mygo.App.WhenReady(func() {
		p, err := player.New(player.Options{
			LogLevel: "error",
			OnLog: func(level, prefix, text string) {
				if prefix == "render" {
					log.Print(text)
				}
			},
			OnEndFile: func(err error) {
				if err != nil {
					log.Printf("Playback failed: %v", err)
				}
			},
		})
		if err != nil {
			log.Fatal(err)
		}
		if err := p.Open("/path/to/movie.mkv", player.OpenOptions{
			Subtitles: []string{"/path/to/movie.srt"},
		}); err != nil {
			log.Fatal(err)
		}

		win := mygo.NewWindow(mygo.WindowOptions{
			Title:  "Player",
			Width:  1024,
			Height: 600,
			Content: ui.View(func() {
				player.View(p).Style(s.Size(s.Fill))
			}),
		})
		win.OnClosed(func() { _ = p.Close() })
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
```

`player.View` is part of MyGo's scene graph. Place controls and other overlays above it using ordinary MyGo layout. The [API reference](https://pkg.go.dev/github.com/arixbit/mygo-player) covers track selection, subtitle and audio timing, chapters, hardware decoding, buffered seeking, screenshots, and playback stats.

`Open` loads media asynchronously. A returned error rejects the request and keeps the current media. A nil return means libmpv accepted the replacement. The previous media can stop before the new file loads. Handle load and playback failures in `OnEndFile(err)` or read `Snapshot.Err` in `StateError` from `OnStateChange`. A nil end error can also mean a stop or replacement.

If audio plays without a picture, check `Snapshot.RenderErr` on state changes. It reports the first rendering error until output recovers, independently of playback errors. The example player shows it over the video. With error logging enabled, `OnLog` receives rendering diagnostics under the `render` prefix.

On macOS, iOS, Windows and Linux the default render buffer is capped at the video's longest side (1920 pixels until known). In larger views, the compositor fits the picture and subtitles to the view and adds the black bars. With panscan enabled, libmpv retains the viewport aspect ratio for cropping. `FrameSize()` reports the rendered size before compositing. On Windows and Linux, set `MaxSWRenderDim` to a positive pixel limit for finer subtitles or a smaller buffer, or a negative value to disable automatic capping. The 7680-pixel safety limit still applies. Android uses the native SurfaceView size.

On iOS, if a visible subtitle is missing a Han glyph and the player found no usable system Chinese font, it can fetch Noto Sans SC (8.3 MB) from the upstream Noto repository. The font is omitted from the app bundle. The player verifies and caches it in the app's cache directory, then redraws the subtitles at the current position. A valid cache works offline. Apps supplying their own font via `ExtraOptions` retain control.

The example handles `Snapshot.SubtitleFontStatus` in its controls. Custom hosts should show a download button for `SubtitleFontNeedsDownload`, a retry button for `SubtitleFontFailed`, and call `p.DownloadSubtitleFont()` on tap. The player automatically downloads on an online, unmetered connection. Metered connections and Low Data Mode require a tap.

Windows defaults to `auto-copy`. For seekable local 4K60 H.264 files, sustained frame drops with D3D11 copy-back trigger a one-time switch to software decoding for the current file. This can briefly interrupt playback and increase CPU use. The next `Open` retries hardware decoding. Set `Options.HWDec` explicitly (including `player.HWDecAutoCopy`) to disable automatic fallback.

For streaming, pass request headers with each call to `Open`. Per-open headers reset on the next accepted request. Defaults configured on the player continue to apply.

```go
err := p.Open("https://media.example.com/episode.mkv", player.OpenOptions{
	Headers:   map[string]string{"Authorization": "Bearer your-token"},
	UserAgent: "MyApp/1.0",
	Referrer:  "https://media.example.com/",
})
```

### Network acceleration and download speed

For large files limited per connection or on-demand HLS, opt in for one playback session.

```go
err := p.Open("https://media.example.com/movie.mp4", player.OpenOptions{
	NetworkAcceleration: true,
})
```

Acceleration defaults to off on every `Open`. Enabling it routes HTTP(S) media through the Go loopback bridge on desktop, iOS, and Android. For large files with range support and a strong `ETag`, the bridge streams the first 1 MiB and reads subsequent chunks with up to six concurrent requests. Without a reliable version identifier it keeps reading the original response.

For ordinary HLS VOD the bridge prefetches up to two segments, retaining at most 8 MiB each. Playback can consume a segment as it downloads. Seeking cancels obsolete prefetches in the same playlist. Live and byte-range playlists skip segment prefetch. Read-ahead can consume extra data. Leave it off for metered connections, live streams and sources already using a download proxy.

Poll `p.Snapshot().DownloadSpeed` for upstream response body bytes read over roughly the last second (B/s). Prefetch counts once, including when the player later reads those bytes from memory. Idle, stopped and non-accelerated sessions report zero. This measures upstream reads independently of libmpv's `PlaybackStats.CacheSpeed`.

On Android, the player fetches HTTP and HTTPS media, HLS playlists and segments, and external subtitles through a loopback bridge. Go verifies upstream HTTPS against Android system roots, preferring Conscrypt's active APEX certificate directory. This networking path uses sockets directly. App-specific Network Security Configuration rules for custom trust anchors, certificate pins, and cleartext access do not apply to it.

## Use your own libmpv

`player.Load()` and `player.New()` require libmpv client API 2.x and the required symbols. An incompatible API error includes the detected version. You can correct the library path and retry a failed load. The API version is separate from the mpv release number.

Set `MYGO_NATIVE_MPV` to the absolute path of your shared library on desktop (or `MYGO_NATIVE_MPV_IOS_XCFRAMEWORK` / `MYGO_NATIVE_MPV_ANDROID_DIR` when building mobile apps locally). Build scripts are available for [macOS](scripts/build-libmpv-macos.sh), [iOS](scripts/build-libmpv-ios.sh), [Android](scripts/build-libmpv-android.sh), [Windows](scripts/build-libmpv-windows.sh), and [Linux](scripts/build-libmpv-linux.sh).

## License

The Go source, examples, and build scripts use the [MIT License](LICENSE). The libmpv binaries on GitHub Releases use LGPL 2.1 or later. See the [third-party license and relinking notes](THIRD_PARTY_LICENSES.md) if you distribute an app that bundles libmpv.
