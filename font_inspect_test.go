package player

import (
	"bytes"
	"encoding/binary"
	"os"
	"runtime"
	"testing"
	"unicode/utf16"
)

type synthTable struct {
	tag  string
	data []byte
}

func buildSynthSFNT(magic string, tables []synthTable) []byte {
	var out bytes.Buffer
	out.WriteString(magic)
	_ = binary.Write(&out, binary.BigEndian, uint16(len(tables)))
	_ = binary.Write(&out, binary.BigEndian, uint16(0))
	_ = binary.Write(&out, binary.BigEndian, uint16(0))
	_ = binary.Write(&out, binary.BigEndian, uint16(0))

	dataStart := 12 + len(tables)*16
	curOff := dataStart
	for _, t := range tables {
		out.WriteString(t.tag)
		_ = binary.Write(&out, binary.BigEndian, uint32(0))
		_ = binary.Write(&out, binary.BigEndian, uint32(curOff))
		_ = binary.Write(&out, binary.BigEndian, uint32(len(t.data)))
		curOff += len(t.data)
	}
	for _, t := range tables {
		out.Write(t.data)
	}
	return out.Bytes()
}

func buildSynthTTC(faces [][]byte) []byte {
	var out bytes.Buffer
	out.WriteString("ttcf")
	_ = binary.Write(&out, binary.BigEndian, uint16(2))
	_ = binary.Write(&out, binary.BigEndian, uint16(0))
	_ = binary.Write(&out, binary.BigEndian, uint32(len(faces)))

	baseOff := 12 + len(faces)*4
	offsets := make([]int, len(faces))
	cur := baseOff
	for i, f := range faces {
		offsets[i] = cur
		_ = binary.Write(&out, binary.BigEndian, uint32(cur))
		cur += len(f)
	}
	// Adjust internal table offsets inside each embedded face to file-relative.
	for i, f := range faces {
		cp := append([]byte(nil), f...)
		numTables := int(binary.BigEndian.Uint16(cp[4:6]))
		for j := range numTables {
			pos := 12 + j*16 + 8
			rel := binary.BigEndian.Uint32(cp[pos : pos+4])
			binary.BigEndian.PutUint32(cp[pos:pos+4], rel+uint32(offsets[i]))
		}
		out.Write(cp)
	}
	return out.Bytes()
}

func buildSynthCmapFormat4(ranges [][2]uint16) []byte {
	// Include mandatory 0xFFFF terminator segment.
	segs := append(append([][2]uint16(nil), ranges...), [2]uint16{0xFFFF, 0xFFFF})
	segCount := len(segs)
	segCountX2 := uint16(segCount * 2)

	var sub bytes.Buffer
	_ = binary.Write(&sub, binary.BigEndian, uint16(4)) // format
	_ = binary.Write(&sub, binary.BigEndian, uint16(14+segCount*8+2))
	_ = binary.Write(&sub, binary.BigEndian, uint16(0)) // language
	_ = binary.Write(&sub, binary.BigEndian, segCountX2)
	_ = binary.Write(&sub, binary.BigEndian, uint16(0))
	_ = binary.Write(&sub, binary.BigEndian, uint16(0))
	_ = binary.Write(&sub, binary.BigEndian, uint16(0))
	for _, s := range segs {
		_ = binary.Write(&sub, binary.BigEndian, s[1]) // endCode
	}
	_ = binary.Write(&sub, binary.BigEndian, uint16(0)) // reservedPad
	for _, s := range segs {
		_ = binary.Write(&sub, binary.BigEndian, s[0]) // startCode
	}
	for i, s := range segs {
		if s[0] == 0xFFFF {
			_ = binary.Write(&sub, binary.BigEndian, uint16(1))
		} else {
			// Map startCode to non-zero glyph ID (i+1).
			delta := uint16(i+1) - s[0]
			_ = binary.Write(&sub, binary.BigEndian, delta)
		}
	}
	for range segs {
		_ = binary.Write(&sub, binary.BigEndian, uint16(0)) // idRangeOffset
	}

	var cmap bytes.Buffer
	_ = binary.Write(&cmap, binary.BigEndian, uint16(0)) // version
	_ = binary.Write(&cmap, binary.BigEndian, uint16(1)) // numTables
	_ = binary.Write(&cmap, binary.BigEndian, uint16(3)) // Windows
	_ = binary.Write(&cmap, binary.BigEndian, uint16(1)) // Unicode BMP
	_ = binary.Write(&cmap, binary.BigEndian, uint32(12))
	cmap.Write(sub.Bytes())
	return cmap.Bytes()
}

