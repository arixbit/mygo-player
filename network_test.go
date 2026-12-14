package player

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func registerAccelerated(t *testing.T, b *httpsBridge, target string) (string, *mediaNetwork) {
	t.Helper()
	n := newMediaNetwork()
	root, err := b.register(target, map[string]string{"X-Media-Test": "fixture"}, "", "", n)
	if err != nil {
		t.Fatal(err)
	}
	return root, n
}

func TestNetworkRangeWindow(t *testing.T) {
	// Differently marked chunks expose out-of-order writes. Force two upstream
	// reads to overlap instead of asserting wall-clock timing.
	payload := make([]byte, 10*rangeChunk+197)
	for i := range payload {
		payload[i] = byte(i / rangeChunk)
	}
	var active, peak, retries atomic.Int32
	parallel := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Media-Test") != "fixture" {
			t.Error("lost media header")
		}
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("Range") == "bytes=83-" {
			if r.ProtoMajor != 2 {
				t.Error("initial request lost HTTP/2")
			}
		} else {
			if r.Header.Get("If-Range") != `"v1"` || r.ProtoMajor != 1 {
				t.Error("missing validator or not HTTP/1")
			}
			if r.Header.Get("Range") == "bytes=1048659-2097234" {
				switch retries.Add(1) {
				case 1:
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				case 2:
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
			}
			v := active.Add(1)
			defer active.Add(-1)
			for old := peak.Load(); v > old; old = peak.Load() {
				if peak.CompareAndSwap(old, v) {
					if v >= 2 && old < 2 {
						close(parallel)
					}
					break
				}
			}
			select {
			case <-parallel:
			case <-time.After(3 * time.Second):
				t.Error("no overlapping ranges")
			}
		}
		http.ServeContent(w, r, "test.mkv", time.Time{}, bytes.NewReader(payload))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	b := newTestTLSBridge(t, srv)
	root, _ := registerAccelerated(t, b, srv.URL+"/test.mkv")
	req, _ := http.NewRequest(http.MethodGet, root, nil)
	req.Header.Set("Range", "bytes=83-")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 206 || !bytes.Equal(got, payload[83:]) {
		t.Fatalf("bad range response: status=%d len=%d err=%v", resp.StatusCode, len(got), err)
	}
	if peak.Load() < 2 || peak.Load() > rangeWorkers || retries.Load() != 3 {
		t.Fatalf("parallel=%d attempts=%d", peak.Load(), retries.Load())
	}
}

func TestNetworkRangeFallback(t *testing.T) {
	payload := bytes.Repeat([]byte("A"), 4*rangeChunk)
	for _, mode := range []string{"disabled", "ignored", "incorrect", "changed", "resume", "small", "missing", "weak", "timestamp"} {
		t.Run(mode, func(t *testing.T) {
			var parts atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch mode {
				case "missing":
				case "weak":
					w.Header().Set("ETag", `W/"v1"`)
				case "timestamp":
					w.Header().Set("Last-Modified", "Wed, 01 Jan 2025 00:00:00 GMT")
				default:
					w.Header().Set("ETag", `"v1"`)
				}
				if part := r.Header.Get("Range"); part != "" {
					parts.Add(1)
					switch mode {
					case "incorrect":
						w.Header().Set("Content-Range", "bytes 0-2/3")
						w.WriteHeader(206)
						io.WriteString(w, "BAD")
						return
					case "changed":
						w.Header().Set("ETag", `"v2"`)
						fallthrough
					case "missing", "weak", "timestamp":
						r.Header.Del("If-Range")
						http.ServeContent(w, r, "video.mp4", time.Time{}, bytes.NewReader(bytes.Repeat([]byte("B"), len(payload))))
						return
					case "resume":
						if part == "bytes=2097152-3145727" {
							w.WriteHeader(416)
							return
						}
					}
				}
				if mode == "ignored" {
					_, _ = w.Write(payload)
					return
				}
				http.ServeContent(w, r, "video.mp4", time.Time{}, bytes.NewReader(payload))
			}))
			defer srv.Close()
			b := newTestTLSBridge(t, srv)
			var root string
			if mode == "disabled" {
				var err error
				root, err = b.Register(srv.URL, nil, "", "")
				if err != nil {
					t.Fatal(err)
				}
			} else {
				root, _ = registerAccelerated(t, b, srv.URL)
			}
			req, _ := http.NewRequest(http.MethodGet, root, nil)
			want := payload
			if mode == "ignored" {
				req.Header.Set("Range", "bytes=0-")
			}
			if mode == "small" {
				req.Header.Set("Range", "bytes=0-63")
				want = payload[:64]
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			if err != nil || !bytes.Equal(data, want) {
				t.Fatalf("invalid fallback: length=%d err=%v", len(data), err)
			}
			switch mode {
			case "disabled", "missing", "weak", "timestamp":
				if parts.Load() != 0 {
					t.Errorf("%s made %d extra range requests, want 0", mode, parts.Load())
				}
			case "ignored", "small":
				if parts.Load() != 1 {
					t.Error("unexpected parallel requests")
				}
			default:
				if parts.Load() < 1 {
					t.Error("fallback not exercised")
				}
			}
		})
	}
}

