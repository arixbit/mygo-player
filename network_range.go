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
	rangeChunk    = 1 << 20
	rangeDelivery = 32 << 10
	rangeWorkers  = 6
)

// Use the actual response as the first chunk. This preserves fast startup,
// suffix seeks and servers that ignore Range without issuing a separate probe.
func (b *httpsBridge) serveRanges(w http.ResponseWriter, req *http.Request, resp *http.Response, network *mediaNetwork) bool {
	if req.Method != http.MethodGet || resp.ContentLength < 2*rangeChunk ||
		resp.Header.Get("Content-Encoding") != "" || isHLSResponse(resp) ||
		strings.Contains(req.Header.Get("Range"), ",") || !hasStrongETag(resp.Header) {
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
		ready chan int
	}
	offset := start + rangeChunk
	startRead := func(slot *chunk) {
		slot.start = offset
		slot.data = slot.data[:min(int64(rangeChunk), end-offset+1)]
		offset += int64(len(slot.data))
		// One notification per batch plus a failure fits even if the player
		// stops reading. Closing ready also joins this use of the buffer before
		// it is refilled, including response cleanup after the final batch.
		ready := make(chan int, (len(slot.data)+rangeDelivery-1)/rangeDelivery+1)
		slot.ready = ready
		workers.Go(func() {
			defer close(ready)
			if !b.fetchRange(ctx, req, resp, network, slot.start, slot.data, total, ready) {
				ready <- 0
			}
		})
	}
	var window [rangeWorkers]chunk
	for i := range window {
		if offset > end {
			break
		}
		window[i].data = make([]byte, min(int64(rangeChunk), end-offset+1))
		startRead(&window[i])
	}
	for i := 0; ; i = (i + 1) % len(window) {
		slot := &window[i]
		pos := 0
	readChunk:
		for {
			select {
			case upto, open := <-slot.ready:
				if !open {
					break readChunk
				}
				if upto == 0 {
					cancel()
					workers.Wait()
					if pos == 0 && slot.start == start+rangeChunk {
						// No parallel bytes were delivered. Keep the original stream.
						_, _ = io.Copy(w, resp.Body)
					} else {
						b.resumeRange(w, req, resp, network, slot.start+int64(pos), end, total)
					}
					return true
				}
				if pos == 0 && slot.start == start+rangeChunk {
					resp.Body.Close()
				}
				if _, err := w.Write(slot.data[pos:upto]); err != nil {
					return true
				}
				pos = upto
			case <-ctx.Done():
				return true
			}
		}
		if slot.start+int64(len(slot.data)) > end {
			return true
		}
		if offset <= end {
			startRead(slot)
		}
	}
}

// Weak tags and second-resolution timestamps can match different bytes.
// Without one strong validator, keep reading the original response.
func hasStrongETag(h http.Header) bool {
	tags := h.Values("ETag")
	if len(tags) != 1 {
		return false
	}
	tag := tags[0]
	if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	for i := 1; i < len(tag)-1; i++ {
		if tag[i] <= ' ' || tag[i] == '"' || tag[i] == 0x7f {
			return false
		}
	}
	return true
}

func parseRange(value string, start, end, total *int64) bool {
	_, err := fmt.Sscanf(value, "bytes %d-%d/%d", start, end, total)
	return err == nil && *start >= 0 && *end >= *start && *total > *end &&
		value == fmt.Sprintf("bytes %d-%d/%d", *start, *end, *total)
}

func rangeRequest(ctx context.Context, req *http.Request, original *http.Response, start, end int64) *http.Request {
	part := req.Clone(ctx)
	part.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	part.Header.Set("If-Range", original.Header.Get("ETag"))
	return part
}

func validRange(resp, original *http.Response, start, end, total int64) bool {
	if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Content-Encoding") != "" ||
		!hasStrongETag(resp.Header) || resp.Header.Get("ETag") != original.Header.Get("ETag") ||
		resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", start, end, total) ||
		(resp.ContentLength >= 0 && resp.ContentLength != end-start+1) {
		return false
	}
	modified := original.Header.Get("Last-Modified")
	return modified == "" || resp.Header.Get("Last-Modified") == modified
}

func (b *httpsBridge) fetchRange(parent context.Context, req *http.Request, original *http.Response, n *mediaNetwork, start int64, buf []byte, total int64, ready chan<- int) bool {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	end := start + int64(len(buf)) - 1
	pos := 0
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
		for pos < len(buf) {
			next := min(len(buf), pos+rangeDelivery)
			_, err = io.ReadFull(resp.Body, buf[pos:next])
			if err != nil {
				// Discard only the incomplete, unpublished batch. Retrying must
				// never overwrite bytes already published to the consumer.
				break
			}
			start += int64(next - pos)
			pos = next
			select {
			case ready <- pos:
			case <-ctx.Done():
				resp.Body.Close()
				return false
			}
		}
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
