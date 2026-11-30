#!/usr/bin/env bash
# Builds a self-contained, strictly LGPL-2.1-or-later libmpv.so for Linux
# (amd64/x86_64 or arm64/aarch64) with only standard Linux system library
# dynamic dependencies.
#
# Usage:
#   ./scripts/build-libmpv-linux.sh <amd64|x86_64|arm64|aarch64> <output-so-path>
#
# License guarantee:
#   - FFmpeg is configured WITHOUT --enable-gpl, --enable-version3, or --enable-nonfree.
#   - mpv is configured with -Dgpl=false.
#   - Only LGPL-2.1+, MIT, BSD, ISC, FTL, or Zlib static dependencies are linked.
#   - Final verification asserts readelf -d NEEDED only references allowlisted
#     Linux system libraries.
set -euo pipefail

ARCH_ARG="${1:-$(uname -m)}"

LIBMPV_PLATFORM=linux
source "$(dirname "${BASH_SOURCE[0]}")/build-libmpv-common.sh"

case "$ARCH_ARG" in
  x86_64|amd64)
    ARCH="x86_64"
    GOARCH="amd64"
    FFMPEG_ARCH="x86_64"
    ELF_MACHINE="Advanced Micro Devices X86-64"
    ;;
  arm64|aarch64)
    ARCH="aarch64"
    GOARCH="arm64"
    FFMPEG_ARCH="aarch64"
    ELF_MACHINE="AArch64"
    ;;
  *)
    echo "Unsupported Linux architecture: $ARCH_ARG (want amd64/x86_64 or arm64/aarch64)" >&2
    exit 1
    ;;
esac

OUT_SO_ARG="${2:-dist/libmpv-linux-${GOARCH}.so}"
mkdir -p "$(dirname "$OUT_SO_ARG")"
OUT_SO="$(cd "$(dirname "$OUT_SO_ARG")" && pwd)/$(basename "$OUT_SO_ARG")"

WORK_DIR="${WORK_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/mygo-libmpv-linux.XXXXXX")}"
LIBMPV_ARCHIVE_DIR="$WORK_DIR"
SRC_DIR="$WORK_DIR/src"
BUILD_DIR="$WORK_DIR/build"
PREFIX="$WORK_DIR/prefix"
MESON_BUILD_DIR="$BUILD_DIR"
MESON_PREFIX="$PREFIX"
SYS_PC_DIR="$WORK_DIR/sys-pkgconfig"
JOBS="$(nproc)"

mkdir -p "$SRC_DIR" "$BUILD_DIR" "$PREFIX/include" "$PREFIX/lib/pkgconfig" "$SYS_PC_DIR"

# Export minimal public-only .pc stubs for the exact allowlisted Linux system
# shared libraries BEFORE isolating PKG_CONFIG_LIBDIR. Dropping Libs.private and
# Requires.private prevents pkg-config --static from dragging transitive system
# private dependencies (nettle, hogweed, p11-kit, brotli, zstd, dbus, etc.) into
# libmpv.so's direct DT_NEEDED table, while keeping every other host .pc invisible.
for pkg in fontconfig gnutls alsa libpulse libva libva-drm; do
  if ! pkg-config --exists "$pkg"; then
    echo "ERROR: required Linux system pkg-config package '$pkg' not found" >&2
    exit 1
  fi
  pkg_ver="$(pkg-config --modversion "$pkg")"
  pkg_libs="$(pkg-config --libs "$pkg")"
  pkg_cflags="$(pkg-config --cflags "$pkg")"
  cat > "$SYS_PC_DIR/${pkg}.pc" <<EOF
Name: ${pkg}
Description: Host system shared library (${pkg})
Version: ${pkg_ver}
Libs: ${pkg_libs}
Cflags: ${pkg_cflags}
EOF
done

export CC="gcc"
export CXX="g++"
export CFLAGS="-O2 -fPIC -I$PREFIX/include"
export CXXFLAGS="$CFLAGS"
export LDFLAGS="-L$PREFIX/lib"
export PKG_CONFIG_LIBDIR="$PREFIX/lib/pkgconfig:$SYS_PC_DIR"
export PKG_CONFIG_PATH=""

