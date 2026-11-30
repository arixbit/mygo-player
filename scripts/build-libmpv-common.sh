# Shared LGPL libmpv dependency recipes. The platform entry points set their
# compiler environment and own the platform-specific mpv build and checks.

# Pinned upstream release versions (strictly LGPL-2.1+ / permissive).
ZLIB_VER="1.3.1"
FRIBIDI_VER="1.0.16"
FREETYPE_VER="2.13.3"
HARFBUZZ_VER="10.4.0"
LIBUNIBREAK_VER="6.1"
LIBASS_VER="0.17.3"
DAV1D_VER="1.5.1"
LCMS2_VER="2.17"
LIBPLACEBO_VER="v7.349.0"
FFMPEG_VER="7.1.1"
MPV_VER="${MPV_VERSION:-0.40.0}"

fetch_tar() {
  local url="$1" dest="$2"
  if [[ -d "$dest" ]]; then
    return
  fi
  mkdir -p "$dest"
  echo "==> Downloading $url"
  if [[ "$LIBMPV_PLATFORM" == macos ]]; then
    curl -fL --retry 3 --retry-delay 2 "$url" | tar -x --strip-components=1 -C "$dest"
  else
    local archive="$LIBMPV_ARCHIVE_DIR/$(basename "$url")"
    curl -fL --retry 3 --retry-delay 2 -o "$archive" "$url"
    tar -xf "$archive" --strip-components=1 -C "$dest"
    rm -f "$archive"
  fi
}

install_static_meson() {
  local name="$1"
  shift
  local src="$SRC_DIR/$name" build="$MESON_BUILD_DIR/$name"
  if [[ "$LIBMPV_PLATFORM" == windows ]]; then
    src="$(cygpath -m "$src")"
  fi
  meson setup "$build" "$src" \
    --prefix="$MESON_PREFIX" --libdir=lib --buildtype=release --default-library=static "$@"
  ninja -C "$build" -j"$JOBS" install
}

install_static_autotools() {
  local name="$1"
  shift
  (
    cd "$SRC_DIR/$name"
    set -- --prefix="$PREFIX" --enable-static --disable-shared "$@"
    if [[ "$LIBMPV_PLATFORM" == windows ]]; then
      set -- "${AUTOTOOLS_HOST_ARGS[@]}" "$@"
    fi
    ./configure "$@"
    make -j"$JOBS" install
  )
  if [[ "$LIBMPV_PLATFORM" == windows ]]; then
    normalize_pc_files
  fi
}

