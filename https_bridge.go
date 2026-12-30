package player

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// useHTTPSBridge reports whether this platform routes HTTPS URLs through the
// in-process pure-Go crypto/tls loopback bridge so libmpv stays strictly
// LGPL-2.1-or-later without linking LGPLv3/Apache/nonfree TLS C libraries.
var useHTTPSBridge = runtime.GOOS == "android"

const (
	// Maximum size of an HLS playlist buffered in memory for URI rewriting.
	maxPlaylistBytes = 4 << 20 // 4 MiB
	// Only explicitly opened media and subtitle URLs occupy registry entries.
	maxBridgeEntries = 4096
)

var (
	bridgeCopyBufPool = sync.Pool{
		New: func() any {
			buf := make([]byte, 128*1024)
			return &buf
		},
	}
	hlsURIAttribRe = regexp.MustCompile(`URI="([^"]+)"`)
)

type bridgeEntry struct {
	id           string
	target       string
	headers      map[string]string
	ua, referrer string
	session      context.Context
	multiVariant atomic.Bool
	network      *mediaNetwork
}

// Only registered roots and the HLS references sealed for those roots can be
// fetched. Session changes revoke their URLs and cancel upstream requests.
type httpsBridge struct {
	token, addr string
	server      *http.Server
	transport   *http.Transport
	client      *http.Client
	probeClient *http.Client
	rangeClient *http.Client
	isLoading   func() bool
	childCipher cipher.AEAD

	mu       sync.RWMutex
	closed   bool
	session  context.Context
	cancel   context.CancelFunc
	nextID   uint64
	entries  map[string]*bridgeEntry
	previous map[string]*bridgeEntry // still playable while Open prepares a replacement
}

func newHTTPSBridge(transport *http.Transport) (*httpsBridge, error) {
	var tokBytes [16]byte
	if _, err := rand.Read(tokBytes[:]); err != nil {
		return nil, fmt.Errorf("player: generate https bridge token: %w", err)
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	childCipher, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	if transport == nil {
		transport = &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   15 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          32,
			MaxIdleConnsPerHost:   8,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			// Preserve upstream byte framing so HTTP Range requests and
			// Content-Length match libmpv/FFmpeg expectations exactly.
			DisableCompression: true,
		}
		if err := configureBridgeTLS(transport); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("player: listen https bridge: %w", err)
	}
	session, cancel := context.WithCancel(context.Background())
	b := &httpsBridge{
		token:       hex.EncodeToString(tokBytes[:]),
		addr:        ln.Addr().String(),
		transport:   transport,
		entries:     make(map[string]*bridgeEntry),
		session:     session,
		cancel:      cancel,
		childCipher: childCipher,
	}
	b.client = &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if via[0].Header.Get("Referer") == "" {
				req.Header.Del("Referer") // The source URL can contain signed query parameters.
			}
			for _, prev := range via {
				if !sameOriginHost(prev.URL, req.URL) {
					stripCrossOriginHeaders(req.Header)
					break
				}
			}
			return nil
		},
	}
	// FFmpeg opens the first segment of every HLS variant during probing.
	// Limit read-ahead per HTTP/2 stream until tracks have been selected.
	probeTransport := transport.Clone()
	probeTransport.HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: 256 << 10}
	b.probeClient = &http.Client{Transport: probeTransport, CheckRedirect: b.client.CheckRedirect}
	b.server = &http.Server{
		Handler:           b,
		ReadHeaderTimeout: 15 * time.Second,
	}
	go func() {
		_ = b.server.Serve(ln)
	}()
	return b, nil
}

// ResetSession invalidates all URLs registered by previous Open calls so old
// credentials and HLS segment mappings cannot linger across media switches.
func (b *httpsBridge) ResetSession() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.cancel()
	clear(b.entries)
	b.session, b.cancel = context.WithCancel(context.Background())
}

// beginOpen stages a new registration set without revoking existing URLs.
// Both sets must be readable: mpv may request the new URL before loadfile
// returns. Player.cmdMu serializes this with other opens, resets and Close.
func (b *httpsBridge) beginOpen() func(bool) {
	b.mu.Lock()
	oldSession, oldCancel := b.session, b.cancel
	b.previous = b.entries
	b.entries = make(map[string]*bridgeEntry)
	b.session, b.cancel = context.WithCancel(context.Background())
	b.mu.Unlock()
	return func(accepted bool) {
		b.mu.Lock()
		if accepted {
			oldCancel()
		} else {
			b.cancel()
			b.session, b.cancel, b.entries = oldSession, oldCancel, b.previous
		}
		b.previous = nil
		b.mu.Unlock()
	}
}

