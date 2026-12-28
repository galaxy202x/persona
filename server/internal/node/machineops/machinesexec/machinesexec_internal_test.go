package machinesexec

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func TestLimitedWriterSnapshotPreservesOutputAfterInvalidUTF8(t *testing.T) {
	w := &limitedWriter{limit: 65536}
	tail := strings.Repeat("A", 8192)
	_, _ = w.Write([]byte("prefix\xff"))
	_, _ = w.Write([]byte(tail))

	got, truncated := w.snapshot()
	if truncated {
		t.Fatal("expected truncated=false")
	}
	if !utf8.ValidString(got) {
		t.Fatalf("snapshot returned invalid UTF-8: %q", got[:min(len(got), 32)])
	}
	if !strings.HasPrefix(got, "prefix") || !strings.HasSuffix(got, tail) {
		t.Fatalf("valid output after interior invalid UTF-8 was lost: len=%d prefix=%q", len(got), got[:min(len(got), 32)])
	}
}

func TestLimitedWriterSnapshotRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		limit := rapid.IntRange(0, 128).Draw(rt, "limit")
		nChunks := rapid.IntRange(0, 12).Draw(rt, "nChunks")

		w := &limitedWriter{limit: limit}
		var full bytes.Buffer
		for range nChunks {
			kind := rapid.IntRange(0, 3).Draw(rt, "kind")
			var chunk []byte
			switch kind {
			case 0:
				chunk = []byte(rapid.StringMatching(`[a-zA-Z0-9_-]{0,20}`).Draw(rt, "ascii"))
			case 1:
				chunk = []byte(rapid.SampledFrom([]string{"你", "好", "€", "😀", "a你b😀"}).Draw(rt, "utf8"))
			case 2:
				chunk = rapid.SliceOfN(rapid.Byte(), 1, 16).Draw(rt, "raw")
			default:
				chunk = []byte{0xff, 'O', 'K'}
			}
			n, err := w.Write(chunk)
			if err != nil || n != len(chunk) {
				rt.Fatalf("Write returned (%d, %v), want (%d, nil)", n, err, len(chunk))
			}
			full.Write(chunk)
		}

		got, truncated := w.snapshot()
		if truncated != (full.Len() > limit) {
			rt.Fatalf("truncated=%v, want %v (full=%d limit=%d)", truncated, full.Len() > limit, full.Len(), limit)
		}
		if !utf8.ValidString(got) {
			rt.Fatalf("snapshot is not valid UTF-8: %x", []byte(got))
		}
		b := full.Bytes()
		if utf8.Valid(b) {
			if !truncated {
				if got != string(b) {
					rt.Fatalf("untruncated valid UTF-8 altered: got %q want %q", got, string(b))
				}
			} else {
				want := b[:limit]
				for len(want) > 0 && !utf8.Valid(want) {
					want = want[:len(want)-1]
				}
				if got != string(want) {
					rt.Fatalf("truncated valid UTF-8 mismatch: got %q want %q", got, string(want))
				}
			}
		}

		// When an interior invalid byte is followed by an ASCII marker within limit,
		// the marker must never be discarded.
		capped := b
		if len(capped) > limit {
			capped = capped[:limit]
		}
		if idx := bytes.Index(capped, []byte{0xff, 'O', 'K'}); idx >= 0 && !strings.Contains(got, "OK") {
			rt.Fatalf("valid ASCII suffix after invalid byte was dropped: capped=%x got=%q", capped, got)
		}
	})
}
