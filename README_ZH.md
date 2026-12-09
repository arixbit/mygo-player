[English](README.md) | 中文文档

# mygo-player

[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/plugins)

面向 [MyGo](https://github.com/egoist/mygo) 的跨端原生视频播放器插件，使用 libmpv（桌面端零 cgo；macOS / iOS / Android 均采用零拷贝硬件渲染）。适合播放 MKV 等媒体、切换多音轨与 ASS/SRT 字幕、访问需要鉴权的流媒体。简单短片和网页播放可使用 MyGo 内置的 `ui/video`。

![示例播放器在 4K 视频上叠加字幕和音轨菜单](docs/screenshot.webp)

演示片段为 *Big Buck Bunny*（© 2008 Blender Foundation，CC-BY 3.0）。

## 安装和运行

Go 和 MyGo 版本见 [go.mod](go.mod)。LGPL 2.1+ 预构建 libmpv 支持 macOS、Windows、Linux（amd64/arm64）、iOS（arm64 / 模拟器，VideoToolbox + IOSurface Metal 零拷贝）以及 Android（arm64-v8a / x86_64，MediaCodec + OpenGL ES SurfaceView 零拷贝）。`mygo dev` 和 `mygo build` 在桌面端通过 [internal/desktopmpv/mygo-plugin.json](internal/desktopmpv/mygo-plugin.json) 发现动态库，在移动端通过 `internal/mobilempv` 原生模块自动打包。导入插件的应用也可构建为 `js/wasm`，该平台的 `player.New` 返回 `errors.ErrUnsupported`。

```bash
go get github.com/arixbit/mygo-player
CGO_ENABLED=0 go run github.com/arixbit/mygo-player/examples/player /path/to/video.mkv
```

把视频拖入示例播放器窗口，或按 Cmd+O（macOS）/ Ctrl+O（Windows 和 Linux）选择视频。把字幕文件拖到正在播放的视频上即可加载。其他快捷键见控件提示。

## 在应用中嵌入

见英文指南的[完整启动示例](README.md#embed-a-player)。在 `mygo.App.WhenReady` 中创建播放器，调用 `Open`，在窗口内容中放入 `player.View(c, p).Fill()`，并在关闭窗口时调用 `Close`。

`player.View` 参与 MyGo 场景图合成，可用 MyGo 布局将控制栏、弹幕和其他界面元素叠在画面上。[API 参考](https://pkg.go.dev/github.com/arixbit/mygo-player)涵盖选轨、音画与字幕微调、章节、硬解、缓冲寻帧、截图和播放统计。

播放鉴权流时随每次 `Open` 传入请求头。下次调用会重置单次请求头，播放器的默认请求头继续生效。

```go
err := p.Open("https://media.example.com/episode.mkv", player.OpenOptions{
	Headers:   map[string]string{"Authorization": "Bearer your-token"},
	UserAgent: "MyApp/1.0",
	Referrer:  "https://media.example.com/",
})
```

在 Android 上，播放器通过本地回环服务获取 HTTP 和 HTTPS 媒体、HLS 播放列表和分片，以及外部字幕。Go 使用 Android 系统根证书验证上游 HTTPS，优先读取 Conscrypt 的 APEX 证书目录。这条网络路径直接使用套接字，应用 Network Security Configuration 中的自定义信任根、证书固定和明文访问策略不会自动生效。

## 使用自己的 libmpv

桌面端可将 `MYGO_NATIVE_MPV` 设为动态库的绝对路径；移动端本地调试可分别设置 `MYGO_NATIVE_MPV_IOS_XCFRAMEWORK`（本地 `.xcframework` 路径）或 `MYGO_NATIVE_MPV_ANDROID_DIR`（含 `<abi>/libmpv.so` 的目录）。各平台的构建脚本见[macOS](scripts/build-libmpv-macos.sh)、[iOS](scripts/build-libmpv-ios.sh)、[Android](scripts/build-libmpv-android.sh)、[Windows](scripts/build-libmpv-windows.sh)、[Linux](scripts/build-libmpv-linux.sh)。

## 许可证

Go 源码、示例和构建脚本采用 [MIT 许可](LICENSE)。GitHub Release 中的 libmpv 采用 LGPL 2.1 或更高版本。分发含 libmpv 的应用时，请参阅[第三方许可及动态替换说明](THIRD_PARTY_LICENSES.md)。