func buildSynthCmapFormat12(groups [][3]uint32) []byte {
	var sub bytes.Buffer
	_ = binary.Write(&sub, binary.BigEndian, uint16(12))
	_ = binary.Write(&sub, binary.BigEndian, uint16(0))
	_ = binary.Write(&sub, binary.BigEndian, uint32(16+len(groups)*12))
	_ = binary.Write(&sub, binary.BigEndian, uint32(0))
	_ = binary.Write(&sub, binary.BigEndian, uint32(len(groups)))
	for _, g := range groups {
		_ = binary.Write(&sub, binary.BigEndian, g[0])
		_ = binary.Write(&sub, binary.BigEndian, g[1])
		_ = binary.Write(&sub, binary.BigEndian, g[2])
	}

	var cmap bytes.Buffer
	_ = binary.Write(&cmap, binary.BigEndian, uint16(0))
	_ = binary.Write(&cmap, binary.BigEndian, uint16(1))
	_ = binary.Write(&cmap, binary.BigEndian, uint16(3))  // Windows
	_ = binary.Write(&cmap, binary.BigEndian, uint16(10)) // Unicode full
	_ = binary.Write(&cmap, binary.BigEndian, uint32(12))
	cmap.Write(sub.Bytes())
	return cmap.Bytes()
}

func buildSynthName(family, subfamily string) []byte {
	encodeUTF16 := func(s string) []byte {
		u16 := utf16.Encode([]rune(s))
		b := make([]byte, len(u16)*2)
		for i, v := range u16 {
			binary.BigEndian.PutUint16(b[i*2:i*2+2], v)
		}
		return b
	}
	famBytes := encodeUTF16(family)
	subBytes := encodeUTF16(subfamily)
	strOff := 6 + 2*12

	var tbl bytes.Buffer
	_ = binary.Write(&tbl, binary.BigEndian, uint16(0))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(2))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(strOff))

	// NameID 1 (Family)
	_ = binary.Write(&tbl, binary.BigEndian, uint16(3))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(1))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(0x0409))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(1))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(len(famBytes)))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(0))

	// NameID 2 (Subfamily)
	_ = binary.Write(&tbl, binary.BigEndian, uint16(3))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(1))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(0x0409))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(2))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(len(subBytes)))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(len(famBytes)))

	tbl.Write(famBytes)
	tbl.Write(subBytes)
	return tbl.Bytes()
}

func TestInspectFontRejectsHVGLOnly(t *testing.T) {
	// Simulates iOS 18+ PingFangUI.ttc which uses Apple's proprietary hvgl table
	// with no standard glyf or CFF/CFF2 glyph outlines.
	hvglFont := buildSynthSFNT("\x00\x01\x00\x00", []synthTable{
		{"hvgl", []byte{1, 2, 3, 4}},
		{"cmap", buildSynthCmapFormat4([][2]uint16{{'A', 'Z'}, {0x4E00, 0x9FFF}})},
		{"name", buildSynthName("PingFang SC", "Regular")},
	})
	if info, reason := inspectFontReaderReason(bytes.NewReader(hvglFont), int64(len(hvglFont))); reason != "hvgl-only" {
		t.Fatalf("expected hvgl-only rejection, got info=%+v reason=%q", info, reason)
	}
}

func TestInspectFontRejectsJapaneseKanjiOnly(t *testing.T) {
	// Contains 'A', '中' (0x4E2D), and '文' (0x6587), but lacks Simplified Chinese
	// characters such as '这' (0x8FD9), '视' (0x89C6), '测' (0x6D4B), '实' (0x5B9E), '贝' (0x8D1D).
	jpFont := buildSynthSFNT("OTTO", []synthTable{
		{"CFF ", []byte{1, 2, 3, 4}},
		{"cmap", buildSynthCmapFormat4([][2]uint16{{'A', 'Z'}, {0x4E2D, 0x4E2D}, {0x6587, 0x6587}})},
		{"name", buildSynthName("Hiragino Sans W3", "Regular")},
	})
	info, ok := inspectFontReader(bytes.NewReader(jpFont), int64(len(jpFont)))
	if !ok {
		t.Fatal("expected valid CFF font to parse")
	}
	if info.HasCJK {
		t.Fatalf("Japanese-only Kanji font must not pass Simplified Chinese check: %+v", info)
	}
}

func TestInspectFontUsesNameID1NotNameID16(t *testing.T) {
	encodeUTF16 := func(s string) []byte {
		u16 := utf16.Encode([]rune(s))
		b := make([]byte, len(u16)*2)
		for i, v := range u16 {
			binary.BigEndian.PutUint16(b[i*2:i*2+2], v)
		}
		return b
	}
	n1 := encodeUTF16("Hiragino Sans GB W3")
	n16 := encodeUTF16("Hiragino Sans GB")
	strOff := 6 + 2*12
	var tbl bytes.Buffer
	_ = binary.Write(&tbl, binary.BigEndian, uint16(0))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(2))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(strOff))
	// NameID 1
	_ = binary.Write(&tbl, binary.BigEndian, uint16(3))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(1))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(0x0409))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(1))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(len(n1)))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(0))
	// NameID 16 (must be ignored because FreeType/libass match NameID 1)
	_ = binary.Write(&tbl, binary.BigEndian, uint16(3))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(1))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(0x0409))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(16))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(len(n16)))
	_ = binary.Write(&tbl, binary.BigEndian, uint16(len(n1)))
	tbl.Write(n1)
	tbl.Write(n16)

	font := buildSynthSFNT("OTTO", []synthTable{
		{"CFF ", []byte{1, 2, 3, 4}},
		{"cmap", buildSynthCmapFormat4([][2]uint16{{'A', 'Z'}, {0x4E00, 0x9FFF}})},
		{"name", tbl.Bytes()},
	})
	info, ok := inspectFontReader(bytes.NewReader(font), int64(len(font)))
	if !ok || info.Family != "Hiragino Sans GB W3" {
		t.Fatalf("got %+v, %v; want Family=%q (NameID 1)", info, ok, "Hiragino Sans GB W3")
	}
}

