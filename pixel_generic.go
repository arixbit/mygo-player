//go:build !arm64 && !amd64

package player

import "encoding/binary"

func fillOpaqueAlphaChunk(pix []byte) {
	const alphaMask64 = uint64(0xff000000ff000000)
	for len(pix) >= 32 {
		v0 := binary.LittleEndian.Uint64(pix[0:]) | alphaMask64
		v1 := binary.LittleEndian.Uint64(pix[8:]) | alphaMask64
		v2 := binary.LittleEndian.Uint64(pix[16:]) | alphaMask64
		v3 := binary.LittleEndian.Uint64(pix[24:]) | alphaMask64
		binary.LittleEndian.PutUint64(pix[0:], v0)
		binary.LittleEndian.PutUint64(pix[8:], v1)
		binary.LittleEndian.PutUint64(pix[16:], v2)
		binary.LittleEndian.PutUint64(pix[24:], v3)
		pix = pix[32:]
	}
	for i := 3; i < len(pix); i += 4 {
		pix[i] = 0xff
	}
}
