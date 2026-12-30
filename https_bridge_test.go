package player

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestTLSBridge(t *testing.T, srv *httptest.Server) *httpsBridge {
	t.Helper()
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.DisableCompression = true
	b, err := newHTTPSBridge(tr)
	if err != nil {
		t.Fatalf("newHTTPSBridge failed: %v", err)
	}
	t.Cleanup(b.Close)
	return b
}

func TestHTTPSBridgeRangeHeadersAndFilename(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789ABCDEF"), 1024) // 16 KiB
	var gotAuth, gotUA, gotRef, gotRange string

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotUA = r.Header.Get("User-Agent")
		gotRef = r.Header.Get("Referer")
		gotRange = r.Header.Get("Range")
		w.Header().Set("Content-Type", "video/x-matroska")
		http.ServeContent(w, r, "episode.mkv", time.Time{}, bytes.NewReader(payload))
	}))
	defer srv.Close()

	b := newTestTLSBridge(t, srv)
	proxied, err := b.Register(
		srv.URL+"/media/第一集 01.mkv?sig=abc",
		map[string]string{"Authorization": "Bearer secret-token", "X-Custom": "ok"},
		"MyPlayer/2.0",
		"https://portal.example.com/",
	)
	if err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	if !strings.HasPrefix(proxied, "http://127.0.0.1:") {
		t.Fatalf("proxied URL = %q, want loopback http://127.0.0.1:...", proxied)
	}
	proxyURL, err := url.Parse(proxied)
	if err != nil || path.Base(proxyURL.Path) != "第一集 01.mkv" {
		t.Fatalf("proxied URL = %q, want preserved media filename", proxied)
	}

	// Range GET request (simulating FFmpeg seek).
	req, err := http.NewRequest(http.MethodGet, proxied, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=100-199")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET proxied failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206 Partial Content", resp.StatusCode)
	}
	if !bytes.Equal(body, payload[100:200]) {
		t.Fatalf("range body mismatch: got %d bytes", len(body))
	}
	if gotAuth != "Bearer secret-token" || gotUA != "MyPlayer/2.0" || gotRef != "https://portal.example.com/" || gotRange != "bytes=100-199" {
		t.Fatalf("unexpected upstream headers: auth=%q ua=%q ref=%q range=%q", gotAuth, gotUA, gotRef, gotRange)
	}

	// HEAD request must succeed with Content-Length and empty body.
	headResp, err := http.Head(proxied)
	if err != nil {
		t.Fatalf("HEAD proxied failed: %v", err)
	}
	headBody, _ := io.ReadAll(headResp.Body)
	headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK || len(headBody) != 0 || headResp.ContentLength != int64(len(payload)) {
		t.Fatalf("HEAD status=%d len=%d cl=%d, want 200/0/%d", headResp.StatusCode, len(headBody), headResp.ContentLength, len(payload))
	}
}

func TestHTTPSBridgeSecurityAndSessionReset(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	b := newTestTLSBridge(t, srv)
	proxied, err := b.Register(srv.URL+"/video.mkv", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// Wrong token -> 403 Forbidden.
	badTokenURL := strings.Replace(proxied, "/"+b.token+"/", "/wrongtoken/", 1)
	resp, err := http.Get(badTokenURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad token status = %d, want 403", resp.StatusCode)
	}

	// Non-GET/HEAD -> 405 Method Not Allowed.
	postResp, err := http.Post(proxied, "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", postResp.StatusCode)
	}

	// Unknown ID -> 404 Not Found.
	unknownResp, err := http.Get("http://" + b.addr + "/" + b.token + "/nonexistent/video.mkv")
	if err != nil {
		t.Fatal(err)
	}
	unknownResp.Body.Close()
	if unknownResp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown id status = %d, want 404", unknownResp.StatusCode)
	}

	// ResetSession revokes previously registered URLs.
	b.ResetSession()
	revokedResp, err := http.Get(proxied)
	if err != nil {
		t.Fatal(err)
	}
	revokedResp.Body.Close()
	if revokedResp.StatusCode != http.StatusNotFound {
		t.Fatalf("post-ResetSession status = %d, want 404", revokedResp.StatusCode)
	}
}