func TestInspectFontAcceptsGlyfAndFormat4CJK(t *testing.T) {
	glyfFont := buildSynthSFNT("\x00\x01\x00\x00", []synthTable{
		{"glyf", []byte{0, 1, 2, 3}},
		{"cmap", buildSynthCmapFormat4([][2]uint16{{'A', 'Z'}, {0x4E00, 0x9FFF}})},
		{"name", buildSynthName("Heiti SC", "Regular")},
	})
	info, ok := inspectFontReader(bytes.NewReader(glyfFont), int64(len(glyfFont)))
	if !ok {
		t.Fatal("expected valid glyf CJK font to be accepted")
	}
	if info.Family != "Heiti SC" || !info.HasCJK || !info.HasLatin {
		t.Fatalf("unexpected font info: %+v", info)
	}
}

func TestInspectFontTTCPrefersValidSCRegularOverHVGLAndHK(t *testing.T) {
	faceHVGL := buildSynthSFNT("\x00\x01\x00\x00", []synthTable{
		{"hvgl", []byte{1, 2, 3, 4}},
		{"cmap", buildSynthCmapFormat12([][3]uint32{{'A', 'Z', 1}, {0x4E00, 0x9FFF, 100}})},
		{"name", buildSynthName(".PingFang SC", "Regular")},
	})
	faceHK := buildSynthSFNT("OTTO", []synthTable{
		{"CFF ", []byte{1, 2, 3, 4}},
		{"cmap", buildSynthCmapFormat12([][3]uint32{{'A', 'Z', 1}, {0x4E00, 0x9FFF, 100}})},
		{"name", buildSynthName("PingFang HK", "Ultralight")},
	})
	faceSC := buildSynthSFNT("OTTO", []synthTable{
		{"CFF ", []byte{1, 2, 3, 4}},
		{"cmap", buildSynthCmapFormat12([][3]uint32{{'A', 'Z', 1}, {0x4E00, 0x9FFF, 100}})},
		{"name", buildSynthName("PingFang SC", "Regular")},
	})
	ttc := buildSynthTTC([][]byte{faceHVGL, faceHK, faceSC})
	info, ok := inspectFontReader(bytes.NewReader(ttc), int64(len(ttc)))
	if !ok {
		t.Fatal("expected valid TTC collection to be accepted")
	}
	if info.Family != "PingFang SC" || !info.HasCJK || !info.HasLatin {
		t.Fatalf("got %+v, want Family=%q HasCJK=true HasLatin=true", info, "PingFang SC")
	}
}

func TestInspectFontLatinOnly(t *testing.T) {
	latin := buildSynthSFNT("\x00\x01\x00\x00", []synthTable{
		{"glyf", []byte{1, 2, 3, 4}},
		{"cmap", buildSynthCmapFormat4([][2]uint16{{'A', 'Z'}})},
		{"name", buildSynthName("Roboto", "Regular")},
	})
	info, ok := inspectFontReader(bytes.NewReader(latin), int64(len(latin)))
	if !ok {
		t.Fatal("expected valid Latin font to parse")
	}
	if !info.HasLatin || info.HasCJK || info.Family != "Roboto" {
		t.Fatalf("unexpected Latin-only info: %+v", info)
	}
}

func TestInspectRealDarwinSystemFonts(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("darwin system fonts check")
	}
	if jp := "/System/Library/Fonts/ヒラギノ角ゴシック W3.ttc"; func() bool { _, err := os.Stat(jp); return err == nil }() {
		info, ok := inspectFontFile(jp)
		if !ok || info.HasCJK {
			t.Fatalf("Japanese-only %q must have HasCJK=false, got %+v, ok=%v", jp, info, ok)
		}
	}
	wantByPath := map[string]string{
		"/System/Library/Fonts/STHeiti Light.ttc":    "Heiti SC",
		"/System/Library/Fonts/Hiragino Sans GB.ttc": "Hiragino Sans GB W3",
	}
	checked := 0
	for p, wantFam := range wantByPath {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		checked++
		info, ok := inspectFontFile(p)
		if !ok || !info.HasCJK || !info.HasLatin || info.Family != wantFam {
			t.Fatalf("inspectFontFile(%q) = %+v, %v; want valid SC+Latin Family=%q", p, info, ok, wantFam)
		}
		t.Logf("verified system SC font %s -> family=%q", p, info.Family)
	}
	if checked == 0 {
		t.Skip("no standard macOS CJK .ttc found")
	}
}