func TestNetworkHLSPrefetch(t *testing.T) {
	var segmentHits atomic.Int32
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Media-Test") != "" {
			t.Error("cross-origin header leaked")
		}
		segmentHits.Add(1)
		io.WriteString(w, "second")
	}))
	defer cdn.Close()
	playlist := "#EXTM3U\n#EXTINF:4,\nfirst.ts\n#EXTINF:4,\n" + cdn.URL + "/second.ts\n#EXT-X-ENDLIST\n"
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Media-Test") != "fixture" {
			t.Error("lost same-origin header")
		}
		if r.URL.Path == "/index.m3u8" {
			io.WriteString(w, playlist)
			return
		}
		io.WriteString(w, "first")
	}))
	defer origin.Close()
	b := newTestTLSBridge(t, origin)
	root, n := registerAccelerated(t, b, origin.URL+"/index.m3u8")
	lines := strings.Split(bridgeGET(t, root), "\n")
	if bridgeGET(t, lines[2]) != "first" {
		t.Fatal("first segment")
	}
	waitFor(t, 3*time.Second, "prefetched segment", func() bool {
		return segmentHits.Load() == 1 && n.meter.speed(time.Now()) == int64(len(playlist)+len("firstsecond"))
	})
	req, _ := http.NewRequest(http.MethodGet, lines[4], nil)
	req.Header.Set("Range", "bytes=0-")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || string(data) != "second" || segmentHits.Load() != 1 {
		t.Fatalf("bad cached data: hits=%d err=%v", segmentHits.Load(), err)
	}
	if n.meter.speed(time.Now()) > int64(len(playlist)+len("firstsecond")) {
		t.Error("cache hit counted twice")
	}
}

func TestNetworkHLSStreamPending(t *testing.T) {
	t.Run("finish", func(t *testing.T) { testHLSStreamPending(t, false) })
	t.Run("disconnect", func(t *testing.T) { testHLSStreamPending(t, true) })
}

func testHLSStreamPending(t *testing.T, disconnect bool) {
	t.Helper()
	// The origin won't send the tail until the player gets the prefix.
	const playlist = "#EXTM3U\n#EXTINF:4,\na.ts\n#EXTINF:4,\nb.ts\n#EXT-X-ENDLIST\n"
	release := make(chan struct{})
	var canceled atomic.Bool
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.m3u8":
			io.WriteString(w, playlist)
		case "/a.ts":
			io.WriteString(w, "a")
		case "/b.ts":
			hits.Add(1)
			io.WriteString(w, "first bytes")
			w.(http.Flusher).Flush()
			select {
			case <-release:
				io.WriteString(w, " and tail")
			case <-r.Context().Done():
				canceled.Store(true)
			}
		}
	}))
	t.Cleanup(srv.Close)
	b := newTestTLSBridge(t, srv)
	root, n := registerAccelerated(t, b, srv.URL+"/index.m3u8")
	lines := strings.Split(bridgeGET(t, root), "\n")
	bridgeGET(t, lines[2])
	waitFor(t, 2*time.Second, "prefetched prefix", func() bool {
		return n.meter.speed(time.Now()) >= int64(len(playlist)+len("afirst bytes"))
	})
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(lines[4])
	if err != nil {
		t.Fatalf("get in-flight segment before tail: %v", err)
	}
	defer resp.Body.Close()
	prefix := make([]byte, len("first bytes"))
	if _, err := io.ReadFull(resp.Body, prefix); err != nil || string(prefix) != "first bytes" {
		t.Fatalf("prefix = %q, err = %v, want first bytes", prefix, err)
	}
	if disconnect {
		resp.Body.Close()
		waitFor(t, 2*time.Second, "cancel in-flight upstream after player disconnect", canceled.Load)
		return
	}
	close(release)
	tail, err := io.ReadAll(resp.Body)
	if err != nil || string(tail) != " and tail" || hits.Load() != 1 {
		t.Fatalf("tail = %q, err = %v, hits = %d, want one complete stream", tail, err, hits.Load())
	}
}

