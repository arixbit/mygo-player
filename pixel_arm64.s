//go:build arm64

#include "textflag.h"

// Shuffle mask for BGRA/BGR0 -> RGBA/RGB0: [2,1,0,3, 6,5,4,7, 10,9,8,11, 14,13,12,15]
DATA bgraToRGBAMask<>+0(SB)/8, $0x0704050603000102
DATA bgraToRGBAMask<>+8(SB)/8, $0x0f0c0d0e0b08090a
GLOBL bgraToRGBAMask<>(SB), RODATA|NOPTR, $16

// func fillOpaqueAlphaNEON(ptr *byte, n int)
// Sets every 4th byte (offset 3, 7, 11, ...) to 0xff for n bytes (n >= 0).
TEXT ·fillOpaqueAlphaNEON(SB), NOSPLIT, $0-16
	MOVD	ptr+0(FP), R0
	MOVD	n+8(FP), R1

	MOVD	$0xff000000ff000000, R2
	VDUP	R2, V31.D2

	CMP	$64, R1
	BLT	loop16

loop64:
	VLD1	(R0), [V0.B16, V1.B16, V2.B16, V3.B16]
	VORR	V31.B16, V0.B16, V0.B16
	VORR	V31.B16, V1.B16, V1.B16
	VORR	V31.B16, V2.B16, V2.B16
	VORR	V31.B16, V3.B16, V3.B16
	VST1.P	[V0.B16, V1.B16, V2.B16, V3.B16], 64(R0)
	SUB	$64, R1
	CMP	$64, R1
	BGE	loop64

loop16:
	CMP	$16, R1
	BLT	tail4
	VLD1	(R0), [V0.B16]
	VORR	V31.B16, V0.B16, V0.B16
	VST1.P	[V0.B16], 16(R0)
	SUB	$16, R1
	B	loop16

tail4:
	MOVD	$0xff, R3
tail4_loop:
	CMP	$4, R1
	BLT	done
	MOVB	R3, 3(R0)
	ADD	$4, R0
	SUB	$4, R1
	B	tail4_loop

done:
	RET

// func swizzleBGR0ToRGBANEON(dst, src *byte, n int)
// Converts [B,G,R,X] -> [R,G,B,0xff] for n bytes (safe when dst == src or dst <= src).
TEXT ·swizzleBGR0ToRGBANEON(SB), NOSPLIT, $0-24
	MOVD	dst+0(FP), R0
	MOVD	src+8(FP), R1
	MOVD	n+16(FP), R2

	MOVD	$bgraToRGBAMask<>(SB), R3
	VLD1	(R3), [V30.B16]
	MOVD	$0xff000000ff000000, R4
	VDUP	R4, V31.D2

	CMP	$64, R2
	BLT	loop16

loop64:
	VLD1.P	64(R1), [V0.B16, V1.B16, V2.B16, V3.B16]
	VTBL	V30.B16, [V0.B16], V4.B16
	VTBL	V30.B16, [V1.B16], V5.B16
	VTBL	V30.B16, [V2.B16], V6.B16
	VTBL	V30.B16, [V3.B16], V7.B16
	VORR	V31.B16, V4.B16, V4.B16
	VORR	V31.B16, V5.B16, V5.B16
	VORR	V31.B16, V6.B16, V6.B16
	VORR	V31.B16, V7.B16, V7.B16
	VST1.P	[V4.B16, V5.B16, V6.B16, V7.B16], 64(R0)
	SUB	$64, R2
	CMP	$64, R2
	BGE	loop64

loop16:
	CMP	$16, R2
	BLT	tail4
	VLD1.P	16(R1), [V0.B16]
	VTBL	V30.B16, [V0.B16], V4.B16
	VORR	V31.B16, V4.B16, V4.B16
	VST1.P	[V4.B16], 16(R0)
	SUB	$16, R2
	B	loop16

tail4:
	MOVD	$0xff, R7
tail4_loop:
	CMP	$4, R2
	BLT	done
	MOVBU	0(R1), R4
	MOVBU	1(R1), R5
	MOVBU	2(R1), R6
	MOVB	R6, 0(R0)
	MOVB	R5, 1(R0)
	MOVB	R4, 2(R0)
	MOVB	R7, 3(R0)
	ADD	$4, R1
	ADD	$4, R0
	SUB	$4, R2
	B	tail4_loop

done:
	RET

// func swizzleBGRAToRGBANEON(dst, src *byte, n int)
// Converts [B,G,R,A] -> [R,G,B,A] for n bytes (safe when dst == src or dst <= src).
TEXT ·swizzleBGRAToRGBANEON(SB), NOSPLIT, $0-24
	MOVD	dst+0(FP), R0
	MOVD	src+8(FP), R1
	MOVD	n+16(FP), R2

	MOVD	$bgraToRGBAMask<>(SB), R3
	VLD1	(R3), [V30.B16]

	CMP	$64, R2
	BLT	loop16

loop64:
	VLD1.P	64(R1), [V0.B16, V1.B16, V2.B16, V3.B16]
	VTBL	V30.B16, [V0.B16], V4.B16
	VTBL	V30.B16, [V1.B16], V5.B16
	VTBL	V30.B16, [V2.B16], V6.B16
	VTBL	V30.B16, [V3.B16], V7.B16
	VST1.P	[V4.B16, V5.B16, V6.B16, V7.B16], 64(R0)
	SUB	$64, R2
	CMP	$64, R2
	BGE	loop64

loop16:
	CMP	$16, R2
	BLT	tail4
	VLD1.P	16(R1), [V0.B16]
	VTBL	V30.B16, [V0.B16], V4.B16
	VST1.P	[V4.B16], 16(R0)
	SUB	$16, R2
	B	loop16

tail4:
	CMP	$4, R2
	BLT	done
	MOVBU	0(R1), R4
	MOVBU	1(R1), R5
	MOVBU	2(R1), R6
	MOVBU	3(R1), R7
	MOVB	R6, 0(R0)
	MOVB	R5, 1(R0)
	MOVB	R4, 2(R0)
	MOVB	R7, 3(R0)
	ADD	$4, R1
	ADD	$4, R0
	SUB	$4, R2
	B	tail4

done:
	RET
