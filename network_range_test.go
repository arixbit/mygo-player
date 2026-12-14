package player

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func rangePayload(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte((i >> 15) ^ (i >> 7) ^ (i % 251))
	}
	return data
}

type blockedRangeWriter struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	release <-chan struct{}
	blocked bool
	fail    bool
}

func (w *blockedRangeWriter) Write(p []byte) (int, error) {
	if !w.blocked && w.Body.Len() >= rangeChunk {
		w.blocked = true
		close(w.entered)
		<-w.release
		if w.fail {
			return 0, errors.New("player stopped reading")
		}
	}
	return w.ResponseRecorder.Write(p)
}

func TestNetworkRangeBackpressureAndCancellation(t *testing.T) {
	data := rangePayload(10*rangeChunk + 197)
	for _, mode := range []string{"slow", "write-error", "seek", "stop"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var parts atomic.Int32
			started, ended := make(chan struct{}, rangeWorkers), make(chan struct{}, rangeWorkers)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("ETag", `"v1"`)
				if r.Header.Get("If-Range") != "" {
					parts.Add(1)
					started <- struct{}{}
					if mode == "seek" || mode == "stop" {
						var lo, hi int
						_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &lo, &hi)
						w.Header().Set("Content-Length", fmt.Sprint(hi-lo+1))
						w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", lo, hi, len(data)))
						w.WriteHeader(http.StatusPartialContent)
						_, _ = w.Write(data[lo : lo+(32<<10)])
						w.(http.Flusher).Flush()
						<-r.Context().Done()
					} else {
						http.ServeContent(w, r, "clip.mp4", time.Time{}, bytes.NewReader(data))
					}
					// Later refills must not block the handler on test telemetry.
					select {
					case ended <- struct{}{}:
					default:
					}
					return
				}
				http.ServeContent(w, r, "clip.mp4", time.Time{}, bytes.NewReader(data))
			}))
			t.Cleanup(srv.Close)
			b := newTestTLSBridge(t, srv)
			root, network := registerAccelerated(t, b, srv.URL)
			release := make(chan struct{})
			var unblock atomic.Bool
			unblockWriter := func() {
				if unblock.CompareAndSwap(false, true) {
					close(release)
				}
			}
			defer unblockWriter()
			w := &blockedRangeWriter{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), release: release, fail: mode == "write-error"}
			done := make(chan struct{})
			go func() {
				b.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, root, nil))
				close(done)
			}()
			await := func(ch <-chan struct{}, what string) {
				t.Helper()
				select {
				case <-ch:
				case <-time.After(3 * time.Second):
					t.Fatalf("timeout waiting for %s", what)
				}
			}
			await(w.entered, "player backpressure after first incremental batch")
			for i := 0; i < rangeWorkers; i++ {
				await(started, "bounded read-ahead window")
			}
			if mode == "seek" {
				cancel()
			} else if mode == "stop" {
				b.ResetSession()
			}
			for i := 0; i < rangeWorkers; i++ {
				await(ended, "upstream completion or cancellation while consumer is blocked")
			}
			if got := parts.Load(); got != rangeWorkers {
				t.Fatalf("slow consumer launched %d ranges, want bounded window %d", got, rangeWorkers)
			}
			unblockWriter()
			await(done, "worker cleanup and bridge return")
			if !network.ranges.TryLock() {
				t.Fatal("read-ahead lock outlived the request")
			}
			network.ranges.Unlock()
			if mode == "slow" && !bytes.Equal(w.Body.Bytes(), data) {
				t.Fatal("slow consumption corrupted the reused buffers")
			}
			if mode == "write-error" && w.Body.Len() != rangeChunk {
				t.Fatalf("wrote after player error: %d bytes", w.Body.Len())
			}
			if mode == "seek" {
				// The same Open can immediately serve another read after Seek.
				next := httptest.NewRecorder()
				r := httptest.NewRequest(http.MethodGet, root, nil)
				r.Header.Set("Range", "bytes=83-197")
				b.ServeHTTP(next, r)
				if next.Code != http.StatusPartialContent || !bytes.Equal(next.Body.Bytes(), data[83:198]) {
					t.Fatal("seek could not start the next read")
				}
			}
		})
	}
}

