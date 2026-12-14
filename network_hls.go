package player

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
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

type segmentRead struct {
	done    chan struct{}
	expires time.Time
	header  http.Header
	data    []byte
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
	if prev.url == "" || prev == next {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	// Preserve the bridge's bounded memory even with very long signed URLs
	// and independently loaded audio/video playlists.
	size := len(prev.url) + len(next.url)
	if _, ok := n.next[prev]; ok || len(n.next) >= 8192 || n.indexBytes+size > maxPlaylistBytes {
		return
	}
	n.next[prev] = next
	n.indexBytes += size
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
	n.mu.Unlock()
	if read != nil {
		select {
		case <-req.Context().Done():
			return true
		case <-read.done:
		}
	}

	n.mu.Lock()
	if n.pending[key] == read {
		delete(n.pending, key)
	}
	for k, r := range n.pending {
		select {
		case <-r.done:
			if r.data == nil || time.Now().After(r.expires) {
				delete(n.pending, k)
			}
		default:
		}
	}
	next := key
	for range segmentAhead {
		next = n.next[next]
		if next.url == "" || next == key || len(n.pending) >= segmentAhead {
			break
		}
		if n.pending[next] != nil {
			continue
		}
		r := &segmentRead{done: make(chan struct{})}
		n.pending[next] = r
		go b.fetchSegment(entry, next, r)
	}
	n.mu.Unlock()

	if read == nil || read.data == nil || time.Now().After(read.expires) {
		return false
	}
	copyResponseHeaders(w.Header(), read.header)
	w.Header().Set("Content-Length", strconv.Itoa(len(read.data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(read.data)
	return true
}

// A speculative read belongs to the media session rather than the triggering
// GET. Switching media or closing the bridge cancels it even after that GET ends.
func (b *httpsBridge) fetchSegment(entry *bridgeEntry, target segment, r *segmentRead) {
	defer close(r.done)
	ctx, cancel := context.WithTimeout(entry.session, 30*time.Second)
	defer cancel()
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
	data, err := io.ReadAll(io.LimitReader(resp.Body, segmentLimit+1))
	if err != nil || len(data) == 0 || len(data) > segmentLimit || looksLikeM3U8(data) {
		return
	}
	r.header = resp.Header
	r.data = data
	r.expires = time.Now().Add(30 * time.Second)
}
