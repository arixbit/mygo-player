#!/usr/bin/env bash
# Builds a self-contained, strictly LGPL-2.1-or-later libmpv.dylib for macOS
# (arm64 or x86_64) with zero non-system dynamic library dependencies.
#
# Usage:
#   ./scripts/build-libmpv-macos.sh <arm64|x86_64> <output-dylib-path>
#
# License guarantee:
#   - FFmpeg is configured WITHOUT --enable-gpl, --enable-version3, or --enable-nonfree.
#   - mpv is configured with -Dgpl=false.
#   - Only LGPL-2.1+, MIT, BSD, ISC, FTL, or Zlib static dependencies are linked.
#   - Final verification asserts otool -L only references macOS system libs/frameworks.
set -euo pipefail

ARCH="${1:-$(uname -m)}"
OUT_DYLIB="${2:-dist/libmpv-darwin-${ARCH}.dylib}"
MACOS_MIN="${MACOSX_DEPLOYMENT_TARGET:-12.0}"

LIBMPV_PLATFORM=macos
source "$(dirname "${BASH_SOURCE[0]}")/build-libmpv-common.sh"

case "$ARCH" in
  arm64|aarch64)
    ARCH="arm64"
    FFMPEG_ARCH="arm64"
    ;;
  x86_64|amd64)
    ARCH="x86_64"
    FFMPEG_ARCH="x86_64"
    ;;
  *)
    echo "Unsupported macOS architecture: $ARCH (want arm64 or x86_64)" >&2
    exit 1
    ;;
esac

WORK_DIR="${WORK_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/mygo-libmpv-build.XXXXXX")}"
SRC_DIR="$WORK_DIR/src"
BUILD_DIR="$WORK_DIR/build"
PREFIX="$WORK_DIR/prefix"
MESON_BUILD_DIR="$BUILD_DIR"
MESON_PREFIX="$PREFIX"
JOBS="$(sysctl -n hw.ncpu)"

mkdir -p "$SRC_DIR" "$BUILD_DIR" "$PREFIX" "$(dirname "$OUT_DYLIB")"

export MACOSX_DEPLOYMENT_TARGET="$MACOS_MIN"
export CC="clang"
export CXX="clang++"
export CFLAGS="-arch $ARCH -mmacosx-version-min=$MACOS_MIN -O2 -fPIC -I$PREFIX/include"
export CXXFLAGS="$CFLAGS"
export OBJCFLAGS="$CFLAGS"
export LDFLAGS="-arch $ARCH -mmacosx-version-min=$MACOS_MIN -L$PREFIX/lib"
# Strictly isolate pkg-config from Homebrew /opt/homebrew and /usr/local so no
# accidental dynamic dependencies leak into libmpv.dylib.
export PKG_CONFIG_LIBDIR="$PREFIX/lib/pkgconfig"
export PKG_CONFIG_PATH=""

echo "==> Building strictly LGPL 2.1+ self-contained libmpv $MPV_VER for macOS/$ARCH (min macOS $MACOS_MIN)"
echo "    Work dir: $WORK_DIR"
echo "    Output:   $OUT_DYLIB"

build_common_libraries

build_ffmpeg darwin --enable-bzlib --enable-iconv \
  --enable-videotoolbox --enable-audiotoolbox --enable-securetransport

# mpv / libmpv (strictly LGPL-2.1+: -Dgpl=false)
# Note: Do not pass --prefer-static to mpv's meson setup because macOS SDK only
# ships libiconv.tbd / libz.tbd (no static .a). All third-party dependencies in
# $PREFIX/lib were built static-only; wrap pkg-config with --static so mpv pulls
# every Libs.private entry (Apple frameworks, dav1d, harfbuzz, freetype, etc.)
# while still resolving macOS system iconv/zlib cleanly.
mkdir -p "$WORK_DIR/bin"
cat > "$WORK_DIR/bin/pkg-config-static" <<'EOF'
#!/usr/bin/env bash
for arg in "$@"; do
  case "$arg" in
    --libs|--libs-only-l|--libs-only-L|--libs-only-other)
      exec pkg-config --static "$@"
      ;;
  esac
done
exec pkg-config "$@"
EOF
chmod +x "$WORK_DIR/bin/pkg-config-static"

