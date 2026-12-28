package wire

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The example looks extension (schema/extension/examples/example-looks) holds to the checks; a picture that does not,
// fails them.
func TestCheckLooks(t *testing.T) {
	root := filepath.Join("..", "..", "..", "schema", "extension", "examples", "example-looks")
	manifest, err := os.ReadFile(filepath.Join(root, "persona-extension.json"))
	if err != nil {
		t.Skip("not in the main repository:", err)
	}
	if err := ValidateJSON("Manifest", manifest); err != nil {
		t.Fatal(err)
	}
	if err := CheckLooks(manifest, root); err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(string(manifest), `"128": "looks/aurora/avatar-128.png"`, `"128": "looks/aurora/avatar-256.png"`, 1)
	if err := CheckLooks([]byte(bad), root); err == nil || !strings.Contains(err.Error(), "its key says 128") {
		t.Fatal(err)
	}
	if err := CheckLooks([]byte(strings.Replace(string(manifest), "avatar.svg", "../avatar.svg", 1)), root); err == nil {
		t.Fatal("a file out of the package passed")
	}
}

func TestCleanSVGDropsScripts(t *testing.T) {
	out, err := CleanSVG([]byte(`<svg viewBox="0 0 1 1" onload="x()"><script>x()</script><circle r="1"/></svg>`))
	if err != nil || strings.Contains(string(out), "x()") || !strings.Contains(string(out), "<circle") {
		t.Fatalf("%v %s", err, out)
	}
}

// Two sides naming one picture: each side is held to it (the hub does the same), every time, not one of them as a
// map's order falls (#3370).
func TestCheckLooksEverySide(t *testing.T) {
	root := t.TempDir()
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 256, 256)))
	if err := os.WriteFile(filepath.Join(root, "a.png"), b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, looks := range map[string]string{
		"light": `{"id": "x", "name": "x", "avatar": {"sizes": {"128": "a.png", "256": "a.png"}}, "app_icon_fallback": "persona"}`,
		"dark":  `{"id": "x", "name": "x", "avatar": {"sizes": {"256": "a.png"}, "dark": {"sizes": {"128": "a.png"}}}, "app_icon_fallback": "persona"}`,
		"dot":   `{"id": "x", "name": "x", "avatar": {"sizes": {"256": "a.png"}}, "dot": {"size": 144, "states": {"idle": {"file": "a.png"}}}, "app_icon_fallback": "persona"}`,
	} {
		manifest := []byte(`{"contributes": {"looks": [` + looks + `]}}`)
		for i := 0; i < 20; i++ {
			if err := CheckLooks(manifest, root); err == nil {
				t.Fatalf("%s: a 256 px picture passed for another side (run %d)", name, i)
			}
		}
	}
	ok := []byte(`{"contributes": {"looks": [{"id": "x", "name": "x", "avatar": {"sizes": {"256": "a.png"}, "dark": {"sizes": {"256": "a.png"}}}, "app_icon_fallback": "persona"}]}}`)
	if err := CheckLooks(ok, root); err != nil {
		t.Fatal(err)
	}
}

