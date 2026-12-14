package player

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

const (
	segmentAhead = 2
	segmentLimit = 8 << 20
)

// Include the redirect chain's credential policy in both the playlist index
// and the cache key. An identical URL can be reached with different headers.
type segment struct {
	url     string
	inherit bool
}

// Keep separate audio and video playlists from evicting each other's reads.
type segmentLink struct {
	first, next segment
}

type segmentRead struct {
	cancel context.CancelFunc
	ready  chan struct{} // first usable bytes, or the read failed

	mu      sync.Mutex
	expires time.Time
	header  http.Header
	data    []byte
	stream  *io.PipeWriter
}

func isVODPlaylist(raw []byte) bool {
	if !bytes.Contains(raw, []byte("#EXT-X-ENDLIST")) {
		return false
	}
	end := false
	for line := range bytes.Lines(raw) {
		line = bytes.TrimSpace(line)
		switch {
		case bytes.Equal(line, []byte("#EXT-X-ENDLIST")):
			end = true
		case bytes.HasPrefix(line, []byte("#EXT-X-STREAM-INF:")),
			bytes.HasPrefix(line, []byte("#EXT-X-BYTERANGE:")),
			bytes.HasPrefix(line, []byte("#EXT-X-I-FRAMES-ONLY")):
			return false
		}
	}
	return end
}

func (n *mediaNetwork) link(prev, next segment) {
	if prev == next {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	// Preserve the bridge's bounded memory even with very long signed URLs
	// and independently loaded audio/video playlists.
	link, linked := n.links[prev]
	if _, ok := n.links[next]; !ok {
		if len(n.links) >= 8192 || n.indexBytes+len(next.url) > maxPlaylistBytes {
			return
		}
		first := link.first
		if !linked {
			first = next
		}
		n.links[next] = segmentLink{first: first}
		n.indexBytes += len(next.url)
	}
	if linked && link.next.url == "" {
		link.next = next
		n.links[prev] = link
	}
}

func (b *httpsBridge) servePrefetched(w http.ResponseWriter, req *http.Request, entry *bridgeEntry, key segment) bool {
	if req.Method != http.MethodGet {
		return false
	}
	if r := req.Header.Get("Range"); r != "" && r != "bytes=0-" {
		return false
	}
	for _, h := range []string{"If-Range", "If-Modified-Since", "If-None-Match"} {
		if req.Header.Get(h) != "" {
			return false
		}
	}
	n := entry.network
	n.mu.Lock()
	read := n.pending[key]
	delete(n.pending, key)
	if link, ok := n.links[key]; ok {
		var ahead [segmentAhead]segment
		next := link.next
		for i := range ahead {
			if next.url == "" || next == key {
				break
			}
			ahead[i] = next
			next = n.links[next].next
		}
		for k, r := range n.pending {
			stale := n.links[k].first == link.first && !slices.Contains(ahead[:], k)
			if stale || r.expired() {
				delete(n.pending, k)
				r.cancel()
			}
		}
		for _, target := range ahead {
			if target.url == "" || len(n.pending) >= segmentAhead {
				break
			}
			if n.pending[target] != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(entry.session, 30*time.Second)
			r := &segmentRead{ready: make(chan struct{}), cancel: cancel}
			n.pending[target] = r
			go b.fetchSegment(ctx, entry, target, r)
		}
	}
	n.mu.Unlock()
	return read != nil && read.serve(w, req)
}

func (r *segmentRead) expired() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.expires.IsZero() && time.Now().After(r.expires)
}

func (r *segmentRead) serve(w http.ResponseWriter, req *http.Request) bool {
	defer r.cancel()
	select {
	case <-req.Context().Done():
		return true
	case <-r.ready:
	}
	r.mu.Lock()
	data := r.data
	if len(data) == 0 || !r.expires.IsZero() && time.Now().After(r.expires) {
		r.mu.Unlock()
		return false
	}
	// Attach before releasing the prefix. The producer sends all later bytes
	// through the pipe, with backpressure from the player.
	var tail *io.PipeReader
	if r.expires.IsZero() {
		tail, r.stream = io.Pipe()
		defer tail.Close()
		// Once claimed, this read also belongs to the player's request.
		stop := context.AfterFunc(req.Context(), r.cancel)
		defer stop()
	}
	r.data = nil
	r.mu.Unlock()
	copyResponseHeaders(w.Header(), r.header)
	if tail == nil {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	}
	if _, err := w.Write(data); err == nil && tail != nil {
		_ = http.NewResponseController(w).Flush()
		if _, err := io.Copy(w, tail); err != nil && req.Context().Err() == nil {
			// A truncated chunked stream must not look like a successful EOF.
			panic(http.ErrAbortHandler)
		}
	}
	return true
}

// A speculative read belongs to the media session rather than the triggering
// GET. Switching media or closing the bridge cancels it even after that GET ends.
func (b *httpsBridge) fetchSegment(ctx context.Context, entry *bridgeEntry, target segment, r *segmentRead) {
	defer r.cancel()
	var err error
	defer func() { r.finish(err) }()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.url, nil)
	if err != nil {
		return
	}
	applyEntryHeaders(req.Header, entry.headers, entry.ua, entry.referrer)
	if !target.inherit {
		stripCrossOriginHeaders(req.Header)
	}
	resp, err := entry.network.do(b.client, req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > segmentLimit ||
		resp.Header.Get("Content-Encoding") != "" || isHLSResponse(resp) {
		return
	}
	r.header = resp.Header
	buf := bridgeCopyBufPool.Get().(*[]byte)
	defer bridgeCopyBufPool.Put(buf)
	_, err = io.CopyBuffer(r, resp.Body, *buf)
}

func (r *segmentRead) finish(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stream != nil {
		r.stream.CloseWithError(err)
		return
	}
	if err != nil || len(r.data) == 0 {
		r.data = nil
		r.expires = time.Now()
	} else {
		r.expires = time.Now().Add(30 * time.Second)
	}
	select {
	case <-r.ready:
	default:
		close(r.ready)
	}
}

func (r *segmentRead) Write(p []byte) (int, error) {
	r.mu.Lock()
	if dst := r.stream; dst != nil {
		r.mu.Unlock()
		return dst.Write(p)
	}
	defer r.mu.Unlock()
	if len(r.data)+len(p) > segmentLimit {
		return 0, io.ErrShortWrite
	}
	r.data = append(r.data, p...)
	select {
	case <-r.ready:
	default:
		// Don't expose a nested playlist even when its marker spans reads.
		if looksLikeM3U8(r.data) {
			return 0, io.ErrShortWrite
		}
		prefix := bytes.TrimSpace(bytes.TrimPrefix(r.data, []byte{0xef, 0xbb, 0xbf}))
		if !bytes.HasPrefix([]byte("#EXTM3U"), prefix) && !bytes.HasPrefix([]byte{0xef, 0xbb, 0xbf}, r.data) {
			close(r.ready)
		}
	}
	return len(p), nil
}
