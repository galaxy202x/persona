package agents

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"testing"

	"pgregory.net/rapid"
)

type icoEntrySpec struct {
	w, h  byte
	bpp   uint16
	frame []byte
	// badOffset, when non-zero, overrides the computed offset to test out-of-bounds directory entries.
	badOffset uint32
	badSize   uint32
}

func buildMultiICO(entries []icoEntrySpec) []byte {
	headerLen := 6 + 16*len(entries)
	dir := make([]byte, headerLen)
	binary.LittleEndian.PutUint16(dir[0:2], 0)
	binary.LittleEndian.PutUint16(dir[2:4], 1)
	binary.LittleEndian.PutUint16(dir[4:6], uint16(len(entries)))

	var body bytes.Buffer
	for i, e := range entries {
		off := uint32(headerLen + body.Len())
		sz := uint32(len(e.frame))
		if e.badOffset != 0 {
			off = e.badOffset
		}
		if e.badSize != 0 {
			sz = e.badSize
		}
		ent := dir[6+16*i:]
		ent[0] = e.w
		ent[1] = e.h
		binary.LittleEndian.PutUint16(ent[4:6], 1)
		binary.LittleEndian.PutUint16(ent[6:8], e.bpp)
		binary.LittleEndian.PutUint32(ent[8:12], sz)
		binary.LittleEndian.PutUint32(ent[12:16], off)
		body.Write(e.frame)
	}
	return append(dir, body.Bytes()...)
}

func solidPNG(t testing.TB, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func solidDIB32(w, h int, c color.NRGBA) []byte {
	hdr := make([]byte, 40)
	binary.LittleEndian.PutUint32(hdr[0:4], 40)
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(w))
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(h*2))
	binary.LittleEndian.PutUint16(hdr[12:14], 1)
	binary.LittleEndian.PutUint16(hdr[14:16], 32)
	px := make([]byte, w*h*4)
	for i := 0; i < len(px); i += 4 {
		px[i] = c.B
		px[i+1] = c.G
		px[i+2] = c.R
		px[i+3] = c.A
	}
	maskStride := ((w + 31) / 32) * 4
	mask := make([]byte, maskStride*h)
	return append(append(hdr, px...), mask...)
}

func solidDIB24(w, h int, c color.NRGBA) []byte {
	hdr := make([]byte, 40)
	binary.LittleEndian.PutUint32(hdr[0:4], 40)
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(w))
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(h*2))
	binary.LittleEndian.PutUint16(hdr[12:14], 1)
	binary.LittleEndian.PutUint16(hdr[14:16], 24)
	stride := (w*3 + 3) &^ 3
	px := make([]byte, stride*h)
	for y := range h {
		for x := range w {
			off := y*stride + x*3
			px[off] = c.B
			px[off+1] = c.G
			px[off+2] = c.R
		}
	}
	maskStride := ((w + 31) / 32) * 4
	mask := make([]byte, maskStride*h)
	return append(append(hdr, px...), mask...)
}

func TestICOToPNGSelectionFallbackAndValidation(t *testing.T) {
	red := color.NRGBA{R: 0xEE, G: 0x22, B: 0x11, A: 0xFF}
	green := color.NRGBA{R: 0x11, G: 0xDD, B: 0x22, A: 0xFF}
	blue := color.NRGBA{R: 0x11, G: 0x44, B: 0xEE, A: 0xFF}

	t.Run("prefers higher bit depth on equal dimensions", func(t *testing.T) {
		ico := buildMultiICO([]icoEntrySpec{
			{w: 4, h: 4, bpp: 24, frame: solidDIB24(4, 4, red)},
			{w: 4, h: 4, bpp: 32, frame: solidDIB32(4, 4, green)},
		})
		out, err := icoToPNG(ico)
		if err != nil {
			t.Fatalf("icoToPNG: %v", err)
		}
		img, err := png.Decode(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("png.Decode: %v", err)
		}
		r, g, b, _ := img.At(0, 0).RGBA()
		if g>>8 != uint32(green.G) || r>>8 != uint32(green.R) || b>>8 != uint32(green.B) {
			t.Fatalf("picked wrong equal-size frame: got rgb(%x,%x,%x), want green(%x,%x,%x)", r>>8, g>>8, b>>8, green.R, green.G, green.B)
		}
	})

	t.Run("PNG entry with zero directory bpp beats lower-bpp equal-size DIB", func(t *testing.T) {
		pngBytes := solidPNG(t, 4, 4, blue)
		ico := buildMultiICO([]icoEntrySpec{
			{w: 4, h: 4, bpp: 24, frame: solidDIB24(4, 4, red)},
			{w: 4, h: 4, bpp: 0, frame: pngBytes},
		})
		out, err := icoToPNG(ico)
		if err != nil {
			t.Fatalf("icoToPNG: %v", err)
		}
		if !bytes.Equal(out, pngBytes) {
			t.Fatalf("expected valid PNG frame to win equal-size tie over 24-bit DIB")
		}
	})

	t.Run("falls back to next valid frame when largest frame is corrupt or out-of-bounds", func(t *testing.T) {
		validPNG := solidPNG(t, 4, 4, green)
		cases := []struct {
			name string
			bad  icoEntrySpec
		}{
			{
				name: "out-of-bounds directory offset",
				bad:  icoEntrySpec{w: 16, h: 16, bpp: 32, frame: []byte{1, 2, 3}, badOffset: 999999, badSize: 100},
			},
			{
				name: "truncated PNG magic only",
				bad:  icoEntrySpec{w: 16, h: 16, bpp: 32, frame: []byte("\x89PNG\r\n\x1a\ntruncated")},
			},
			{
				name: "corrupt DIB header",
				bad:  icoEntrySpec{w: 16, h: 16, bpp: 32, frame: make([]byte, 40)},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ico := buildMultiICO([]icoEntrySpec{
					tc.bad,
					{w: 4, h: 4, bpp: 32, frame: validPNG},
				})
				out, err := icoToPNG(ico)
				if err != nil {
					t.Fatalf("icoToPNG failed instead of falling back: %v", err)
				}
				if !bytes.Equal(out, validPNG) {
					t.Fatalf("fallback returned unexpected PNG bytes")
				}
			})
		}
	})

	t.Run("rejects truncated PNG payload with only magic header", func(t *testing.T) {
		ico := buildMultiICO([]icoEntrySpec{
			{w: 8, h: 8, bpp: 32, frame: []byte("\x89PNG\r\n\x1a\nnot-a-valid-png")},
		})
		if out, err := icoToPNG(ico); err == nil {
			t.Fatalf("accepted malformed PNG frame (%d bytes), want error", len(out))
		}
	})

	t.Run("rejects oversized PNG frame above 1024px limit", func(t *testing.T) {
		oversized := solidPNG(t, 1025, 1, red)
		ico := buildMultiICO([]icoEntrySpec{
			{w: 0, h: 1, bpp: 32, frame: oversized},
		})
		if out, err := icoToPNG(ico); err == nil {
			t.Fatalf("accepted oversized 1025x1 PNG frame (%d bytes), want error", len(out))
		}
	})

	t.Run("rejects DIB with odd biHeight", func(t *testing.T) {
		dib := solidDIB32(2, 2, red)
		binary.LittleEndian.PutUint32(dib[8:12], 5) // odd XOR+AND height
		ico := buildMultiICO([]icoEntrySpec{
			{w: 2, h: 2, bpp: 32, frame: dib},
		})
		if out, err := icoToPNG(ico); err == nil {
			t.Fatalf("accepted DIB with odd biHeight=5 (%d bytes), want error", len(out))
		}
	})
}