echo "==> Building strictly LGPL 2.1+ self-contained libmpv $MPV_VER for linux/$ARCH ($GOARCH)"
echo "    Work dir: $WORK_DIR"
echo "    Output:   $OUT_SO"

# zlib (Zlib) — static libz.a
fetch_tar "https://github.com/madler/zlib/releases/download/v${ZLIB_VER}/zlib-${ZLIB_VER}.tar.gz" "$SRC_DIR/zlib"
(
  cd "$SRC_DIR/zlib"
  ./configure --prefix="$PREFIX" --static
  make -j"$JOBS" install
)
pkg-config --cflags --libs zlib

build_common_libraries

# Ensure libplacebo.pc declares -lstdc++ in Libs.private so pkg-config-static
# links libstdc++.a right after libplacebo.a (for fast_float / std::from_chars).
if [[ -f "$PREFIX/lib/pkgconfig/libplacebo.pc" ]] && ! grep -q -- '-lstdc++' "$PREFIX/lib/pkgconfig/libplacebo.pc"; then
  if grep -q '^Libs\.private:' "$PREFIX/lib/pkgconfig/libplacebo.pc"; then
    sed -i 's/^Libs\.private:.*/& -lstdc++/' "$PREFIX/lib/pkgconfig/libplacebo.pc"
  else
    printf '\nLibs.private: -lstdc++\n' >> "$PREFIX/lib/pkgconfig/libplacebo.pc"
  fi
fi

# GnuTLS is LGPL-2.1+ and enables HTTPS without GPLv3/nonfree; --enable-vaapi
# enables libva + libva-drm so mpv's hwdec=auto-copy / vaapi-copy works via
# FFmpeg's av_hwdevice_ctx_create(AV_HWDEVICE_TYPE_VAAPI).
build_ffmpeg linux --enable-iconv --enable-vaapi --enable-gnutls

# mpv / libmpv (strictly LGPL-2.1+: -Dgpl=false)
# All custom third-party libraries in $PREFIX/lib are static-only (.a). Wrap
# pkg-config with --static so mpv pulls Libs.private from $PREFIX/*.pc while
# our stripped $SYS_PC_DIR/*.pc stubs emit only public dynamic flags for system
# libs (alsa, pulse, fontconfig, gnutls, libva, libva-drm). Rewrite -lstdc++
# (needed by static harfbuzz/libplacebo) into a single atomic -Wl flag so gcc
# links libstdc++.a statically instead of dynamically depending on libstdc++.so.6.
mkdir -p "$WORK_DIR/bin"
cat > "$WORK_DIR/bin/pkg-config-static" <<'EOF'
#!/usr/bin/env bash
for arg in "$@"; do
  case "$arg" in
    --libs|--libs-only-l|--libs-only-L|--libs-only-other)
      out="$(pkg-config --static "$@")" || exit $?
      printf '%s\n' "$out" | sed -E 's/(^|[[:space:]])-lstdc\+\+([[:space:]]|$)/\1-Wl,-Bstatic,-lstdc++,-Bdynamic -lm\2/g'
      exit 0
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

# Note on VAAPI in mpv v0.40.0:
# mpv's meson.build requires -Dvaapi=enabled to have at least one display backend
# (vaapi-x11 -> requires GPL+X11, vaapi-wayland -> requires Wayland, or
# vaapi-drm -> requires libdrm + libdisplay-info). Because Linux rendering uses
# MPV_RENDER_API_TYPE_SW with hwdec=auto-copy, we keep mpv's windowing/VO VAAPI
# interop disabled so libmpv.so never depends on libX11, libwayland, libEGL, or
# libdisplay-info; mpv's vd_lavc.c still drives vaapi-copy hardware decoding
# directly through FFmpeg's --enable-vaapi (libva + libva-drm).
fetch_tar "https://github.com/mpv-player/mpv/archive/refs/tags/v${MPV_VER}.tar.gz" "$SRC_DIR/mpv"
meson setup "$BUILD_DIR/mpv" "$SRC_DIR/mpv" \
  --native-file "$BUILD_DIR/mpv-native.ini" \
  --prefix="$PREFIX" --libdir=lib --buildtype=release \
  --default-library=shared \
  "${MPV_BASE_OPTIONS[@]}" \
  -Dalsa=enabled \
  -Dpulse=enabled \
  -Dpipewire=disabled \
  -Djack=disabled \
  -Dopenal=disabled \
  -Doss-audio=disabled \
  -Dsndio=disabled \
  -Dsdl2=disabled \
  -Dsdl2-audio=disabled \
  -Dsdl2-video=disabled \
  -Dsdl2-gamepad=disabled \
  -Dgl=disabled \
  -Dplain-gl=disabled \
  -Degl=disabled \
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
  -Ddvbin=disabled \
  "${MPV_DISABLED_FEATURES[@]}" \
  "${MPV_DOC_OPTIONS[@]}" \
  -Dc_link_args="['-L${PREFIX}/lib','-static-libgcc','-static-libstdc++','-Wl,--as-needed','-Wl,-z,defs','-Wl,--exclude-libs,ALL','-Wl,-soname,libmpv.so']"