cat > "$BUILD_DIR/mpv-native.ini" <<EOF
[binaries]
pkg-config = '$WORK_DIR/bin/pkg-config-static'
EOF

fetch_tar "https://github.com/mpv-player/mpv/archive/refs/tags/v${MPV_VER}.tar.gz" "$SRC_DIR/mpv"
meson setup "$BUILD_DIR/mpv" "$SRC_DIR/mpv" \
  --native-file "$BUILD_DIR/mpv-native.ini" \
  --prefix="$PREFIX" --libdir=lib --buildtype=release \
  "${MPV_BASE_OPTIONS[@]}" \
  -Dgl=enabled \
  -Dgl-cocoa=enabled \
  -Dplain-gl=enabled \
  -Dvideotoolbox-gl=enabled \
  -Dvideotoolbox-pl=disabled \
  -Dcoreaudio=enabled \
  -Dcocoa=enabled \
  -Diconv=enabled \
  -Dzlib=enabled \
  -Dcplugins=disabled \
  -Dlibavdevice=disabled \
  -Dswift-build=enabled \
  -Dswift-flags="-target ${ARCH}-apple-macos${MACOS_MIN}" \
  -Dmacos-cocoa-cb=disabled \
  -Dmacos-media-player=disabled \
  -Dmacos-touchbar=disabled \
  -Dvulkan=disabled \
  "${MPV_DISABLED_FEATURES[@]}" \
  -Dlcms2=enabled \
  "${MPV_DOC_OPTIONS[@]}" \
  -Dc_link_args="['-Wl,-dead_strip','-lc++']"
ninja -C "$BUILD_DIR/mpv" -j"$JOBS" install

BUILT_DYLIB="$(find "$PREFIX/lib" -maxdepth 1 -name 'libmpv*.dylib' -type f | head -n 1)"
if [[ -z "$BUILT_DYLIB" ]]; then
  echo "ERROR: libmpv dylib not found in $PREFIX/lib" >&2
  exit 1
fi

cp "$BUILT_DYLIB" "$OUT_DYLIB"
chmod 755 "$OUT_DYLIB"
install_name_tool -id "@rpath/libmpv.dylib" "$OUT_DYLIB"
# Remove any build-host Xcode rpaths injected by mpv's Swift link step.
while IFS= read -r rp; do
  if [[ "$rp" == /Applications/* || "$rp" == /Library/Developer/* ]]; then
    install_name_tool -delete_rpath "$rp" "$OUT_DYLIB"
  fi
done < <(otool -l "$OUT_DYLIB" | awk '/cmd LC_RPATH/{f=1} f && /path /{print $2; f=0}')
strip -x "$OUT_DYLIB"
codesign --force --sign - "$OUT_DYLIB"

echo "==> Verifying $OUT_DYLIB"
file "$OUT_DYLIB"
if ! file "$OUT_DYLIB" | grep -q "$ARCH"; then
  echo "ERROR: $OUT_DYLIB architecture does not match $ARCH" >&2
  exit 1
fi

echo "==> Checking dynamic dependencies (must be macOS system libraries/frameworks only):"
otool -L "$OUT_DYLIB"
BAD_DEPS="$(otool -L "$OUT_DYLIB" | tail -n +2 | awk '{print $1}' | grep -vE '^(/usr/lib/|/System/Library/Frameworks/|@rpath/libmpv\.dylib$)' || true)"
if [[ -n "$BAD_DEPS" ]]; then
  echo "ERROR: non-system dynamic dependencies detected in $OUT_DYLIB:" >&2
  echo "$BAD_DEPS" >&2
  exit 1
fi

echo "==> Verifying exported libmpv symbols:"
EXPORTS="$(nm -gU "$OUT_DYLIB")"
for sym in _mpv_create _mpv_initialize _mpv_command _mpv_render_context_create _mpv_render_context_render _mpv_terminate_destroy; do
  if ! grep -q " T ${sym}$" <<< "$EXPORTS"; then
    echo "ERROR: missing required exported symbol ${sym}" >&2
    exit 1
  fi
done

echo "==> SHA-256:"
shasum -a 256 "$OUT_DYLIB"
echo "==> Done: $OUT_DYLIB"