func TestHTTPSBridgeCrossHostRedirectStripsCredentials(t *testing.T) {
	var cdnAuth, cdnCookie, cdnUA, cdnRef string
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnAuth = r.Header.Get("Authorization")
		cdnCookie = r.Header.Get("Cookie")
		cdnUA = r.Header.Get("User-Agent")
		cdnRef = r.Header.Get("Referer")
		_, _ = w.Write([]byte("cdn-payload"))
	}))
	defer cdn.Close()

	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, cdn.URL+"/chunk.ts", http.StatusFound)
	}))
	defer origin.Close()

	tr := origin.Client().Transport.(*http.Transport).Clone()
	tr.DisableCompression = true
	b, err := newHTTPSBridge(tr)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	proxied, err := b.Register(
		origin.URL+"/redirect.mkv",
		map[string]string{"Authorization": "Bearer topsecret", "Cookie": "sid=123"},
		"MyApp/1.0",
		"https://origin.example/",
	)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.Get(proxied)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK || string(body) != "cdn-payload" {
		t.Fatalf("redirect response = %d %q, want 200 cdn-payload", resp.StatusCode, body)
	}
	if cdnAuth != "" || cdnCookie != "" {
		t.Fatalf("cross-host redirect leaked credentials: auth=%q cookie=%q", cdnAuth, cdnCookie)
	}
	if cdnUA != "MyApp/1.0" || cdnRef != "https://origin.example/" {
		t.Fatalf("cross-host redirect dropped UA/Referer: ua=%q ref=%q", cdnUA, cdnRef)
	}
}

func TestHTTPSBridgeRewritesHLSAndEncryptedKeyURIs(t *testing.T) {
	var keyAuth, segAuth string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hls/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			io.WriteString(gz, "#EXTM3U\n"+strings.Repeat("# playlist comment\n", 300))
			io.WriteString(gz, "#EXT-X-STREAM-INF:BANDWIDTH=800000\nvariant/index.m3u8\n")
			_ = gz.Close()
		case "/hls/variant/index.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"keys/enc.key\"\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:4.0,\nseg0.m4s\n"))
		case "/hls/variant/keys/enc.key":
			keyAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte("0123456789abcdef"))
		case "/hls/variant/init.mp4":
			_, _ = w.Write([]byte("INIT"))
		case "/hls/variant/seg0.m4s":
			segAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte("SEGMENT0"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := newTestTLSBridge(t, srv)
	masterProxied, err := b.Register(
		srv.URL+"/hls/master.m3u8",
		map[string]string{"Authorization": "Bearer hls-token"},
		"HLSClient/1.0",
		"",
	)
	if err != nil {
		t.Fatal(err)
	}

	// Fetch rewritten master playlist.
	resp, err := http.Get(masterProxied)
	if err != nil {
		t.Fatal(err)
	}
	masterBody, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.ContentLength != int64(len(masterBody)) || len(resp.TransferEncoding) != 0 {
		t.Errorf("GET rewritten gzip playlist: length=%d transfer=%v, want %d bytes without chunking", resp.ContentLength, resp.TransferEncoding, len(masterBody))
	}

	var variantURL string
	for _, line := range strings.Split(string(masterBody), "\n") {
		if strings.HasPrefix(line, "http://127.0.0.1:") {
			variantURL = strings.TrimSpace(line)
		}
	}
	if variantURL == "" || !strings.HasSuffix(variantURL, "index.m3u8") {
		t.Fatalf("master playlist did not rewrite variant URL:\n%s", masterBody)
	}

	// Fetch rewritten variant playlist.
	vResp, err := http.Get(variantURL)
	if err != nil {
		t.Fatal(err)
	}
	variantBody, _ := io.ReadAll(vResp.Body)
	vResp.Body.Close()
	variantText := string(variantBody)

	matches := hlsURIAttribRe.FindAllStringSubmatch(variantText, -1)
	if len(matches) != 2 {
		t.Fatalf("expected 2 rewritten URI attributes (KEY + MAP), got %d:\n%s", len(matches), variantText)
	}
	keyURL := matches[0][1]
	mapURL := matches[1][1]
	var segURL string
	for _, line := range strings.Split(variantText, "\n") {
		if strings.HasPrefix(line, "http://127.0.0.1:") {
			segURL = strings.TrimSpace(line)
		}
	}
	if !strings.HasPrefix(keyURL, "http://127.0.0.1:") || !strings.HasPrefix(mapURL, "http://127.0.0.1:") || !strings.HasSuffix(segURL, "seg0.m4s") {
		t.Fatalf("variant playlist rewrite incomplete:\n%s", variantText)
	}

	// Verify key, init map, and media segment all stream through the bridge with auth preserved.
	for _, tc := range []struct {
		url  string
		want string
	}{
		{keyURL, "0123456789abcdef"},
		{mapURL, "INIT"},
		{segURL, "SEGMENT0"},
	} {
		r, err := http.Get(tc.url)
		if err != nil {
			t.Fatalf("GET %s failed: %v", tc.url, err)
		}
		got, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusOK || string(got) != tc.want {
			t.Fatalf("GET %s = %d %q, want 200 %q", tc.url, r.StatusCode, got, tc.want)
		}
	}
	if keyAuth != "Bearer hls-token" || segAuth != "Bearer hls-token" {
		t.Fatalf("same-host HLS auth missing: keyAuth=%q segAuth=%q", keyAuth, segAuth)
	}
}

