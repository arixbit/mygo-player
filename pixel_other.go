//go:build !arm64

package player

import (
	"encoding/binary"
	"math/bits"
)

func swizzleBGRChunk(dst, src []byte, opaque bool) {
	const (
		rbMask64 = uint64(0x00ff00ff00ff00ff)
		gaMask64 = uint64(0xff00ff00ff00ff00)
		rbMask32 = uint32(0x00ff00ff)
		gaMask32 = uint32(0xff00ff00)
	)
	var a64 uint64
	var a32 uint32
	if opaque {
		a64 = 0xff000000ff000000
		a32 = 0xff000000
	}
	i := 0
	for ; i+8 <= len(dst); i += 8 {
		v := binary.LittleEndian.Uint64(src[i:])
		b := (v & 0x000000ff000000ff) << 16
		r := (v & 0x00ff000000ff0000) >> 16
		binary.LittleEndian.PutUint64(dst[i:], b|r|(v&gaMask64)|a64)
	}
	for ; i+4 <= len(dst); i += 4 {
		pixel := binary.LittleEndian.Uint32(src[i:])
		rb := bits.RotateLeft32(pixel&rbMask32, 16)
		binary.LittleEndian.PutUint32(dst[i:], rb|(pixel&gaMask32)|a32)
	}
}
