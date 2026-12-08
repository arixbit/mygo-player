#!/usr/bin/env bash
# Builds a self-contained libmpv.so for Android build verification
# (arm64-v8a or x86_64) with 16 KB ELF page alignment, MediaCodec JNI hardware
# decoding, OpenGL ES / EGL Android zero-copy output, OpenSL ES audio,
# and GnuTLS HTTPS support using Android's system CA trust store.
#
# Usage:
#   ./scripts/build-libmpv-android.sh <arm64-v8a|arm64|x86_64|amd64> [output-so-path]
#
# Environment variables:
#   ANDROID_NDK_HOME  Path to Android NDK (falls back to ANDROID_NDK_ROOT or $ANDROID_HOME/ndk/*)
#   ANDROID_API       Minimum Android API level (default: 26)
#   MPV_VERSION       Upstream mpv version without leading v (default: 0.40.0)
#
# Build constraints:
#   - FFmpeg is configured WITHOUT --enable-gpl, --enable-version3, or --enable-nonfree.
#   - mpv is configured with -Dgpl=false.
#   - Static GMP and Nettle use LGPLv3-or-later or GPLv2-or-later. Keep this
#     artifact out of the repository's LGPL-2.1-or-later release.
#   - The NDK static C++ runtime avoids a libc++_shared.so dependency.
#   - Final verification asserts 16 KB PT_LOAD alignment, Android-system-only DT_NEEDED,
#     and exported mpv_* + av_jni_set_java_vm symbols.
set -euo pipefail

ABI_ARG="${1:-arm64-v8a}"
ANDROID_API="${ANDROID_API:-26}"

LIBMPV_PLATFORM=android
source "$(dirname "${BASH_SOURCE[0]}")/build-libmpv-common.sh"

case "$ABI_ARG" in
  arm64-v8a|arm64|aarch64)
    ANDROID_ABI="arm64-v8a"
    GOARCH="arm64"
    ARCH="aarch64"
    FFMPEG_ARCH="aarch64"
    TRIPLE="aarch64-linux-android"
    CLANG_TARGET="aarch64-linux-android${ANDROID_API}"
    MESON_CPU_FAMILY="aarch64"
    MESON_CPU="aarch64"
    ELF_MACHINE="AArch64"
    ;;
  x86_64|amd64)
    ANDROID_ABI="x86_64"
    GOARCH="amd64"
    ARCH="x86_64"
    FFMPEG_ARCH="x86_64"
    TRIPLE="x86_64-linux-android"
    CLANG_TARGET="x86_64-linux-android${ANDROID_API}"
    MESON_CPU_FAMILY="x86_64"
    MESON_CPU="x86_64"
    ELF_MACHINE="Advanced Micro Devices X86-64"
    ;;
  *)
    echo "Unsupported Android ABI: $ABI_ARG (want arm64-v8a/arm64 or x86_64/amd64)" >&2
    exit 1
    ;;
esac

if [[ -z "${ANDROID_NDK_HOME:-}" ]]; then
  if [[ -n "${ANDROID_NDK_ROOT:-}" ]]; then
    ANDROID_NDK_HOME="$ANDROID_NDK_ROOT"
  elif [[ -n "${ANDROID_HOME:-}" && -d "$ANDROID_HOME/ndk" ]]; then
    ANDROID_NDK_HOME="$(find "$ANDROID_HOME/ndk" -mindepth 1 -maxdepth 1 -type d | sort -V | tail -n 1)"
  fi
fi
if [[ -z "${ANDROID_NDK_HOME:-}" || ! -d "$ANDROID_NDK_HOME" ]]; then
  echo "ERROR: ANDROID_NDK_HOME not found; install Android NDK and set ANDROID_NDK_HOME" >&2
  exit 1
fi
export ANDROID_NDK_HOME

HOST_TAG=""
case "$(uname -s)-$(uname -m)" in
  Linux-x86_64) HOST_TAG="linux-x86_64" ;;
  Darwin-arm64|Darwin-x86_64) HOST_TAG="darwin-x86_64" ;;
  *)
    echo "ERROR: unsupported build host $(uname -s)-$(uname -m) for Android NDK" >&2
    exit 1
    ;;
