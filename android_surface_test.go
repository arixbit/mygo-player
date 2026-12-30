package player

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

type failingSurface struct {
	androidSurfaceLog
	err error
}

func (s *failingSurface) SetPropertyString(name, value string) error {
	if name == "vo" && value == "gpu" {
		return s.err
	}
	return s.androidSurfaceLog.SetPropertyString(name, value)
}

func TestAndroidSurfaceFailureAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &Player{snap: Snapshot{State: StatePlaying}}
		c := &failingSurface{err: errors.New("video output failed")}
		r := androidSurface{client: c, onRenderError: p.reportRenderError}
		defer r.close()
		r.OnAvailable(1, 1280, 720)
		time.Sleep(time.Second)
		synctest.Wait()
		s := p.Snapshot()
		if !errors.Is(s.RenderErr, c.err) || r.frames.Load() != 0 || s.State != StatePlaying || s.Err != nil {
			t.Fatalf("failed attachment after resize: %v, frames=%d, state=%v", s.RenderErr, r.frames.Load(), s.State)
		}
		c.err = nil
		r.OnAvailable(2, 1280, 720)
		if p.Snapshot().RenderErr != nil || r.frames.Load() != 1 {
			t.Fatal("successful new attachment did not restore rendering")
		}
	})
}

type androidSurfaceLog []string

func (l *androidSurfaceLog) SetPropertyString(name, value string) error {
	*l = append(*l, name+"="+value)
	return nil
}

func (l *androidSurfaceLog) SetPropertyInt64(name string, value int64) error {
	return l.SetPropertyString(name, fmt.Sprint(value))
}

// Virtual time alone does not synchronize reads with future timer writes.
func (l *androidSurfaceLog) snapshot(r *androidSurface) []string {
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(*l)
}

func TestAndroidSurfaceResize(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log androidSurfaceLog
		r := androidSurface{client: &log}
		r.OnAvailable(1, 1920, 1080)
		time.Sleep(40 * time.Millisecond)
		r.OnSizeChanged(720, 405)
		time.Sleep(40 * time.Millisecond)
		r.OnSizeChanged(640, 360)
		r.RequestRedraw()
		time.Sleep(49 * time.Millisecond)
		want := []string{"android-surface-size=1920x1080", "wid=1", "vo=gpu",
			"android-surface-size=720x405", "android-surface-size=640x360"}
		check := func() {
			t.Helper()
			if got := log.snapshot(&r); !slices.Equal(got, want) {
				t.Fatalf("writes = %v, want %v", got, want)
			}
		}
		check()
		time.Sleep(time.Millisecond)
		want = append(want, "android-surface-size=0x0")
		check()

		// Repeating 0x0 alone may not trigger another mpv resize.
		r.RequestRedraw()
		r.RequestRedraw()
		check()
		time.Sleep(time.Second)
		want = append(want, "android-surface-size=640x360", "android-surface-size=0x0")
		check()
	})
}

func TestAndroidSurfaceCancel(t *testing.T) {
	for _, event := range []string{"invalid", "destroy", "close", "replace"} {
		t.Run(event, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var log androidSurfaceLog
				r := androidSurface{client: &log}
				r.OnAvailable(1, 800, 600)
				time.Sleep(30 * time.Millisecond)
				switch event {
				case "invalid":
					r.OnSizeChanged(0, 600)
				case "destroy":
					r.OnDestroyed()
				case "close":
					r.close()
					r.OnAvailable(2, 400, 300)
				case "replace":
					before := len(log.snapshot(&r))
					r.OnAvailable(2, 400, 300)
					want := []string{"android-surface-size=400x300", "wid=2", "vo=gpu"}
					if got := log.snapshot(&r)[before:]; !slices.Equal(got, want) {
						t.Fatalf("direct replacement writes = %v, want %v", got, want)
					}
				}
				n := len(log.snapshot(&r))
				r.RequestRedraw()
				time.Sleep(25 * time.Millisecond)
				if got := log.snapshot(&r); len(got) != n {
					t.Fatalf("stale writes: %v", got[n:])
				}
				time.Sleep(time.Second)
				synctest.Wait()
				if event == "replace" {
					if !slices.Equal(log[n:], []string{"android-surface-size=0x0"}) {
						t.Fatalf("replacement writes: %v", log[n:])
					}
				} else if len(log) != n {
					t.Fatalf("inactive writes: %v", log[n:])
				}
			})
		})
	}
}

func TestAndroidSurfaceConcurrentClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log androidSurfaceLog
		r := androidSurface{client: &log}
		r.onFrame = r.RequestRedraw // Invalidation may re-enter the renderer.
		r.OnAvailable(1, 800, 600)
		// Race teardown and another resize with a due callback.
		time.AfterFunc(50*time.Millisecond, r.OnDestroyed)
		time.AfterFunc(50*time.Millisecond, func() { r.OnSizeChanged(640, 360) })
		time.AfterFunc(50*time.Millisecond, r.RequestRedraw)
		time.AfterFunc(50*time.Millisecond, func() { r.close() })
		time.Sleep(time.Second)
		synctest.Wait()
		if r.close() || !slices.Equal(log[len(log)-2:], []string{"vo=null", "wid=0"}) {
			t.Fatalf("teardown writes: %v", log)
		}
	})
}