// A nil URL denotes an input handled directly by libmpv.
func parseBridgeTarget(target string) (*url.URL, error) {
	if strings.IndexByte(target, 0) >= 0 {
		return nil, errors.New("player: media or subtitle target contains a NUL byte")
	}
	if !isHTTPURL(target) {
		return nil, nil
	}
	u, err := url.Parse(strings.TrimSpace(target))
	if err != nil {
		// url.Error includes the original URL, which may contain credentials.
		return nil, errors.New("player: invalid HTTP media or subtitle URL")
	}
	if u.Hostname() == "" {
		return nil, errors.New("player: missing HTTP media host")
	}
	return u, nil
}

func (b *httpsBridge) Register(target string, headers map[string]string, ua, referrer string) (string, error) {
	return b.register(target, headers, ua, referrer, nil)
}

func (b *httpsBridge) register(target string, headers map[string]string, ua, referrer string, network *mediaNetwork) (string, error) {
	u, err := parseBridgeTarget(target)
	if err != nil {
		return "", err
	}
	if u == nil {
		return target, nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return "", ErrClosed
	}
	for _, existing := range b.entries {
		if existing.network == network && existing.target == target && existing.ua == ua && existing.referrer == referrer && maps.Equal(existing.headers, headers) {
			return b.entryURL(existing.id, u.Path), nil
		}
	}
	if len(b.entries) >= maxBridgeEntries {
		return "", errors.New("player: too many registered media resources in this session")
	}
	if network != nil && b.rangeClient == nil {
		// Use independent TCP connections for servers with per-connection
		// throttling. Keep HTTP/2 and the existing TLS policy for normal reads.
		tr := b.transport.Clone()
		tr.Protocols = new(http.Protocols)
		tr.Protocols.SetHTTP1(true)
		// Clone may inherit h2 in the TLS ALPN list from the initialized transport.
		if tr.TLSClientConfig != nil {
			tr.TLSClientConfig.NextProtos = []string{"http/1.1"}
		}
		tr.MaxConnsPerHost = rangeWorkers
		b.rangeClient = &http.Client{Transport: tr, CheckRedirect: b.client.CheckRedirect}
	}
	b.nextID++
	id := strconv.FormatUint(b.nextID, 36)
	b.entries[id] = &bridgeEntry{id: id, target: target, headers: maps.Clone(headers), ua: ua, referrer: referrer, session: b.session, network: network}
	return b.entryURL(id, u.Path), nil
}

func (b *httpsBridge) entryURL(id, origPath string) string {
	name := path.Base(origPath)
	if name == "." || name == ".." || name == "/" {
		name = "stream"
	}
	return "http://" + b.addr + "/" + b.token + "/" + id + "/" + url.PathEscape(name)
}

func (b *httpsBridge) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.cancel()
	clear(b.entries)
	b.mu.Unlock()
	_ = b.server.Close()
	b.transport.CloseIdleConnections()
	b.probeClient.CloseIdleConnections()
	if b.rangeClient != nil {
		b.rangeClient.CloseIdleConnections()
	}
}

