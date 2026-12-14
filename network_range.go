package player

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	rangeChunk   = 1 << 20
	rangeWorkers = 6
)

// Use the actual response as the first chunk. This preserves fast startup,
// suffix seeks and servers that ignore Range without issuing a separate probe.
func (b *httpsBridge) serveRanges(w http.ResponseWriter, req *http.Request, resp *http.Response, network *mediaNetwork) bool {
	if req.Method != http.MethodGet || resp.ContentLength < 2*rangeChunk ||
		resp.Header.Get("Content-Encoding") != "" || isHLSResponse(resp) ||
		strings.Contains(req.Header.Get("Range"), ",") {
		return false
	}
	start, end, total := int64(0), resp.ContentLength-1, resp.ContentLength
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if !parseRange(resp.Header.Get("Content-Range"), &start, &end, &total) ||
			end-start+1 != resp.ContentLength {
			return false
		}
	case http.StatusOK:
		if req.Header.Get("Range") != "" || !strings.EqualFold(resp.Header.Get("Accept-Ranges"), "bytes") {
			return false
		}
	default:
		return false
	}
	if !network.ranges.TryLock() {
		return false
	}
	defer network.ranges.Unlock()

	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	if _, err := io.CopyN(w, resp.Body, rangeChunk); err != nil {
		return true
	}

	ctx, cancel := context.WithCancel(req.Context())
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	// Refill the same bounded buffers as the player consumes them. The
	// producer never waits for the consumer when a seek cancels the request.
	type chunk struct {
		start int64
		data  []byte
		done  chan bool
	}
	offset := start + rangeChunk
	startRead := func(slot *chunk) {
		slot.start = offset
		slot.data = slot.data[:min(int64(rangeChunk), end-offset+1)]
		offset += int64(len(slot.data))
		workers.Go(func() {
			slot.done <- b.fetchRange(ctx, req, resp, network, slot.start, slot.data, total)
		})
	}
	var window [rangeWorkers]chunk
	for i := range window {
		if offset > end {
			break
		}
		window[i] = chunk{data: make([]byte, min(int64(rangeChunk), end-offset+1)), done: make(chan bool, 1)}
		startRead(&window[i])
	}
	for i := 0; ; i = (i + 1) % len(window) {
		slot := &window[i]
		var ok bool
		select {
		case ok = <-slot.done:
		case <-ctx.Done():
			return true
		}
		if !ok {
			cancel()
			if slot.start == start+rangeChunk {
				// The server refused parallel reads. Keep the original stream.
				_, _ = io.Copy(w, resp.Body)
			} else {
				b.resumeRange(w, req, resp, network, slot.start, end, total)
			}
			return true
		}
		if slot.start == start+rangeChunk {
			resp.Body.Close()
		}
		if _, err := w.Write(slot.data); err != nil {
			return true
		}
		if slot.start+int64(len(slot.data)) > end {
			return true
		}
		if offset <= end {
			startRead(slot)
		}
	}
}

func parseRange(value string, start, end, total *int64) bool {
	_, err := fmt.Sscanf(value, "bytes %d-%d/%d", start, end, total)
	return err == nil && *start >= 0 && *end >= *start && *total > *end &&
		value == fmt.Sprintf("bytes %d-%d/%d", *start, *end, *total)
}

func rangeRequest(ctx context.Context, req *http.Request, original *http.Response, start, end int64) *http.Request {
	part := req.Clone(ctx)
	part.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	if etag := original.Header.Get("ETag"); strings.HasPrefix(etag, "\"") {
		part.Header.Set("If-Range", etag)
	} else if modified := original.Header.Get("Last-Modified"); modified != "" {
		part.Header.Set("If-Range", modified)
	}
	return part
}

func validRange(resp, original *http.Response, start, end, total int64) bool {
	if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Content-Encoding") != "" ||
		resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", start, end, total) ||
		(resp.ContentLength >= 0 && resp.ContentLength != end-start+1) {
		return false
	}
	for _, key := range []string{"ETag", "Last-Modified"} {
		if v := original.Header.Get(key); v != "" && resp.Header.Get(key) != v {
			return false
		}
	}
	return true
}

func (b *httpsBridge) fetchRange(parent context.Context, req *http.Request, original *http.Response, n *mediaNetwork, start int64, buf []byte, total int64) bool {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	end := start + int64(len(buf)) - 1
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 && waitRetry(ctx, attempt-1) != nil {
			return false
		}
		resp, err := n.readResponse(b.rangeClient, rangeRequest(ctx, req, original, start, end))
		if err != nil {
			continue
		}
		if !validRange(resp, original, start, end, total) {
			resp.Body.Close()
			if retryResponse(resp) {
				continue
			}
			return false
		}
		_, err = io.ReadFull(resp.Body, buf)
		resp.Body.Close()
		if err == nil {
			return true
		}
	}
	return false
}

// After the original stream has been released, only append a verified
// continuation. A changed representation must never be spliced into the file.
func (b *httpsBridge) resumeRange(w http.ResponseWriter, req *http.Request, original *http.Response, n *mediaNetwork, start, end, total int64) {
	resp, err := n.do(b.client, rangeRequest(req.Context(), req, original, start, end))
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if validRange(resp, original, start, end, total) {
		_, _ = io.CopyN(w, resp.Body, end-start+1)
	}
}