build_common_libraries() {
  local freetype_zlib=external placebo_opengl=enabled
  case "$LIBMPV_PLATFORM" in
    macos) freetype_zlib=system ;;
    linux) placebo_opengl=disabled ;;
  esac

  fetch_tar "https://github.com/fribidi/fribidi/releases/download/v${FRIBIDI_VER}/fribidi-${FRIBIDI_VER}.tar.xz" "$SRC_DIR/fribidi"
  install_static_meson fribidi -Ddocs=false -Dtests=false -Dbin=false

  fetch_tar "https://download.savannah.gnu.org/releases/freetype/freetype-${FREETYPE_VER}.tar.xz" "$SRC_DIR/freetype"
  install_static_meson freetype \
    -Dharfbuzz=disabled -Dpng=disabled -Dbrotli=disabled -Dbzip2=disabled -Dzlib="$freetype_zlib" -Dtests=disabled

  case "$LIBMPV_PLATFORM" in
    macos) set -- -Dcoretext=enabled ;;
    linux) set -- ;;
    windows) set -- -Dgdi=enabled -Ddirectwrite=enabled ;;
  esac
  fetch_tar "https://github.com/harfbuzz/harfbuzz/releases/download/${HARFBUZZ_VER}/harfbuzz-${HARFBUZZ_VER}.tar.xz" "$SRC_DIR/harfbuzz"
  install_static_meson harfbuzz -Dfreetype=enabled "$@" \
    -Dglib=disabled -Dgobject=disabled -Dcairo=disabled -Dicu=disabled \
    -Dgraphite=disabled -Dgraphite2=disabled -Dtests=disabled -Ddocs=disabled -Dutilities=disabled

  fetch_tar "https://github.com/adah1972/libunibreak/releases/download/libunibreak_${LIBUNIBREAK_VER//./_}/libunibreak-${LIBUNIBREAK_VER}.tar.gz" "$SRC_DIR/libunibreak"
  install_static_autotools libunibreak --disable-dependency-tracking

  # Use each platform's system font discovery backend.
  case "$LIBMPV_PLATFORM" in
    macos) set -- --enable-coretext --disable-fontconfig ;;
    linux) set -- --enable-fontconfig ;;
    windows) set -- --enable-directwrite --disable-fontconfig ;;
  esac
  fetch_tar "https://github.com/libass/libass/releases/download/${LIBASS_VER}/libass-${LIBASS_VER}.tar.xz" "$SRC_DIR/libass"
  install_static_autotools libass "$@" --disable-libpng --disable-asm

  fetch_tar "https://code.videolan.org/videolan/dav1d/-/archive/${DAV1D_VER}/dav1d-${DAV1D_VER}.tar.bz2" "$SRC_DIR/dav1d"
  install_static_meson dav1d -Denable_tools=false -Denable_tests=false -Denable_examples=false

  fetch_tar "https://github.com/mm2/Little-CMS/releases/download/lcms${LCMS2_VER}/lcms2-${LCMS2_VER}.tar.gz" "$SRC_DIR/lcms2"
  install_static_meson lcms2 -Djpeg=disabled -Dtiff=disabled -Dutils=false -Dtests=disabled

  # libplacebo requires its fast_float, glad, jinja, and markupsafe submodules.
  if [[ ! -d "$SRC_DIR/libplacebo" ]]; then
    git clone --depth 1 --branch "$LIBPLACEBO_VER" --recurse-submodules --shallow-submodules \
      https://code.videolan.org/videolan/libplacebo.git "$SRC_DIR/libplacebo"
  fi
  install_static_meson libplacebo \
    -Dopengl="$placebo_opengl" -Dvulkan=disabled -Dd3d11=disabled \
    -Dshaderc=disabled -Dglslang=disabled -Dlcms=enabled \
    -Ddemos=false -Dtests=false -Dbench=false -Dfuzz=false \
    -Dunwind=disabled -Dxxhash=disabled -Dlibdovi=disabled
}

# FFmpeg stays LGPL-2.1+ with no GPL, version3, or nonfree options.
build_ffmpeg() (
  local target_os="$1"
  shift
  local compiler=(--cc="$CC" --cxx="$CXX")
  local threads=(--enable-pic --enable-pthreads)
  if [[ "$LIBMPV_PLATFORM" == windows ]]; then
    compiler+=(--as="$CC" --ar="$AR" --ranlib="$RANLIB" --nm="$NM" --strip="$STRIP")
    threads=(--enable-w32threads --disable-pthreads)
  fi
  fetch_tar "https://ffmpeg.org/releases/ffmpeg-${FFMPEG_VER}.tar.xz" "$SRC_DIR/ffmpeg"
  mkdir -p "$BUILD_DIR/ffmpeg"
  cd "$BUILD_DIR/ffmpeg"
  "$SRC_DIR/ffmpeg/configure" \
    --prefix="$MESON_PREFIX" --arch="$FFMPEG_ARCH" --target-os="$target_os" "${compiler[@]}" \
    --extra-cflags="$CFLAGS" --extra-ldflags="$LDFLAGS" \
    --pkg-config=pkg-config --pkg-config-flags="--static" \
    --enable-static --disable-shared "${threads[@]}" \
    --disable-programs --disable-doc --disable-debug --disable-autodetect \
    --enable-zlib "$@" --enable-libdav1d --enable-network
  make -j"$JOBS" install
)

MPV_BASE_OPTIONS=(-Dgpl=false -Dlibmpv=true -Dcplayer=false -Dbuild-date=false -Dtests=false)
MPV_DISABLED_FEATURES=(
  -Dlua=disabled -Djavascript=disabled -Duchardet=disabled -Drubberband=disabled
  -Dzimg=disabled -Dvapoursynth=disabled -Dlibarchive=disabled -Dlibbluray=disabled
  -Ddvdnav=disabled -Dcdda=disabled -Djpeg=disabled
)
MPV_DOC_OPTIONS=(-Dhtml-build=disabled -Dmanpage-build=disabled -Dpdf-build=disabled)