func TestCleanSVGBlocksCSSBypassAndExternalImages(t *testing.T) {
	attacks := map[string]string{
		"hex escape url":                 `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: \75rl(https://evil.example/hex)"/></svg>`,
		"partial hex escape url":         `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: u\72l(https://evil.example/hex2)"/></svg>`,
		"six digit hex escape with ws":   `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: \000075 rl(https://evil.example/hex6)"/></svg>`,
		"uppercase hex escape url":       `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: \55\52\4c(https://evil.example/upper)"/></svg>`,
		"non-hex backslash escape url":   `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: \u\r\l(https://evil.example/nonhex)"/></svg>`,
		"escaped scheme inside url":      `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: url(\68ttps://evil.example/scheme)"/></svg>`,
		"line continuation inside url":   "<svg viewBox=\"0 0 10 10\"><rect width=\"1\" height=\"1\" style=\"fill: url('https://evil.example/\\\ncont')\"/></svg>",
		"comment split url":              `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: u/**/rl(https://evil.example/comment)"/></svg>`,
		"comment inside url":             `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: url(/**/https://evil.example/c2)"/></svg>`,
		"comment token inside string":    `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="content: '/*'; background: url(https://evil.example/qc); --x: '*/'"/></svg>`,
		"unclosed comment inside string": `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="content: '/*'; background: url(https://evil.example/uq)"/></svg>`,
		"image-set":                      `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="background-image: image-set('https://evil.example/is.png' 1x)"/></svg>`,
		"webkit-image-set":               `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="background-image: -webkit-image-set('https://evil.example/wis.png' 1x)"/></svg>`,
		"hex escaped image-set":          `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="background-image: \69mage-set('https://evil.example/his.png' 1x)"/></svg>`,
		"css image()":                    `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="background-image: image('https://evil.example/img.png')"/></svg>`,
		"css cross-fade()":               `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="background-image: cross-fade(50% 'https://evil.example/cf.png', red)"/></svg>`,
		"css src()":                      `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="background-image: src('https://evil.example/src.png')"/></svg>`,
		"escaped @import":                `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="@\69mport 'https://evil.example/a.css'"/></svg>`,
		"escaped expression":             `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="width: expr\65ssion(evil.example)"/></svg>`,
		"behavior property":              `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="b\65havior: url(#evil.example)"/></svg>`,
		"moz-binding property":           `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="-moz-binding: url(#evil.example)"/></svg>`,
		"escaped javascript":             `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: j\61vascript:evil.example"/></svg>`,
		"filter attr escaped url":        `<svg viewBox="0 0 10 10"><rect width="1" height="1" filter="\75rl(https://evil.example/f.svg#f)"/></svg>`,
		"fill attr escaped url":          `<svg viewBox="0 0 10 10"><rect width="1" height="1" fill="u\72l(https://evil.example/g.svg#g)"/></svg>`,
		"clip-path attr escaped url":     `<svg viewBox="0 0 10 10"><rect width="1" height="1" clip-path="\75rl(https://evil.example/c.svg#c)"/></svg>`,
		"mask attr image-set":            `<svg viewBox="0 0 10 10"><rect width="1" height="1" mask="image-set('https://evil.example/m.png' 1x)"/></svg>`,
		"marker-end attr non-hex url":    `<svg viewBox="0 0 10 10"><path d="M0 0" marker-end="\u\r\l(https://evil.example/a.svg#m)"/></svg>`,
		"second url after valid hash":    `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="background: url('#ok'), url('https://evil.example/second')"/></svg>`,
		"url modifier after hash":        `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="background: url('#ok' evil.example)"/></svg>`,
		"unclosed url":                   `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: url(https://evil.example/unclosed"/></svg>`,
		"empty hash url":                 `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: url(#); --x: evil.example"/></svg>`,
		"nbsp before hash in url":        `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: url('&#xA0;#evil.example')"/></svg>`,
		"css escaped nbsp in url":        `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: url(\a0 #evil.example)"/></svg>`,
		"nbsp before hash in href":       `<svg viewBox="0 0 10 10"><use href="&#xA0;#evil.example"/></svg>`,
		"xml entity plus css escape":     `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: &#x5c;75rl(https://evil.example/ent)"/></svg>`,
		"escaped open paren in url":      `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="fill: foo\28 url\28 https://evil.example/p)"/></svg>`,
		"cdo before url":                 `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="&lt;!--url(https://evil.example/cdo)"/></svg>`,
		"cdc before url":                 `<svg viewBox="0 0 10 10"><rect width="1" height="1" style="--&gt;url(https://evil.example/cdc)"/></svg>`,
		"hex escape newline before cmt":  "<svg viewBox=\"0 0 10 10\"><rect width=\"1\" height=\"1\" style=\"content: '\\a\n/*'; background: url(https://evil.example/hexnl); --x: '*/'\"/></svg>",
		"xml:base attribute":             `<svg viewBox="0 0 10 10"><rect width="1" height="1" xml:base="https://evil.example/"/></svg>`,
	}
	for name, svg := range attacks {
		t.Run(name, func(t *testing.T) {
			out, err := CleanSVG([]byte(svg))
			if err != nil {
				t.Fatalf("CleanSVG failed: %v", err)
			}
			if strings.Contains(string(out), "evil.example") {
				t.Fatalf("attack %s survived CleanSVG: %s", name, out)
			}
		})
	}

	valid := `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10">` +
		`<defs><linearGradient id="grad-1"><stop offset="0%" stop-color="#fff"/></linearGradient></defs>` +
		`<circle cx="5" cy="5" r="4" fill="url(#grad-1)" style="stroke: url('#grad-1'); opacity: 0.8; transform: translate(1px, 2px)"/>` +
		`<rect width="2" height="2" filter="url(#shadow)" clip-path="url(#clip)" aria-label="Bob's Avatar"/>` +
		`<use href="#grad-1"/><use xlink:href="#grad-1"/>` +
		`</svg>`
	clean, err := CleanSVG([]byte(valid))
	if err != nil {
		t.Fatalf("valid SVG rejected: %v", err)
	}
	s := string(clean)
	for _, want := range []string{
		`fill="url(#grad-1)"`,
		`style="stroke: url(&#39;#grad-1&#39;); opacity: 0.8; transform: translate(1px, 2px)"`,
		`filter="url(#shadow)"`,
		`clip-path="url(#clip)"`,
		`aria-label="Bob&#39;s Avatar"`,
		`<use href="#grad-1">`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("valid SVG lost %q in %s", want, s)
		}
	}
	again, err := CleanSVG(clean)
	if err != nil || !bytes.Equal(again, clean) {
		t.Fatalf("CleanSVG not idempotent: %v\n%s\n%s", err, clean, again)
	}
}

