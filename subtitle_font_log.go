package player

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/arixbit/mygo-player/internal/mpv"
)

// A single line records all completed stages, including the stage that failed.
// The worker owns the trace. Only the finished line crosses to the event loop.
type subtitleFontTrace struct {
	id        uint64
	started   time.Time
	confirmed bool
	stages    []string
}

type subtitleFontLog struct{ level, text string }

var nextSubtitleFontAttempt atomic.Uint64

func (t *subtitleFontTrace) stage(name, result string, start time.Time, bytes int64) {
	if t == nil {
		return
	}
	step := fmt.Sprintf("%s=%s %s_ms=%.3f", name, result, name, float64(time.Since(start))/float64(time.Millisecond))
	if bytes >= 0 {
		step += fmt.Sprintf(" %s_bytes=%d", name, bytes)
	}
	t.stages = append(t.stages, step)
}

func (t *subtitleFontTrace) complete(err error) subtitleFontLog {
	level, result := "info", "ready"
	switch {
	case errors.Is(err, errFontDownloadConsent):
		result = "needs-confirmation"
	case errors.Is(err, context.Canceled):
		result = "cancelled"
	case err != nil:
		level, result = "error", "failed"
	}
	msg := fmt.Sprintf("attempt=%d confirmed=%t result=%s total_ms=%.3f", t.id, t.confirmed, result, float64(time.Since(t.started))/float64(time.Millisecond))
	if len(t.stages) > 0 {
		msg += " " + strings.Join(t.stages, " ")
	}
	if result == "failed" {
		msg += " reason=" + subtitleFontErrorReason(err)
	}
	return subtitleFontLog{level, msg}
}

// Only messages created here from public sizes/status codes are safe to print
// verbatim. OS and transport errors can include paths, hosts or redirect URLs.
type fontContentError string

func (e fontContentError) Error() string { return string(e) }

func subtitleFontErrorReason(err error) string {
	var content fontContentError
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var timeout net.Error
	var errno syscall.Errno
	var mpvErr *mpv.Error
	switch {
	case errors.As(err, &content):
		return string(content)
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline-exceeded"
	case errors.As(err, &dns):
		if dns.IsTimeout {
			return "dns-timeout"
		}
		return "dns-lookup"
	case errors.As(err, &cert):
		return "tls-certificate"
	case errors.As(err, &errno):
		return errno.Error()
	case errors.As(err, &timeout) && timeout.Timeout():
		return "network-timeout"
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "incomplete-response"
	case errors.As(err, &mpvErr):
		return fmt.Sprintf("mpv-code-%d", mpvErr.Code)
	default:
		for cause := errors.Unwrap(err); cause != nil; cause = errors.Unwrap(err) {
			err = cause
		}
		return fmt.Sprintf("unclassified-%T", err)
	}
}

// Like libmpv's own log buffer, diagnostics are best effort if the event
// goroutine is busy. A full queue must not delay publishing the font status.
func (p *Player) queueSubtitleFontLog(line subtitleFontLog) {
	f := p.subtitleFonts
	if line.level == "info" && f.hostLogLimit < 40 {
		return
	}
	select {
	case f.logs <- line:
	default:
		return
	}
	p.cmdMu.Lock()
	if !p.closing.Load() {
		p.client.Wakeup()
	}
	p.cmdMu.Unlock()
}

func (p *Player) flushSubtitleFontLogs() {
	f := p.subtitleFonts
	if f == nil || f.logs == nil {
		return
	}
	for !p.closing.Load() {
		select {
		case line := <-f.logs:
			p.opts.OnLog(line.level, "ios-fonts", line.text)
		default:
			return
		}
	}
}
