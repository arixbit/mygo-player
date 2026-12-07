//go:build darwin && !ios

package player

import (
	"os"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"github.com/arixbit/mygo-player/internal/mpv"
	"github.com/ebitengine/purego"
	"github.com/egoist/mygo/native"
)

func BenchmarkDarwinSurfacePoolAcquire(b *testing.B) {
	inUse := make([]bool, 6)
	var nextID uintptr = 1
	pool := newSurfacePool(
		func(w, h int) (*surfaceSlot, error) {
			s := &surfaceSlot{surface: nextID, fbo: uint32(nextID)}
			nextID++
			return s, nil
		},
		func(s *surfaceSlot) {},
		func(s *surfaceSlot) bool {
			return inUse[int(s.surface-1)%len(inUse)]
		},
	)
	now := time.Now()
	// Warm up 6 slots
	for range 6 {
		s, err := pool.acquire(3840, 2160, now)
		if err != nil {
			b.Fatal(err)
		}
		inUse[int(s.surface-1)] = true
	}
	// Mark slot 5 free (typical steady state)
	inUse[5] = false

	b.ReportAllocs()
	for b.Loop() {
		s, err := pool.acquire(3840, 2160, now)
		if err != nil || s == nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDarwinRender4KFrame(b *testing.B) {
	clip := os.Getenv("MYGO_PERF_FIXTURE")
	if clip == "" {
		b.Skip("set MYGO_PERF_FIXTURE to a local 3840x2160 video")
	}
	if err := initDarwinGL(); err != nil {
		b.Fatal(err)
	}
	client, err := mpv.Create()
	if err != nil {
		b.Fatal(err)
	}
	defer client.TerminateDestroy()
	for _, kv := range [][2]string{
		{"vo", "libmpv"},
		{"vid", "auto"},
		{"idle", "yes"},
		{"config", "no"},
		{"osd-level", "0"},
		{"hwdec", string(HWDecAutoSafe)},
		{"ao", "null"},
		{"keep-open", "yes"},
		{"pause", "yes"},
	} {
		if err := client.SetOptionString(kv[0], kv[1]); err != nil {
			b.Fatal(err)
		}
	}
	if err := client.Initialize(); err != nil {
		b.Fatal(err)
	}

	// Run on a locked OS thread to match darwinRenderer.run.
	errCh := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		cglCtx, accelerated, err := createCGLContext()
		if err != nil {
			errCh <- err
			return
		}
		defer func() {
			darwinGL.cglSetCurrentContext(0)
			darwinGL.cglDestroyContext(cglCtx)
		}()
		if code := darwinGL.cglSetCurrentContext(cglCtx); code != 0 {
			errCh <- err
			return
		}
		softwareGL := !accelerated || isSoftwareGLRenderer()
		if softwareGL {
			_ = client.SetPropertyString("gpu-dumb-mode", "yes")
		}
		b.Logf("darwin GL accelerated=%v softwareGL=%v", accelerated, softwareGL)

		initParams := mpv.OpenGLInitParams{GetProcAddress: darwinGL.getProcAddrCB}
		adv := int32(1)
		createParams := []mpv.RenderParam{
			{Type: mpv.RenderParamAPIType, Data: unsafe.Pointer(&apiTypeOpenGL[0])},
			{Type: mpv.RenderParamOpenGLInitParams, Data: unsafe.Pointer(&initParams)},
			{Type: mpv.RenderParamAdvancedControl, Data: unsafe.Pointer(&adv)},
			{Type: mpv.RenderParamInvalid},
		}
		rctx, err := mpv.NewRenderContext(client, createParams)
		runtime.KeepAlive(&initParams)
		runtime.KeepAlive(&adv)
		if err != nil {
			errCh <- err
			return
		}
		pool := newSurfacePool(
			func(w, h int) (*surfaceSlot, error) { return createSlot(cglCtx, w, h) },
			destroySlot,
			func(s *surfaceSlot) bool {
				r, _, _ := purego.SyscallN(darwinGL.symIOSurfaceIsInUse, s.surface)
				return uint8(r) != 0
			},
		)
		defer func() {
			rctx.Free()
			pool.destroyAll()
		}()

		if err := client.Command("loadfile", clip, "replace"); err != nil {
			errCh <- err
			return
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			ev := client.WaitEvent(0.01)
			if ev != nil && ev.ID == mpv.EventFileLoaded {
				break
			}
			if time.Now().After(deadline) {
				errCh <- os.ErrDeadlineExceeded
				return
			}
		}

		tex := native.NewTexture()
		var fbo mpv.OpenGLFBO
		var flipY int32
		renderParams := [3]mpv.RenderParam{
			{Type: mpv.RenderParamOpenGLFBO, Data: unsafe.Pointer(&fbo)},
			{Type: mpv.RenderParamFlipY, Data: unsafe.Pointer(&flipY)},
			{Type: mpv.RenderParamInvalid},
		}
		renderOne := func() error {
			slot, err := pool.acquire(3840, 2160, time.Now())
			if err != nil {
				return err
			}
			fbo = mpv.OpenGLFBO{
				FBO:            int32(slot.fbo),
				W:              3840,
				H:              2160,
				InternalFormat: int32(glRGBA8),
			}
			flipY = 0
			err = rctx.Render(renderParams[:])
			if err != nil {
				return err
			}
			syncRenderedFrame(softwareGL)
			purego.SyscallN(darwinGL.symCFRetain, slot.surface)
			tex.Present(slot.surface)
			rctx.ReportSwap()
			return nil
		}

		for {
			if (rctx.Update() & mpv.RenderUpdateFrame) != 0 {
				if err := renderOne(); err != nil {
					errCh <- err
					return
				}
				break
			}
			if time.Now().After(deadline) {
				errCh <- os.ErrDeadlineExceeded
				return
			}
			time.Sleep(time.Millisecond)
		}

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if err := renderOne(); err != nil {
				errCh <- err
				return
			}
		}
		b.StopTimer()
		errCh <- nil
	}()
	if err := <-errCh; err != nil {
		<-done
		b.Fatal(err)
	}
	<-done
}
