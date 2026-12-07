//go:build arm64

package player

//go:noescape
func fillOpaqueAlphaNEON(ptr *byte, n int)

//go:noescape
func swizzleBGR0ToRGBANEON(dst, src *byte, n int)

//go:noescape
func swizzleBGRAToRGBANEON(dst, src *byte, n int)

func fillOpaqueAlphaChunk(pix []byte) {
	if len(pix) < 4 {
		return
	}
	fillOpaqueAlphaNEON(&pix[0], len(pix))
}

func swizzleBGRChunk(dst, src []byte, opaque bool) {
	n := len(dst)
	if n < 4 {
		return
	}
	if opaque {
		swizzleBGR0ToRGBANEON(&dst[0], &src[0], n)
	} else {
		swizzleBGRAToRGBANEON(&dst[0], &src[0], n)
	}
}
