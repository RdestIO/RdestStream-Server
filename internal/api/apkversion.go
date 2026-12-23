package api

import (
	"archive/zip"
	"encoding/binary"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

// apkVersionCache remembers the version label and code read from the APK's
// manifest, keyed like fileHashCache by path, size and modtime and trusted
// for hashCacheTTL, so GET /app and the downloads do not reopen the archive
// and the version heals together with the sha256. A manifest that cannot be
// read is remembered as "" / 0 the same way. Safe for concurrent handlers.
type apkVersionCache struct {
	mu     sync.Mutex
	path   string
	size   int64
	mod    time.Time
	name   string
	code   int
	readAt time.Time // zero = nothing remembered

	// Test seams, left nil in production: now overrides time.Now, read
	// overrides apkVersionInfo. Read under mu, so set them before first use.
	now  func() time.Time
	read func(apkPath string) (string, int)
}

// info returns the version label and code of the APK at path; fi is the stat
// the caller already performed.
func (c *apkVersionCache) info(path string, fi os.FileInfo) (string, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	if !c.readAt.IsZero() && c.path == path && c.size == fi.Size() && c.mod.Equal(fi.ModTime()) {
		if age := now().Sub(c.readAt); age >= 0 && age < hashCacheTTL {
			return c.name, c.code
		}
	}
	read := apkVersionInfo
	if c.read != nil {
		read = c.read
	}
	c.name, c.code = read(path)
	c.path, c.size, c.mod, c.readAt = path, fi.Size(), fi.ModTime(), now()
	return c.name, c.code
}

// apkVersionInfo extracts android:versionName and android:versionCode from an
// APK's binary AndroidManifest.xml in a single read. Returns "" / 0 for
// whichever it cannot determine: the download still works, the label then
// comes from APP_VERSION or is missing, and the in-app updater falls back to
// comparing the label. This lets the operator drop the APK without also
// setting APP_VERSION.
func apkVersionInfo(apkPath string) (string, int) {
	zr, err := zip.OpenReader(apkPath)
	if err != nil {
		return "", 0
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != "AndroidManifest.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", 0
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return "", 0
		}
		return parseManifestVersion(data)
	}
	return "", 0
}

const (
	axmlStringPool     = 0x0001
	axmlStartElement   = 0x0102
	axmlAttrTypeStr    = 0x03 // TYPE_STRING
	axmlAttrTypeIntDec = 0x10 // TYPE_INT_DEC
	axmlAttrTypeIntHex = 0x11 // TYPE_INT_HEX
	axmlNoEntry        = 0xFFFFFFFF
)

// parseManifestVersion reads the binary AXML and returns the values of the
// "versionName" and "versionCode" attributes of the <manifest> element.
func parseManifestVersion(d []byte) (name string, code int) {
	defer func() { _ = recover() }() // any malformed offset -> "" / 0 via the zero returns

	if len(d) < 8 {
		return "", 0
	}
	// File header: type(2) headerSize(2) size(4). Chunks follow at offset 8.
	var strs []string
	pos := 8
	for pos+8 <= len(d) {
		typ := binary.LittleEndian.Uint16(d[pos:])
		size := int(binary.LittleEndian.Uint32(d[pos+4:]))
		if size < 8 || pos+size > len(d) {
			break
		}
		chunk := d[pos : pos+size]
		switch typ {
		case axmlStringPool:
			strs = parseStringPool(chunk)
		case axmlStartElement:
			n, c, isManifest := versionFromElement(chunk, strs)
			if !isManifest {
				break
			}
			if code == 0 {
				code = c
			}
			if n != "" {
				return n, code
			}
		}
		pos += size
	}
	return "", code
}

func parseStringPool(c []byte) []string {
	// After the 8-byte chunk header: stringCount(4) styleCount(4) flags(4)
	// stringsStart(4) stylesStart(4), then stringCount offsets.
	if len(c) < 28 {
		return nil
	}
	count := int(binary.LittleEndian.Uint32(c[8:]))
	flags := binary.LittleEndian.Uint32(c[16:])
	stringsStart := int(binary.LittleEndian.Uint32(c[20:]))
	utf8 := flags&(1<<8) != 0

	out := make([]string, 0, count)
	for i := 0; i < count; i++ {
		offPos := 28 + i*4
		if offPos+4 > len(c) {
			break
		}
		off := stringsStart + int(binary.LittleEndian.Uint32(c[offPos:]))
		if off < 0 || off >= len(c) {
			out = append(out, "")
			continue
		}
		out = append(out, decodeAXMLString(c[off:], utf8))
	}
	return out
}

