package player

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arixbit/mygo-player/internal/mpv"
)

func TestSubtitleFontLogRedactsFailureDetails(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&url.Error{Op: "GET", URL: "https://private.example/secret?token=secret", Err: &net.DNSError{Name: "private.example"}}, "dns-lookup"},
		{&os.PathError{Op: "write", Path: "/private/secret", Err: syscall.ENOSPC}, syscall.ENOSPC.Error()},
		{&tls.CertificateVerificationError{Err: errors.New("private certificate details")}, "tls-certificate"},
		{context.DeadlineExceeded, "deadline-exceeded"},
	} {
		got := subtitleFontErrorReason(tc.err)
		if got != tc.want {
			t.Errorf("%T: got %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestSubtitleFontLogLevelAndReentry(t *testing.T) {
	f := &subtitleFontSupport{hostLogLimit: 30, logs: make(chan subtitleFontLog, 4)}
	p := &Player{subtitleFonts: f}
	var delivered []string
	p.opts.OnLog = func(level, prefix, msg string) {
		if !p.cmdMu.TryLock() {
			t.Fatal("logger held the command mutex")
		}
		p.cmdMu.Unlock()
		_ = p.Snapshot()
		delivered = append(delivered, level+" "+prefix+" "+msg)
	}
	// At warn verbosity a successful preparation is silent.
	trace := &subtitleFontTrace{id: 1, started: time.Now()}
	trace.stage("cache", "hit", trace.started, -1)
	trace.stage("apply", "ok", trace.started, -1)
	line := trace.complete(nil)
	p.queueSubtitleFontLog(line)
	if len(f.logs) != 0 {
		t.Fatal("info delivered with warn verbosity")
	}
	// Event-loop dispatch preserves the line intact and stops after Close.
	f.hostLogLimit = 40
	p.queueSubtitleFontLog(line)
	p.flushSubtitleFontLogs()
	if len(delivered) != 1 || !strings.Contains(delivered[0], "info ios-fonts attempt=1") || !strings.Contains(delivered[0], "cache=hit cache_ms=") || !strings.Contains(delivered[0], "apply=ok apply_ms=") {
		t.Fatalf("unexpected host diagnostics: %q", delivered)
	}
	p.closing.Store(true)
	f.logs <- line
	p.flushSubtitleFontLogs()
	if len(delivered) != 1 {
		t.Fatal("called host logger after closure")
	}
}

func TestSubtitleFontLogFullQueue(t *testing.T) {
	f := &subtitleFontSupport{hostLogLimit: 40, logs: make(chan subtitleFontLog, 1)}
	p := &Player{subtitleFonts: f}
	f.logs <- subtitleFontLog{level: "info"}
	returned := make(chan struct{})
	go func() {
		p.queueSubtitleFontLog(subtitleFontLog{level: "info"})
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("full log queue blocked the font worker")
	}
}

// Exercise worker -> mpv Wakeup -> eventLoop, including calling a locking
// player method and then Close from the OnLog callback itself.
func TestSubtitleFontLogOnPlayerEventLoop(t *testing.T) {
	requireLibMPVAndFFmpeg(t)
	c, err := mpv.Create()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Initialize(); err != nil {
		c.TerminateDestroy()
		t.Fatal(err)
	}
	dir := t.TempDir()
	f := &subtitleFontSupport{hostLogLimit: 40, logs: make(chan subtitleFontLog, 4), pending: &subtitleFontRequest{}}
	f.load = func(ctx context.Context, confirmed bool, trace *subtitleFontTrace) (string, string, error) {
		if !confirmed {
			return "", "", fontContentError("http-503")
		}
		trace.stage("cache", "hit", time.Now(), -1)
		return dir, "Noto Sans SC", nil
	}
	p := &Player{client: c, subtitleFonts: f, eventDone: make(chan struct{}), releaseReady: make(chan struct{})}
	delivered := make(chan subtitleFontLog, 2)
	p.opts.OnLog = func(level, prefix, msg string) {
		if prefix != "ios-fonts" {
			return
		}
		if !p.onEventGoroutine() {
			t.Error("font callback ran outside the event goroutine")
		}
		if level == "error" {
			if err := p.DownloadSubtitleFont(); err != nil {
				t.Error(err)
			}
		} else if err := p.Close(); err != nil {
			t.Error(err)
		}
		delivered <- subtitleFontLog{level, msg}
	}
	go p.eventLoop()
	t.Cleanup(func() { _ = p.Close() })
	p.cmdMu.Lock()
	p.startSubtitleFontLocked(false)
	p.cmdMu.Unlock()
	for _, fields := range [][]string{{"error", "confirmed=false", "result=failed", "reason=http-503"}, {"info", "confirmed=true", "result=ready", "cache=hit cache_ms=", "apply=ok apply_ms="}} {
		select {
		case line := <-delivered:
			if line.level != fields[0] {
				t.Fatalf("level %s, want %s", line.level, fields[0])
			}
			for _, field := range fields[1:] {
				if !strings.Contains(line.text, field) {
					t.Errorf("missing %q from %q", field, line.text)
				}
			}
			t.Log(line.text)
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for reentrant font callback")
		}
	}
}
