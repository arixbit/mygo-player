package player

import (
	"encoding/binary"
	"io"
	"os"
	"strings"
	"unicode/utf16"
)

// fontFileInfo describes a validated TrueType/OpenType font file (or face
// inside a .ttc collection) that FreeType 2.13+ can render without Apple's
// private HVF/hvgl driver.
type fontFileInfo struct {
	Family   string
	HasCJK   bool
	HasLatin bool
}

const (
	// Probe glyphs used to confirm a font face covers both Latin and Simplified
	// Chinese (not merely Japanese Kanji like HiraginoKakuGothic.ttc).
	probeLatinRune = uint32('A')

	maxTTCFaces    = 64
	maxSFNTTables  = 128
	maxTableReadSz = 8 << 20 // 8 MiB cap for cmap/name table reads
)

// probeSCRunes includes Simplified Chinese characters ('这', '视', '测', '实', '贝')
// absent from Japanese-only Kanji fonts alongside common CJK characters.
var probeSCRunes = [...]uint32{
	'中', // U+4E2D
	'文', // U+6587
	'这', // U+8FD9
	'视', // U+89C6
	'测', // U+6D4B
	'实', // U+5B9E
	'贝', // U+8D1D
}

// inspectFontFile parses an OpenType / TrueType (.ttf, .otf, .ttc) file header,
// table directories, cmap, and name tables to verify it contains standard glyf
// or CFF/CFF2 outlines (rejecting Apple's proprietary hvgl-only PingFangUI.ttc)
// and covers Latin + Simplified Chinese glyphs.
func inspectFontFile(path string) (fontFileInfo, bool) {
	info, reason := inspectFontFileReason(path)
	return info, reason == ""
}

