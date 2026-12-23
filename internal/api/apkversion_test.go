package api

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// --- minimal binary AndroidManifest.xml fixture -----------------------------
//
// Crafting one is cheap (a UTF-8 string pool plus a single start element) and
// it exercises the real parser end to end, which a mock of the byte walk
// could not.

type fixtureAttr struct {
	name  string
	value string // string value: becomes rawValue + TYPE_STRING data
	typ   byte   // used when value == ""
	data  uint32 // used when value == ""
}

func strAttr(name, value string) fixtureAttr {
	return fixtureAttr{name: name, value: value}
}

func intAttr(name string, typ byte, data uint32) fixtureAttr {
	return fixtureAttr{name: name, typ: typ, data: data}
}

// rawStrAttr stores the value in the string pool but tags it TYPE_STRING, the
// shape some older build tools emit for versionCode.
func rawStrAttr(name, value string) fixtureAttr {
	return fixtureAttr{name: name, value: value}
}

func buildAXML(elem string, attrs []fixtureAttr) []byte {
	var pool []string
	idx := map[string]uint32{}
	add := func(s string) uint32 {
		if i, ok := idx[s]; ok {
			return i
		}
		i := uint32(len(pool))
		idx[s] = i
		pool = append(pool, s)
		return i
	}
	elemIdx := add(elem)
	type resolved struct {
		nameIdx  uint32
		rawValue uint32
		typ      byte
		data     uint32
	}
	res := make([]resolved, 0, len(attrs))
	for _, a := range attrs {
		r := resolved{nameIdx: add(a.name), rawValue: axmlNoEntry, typ: a.typ, data: a.data}
		if a.value != "" {
			v := add(a.value)
			r.rawValue, r.typ, r.data = v, axmlAttrTypeStr, v
		}
		res = append(res, r)
	}

	// String pool chunk: header(28) + offsets(4n) + UTF-8 string data.
	var data []byte
	offsets := make([]uint32, len(pool))
	for i, s := range pool {
		offsets[i] = uint32(len(data))
		data = append(data, byte(len(s)), byte(len(s))) // char count, byte count
		data = append(data, s...)
		data = append(data, 0)
	}
	for len(data)%4 != 0 {
		data = append(data, 0)
	}
	stringsStart := 28 + 4*len(pool)
	pc := make([]byte, stringsStart)
	binary.LittleEndian.PutUint16(pc[0:], axmlStringPool)
	binary.LittleEndian.PutUint16(pc[2:], 28)
	binary.LittleEndian.PutUint32(pc[4:], uint32(stringsStart+len(data)))
	binary.LittleEndian.PutUint32(pc[8:], uint32(len(pool)))
	binary.LittleEndian.PutUint32(pc[12:], 0)    // styleCount
	binary.LittleEndian.PutUint32(pc[16:], 1<<8) // UTF8_FLAG
	binary.LittleEndian.PutUint32(pc[20:], uint32(stringsStart))
	binary.LittleEndian.PutUint32(pc[24:], 0) // stylesStart
	for i, off := range offsets {
		binary.LittleEndian.PutUint32(pc[28+4*i:], off)
	}
	pc = append(pc, data...)

	// Start element chunk: node header(16) + attrExt(20) + 20 bytes per attr.
	ec := make([]byte, 36+20*len(res))
	binary.LittleEndian.PutUint16(ec[0:], axmlStartElement)
	binary.LittleEndian.PutUint16(ec[2:], 16)
	binary.LittleEndian.PutUint32(ec[4:], uint32(len(ec)))
	binary.LittleEndian.PutUint32(ec[8:], 1)            // lineNumber
	binary.LittleEndian.PutUint32(ec[12:], axmlNoEntry) // comment
	binary.LittleEndian.PutUint32(ec[16:], axmlNoEntry) // ns
	binary.LittleEndian.PutUint32(ec[20:], elemIdx)
	binary.LittleEndian.PutUint16(ec[24:], 20) // attrStart, from the attrExt start
	binary.LittleEndian.PutUint16(ec[26:], 20) // attrSize
	binary.LittleEndian.PutUint16(ec[28:], uint16(len(res)))
	for i, r := range res {
		a := 36 + 20*i
		binary.LittleEndian.PutUint32(ec[a:], axmlNoEntry) // ns
		binary.LittleEndian.PutUint32(ec[a+4:], r.nameIdx)
		binary.LittleEndian.PutUint32(ec[a+8:], r.rawValue)
		binary.LittleEndian.PutUint16(ec[a+12:], 8) // Res_value size
		ec[a+14] = 0                                // res0
		ec[a+15] = r.typ
		binary.LittleEndian.PutUint32(ec[a+16:], r.data)
	}

	out := make([]byte, 8)
	binary.LittleEndian.PutUint16(out[0:], 0x0003) // RES_XML_TYPE
	binary.LittleEndian.PutUint16(out[2:], 8)
	out = append(out, pc...)
	out = append(out, ec...)
	binary.LittleEndian.PutUint32(out[4:], uint32(len(out)))
	return out
}