func decodeAXMLString(b []byte, utf8 bool) string {
	if utf8 {
		// Two length fields (char count, byte count), each 1-2 bytes.
		_, n := axmlU8Len(b)
		b = b[n:]
		byteLen, n := axmlU8Len(b)
		b = b[n:]
		if byteLen > len(b) {
			byteLen = len(b)
		}
		return string(b[:byteLen])
	}
	if len(b) < 2 {
		return ""
	}
	l := int(binary.LittleEndian.Uint16(b))
	b = b[2:]
	if l&0x8000 != 0 { // large string: length spans two u16 words
		if len(b) < 2 {
			return ""
		}
		l = ((l & 0x7FFF) << 16) | int(binary.LittleEndian.Uint16(b))
		b = b[2:]
	}
	u := make([]uint16, 0, l)
	for i := 0; i < l && (i*2+1) < len(b); i++ {
		u = append(u, binary.LittleEndian.Uint16(b[i*2:]))
	}
	return string(utf16.Decode(u))
}

// axmlU8Len reads a UTF-8 pool length: 1 byte, or 2 if the high bit is set.
func axmlU8Len(b []byte) (val, n int) {
	if len(b) == 0 {
		return 0, 0
	}
	if b[0]&0x80 == 0 {
		return int(b[0]), 1
	}
	if len(b) < 2 {
		return 0, 1
	}
	return int(b[0]&0x7F)<<8 | int(b[1]), 2
}

// versionFromElement reports the versionName / versionCode carried by a start
// element, and whether that element is <manifest> at all. A missing attribute
// yields "" / 0.
func versionFromElement(c []byte, strs []string) (name string, code int, isManifest bool) {
	// Chunk header(8) lineNumber(4) comment(4) = 16, then attrExt:
	// ns(4)[16] name(4)[20] attrStart(2)[24] attrSize(2)[26] attrCount(2)[28] ...
	if len(c) < 36 {
		return "", 0, false
	}
	nameIdx := int(binary.LittleEndian.Uint32(c[20:]))
	if nameIdx >= len(strs) || strs[nameIdx] != "manifest" {
		return "", 0, false
	}
	attrStart := int(binary.LittleEndian.Uint16(c[24:]))
	attrSize := int(binary.LittleEndian.Uint16(c[26:]))
	attrCount := int(binary.LittleEndian.Uint16(c[28:]))
	if attrSize == 0 {
		attrSize = 20
	}
	base := 16 + attrStart // 16 = chunk header + line + comment
	for i := 0; i < attrCount; i++ {
		a := base + i*attrSize
		if a+attrSize > len(c) {
			break
		}
		nameRef := int(binary.LittleEndian.Uint32(c[a+4:]))
		if nameRef >= len(strs) {
			continue
		}
		switch strs[nameRef] {
		case "versionName":
			name = axmlAttrString(c[a:], strs)
		case "versionCode":
			code = axmlAttrInt(c[a:], strs)
		}
	}
	return name, code, true
}

// axmlAttrString resolves one attribute (20 bytes: ns(4) name(4) rawValue(4)
// then the Res_value size(2) res0(1) dataType(1) data(4)) as a string.
func axmlAttrString(a []byte, strs []string) string {
	rawValue := binary.LittleEndian.Uint32(a[8:])
	if rawValue != axmlNoEntry && int(rawValue) < len(strs) {
		return strs[rawValue]
	}
	if a[15] == axmlAttrTypeStr {
		if data := int(binary.LittleEndian.Uint32(a[16:])); data < len(strs) {
			return strs[data]
		}
	}
	return ""
}

// axmlAttrInt resolves one attribute as an int. versionCode is normally a
// TYPE_INT_DEC; when a build tool wrote it as text, the raw string is parsed
// instead. Returns 0 when it is neither.
func axmlAttrInt(a []byte, strs []string) int {
	switch a[15] {
	case axmlAttrTypeIntDec, axmlAttrTypeIntHex:
		if v := int32(binary.LittleEndian.Uint32(a[16:])); v > 0 {
			return int(v)
		}
	}
	if v, err := strconv.Atoi(strings.TrimSpace(axmlAttrString(a, strs))); err == nil && v > 0 {
		return v
	}
	return 0
}
