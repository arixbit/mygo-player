# Third-Party Licenses & LGPL 2.1+ Compliance

The Go source code, native bindings, examples, and build scripts in
`github.com/arixbit/mygo-player` are licensed under the **MIT License** (see
[LICENSE](LICENSE)).

## libmpv (LGPL 2.1 or later)

At runtime, `mygo-player` dynamically loads `libmpv` via `mygo/ffi` (`dlopen` /
`LoadLibrary`) with zero cgo.

The official prebuilt `libmpv` binaries published by this repository's GitHub
Actions workflows are compiled **strictly without GPL components** (`mpv` built
with `-Dgpl=false`; `FFmpeg` built without `--enable-gpl`, `--enable-nonfree`,
or `--enable-version3`), making the distributed `libmpv` shared library licensed
under the **GNU Lesser General Public License v2.1 or later (LGPL-2.1-or-later)**.

### Dynamic Relinking (LGPL 2.1 Section 6)

When distributing an app that bundles libmpv, keep it as a separate,
replaceable shared library. Include the LGPL 2.1 notice, license text, and
source reference in your distribution.

Because `libmpv` is loaded dynamically at runtime via `mygo/ffi`, end users and
downstream applications can replace the `libmpv` shared library at any time
without recompiling the Go application:

- Set the `MYGO_NATIVE_MPV` environment variable to the path of a compatible
  `libmpv` shared library (`libmpv.dylib` / `libmpv.2.dylib` on macOS;
  `mpv-2.dll` on Windows; `libmpv.so` / `libmpv.so.2` on Linux), or
- Replace the bundled shared library directly:
  - **macOS:** `Contents/Resources/libmpv.dylib` inside a packaged `.app` bundle
  - **Windows:** `mpv-2.dll` next to the application executable
  - **Linux:** `libmpv.so` next to the application executable (or inside its bundled native library directory)
  - **iOS:** dynamic `Frameworks/Libmpv.framework/Libmpv` (or override during build via `MYGO_NATIVE_MPV_IOS_XCFRAMEWORK`)
  - **Android:** `jniLibs/<abi>/libmpv.so` (or override during build via `MYGO_NATIVE_MPV_ANDROID_DIR`)

### Included Third-Party Libraries in Prebuilt `libmpv`

When `scripts/build-libmpv-macos.sh`, `scripts/build-libmpv-ios.sh`, `scripts/build-libmpv-android.sh`, `scripts/build-libmpv-windows.sh`, or `scripts/build-libmpv-linux.sh` builds a self-contained dynamic library, the statically linked libraries include:

- **mpv** — LGPL-2.1-or-later (when built with `-Dgpl=false`)
- **FFmpeg** (`libavcodec`, `libavformat`, `libavutil`, `libavfilter`, `libswscale`, `libswresample`) — LGPL-2.1-or-later (built without `--enable-gpl`, `--enable-version3`, or `--enable-nonfree`)
- **libplacebo** — LGPL-2.1-or-later
- **libass** — ISC
- **FreeType** — FreeType License (FTL) / GPLv2 (used under FTL)
- **HarfBuzz** — MIT
- **FriBidi** — LGPL-2.1-or-later
- **Little CMS (lcms2)** — MIT
- **uchardet** — MPL-1.1 / GPL-2.0+ / LGPL-2.1+ tri-licensed (used under LGPL-2.1-or-later)
- **zimg** — WTFPL
- **dav1d** — BSD-2-Clause
- **libunibreak** — Zlib
- **libiconv** (static builds where needed) — LGPL-2.1-or-later
- **zlib** (static builds where needed) — Zlib

Android handles upstream HTTPS with Go's standard library `crypto/tls` (BSD-3-Clause). The Android `libmpv.so` build omits GnuTLS, Nettle, and GMP. It statically links the NDK C++ runtimes `libc++_static` and `libc++abi`, licensed under Apache-2.0 with the LLVM exception. See the upstream [libc++ license](https://github.com/llvm/llvm-project/blob/release/18.x/libcxx/LICENSE.TXT) and [libc++abi license](https://github.com/llvm/llvm-project/blob/release/18.x/libcxxabi/LICENSE.TXT).

See the [shared build script](scripts/build-libmpv-common.sh) and the platform
scripts above for the dependency source URLs, versions, and configure flags.
