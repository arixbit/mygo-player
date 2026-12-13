# iOS 播放实现与性能说明

本文说明 iOS 播放路径的帧共享方式、资源复用策略和兼容性回退，并记录 2026 年 12 月 13 日在 iPhone 15 Pro Max 上的实测结果。测试使用本地 1080p 60 fps H.264 视频、MyGo v0.11.1 和相同的播放器设置。

## 渲染路径

iOS 默认使用 VideoToolbox 回拷解码。解码后的画面写入 `IOSurface`，再由 libmpv 的 OpenGL ES 渲染器绘制到同一个表面，最后交给 Metal 合成到窗口。

渲染器会为表面池中的 `IOSurface` 复用 GLES 纹理和帧缓冲。驱动支持直接绑定，并且绑定后表面仍可回收时，后续帧只更新已有资源。驱动无法完成绑定，或绑定会阻止表面回收时，播放器回到 `CVOpenGLESTextureCache` 的逐帧绑定路径。模拟器始终使用这条回退路径。

每次绘制完成后，播放器创建 GPU 同步信号并最多等待约 8.33 毫秒。信号及时完成时直接交给 Metal。等待超时后调用 `glFinish`，确保写入完成后再读取表面。纹理和帧缓冲的创建、使用与释放都留在渲染线程，并随表面池一起回收。

这条路径复用的是 OpenGL ES 与 Metal 之间的表面和纹理资源，VideoToolbox 仍采用回拷解码。它没有改变解码模式、像素格式、缩放质量或 HDR 设置。

## 实测结果

每组取三个 60 秒稳态窗口。原版和优化版各跑三轮，帧率都接近片源上限。

| 指标 | 原版 | 优化版 | 变化 |
| --- | ---: | ---: | ---: |
| 进程 CPU 平均占用 | 65.4% | 55.4% | 下降 10.0 个百分点，相对下降 15.3% |
| 平均呈现帧率 | 59.97–59.98 fps | 59.97–59.98 fps | 基本持平 |
| 帧间隔至少 25 ms | 330 次 | 285 次 | 减少 13.6% |
| 帧间隔超过 30 ms | 64 次 | 40 次 | 减少 37.5% |
| 偏离 16.667 ms 超过 3 ms | 1,276 次 | 1,017 次 | 减少 20.3% |
| 最长单次帧间隔 | 37.51 ms | 45.84 ms | 增加 8.33 ms |
| mpv 显示掉帧 / 解码掉帧 | 0 / 0 | 0 / 0 | 持平 |

CPU 占用是进程用户态和内核态时间之和，100% 对应一个逻辑核心。长帧次数对刷新相位和时钟漂移较敏感，三轮之间也有明显波动。原版超过 30 ms 的间隔有 54 次集中在最后一轮，优化版有 31 次集中在最后一轮。现有样本支持“减少长帧数量”的结论，尚不能保证每一轮都更稳定，也不能解释为整体性能或流畅度提升 100 倍。

在一轮首段播放的 4,013 次渲染中，优化版只创建了 7 个纹理和帧缓冲，创建次数比逐帧创建减少约 99.83%。这个比例只描述资源复用，播放速度仍受解码、滤镜、缩放和显示刷新限制。

## 正确性与兼容性

- 原版、优化版、最终安装包和强制回退版都完成了 900×600 到 1290×2516 的视图缩放往返。
- 在同一 MKV 的第 10 秒暂停后，各轮连续截图得到相同的 RGBA SHA-256。
- 资源日志中创建了 13 组纹理和帧缓冲，关闭播放器后 13 组都完成释放。
- 主测试保持 VideoToolbox 硬解，双音轨和双字幕轨识别正常，暂停、恢复、跳转和关闭通过。
- macOS CI 的模拟器构建使用回退路径。真机 SDK 构建保留直接复用路径，两套 SDK 均通过交叉编译。

本结果来自单台 iPhone 15 Pro Max、iOS 27.2、USB 静音开发包和本地 1080p60 H.264 片源。未覆盖网络 HLS、4K HDR、其他机型、长时间播放和耗电量。修改解码、像素格式或缩放质量后需要重新测试。

## 构建检查

提交涉及 iOS 渲染器的改动前，至少验证模拟器和真机两套 SDK。

```sh
SDK="$(xcrun --sdk iphonesimulator --show-sdk-path)"
CC_BIN="$(xcrun --sdk iphonesimulator --find clang)"
CGO_ENABLED=1 GOOS=ios GOARCH=arm64 \
  CC="$CC_BIN" \
  CGO_CFLAGS="-isysroot $SDK -mios-simulator-version-min=16.0 -arch arm64" \
  CGO_LDFLAGS="-isysroot $SDK -mios-simulator-version-min=16.0 -arch arm64" \
  go build . ./internal/mpv ./internal/mobilempv

SDK="$(xcrun --sdk iphoneos --show-sdk-path)"
CC_BIN="$(xcrun --sdk iphoneos --find clang)"
CGO_ENABLED=1 GOOS=ios GOARCH=arm64 \
  CC="$CC_BIN" \
  CGO_CFLAGS="-isysroot $SDK -miphoneos-version-min=16.0 -arch arm64" \
  CGO_LDFLAGS="-isysroot $SDK -miphoneos-version-min=16.0 -arch arm64" \
  go build . ./internal/mpv ./internal/mobilempv
```

真机帧间隔测量方法和探针构建步骤见 [iOS 帧率探针](../scripts/mygo-v0.11.1-ios-frame-probe.md)。
