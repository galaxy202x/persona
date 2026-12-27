package filemime

import (
	"encoding/binary"
	"testing"

	"pgregory.net/rapid"
)

func buildFTYPBox(major string, minor [4]byte, compat []string, trailing []byte) []byte {
	boxSize := 16 + 4*len(compat)
	buf := make([]byte, boxSize+len(trailing))
	binary.BigEndian.PutUint32(buf[:4], uint32(boxSize))
	copy(buf[4:8], "ftyp")
	copy(buf[8:12], major)
	copy(buf[12:16], minor[:])
	for i, b := range compat {
		copy(buf[16+i*4:20+i*4], b)
	}
	copy(buf[boxSize:], trailing)
	return buf
}

func TestMimeNamesWhatTheViewersOpen(t *testing.T) {
	heic := append([]byte{0, 0, 0, 24}, []byte("ftypheic\x00\x00\x00\x00mif1heic")...)
	for _, test := range []struct {
		name string
		head []byte
		want string
	}{
		{"a.DOCX", nil, "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
		{"b.xlsx", nil, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		{"c.ipynb", nil, "application/x-ipynb+json"},
		{"d.heic", nil, "image/heic"},
		{"e.m4a", nil, "audio/mp4"},
		{"slides.key", []byte("PK\x03\x04rest"), "application/vnd.apple.keynote"},
		{"id.key", []byte("-----BEGIN PRIVATE KEY-----"), "text/plain; charset=utf-8"},
		{"photo", heic, "image/heic"}, // no extension: sniffed
		{"clip", []byte("\x00\x00\x00\x18ftypqt  "), "video/quicktime"},
		{"doc", []byte("%PDF-1.7\n"), "application/pdf"},
		{"notes", []byte("plain words\n"), "text/plain; charset=utf-8"},
		{"empty", nil, ""},
	} {
		if got := Mime(test.name, test.head); got != test.want {
			t.Errorf("%s: %q, want %q", test.name, got, test.want)
		}
	}
}

func TestSniffMoreISOBMFF(t *testing.T) {
	var zero [4]byte
	avifMinor := [4]byte{'a', 'v', 'i', 'f'}
	heicMinor := [4]byte{'h', 'e', 'i', 'c'}

	// Truncated 512-byte head of a 600-byte valid ftyp box with "avif" at offset 508.
	longBox := make([]byte, 600)
	binary.BigEndian.PutUint32(longBox[:4], 600)
	copy(longBox[4:8], "ftyp")
	copy(longBox[8:12], "mif1")
	for off := 16; off < 600; off += 4 {
		copy(longBox[off:off+4], "miaf")
	}
	copy(longBox[508:512], "avif")

	for _, tc := range []struct {
		name string
		head []byte
		want string
	}{
		{"mif1_with_avif_compat", buildFTYPBox("mif1", zero, []string{"mif1", "avif"}, nil), "image/avif"},
		{"msf1_with_avis_compat", buildFTYPBox("msf1", zero, []string{"msf1", "avis", "miaf"}, nil), "image/avif"},
		{"miaf_with_avif_compat", buildFTYPBox("miaf", zero, []string{"miaf", "avif"}, nil), "image/avif"},
		{"miaf_with_heic_compat", buildFTYPBox("miaf", zero, []string{"miaf", "heic"}, nil), "image/heic"},
		{"hevx_major", buildFTYPBox("hevx", zero, []string{"msf1", "hevx"}, nil), "image/heic"},
		{"hevm_major", buildFTYPBox("hevm", zero, []string{"msf1", "hevm"}, nil), "image/heic"},
		{"hevs_major", buildFTYPBox("hevs", zero, []string{"msf1", "hevs"}, nil), "image/heic"},
		{"bare_mif1_truncated", []byte("\x00\x00\x00\x18ftypmif1"), "image/heic"},
		{"bare_msf1", buildFTYPBox("msf1", zero, []string{"msf1"}, nil), "image/heic"},
		{"mp4_minor_version_avif_ignored", buildFTYPBox("isom", avifMinor, []string{"isom", "iso2"}, nil), "video/mp4"},
		{"mp4_minor_version_heic_ignored", buildFTYPBox("isom", heicMinor, []string{"isom", "iso2"}, nil), "video/mp4"},
		{"mp4_trailing_box_avif_ignored", buildFTYPBox("isom", zero, []string{"isom"}, []byte("avifheic")), "video/mp4"},
		{"m4a_major", buildFTYPBox("M4A ", zero, []string{"M4A ", "mp42", "isom"}, nil), "audio/mp4"},
		{"m4b_major", buildFTYPBox("M4B ", zero, []string{"M4B ", "isom"}, nil), "audio/mp4"},
		{"qt_major", buildFTYPBox("qt  ", zero, []string{"qt  "}, nil), "video/quicktime"},
		{"truncated_512_of_600_avif", longBox[:SniffBytes], "image/avif"},
		{"plain_text_with_ftyp_at_4_div4", []byte("testftyp=1234\n"), ""},
		{"plain_text_with_ftyp_at_4_non_div4", []byte("key=ftypval\n"), ""},
		{"box_size_zero", []byte("\x00\x00\x00\x00ftypisom\x00\x00\x00\x00"), ""},
		{"box_size_one_largesize", []byte("\x00\x00\x00\x01ftypisom\x00\x00\x00\x00"), ""},
		{"box_size_too_small", []byte("\x00\x00\x00\x0cftypisom\x00\x00\x00\x00"), ""},
		{"box_size_unaligned", []byte("\x00\x00\x00\x12ftypisom\x00\x00\x00\x00\x00\x00"), ""},
		{"box_size_over_limit", []byte("\x00\x00\x10\x04ftypisom\x00\x00\x00\x00"), ""},
		{"non_printable_major_brand", []byte("\x00\x00\x00\x18ftyp\x00\xff\x01\x02\x00\x00\x00\x00isom"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SniffMore(tc.head); got != tc.want {
				t.Fatalf("SniffMore(%q) = %q, want %q", tc.head, got, tc.want)
			}
		})
	}

	if got := Mime("notes", []byte("testftyp=1234\n")); got != "text/plain; charset=utf-8" {
		t.Fatalf("Mime(plain text with ftyp at offset 4) = %q, want text/plain; charset=utf-8", got)
	}
	if got := Mime("photo", buildFTYPBox("mif1", zero, []string{"mif1", "avif"}, nil)); got != "image/avif" {
		t.Fatalf("Mime(mif1+avif) = %q, want image/avif", got)
	}
}

func TestSniffMoreRapid(t *testing.T) {
	validOutputs := map[string]bool{
		"":                true,
		"image/avif":      true,
		"image/heic":      true,
		"video/quicktime": true,
		"audio/mp4":       true,
		"video/mp4":       true,
	}
	t.Run("arbitrary_bytes_invariants", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			head := rapid.SliceOf(rapid.Byte()).Draw(rt, "head")
			got := SniffMore(head)
			if !validOutputs[got] {
				rt.Fatalf("unexpected MIME %q", got)
			}
			if got != "" {
				if len(head) < 12 || string(head[4:8]) != "ftyp" {
					rt.Fatalf("non-ftyp head produced %q", got)
				}
				sz := binary.BigEndian.Uint32(head[:4])
				if sz < 16 || sz > 4096 || sz%4 != 0 {
					rt.Fatalf("invalid ftyp box size %d produced %q", sz, got)
				}
			}
		})
	})

	t.Run("constructed_ftyp_boxes", func(t *testing.T) {
		brandPool := []string{
			"isom", "iso2", "mp41", "mp42", "miaf", "mif1", "msf1",
			"avif", "avis", "heic", "heix", "hevc", "hevx", "heim", "heis", "hevm", "hevs",
			"qt  ", "M4A ", "M4B ",
		}
		rapid.Check(t, func(rt *rapid.T) {
			major := rapid.SampledFrom(brandPool).Draw(rt, "major")
			var minor [4]byte
			copy(minor[:], rapid.SampledFrom([]string{"\x00\x00\x00\x00", "avif", "heic", "qt  ", "M4A "}).Draw(rt, "minor"))
			nCompat := rapid.IntRange(0, 8).Draw(rt, "nCompat")
			compat := make([]string, nCompat)
			for i := range compat {
				compat[i] = rapid.SampledFrom(brandPool).Draw(rt, "compat")
			}
			trailing := rapid.SampledFrom([]string{"", "avif", "heic", "qt  ", "M4A "}).Draw(rt, "trailing")
			box := buildFTYPBox(major, minor, compat, []byte(trailing))

			want := expectedFTYPMime(major, compat)
			if got := SniffMore(box); got != want {
				rt.Fatalf("SniffMore(major=%q minor=%q compat=%v trailing=%q) = %q, want %q", major, minor, compat, trailing, got, want)
			}
		})
	})
}

func expectedFTYPMime(major string, compat []string) string {
	switch major {
	case "avif", "avis":
		return "image/avif"
	case "heic", "heix", "hevc", "hevx", "heim", "heis", "hevm", "hevs":
		return "image/heic"
	case "qt  ":
		return "video/quicktime"
	case "M4A ", "M4B ":
		return "audio/mp4"
	}
	hasHEIC := false
	for _, b := range compat {
		switch b {
		case "avif", "avis":
			return "image/avif"
		case "heic", "heix", "hevc", "hevx", "heim", "heis", "hevm", "hevs":
			hasHEIC = true
		}
	}
	if hasHEIC || major == "mif1" || major == "msf1" {
		return "image/heic"
	}
	return "video/mp4"
}
