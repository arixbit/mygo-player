package player

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"
)

// A mediaNetwork belongs to one Open, never to the bridge's remote subtitles.
type mediaNetwork struct {
	meter  downloadMeter
	ranges sync.Mutex // Only one read-ahead window per media, even during seeks.

	mu         sync.Mutex
	links      map[segment]segmentLink
	indexBytes int
	pending    map[segment]*segmentRead
}

func newMediaNetwork() *mediaNetwork {
	return &mediaNetwork{links: make(map[segment]segmentLink), pending: make(map[segment]*segmentRead)}
}

// Sample on upstream reads, not on writes to the loopback socket. Ten short
// buckets expire during idle time without a ticker or a sampling goroutine.
type downloadMeter struct {
	mu      sync.Mutex
	buckets [10]struct{ tick, bytes int64 }
}

func (m *downloadMeter) add(now time.Time, n int) {
	tick := now.UnixMilli() / 100
	m.mu.Lock()
	defer m.mu.Unlock()
	b := &m.buckets[tick%10]
	if b.tick != tick {
		b.tick, b.bytes = tick, 0
	}
	b.bytes += int64(n)
}

func (m *downloadMeter) speed(now time.Time) int64 {
	tick := now.UnixMilli() / 100
	m.mu.Lock()
	defer m.mu.Unlock()
	var total int64
	for _, b := range m.buckets {
		if tick >= b.tick && tick-b.tick < 10 {
			total += b.bytes
		}
	}
	return total
}

type meteredBody struct {
	io.ReadCloser
	meter *downloadMeter
}

func (b *meteredBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.meter.add(time.Now(), n)
	}
	return n, err
}

// Ordinary bridge traffic keeps its original transport and retry behavior.
func (n *mediaNetwork) do(client *http.Client, req *http.Request) (*http.Response, error) {
	if n == nil || req.Method != http.MethodGet {
		return client.Do(req)
	}
	for attempt := 0; ; attempt++ {
		resp, err := n.readResponse(client, req)
		if err != nil || attempt == 2 || !retryResponse(resp) {
			return resp, err
		}
		resp.Body.Close()
		if err := waitRetry(req.Context(), attempt); err != nil {
			return nil, err
		}
	}
}

func (n *mediaNetwork) readResponse(client *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &meteredBody{resp.Body, &n.meter}
	return resp, nil
}

func retryResponse(resp *http.Response) bool {
	return resp.Header.Get("Retry-After") == "" &&
		(resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable)
}

func waitRetry(ctx context.Context, attempt int) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After((100 * time.Millisecond) << attempt):
		return nil
	}
}
