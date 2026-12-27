package agents

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"slices"

	"golang.org/x/image/bmp"
)

// Favicons (.ico) are a common avatar for a web-backed agent. Browsers draw them, but not every client decoder does and
// they often hold several sizes, so the hub serves the largest frame as a PNG: a PNG frame is passed through, a DIB
// frame (24 or 32 bits with its AND mask, or a paletted one) is decoded and encoded again.

var errICO = errors.New("agents: unsupported .ico avatar")

func isICOType(ctype string) bool {
	switch ctype {
	case "image/x-icon", "image/vnd.microsoft.icon", "image/ico", "image/icon":
		return true
	}
	return false
}

// looksLikeICO is the ICONDIR header: reserved 0, type 1 (icon), at least one image.
func looksLikeICO(data []byte) bool {
	return len(data) >= 6 && data[0] == 0 && data[1] == 0 && data[2] == 1 && data[3] == 0 && (data[4] != 0 || data[5] != 0)
}

var pngSignature = []byte("\x89PNG\r\n\x1a\n")

// icoToPNG answers the best valid frame of an .ico file as PNG bytes, preferring larger
// dimensions and higher bit depth and falling back to smaller valid frames if a larger
// frame is corrupt or unsupported.
func icoToPNG(data []byte) ([]byte, error) {
	if !looksLikeICO(data) {
		return nil, errICO
	}
	count := int(binary.LittleEndian.Uint16(data[4:6]))
	if len(data) < 6+16*count {
		return nil, errICO
	}
	type candidate struct {
		area  int
		bpp   int
		frame []byte
	}
	candidates := make([]candidate, 0, count)
	for i := range count {
		e := data[6+16*i:]
		size := uint64(binary.LittleEndian.Uint32(e[8:12]))
		off := uint64(binary.LittleEndian.Uint32(e[12:16]))
		if size == 0 || off > uint64(len(data)) || size > uint64(len(data))-off {
			continue
		}
		frame := data[off : off+size]
		w, h := int(e[0]), int(e[1])
		if w == 0 {
			w = 256
		}
		if h == 0 {
			h = 256
		}
		bpp := int(binary.LittleEndian.Uint16(e[6:8]))
		if bpp == 0 {
			if bytes.HasPrefix(frame, pngSignature) {
				bpp = 32
			} else if len(frame) >= 40 {
				bpp = int(binary.LittleEndian.Uint16(frame[14:16]))
			}
		}
		candidates = append(candidates, candidate{area: w * h, bpp: bpp, frame: frame})
	}
	slices.SortStableFunc(candidates, func(a, b candidate) int {
		if c := cmp.Compare(b.area, a.area); c != 0 {
			return c
		}
		return cmp.Compare(b.bpp, a.bpp)
	})
	for _, cand := range candidates {
		if bytes.HasPrefix(cand.frame, pngSignature) {
			cfg, err := png.DecodeConfig(bytes.NewReader(cand.frame))
			if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 1024 || cfg.Height > 1024 {
				continue
			}
			if _, err := png.Decode(bytes.NewReader(cand.frame)); err != nil {
				continue
			}
			return cand.frame, nil
		}
		img, err := decodeICODIB(cand.frame)
		if err != nil {
			continue
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			continue
		}
		return buf.Bytes(), nil
	}
	return nil, errICO
}

// decodeICODIB decodes one DIB frame: a BITMAPINFOHEADER whose height counts the XOR image and the AND mask together.
func decodeICODIB(dib []byte) (image.Image, error) {
	if len(dib) < 40 {
		return nil, errICO
	}
	rawHdr := binary.LittleEndian.Uint32(dib[0:4])
	w := int(int32(binary.LittleEndian.Uint32(dib[4:8])))
	rawH := int(int32(binary.LittleEndian.Uint32(dib[8:12])))
	bpp := int(binary.LittleEndian.Uint16(dib[14:16]))
	compression := binary.LittleEndian.Uint32(dib[16:20])
	if rawHdr < 40 || uint64(rawHdr) > uint64(len(dib)) || w <= 0 || rawH <= 0 || rawH%2 != 0 || compression != 0 {
		return nil, errICO
	}
	hdr := int(rawHdr)
	h := rawH / 2
	if w > 1024 || h > 1024 {
		return nil, errICO
	}
	if bpp != 24 && bpp != 32 {
		return decodePalettedDIB(dib, hdr, h)
	}
	stride := (w*bpp/8 + 3) &^ 3
	maskStride := ((w + 31) / 32) * 4
	pix := dib[hdr:]
	if len(pix) < stride*h {
		return nil, errICO
	}
	mask := pix[stride*h:]
	hasMask := len(mask) >= maskStride*h
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	anyAlpha := false
	if bpp == 32 {
		for i := 3; i < stride*h; i += 4 {
			if pix[i] != 0 {
				anyAlpha = true
				break
			}
		}
	}
	for y := range h {
		row := pix[(h-1-y)*stride:] // bottom-up
		for x := range w {
			var c color.NRGBA
			if bpp == 32 {
				p := row[x*4:]
				c = color.NRGBA{R: p[2], G: p[1], B: p[0], A: p[3]}
				if !anyAlpha {
					c.A = 0xFF
				}
			} else {
				p := row[x*3:]
				c = color.NRGBA{R: p[2], G: p[1], B: p[0], A: 0xFF}
			}
			if hasMask && (bpp == 24 || !anyAlpha) {
				m := mask[(h-1-y)*maskStride:]
				if m[x/8]&(0x80>>(x%8)) != 0 {
					c.A = 0
				}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img, nil
}

// decodePalettedDIB lends a paletted frame a BMP file header (with the height halved, so the mask is left out) and
// lets the bmp package read it; such old icons are opaque.
func decodePalettedDIB(dib []byte, hdr, h int) (image.Image, error) {
	bpp := int(binary.LittleEndian.Uint16(dib[14:16]))
	if bpp != 1 && bpp != 4 && bpp != 8 {
		return nil, errICO
	}
	maxColors := 1 << bpp
	rawColors := binary.LittleEndian.Uint32(dib[32:36])
	if rawColors > uint32(maxColors) {
		return nil, errICO
	}
	colors := int(rawColors)
	if colors == 0 {
		colors = maxColors
	}
	if colors*4 > len(dib)-hdr {
		return nil, errICO
	}
	frame := append([]byte(nil), dib...)
	binary.LittleEndian.PutUint32(frame[8:12], uint32(h))
	file := make([]byte, 14, 14+len(frame))
	file[0], file[1] = 'B', 'M'
	binary.LittleEndian.PutUint32(file[2:6], uint32(14+len(frame)))
	binary.LittleEndian.PutUint32(file[10:14], uint32(14+hdr+colors*4))
	img, err := bmp.Decode(bytes.NewReader(append(file, frame...)))
	if err != nil {
		return nil, errICO
	}
	return img, nil
}