func buildSVGBillionLaughs(levels, fanout int, useXLink bool) []byte {
	var b strings.Builder
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10"><defs>`)
	b.WriteString(`<rect id="g0" width="1" height="1"/>`)
	attr := "href"
	if useXLink {
		attr = "xlink:href"
	}
	for i := 1; i <= levels; i++ {
		fmt.Fprintf(&b, `<g id="g%d">`, i)
		for j := 0; j < fanout; j++ {
			fmt.Fprintf(&b, `<use %s="#g%d"/>`, attr, i-1)
		}
		b.WriteString(`</g>`)
	}
	fmt.Fprintf(&b, `</defs><use %s="#g%d"/></svg>`, attr, levels)
	return []byte(b.String())
}

func TestCleanSVGUseCyclesAndBillionLaughs(t *testing.T) {
	tests := []struct {
		name    string
		svg     []byte
		wantErr string
	}{
		{
			name:    "direct self cycle href",
			svg:     []byte(`<svg viewBox="0 0 10 10"><use id="u" href="#u"/></svg>`),
			wantErr: "cycle",
		},
		{
			name:    "direct self cycle xlink:href",
			svg:     []byte(`<svg xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10"><use id="u" xlink:href="#u"/></svg>`),
			wantErr: "cycle",
		},
		{
			name:    "ancestor group cycle",
			svg:     []byte(`<svg viewBox="0 0 10 10"><g id="a"><use href="#a"/></g></svg>`),
			wantErr: "cycle",
		},
		{
			name:    "root svg cycle",
			svg:     []byte(`<svg id="root" viewBox="0 0 10 10"><use href="#root"/></svg>`),
			wantErr: "cycle",
		},
		{
			name:    "mutual two-node cycle",
			svg:     []byte(`<svg viewBox="0 0 10 10"><defs><g id="a"><use href="#b"/></g><g id="b"><use href="#a"/></g></defs><use href="#a"/></svg>`),
			wantErr: "cycle",
		},
		{
			name:    "mutual three-node cycle in defs",
			svg:     []byte(`<svg viewBox="0 0 10 10"><defs><symbol id="a"><use href="#b"/></symbol><symbol id="b"><use href="#c"/></symbol><symbol id="c"><use href="#a"/></symbol></defs></svg>`),
			wantErr: "cycle",
		},
		{
			name:    "cycle via xml:id",
			svg:     []byte(`<svg viewBox="0 0 10 10"><g xml:id="x"><use href="#x"/></g></svg>`),
			wantErr: "cycle",
		},
		{
			name:    "billion laughs href",
			svg:     buildSVGBillionLaughs(7, 10, false),
			wantErr: "expansion exceeds",
		},
		{
			name:    "billion laughs xlink:href",
			svg:     buildSVGBillionLaughs(6, 10, true),
			wantErr: "expansion exceeds",
		},
		{
			name: "legitimate use reuse passes",
			svg: []byte(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 32 32">` +
				`<defs><symbol id="dot"><circle cx="2" cy="2" r="1"/></symbol>` +
				`<g id="row"><use href="#dot"/><use xlink:href="#dot"/><use href="#dot"/></g></defs>` +
				`<use href="#row"/><use href="#row"/><use href="#row"/></svg>`),
		},
		{
			name: "cycle inside stripped disallowed tag is ignored",
			svg: []byte(`<svg viewBox="0 0 10 10">` +
				`<foreignObject><g id="bad"><use href="#bad"/></g></foreignObject>` +
				`<use href="#bad"/><circle r="1"/></svg>`),
		},
		{
			name: "id inside stripped tag does not shadow later valid id",
			svg: []byte(`<svg viewBox="0 0 10 10">` +
				`<foreignObject><g id="dup"><use href="#dup"/></g></foreignObject>` +
				`<defs><rect id="dup" width="1" height="1"/></defs><use href="#dup"/></svg>`),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := CleanSVG(tc.svg)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil (output len %d)", tc.wantErr, len(out))
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			again, err := CleanSVG(out)
			if err != nil || !bytes.Equal(again, out) {
				t.Fatalf("CleanSVG not idempotent: %v", err)
			}
		})
	}
}