func (b *httpsBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Expected path: /<token>/<id>/<filename>
	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	tok, rest, ok := strings.Cut(trimmed, "/")
	if !ok || subtle.ConstantTimeCompare([]byte(tok), []byte(b.token)) != 1 {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	id, tail, ok := strings.Cut(rest, "/")
	b.mu.RLock()
	entry := b.entries[id]
	if entry == nil {
		entry = b.previous[id]
	}
	b.mu.RUnlock()
	if !ok || entry == nil {
		http.NotFound(w, r)
		return
	}
	client := b.client
	target, inherit := entry.target, true
	sealed, _, child := strings.Cut(tail, "/")
	if child {
		ciphertext, err := base64.RawURLEncoding.DecodeString(sealed)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		payload, err := b.childCipher.Open(nil, nil, ciphertext, []byte(id))
		if err != nil || len(payload) < 2 {
			http.NotFound(w, r)
			return
		}
		inherit = payload[0] == 1
		target = string(payload[1:])
		if entry.multiVariant.Load() && b.isLoading != nil && b.isLoading() {
			client = b.probeClient
		}
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(entry.session, cancel)
	defer stop()
	if entry.session.Err() != nil {
		http.NotFound(w, r)
		return
	}
	upReq, err := http.NewRequestWithContext(ctx, r.Method, target, nil)
	if err != nil {
		http.Error(w, "bad upstream url", http.StatusBadGateway)
		return
	}
	applyEntryHeaders(upReq.Header, entry.headers, entry.ua, entry.referrer)
	if !inherit {
		stripCrossOriginHeaders(upReq.Header)
	}
	for _, h := range []string{"Range", "If-Range", "If-Modified-Since", "If-None-Match", "Accept"} {
		if v := r.Header.Get(h); v != "" {
			upReq.Header.Set(h, v)
		}
	}
	if child && entry.network != nil && client != b.probeClient &&
		b.servePrefetched(w, upReq, entry, segment{target, inherit}) {
		return
	}
	resp, err := entry.network.do(client, upReq)
	if err != nil {
		http.Error(w, "upstream request failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	if (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent) && isHLSResponse(resp) {
		if b.servePlaylist(w, upReq, resp, entry, inherit) {
			return
		}
	}
	if !child && entry.network != nil && b.serveRanges(w, upReq, resp, entry.network) {
		return
	}
	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return
	}
	bufPtr := bridgeCopyBufPool.Get().(*[]byte)
	defer bridgeCopyBufPool.Put(bufPtr)
	_, _ = io.CopyBuffer(w, resp.Body, *bufPtr)
}

// A playlist is a new representation with different byte offsets. A partial
// request (or HEAD) needs the complete upstream playlist to describe it.
func (b *httpsBridge) servePlaylist(w http.ResponseWriter, req *http.Request, original *http.Response, entry *bridgeEntry, inherit bool) bool {
	resp := original
	// FFmpeg commonly sends Range: bytes=0-. A 206 can already contain
	// the entire playlist. Refetch only if we cannot verify its full extent.
	n := original.ContentLength
	partial := original.StatusCode == http.StatusPartialContent &&
		(n <= 0 || original.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-%d/%d", n-1, n))
	if req.Method == http.MethodHead || partial {
		full := req.Clone(req.Context())
		full.Method = http.MethodGet
		for _, h := range []string{"Range", "If-Range", "If-Modified-Since", "If-None-Match"} {
			full.Header.Del(h)
		}
		var err error
		resp, err = entry.network.do(b.client, full)
		if err != nil {
			http.Error(w, "read playlist failed", http.StatusBadGateway)
			return true
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
		}
	}

	// Retain the original bytes for a mislabeled binary response, including
	// compressed bytes consumed by gzip's read-ahead.
	var captured bytes.Buffer
	var body io.Reader = io.TeeReader(io.LimitReader(resp.Body, maxPlaylistBytes+1), &captured)
	if strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip") {
		gz, err := gzip.NewReader(body)
		if err != nil {
			http.Error(w, "invalid gzip response", http.StatusBadGateway)
			return true
		}
		defer gz.Close()
		body = gz
	}
	raw, err := io.ReadAll(io.LimitReader(body, maxPlaylistBytes+1))
	if !looksLikeM3U8(raw) {
		if resp != original {
			return false
		}
		copyResponseHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, io.MultiReader(&captured, resp.Body))
		return true
	}
	if err != nil || len(raw) > maxPlaylistBytes || captured.Len() > maxPlaylistBytes {
		http.Error(w, "could not read complete playlist", http.StatusBadGateway)
		return true
	}
	if bytes.Count(raw, []byte("#EXT-X-STREAM-INF:")) > 1 {
		entry.multiVariant.Store(true)
	}

	// Follow the header policy of the actual redirect chain. Returning to
	// the initial host cannot restore credentials after an off-origin hop.
	for current := resp.Request; current.Response != nil; current = current.Response.Request {
		if !sameOriginHost(current.URL, current.Response.Request.URL) {
			inherit = false
			break
		}
	}
	// FFmpeg can retry a normal EOF on a chunked HLS rendition when HTTP
	// reconnect is enabled. Advertise the rewritten size for GET and HEAD.
	size := b.writeM3U8(nil, raw, resp.Request.URL, entry, inherit)
	if entry.session.Err() != nil || req.Context().Err() != nil {
		return true
	}
	copyResponseHeaders(w.Header(), resp.Header)
	for _, h := range []string{"Content-Encoding", "Content-Range", "ETag", "Last-Modified", "Content-MD5", "Digest"} {
		w.Header().Del(h)
	}
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("Accept-Ranges", "none")
	w.WriteHeader(http.StatusOK)
	if req.Method != http.MethodHead {
		b.writeM3U8(w, raw, resp.Request.URL, entry, inherit)
	}
	return true
}

// With a nil writer, measure the same rewrite without buffering the expanded
// playlist or generating a second set of encrypted child URLs.
func (b *httpsBridge) writeM3U8(w io.Writer, raw []byte, baseURL *url.URL, entry *bridgeEntry, inherit bool) int64 {
	var size int64
	// Index only ordinary, complete media playlists during the size pass.
	index := w == nil && entry.network != nil && isVODPlaylist(raw)
	var previous segment
	resolveAndProxy := func(rawRef string, media bool) string {
		ref := strings.TrimSpace(rawRef)
		if ref == "" {
			return rawRef
		}
		parsed, err := url.Parse(ref)
		if err != nil {
			return rawRef
		}
		abs := baseURL.ResolveReference(parsed)
		scheme := strings.ToLower(abs.Scheme)
		if scheme != "https" && scheme != "http" {
			return rawRef
		}

		// Bind the child to the registered root and its effective credential
		// policy. The URL and signed upstream query never appear as plaintext.
		target := abs.String()
		if index && media {
			current := segment{target, inherit && sameOriginHost(baseURL, abs)}
			entry.network.link(previous, current)
			previous = current
		}
		if w == nil {
			// The sealed path component contains one policy byte, the URL,
			// and fixed GCM overhead. Count it separately from the URL wrapper.
			size += int64(base64.RawURLEncoding.EncodedLen(1 + len(target) + b.childCipher.Overhead()))
			return b.entryURL(entry.id+"/", abs.Path)
		}
		payload := make([]byte, 1, 1+len(target))
		if inherit && sameOriginHost(baseURL, abs) {
			payload[0] = 1
		}
		payload = append(payload, target...)
		sealed := b.childCipher.Seal(nil, nil, payload, []byte(entry.id))
		return b.entryURL(entry.id+"/"+base64.RawURLEncoding.EncodeToString(sealed), abs.Path)
	}

	// Write incrementally because a short relative URI may expand to a long
	// absolute URL. Memory use stays independent of the number of segments.
	var out *bufio.Writer
	if w != nil {
		out = bufio.NewWriter(w)
		defer out.Flush()
	}
	for line := range bytes.Lines(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})) {
		if entry.session.Err() != nil {
			return size
		}
		text := string(line)
		trimmed := strings.TrimSpace(text)
		switch {
		case strings.HasPrefix(trimmed, "#"):
			text = hlsURIAttribRe.ReplaceAllStringFunc(text, func(match string) string {
				return `URI="` + resolveAndProxy(match[len(`URI="`):len(match)-1], false) + `"`
			})
		case trimmed != "":
			text = resolveAndProxy(trimmed, true)
			if line[len(line)-1] == '\n' {
				text += "\n"
			}
		}
		if out != nil {
			if _, err := out.WriteString(text); err != nil {
				return size
			}
		}
		size += int64(len(text))
	}
	return size
}