ninja -C "$BUILD_DIR/mpv" -j"$JOBS" install

BUILT_SO="$(find "$PREFIX/lib" -maxdepth 1 -name 'libmpv.so*' -type f | head -n 1)"
if [[ -z "$BUILT_SO" ]]; then
  echo "ERROR: libmpv shared object not found in $PREFIX/lib" >&2
  exit 1
fi

cp "$BUILT_SO" "$OUT_SO"
chmod 755 "$OUT_SO"
strip --strip-unneeded "$OUT_SO"

echo "==> Verifying $OUT_SO"
file "$OUT_SO"
READELF_H="$(readelf -h "$OUT_SO")"
echo "$READELF_H"
if ! grep -Fq "$ELF_MACHINE" <<< "$READELF_H"; then
  echo "ERROR: $OUT_SO ELF machine does not match $ELF_MACHINE" >&2
  exit 1
fi

echo "==> Checking ELF SONAME and dynamic dependencies via readelf -d:"
READELF_D="$(readelf -d "$OUT_SO")"
echo "$READELF_D"
if ! grep -Fq "Library soname: [libmpv.so]" <<< "$READELF_D"; then
  echo "ERROR: expected SONAME [libmpv.so] in $OUT_SO" >&2
  exit 1
fi

NEEDED_LIBS="$(awk -F'[][]' '/\(NEEDED\)/{print $2}' <<< "$READELF_D" | sort -u)"
echo "==> NEEDED libraries:"
echo "$NEEDED_LIBS"

# Strict allowlist of standard Linux runtime and enabled system libraries.
LINUX_SYS_LIB_RE='^(libc|libm|libpthread|libdl|librt|libgcc_s|libresolv|libanl|libutil|libatomic|ld-linux-[a-z0-9_-]+|libfontconfig|libexpat|libgnutls|libasound|libpulse|libva|libva-drm)\.so(\.[0-9]+)*$'

BAD_DEPS="$(grep -vE "$LINUX_SYS_LIB_RE" <<< "$NEEDED_LIBS" || true)"
if [[ -n "$BAD_DEPS" ]]; then
  echo "ERROR: unexpected dynamic dependencies detected in $OUT_SO:" >&2
  echo "$BAD_DEPS" >&2
  exit 1
fi

echo "==> Checking dynamic relocations via ldd -r (must have zero undefined symbols):"
LDD_OUT="$(ldd -r "$OUT_SO" 2>&1 || true)"
echo "$LDD_OUT"
if grep -q 'undefined symbol:' <<< "$LDD_OUT"; then
  echo "ERROR: undefined symbols detected in $OUT_SO" >&2
  exit 1
fi

echo "==> Verifying exported libmpv symbols:"
EXPORTS="$(nm -D --defined-only "$OUT_SO")"
for sym in mpv_create mpv_initialize mpv_command mpv_render_context_create mpv_render_context_render mpv_render_context_set_update_callback mpv_terminate_destroy; do
  if ! grep -qE "[[:space:]]T[[:space:]]+${sym}(@@.*)?$" <<< "$EXPORTS"; then
    echo "ERROR: missing required exported symbol ${sym}" >&2
    exit 1
  fi
done

echo "==> SHA-256:"
sha256sum "$OUT_SO"
echo "==> Done: $OUT_SO"
