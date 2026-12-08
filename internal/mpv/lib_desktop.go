//go:build !ios && !android

package mpv

func preparePlatformLib() (string, error) {
	return "", nil
}

func bindPlatformBareLib(_ string, _ *libFuncs, _ *libSyms) (func(string) uintptr, error) {
	return nil, nil
}

func postLoadPlatform(_ func(string) uintptr) {}