esac

TOOLCHAIN="$ANDROID_NDK_HOME/toolchains/llvm/prebuilt/$HOST_TAG"
if [[ ! -d "$TOOLCHAIN" ]]; then
  echo "ERROR: NDK LLVM toolchain not found at $TOOLCHAIN" >&2
  exit 1
fi
SYSROOT="$TOOLCHAIN/sysroot"

OUT_SO_ARG="${2:-dist/libmpv-android-${GOARCH}.so}"
mkdir -p "$(dirname "$OUT_SO_ARG")"
OUT_SO="$(cd "$(dirname "$OUT_SO_ARG")" && pwd)/$(basename "$OUT_SO_ARG")"

WORK_DIR="${WORK_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/mygo-libmpv-android.XXXXXX")}"
LIBMPV_ARCHIVE_DIR="$WORK_DIR"
SRC_DIR="$WORK_DIR/src"
BUILD_DIR="$WORK_DIR/build"
PREFIX="$WORK_DIR/prefix"
MESON_BUILD_DIR="$BUILD_DIR"
MESON_PREFIX="$PREFIX"
if command -v nproc >/dev/null 2>&1; then
  JOBS="$(nproc)"
else
  JOBS="$(sysctl -n hw.ncpu)"
fi

mkdir -p "$SRC_DIR" "$BUILD_DIR" "$PREFIX/include" "$PREFIX/lib/pkgconfig" "$WORK_DIR/bin"

export CC="$TOOLCHAIN/bin/${CLANG_TARGET}-clang"
export CXX="$TOOLCHAIN/bin/${CLANG_TARGET}-clang++"
export AR="$TOOLCHAIN/bin/llvm-ar"
export RANLIB="$TOOLCHAIN/bin/llvm-ranlib"
export NM="$TOOLCHAIN/bin/llvm-nm"
export STRIP="$TOOLCHAIN/bin/llvm-strip"
export READELF="$TOOLCHAIN/bin/llvm-readelf"
export CFLAGS="-O2 -fPIC -I$PREFIX/include"
export CXXFLAGS="$CFLAGS"
export LDFLAGS="-L$PREFIX/lib -Wl,-z,max-page-size=16384"
export PKG_CONFIG_LIBDIR="$PREFIX/lib/pkgconfig"
export PKG_CONFIG_PATH=""

AUTOTOOLS_HOST_ARGS=(--host="$TRIPLE")
FFMPEG_CROSS_ARGS=(
  --enable-cross-compile
  --sysroot="$SYSROOT"
  --ar="$AR"
  --ranlib="$RANLIB"
  --nm="$NM"
  --strip="$STRIP"
)

MESON_CROSS_FILE="$BUILD_DIR/android-cross.ini"
cat > "$MESON_CROSS_FILE" <<EOF
[binaries]
c = '$CC'
cpp = '$CXX'
ar = '$AR'
strip = '$STRIP'
pkg-config = 'pkg-config'

[built-in options]
c_args = ['-O2', '-fPIC', '-I$PREFIX/include']
cpp_args = ['-O2', '-fPIC', '-I$PREFIX/include']
c_link_args = ['-L$PREFIX/lib', '-Wl,-z,max-page-size=16384']
cpp_link_args = ['-L$PREFIX/lib', '-Wl,-z,max-page-size=16384']

[host_machine]
system = 'android'
cpu_family = '$MESON_CPU_FAMILY'
cpu = '$MESON_CPU'
endian = 'little'
EOF

cat > "$WORK_DIR/bin/pkg-config-static" <<'EOF'
#!/usr/bin/env bash
for arg in "$@"; do
  case "$arg" in
    --libs|--libs-only-l|--libs-only-L|--libs-only-other)
      out="$(pkg-config --static "$@")" || exit $?
      printf '%s\n' "$out" | sed -E 's/(^|[[:space:]])-l(stdc\+\+|c\+\+)([[:space:]]|$)/\1\3/g'
      exit 0
      ;;
  esac
done
exec pkg-config "$@"
EOF
chmod +x "$WORK_DIR/bin/pkg-config-static"