func applyEntryHeaders(dst http.Header, headers map[string]string, ua, referrer string) {
	var effUA, effRef string
	effUA = ua
	effRef = referrer
	for k, v := range headers {
		ck := cleanHeaderKey(k)
		if ck == "" {
			continue
		}
		cv := stripCRLF(v)
		switch {
		case strings.EqualFold(ck, "user-agent"):
			if effUA == "" {
				effUA = cv
			}
		case strings.EqualFold(ck, "referer") || strings.EqualFold(ck, "referrer"):
			if effRef == "" {
				effRef = cv
			}
		case strings.EqualFold(ck, "host"):
			continue
		default:
			dst.Set(ck, cv)
		}
	}
	if effUA != "" {
		dst.Set("User-Agent", stripCRLF(effUA))
	} else if dst.Get("User-Agent") == "" {
		dst.Set("User-Agent", "libmpv")
	}
	if effRef != "" {
		dst.Set("Referer", stripCRLF(effRef))
	}
}

// A media entry may carry arbitrary application credentials, including custom
// headers. Only representation and explicitly configured client metadata cross
// an origin boundary.
func stripCrossOriginHeaders(headers http.Header) {
	for k := range headers {
		switch http.CanonicalHeaderKey(k) {
		case "Accept", "Accept-Language", "Accept-Encoding", "User-Agent", "Referer", "Range",
			"If-Range", "If-Modified-Since", "If-None-Match", "Cache-Control":
		default:
			headers.Del(k)
		}
	}
}

func copyResponseHeaders(dst, src http.Header) {
	for k, vals := range src {
		if isHopByHopHeader(k) {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func isHopByHopHeader(k string) bool {
	switch strings.ToLower(k) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailer", "transfer-encoding", "upgrade":
		return true
	}
	return false
}

func sameOriginHost(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Hostname(), b.Hostname()) && effectivePort(a) == effectivePort(b)
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func isHLSResponse(resp *http.Response) bool {
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "mpegurl") {
		return true
	}
	if resp.Request != nil && resp.Request.URL != nil {
		p := strings.ToLower(resp.Request.URL.Path)
		if strings.HasSuffix(p, ".m3u8") || strings.HasSuffix(p, ".m3u") {
			return true
		}
	}
	return false
}

func looksLikeM3U8(b []byte) bool {
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF}) // UTF-8 BOM
	b = bytes.TrimSpace(b)
	return bytes.HasPrefix(b, []byte("#EXTM3U"))
}