func TestCleanSVGElementAndDepthLimits(t *testing.T) {
	makeNested := func(depth int, tag string) []byte {
		var b strings.Builder
		b.WriteString(`<svg viewBox="0 0 10 10">`)
		for i := 1; i < depth; i++ {
			fmt.Fprintf(&b, `<%s>`, tag)
		}
		for i := 1; i < depth; i++ {
			fmt.Fprintf(&b, `</%s>`, tag)
		}
		b.WriteString(`</svg>`)
		return []byte(b.String())
	}

	makeFlat := func(totalElements int) []byte {
		var b strings.Builder
		b.WriteString(`<svg viewBox="0 0 10 10">`)
		for i := 1; i < totalElements; i++ {
			b.WriteString(`<g/>`)
		}
		b.WriteString(`</svg>`)
		return []byte(b.String())
	}

	tests := []struct {
		name    string
		svg     []byte
		wantErr string
	}{
		{
			name: "at max depth",
			svg:  makeNested(lookMaxSVGDepth, "g"),
		},
		{
			name:    "over max depth",
			svg:     makeNested(lookMaxSVGDepth+1, "g"),
			wantErr: "nesting depth exceeds",
		},
		{
			name:    "over max depth via disallowed tag",
			svg:     makeNested(lookMaxSVGDepth+1, "script"),
			wantErr: "nesting depth exceeds",
		},
		{
			name: "at max elements",
			svg:  makeFlat(lookMaxSVGElements),
		},
		{
			name:    "over max elements",
			svg:     makeFlat(lookMaxSVGElements + 1),
			wantErr: "more than",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CleanSVG(tc.svg)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestCleanSVGEmptySizeAttributes(t *testing.T) {
	tests := []struct {
		name    string
		svg     string
		wantErr bool
	}{
		{name: "empty viewBox", svg: `<svg viewBox=""><circle r="1"/></svg>`, wantErr: true},
		{name: "whitespace viewBox", svg: `<svg viewBox="   "><circle r="1"/></svg>`, wantErr: true},
		{name: "empty width", svg: `<svg width="" height="10"><circle r="1"/></svg>`, wantErr: true},
		{name: "whitespace height", svg: `<svg width="10" height="  "><circle r="1"/></svg>`, wantErr: true},
		{name: "empty viewBox and empty width/height", svg: `<svg viewBox="" width="" height=""><circle r="1"/></svg>`, wantErr: true},
		{name: "valid width and height", svg: `<svg width="10" height="10"><circle r="1"/></svg>`, wantErr: false},
		{name: "valid viewBox with empty width", svg: `<svg viewBox="0 0 10 10" width=""><circle r="1"/></svg>`, wantErr: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CleanSVG([]byte(tc.svg))
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for %s, got nil", tc.svg)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.svg, err)
			}
		})
	}
}

func TestReadLookFileBoundsAndRootValidation(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	validSVG := []byte(`<svg viewBox="0 0 1 1"><circle r="1"/></svg>`)
	if err := os.WriteFile(filepath.Join(root, "ok.svg"), validSVG, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "big.svg"), bytes.Repeat([]byte("a"), LookMaxSVG+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "exact.svg"), bytes.Repeat([]byte("a"), LookMaxSVG), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "big.png"), bytes.Repeat([]byte("a"), LookMaxFile+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "secret.svg")
	if err := os.WriteFile(outsideFile, validSVG, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(root, "escape.svg")); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		root    string
		file    string
		wantErr bool
		wantLen int
	}{
		{name: "valid svg", root: root, file: "ok.svg", wantErr: false, wantLen: len(validSVG)},
		{name: "exact max svg", root: root, file: "exact.svg", wantErr: false, wantLen: LookMaxSVG},
		{name: "oversized svg", root: root, file: "big.svg", wantErr: true},
		{name: "oversized png", root: root, file: "big.png", wantErr: true},
		{name: "directory rejected", root: root, file: "subdir", wantErr: true},
		{name: "symlink escaping root", root: root, file: "escape.svg", wantErr: true},
		{name: "empty root rejected", root: "", file: "looks.go", wantErr: true},
		{name: "missing root rejected", root: filepath.Join(root, "no-such-root"), file: "ok.svg", wantErr: true},
		{name: "traversal path rejected", root: root, file: "../ok.svg", wantErr: true},
		{name: "dot path rejected", root: root, file: ".", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			data, err := ReadLookFile(tc.root, tc.file)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %d bytes", len(data))
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(data) != tc.wantLen {
				t.Fatalf("got %d bytes, want %d", len(data), tc.wantLen)
			}
		})
	}
}

