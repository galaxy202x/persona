package store

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"pgregory.net/rapid"
)

// craftZIP64HugeCDSize builds a minimal ZIP64 archive whose ZIP64 EOCD declares
// a central directory size >= 1<<63, which wraps negative if cast to int64.
func craftZIP64HugeCDSize(cdSize uint64) []byte {
	var buf bytes.Buffer
	z64Offset := uint64(buf.Len())
	// ZIP64 EOCD record (56 bytes)
	var eocd64 [56]byte
	copy(eocd64[0:4], "PK\x06\x06")
	binary.LittleEndian.PutUint64(eocd64[4:12], 44)
	binary.LittleEndian.PutUint64(eocd64[24:32], 1)
	binary.LittleEndian.PutUint64(eocd64[32:40], 1)
	binary.LittleEndian.PutUint64(eocd64[40:48], cdSize)
	binary.LittleEndian.PutUint64(eocd64[48:56], 0)
	buf.Write(eocd64[:])

	// ZIP64 EOCD locator (20 bytes)
	var loc [20]byte
	copy(loc[0:4], "PK\x06\x07")
	binary.LittleEndian.PutUint64(loc[8:16], z64Offset)
	binary.LittleEndian.PutUint32(loc[16:20], 1)
	buf.Write(loc[:])

	// Standard EOCD (22 bytes)
	var eocd [22]byte
	copy(eocd[0:4], "PK\x05\x06")
	binary.LittleEndian.PutUint16(eocd[8:10], 0xffff)
	binary.LittleEndian.PutUint16(eocd[10:12], 0xffff)
	binary.LittleEndian.PutUint32(eocd[12:16], 0xffffffff)
	binary.LittleEndian.PutUint32(eocd[16:20], 0xffffffff)
	buf.Write(eocd[:])
	return buf.Bytes()
}

// craftZIP64TwoEntriesOverflowUncompressed builds a valid archive/zip-readable
// ZIP64 archive with two files whose declared UncompressedSize64 values each
// fit in int64 (> 1<<62) so their signed int64 sum wraps negative.
func craftZIP64TwoEntriesOverflowUncompressed(t *testing.T, sz1, sz2 uint64) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range []string{"a.txt", "b.txt"} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("hi")); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()

	// Locate central directory and rebuild it with ZIP64 extra fields carrying sz1, sz2.
	_, cdSize, cdOff, eocdLoc, ok := endRecord(raw)
	if !ok {
		t.Fatal("failed to parse generated zip")
	}
	prefix := append([]byte(nil), raw[:cdOff]...)
	cd := raw[cdOff : cdOff+cdSize]

	sizes := []uint64{sz1, sz2}
	var newCD bytes.Buffer
	pos := 0
	for i := range sizes {
		if pos+cdRecord > len(cd) || !bytes.Equal(cd[pos:pos+4], []byte("PK\x01\x02")) {
			t.Fatalf("bad CD entry %d", i)
		}
		nLen := int(binary.LittleEndian.Uint16(cd[pos+28 : pos+30]))
		xLen := int(binary.LittleEndian.Uint16(cd[pos+30 : pos+32]))
		cLen := int(binary.LittleEndian.Uint16(cd[pos+32 : pos+34]))
		hdr := append([]byte(nil), cd[pos:pos+cdRecord]...)
		nameBytes := cd[pos+cdRecord : pos+cdRecord+nLen]
		commentBytes := cd[pos+cdRecord+nLen+xLen : pos+cdRecord+nLen+xLen+cLen]

		// Mark uncompressed size as 0xffffffff and attach ZIP64 extra field (tag 0x0001, len 8, uint64 size).
		binary.LittleEndian.PutUint32(hdr[24:28], 0xffffffff)
		var extra [12]byte
		binary.LittleEndian.PutUint16(extra[0:2], 0x0001)
		binary.LittleEndian.PutUint16(extra[2:4], 8)
		binary.LittleEndian.PutUint64(extra[4:12], sizes[i])
		binary.LittleEndian.PutUint16(hdr[30:32], uint16(len(extra)))

		newCD.Write(hdr)
		newCD.Write(nameBytes)
		newCD.Write(extra[:])
		newCD.Write(commentBytes)
		pos += cdRecord + nLen + xLen + cLen
	}

	eocd := append([]byte(nil), raw[eocdLoc:eocdLoc+22]...)
	binary.LittleEndian.PutUint32(eocd[12:16], uint32(newCD.Len()))
	binary.LittleEndian.PutUint32(eocd[16:20], uint32(len(prefix)))

	var out bytes.Buffer
	out.Write(prefix)
	out.Write(newCD.Bytes())
	out.Write(eocd)
	return out.Bytes()
}

