package diagramimage

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
	"pgregory.net/rapid"
)

type countingFace struct {
	font.Face
	glyphs int
}

func (c *countingFace) Glyph(dot fixed.Point26_6, r rune) (image.Rectangle, image.Image, image.Point, fixed.Int26_6, bool) {
	c.glyphs++
	return c.Face.Glyph(dot, r)
}

func (c *countingFace) GlyphAdvance(r rune) (fixed.Int26_6, bool) {
	c.glyphs++
	return c.Face.GlyphAdvance(r)
}

func TestRenderPNGRejectsTinyViewBoxInsteadOfPanicking(t *testing.T) {
	for _, vb := range [][]float64{
		{0, 0, 1e-308, 1e-308},
		{0, 0, 1e-9, 1e-9},
		{0, 0, 1e-4, 100},
		{0, 0, 100, 1e-4},
	} {
		d := &wire.Component{
			Type:    wire.ComponentDiagram,
			ViewBox: vb,
			DiagramNodes: []wire.DiagramNode{
				{Kind: wire.DiagramNodeKindRect, X: fnum(0), Y: fnum(0), W: fnum(vb[2]), H: fnum(vb[3]), FillColor: fcolor("blue")},
			},
		}
		_, err := RenderPNG(d, Options{FontPath: "/nonexistent/no-font.ttf"})
		if !errors.Is(err, ErrInvalidDiagram) {
			t.Fatalf("RenderPNG(viewBox=%v) err=%v, want ErrInvalidDiagram", vb, err)
		}
	}
}

func TestRenderPNGHandlesNonFiniteAndHugeDefaultFontSize(t *testing.T) {
	d := &wire.Component{
		Type:    wire.ComponentDiagram,
		ViewBox: []float64{0, 0, 200, 100},
		DiagramNodes: []wire.DiagramNode{
			{Kind: wire.DiagramNodeKindRect, X: fnum(10), Y: fnum(10), W: fnum(60), H: fnum(40), FillColor: fcolor("blue")},
			{Kind: wire.DiagramNodeKindText, X: fnum(40), Y: fnum(35), Text: fstr("hi")},
		},
	}
	fontPath := FindFont()
	for _, sz := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 1e9} {
		out, err := RenderPNG(d, Options{
			TargetWidth:     200,
			MaxHeight:       200,
			DefaultFontSize: sz,
			FontPath:        fontPath,
		})
		if err != nil {
			t.Fatalf("RenderPNG(DefaultFontSize=%v) err=%v", sz, err)
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("DecodeConfig(DefaultFontSize=%v) err=%v", sz, err)
		}
		if cfg.Width != 200 || cfg.Height != 100 {
			t.Fatalf("RenderPNG(DefaultFontSize=%v) dims=%dx%d, want 200x100", sz, cfg.Width, cfg.Height)
		}
	}
}

func TestNumAndLoadFaceRejectNonFiniteAndHugeValues(t *testing.T) {
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if got := num(v); got != "0" {
			t.Fatalf("num(%v) = %q, want %q", v, got, "0")
		}
	}
	fontPath := FindFont()
	if fontPath == "" {
		fontPath = "/nonexistent/no-font.ttf"
	}
	for _, sz := range []float64{0, -10, math.NaN(), math.Inf(1), math.Inf(-1), maxFontPx + 1} {
		if face, ok := loadFace(fontPath, sz); ok || face != nil {
			if face != nil {
				_ = face.Close()
			}
			t.Fatalf("loadFace(%q, %v) succeeded: ok=%v", fontPath, sz, ok)
		}
	}
}