func inspectFontFileReason(path string) (fontFileInfo, string) {
	f, err := os.Open(path)
	if err != nil {
		return fontFileInfo{}, "unreadable"
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil || st.IsDir() || st.Size() < 12 {
		return fontFileInfo{}, "invalid-file"
	}
	return inspectFontReaderReason(f, st.Size())
}

func inspectFontReader(r io.ReaderAt, fileSize int64) (fontFileInfo, bool) {
	info, reason := inspectFontReaderReason(r, fileSize)
	return info, reason == ""
}

func inspectFontReaderReason(r io.ReaderAt, fileSize int64) (fontFileInfo, string) {
	var hdr [12]byte
	if _, err := r.ReadAt(hdr[:], 0); err != nil {
		return fontFileInfo{}, "read-error"
	}

	var faceOffsets []int64
	tag := string(hdr[0:4])
	switch tag {
	case "ttcf":
		numFaces := binary.BigEndian.Uint32(hdr[8:12])
		if numFaces == 0 || numFaces > maxTTCFaces {
			return fontFileInfo{}, "bad-ttc"
		}
		buf := make([]byte, numFaces*4)
		if _, err := r.ReadAt(buf, 12); err != nil {
			return fontFileInfo{}, "bad-ttc"
		}
		faceOffsets = make([]int64, 0, numFaces)
		for i := range numFaces {
			off := int64(binary.BigEndian.Uint32(buf[i*4 : i*4+4]))
			if off >= 0 && off+12 <= fileSize {
				faceOffsets = append(faceOffsets, off)
			}
		}
	case "\x00\x01\x00\x00", "true", "OTTO":
		faceOffsets = []int64{0}
	default:
		return fontFileInfo{}, "not-sfnt"
	}

	var best fontFileInfo
	bestScore := -1
	sawHVGL := false
	for _, off := range faceOffsets {
		info, score, faceReason := inspectSFNTFace(r, fileSize, off)
		if faceReason == "hvgl" {
			sawHVGL = true
			continue
		}
		if faceReason != "" {
			continue
		}
		if score > bestScore {
			best = info
			bestScore = score
		}
	}
	if bestScore < 0 {
		if sawHVGL {
			return fontFileInfo{}, "hvgl-only"
		}
		return fontFileInfo{}, "no-valid-outlines"
	}
	return best, ""
}

type sfntTable struct {
	offset int64
	length int64
}

func inspectSFNTFace(r io.ReaderAt, fileSize, faceOff int64) (fontFileInfo, int, string) {
	var sfntHdr [12]byte
	if _, err := r.ReadAt(sfntHdr[:], faceOff); err != nil {
		return fontFileInfo{}, 0, "read-error"
	}
	magic := string(sfntHdr[0:4])
	if magic != "\x00\x01\x00\x00" && magic != "true" && magic != "OTTO" {
		return fontFileInfo{}, 0, "not-sfnt"
	}
	numTables := int(binary.BigEndian.Uint16(sfntHdr[4:6]))
	if numTables == 0 || numTables > maxSFNTTables {
		return fontFileInfo{}, 0, "bad-tables"
	}
	dirSize := int64(numTables) * 16
	if faceOff+12+dirSize > fileSize {
		return fontFileInfo{}, 0, "bad-tables"
	}
	dirBuf := make([]byte, dirSize)
	if _, err := r.ReadAt(dirBuf, faceOff+12); err != nil {
		return fontFileInfo{}, 0, "read-error"
	}

	var hasGlyf, hasCFF, hasHVGL bool
	var cmapTbl, nameTbl sfntTable
	for i := range numTables {
		rec := dirBuf[i*16 : i*16+16]
		t := string(rec[0:4])
		off := int64(binary.BigEndian.Uint32(rec[8:12]))
		length := int64(binary.BigEndian.Uint32(rec[12:16]))
		if off < 0 || length < 0 || off+length > fileSize {
			continue
		}
		switch t {
		case "glyf":
			if length > 0 {
				hasGlyf = true
			}
		case "CFF ", "CFF2":
			if length > 0 {
				hasCFF = true
			}
		case "hvgl":
			if length > 0 {
				hasHVGL = true
			}
		case "cmap":
			cmapTbl = sfntTable{offset: off, length: length}
		case "name":
			nameTbl = sfntTable{offset: off, length: length}
		}
	}

	// Reject Apple HVF/hvgl-only fonts (no glyf/CFF outlines) that FreeType 2.13
	// cannot render.
	if !hasGlyf && !hasCFF {
		if hasHVGL {
			return fontFileInfo{}, 0, "hvgl"
		}
		return fontFileInfo{}, 0, "no-outlines"
	}
	if cmapTbl.length < 4 || cmapTbl.length > maxTableReadSz || nameTbl.length < 6 || nameTbl.length > maxTableReadSz {
		return fontFileInfo{}, 0, "missing-tables"
	}

	cmapBuf := make([]byte, cmapTbl.length)
	if _, err := r.ReadAt(cmapBuf, cmapTbl.offset); err != nil {
		return fontFileInfo{}, 0, "read-error"
	}
	hasLatin := cmapHasRune(cmapBuf, probeLatinRune)
	hasCJK := true
	for _, cp := range probeSCRunes {
		if !cmapHasRune(cmapBuf, cp) {
			hasCJK = false
			break
		}
	}
	if !hasLatin && !hasCJK {
		return fontFileInfo{}, 0, "no-glyphs"
	}

	nameBuf := make([]byte, nameTbl.length)
	if _, err := r.ReadAt(nameBuf, nameTbl.offset); err != nil {
		return fontFileInfo{}, 0, "read-error"
	}
	family, subfamily := parseNameFamily(nameBuf)
	if family == "" {
		return fontFileInfo{}, 0, "no-name"
	}

	// Prefer Simplified Chinese Regular/Light faces inside multi-face CJK .ttc
	// collections (e.g. PingFang SC Regular over PingFang HK Ultralight).
	score := 0
	if hasCJK {
		score += 100
	}
	if hasLatin {
		score += 20
	}
	if !strings.HasPrefix(family, ".") {
		score += 10
	}
	upperFam := strings.ToUpper(family)
	if strings.Contains(upperFam, " SC") || strings.HasSuffix(upperFam, "SC") || strings.Contains(upperFam, " GB") || strings.Contains(upperFam, "HANS") {
		score += 15
	}
	upperSub := strings.ToUpper(subfamily)
	if upperSub == "" || strings.Contains(upperSub, "REGULAR") {
		score += 8
	} else if strings.Contains(upperSub, "MEDIUM") || strings.Contains(upperSub, "LIGHT") {
		score += 4
	}
	return fontFileInfo{
		Family:   family,
		HasCJK:   hasCJK,
		HasLatin: hasLatin,
	}, score, ""
}

func cmapHasRune(cmap []byte, cp uint32) bool {
	if len(cmap) < 4 {
		return false
	}
	numSub := int(binary.BigEndian.Uint16(cmap[2:4]))
	if 4+numSub*8 > len(cmap) {
		return false
	}
	for i := range numSub {
		rec := cmap[4+i*8 : 4+i*8+8]
		platID := binary.BigEndian.Uint16(rec[0:2])
		encID := binary.BigEndian.Uint16(rec[2:4])
		// Unicode (platform 0) or Windows Unicode BMP/Full (platform 3, enc 1/10).
		if platID != 0 && !(platID == 3 && (encID == 1 || encID == 10)) {
			continue
		}
		off := int(binary.BigEndian.Uint32(rec[4:8]))
		if off < 0 || off+2 > len(cmap) {
			continue
		}
		format := binary.BigEndian.Uint16(cmap[off : off+2])
		switch format {
		case 4:
			if cmapFormat4HasRune(cmap[off:], cp) {
				return true
			}
		case 12:
			if cmapFormat12HasRune(cmap[off:], cp) {
				return true
			}
		}
	}
	return false
}

func cmapFormat4HasRune(sub []byte, cp uint32) bool {
	if cp > 0xFFFF || len(sub) < 14 {
		return false
	}
	segCountX2 := int(binary.BigEndian.Uint16(sub[6:8]))
	segCount := segCountX2 / 2
	if segCount == 0 {
		return false
	}
	endOff := 14
	startOff := endOff + segCountX2 + 2
	deltaOff := startOff + segCountX2
	rangeOff := deltaOff + segCountX2
	if rangeOff+segCountX2 > len(sub) {
		return false
	}
	c := uint16(cp)
	lo, hi := 0, segCount-1
	for lo <= hi {
		mid := (lo + hi) / 2
		endCode := binary.BigEndian.Uint16(sub[endOff+mid*2 : endOff+mid*2+2])
		if c > endCode {
			lo = mid + 1
			continue
		}
		startCode := binary.BigEndian.Uint16(sub[startOff+mid*2 : startOff+mid*2+2])
		if c < startCode {
			hi = mid - 1
			continue
		}
		idRangeOffset := binary.BigEndian.Uint16(sub[rangeOff+mid*2 : rangeOff+mid*2+2])
		idDelta := binary.BigEndian.Uint16(sub[deltaOff+mid*2 : deltaOff+mid*2+2])
		if idRangeOffset == 0 {
			return uint16(c+idDelta) != 0
		}
		glyphIdxOff := rangeOff + mid*2 + int(idRangeOffset) + int(c-startCode)*2
		if glyphIdxOff < 0 || glyphIdxOff+2 > len(sub) {
			return false
		}
		gid := binary.BigEndian.Uint16(sub[glyphIdxOff : glyphIdxOff+2])
		if gid == 0 {
			return false
		}
		return uint16(gid+idDelta) != 0
	}
	return false
}

func cmapFormat12HasRune(sub []byte, cp uint32) bool {
	if len(sub) < 16 {
		return false
	}
	numGroups := int(binary.BigEndian.Uint32(sub[12:16]))
	if numGroups <= 0 || 16+numGroups*12 > len(sub) {
		return false
	}
	lo, hi := 0, numGroups-1
	for lo <= hi {
		mid := (lo + hi) / 2
		g := sub[16+mid*12 : 16+mid*12+12]
		startChar := binary.BigEndian.Uint32(g[0:4])
		endChar := binary.BigEndian.Uint32(g[4:8])
		if cp < startChar {
			hi = mid - 1
		} else if cp > endChar {
			lo = mid + 1
		} else {
			startGlyph := binary.BigEndian.Uint32(g[8:12])
			return startGlyph+(cp-startChar) != 0
		}
	}
	return false
}

func parseNameFamily(tbl []byte) (family, subfamily string) {
	if len(tbl) < 6 {
		return "", ""
	}
	count := int(binary.BigEndian.Uint16(tbl[2:4]))
	strOff := int(binary.BigEndian.Uint16(tbl[4:6]))
	if 6+count*12 > len(tbl) || strOff > len(tbl) {
		return "", ""
	}

	bestFamScore := -1
	bestSubScore := -1
	for i := range count {
		rec := tbl[6+i*12 : 6+i*12+12]
		platID := binary.BigEndian.Uint16(rec[0:2])
		encID := binary.BigEndian.Uint16(rec[2:4])
		langID := binary.BigEndian.Uint16(rec[4:6])
		nameID := binary.BigEndian.Uint16(rec[6:8])
		length := int(binary.BigEndian.Uint16(rec[8:10]))
		offset := int(binary.BigEndian.Uint16(rec[10:12]))
		// Only read NameID 1 (Font Family) and NameID 2 (Subfamily): FreeType
		// populates face->family_name from NameID 1, NOT NameID 16 (Typographic
		// Family), and libass matches memory fonts against face->family_name.
		if nameID != 1 && nameID != 2 {
			continue
		}
		if strOff+offset+length > len(tbl) || length == 0 {
			continue
		}
		raw := tbl[strOff+offset : strOff+offset+length]
		val, score := decodeNameRecord(platID, encID, langID, raw)
		val = strings.TrimSpace(val)
		if val == "" || score < 0 {
			continue
		}
		switch nameID {
		case 1:
			if !strings.HasPrefix(val, ".") {
				score += 50
			}
			if score > bestFamScore {
				bestFamScore = score
				family = val
			}
		case 2:
			if score > bestSubScore {
				bestSubScore = score
				subfamily = val
			}
		}
	}
	return family, subfamily
}

func decodeNameRecord(platID, encID, langID uint16, raw []byte) (string, int) {
	switch platID {
	case 3: // Windows (UTF-16BE) — FreeType's primary family_name source
		if (encID != 1 && encID != 10) || len(raw)%2 != 0 {
			return "", -1
		}
		u16 := make([]uint16, len(raw)/2)
		for i := range u16 {
			u16[i] = binary.BigEndian.Uint16(raw[i*2 : i*2+2])
		}
		score := 25
		if langID == 0x0409 { // en-US
			score = 40
		}
		return string(utf16.Decode(u16)), score
	case 0: // Unicode (UTF-16BE)
		if len(raw)%2 != 0 {
			return "", -1
		}
		u16 := make([]uint16, len(raw)/2)
		for i := range u16 {
			u16[i] = binary.BigEndian.Uint16(raw[i*2 : i*2+2])
		}
		return string(utf16.Decode(u16)), 15
	case 1: // Macintosh Roman
		if encID != 0 {
			return "", -1
		}
		score := 5
		if langID == 0 { // English
			score = 10
		}
		return string(raw), score
	default:
		return "", -1
	}
}