func bridgeGET(t *testing.T, target string) string {
	t.Helper()
	resp, err := http.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d, read error %v", target, resp.StatusCode, err)
	}
	return string(body)
}

func TestHTTPSBridgeLongPlaylistAndOriginScope(t *testing.T) {
	const segments = 5000
	var list strings.Builder
	list.WriteString("#EXTM3U\n")
	for i := range segments {
		fmt.Fprintf(&list, "#EXTINF:2,\nsegment-%d.ts\n", i)
	}
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("playlist credentials must remain at the registered origin")
		}
		if r.URL.Path == "/index.m3u8" {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			io.WriteString(w, list.String())
			return
		}
		io.WriteString(w, path.Base(r.URL.Path))
	}))
	defer cdn.Close()
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer playlist-test" {
			t.Error("missing origin authorization")
		}
		http.Redirect(w, r, cdn.URL+"/index.m3u8", http.StatusFound)
	}))
	defer origin.Close()
	b := newTestTLSBridge(t, origin)
	root, err := b.Register(origin.URL+"/index.m3u8", map[string]string{"Authorization": "Bearer playlist-test", "Cookie": "plan=test"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		var urls []string
		for line := range strings.SplitSeq(bridgeGET(t, root), "\n") {
			if strings.HasPrefix(line, "http://127.0.0.1:") {
				urls = append(urls, line)
			}
		}
		if len(urls) != segments {
			t.Fatalf("got %d segment URLs, want %d", len(urls), segments)
		}
		for _, i := range []int{0, segments / 2, segments - 1} {
			if got, want := bridgeGET(t, urls[i]), fmt.Sprintf("segment-%d.ts", i); got != want {
				t.Fatalf("segment %d = %q, want %q", i, got, want)
			}
		}
	}
}

func TestHTTPSBridgeResetCancelsStreamingRequest(t *testing.T) {
	started, ended := make(chan struct{}), make(chan struct{})
	resume := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-resume:
		}
		close(ended)
	}))
	defer srv.Close()
	defer close(resume)
	b := newTestTLSBridge(t, srv)
	media, err := b.Register(srv.URL+"/live.mkv", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if r, err := http.Get(media); err == nil {
			r.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("stream never started")
	}
	b.ResetSession()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("old upstream stream continued after media switch")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("local media request did not finish")
	}
}

func TestHTTPSBridgeGzipMediaWithPlaylistExtension(t *testing.T) {
	plain := []byte("a media file whose name ends in .m3u8")
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	if _, err := gz.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(compressed.Bytes())
	}))
	defer srv.Close()
	b := newTestTLSBridge(t, srv)
	media, err := b.Register(srv.URL+"/file.m3u8", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := bridgeGET(t, media); got != string(plain) {
		t.Fatalf("decoded payload %q, want %q", got, plain)
	}
}

