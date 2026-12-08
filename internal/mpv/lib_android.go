//go:build android

package mpv

import (
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/ebitengine/purego"
	"github.com/egoist/mygo"

	"github.com/arixbit/mygo-player/internal/mobilempv"
)

var androidVMOnce sync.Once

func preparePlatformLib() (string, error) {
	if rt, err := mobilempv.NewRuntime(); err == nil {
		if path, err := rt.Prepare(); err == nil && path != "" {
			return path, nil
		}
	}
	// Default bare library name works even when Android APKs set
	// android:extractNativeLibs="false" and mmap .so files directly from the APK.
	return "libmpv.so", nil
}

// bindPlatformBareLib loads libmpv directly by soname (e.g. "libmpv.so") via
// Bionic dlopen when the library is memory-mapped from the APK rather than
// extracted to a filesystem path.
func bindPlatformBareLib(name string, target *libFuncs, fast *libSyms) (func(string) uintptr, error) {
	h, err := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("mpv: dlopen %s: %w", name, err)
	}
	resolve := func(sym string) uintptr {
		addr, err := purego.Dlsym(h, sym)
		if err != nil {
			return 0
		}
		return addr
	}

	v := reflect.ValueOf(target).Elem()
	t := v.Type()
	for i := range t.NumField() {
		field := t.Field(i)
		fv := v.Field(i)
		tag := field.Tag.Get("ffi")
		if fv.Kind() != reflect.Func || tag == "-" {
			continue
		}
		symName, opts, _ := strings.Cut(tag, ",")
		if symName == "" {
			continue
		}
		addr, err := purego.Dlsym(h, symName)
		if err != nil || addr == 0 {
			if opts == "optional" {
				continue
			}
			return nil, fmt.Errorf("mpv: %s missing symbol %s: %w", name, symName, err)
		}
		purego.RegisterFunc(fv.Addr().Interface(), addr)
	}
	if fast != nil {
		bindFastSymsFromResolver(resolve, fast)
	}
	return resolve, nil
}

// postLoadPlatform registers the Android process JavaVM* with FFmpeg so
// MediaCodec hardware decoding and Android audio outputs can attach JNI threads.
func postLoadPlatform(resolve func(string) uintptr) {
	if resolve == nil {
		return
	}
	vm := mygo.JavaVM()
	if vm == 0 {
		return
	}
	androidVMOnce.Do(func() {
		if sym := resolve("av_jni_set_java_vm"); sym != 0 {
			purego.SyscallN(sym, vm, 0)
		}
	})
}
