package workspace

import (
	"encoding/binary"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func buildBplist(objects [][]byte, top int) []byte {
	out := append([]byte(nil), []byte("bplist00")...)
	offsets := make([]byte, 0, len(objects))
	for _, obj := range objects {
		offsets = append(offsets, byte(len(out)))
		out = append(out, obj...)
	}
	table := uint64(len(out))
	out = append(out, offsets...)
	var tr [32]byte
	tr[6] = 1 // offSize
	tr[7] = 1 // refSize
	binary.BigEndian.PutUint64(tr[8:16], uint64(len(objects)))
	binary.BigEndian.PutUint64(tr[16:24], uint64(top))
	binary.BigEndian.PutUint64(tr[24:32], table)
	out = append(out, tr[:]...)
	return out
}

func TestXMLPlistRejectsNestedRootDictAndTruncation(t *testing.T) {
	// A <dict> nested inside a top-level <array> must not be treated as the top-level dictionary.
	nested := []byte(`<plist version="1.0"><array><dict><key>CFBundleName</key><string>Nested</string></dict></array></plist>`)
	if vals, err := plistStrings(nested); err == nil {
		t.Fatalf("accepted nested dict inside root array: %v", vals)
	}

	// A truncated XML <dict> without its closing </dict> must return an error.
	truncated := []byte(`<plist version="1.0"><dict><key>CFBundleName</key><string>Cut</string>`)
	if vals, err := plistStrings(truncated); err == nil {
		t.Fatalf("accepted truncated XML plist: %v", vals)
	}

	// Nested <plist> wrapper must be rejected.
	doublePlist := []byte(`<plist><plist><dict><key>a</key><string>b</string></dict></plist></plist>`)
	if vals, err := plistStrings(doublePlist); err == nil {
		t.Fatalf("accepted nested <plist> wrapper: %v", vals)
	}
}

func TestBinaryPlistBoundsAndUTF8Strings(t *testing.T) {
	// CoreFoundation UTF-8 string marker (0x7) must be decoded alongside ASCII (0x5) and UTF-16BE (0x6).
	utf8Key := append([]byte{0x74}, []byte("name")...)
	utf8ValBytes := []byte("café")
	utf8Val := append([]byte{byte(0x70 | len(utf8ValBytes))}, utf8ValBytes...)
	dictObj := []byte{0xD1, 1, 2}
	validUTF8 := buildBplist([][]byte{dictObj, utf8Key, utf8Val}, 0)
	vals, err := plistStrings(validUTF8)
	if err != nil {
		t.Fatalf("UTF-8 bplist failed: %v", err)
	}
	if vals["name"] != "café" {
		t.Fatalf("UTF-8 bplist got %v, want name=café", vals)
	}

	// An offset table overlapping the 8-byte "bplist00" header must be rejected.
	badTable := make([]byte, 8+32)
	copy(badTable, "bplist00")
	badTable[8+6] = 1                                  // offSize
	badTable[8+7] = 1                                  // refSize
	binary.BigEndian.PutUint64(badTable[8+8:8+16], 1)  // count
	binary.BigEndian.PutUint64(badTable[8+16:8+24], 0) // top
	binary.BigEndian.PutUint64(badTable[8+24:8+32], 0) // table inside header
	if vals, err := plistStrings(badTable); err == nil {
		t.Fatalf("accepted bplist with table < 8: %v", vals)
	}

	// A string object whose payload extends into the offset table / trailer must be rejected.
	// Build a valid 3-object bplist, then inflate object 2's length so it spills past table.
	asciiKey := append([]byte{0x51}, 'k')
	shortVal := append([]byte{0x51}, 'v')
	spilling := buildBplist([][]byte{[]byte{0xD1, 1, 2}, asciiKey, shortVal}, 0)
	// Object 2 starts at offset 8 + 3 + 2 = 13; claim length 10 (spills across offset table into trailer).
	spilling[13] = 0x5A
	if vals, err := plistStrings(spilling); err == nil && vals["k"] != "" {
		t.Fatalf("string spilling into offset table/trailer was decoded: %q", vals["k"])
	}

	// A dict whose key/value refs spill into the offset table must be rejected.
	spillDict := buildBplist([][]byte{[]byte{0xD2, 0, 0}}, 0) // claims 2 entries (4 ref bytes), only 2 exist before table
	if vals, err := plistStrings(spillDict); err == nil {
		t.Fatalf("dict spilling into offset table was accepted: %v", vals)
	}
}

func TestWorkspaceCacheExpiresOnBackwardClockStep(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	c := newCache(4, time.Minute, func() time.Time { return now })
	c.put(&folder{path: "/a"})
	if c.get("/a") == nil {
		t.Fatal("fresh entry missing")
	}

	// Backward wall-clock step must expire and evict the future-dated entry.
	now = now.Add(-time.Second)
	if got := c.get("/a"); got != nil {
		t.Fatalf("cache.get on backward clock returned %+v, want nil", got)
	}
	if c.len() != 0 {
		t.Fatalf("expired backward-clock entry remained in cache: len=%d", c.len())
	}
}

func TestRapidPlistNoPanicAndCacheClockOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Arbitrary fuzzed XML and binary plist payloads must never panic.
		raw := rapid.SliceOfN(rapid.Byte(), 0, 128).Draw(rt, "raw")
		_, _ = plistStrings(raw)

		if len(raw) >= 40 {
			bp := append([]byte("bplist00"), raw[8:]...)
			_, _ = plistStrings(bp)
		}

		// Workspace cache freshness oracle across arbitrary positive and negative clock jumps.
		base := time.Unix(1_700_000_000, 0).UTC()
		ttlSec := rapid.Int64Range(-10, 600).Draw(rt, "ttlSec")
		deltaSec := rapid.Int64Range(-600, 1200).Draw(rt, "deltaSec")
		now := base
		c := newCache(4, time.Duration(ttlSec)*time.Second, func() time.Time { return now })
		c.put(&folder{path: "/p"})
		now = base.Add(time.Duration(deltaSec) * time.Second)
		got := c.get("/p")
		wantHit := ttlSec >= 0 && deltaSec >= 0 && deltaSec <= ttlSec
		if (got != nil) != wantHit {
			rt.Fatalf("cache.get hit=%v want %v (ttl=%d delta=%d)", got != nil, wantHit, ttlSec, deltaSec)
		}
	})
}