func TestNetworkRangeInterruptedDelivery(t *testing.T) {
	const begin, block = 83, 32 << 10
	data := rangePayload(4*rangeChunk + 197)
	changed := bytes.Repeat([]byte{0xff}, len(data))
	for _, tc := range []struct {
		name    string
		chunk   int
		resume  bool
		changed bool
	}{
		{"retry-first", 1, false, false},
		{"retry-later", 2, false, false},
		{"resume-first", 1, true, false},
		{"resume-later", 2, true, false},
		{"changed-retry", 1, false, true},
		{"changed-resume", 2, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := begin + tc.chunk*rangeChunk
			end := start + rangeChunk - 1
			var retries, resumes atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("ETag", `"v1"`)
				part := r.Header.Get("Range")
				if part != fmt.Sprintf("bytes=%d-", begin) && r.Header.Get("If-Range") != `"v1"` {
					t.Error("lost strong If-Range validator")
				}
				switch part {
				case fmt.Sprintf("bytes=%d-%d", start, end):
					w.Header().Set("Content-Length", fmt.Sprint(rangeChunk))
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
					w.WriteHeader(http.StatusPartialContent)
					// Publish one batch, then truncate inside the next batch. The
					// retry must not overwrite or repeat the published prefix.
					_, _ = w.Write(data[start : start+block+137])
					return
				case fmt.Sprintf("bytes=%d-%d", start+block, end):
					retries.Add(1)
					if tc.resume {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					if tc.changed {
						w.Header().Set("ETag", `"v2"`)
					}
				case fmt.Sprintf("bytes=%d-%d", start+block, len(data)-1):
					resumes.Add(1)
					if tc.changed {
						w.Header().Set("ETag", `"v2"`)
					}
				}
				body := data
				if w.Header().Get("ETag") == `"v2"` {
					// Even a server that ignores If-Range and returns 206 with
					// different bytes must not bypass the ETag check.
					r.Header.Del("If-Range")
					body = changed
				}
				http.ServeContent(w, r, "clip.mp4", time.Time{}, bytes.NewReader(body))
			}))
			t.Cleanup(srv.Close)
			b := newTestTLSBridge(t, srv)
			root, _ := registerAccelerated(t, b, srv.URL)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, root, nil)
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", begin))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			got, err := io.ReadAll(resp.Body)
			want := data[begin:]
			if tc.changed {
				want = data[begin : start+block]
				if err != io.ErrUnexpectedEOF {
					t.Fatalf("version change must truncate the response, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("retry duplicated, lost or changed bytes: got=%d want=%d", len(got), len(want))
			}
			wantRetries, wantResumes := int32(1), int32(0)
			if tc.resume {
				wantRetries = 2
			}
			if tc.resume || tc.changed {
				wantResumes = 1
			}
			if retries.Load() != wantRetries || resumes.Load() != wantResumes {
				t.Fatalf("continuation from first unpublished byte: retries=%d/%d resumes=%d/%d", retries.Load(), wantRetries, resumes.Load(), wantResumes)
			}
		})
	}
}

func TestNetworkRangeIncrementalDelivery(t *testing.T) {
	const begin, block = 83, 32 << 10
	data := rangePayload(3*rangeChunk + 197)
	received := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("Range") != fmt.Sprintf("bytes=%d-%d", begin+rangeChunk, begin+2*rangeChunk-1) {
			http.ServeContent(w, r, "clip.mp4", time.Time{}, bytes.NewReader(data))
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(rangeChunk))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", begin+rangeChunk, begin+2*rangeChunk-1, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[begin+rangeChunk : begin+rangeChunk+block])
		w.(http.Flusher).Flush()
		// This is a causal gate, not a throughput or timing benchmark: the
		// rest cannot arrive until the downstream has read the first batch.
		select {
		case <-received:
			_, _ = w.Write(data[begin+rangeChunk+block : begin+2*rangeChunk])
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	b := newTestTLSBridge(t, srv)
	root, _ := registerAccelerated(t, b, srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, root, nil)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-", begin))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got := make([]byte, len(data)-begin)
	if _, err := io.ReadFull(resp.Body, got[:rangeChunk+block]); err != nil {
		t.Fatalf("second range did not deliver 32 KiB before its remainder was released: %v", err)
	}
	close(received)
	if _, err := io.ReadFull(resp.Body, got[rangeChunk+block:]); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(got, data[begin:]) {
		t.Fatalf("incremental response: status=%d length=%d; bytes must match through the tail", resp.StatusCode, len(got))
	}
}