func TestHTTPSBridgePlayerNetworkPlayback(t *testing.T) {
	original := useHTTPSBridge
	useHTTPSBridge = true
	t.Cleanup(func() { useHTTPSBridge = original })
	clip := genClip(t, requireLibMPVAndFFmpeg(t), "network.mkv", clipSpec{dur: 4})
	var media, captions atomic.Bool
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/movie.mkv":
			media.Store(true)
			http.ServeFile(w, r, clip)
		case "/captions.srt":
			if r.Header.Get("X-Media-Test") != "open" {
				t.Error("subtitle lost its per-open headers")
			}
			captions.Store(true)
			w.Header().Set("Content-Type", "application/x-subrip")
			io.WriteString(w, "1\n00:00:00,000 --> 00:00:03,000\nTest subtitle\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, origin.URL+r.URL.Path, http.StatusFound)
	}))
	defer redirect.Close()
	p := newTestPlayer(t, Options{})
	p.httpsBridge = newTestTLSBridge(t, origin)
	headers := map[string]string{"X-Media-Test": "open"}
	if err := p.Open(redirect.URL+"/movie.mkv", OpenOptions{Headers: headers}); err != nil {
		t.Fatal(err)
	}
	headers["X-Media-Test"] = "next"
	waitFor(t, 8*time.Second, "decode redirected HTTPS media", func() bool { return media.Load() && p.FramesRendered() > 0 && p.Snapshot().Duration > 0 })
	mpvPath, err := p.client.GetPropertyString("path")
	if err != nil || !strings.HasPrefix(mpvPath, "http://"+p.httpsBridge.addr+"/") {
		t.Fatalf("HTTP media did not use the bridge, path=%q err=%v", mpvPath, err)
	}
	if title := p.Snapshot().MediaTitle; strings.Contains(title, p.httpsBridge.addr) {
		t.Fatalf("media title contains the bridge URL: %q", title)
	}
	// Registering the last subtitle fails after the replacement media has
	// already been registered. The previous session must remain usable.
	subs := make([]string, maxBridgeEntries)
	for i := range subs {
		subs[i] = fmt.Sprintf("%s/sub-%d.srt", origin.URL, i)
	}
	for _, tc := range []struct {
		name, media string
		opts        OpenOptions
	}{
		{"invalid media URL", "https://", OpenOptions{}},
		{"invalid subtitle URL", redirect.URL + "/movie.mkv", OpenOptions{Subtitles: []string{"https://"}}},
		{"registration failure", origin.URL + "/movie.mkv", OpenOptions{
			Subtitles: subs, Paused: true, UserAgent: "new-agent", Headers: map[string]string{"X-Media-Test": "new"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := p.Open(tc.media, tc.opts); err == nil {
				t.Fatal("Open accepted an invalid request")
			}
			if p.activeHeaders["X-Media-Test"] != "open" || p.lastTarget != mpvPath {
				t.Error("failed Open replaced the current media or headers")
			}
			if paused, err := p.client.GetPropertyFlag("pause"); err != nil || paused {
				t.Errorf("failed Open affected playback: pause=%v err=%v", paused, err)
			}
			if ua, err := p.GetPropertyString("user-agent"); err != nil || ua == "new-agent" {
				t.Error("failed Open changed the native user agent")
			}
			req, err := http.NewRequest(http.MethodGet, mpvPath, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Range", "bytes=0-3")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			// A Matroska file starts with the EBML header.
			if err != nil || resp.StatusCode != http.StatusPartialContent || !bytes.Equal(data, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
				t.Fatalf("playing media unavailable after failed Open: status=%d, bytes=%x, err=%v", resp.StatusCode, data, err)
			}
		})
	}
	if err := p.AddSubtitleFile(origin.URL + "/captions.srt"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 8*time.Second, "load HTTPS subtitles", func() bool { return captions.Load() })
	if err := p.Seek(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 8*time.Second, "seek network media", func() bool { return p.Snapshot().Position >= 2*time.Second })
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPSBridgeHLSProbeWindow(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const variant = "#EXT-X-STREAM-INF:BANDWIDTH=800000\nvideo.m3u8\n"
		switch r.URL.Path {
		case "/single.m3u8":
			io.WriteString(w, "#EXTM3U\n"+variant)
		case "/multi.m3u8":
			io.WriteString(w, "#EXTM3U\n"+variant+"#EXT-X-STREAM-INF:BANDWIDTH=400000\nlow.m3u8\n")
		default:
			io.WriteString(w, "#EXTM3U\n#EXTINF:4,\nvideo.ts\n")
		}
	}))
	defer srv.Close()
	b := newTestTLSBridge(t, srv)
	var loading atomic.Bool
	b.isLoading = loading.Load
	var probes atomic.Int32
	b.probeClient.Transport.(*http.Transport).Proxy = func(*http.Request) (*url.URL, error) {
		probes.Add(1)
		return nil, nil
	}
	for _, tc := range []struct {
		name string
		want int32
	}{{"multi", 1}, {"single", 0}} {
		loading.Store(true)
		root, err := b.Register(srv.URL+"/"+tc.name+".m3u8", nil, "", "")
		if err != nil {
			t.Fatal(err)
		}
		child := strings.Split(bridgeGET(t, root), "\n")[2]
		bridgeGET(t, child)
		if got := probes.Swap(0); got != tc.want {
			t.Errorf("%s: got %d probe requests, want %d", tc.name, got, tc.want)
		}
		loading.Store(false)
		bridgeGET(t, child)
		if probes.Load() != 0 {
			t.Fatal("probe transport still active after track selection")
		}
	}
}

