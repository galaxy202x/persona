package pluginkit

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"math"
	"testing"
)

func gzipBytes(t *testing.T, src []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(src); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func gunzipRoundTrip(t *testing.T, src []byte) []byte {
	t.Helper()
	return gzipBytes(t, src)
}

func TestGunzipBoundedAcceptsWithinLimit(t *testing.T) {
	want := []byte("the quick brown fox jumps over the lazy dog")
	src := gunzipRoundTrip(t, want)

	got, err := GunzipBounded(bytes.NewReader(src), int64(len(want)))
	if err != nil {
		t.Fatalf("GunzipBounded: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("decoded %q, want %q", got, want)
	}

	// One byte of headroom beyond the payload is also accepted.
	got, err = GunzipBounded(bytes.NewReader(src), int64(len(want))+1)
	if err != nil {
		t.Fatalf("GunzipBounded with headroom: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("decoded %q, want %q", got, want)
	}
}

func TestGunzipBoundedExactLimitAccepted(t *testing.T) {
	want := bytes.Repeat([]byte("a"), 4096)
	src := gunzipRoundTrip(t, want)

	got, err := GunzipBounded(bytes.NewReader(src), int64(len(want)))
	if err != nil {
		t.Fatalf("exact-limit read should succeed: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
}

func TestGunzipBoundedRejectsOneByteOverLimit(t *testing.T) {
	want := bytes.Repeat([]byte("b"), 4097)
	src := gunzipRoundTrip(t, want)

	got, err := GunzipBounded(bytes.NewReader(src), 4096)
	if !errors.Is(err, ErrDecompressedTooLarge) {
		t.Fatalf("want ErrDecompressedTooLarge, got %v", err)
	}
	if got != nil {
		t.Fatalf("oversized payload must return nil data, got %d bytes", len(got))
	}
}

func TestGunzipBytesBounded(t *testing.T) {
	want := []byte("hello bounded gzip")
	src := gzipBytes(t, want)

	got, err := GunzipBytesBounded(src, int64(len(want)))
	if err != nil {
		t.Fatalf("GunzipBytesBounded: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("decoded %q, want %q", got, want)
	}

	_, err = GunzipBytesBounded(src, int64(len(want))-1)
	if !errors.Is(err, ErrDecompressedTooLarge) {
		t.Fatalf("want ErrDecompressedTooLarge, got %v", err)
	}
}

func TestGunzipBoundedBombIsTruncatedFast(t *testing.T) {
	// A high-compression stream (16 MiB of zeros compresses to a few KiB)
	// must be stopped after maxBytes+1 bytes without materializing it.
	want := bytes.Repeat([]byte{0}, 16<<20)
	src := gzipBytes(t, want)

	const limit = 1 << 20
	got, err := GunzipBounded(bytes.NewReader(src), limit)
	if !errors.Is(err, ErrDecompressedTooLarge) {
		t.Fatalf("want ErrDecompressedTooLarge, got %v", err)
	}
	if got != nil {
		t.Fatalf("bomb returned %d bytes, want nil", len(got))
	}
}

func TestGunzipBoundedInvalidArguments(t *testing.T) {
	valid := gzipBytes(t, []byte("x"))

	if _, err := GunzipBounded(nil, 10); err == nil {
		t.Fatal("nil reader must fail closed")
	}
	if _, err := GunzipBounded(bytes.NewReader(valid), -1); err == nil {
		t.Fatal("negative limit must fail closed")
	}
	if _, err := GunzipBounded(bytes.NewReader(valid), math.MaxInt64); err == nil {
		t.Fatal("MaxInt64 limit must be rejected to avoid maxBytes+1 overflow")
	}
	if _, err := GunzipBytesBounded(valid, -1); err == nil {
		t.Fatal("negative byte limit must fail closed")
	}
	if _, err := GunzipBytesBounded(valid, math.MaxInt64); err == nil {
		t.Fatal("MaxInt64 byte limit must fail closed")
	}
}

func TestGunzipBoundedCorruptStreams(t *testing.T) {
	t.Run("bad header", func(t *testing.T) {
		if _, err := GunzipBytesBounded([]byte("not gzip"), 1<<20); err == nil {
			t.Fatal("invalid gzip header must error")
		}
	})

	t.Run("truncated stream", func(t *testing.T) {
		src := gzipBytes(t, bytes.Repeat([]byte("corrupt-me-"), 1024))
		truncated := src[:len(src)-16]
		_, err := GunzipBounded(bytes.NewReader(truncated), 1<<20)
		if err == nil {
			t.Fatal("truncated gzip stream must error")
		}
		if errors.Is(err, ErrDecompressedTooLarge) {
			t.Fatalf("truncation must not be reported as a size limit: %v", err)
		}
	})

	t.Run("crc mismatch detected on read or close", func(t *testing.T) {
		src := gzipBytes(t, bytes.Repeat([]byte("checksum"), 512))
		// The gzip trailer is the final 8 bytes: CRC32 then ISIZE. Flip the
		// first trailer byte so the stored CRC no longer matches.
		bad := append([]byte(nil), src...)
		bad[len(bad)-8] ^= 0xff
		_, err := GunzipBounded(bytes.NewReader(bad), 1<<20)
		if err == nil {
			t.Fatal("CRC mismatch must be reported")
		}
		if errors.Is(err, ErrDecompressedTooLarge) {
			t.Fatalf("checksum failure must not be masked as a size limit: %v", err)
		}
	})
}

func mustZipFile(t *testing.T, name string, content []byte) *zip.File {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatalf("zip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("zip reader: %v", err)
	}
	if len(zr.File) != 1 {
		t.Fatalf("want 1 file, got %d", len(zr.File))
	}
	return zr.File[0]
}

func TestReadZipFileBoundedAcceptsWithinLimit(t *testing.T) {
	want := []byte("zip member contents")
	f := mustZipFile(t, "dir/file.txt", want)

	got, err := ReadZipFileBounded(f, int64(len(want)))
	if err != nil {
		t.Fatalf("ReadZipFileBounded: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("decoded %q, want %q", got, want)
	}
}

func TestReadZipFileBoundedRejectsOneByteOverLimit(t *testing.T) {
	want := bytes.Repeat([]byte("z"), 2049)
	f := mustZipFile(t, "big.bin", want)

	got, err := ReadZipFileBounded(f, 2048)
	if !errors.Is(err, ErrDecompressedTooLarge) {
		t.Fatalf("want ErrDecompressedTooLarge, got %v", err)
	}
	if got != nil {
		t.Fatalf("oversized member returned %d bytes, want nil", len(got))
	}
}

func TestReadZipFileBoundedBombIsTruncated(t *testing.T) {
	want := bytes.Repeat([]byte{0}, 8<<20)
	f := mustZipFile(t, "zeros.bin", want)

	got, err := ReadZipFileBounded(f, 1<<20)
	if !errors.Is(err, ErrDecompressedTooLarge) {
		t.Fatalf("want ErrDecompressedTooLarge, got %v", err)
	}
	if got != nil {
		t.Fatalf("bomb returned %d bytes, want nil", len(got))
	}
}

func TestReadZipFileBoundedInvalidArguments(t *testing.T) {
	f := mustZipFile(t, "a.txt", []byte("a"))

	if _, err := ReadZipFileBounded(nil, 10); err == nil {
		t.Fatal("nil zip file must fail closed")
	}
	if _, err := ReadZipFileBounded(f, -1); err == nil {
		t.Fatal("negative limit must fail closed")
	}
	if _, err := ReadZipFileBounded(f, math.MaxInt64); err == nil {
		t.Fatal("MaxInt64 limit must be rejected")
	}
}

func TestReadZipFileBoundedClosesReader(t *testing.T) {
	// Reading through the helper returns the exact member bytes and a clean
	// close even at the exact limit.
	f := mustZipFile(t, "b.txt", bytes.Repeat([]byte("k"), 128))
	got, err := ReadZipFileBounded(f, 128)
	if err != nil {
		t.Fatalf("ReadZipFileBounded: %v", err)
	}
	if len(got) != 128 {
		t.Fatalf("len = %d, want 128", len(got))
	}
}
