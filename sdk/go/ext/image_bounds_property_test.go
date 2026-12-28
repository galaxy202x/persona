package ext

import (
	"bytes"
	"encoding/base64"
	"math"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Image clamps max_age into [0, wire.ImageMaxAgeMost], preserves a caller-supplied
// mime, detects an empty one, and returns a fresh age pointer per call.
func TestImageMaxAgeBoundsAndMime(t *testing.T) {
	pic := pngBytes(t)
	ages := []struct {
		in   int
		want int
	}{
		{math.MinInt, 0},
		{-1, 0},
		{0, 0},
		{1, 1},
		{wire.ImageMaxAgeMost - 1, wire.ImageMaxAgeMost - 1},
		{wire.ImageMaxAgeMost, wire.ImageMaxAgeMost},
		{wire.ImageMaxAgeMost + 1, wire.ImageMaxAgeMost},
		{math.MaxInt, wire.ImageMaxAgeMost},
	}
	for _, tc := range ages {
		img := Image("image/png", pic, tc.in)
		if img.MaxAge == nil || *img.MaxAge != tc.want {
			t.Fatalf("maxAge %d: MaxAge = %v, want %d", tc.in, img.MaxAge, tc.want)
		}
		if img.Mime != "image/png" {
			t.Fatalf("maxAge %d: Mime = %q", tc.in, img.Mime)
		}
		if decoded, err := base64.StdEncoding.DecodeString(img.Data); err != nil || !bytes.Equal(decoded, pic) {
			t.Fatalf("maxAge %d: data round-trip failed: %v", tc.in, err)
		}
	}

	samples := [][]byte{
		{},
		[]byte("hello world"),
		{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10},
		[]byte("GIF89a\x01\x00\x01\x00"),
		[]byte("RIFF\x00\x00\x00\x00WEBPVP8 "),
		[]byte("%PDF-1.4\n"),
		pic,
	}
	for _, data := range samples {
		want := http.DetectContentType(data)
		img := Image("", data, 0)
		if img.Mime != want {
			t.Fatalf("detected mime for %q = %q, want %q", data, img.Mime, want)
		}
	}

	for _, mime := range []string{"image/jpeg", "x-custom/type", " "} {
		if got := Image(mime, pic, 5).Mime; got != mime {
			t.Fatalf("provided mime %q became %q", mime, got)
		}
	}

	first := Image("image/png", pic, 10)
	second := Image("image/png", pic, 20)
	if first.MaxAge == second.MaxAge {
		t.Fatal("two Image calls share one MaxAge pointer")
	}
	*first.MaxAge = -99
	if *second.MaxAge != 20 {
		t.Fatalf("mutating first MaxAge changed second to %d", *second.MaxAge)
	}
}

// ImageFile reads and detects the file bytes and clamps max_age; a missing path or
// a directory fails with an error on every platform.
func TestImageFileBoundsAndErrors(t *testing.T) {
	pic := pngBytes(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "map.bin")
	if err := os.WriteFile(file, pic, 0o600); err != nil {
		t.Fatal(err)
	}
	img, err := ImageFile(file, -5)
	if err != nil {
		t.Fatal(err)
	}
	if img.Mime != "image/png" || img.MaxAge == nil || *img.MaxAge != 0 {
		t.Fatalf("ImageFile = %+v", img)
	}
	if decoded, err := base64.StdEncoding.DecodeString(img.Data); err != nil || !bytes.Equal(decoded, pic) {
		t.Fatalf("ImageFile data round-trip: %v", err)
	}
	if _, err := ImageFile(filepath.Join(dir, "missing.bin"), 5); err == nil {
		t.Fatal("ImageFile of a missing file succeeded")
	}
	if runtime.GOOS != "windows" {
		if _, err := ImageFile(dir, 5); err == nil {
			t.Fatal("ImageFile of a directory succeeded")
		}
	}
}

// TestImageBoundedProperty runs random bytes, ages and mime hints through Image
// and ToolImage across many seeds, checking clamping, detection and encoding.
func TestImageBoundedProperty(t *testing.T) {
	const seeds = 16
	const iterations = 40
	mimes := []string{"", "", "image/png", "image/jpeg", "text/plain", "x/y", " "}
	captions := []string{"", "00:12", "a caption", "line\nbreak", `quote"here`}
	var clampedLow, clampedHigh, inRange, emptyMime, givenMime, emptyData, nonEmptyData int
	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		for iter := 0; iter < iterations; iter++ {
			data := make([]byte, rng.Intn(49))
			for i := range data {
				data[i] = byte(rng.Intn(256))
			}
			maxAge := rng.Intn(400001) - 100000
			if rng.Intn(8) == 0 {
				maxAge = math.MaxInt
			}
			mime := mimes[rng.Intn(len(mimes))]
			img := Image(mime, data, maxAge)
			wantAge := min(max(maxAge, 0), wire.ImageMaxAgeMost)
			if img.MaxAge == nil || *img.MaxAge != wantAge {
				t.Fatalf("seed %d iter %d: maxAge %d clamped to %v, want %d", seed, iter, maxAge, img.MaxAge, wantAge)
			}
			if maxAge < 0 {
				clampedLow++
			} else if maxAge > wire.ImageMaxAgeMost {
				clampedHigh++
			} else {
				inRange++
			}
			wantMime := mime
			if mime == "" {
				wantMime = http.DetectContentType(data)
				emptyMime++
			} else {
				givenMime++
			}
			if img.Mime != wantMime || img.Mime == "" {
				t.Fatalf("seed %d iter %d: mime %q with hint %q, want %q", seed, iter, img.Mime, mime, wantMime)
			}
			decoded, err := base64.StdEncoding.DecodeString(img.Data)
			if err != nil || !bytes.Equal(decoded, data) {
				t.Fatalf("seed %d iter %d: data round-trip failed: %v", seed, iter, err)
			}
			if len(data) == 0 {
				emptyData++
			} else {
				nonEmptyData++
			}

			caption := captions[rng.Intn(len(captions))]
			tool := ToolImage(data, caption)
			if tool.Mime != http.DetectContentType(data) || tool.Caption != caption {
				t.Fatalf("seed %d iter %d: ToolImage = mime %q caption %q", seed, iter, tool.Mime, tool.Caption)
			}
			decoded, err = base64.StdEncoding.DecodeString(tool.Data)
			if err != nil || !bytes.Equal(decoded, data) {
				t.Fatalf("seed %d iter %d: ToolImage data round-trip failed: %v", seed, iter, err)
			}
		}
	}
	for name, count := range map[string]int{
		"clamped low":    clampedLow,
		"clamped high":   clampedHigh,
		"in range":       inRange,
		"empty mime":     emptyMime,
		"given mime":     givenMime,
		"empty data":     emptyData,
		"non-empty data": nonEmptyData,
	} {
		if count == 0 {
			t.Fatalf("property test did not exercise %s", name)
		}
	}
}