func TestHTTPSBridgeHLSSeparateAudio(t *testing.T) {
	ffmpeg := requireLibMPVAndFFmpeg(t)
	clip := genClip(t, ffmpeg, "source.mp4", clipSpec{dur: 4})
	dir := filepath.Dir(clip)
	cmd := exec.Command(ffmpeg, "-v", "error", "-i", clip,
		"-map", "0:v", "-c", "copy", filepath.Join(dir, "video.ts"),
		"-map", "0:a", "-c", "copy", filepath.Join(dir, "audio.ts"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("split HLS segments: %v\n%s", err, out)
	}
	files := http.FileServer(http.Dir(dir))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			io.WriteString(w, "#EXTM3U\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"English\",DEFAULT=YES,URI=\"audio.m3u8\"\n"+
				"#EXT-X-STREAM-INF:BANDWIDTH=800000,AUDIO=\"a\"\nvideo.m3u8\n")
		case "/audio.m3u8", "/video.m3u8":
			io.WriteString(w, "#EXTM3U\n#EXT-X-TARGETDURATION:4\n")
			if r.URL.Path == "/audio.m3u8" {
				// A long child playlist used to trigger EOF retries before video opened.
				io.WriteString(w, strings.Repeat("# audio rendition\n", 300))
			}
			fmt.Fprintf(w, "#EXTINF:4,\n%s.ts\n#EXT-X-ENDLIST\n", strings.TrimSuffix(r.URL.Path, ".m3u8"))
		default:
			files.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()

	original := useHTTPSBridge
	useHTTPSBridge = true
	t.Cleanup(func() { useHTTPSBridge = original })
	p := newTestPlayer(t, Options{})
	if err := p.Open(srv.URL + "/master.m3u8"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 8*time.Second, "HLS video with a separate audio track", func() bool {
		s := p.Snapshot()
		return s.Position > 0 && s.VideoWidth > 0 && s.AudioTrackID > 0
	})
}

func TestHTTPSBridgePlaylistRepresentationHeaders(t *testing.T) {
	// The rewritten body must exceed net/http's automatic length buffer.
	// Exercise both URI attributes and ordinary segment lines.
	source := "\uFEFF#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n" +
		strings.Repeat("#EXTINF:2,\r\n音频片段.aac?q=123\r\n", 64) + "#EXT-X-ENDLIST"
	var requests atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("ETag", `"upstream-playlist"`)
		http.ServeContent(w, r, "list.m3u8", time.Time{}, strings.NewReader(source))
	}))
	defer srv.Close()
	b := newTestTLSBridge(t, srv)
	media, err := b.Register(srv.URL+"/list.m3u8", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "#EXTM3U\n#EXT-X-MAP:URI=\"http://127.0.0.1:"
	full := bridgeGET(t, media)
	if !strings.HasPrefix(full, prefix) || strings.Count(full, "http://127.0.0.1:") != 65 || !strings.HasSuffix(full, "#EXT-X-ENDLIST") {
		t.Fatal("incomplete playlist rewrite")
	}
	for _, tc := range []struct {
		method, byteRange string
		wantRequests      int32
	}{
		{http.MethodGet, "bytes=0-", 1},
		{http.MethodGet, "bytes=0-12", 2},
		{http.MethodGet, "bytes=12-", 2},
		{http.MethodHead, "", 2},
	} {
		method := tc.method
		req, err := http.NewRequest(method, media, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.byteRange != "" {
			req.Header.Set("Range", tc.byteRange)
		}
		requests.Store(0)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := requests.Load(); got != tc.wantRequests {
			t.Errorf("%s %s: got %d upstream requests, want %d", method, tc.byteRange, got, tc.wantRequests)
		}
		if resp.ContentLength != int64(len(full)) || len(resp.TransferEncoding) != 0 {
			t.Errorf("%s rewritten playlist: length=%d transfer=%v, want %d bytes without chunking", method, resp.ContentLength, resp.TransferEncoding, len(full))
		}
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Range") != "" || resp.Header.Get("ETag") == `"upstream-playlist"` {
			t.Errorf("%s rewritten playlist status=%d headers=%v", method, resp.StatusCode, resp.Header)
		}
		if method == http.MethodGet && !bytes.HasPrefix(body, []byte(prefix)) {
			t.Error("partial request did not receive the rewritten playlist")
		}
		if method == http.MethodHead && len(body) != 0 {
			t.Error("HEAD returned a nonempty body")
		}
	}
}