func TestZipIndexRejectsUint64CDSizeWithoutPanic(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, cdSize := range []uint64{math.MaxUint64, math.MaxUint64 - 5, 1 << 63} {
		data := craftZIP64HugeCDSize(cdSize)
		_, err := s.zipIndex(data)
		if err == nil {
			t.Fatalf("cdSize=%#x unexpectedly succeeded", cdSize)
		}
		var ref *refusal
		if !errors.As(err, &ref) {
			t.Fatalf("cdSize=%#x err = %T (%v), want *refusal", cdSize, err, err)
		}
		if len(ref.problems) == 0 || ref.problems[0].Code != "not_zip" {
			t.Fatalf("cdSize=%#x problems = %+v, want not_zip", cdSize, ref.problems)
		}
	}
}

func TestExtractRejectsSignedInt64OverflowUncompressedSizes(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	// Each entry is 0x4000000000000001 (> 4 EiB); signed int64 sum wraps negative!
	data := craftZIP64TwoEntriesOverflowUncompressed(t, (1<<62)+1, (1<<62)+1)
	_, err = s.extract(data, t.TempDir())
	var ref *refusal
	if !errors.As(err, &ref) {
		t.Fatalf("extract err = %v, want *refusal(unpacked_too_big)", err)
	}
	foundTooBig := false
	for _, p := range ref.problems {
		if p.Code == "unpacked_too_big" {
			foundTooBig = true
		}
	}
	if !foundTooBig {
		t.Fatalf("expected unpacked_too_big refusal before extraction, got problems: %+v", ref.problems)
	}
}

func TestZipSizeAccountingOverflowProperty(t *testing.T) {
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	rapid.Check(t, func(rt *rapid.T) {
		// Any ZIP64 cdSize >= 1<<63 must be refused cleanly, never panic.
		cdSize := rapid.Uint64Range(1<<63, math.MaxUint64).Draw(rt, "cdSize")
		if _, err := s.zipIndex(craftZIP64HugeCDSize(cdSize)); err == nil {
			rt.Fatalf("cdSize=%#x unexpectedly accepted", cdSize)
		}

		// Any pair of ZIP64 entry sizes whose sum exceeds s.limits.Unpacked (including
		// values wrapping signed int64 or uint64) must be refused as unpacked_too_big.
		sz1 := rapid.Uint64Range(1<<62, math.MaxUint64).Draw(rt, "sz1")
		sz2 := rapid.Uint64Range(1<<62, math.MaxUint64).Draw(rt, "sz2")
		raw := craftZIP64TwoEntriesOverflowUncompressed(t, sz1, sz2)
		_, err := s.extract(raw, t.TempDir())
		var ref *refusal
		if !errors.As(err, &ref) {
			rt.Fatalf("sz1=%#x sz2=%#x err=%v, want *refusal", sz1, sz2, err)
		}
		hasTooBig := false
		for _, p := range ref.problems {
			if p.Code == "unpacked_too_big" {
				hasTooBig = true
			}
		}
		if !hasTooBig {
			rt.Fatalf("sz1=%#x sz2=%#x problems=%+v, want unpacked_too_big", sz1, sz2, ref.problems)
		}
	})
}
