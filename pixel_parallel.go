package player

import (
	"runtime"
	"sync"
)

const parallelPixelMinBytes = 256 * 1024

func pixelWorkers(totalBytes int) int {
	if totalBytes < parallelPixelMinBytes {
		return 1
	}
	n := runtime.GOMAXPROCS(0)
	if n <= 1 {
		return 1
	}
	// Cap workers to avoid oversubscribing small buffers; at least 256 KiB per worker.
	if maxBySize := totalBytes / parallelPixelMinBytes; n > maxBySize {
		n = maxBySize
	}
	if n > 12 {
		n = 12
	}
	return n
}

func fillOpaqueAlphaParallel(pix []byte) {
	n := len(pix)
	if n < 4 {
		return
	}
	workers := pixelWorkers(n)
	if workers <= 1 {
		fillOpaqueAlphaChunk(pix)
		return
	}
	chunk := ((n / workers) &^ 63)
	if chunk < 64 {
		fillOpaqueAlphaChunk(pix)
		return
	}
	var wg sync.WaitGroup
	wg.Add(workers - 1)
	for w := range workers - 1 {
		start := w * chunk
		end := start + chunk
		go func(s []byte) {
			fillOpaqueAlphaChunk(s)
			wg.Done()
		}(pix[start:end])
	}
	fillOpaqueAlphaChunk(pix[(workers-1)*chunk:])
	wg.Wait()
}

// swizzleBGRContiguous converts contiguous BGR0/BGRA bytes into RGBA in parallel.
// Safe for both dst == src (in-place) and non-overlapping dst != src.
func swizzleBGRContiguous(dst, src []byte, opaque bool) {
	n := len(dst)
	if n < 4 {
		return
	}
	workers := pixelWorkers(n)
	if workers <= 1 {
		swizzleBGRChunk(dst, src, opaque)
		return
	}
	chunk := (n / workers) &^ 63
	if chunk < 64 {
		swizzleBGRChunk(dst, src, opaque)
		return
	}
	var wg sync.WaitGroup
	wg.Add(workers - 1)
	for w := range workers - 1 {
		start := w * chunk
		end := start + chunk
		go func(d, s []byte) {
			swizzleBGRChunk(d, s, opaque)
			wg.Done()
		}(dst[start:end], src[start:end])
	}
	tailStart := (workers - 1) * chunk
	swizzleBGRChunk(dst[tailStart:], src[tailStart:], opaque)
	wg.Wait()
}

// copyBytesParallel copies src into dst using multiple workers for large buffers.
// Caller must ensure dst and src do not overlap.
func copyBytesParallel(dst, src []byte) {
	n := len(dst)
	if n == 0 {
		return
	}
	workers := pixelWorkers(n)
	if workers <= 1 {
		copy(dst, src)
		return
	}
	chunk := (n / workers) &^ 63
	if chunk < 64 {
		copy(dst, src)
		return
	}
	var wg sync.WaitGroup
	wg.Add(workers - 1)
	for w := range workers - 1 {
		start := w * chunk
		end := start + chunk
		go func(d, s []byte) {
			copy(d, s)
			wg.Done()
		}(dst[start:end], src[start:end])
	}
	tailStart := (workers - 1) * chunk
	copy(dst[tailStart:], src[tailStart:])
	wg.Wait()
}

// swizzleRowsNonOverlapping converts strided rows from read-only src into
// tightly packed dst in parallel. Caller must ensure dst and src do not overlap.
func swizzleRowsNonOverlapping(dst, src []byte, h, rowBytes, stride int, bgr, opaque bool) {
	if !bgr && stride == rowBytes {
		copyBytesParallel(dst, src[:len(dst)])
		if opaque {
			fillOpaqueAlphaParallel(dst)
		}
		return
	}
	if bgr && stride == rowBytes {
		swizzleBGRContiguous(dst, src[:len(dst)], opaque)
		return
	}
	total := h * rowBytes
	workers := pixelWorkers(total)
	if workers <= 1 || h < workers {
		for y := range h {
			s := src[y*stride : y*stride+rowBytes]
			d := dst[y*rowBytes : (y+1)*rowBytes]
			if bgr {
				swizzleBGRChunk(d, s, opaque)
			} else {
				copy(d, s)
				if opaque {
					fillOpaqueAlphaChunk(d)
				}
			}
		}
		return
	}
	rowsPerWorker := h / workers
	var wg sync.WaitGroup
	wg.Add(workers - 1)
	runRange := func(y0, y1 int) {
		for y := y0; y < y1; y++ {
			s := src[y*stride : y*stride+rowBytes]
			d := dst[y*rowBytes : (y+1)*rowBytes]
			if bgr {
				swizzleBGRChunk(d, s, opaque)
			} else {
				copy(d, s)
				if opaque {
					fillOpaqueAlphaChunk(d)
				}
			}
		}
	}
	for w := range workers - 1 {
		y0 := w * rowsPerWorker
		y1 := y0 + rowsPerWorker
		go func(a, b int) {
			runRange(a, b)
			wg.Done()
		}(y0, y1)
	}
	runRange((workers-1)*rowsPerWorker, h)
	wg.Wait()
}
