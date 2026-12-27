package lookmedia

import (
	"bytes"
	"image"
	"image/color"
	"testing"

	"pgregory.net/rapid"
)

func TestQuantizeSharedPalettePreservesOpaqueAlphaAndExactColors(t *testing.T) {
	f0 := image.NewRGBA(image.Rect(0, 0, 64, 64))
	f1 := image.NewRGBA(image.Rect(0, 0, 64, 64))
	white := color.RGBA{255, 255, 255, 255}
	red := color.RGBA{220, 40, 40, 255}
	green := color.RGBA{40, 200, 60, 255}
	for y := range 64 {
		for x := range 64 {
			if x < 32 {
				f0.SetRGBA(x, y, white)
			} else {
				f0.SetRGBA(x, y, red)
			}
			f1.SetRGBA(x, y, green)
		}
	}

	frames := []Frame{NewFrame(f0, 120), NewFrame(f1, 120)}
	palFrames := quantizeSharedPalette(frames)
	if len(palFrames) != 2 {
		t.Fatalf("quantizeSharedPalette returned %d frames, want 2", len(palFrames))
	}
	if !palFrames[0].Opaque() || !palFrames[1].Opaque() {
		t.Fatalf("opaque input frames became non-opaque after quantization: pal=%v", palFrames[0].Palette)
	}

	raw, err := EncodeAPNGPaletted(frames)
	if err != nil {
		t.Fatalf("EncodeAPNGPaletted: %v", err)
	}
	anim, err := Decode(raw)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got := anim.Frames()[0].Image().RGBAAt(8, 8); got != white {
		t.Fatalf("frame 0 white pixel = %v, want %v", got, white)
	}
	if got := anim.Frames()[0].Image().RGBAAt(48, 8); got != red {
		t.Fatalf("frame 0 red pixel = %v, want %v", got, red)
	}
	if got := anim.Frames()[1].Image().RGBAAt(8, 8); got != green {
		t.Fatalf("frame 1 green pixel = %v, want %v", got, green)
	}
}

func TestQuantizeSharedPaletteRespectsSubImageBoundsAndStride(t *testing.T) {
	atlas := image.NewRGBA(image.Rect(0, 0, 128, 128))
	want0 := color.RGBA{40, 140, 220, 255}
	want1 := color.RGBA{230, 180, 30, 255}
	poison := color.RGBA{250, 10, 10, 255}
	for y := range 128 {
		for x := range 128 {
			atlas.SetRGBA(x, y, poison)
		}
	}
	for y := 32; y < 96; y++ {
		for x := 40; x < 104; x++ {
			atlas.SetRGBA(x, y, want0)
		}
	}
	atlas2 := image.NewRGBA(image.Rect(0, 0, 128, 128))
	for y := range 128 {
		for x := range 128 {
			if x < 64 && y < 64 {
				atlas2.SetRGBA(x, y, want1)
			} else {
				atlas2.SetRGBA(x, y, poison)
			}
		}
	}

	subNonZero := atlas.SubImage(image.Rect(40, 32, 104, 96)).(*image.RGBA)
	subOrigin := atlas2.SubImage(image.Rect(0, 0, 64, 64)).(*image.RGBA)

	palFrames := quantizeSharedPalette([]Frame{NewFrame(subNonZero, 100), NewFrame(subOrigin, 100)})
	for y := range 64 {
		for x := range 64 {
			got0 := color.RGBAModel.Convert(palFrames[0].At(x, y)).(color.RGBA)
			if got0 != want0 {
				t.Fatalf("non-zero subimage (%d,%d) = %v, want %v", x, y, got0, want0)
			}
			got1 := color.RGBAModel.Convert(palFrames[1].At(x, y)).(color.RGBA)
			if got1 != want1 {
				t.Fatalf("origin subimage (%d,%d) = %v, want %v", x, y, got1, want1)
			}
		}
	}
	for _, c := range palFrames[0].Palette {
		if color.RGBAModel.Convert(c).(color.RGBA) == poison {
			t.Fatalf("out-of-bounds poison pixel leaked into shared palette: %v", palFrames[0].Palette)
		}
	}
}

func TestQuantizeSharedPaletteNoCacheAliasingBetweenOpaqueAndTranslucent(t *testing.T) {
	// Translucent (255, 255, 255, 248) and opaque (255, 255, 255, 255) share top-5-bit channels
	// (248 = 0xF8, 255 & 0xF8 = 248). Pixel scan order must not alias opaque pixels onto translucent alpha.
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	translucent := color.NRGBA{255, 255, 255, 248}
	opaque := color.NRGBA{255, 255, 255, 255}
	for y := range 64 {
		for x := range 64 {
			if y == 0 && x == 0 {
				img.Set(x, y, translucent)
			} else {
				img.Set(x, y, opaque)
			}
		}
	}

	palFrames := quantizeSharedPalette([]Frame{NewFrame(img, 100)})
	gotOpaque := color.NRGBAModel.Convert(palFrames[0].At(1, 0)).(color.NRGBA)
	if gotOpaque != opaque {
		t.Fatalf("opaque pixel aliased to %v, want %v", gotOpaque, opaque)
	}
	gotTrans := color.NRGBAModel.Convert(palFrames[0].At(0, 0)).(color.NRGBA)
	if gotTrans != translucent {
		t.Fatalf("translucent pixel = %v, want %v", gotTrans, translucent)
	}
}