func TestCleanSVGAndReadLookFileConcurrent(t *testing.T) {
	root := t.TempDir()
	validSVG := []byte(`<svg viewBox="0 0 10 10"><defs><circle id="c" r="1"/></defs><use href="#c"/><use href="#c"/></svg>`)
	if err := os.WriteFile(filepath.Join(root, "avatar.svg"), validSVG, 0o644); err != nil {
		t.Fatal(err)
	}
	bomb := buildSVGBillionLaughs(6, 10, false)
	cycle := []byte(`<svg viewBox="0 0 10 10"><g id="a"><use href="#a"/></g></svg>`)

	const workers = 16
	const iters = 50
	var wg sync.WaitGroup
	errCh := make(chan error, workers*3)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				b, err := ReadLookFile(root, "avatar.svg")
				if err != nil {
					errCh <- fmt.Errorf("ReadLookFile: %w", err)
					return
				}
				if _, err := CleanSVG(b); err != nil {
					errCh <- fmt.Errorf("CleanSVG(valid): %w", err)
					return
				}
				if _, err := CleanSVG(bomb); err == nil {
					errCh <- fmt.Errorf("CleanSVG(bomb) unexpectedly passed")
					return
				}
				if _, err := CleanSVG(cycle); err == nil {
					errCh <- fmt.Errorf("CleanSVG(cycle) unexpectedly passed")
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestCleanSVGDeduplicatesHrefAndXMLNamespaceAttrs(t *testing.T) {
	tests := []struct {
		name        string
		svg         string
		wantContain []string
		wantAbsent  []string
	}{
		{
			name: "use with href and xlink:href produces well-formed idempotent SVG",
			svg: `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 16 16">` +
				`<defs><circle id="dot" r="4"/></defs><use href="#dot" xlink:href="#dot"/></svg>`,
			wantContain: []string{`href="#dot"`},
		},
		{
			name: "unprefixed href takes precedence over xlink:href regardless of order",
			svg: `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 16 16">` +
				`<defs><circle id="primary" r="4"/><rect id="fallback" width="2" height="2"/></defs>` +
				`<use xlink:href="#fallback" href="#primary"/></svg>`,
			wantContain: []string{`href="#primary"`},
			wantAbsent:  []string{`href="#fallback"`},
		},
		{
			name: "id and xml:id deduplicated with unprefixed precedence",
			svg: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16">` +
				`<defs><circle xml:id="legacy" id="primary" r="4"/></defs><use href="#primary"/></svg>`,
			wantContain: []string{`id="primary"`},
			wantAbsent:  []string{`id="legacy"`},
		},
		{
			name:        "lang and xml:lang deduplicated",
			svg:         `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><text lang="en" xml:lang="fr">hi</text></svg>`,
			wantContain: []string{`lang="en"`},
			wantAbsent:  []string{`lang="fr"`},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out, err := CleanSVG([]byte(tc.svg))
			if err != nil {
				t.Fatalf("CleanSVG failed: %v", err)
			}
			// XML 1.0 unique-attribute well-formedness (strictly enforced by browsers
			// and CoreSVG; Go's encoding/xml accepts duplicate attributes when decoding).
			dec := xml.NewDecoder(bytes.NewReader(out))
			for {
				tok, derr := dec.Token()
				if derr == io.EOF {
					break
				}
				if derr != nil {
					t.Fatalf("CleanSVG output failed XML parse (%v): %s", derr, out)
				}
				if se, ok := tok.(xml.StartElement); ok {
					seen := make(map[string]struct{}, len(se.Attr))
					for _, a := range se.Attr {
						if _, dup := seen[a.Name.Local]; dup {
							t.Fatalf("duplicate attribute %q on <%s>: %s", a.Name.Local, se.Name.Local, out)
						}
						seen[a.Name.Local] = struct{}{}
					}
				}
			}
			again, err := CleanSVG(out)
			if err != nil {
				t.Fatalf("CleanSVG produced invalid XML (%v): %s", err, out)
			}
			if !bytes.Equal(again, out) {
				t.Fatalf("CleanSVG not idempotent:\nfirst:  %s\nsecond: %s", out, again)
			}
			s := string(out)
			for _, want := range tc.wantContain {
				if !strings.Contains(s, want) {
					t.Fatalf("output missing %q: %s", want, s)
				}
			}
			for _, bad := range tc.wantAbsent {
				if strings.Contains(s, bad) {
					t.Fatalf("output should not contain %q: %s", bad, s)
				}
			}
		})
	}
}