MPV_CROSS_FILE="$BUILD_DIR/mpv-android-cross.ini"
sed "s|pkg-config = 'pkg-config'|pkg-config = '$WORK_DIR/bin/pkg-config-static'|" "$MESON_CROSS_FILE" > "$MPV_CROSS_FILE"

echo "==> Building verification-only libmpv $MPV_VER for Android/$ANDROID_ABI (API $ANDROID_API)"
echo "    NDK:      $ANDROID_NDK_HOME"
echo "    Work dir: $WORK_DIR"
echo "    Output:   $OUT_SO"

# Android's native iconv starts at API 28. Keep subtitle charset detection
# available on API 26 with the same static libiconv used on Windows.
LIBICONV_VER="1.18"
fetch_tar "https://ftp.gnu.org/pub/gnu/libiconv/libiconv-${LIBICONV_VER}.tar.gz" "$SRC_DIR/libiconv"
install_static_autotools libiconv --disable-nls --disable-rpath

build_common_libraries

# Build static GMP + Nettle + GnuTLS so Android FFmpeg supports HTTPS streams
# against Android's system CA store (/system/etc/security/cacerts) without
# enabling GPL, version3, or nonfree in FFmpeg.
fetch_tar "https://ftp.gnu.org/gnu/gmp/gmp-${GMP_VER}.tar.xz" "$SRC_DIR/gmp"
install_static_autotools gmp --disable-assembly

fetch_tar "https://ftp.gnu.org/gnu/nettle/nettle-${NETTLE_VER}.tar.gz" "$SRC_DIR/nettle"
install_static_autotools nettle --disable-documentation --disable-openssl --disable-assembler

fetch_tar "https://www.gnupg.org/ftp/gcrypt/gnutls/v3.8/gnutls-${GNUTLS_VER}.tar.xz" "$SRC_DIR/gnutls"
install_static_autotools gnutls \
  --with-included-libtasn1 \
  --with-included-unistring \
  --without-p11-kit \
  --without-tpm \
  --without-tpm2 \
  --without-idn \
  --without-brotli \
  --without-zstd \
  --with-default-trust-store-dir=/system/etc/security/cacerts \
  --disable-doc \
  --disable-tests \
  --disable-tools \
  --disable-cxx \
  --disable-guile \
  --disable-nls \
  --disable-hardware-acceleration
pkg-config --static --cflags --libs gnutls

build_ffmpeg android \
  --enable-iconv \
  --enable-jni \
  --enable-mediacodec \
  --enable-gnutls \
  --disable-vulkan \
  --disable-x86asm

fetch_mpv_source
meson setup "$BUILD_DIR/mpv" "$SRC_DIR/mpv" \
  --cross-file "$MPV_CROSS_FILE" \
  --prefix="$PREFIX" --libdir=lib --buildtype=release \
  --default-library=shared \
  "${MPV_BASE_OPTIONS[@]}" \
  -Dgl=enabled \
  -Degl=disabled \
  -Degl-android=enabled \
  -Dplain-gl=enabled \
  -Dandroid-media-ndk=enabled \
  -Dopensles=enabled \
  -Dalsa=disabled \
  -Dpulse=disabled \
  -Dpipewire=disabled \
  -Djack=disabled \
  -Dopenal=disabled \
  -Doss-audio=disabled \
  -Dsndio=disabled \
  -Dsdl2=disabled \
  -Dsdl2-audio=disabled \
  -Dsdl2-video=disabled \
  -Dsdl2-gamepad=disabled \
  -Degl-drm=disabled \
  -Degl-wayland=disabled \
  -Degl-x11=disabled \
  -Dgl-x11=disabled \
  -Dvulkan=disabled \
  -Dwayland=disabled \
  -Ddmabuf-wayland=disabled \
  -Dx11=disabled \
  -Dxv=disabled \
  -Ddrm=disabled \
  -Dgbm=disabled \
  -Dvaapi=disabled \
  -Dvaapi-drm=disabled \
  -Dvaapi-wayland=disabled \
  -Dvaapi-x11=disabled \
  -Dvaapi-win32=disabled \
  -Dvdpau=disabled \
  -Dvdpau-gl-x11=disabled \
  -Dcuda-hwaccel=disabled \
  -Dcuda-interop=disabled \
  -Dcaca=disabled \
  -Dsixel=disabled \
  -Dshaderc=disabled \
  -Dspirv-cross=disabled \
  -Diconv=enabled \
  -Dzlib=enabled \
  -Dlcms2=enabled \
  -Dcplugins=disabled \
  -Dlibavdevice=disabled \
  "${MPV_DISABLED_FEATURES[@]}" \
  "${MPV_DOC_OPTIONS[@]}" \
  -Dc_link_args="['-L$PREFIX/lib','-Wl,-z,max-page-size=16384','-lc++_static','-lc++abi','-Wl,--gc-sections','-Wl,--undefined=av_jni_set_java_vm','-Wl,--export-dynamic-symbol=av_jni_set_java_vm','-landroid','-lEGL','-lGLESv2','-lGLESv3','-lOpenSLES','-lmediandk','-llog','-lz','-lm','-ldl']"