func TestQuantizeSharedPaletteDeterministic(t *testing.T) {
	f0 := image.NewRGBA(image.Rect(0, 0, 64, 64))
	f1 := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			f0.SetRGBA(x, y, color.RGBA{uint8((x * 7) % 256), uint8((y * 11) % 256), uint8(((x + y) * 5) % 256), 255})
			f1.SetRGBA(x, y, color.RGBA{uint8((y * 13) % 256), uint8((x * 3) % 256), uint8(((x ^ y) * 9) % 256), 255})
		}
	}
	frames := []Frame{NewFrame(f0, 100), NewFrame(f1, 100)}
	first, err := EncodeAPNGPaletted(frames)
	if err != nil {
		t.Fatalf("EncodeAPNGPaletted: %v", err)
	}
	for i := range 10 {
		again, err := EncodeAPNGPaletted(frames)
		if err != nil {
			t.Fatalf("iteration %d: %v", i, err)
		}
		if !bytes.Equal(first, again) {
			t.Fatalf("EncodeAPNGPaletted produced non-deterministic bytes on iteration %d", i)
		}
	}
}

func TestQuantizeSharedPaletteRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		w := rapid.IntRange(2, 16).Draw(t, "w")
		h := rapid.IntRange(2, 16).Draw(t, "h")
		padX := rapid.IntRange(0, 8).Draw(t, "padX")
		padY := rapid.IntRange(0, 8).Draw(t, "padY")
		offX := rapid.IntRange(0, padX).Draw(t, "offX")
		offY := rapid.IntRange(0, padY).Draw(t, "offY")
		numFrames := rapid.IntRange(1, 3).Draw(t, "frames")
		numColors := rapid.IntRange(1, 8).Draw(t, "colors")
		allowTrans := rapid.Bool().Draw(t, "allowTrans")

		colors := make([]color.NRGBA, numColors)
		for i := range colors {
			a := uint8(255)
			if allowTrans && rapid.Bool().Draw(t, "is_trans") {
				a = rapid.SampledFrom([]uint8{0, 64, 128, 248, 252, 255}).Draw(t, "alpha")
			}
			colors[i] = color.NRGBA{
				R: uint8(rapid.IntRange(0, 255).Draw(t, "r")),
				G: uint8(rapid.IntRange(0, 255).Draw(t, "g")),
				B: uint8(rapid.IntRange(0, 255).Draw(t, "b")),
				A: a,
			}
		}

		frames := make([]Frame, numFrames)
		allOpaque := true
		for fi := range numFrames {
			atlas := image.NewRGBA(image.Rect(0, 0, w+padX, h+padY))
			// Fill entire backing atlas with a distinct poison color outside the sub-image.
			for y := range h + padY {
				for x := range w + padX {
					atlas.SetRGBA(x, y, color.RGBA{1, 254, 127, 255})
				}
			}
			for y := range h {
				for x := range w {
					c := colors[rapid.IntRange(0, numColors-1).Draw(t, "cidx")]
					if c.A < 255 {
						allOpaque = false
					}
					atlas.Set(offX+x, offY+y, c)
				}
			}
			sub := atlas.SubImage(image.Rect(offX, offY, offX+w, offY+h)).(*image.RGBA)
			frames[fi] = NewFrame(sub, 100)
		}

		got1 := quantizeSharedPalette(frames)
		got2 := quantizeSharedPalette(frames)
		if len(got1) != numFrames {
			t.Fatalf("got %d frames, want %d", len(got1), numFrames)
		}
		if len(got1[0].Palette) == 0 || len(got1[0].Palette) > 256 {
			t.Fatalf("invalid palette length %d", len(got1[0].Palette))
		}
		if allOpaque && !got1[0].Opaque() {
			t.Fatalf("all-opaque frames produced non-opaque palette: %v", got1[0].Palette)
		}
		for fi := range numFrames {
			if got1[fi].Bounds() != image.Rect(0, 0, w, h) {
				t.Fatalf("frame %d bounds = %v, want %v", fi, got1[fi].Bounds(), image.Rect(0, 0, w, h))
			}
			if !bytes.Equal(got1[fi].Pix, got2[fi].Pix) {
				t.Fatalf("frame %d non-deterministic quantization", fi)
			}
			src := frames[fi].img
			sb := src.Bounds()
			for y := range h {
				for x := range w {
					sa := src.RGBAAt(sb.Min.X+x, sb.Min.Y+y).A
					ga := color.NRGBAModel.Convert(got1[fi].At(x, y)).(color.NRGBA).A
					if sa == 0 && ga != 0 {
						t.Fatalf("frame %d (%d,%d): transparent pixel mapped to alpha=%d", fi, x, y, ga)
					}
					if sa == 255 && ga != 255 {
						t.Fatalf("frame %d (%d,%d): opaque pixel mapped to alpha=%d", fi, x, y, ga)
					}
				}
			}
		}
	})
}
