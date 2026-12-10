# iOS 帧率探针

此补丁只给 MyGo v0.11.1 真机测试包使用。用同一台设备、单个窗口、单个播放器运行 1080p60，保留带 `FRAMEPROBE` 的设备日志。至少采集 60 秒，比较已起播、无缓冲、持续在前台的完整区间。

从测试 App 的模块根目录在 macOS 的 Bash 或 zsh 运行。将 `patch` 指向本仓库补丁，将 `player` 指向本组的本地播放器源码。基线组使用干净的 `0e1db53` 检出目录，修复组使用待测改动的检出目录。命令校验将要修改的四个框架源文件，只在新临时目录中应用补丁。MyGo CLI 内嵌了 Swift 宿主源码，因此也要从该副本重新构建 CLI。

```sh
set -euo pipefail
patch=/absolute/path/to/mygo-player/scripts/mygo-v0.11.1-ios-frame-probe.patch
player=$(cd /absolute/path/to/this-runs-mygo-player && pwd -P)
app=$(pwd -P)
src="$(go env GOMODCACHE)/github.com/egoist/mygo@v0.11.1"   # 或已有的 v0.11.1 源码副本
probe=$(cd "$(mktemp -d)" && pwd -P)
mkdir "$probe/mygo"
(cd "$src" && tar --exclude=.git -cf - .) | tar -xf - -C "$probe/mygo"
chmod -R u+w "$probe/mygo"
(
  cd "$probe/mygo"
  shasum -a 256 -c <<'HASHES'
3e66a296413f4d9f3f6d86a48f6ee63d87be68544cbfa08556daadae0b696c66  internal/texture/texture.go
a470514bb932dedc3eb2bb6c5945a62d2dbdeba2f1c9222f7997b621fd8e20ff  internal/gpu/metal/metal.go
bc361e2f54ee38c144c94d018c9b083e6a59daee9aa223f08b07bba23fa29772  internal/gpu/metal/present.go
abf7dfbff71e2fe5a0399fda3a2772fee5ee4fa460a4fb720841e9f28ff9680c  internal/mobile/ios/Sources/MyGoHost/SurfaceWindow.swift
HASHES
  git init -q
  git apply --check "$patch"
  git apply "$patch"
  GOWORK=off go build -o "$probe/mygo-probe" ./cmd/mygo
)
(cd "$probe" && GOWORK=off go work init "$app")
export GOWORK="$probe/go.work"
if [ "$player" != "$app" ]; then go work use "$player"; fi
go work edit -replace="github.com/egoist/mygo=$probe/mygo"
test "$(go list -m -f '{{.Dir}}' github.com/arixbit/mygo-player)" = "$player"
test "$(go list -m -f '{{.Dir}}' github.com/egoist/mygo)" = "$probe/mygo"
git -C "$player" rev-parse HEAD
git -C "$player" status --short
"$probe/mygo-probe" build -platform ios/arm64 -debug
```

每组在单独终端构建，记录播放器提交和本地改动，确认安装的是该组刚构建的包。保持设备、系统、探针、宿主、画质和操作相同。可在两组的 Xcode Run Scheme 都设置运行时环境变量 `MYGO_FRAME_STATS=1`，比较耗时超过 8 ms 的帧数、重建路径及各阶段耗时。

两处探针约每 5 秒输出，各自的 `dt_ms` 使用单调时钟。取 `计数 × 1000 / dt_ms` 得到每秒次数。用 `wall_ms` 对齐相邻区间，忽略跨暂停、后台、切片源或 seek 的区间。

- `link` 的 `ticks` 统计实际收到的 DisplayLink 回调，`gaps_ge25ms` 和 `max_gap_ms` 反映长间隔。`set60`、`set_auto` 是宿主收到的 60 Hz 和默认偏好请求数，`last_target_ms` 是最后一次回调的目标时距。
- `texture` 的 `published` 是提交次数，`fresh`、`skipped`、`repeat` 是取到新帧、两次取样之间被替换的帧、再次取到同一帧的次数。`imported` 只计成功得到的 Metal 纹理。
- `submitted` 是排入呈现的 drawable 数。`presented` 由 Metal 的呈现回调统计，只计 `presentedTime > 0`。`no_time` 记录已回调但未提供有效呈现时间的次数。回调可能跨统计区间。这里统计窗口 drawable，包括叠加层。

两组取同一 1080p60 HLS 片源的相同播放区间，覆盖至少 60 秒连续稳态。先确认 `published` 约 60/s、mpv 无新增丢帧，再比较逐窗结果。本轮按 60 fps 目标，报告每组 Metal `imported` 的中位数、最慢窗口及达到 59/s 的完整窗口占比，检查修复组是否能持续达到 59/s。同步核对 `fresh`、`skipped`、`ticks`、`submitted` 和 `presented`，定位仍在丢帧的环节。若有效呈现回调缺失，只能验收到导入或提交这一层。