func TestDrawTextsSkipsOutOfRangeCoordsThatWouldOverflowFixedPoint(t *testing.T) {
	// 2^32 / 64 = 67,108,864 pixels overflows fixed.Int26_6 on wrap-around.
	const scale = 1400.0
	wrapX := float64(int64(1)<<32) / (64.0 * scale)
	canvas := image.NewNRGBA(image.Rect(0, 0, 100, 100))
	for i := 0; i < len(canvas.Pix); i += 4 {
		canvas.Pix[i], canvas.Pix[i+1], canvas.Pix[i+2], canvas.Pix[i+3] = 255, 255, 255, 255
	}
	cf := &countingFace{Face: basicfont.Face7x13}
	texts := []textOp{
		{
			x:       wrapX + 10.0/scale,
			y:       40.0 / scale,
			text:    "OVERFLOW_X",
			anchor:  wire.DiagramTextAnchorStart,
			color:   color.NRGBA{R: 0, G: 0, B: 0, A: 255},
			opacity: 1,
		},
		{
			x:       10.0 / scale,
			y:       wrapX + 40.0/scale,
			text:    "OVERFLOW_Y",
			anchor:  wire.DiagramTextAnchorStart,
			color:   color.NRGBA{R: 0, G: 0, B: 0, A: 255},
			opacity: 1,
		},
		{
			x:       math.Inf(1),
			y:       40.0 / scale,
			text:    "INF_X",
			anchor:  wire.DiagramTextAnchorStart,
			color:   color.NRGBA{R: 0, G: 0, B: 0, A: 255},
			opacity: 1,
		},
		{
			x:       10.0 / scale,
			y:       math.NaN(),
			text:    "NAN_Y",
			anchor:  wire.DiagramTextAnchorStart,
			color:   color.NRGBA{R: 0, G: 0, B: 0, A: 255},
			opacity: 1,
		},
	}
	drawTexts(canvas, texts, viewBox{x: 0, y: 0, w: 1, h: 1}, scale, cf)
	if cf.glyphs != 0 {
		t.Fatalf("out-of-range/non-finite text triggered %d glyph lookups, want 0", cf.glyphs)
	}
	for i := 0; i < len(canvas.Pix); i += 4 {
		if canvas.Pix[i] != 255 || canvas.Pix[i+1] != 255 || canvas.Pix[i+2] != 255 {
			t.Fatalf("off-canvas text at wrapX=%v painted onto canvas", wrapX)
		}
	}
}

func TestRenderPNGBoundsAndFiniteSVGRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		drawCoord := func(name string) float64 {
			switch rapid.IntRange(0, 5).Draw(t, name+"_kind") {
			case 0:
				return rapid.Float64Range(-1e6, 1e6).Draw(t, name)
			case 1:
				return rapid.SampledFrom([]float64{0, -1, 1e-308, 1e-9, 1e-4, 1e-3, 1, 100, 1e6, 1e7}).Draw(t, name)
			case 2:
				return math.NaN()
			case 3:
				return math.Inf(1)
			case 4:
				return math.Inf(-1)
			default:
				return rapid.Float64Range(1, 2000).Draw(t, name)
			}
		}
		vb := []float64{drawCoord("vx"), drawCoord("vy"), drawCoord("vw"), drawCoord("vh")}
		nodes := []wire.DiagramNode{
			{
				Kind:        wire.DiagramNodeKindRect,
				X:           fnum(rapid.Float64Range(-500, 500).Draw(t, "rx")),
				Y:           fnum(rapid.Float64Range(-500, 500).Draw(t, "ry")),
				W:           fnum(rapid.Float64Range(0, 500).Draw(t, "rw")),
				H:           fnum(rapid.Float64Range(0, 500).Draw(t, "rh")),
				FillColor:   fcolor("blue"),
				StrokeWidth: fnum(rapid.Float64Range(0, 10).Draw(t, "sw")),
			},
			{
				Kind: wire.DiagramNodeKindText,
				X:    fnum(rapid.Float64Range(-1e6, 1e6).Draw(t, "tx")),
				Y:    fnum(rapid.Float64Range(-1e6, 1e6).Draw(t, "ty")),
				Text: fstr("label"),
			},
		}
		d := &wire.Component{
			Type:         wire.ComponentDiagram,
			ViewBox:      vb,
			DiagramNodes: nodes,
		}
		if parsed, err := parseViewBox(vb); err == nil {
			var texts []textOp
			svg := buildSVG(parsed, nodes, float64(64)/parsed.w, &texts)
			if strings.Contains(svg, "Inf") || strings.Contains(svg, "NaN") {
				t.Fatalf("buildSVG emitted non-finite token for vb=%v: %s", vb, svg)
			}
		}
		opts := Options{
			TargetWidth: 64,
			MaxHeight:   64,
			FontPath:    "/nonexistent/no-font.ttf",
		}
		out, err := RenderPNG(d, opts)
		if err != nil {
			if strings.Contains(err.Error(), "panic") {
				t.Fatalf("RenderPNG panicked for vb=%v: %v", vb, err)
			}
			return
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("invalid PNG for vb=%v: %v", vb, err)
		}
		if cfg.Width < 1 || cfg.Width > opts.TargetWidth || cfg.Height < 1 || cfg.Height > opts.MaxHeight {
			t.Fatalf("PNG dimensions %dx%d out of [%d,%d] for vb=%v", cfg.Width, cfg.Height, opts.TargetWidth, opts.MaxHeight, vb)
		}
	})
}
