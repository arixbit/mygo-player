package player

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type subtitleFontTransport func(*http.Request) (*http.Response, error)

func (f subtitleFontTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func testSubtitleAssets() []subtitleFontAsset {
	var assets []subtitleFontAsset
	for _, a := range subtitleFontAssets {
		a.size = int64(len(a.path))
		a.digest = fmt.Sprintf("%x", sha256.Sum256([]byte(a.path)))
		assets = append(assets, a)
	}
	return assets
}

func testFontResponse(s string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Body: io.NopCloser(strings.NewReader(s))}
}

func TestSubtitleFontCacheConcurrentAndOffline(t *testing.T) {
	cache := t.TempDir()
	assets := testSubtitleAssets()
	var requests atomic.Int32
	client := &http.Client{Transport: subtitleFontTransport(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		for _, a := range assets {
			if req.URL.String() == a.url {
				return testFontResponse(a.path), nil
			}
		}
		return nil, errors.New("unknown font URL")
	})}
	errs := make(chan error, 4)
	for range cap(errs) {
		go func() {
			dir, family, err := installSubtitleFont(t.Context(), cache, client, assets, nil)
			if err == nil && (dir != filepath.Join(cache, "noto-sans-sc-2.004", "fonts") || family != subtitleFontFamily) {
				err = fmt.Errorf("unexpected result %q, %q", dir, family)
			}
			errs <- err
		}()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("issued %d requests, want one per asset", got)
	}
	offline := &http.Client{Transport: subtitleFontTransport(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("offline")
	})}
	if _, _, err := installSubtitleFont(t.Context(), cache, offline, assets, nil); err != nil {
		t.Fatal(err)
	}
	root, err := subtitleFontRoot(cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range assets {
		if !a.cached(t.Context(), root) {
			t.Fatalf("missing verified %s", a.path)
		}
	}
}

func TestSubtitleFontCacheFailureAndRetry(t *testing.T) {
	for _, failure := range []string{"status", "truncated", "oversized", "checksum", "cancelled"} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cache := t.TempDir()
			root, err := subtitleFontRoot(cache)
			if err != nil {
				t.Fatal(err)
			}
			assets := testSubtitleAssets()
			font := assets[1]
			// Same size, incorrect bytes. Retry has to detect corruption even
			// when the versioned filename and the reported size are correct.
			dest := filepath.Join(root, font.path)
			if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
				t.Fatal(err)
			}
			corrupt := strings.Repeat("x", int(font.size))
			if err := os.WriteFile(dest, []byte(corrupt), 0o600); err != nil {
				t.Fatal(err)
			}
			var fontCalls, licenseCalls int
			client := &http.Client{Transport: subtitleFontTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() == assets[0].url {
					licenseCalls++
					return testFontResponse(assets[0].path), nil
				}
				fontCalls++
				if fontCalls == 1 {
					switch failure {
					case "status":
						resp := testFontResponse("")
						resp.StatusCode = http.StatusForbidden
						return resp, nil
					case "truncated":
						return testFontResponse(font.path[:2]), nil
					case "oversized":
						return testFontResponse(font.path + "x"), nil
					case "checksum":
						return testFontResponse(corrupt), nil
					case "cancelled":
						cancel()
					}
				}
				return testFontResponse(font.path), nil
			})}
			trace := &subtitleFontTrace{id: 1, started: time.Now()}
			dir, _, err := installSubtitleFont(ctx, cache, client, assets, trace)
			if err == nil || dir != "" {
				t.Fatalf("failed download exposed dir=%q err=%v", dir, err)
			}
			line := trace.complete(err)
			for _, field := range []string{"attempt=1", "license=downloaded license_ms=", "font=failed font_ms=", "font_bytes="} {
				if !strings.Contains(line.text, field) {
					t.Errorf("missing %q: %s", field, line.text)
				}
			}
			if failure == "status" {
				if line.level != "error" || !strings.Contains(line.text, "result=failed") || !strings.Contains(line.text, "reason=http-403") {
					t.Fatalf("HTTP failure log: %+v", line)
				}
				t.Log(line.text)
			}
			data, err := os.ReadFile(dest)
			if err != nil || string(data) != corrupt {
				t.Fatalf("failed download replaced earlier file: %v", err)
			}
			if files, err := filepath.Glob(filepath.Join(root, ".download-*")); err != nil || len(files) != 0 {
				t.Fatalf("partial cache files: %v, %v", files, err)
			}
			trace = &subtitleFontTrace{id: 2, started: time.Now(), confirmed: true}
			if _, _, err := installSubtitleFont(t.Context(), cache, client, assets, trace); err != nil {
				t.Fatal(err)
			}
			line = trace.complete(nil)
			for _, field := range []string{"attempt=2 confirmed=true result=ready", "license=cached license_ms=", "font=downloaded font_ms=", fmt.Sprintf("font_bytes=%d", font.size)} {
				if !strings.Contains(line.text, field) {
					t.Errorf("missing %q: %s", field, line.text)
				}
			}
			if failure == "status" {
				t.Log(line.text)
			}
			if !font.cached(t.Context(), root) || licenseCalls != 1 || fontCalls != 2 {
				t.Fatalf("retry requests: license=%d font=%d", licenseCalls, fontCalls)
			}
		})
	}
}
