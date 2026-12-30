#include "textflag.h"

// SSE2 is part of baseline amd64. MOVOU also handles unaligned subslices.
TEXT ·fillOpaqueAlphaChunk(SB), NOSPLIT, $0-24
	MOVQ	pix_base+0(FP), AX
	MOVQ	pix_len+8(FP), CX
	PCMPEQL	X4, X4
	PSLLL	$24, X4
	CMPQ	CX, $64
	JB	tail
loop64:
	MOVOU	0(AX), X0
	MOVOU	16(AX), X1
	MOVOU	32(AX), X2
	MOVOU	48(AX), X3
	POR	X4, X0
	POR	X4, X1
	POR	X4, X2
	POR	X4, X3
	MOVOU	X0, 0(AX)
	MOVOU	X1, 16(AX)
	MOVOU	X2, 32(AX)
	MOVOU	X3, 48(AX)
	ADDQ	$64, AX
	SUBQ	$64, CX
	CMPQ	CX, $64
	JAE	loop64
tail:
	CMPQ	CX, $4
	JB	done
	MOVB	$255, 3(AX)
	ADDQ	$4, AX
	SUBQ	$4, CX
	JMP	tail
done:
	RET
