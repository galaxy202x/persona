package main

// Generates the original icon for doubao-asr: a rounded-square dark
// background with a microphone and sound-wave bars, drawn from flat
// geometric shapes. It depicts no existing character and is not the mark of
// any external service.
import (
	"image"
	"image/color"
	"image/png"
	"os"
)

func main() {
	const S = 512
	img := image.NewRGBA(image.Rect(0, 0, S, S))
	bg := color.RGBA{R: 16, G: 26, B: 48, A: 255}
	teal := color.RGBA{R: 45, G: 212, B: 191, A: 255}
	tealDim := color.RGBA{R: 20, G: 120, B: 116, A: 255}
	white := color.RGBA{R: 236, G: 244, B: 255, A: 255}

	radius := 110
	for y := 0; y < S; y++ {
		for x := 0; x < S; x++ {
			if insideRoundRect(x, y, S, radius) {
				img.Set(x, y, bg)
			}
		}
	}

	// Equalizer bars on both sides of the microphone.
	bars := []struct {
		cx, h int
		c     color.Color
	}{
		{112, 70, tealDim},
		{152, 112, teal},
		{360, 112, teal},
		{400, 70, tealDim},
	}
	for _, b := range bars {
		fillRoundRect(img, b.cx-12, 256-b.h/2, b.cx+12, 256+b.h/2, 12, b.c)
	}

	// Microphone capsule.
	fillRoundRect(img, 218, 126, 294, 282, 38, white)
	// Cradle arc: thick line approximated by a stroked lower U.
	drawArc(img, 256, 214, 78, 120, 16, teal)
	// Stem and base.
	drawThickLine(img, 256, 330, 256, 382, 16, teal)
	drawThickLine(img, 216, 382, 296, 382, 16, teal)

	// Transcript lines at the bottom.
	fillRoundRect(img, 132, 424, 380, 440, 8, color.RGBA{R: 120, G: 170, B: 190, A: 255})
	fillRoundRect(img, 172, 452, 340, 466, 7, color.RGBA{R: 90, G: 130, B: 150, A: 255})

	f, err := os.Create(os.Args[1])
	if err != nil {
		panic(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		panic(err)
	}
}

func insideRoundRect(x, y, s, r int) bool {
	if x < r && y < r {
		return (x-r)*(x-r)+(y-r)*(y-r) <= r*r
	}
	if x >= s-r && y < r {
		return (x-(s-r-1))*(x-(s-r-1))+(y-r)*(y-r) <= r*r
	}
	if x < r && y >= s-r {
		return (x-r)*(x-r)+(y-(s-r-1))*(y-(s-r-1)) <= r*r
	}
	if x >= s-r && y >= s-r {
		return (x-(s-r-1))*(x-(s-r-1))+(y-(s-r-1))*(y-(s-r-1)) <= r*r
	}
	return true
}

func fillRoundRect(img *image.RGBA, x0, y0, x1, y1, r int, c color.Color) {
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			cx, cy := x, y
			if x < x0+r && y < y0+r {
				cx, cy = x0+r, y0+r
			} else if x >= x1-r && y < y0+r {
				cx, cy = x1-r-1, y0+r
			} else if x < x0+r && y >= y1-r {
				cx, cy = x0+r, y1-r-1
			} else if x >= x1-r && y >= y1-r {
				cx, cy = x1-r-1, y1-r-1
			}
			dx, dy := x-cx, y-cy
			if dx*dx+dy*dy <= r*r {
				img.Set(x, y, c)
			}
		}
	}
}

func fillCircle(img *image.RGBA, cx, cy, r int, c color.Color) {
	for y := cy - r; y <= cy+r; y++ {
		for x := cx - r; x <= cx+r; x++ {
			dx, dy := x-cx, y-cy
			if dx*dx+dy*dy <= r*r {
				img.Set(x, y, c)
			}
		}
	}
}

func drawThickLine(img *image.RGBA, x0, y0, x1, y1, w int, c color.Color) {
	steps := 200
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		x := int(float64(x0) + t*float64(x1-x0))
		y := int(float64(y0) + t*float64(y1-y0))
		fillCircle(img, x, y, w/2, c)
	}
}

// drawArc paints the lower U-shaped cradle arc: an ellipse ring centered at
// (cx, cy) with horizontal radius rx and vertical radius ry, restricted to
// the lower half.
func drawArc(img *image.RGBA, cx, cy, rx, ry, w int, c color.Color) {
	for y := cy; y <= cy+ry+w; y++ {
		for x := cx - rx - w; x <= cx+rx+w; x++ {
			dx := float64(x-cx) / float64(rx)
			dy := float64(y-cy) / float64(ry)
			if dx*dx+dy*dy <= 1.0+float64(w)/float64(minInt(rx, ry)) &&
				dx*dx+dy*dy >= 1.0-float64(w)/float64(minInt(rx, ry)) {
				img.Set(x, y, c)
			}
		}
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
