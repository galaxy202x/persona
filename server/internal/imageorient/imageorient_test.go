package imageorient

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"testing"
)

func makeTestImage(minX, minY, w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(minX, minY, minX+w, minY+h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(minX+x, minY+y, color.RGBA{R: uint8(x + 1), G: uint8(y + 1), B: 0x55, A: 0xff})
		}
	}
	return img
}

func TestImageBoundsAndAt(t *testing.T) {
	// Non-square source with non-zero origin (2, 3) and size 4x2.
	src := makeTestImage(2, 3, 4, 2)
	tl := src.At(2, 3) // (0, 0) in source
	tr := src.At(5, 3) // (3, 0) in source
	bl := src.At(2, 4) // (0, 1) in source
	br := src.At(5, 4) // (3, 1) in source

	for _, tc := range []struct {
		name        string
		orientation int
		wantW       int
		wantH       int
		wantTL      color.Color
		wantTR      color.Color
		wantBL      color.Color
		wantBR      color.Color
	}{
		{"negative identity", -1, 4, 2, tl, tr, bl, br},
		{"zero identity", 0, 4, 2, tl, tr, bl, br},
		{"orientation 1 identity", 1, 4, 2, tl, tr, bl, br},
		{"orientation 2 flip horizontal", 2, 4, 2, tr, tl, br, bl},
		{"orientation 3 rotate 180", 3, 4, 2, br, bl, tr, tl},
		{"orientation 4 flip vertical", 4, 4, 2, bl, br, tl, tr},
		{"orientation 5 transpose", 5, 2, 4, tl, bl, tr, br},
		{"orientation 6 rotate 90 cw", 6, 2, 4, bl, tl, br, tr},
		{"orientation 7 transverse", 7, 2, 4, br, tr, bl, tl},
		{"orientation 8 rotate 90 ccw", 8, 2, 4, tr, br, tl, bl},
		{"orientation 9 out of range identity", 9, 4, 2, tl, tr, bl, br},
		{"orientation 100 out of range identity", 100, 4, 2, tl, tr, bl, br},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Image{Image: src, Orientation: tc.orientation}
			b := got.Bounds()
			if b != image.Rect(0, 0, tc.wantW, tc.wantH) {
				t.Fatalf("Bounds() = %v, want %v", b, image.Rect(0, 0, tc.wantW, tc.wantH))
			}
			if c := got.At(0, 0); c != tc.wantTL {
				t.Errorf("TL = %v, want %v", c, tc.wantTL)
			}
			if c := got.At(tc.wantW-1, 0); c != tc.wantTR {
				t.Errorf("TR = %v, want %v", c, tc.wantTR)
			}
			if c := got.At(0, tc.wantH-1); c != tc.wantBL {
				t.Errorf("BL = %v, want %v", c, tc.wantBL)
			}
			if c := got.At(tc.wantW-1, tc.wantH-1); c != tc.wantBR {
				t.Errorf("BR = %v, want %v", c, tc.wantBR)
			}
			if !got.Opaque() {
				t.Error("Opaque() = false, want true for opaque RGBA")
			}
		})
	}
}

func buildEXIFPayload(order binary.ByteOrder, orientation uint16) []byte {
	buf := make([]byte, 6+8+2+12+4)
	copy(buf[:6], "Exif\x00\x00")
	tiff := buf[6:]
	if order == binary.LittleEndian {
		copy(tiff[:2], "II")
	} else {
		copy(tiff[:2], "MM")
	}
	order.PutUint16(tiff[2:4], 42)
	order.PutUint32(tiff[4:8], 8) // IFD0 offset
	ifd := tiff[8:]
	order.PutUint16(ifd[0:2], 1)      // 1 entry
	order.PutUint16(ifd[2:4], 0x0112) // Orientation tag
	order.PutUint16(ifd[4:6], 3)      // SHORT
	order.PutUint32(ifd[6:10], 1)     // count = 1
	order.PutUint16(ifd[10:12], orientation)
	return buf
}

func buildJPEGWithAPP1(segments ...[]byte) []byte {
	var out bytes.Buffer
	out.Write([]byte{0xff, 0xd8}) // SOI
	for _, seg := range segments {
		out.Write([]byte{0xff, 0xe1}) // APP1
		var ln [2]byte
		binary.BigEndian.PutUint16(ln[:], uint16(len(seg)+2))
		out.Write(ln[:])
		out.Write(seg)
	}
	out.Write([]byte{0xff, 0xda, 0x00, 0x02, 0xff, 0xd9}) // SOS + EOI
	return out.Bytes()
}

func TestEXIFAndJPEG(t *testing.T) {
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		for orient := uint16(1); orient <= 8; orient++ {
			exif := buildEXIFPayload(order, orient)
			if got := EXIF(exif); got != int(orient) {
				t.Fatalf("EXIF(%v, %d) = %d", order, orient, got)
			}
			jpg := buildJPEGWithAPP1([]byte("http://ns.adobe.com/xap/1.0/\x00<xmp/>"), exif)
			if got := JPEG(bytes.NewReader(jpg), int64(len(jpg))); got != int(orient) {
				t.Fatalf("JPEG(%v, %d) = %d", order, orient, got)
			}
		}
		if got := EXIF(buildEXIFPayload(order, 0)); got != 0 {
			t.Errorf("EXIF orient 0 = %d, want 0", got)
		}
		if got := EXIF(buildEXIFPayload(order, 9)); got != 0 {
			t.Errorf("EXIF orient 9 = %d, want 0", got)
		}
	}

	// Non-JPEG, truncated limit, and corrupt EXIF default to identity (1).
	if got := JPEG(bytes.NewReader([]byte("not a jpeg")), 64); got != 1 {
		t.Errorf("non-JPEG = %d, want 1", got)
	}
	jpg := buildJPEGWithAPP1(buildEXIFPayload(binary.BigEndian, 6))
	if got := JPEG(bytes.NewReader(jpg), 10); got != 1 {
		t.Errorf("truncated limit = %d, want 1", got)
	}
}