func TestRapidICOToPNGSelectsBestValidFrame(t *testing.T) {
	palette := []color.NRGBA{
		{R: 0xE0, G: 0x10, B: 0x10, A: 0xFF},
		{R: 0x10, G: 0xD0, B: 0x20, A: 0xFF},
		{R: 0x20, G: 0x40, B: 0xE0, A: 0xFF},
		{R: 0xD0, G: 0xA0, B: 0x10, A: 0xFF},
	}

	rapid.Check(t, func(rt *rapid.T) {
		nValid := rapid.IntRange(1, 4).Draw(rt, "n_valid")
		var entries []icoEntrySpec
		bestArea, bestBPP := -1, -1
		var wantColor color.NRGBA

		for i := range nValid {
			dim := rapid.SampledFrom([]int{2, 4, 8}).Draw(rt, "dim")
			bppChoice := rapid.SampledFrom([]int{24, 32}).Draw(rt, "bpp")
			c := palette[i%len(palette)]
			var frame []byte
			var dirBPP uint16
			if bppChoice == 32 && rapid.Bool().Draw(rt, "as_png") {
				frame = solidPNG(t, dim, dim, c)
				if rapid.Bool().Draw(rt, "zero_dir_bpp") {
					dirBPP = 0
				} else {
					dirBPP = 32
				}
			} else if bppChoice == 32 {
				frame = solidDIB32(dim, dim, c)
				dirBPP = 32
			} else {
				frame = solidDIB24(dim, dim, c)
				dirBPP = 24
			}
			entries = append(entries, icoEntrySpec{
				w:     byte(dim),
				h:     byte(dim),
				bpp:   dirBPP,
				frame: frame,
			})
			area := dim * dim
			if area > bestArea || (area == bestArea && bppChoice > bestBPP) {
				bestArea, bestBPP = area, bppChoice
				wantColor = c
			}
		}

		// Inject a larger corrupt frame at a random position to verify fallback.
		if rapid.Bool().Draw(rt, "add_corrupt_large") {
			corrupt := icoEntrySpec{w: 32, h: 32, bpp: 32, frame: []byte("\x89PNG\r\n\x1a\nbroken")}
			pos := rapid.IntRange(0, len(entries)).Draw(rt, "corrupt_pos")
			entries = append(entries[:pos], append([]icoEntrySpec{corrupt}, entries[pos:]...)...)
		}

		out, err := icoToPNG(buildMultiICO(entries))
		if err != nil {
			rt.Fatalf("icoToPNG failed with %d valid frames: %v", nValid, err)
		}
		img, err := png.Decode(bytes.NewReader(out))
		if err != nil {
			rt.Fatalf("icoToPNG produced invalid PNG: %v", err)
		}
		r, g, b, _ := img.At(0, 0).RGBA()
		if uint8(r>>8) != wantColor.R || uint8(g>>8) != wantColor.G || uint8(b>>8) != wantColor.B {
			rt.Fatalf("selected pixel (%x,%x,%x), want (%x,%x,%x)", r>>8, g>>8, b>>8, wantColor.R, wantColor.G, wantColor.B)
		}
	})
}