func TestParseManifestVersion(t *testing.T) {
	tests := []struct {
		name     string
		axml     []byte
		wantName string
		wantCode int
	}{
		{
			name: "version name and code",
			axml: buildAXML("manifest", []fixtureAttr{
				intAttr("versionCode", axmlAttrTypeIntDec, 21),
				strAttr("versionName", "1.3.0"),
			}),
			wantName: "1.3.0",
			wantCode: 21,
		},
		{
			name: "code only",
			axml: buildAXML("manifest", []fixtureAttr{
				intAttr("versionCode", axmlAttrTypeIntDec, 21),
			}),
			wantName: "",
			wantCode: 21,
		},
		{
			name: "name only leaves the code at zero",
			axml: buildAXML("manifest", []fixtureAttr{
				strAttr("versionName", "1.3.0"),
			}),
			wantName: "1.3.0",
			wantCode: 0,
		},
		{
			name: "code written as hex int",
			axml: buildAXML("manifest", []fixtureAttr{
				intAttr("versionCode", axmlAttrTypeIntHex, 0x15),
				strAttr("versionName", "1.3.0"),
			}),
			wantName: "1.3.0",
			wantCode: 21,
		},
		{
			name: "code written as a raw string",
			axml: buildAXML("manifest", []fixtureAttr{
				rawStrAttr("versionCode", "42"),
				strAttr("versionName", "9.9.9"),
			}),
			wantName: "9.9.9",
			wantCode: 42,
		},
		{
			name: "unparsable code string",
			axml: buildAXML("manifest", []fixtureAttr{
				rawStrAttr("versionCode", "not-a-number"),
				strAttr("versionName", "1.3.0"),
			}),
			wantName: "1.3.0",
			wantCode: 0,
		},
		{
			name: "attributes on another element are ignored",
			axml: buildAXML("application", []fixtureAttr{
				intAttr("versionCode", axmlAttrTypeIntDec, 21),
				strAttr("versionName", "1.3.0"),
			}),
			wantName: "",
			wantCode: 0,
		},
		{
			name: "no attributes at all",
			axml: buildAXML("manifest", nil),
		},
		{
			name: "empty input",
			axml: nil,
		},
		{
			name: "garbage input",
			axml: []byte("this is not a binary manifest at all"),
		},
		{
			name: "truncated manifest",
			axml: buildAXML("manifest", []fixtureAttr{
				intAttr("versionCode", axmlAttrTypeIntDec, 21),
				strAttr("versionName", "1.3.0"),
			})[:40],
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotName, gotCode := parseManifestVersion(tc.axml)
			if gotName != tc.wantName || gotCode != tc.wantCode {
				t.Fatalf("parseManifestVersion = (%q, %d), want (%q, %d)",
					gotName, gotCode, tc.wantName, tc.wantCode)
			}
		})
	}
}

// The version cache is keyed and trusted like the sha256 cache: a new build
// is read at once, a replacement the key cannot see after hashCacheTTL.
func TestApkVersionCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.apk")
	now := time.Now()
	reads := 0
	c := &apkVersionCache{
		now: func() time.Time { return now },
		read: func(string) (string, int) {
			reads++
			return fmt.Sprintf("1.0.%d", reads), reads
		},
	}
	check := func(when string, fi os.FileInfo, wantCode int) {
		t.Helper()
		name, code := c.info(path, fi)
		if name != fmt.Sprintf("1.0.%d", wantCode) || code != wantCode || reads != wantCode {
			t.Fatalf("%s: info = %q, %d after %d reads; want 1.0.%d, %d after %d", when, name, code, reads, wantCode, wantCode, wantCode)
		}
	}

	fi := writeFile(t, path, "build one")
	check("first", fi, 1)
	check("same file", fi, 1)
	fi = writeFile(t, path, "build two, longer")
	check("new build", fi, 2)
	now = now.Add(hashCacheTTL - time.Second)
	check("within the TTL", fi, 2)
	now = now.Add(time.Second)
	check("TTL over", fi, 3)
}