ninja -C "$BUILD_DIR/mpv" -j"$JOBS" install

BUILT_SO="$(find "$PREFIX/lib" -maxdepth 1 -name 'libmpv.so*' -type f | head -n 1)"
if [[ -z "$BUILT_SO" ]]; then
  echo "ERROR: libmpv.so not found in $PREFIX/lib" >&2
  exit 1
fi

cp "$BUILT_SO" "$OUT_SO"
chmod 755 "$OUT_SO"
"$STRIP" --strip-unneeded "$OUT_SO"

echo "==> Verifying $OUT_SO"
"$READELF" -h "$OUT_SO" | grep -E 'Machine:|Class:'
if ! "$READELF" -h "$OUT_SO" | grep -q "$ELF_MACHINE"; then
  echo "ERROR: $OUT_SO ELF machine does not match $ELF_MACHINE" >&2
  exit 1
fi

echo "==> Checking 16 KB ELF PT_LOAD alignment (Google Play Android 15+ requirement):"
"$READELF" -l "$OUT_SO" | awk '/^[[:space:]]*LOAD/{print}'
BAD_ALIGN="$("$READELF" -l "$OUT_SO" | awk '/^[[:space:]]*LOAD/{align=$NF; if (strtonum(align) < 16384) print $0}')"
if [[ -n "$BAD_ALIGN" ]]; then
  echo "ERROR: PT_LOAD segment alignment < 16384 bytes detected:" >&2
  echo "$BAD_ALIGN" >&2
  exit 1
fi

echo "==> Checking dynamic dependencies (must be Android NDK system libraries only):"
NEEDED="$("$READELF" -d "$OUT_SO" | awk -F'[][]' '/\(NEEDED\)/{print $2}')"
printf '%s\n' "$NEEDED"
BAD_DEPS="$(printf '%s\n' "$NEEDED" | grep -vE '^(libc\.so|libm\.so|libdl\.so|libz\.so|liblog\.so|libandroid\.so|libEGL\.so|libGLESv2\.so|libGLESv3\.so|libOpenSLES\.so|libaaudio\.so|libmediandk\.so)$' || true)"
if [[ -n "$BAD_DEPS" ]]; then
  echo "ERROR: non-system dynamic dependencies detected in $OUT_SO:" >&2
  echo "$BAD_DEPS" >&2
  exit 1
fi

echo "==> Verifying exported libmpv and FFmpeg JNI symbols:"
EXPORTS="$("$NM" -D --defined-only "$OUT_SO")"
for sym in mpv_create mpv_initialize mpv_command mpv_render_context_create mpv_render_context_render mpv_terminate_destroy av_jni_set_java_vm; do
  if ! grep -qE " (T|W) ${sym}(@@.*)?$" <<< "$EXPORTS"; then
    echo "ERROR: missing required exported symbol ${sym}" >&2
    exit 1
  fi
done

echo "==> SHA-256:"
sha256sum "$OUT_SO" 2>/dev/null || shasum -a 256 "$OUT_SO"
echo "==> Done: $OUT_SO"