func TestNetworkHLSSeekWindow(t *testing.T) {
	const playlist = "#EXTM3U\n#EXTINF:4,\na.ts\n#EXTINF:4,\nb.ts\n#EXTINF:4,\nc.ts\n" +
		"#EXTINF:4,\nd.ts\n#EXTINF:4,\ne.ts\n#EXTINF:4,\nf.ts\n#EXT-X-ENDLIST\n"
	var started, canceled, ahead atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.m3u8":
			io.WriteString(w, playlist)
		case "/c.ts":
			started.Add(1)
			<-r.Context().Done()
			canceled.Add(1)
		case "/e.ts", "/f.ts":
			ahead.Add(1)
		default:
			io.WriteString(w, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	b := newTestTLSBridge(t, srv)
	root, n := registerAccelerated(t, b, srv.URL+"/index.m3u8")
	lines := strings.Split(bridgeGET(t, root), "\n")
	bridgeGET(t, lines[2])
	waitFor(t, 2*time.Second, "buffered b.ts and pending c.ts", func() bool {
		return started.Load() == 1 && n.meter.speed(time.Now()) >= int64(len(playlist)+len("/a.ts/b.ts"))
	})
	if got := bridgeGET(t, lines[8]); got != "/d.ts" {
		t.Fatalf("seek target = %q, want /d.ts", got)
	}
	waitFor(t, 2*time.Second, "cancel c.ts and prefetch e.ts/f.ts after seek", func() bool {
		return canceled.Load() == 1 && ahead.Load() == 2
	})
}

func TestNetworkHLSGuardsAndCancellation(t *testing.T) {
	for _, v := range []string{"#EXTM3U\na.ts\nb.ts\n", "#EXT-X-STREAM-INF:BANDWIDTH=512\na.m3u8\n#EXT-X-ENDLIST", "#EXT-X-BYTERANGE:100@0\na.ts\n#EXT-X-ENDLIST"} {
		if isVODPlaylist([]byte(v)) {
			t.Errorf("unsafe prefetch for %q", v)
		}
	}
	started, ended := make(chan struct{}), make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.m3u8":
			io.WriteString(w, "#EXTM3U\n#EXTINF:4,\na.ts\n#EXTINF:4,\nb.ts\n#EXT-X-ENDLIST\n")
		case "/a.ts":
			io.WriteString(w, "first")
		case "/b.ts":
			close(started)
			select {
			case <-r.Context().Done():
				close(ended)
			case <-time.After(5 * time.Second):
			}
		}
	}))
	defer srv.Close()
	b := newTestTLSBridge(t, srv)
	root, _ := registerAccelerated(t, b, srv.URL+"/index.m3u8")
	lines := strings.Split(bridgeGET(t, root), "\n")
	bridgeGET(t, lines[2])
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("no prefetch")
	}
	b.ResetSession()
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		t.Error("prefetch outlived session")
	}
}

func TestNetworkSpeed(t *testing.T) {
	var m downloadMeter
	start := time.Unix(100, 0)
	m.add(start, 100)
	m.add(start.Add(500*time.Millisecond), 50)
	for _, tc := range []struct {
		ms   int
		want int64
	}{{900, 150}, {1000, 50}, {1500, 0}} {
		if got := m.speed(start.Add(time.Duration(tc.ms) * time.Millisecond)); got != tc.want {
			t.Errorf("after %dms = %d, want %d", tc.ms, got, tc.want)
		}
	}
}

func TestNetworkPlayerOpen(t *testing.T) {
	clip := genClip(t, requireLibMPVAndFFmpeg(t), "network.mkv", clipSpec{dur: 4})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, clip) }))
	defer srv.Close()
	p := newTestPlayer(t, Options{})
	if err := p.Open(srv.URL+"/video.mkv", OpenOptions{NetworkAcceleration: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "upstream bytes", func() bool { return p.Snapshot().DownloadSpeed > 0 })
	waitFor(t, 8*time.Second, "accelerated playback", func() bool { return p.FramesRendered() > 0 && p.Snapshot().Duration > 0 })
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	if p.Snapshot().DownloadSpeed != 0 {
		t.Fatal("speed after Stop")
	}
	if err := p.Open(srv.URL + "/video.mkv"); err != nil {
		t.Fatal(err)
	}
	if p.download.Load() != nil || (!useHTTPSBridge && p.lastTarget != srv.URL+"/video.mkv") {
		t.Fatal("acceleration leaked into the next Open")
	}
}

func TestNetworkPlayerHLS(t *testing.T) {
	ffmpeg := requireLibMPVAndFFmpeg(t)
	clip := genClip(t, ffmpeg, "network.mkv", clipSpec{dur: 5})
	dir := t.TempDir()
	cmd := exec.Command(ffmpeg, "-v", "error", "-i", clip, "-c", "copy", "-hls_time", "1", "-hls_playlist_type", "vod", filepath.Join(dir, "movie.m3u8"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate HLS: %v %s", err, out)
	}
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	p := newTestPlayer(t, Options{})
	if err := p.Open(srv.URL+"/movie.m3u8", OpenOptions{NetworkAcceleration: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 8*time.Second, "play across HLS segments", func() bool {
		s := p.Snapshot()
		return s.Position > 2*time.Second && s.AudioTrackID > 0 && p.FramesRendered() > 0
	})
}

func TestNetworkRangeCancel(t *testing.T) {
	started, ended := make(chan struct{}), make(chan struct{})
	payload := make([]byte, 2*rangeChunk)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"stable"`)
		if r.Header.Get("Range") == "" {
			http.ServeContent(w, r, "movie.mkv", time.Time{}, bytes.NewReader(payload))
			return
		}
		close(started)
		select {
		case <-r.Context().Done():
			close(ended)
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()
	b := newTestTLSBridge(t, srv)
	root, _ := registerAccelerated(t, b, srv.URL)
	resp, err := http.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.CopyN(io.Discard, resp.Body, rangeChunk); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("no parallel read")
	}
	resp.Body.Close()
	select {
	case <-ended:
	case <-time.After(2 * time.Second):
		t.Error("range request outlived the player request")
	}
}
