[English](README.md) | 中文文档

# mygo-player

[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/plugins)

面向 [MyGo](https://github.com/egoist/mygo) 的跨端原生视频播放器插件，使用 libmpv（桌面端零 cgo，macOS / iOS / Android 支持 GPU 渲染）。适合播放 MKV 等媒体、切换多音轨与 ASS/SRT 字幕、访问需要鉴权的流媒体。简单短片和网页播放可使用 MyGo 内置的 `ui/video`。

iOS 的帧共享实现、资源复用、实测数据和兼容性回退见 [iOS 播放实现与性能说明](docs/ios-playback-performance.md)。

![示例播放器在 4K 视频上叠加字幕和音轨菜单](docs/screenshot.webp)

演示片段为 *Big Buck Bunny*（© 2008 Blender Foundation，CC-BY 3.0）。

## 安装和运行

Go 和 MyGo 版本见 [go.mod](go.mod)。LGPL 2.1+ 预构建 libmpv 支持 macOS、Windows、Linux（amd64/arm64）、iOS（arm64 / 模拟器，默认使用 VideoToolbox 硬解回拷，OpenGL ES 和 Metal 通过 IOSurface 零拷贝共享画面）以及 Android（arm64-v8a / x86_64，MediaCodec + OpenGL ES SurfaceView 零拷贝）。`mygo dev` 和 `mygo build` 在桌面端通过 [internal/desktopmpv/mygo-plugin.json](internal/desktopmpv/mygo-plugin.json) 发现动态库，在移动端通过 `internal/mobilempv` 原生模块自动打包。导入插件的应用也可构建为 `js/wasm`，该平台的 `player.New` 返回 `errors.ErrUnsupported`。

本分支适配 MyGo 1.0.0-beta.18。请在本分支的仓库根目录运行示例。使用 MyGo 0.11.1 的项目可继续使用 [mygo-player v0.8.0](https://github.com/arixbit/mygo-player/tree/v0.8.0)。

```bash
CGO_ENABLED=0 go run ./examples/player /path/to/video.mkv
```

把视频拖入示例播放器窗口，或按 Cmd+O（macOS）/ Ctrl+O（Windows 和 Linux）选择视频。把字幕文件拖到正在播放的视频上即可加载。其他快捷键见控件提示。

## 在应用中嵌入

见英文指南的[完整启动示例](README.md#embed-a-player)。在 `mygo.App.WhenReady` 中创建播放器，调用 `Open`，在窗口内容中放入 `player.View(p).Style(s.Size(s.Fill))`，并在关闭窗口时调用 `Close`。

`player.View` 参与 MyGo 场景图合成，可用 MyGo 布局将控制栏、弹幕和其他界面元素叠在画面上。[API 参考](https://pkg.go.dev/github.com/arixbit/mygo-player)涵盖选轨、音画与字幕微调、章节、硬解、缓冲寻帧、截图和播放统计。

`Open` 异步加载媒体。直接返回错误时，原媒体继续保持原来的播放状态。返回 `nil` 表示 libmpv 已接受替换请求，旧片可能在新片加载完成前停止。加载或播放失败时，检查 `OnEndFile(err)` 的非空错误，或在 `OnStateChange` 中读取 `StateError` 下的 `Snapshot.Err`。停止和切换媒体也可能触发 `OnEndFile(nil)`。

有声音却没画面时，在状态变化后检查 `Snapshot.RenderErr`。它保留连续渲染失败中的第一个错误，输出恢复后自动清空，不影响播放状态。示例播放器会在画面上显示原因。开启错误级别日志后，`OnLog` 也会收到前缀为 `render` 的诊断信息。

macOS、iOS、Windows 和 Linux 默认将缓冲区长边限制在视频长边以内，片源尺寸未知时暂用 1920 像素。视图较大时，合成器负责缩放画面和字幕，并补齐黑边。开启裁切铺满后，libmpv 保留视口比例进行裁切。`FrameSize()` 返回合成前的实际渲染尺寸。Windows 和 Linux 可用正数 `MaxSWRenderDim` 指定长边上限，兼顾字幕清晰度和开销。负数关闭自动限制，仍保留 7680 像素的安全上限。Android 沿用原生 SurfaceView 尺寸。

Windows 默认使用 `auto-copy`。播放可定位的本地 4K60 H.264 文件时，如果 D3D11 回读路径持续掉帧，播放器会为当前文件切换一次软解。切换时可能短暂停顿，CPU 占用也可能增加。下次 `Open` 会重新尝试硬解。显式设置 `Options.HWDec`（包括 `player.HWDecAutoCopy`）可关闭自动回退。

播放鉴权流时随每次 `Open` 传入请求头。下一次请求被接受后会重置单次请求头，播放器的默认请求头继续生效。

```go
err := p.Open("https://media.example.com/episode.mkv", player.OpenOptions{
	Headers:   map[string]string{"Authorization": "Bearer your-token"},
	UserAgent: "MyApp/1.0",
	Referrer:  "https://media.example.com/",
})
```

iOS 上，如果正在显示的字幕缺少汉字，且播放器没有找到可用的系统中文字体，就会按需从 Noto 上游下载 Noto Sans SC（8.3 MB）。首装包不含这份字库。播放器校验文件后存入应用缓存，当前字幕在原进度重新绘制。缓存有效时可离线使用。通过 `ExtraOptions` 指定字幕字体、目录或提供方的宿主仍自行管理字体。

示例播放器已接入下载提示。自定义宿主可在 `Snapshot.SubtitleFontStatus` 为 `SubtitleFontNeedsDownload` 时显示下载按钮，为 `SubtitleFontFailed` 时显示重试按钮，点击后调用 `p.DownloadSubtitleFont()`。网络在线且未标记为计费或低数据模式时自动下载，计费网络或低数据模式下等待用户点击。

### 网络加速与下载速度

对单连接限速的大文件或 HLS 点播，可以在本次播放启用网络加速。

```go
err := p.Open("https://media.example.com/movie.mp4", player.OpenOptions{
	NetworkAcceleration: true,
})
```

默认关闭，每次 `Open` 单独选择。开启后，桌面端、iOS 和 Android 通过插件的 Go 回环服务读取 HTTP(S) 媒体。源站支持 Range 并提供强 `ETag` 时，大文件先顺序传输首个 1 MiB，再用最多 6 路并发读取后续分块。无法确认文件版本时，沿用原连接顺序读取。

普通 HLS 点播最多预取后续 2 片，每片最多保留 8 MiB。播放时可直接读取正在预取的分片，跳转后会取消同一播放列表中不再需要的预取。直播和按字节范围切片的列表不预取。预取可能增加流量，计费网络、直播和已有下载代理的来源建议保持关闭。

播放时读取 `p.Snapshot().DownloadSpeed` 获取最近约一秒从上游读取的响应体字节数（B/s），含预取，缓存命中不重复计数。空闲、停止或未开启时返回 0。该值与 libmpv 的缓存读取速度 `PlaybackStats.CacheSpeed` 含义不同。

在 Android 上，播放器通过本地回环服务获取 HTTP 和 HTTPS 媒体、HLS 播放列表和分片，以及外部字幕。Go 使用 Android 系统根证书验证上游 HTTPS，优先读取 Conscrypt 的 APEX 证书目录。这条网络路径直接使用套接字，应用 Network Security Configuration 中的自定义信任根、证书固定和明文访问策略不会自动生效。

## 使用自己的 libmpv

`player.Load()` 和 `player.New()` 会检查 libmpv 客户端 API 是否为 2.x，以及所需符号是否齐全。API 不兼容时错误中会列出实际版本。加载失败后可以修正路径再试。客户端 API 版本与 mpv 的发行版本号分开计算。

桌面端可将 `MYGO_NATIVE_MPV` 设为动态库的绝对路径；移动端本地调试可分别设置 `MYGO_NATIVE_MPV_IOS_XCFRAMEWORK`（本地 `.xcframework` 路径）或 `MYGO_NATIVE_MPV_ANDROID_DIR`（含 `<abi>/libmpv.so` 的目录）。各平台的构建脚本见[macOS](scripts/build-libmpv-macos.sh)、[iOS](scripts/build-libmpv-ios.sh)、[Android](scripts/build-libmpv-android.sh)、[Windows](scripts/build-libmpv-windows.sh)、[Linux](scripts/build-libmpv-linux.sh)。

## 许可证

Go 源码、示例和构建脚本采用 [MIT 许可](LICENSE)。GitHub Release 中的 libmpv 采用 LGPL 2.1 或更高版本。分发含 libmpv 的应用时，请参阅[第三方许可及动态替换说明](THIRD_PARTY_LICENSES.md)。
