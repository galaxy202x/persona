package pluginkit

import (
	"bytes"
	"errors"
	"math"
	"math/rand"
	"testing"
)

const archivePropertySeeds = 16

// apPayload builds a deterministic payload for a seed, deliberately mixing
// empty, tiny, random and highly compressible sizes so the size-boundary
// property is exercised across both ends.
func apPayload(seed int) []byte {
	rng := rand.New(rand.NewSource(int64(seed + 7)))
	lengths := []int{0, 1, 2, 16, 255, 1024, 4096, 64 << 10}
	// Cycle the boundary lengths deterministically so every size class,
	// including the empty payload, is guaranteed across the seeds.
	n := lengths[seed%len(lengths)]
	if rng.Intn(2) == 0 {
		return bytes.Repeat([]byte{byte('a' + seed%26)}, n)
	}
	b := make([]byte, n)
	_, _ = rng.Read(b)
	return b
}

// apLimits returns the boundary limits around a payload length.
func apLimits(n int) []int64 {
	out := []int64{0, 1, int64(n)}
	if n > 0 {
		out = append(out, int64(n)-1)
	}
	out = append(out, int64(n)+1, int64(n)+4)
	return out
}

// TestGunzipBoundedSeededSizeBoundaries verifies the maxBytes+1 contract over
// seeded payloads and limits for both the byte and streaming entry points.
func TestGunzipBoundedSeededSizeBoundaries(t *testing.T) {
	var cases, exactOK, overLimit, emptyPayload int
	seenLength := map[int]bool{}

	for seed := 0; seed < archivePropertySeeds; seed++ {
		payload := apPayload(seed)
		seenLength[len(payload)] = true
		if len(payload) == 0 {
			emptyPayload++
		}
		src := gzipBytes(t, payload)

		for _, limit := range apLimits(len(payload)) {
			cases++
			wantOK := limit >= int64(len(payload))

			got, err := GunzipBytesBounded(src, limit)
			if wantOK {
				if err != nil {
					t.Fatalf("seed=%d len=%d limit=%d: unexpected error %v", seed, len(payload), limit, err)
				}
				if !bytes.Equal(got, payload) {
					t.Fatalf("seed=%d len=%d limit=%d: decoded %d bytes, want %d", seed, len(payload), limit, len(got), len(payload))
				}
				exactOK++
			} else {
				if !errors.Is(err, ErrDecompressedTooLarge) {
					t.Fatalf("seed=%d len=%d limit=%d: want ErrDecompressedTooLarge, got %v", seed, len(payload), limit, err)
				}
				if got != nil {
					t.Fatalf("seed=%d limit=%d: oversized payload returned %d bytes, want nil", seed, limit, len(got))
				}
				overLimit++
			}

			// The streaming entry point shares the same contract.
			got2, err2 := GunzipBounded(bytes.NewReader(src), limit)
			if wantOK {
				if err2 != nil || !bytes.Equal(got2, payload) {
					t.Fatalf("stream seed=%d limit=%d: got %d bytes err=%v", seed, limit, len(got2), err2)
				}
			} else if !errors.Is(err2, ErrDecompressedTooLarge) || got2 != nil {
				t.Fatalf("stream seed=%d limit=%d: got %d bytes err=%v", seed, limit, len(got2), err2)
			}
		}
	}

	if cases == 0 || exactOK == 0 || overLimit == 0 {
		t.Fatalf("anti-vacuity: cases=%d exactOK=%d overLimit=%d", cases, exactOK, overLimit)
	}
	if emptyPayload == 0 {
		t.Fatal("anti-vacuity: no empty payload case was generated")
	}
	if len(seenLength) < 4 {
		t.Fatalf("anti-vacuity: generator only produced %d distinct lengths", len(seenLength))
	}
}

// TestReadZipFileBoundedSeededSizeBoundaries applies the same contract to zip
// members, reopening the member for every limit.
func TestReadZipFileBoundedSeededSizeBoundaries(t *testing.T) {
	var cases, exactOK, overLimit, emptyPayload int
	seenLength := map[int]bool{}

	for seed := 0; seed < archivePropertySeeds; seed++ {
		payload := apPayload(seed + 100)
		seenLength[len(payload)] = true
		if len(payload) == 0 {
			emptyPayload++
		}
		f := mustZipFile(t, "dir/member.bin", payload)

		for _, limit := range apLimits(len(payload)) {
			cases++
			wantOK := limit >= int64(len(payload))
			got, err := ReadZipFileBounded(f, limit)
			if wantOK {
				if err != nil {
					t.Fatalf("seed=%d len=%d limit=%d: unexpected error %v", seed, len(payload), limit, err)
				}
				if !bytes.Equal(got, payload) {
					t.Fatalf("seed=%d len=%d limit=%d: got %d bytes", seed, len(payload), limit, len(got))
				}
				exactOK++
			} else {
				if !errors.Is(err, ErrDecompressedTooLarge) {
					t.Fatalf("seed=%d len=%d limit=%d: want sentinel, got %v", seed, len(payload), limit, err)
				}
				if got != nil {
					t.Fatalf("seed=%d limit=%d: oversized member returned %d bytes, want nil", seed, limit, len(got))
				}
				overLimit++
			}
		}
	}

	if cases == 0 || exactOK == 0 || overLimit == 0 {
		t.Fatalf("anti-vacuity: cases=%d exactOK=%d overLimit=%d", cases, exactOK, overLimit)
	}
	if emptyPayload == 0 {
		t.Fatal("anti-vacuity: no empty zip member case was generated")
	}
	if len(seenLength) < 4 {
		t.Fatalf("anti-vacuity: generator only produced %d distinct lengths", len(seenLength))
	}
}

// TestReadZipFileBoundedZeroByteMemberBoundary pins the exact-limit-zero case
// for an empty member, which must decode to an empty slice without error.
func TestReadZipFileBoundedZeroByteMemberBoundary(t *testing.T) {
	f := mustZipFile(t, "empty.txt", nil)
	got, err := ReadZipFileBounded(f, 0)
	if err != nil {
		t.Fatalf("zero-byte member with limit 0: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("got %d bytes, want empty", len(got))
	}
}

// TestValidateMaxBytesBoundary checks the internal limit guard around the
// maxBytes+1 look-ahead overflow edge.
func TestValidateMaxBytesBoundary(t *testing.T) {
	invalid := []int64{math.MinInt64, -1, math.MaxInt64}
	for _, n := range invalid {
		if err := validateMaxBytes(n); err == nil {
			t.Fatalf("validateMaxBytes(%d) accepted an unsafe limit", n)
		}
	}
	valid := []int64{0, 1, math.MaxInt64 - 1, 1 << 30}
	for _, n := range valid {
		if err := validateMaxBytes(n); err != nil {
			t.Fatalf("validateMaxBytes(%d) rejected valid limit: %v", n, err)
		}
	}
}
