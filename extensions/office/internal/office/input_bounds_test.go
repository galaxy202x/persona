package office

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type checkReportXlsx struct {
	Type   string `json:"type"`
	Sheets []struct {
		Name         string            `json:"name"`
		Range        string            `json:"range"`
		Cells        int               `json:"cells"`
		Formulas     int               `json:"formulas"`
		FirstRow     []string          `json:"first_row"`
		ErrorCount   int               `json:"error_count"`
		ErrorSamples []cellErrorSample `json:"error_samples"`
	} `json:"sheets"`
}

func decodeXlsxCheck(t *testing.T, data []byte) checkReportXlsx {
	t.Helper()
	path := filepath.Join(t.TempDir(), "book.xlsx")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := Check(path)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var report checkReportXlsx
	if err := json.Unmarshal(b, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func TestMarkdownImageConfinementAndBounds(t *testing.T) {
	outside := t.TempDir()
	writePNG(t, outside, "secret.png", 16, 16)
	secretPath := filepath.Join(outside, "secret.png")

	base := t.TempDir()
	work := filepath.Join(base, "doc")
	if err := os.MkdirAll(filepath.Join(work, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	writePNG(t, base, "parent.png", 16, 16)
	writePNG(t, filepath.Join(work, "assets"), "ok.png", 16, 16)

	escapeLink := filepath.Join(work, "escape.png")
	if err := os.Symlink(secretPath, escapeLink); err != nil {
		t.Fatalf("symlink outside: %v", err)
	}
	internalLink := filepath.Join(work, "alias.png")
	if err := os.Symlink(filepath.Join("assets", "ok.png"), internalLink); err != nil {
		t.Fatalf("symlink inside: %v", err)
	}

	rejected := []struct {
		name string
		dir  string
		md   string
	}{
		{"absolute path", work, fmt.Sprintf("# T\n\n![secret](%s)\n", filepath.ToSlash(secretPath))},
		{"parent traversal", work, "# T\n\n![parent](../parent.png)\n"},
		{"symlink escape", work, "# T\n\n![escape](escape.png)\n"},
		{"protocol-relative UNC", work, "# T\n\n![unc](//example.com/share/img.png)\n"},
		{"backslash UNC", work, "# T\n\n![unc](\\\\example.com\\share\\img.png)\n"},
		{"empty dir rejects local image", "", "# T\n\n![local](chart.png)\n"},
		{"directory image target", work, "# T\n\n![dir](assets)\n"},
	}

	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Docx([]byte(tc.md), tc.dir, "T"); err == nil {
				t.Errorf("Docx accepted unsafe image reference %q", tc.md)
			}
			if _, err := Pptx([]byte(tc.md), tc.dir, "T"); err == nil {
				t.Errorf("Pptx accepted unsafe image reference %q", tc.md)
			}
		})
	}

	t.Run("relative subdir and internal symlink succeed", func(t *testing.T) {
		md := []byte("# T\n\n![sub](assets/ok.png)\n\n![alias](alias.png)\n")
		data, err := Docx(md, work, "T")
		if err != nil {
			t.Fatalf("Docx: %v", err)
		}
		p := parts(t, data)
		if _, ok := p["word/media/image1.png"]; !ok {
			t.Fatalf("missing image1.png")
		}
		if _, ok := p["word/media/image2.png"]; !ok {
			t.Fatalf("missing image2.png")
		}
	})

	t.Run("per-image and total media byte budgets enforced", func(t *testing.T) {
		st, err := os.Stat(filepath.Join(work, "assets", "ok.png"))
		if err != nil {
			t.Fatal(err)
		}
		imgSize := st.Size()
		if _, err := parseWithLimits([]byte("# T\n\n![one](assets/ok.png)\n"), work, imageLimits{
			maxImageBytes: imgSize - 1,
			maxTotalBytes: imgSize * 4,
		}); err == nil || !strings.Contains(err.Error(), "exceeds image size limit") {
			t.Fatalf("per-image cap err = %v, want size limit error", err)
		}
		if _, err := parseWithLimits([]byte("# T\n\n![one](assets/ok.png)\n\n![two](assets/ok.png)\n"), work, imageLimits{
			maxImageBytes: imgSize,
			maxTotalBytes: imgSize*2 - 1,
		}); err == nil || !strings.Contains(err.Error(), "exceeds image size limit") {
			t.Fatalf("total media cap err = %v, want size limit error", err)
		}
		if _, err := parseWithLimits([]byte("# T\n\n![one](assets/ok.png)\n\n![two](assets/ok.png)\n"), work, imageLimits{
			maxImageBytes: imgSize,
			maxTotalBytes: imgSize * 2,
		}); err != nil {
			t.Fatalf("exact media boundary failed: %v", err)
		}
	})
}

func TestHyperlinkSchemeSanitization(t *testing.T) {
	md := []byte("# Links\n\n" +
		"[ok-https](https://example.com/path?a=1&b=2) " +
		"[ok-http](http://example.com/plain) " +
		"[ok-mail](mailto:user@example.com) " +
		"[ok-anchor](#section-1) " +
		"[bad-js](javascript:alert(1)) " +
		"[bad-vbs](vbscript:msgbox(1)) " +
		"[bad-file](file:///etc/passwd) " +
		"[bad-smb](smb://example.com/share/doc) " +
		"[bad-msdt](ms-msdt:/id%20PCWDiagnostic) " +
		"[bad-data](data:text/html,hi) " +
		"[bad-rel](../secret.docx) " +
		"[bad-unc](\\\\example.com\\share\\a) " +
		"[bad-empty-anchor](#) " +
		"[bad-blank-anchor](#%20) " +
		"[bad-opaque-http](http:example.com) " +
		"[bad-empty-mail](mailto:) " +
		"[bad-ctrl](https://example.com/a&#10;b)\n")

	docxData, err := Docx(md, t.TempDir(), "Links")
	if err != nil {
		t.Fatalf("Docx: %v", err)
	}
	dp := parts(t, docxData)
	docRels := dp["word/_rels/document.xml.rels"]
	docXML := dp["word/document.xml"]

	for _, want := range []string{
		`Target="https://example.com/path?a=1&amp;b=2" TargetMode="External"`,
		`Target="http://example.com/plain" TargetMode="External"`,
		`Target="mailto:user@example.com" TargetMode="External"`,
	} {
		if !strings.Contains(docRels, want) {
			t.Errorf("docx rels missing allowed link %s:\n%s", want, docRels)
		}
	}
	if !strings.Contains(docXML, `<w:hyperlink w:anchor="section-1">`) {
		t.Errorf("docx missing valid anchor:\n%s", docXML)
	}
	if strings.Contains(docXML, `w:anchor=""`) {
		t.Errorf("docx emitted empty anchor:\n%s", docXML)
	}
	for _, forbidden := range []string{"javascript:", "vbscript:", "file:", "smb:", "ms-msdt:", "data:", "secret.docx", "\\\\example.com", "http:example.com", `Target="mailto:"`, "https://example.com/a\nb"} {
		if strings.Contains(docRels, forbidden) {
			t.Errorf("docx rels emitted unsafe hyperlink target %q:\n%s", forbidden, docRels)
		}
	}
	for _, label := range []string{"bad-js", "bad-file", "bad-rel", "bad-empty-anchor", "bad-ctrl"} {
		if !strings.Contains(docXML, label) {
			t.Errorf("docx dropped visible text %q for sanitized link", label)
		}
	}

	pptxData, err := Pptx(md, t.TempDir(), "Links")
	if err != nil {
		t.Fatalf("Pptx: %v", err)
	}
	pp := parts(t, pptxData)
	slideRels := pp["ppt/slides/_rels/slide1.xml.rels"]
	for _, want := range []string{
		`Target="https://example.com/path?a=1&amp;b=2" TargetMode="External"`,
		`Target="http://example.com/plain" TargetMode="External"`,
		`Target="mailto:user@example.com" TargetMode="External"`,
	} {
		if !strings.Contains(slideRels, want) {
			t.Errorf("pptx rels missing allowed link %s:\n%s", want, slideRels)
		}
	}
	for _, forbidden := range []string{"javascript:", "vbscript:", "file:", "smb:", "ms-msdt:", "data:", "secret.docx", "\\\\example.com", "http:example.com", `Target="mailto:"`, "https://example.com/a\nb"} {
		if strings.Contains(slideRels, forbidden) {
			t.Errorf("pptx rels emitted unsafe hyperlink target %q:\n%s", forbidden, slideRels)
		}
	}
}

func TestXlsxStrictJSONValidation(t *testing.T) {
	badCases := []struct {
		name string
		raw  []byte
	}{
		{"unknown top-level field", []byte(`{"sheets":[{"rows":[[1]]}],"extra":true}`)},
		{"unknown sheet field typo", []byte(`{"sheets":[{"name":"Sales","headers":["A"],"rows":[[1]]}]}`)},
		{"duplicate top-level key", []byte(`{"sheets":[{"name":"A","rows":[[1]]}],"sheets":[{"name":"B","rows":[[2]]}]}`)},
		{"duplicate sheet key", []byte(`{"sheets":[{"name":"A","rows":[[1]],"rows":[[2]]}]}`)},
		{"case-folded top-level key", []byte(`{"SHEETS":[{"rows":[[1]]}]}`)},
		{"case-folded sheet key collision", []byte(`{"sheets":[{"name":"A","freeze":false,"FREEZE":true,"rows":[[1],[2]]}]}`)},
		{"non-object root array", []byte(`[]`)},
		{"non-object root null", []byte(`null`)},
		{"null sheet entry", []byte(`{"sheets":[null]}`)},
		{"null row entry", []byte(`{"sheets":[{"rows":[null]}]}`)},
		{"null header element", []byte(`{"sheets":[{"header":["A",null],"rows":[[1,2]]}]}`)},
		{"null format element", []byte(`{"sheets":[{"formats":["",null],"rows":[[1,2]]}]}`)},
		{"null width element", []byte(`{"sheets":[{"widths":[null],"rows":[[1]]}]}`)},
		{"null sheet name", []byte(`{"sheets":[{"name":null,"rows":[[1]]}]}`)},
		{"negative column width", []byte(`{"sheets":[{"widths":[-5],"rows":[[1]]}]}`)},
		{"negative zero column width", []byte(`{"sheets":[{"widths":[-0],"rows":[[1]]}]}`)},
		{"overflow column width", []byte(`{"sheets":[{"widths":[1e309],"rows":[[1]]}]}`)},
		{"non-bool freeze", []byte(`{"sheets":[{"freeze":"true","rows":[[1]]}]}`)},
		{"invalid UTF-8 bytes", []byte("{\"sheets\":[{\"name\":\"\xff\",\"rows\":[[1]]}]}")},
		{"excessive nesting depth", []byte(`{"sheets":[{"rows":[` + strings.Repeat(`[`, 40) + `1` + strings.Repeat(`]`, 40) + `]}]}`)},
		{"nested object in cell", []byte(`{"sheets":[{"rows":[[{"k":"v"}]]}]}`)},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Xlsx(tc.raw, "T"); err == nil {
				t.Errorf("Xlsx(%s) succeeded, want validation error", tc.name)
			}
		})
	}

	t.Run("nullable optional sheet fields from Go struct marshal remain accepted", func(t *testing.T) {
		raw, err := json.Marshal(workbookSpec{Sheets: []sheetSpec{{Name: "Data", Rows: [][]any{{1, nil, "ok", true}}, Widths: []float64{0, 14}}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Xlsx(raw, "T"); err != nil {
			t.Fatalf("marshaled workbookSpec rejected: %v\n%s", err, raw)
		}
	})
}

func TestMainAtomicCheckBeforeReplaceAndInputBounds(t *testing.T) {
	dir := t.TempDir()
	outXlsx := filepath.Join(dir, "keep.xlsx")
	goodJSON := filepath.Join(dir, "good.json")
	if err := os.WriteFile(goodJSON, []byte(`{"sheets":[{"name":"Good","rows":[[1]]}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Main([]string{"xlsx", goodJSON, "-o", outXlsx}, io.Discard, io.Discard); code != 0 {
		t.Fatalf("seed xlsx exit %d", code)
	}
	beforeXlsx, err := os.ReadFile(outXlsx)
	if err != nil {
		t.Fatal(err)
	}

	// 257 sheets exceeds Check's maxCheckSheets (256): Main must fail without overwriting keep.xlsx.
	var sb strings.Builder
	sb.WriteString(`{"sheets":[`)
	for i := range maxCheckSheets + 1 {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"name":"S%d","rows":[[1]]}`, i+1)
	}
	sb.WriteString(`]}`)
	tooManyJSON := filepath.Join(dir, "too-many.json")
	if err := os.WriteFile(tooManyJSON, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	var errOut bytes.Buffer
	if code := Main([]string{"xlsx", tooManyJSON, "-o", outXlsx}, io.Discard, &errOut); code != 1 {
		t.Fatalf("over-limit xlsx exit %d, want 1", code)
	}
	afterXlsx, err := os.ReadFile(outXlsx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterXlsx, beforeXlsx) {
		t.Fatalf("failed Check overwrote earlier %s (%d bytes vs %d bytes)", outXlsx, len(afterXlsx), len(beforeXlsx))
	}

	// 501 slides exceeds Check's maxCheckSlides (500): Main must not overwrite earlier pptx.
	outPptx := filepath.Join(dir, "keep.pptx")
	goodMD := filepath.Join(dir, "good.md")
	if err := os.WriteFile(goodMD, []byte("# Deck\n\n- Point\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Main([]string{"pptx", goodMD, "-o", outPptx}, io.Discard, io.Discard); code != 0 {
		t.Fatalf("seed pptx exit %d", code)
	}
	beforePptx, err := os.ReadFile(outPptx)
	if err != nil {
		t.Fatal(err)
	}
	var deckMD strings.Builder
	for i := range maxCheckSlides + 1 {
		if i > 0 {
			deckMD.WriteString("\n---\n\n")
		}
		fmt.Fprintf(&deckMD, "## Slide %d\n\n- Item\n", i+1)
	}
	bigMD := filepath.Join(dir, "big.md")
	if err := os.WriteFile(bigMD, []byte(deckMD.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := Main([]string{"pptx", bigMD, "-o", outPptx}, io.Discard, &errOut); code != 1 {
		t.Fatalf("over-limit pptx exit %d, want 1", code)
	}
	afterPptx, err := os.ReadFile(outPptx)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterPptx, beforePptx) {
		t.Fatalf("failed Check overwrote earlier %s", outPptx)
	}

	// Non-regular input (directory) and directory output path are cleanly rejected.
	errOut.Reset()
	if code := Main([]string{"docx", dir, "-o", filepath.Join(dir, "out.docx")}, io.Discard, &errOut); code != 1 || !strings.Contains(errOut.String(), "regular file") {
		t.Fatalf("directory input: exit %d stderr=%q", code, errOut.String())
	}
	dirOut := filepath.Join(dir, "folder.docx")
	if err := os.Mkdir(dirOut, 0o755); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := Main([]string{"docx", goodMD, "-o", dirOut}, io.Discard, &errOut); code != 1 || !strings.Contains(errOut.String(), "directory") {
		t.Fatalf("directory output: exit %d stderr=%q", code, errOut.String())
	}

	// readRegularFile rejects files exceeding maxBytes and accepts exact boundary.
	sample := filepath.Join(dir, "bounded.txt")
	if err := os.WriteFile(sample, []byte("123456"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readRegularFile(sample, 5); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("readRegularFile above cap: %v", err)
	}
	if got, err := readRegularFile(sample, 6); err != nil || string(got) != "123456" {
		t.Fatalf("readRegularFile at exact cap: %q, %v", got, err)
	}
}

func TestFormulaLinearParseAndDepthBounds(t *testing.T) {
	t.Run("long flat formula avoids quadratic allocations", func(t *testing.T) {
		formula := strings.Repeat("1+", 4095) + "1" // 8191 chars, valid flat sum
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		e, err := parseFormula(formula)
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatalf("parseFormula flat: %v", err)
		}
		allocBytes := after.TotalAlloc - before.TotalAlloc
		if allocBytes > 8<<20 {
			t.Fatalf("parseFormula allocated %d bytes (> 8 MiB) for an 8 KiB formula", allocBytes)
		}
		sh := &xsheet{cells: map[[2]int]*xcell{}}
		v, err := e.eval(&xbook{sheets: map[string]*xsheet{"s": sh}}, sh)
		if err != nil || v.kind != 'n' || v.num != 4096 {
			t.Fatalf("eval = %+v, %v, want 4096", v, err)
		}
	})

	t.Run("excessive formula nesting returns errUnsupported", func(t *testing.T) {
		nestedParens := strings.Repeat("(", 200) + "1" + strings.Repeat(")", 200)
		if _, err := parseFormula(nestedParens); !errors.Is(err, errUnsupported) {
			t.Fatalf("nested parens err = %v, want %v", err, errUnsupported)
		}
		nestedUnary := strings.Repeat("-", 200) + "1"
		if _, err := parseFormula(nestedUnary); !errors.Is(err, errUnsupported) {
			t.Fatalf("nested unary err = %v, want %v", err, errUnsupported)
		}
		nestedCalls := strings.Repeat("IF(TRUE,", 150) + "1" + strings.Repeat(",0)", 150)
		if _, err := parseFormula(nestedCalls); !errors.Is(err, errUnsupported) {
			t.Fatalf("nested IF err = %v, want %v", err, errUnsupported)
		}
	})

	t.Run("deep cell reference chain stays bounded and leaves deep cells uncached", func(t *testing.T) {
		const chainLen = maxFormulaEvalDepth + 40
		rows := make([][]any, chainLen)
		for i := range chainLen - 1 {
			rows[i] = []any{fmt.Sprintf("=A%d", i+2)}
		}
		rows[chainLen-1] = []any{42}
		raw, err := json.Marshal(workbookSpec{Sheets: []sheetSpec{{Name: "Chain", Rows: rows}}})
		if err != nil {
			t.Fatal(err)
		}
		data, err := Xlsx(raw, "Chain")
		if err != nil {
			t.Fatalf("Xlsx: %v", err)
		}
		var sheet struct {
			Cells []struct {
				Ref     string `xml:"r,attr"`
				Formula string `xml:"f"`
				Value   string `xml:"v"`
			} `xml:"sheetData>row>c"`
		}
		if err := xml.Unmarshal([]byte(parts(t, data)["xl/worksheets/sheet1.xml"]), &sheet); err != nil {
			t.Fatal(err)
		}
		if len(sheet.Cells) != chainLen {
			t.Fatalf("cells = %d, want %d", len(sheet.Cells), chainLen)
		}
		// Top cell exceeds eval depth -> formula preserved, value left empty for Excel.
		if sheet.Cells[0].Formula != "A2" || sheet.Cells[0].Value != "" {
			t.Fatalf("A1 = %+v, want formula A2 with empty cached value", sheet.Cells[0])
		}
		// Cells near the base stay within eval depth -> cached value computed accurately.
		nearBase := sheet.Cells[chainLen-2]
		if nearBase.Value != "42" {
			t.Fatalf("%s = %+v, want cached value 42", nearBase.Ref, nearBase)
		}
	})
}

func TestCheckXMLDepthAndRowCoordinateBounds(t *testing.T) {
	deepXML := strings.Repeat("<a>", 300) + strings.Repeat("</a>", 300)

	t.Run("deep XML nesting rejected across all parts", func(t *testing.T) {
		cases := []struct {
			name    string
			entries map[string]string
		}{
			{"docx document", map[string]string{"word/document.xml": `<w:document ` + wordMLNS + `><w:body>` + deepXML + `</w:body></w:document>`}},
			{"xlsx workbook", map[string]string{"xl/workbook.xml": `<workbook ` + spreadMLNS + `>` + deepXML + `</workbook>`}},
			{"xlsx rels", map[string]string{
				"xl/workbook.xml":            `<workbook ` + spreadMLNS + ` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
				"xl/_rels/workbook.xml.rels": `<Relationships ` + relsNS + `>` + deepXML + `</Relationships>`,
			}},
			{"xlsx sheet", map[string]string{
				"xl/workbook.xml":            `<workbook ` + spreadMLNS + ` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
				"xl/_rels/workbook.xml.rels": `<Relationships ` + relsNS + `><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
				"xl/worksheets/sheet1.xml":   `<worksheet ` + spreadMLNS + `><sheetData>` + deepXML + `</sheetData></worksheet>`,
			}},
			{"xlsx sharedStrings", map[string]string{
				"xl/workbook.xml":            `<workbook ` + spreadMLNS + ` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S" r:id="rId1"/></sheets></workbook>`,
				"xl/_rels/workbook.xml.rels": `<Relationships ` + relsNS + `><Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
				"xl/sharedStrings.xml":       `<sst ` + spreadMLNS + `>` + deepXML + `</sst>`,
				"xl/worksheets/sheet1.xml":   `<worksheet ` + spreadMLNS + `><sheetData/></worksheet>`,
			}},
			{"pptx presentation", map[string]string{"ppt/presentation.xml": `<p:presentation ` + presMLNS + `>` + deepXML + `</p:presentation>`}},
			{"pptx rels", map[string]string{
				"ppt/presentation.xml":            `<p:presentation ` + presMLNS + `><p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst></p:presentation>`,
				"ppt/_rels/presentation.xml.rels": `<Relationships ` + relsNS + `>` + deepXML + `</Relationships>`,
			}},
			{"pptx slide", map[string]string{
				"ppt/presentation.xml":            `<p:presentation ` + presMLNS + `><p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst></p:presentation>`,
				"ppt/_rels/presentation.xml.rels": `<Relationships ` + relsNS + `><Relationship Id="rId1" Target="slides/slide1.xml"/></Relationships>`,
				"ppt/slides/slide1.xml":           `<p:sld ` + presMLNS + `>` + deepXML + `</p:sld>`,
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := Check(writeCheckZip(t, makeZip(t, tc.entries)))
				if !errors.Is(err, errCheckLimitExceeded) {
					t.Fatalf("%s deep XML err = %v, want %v", tc.name, err, errCheckLimitExceeded)
				}
			})
		}
	})

	t.Run("row coordinate overflow does not poison first_row or range", func(t *testing.T) {
		sheetXML := `<row r="1"><c r="A1" t="inlineStr"><is><t>RealHeader</t></is></c></row>` +
			`<row r="9223372036854775807"><c r="A1048577"><v>OOB</v></c></row>` +
			`<row><c t="inlineStr"><is><t>Poison</t></is></c></row>`
		report := decodeXlsxCheck(t, makeMinimalXlsx(t, sheetXML, nil))
		s := report.Sheets[0]
		if len(s.FirstRow) != 1 || s.FirstRow[0] != "RealHeader" {
			t.Fatalf("first_row = %q, want [RealHeader]", s.FirstRow)
		}
		if s.Range != "A1:A1" {
			t.Fatalf("range = %q, want A1:A1", s.Range)
		}
	})

	t.Run("huge decimal row overflow on first row stays out of range", func(t *testing.T) {
		sheetXML := `<row r="999999999999999999999999"><c r="A1"><v>OK</v></c></row>` +
			`<row><c><v>ShouldBeIgnored</v></c></row>`
		report := decodeXlsxCheck(t, makeMinimalXlsx(t, sheetXML, nil))
		s := report.Sheets[0]
		if len(s.FirstRow) != 1 || s.FirstRow[0] != "OK" || s.Range != "A1:A1" {
			t.Fatalf("sheet = %+v, want first_row=[OK] range=A1:A1", s)
		}
	})

	t.Run("invalid row attribute does not drop or shift saved error coordinates", func(t *testing.T) {
		sheetXML := `<row r="1"><c r="A1"><v>1</v></c></row>` +
			`<row r="bad"><c t="e"><v>#NUM!</v></c></row>` +
			`<row><c t="e"><v>#DIV/0!</v></c></row>` +
			`<row><c t="e"><v>#REF!</v></c></row>`
		report := decodeXlsxCheck(t, makeMinimalXlsx(t, sheetXML, nil))
		s := report.Sheets[0]
		if s.ErrorCount != 2 || len(s.ErrorSamples) != 2 ||
			s.ErrorSamples[0] != (cellErrorSample{Cell: "A3", Code: "#DIV/0!"}) ||
			s.ErrorSamples[1] != (cellErrorSample{Cell: "A4", Code: "#REF!"}) {
			t.Fatalf("error report = count:%d samples:%+v, want A3(#DIV/0!) and A4(#REF!)", s.ErrorCount, s.ErrorSamples)
		}
	})

	t.Run("missing relationship target does not open empty-named zip entry", func(t *testing.T) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		entries := map[string]string{
			"xl/workbook.xml":            `<workbook ` + spreadMLNS + ` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="S1" r:id="rIdMissing"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships ` + relsNS + `></Relationships>`,
			"":                           `<worksheet ` + spreadMLNS + `><sheetData><row r="1"><c r="A1"><v>9</v></c></row></sheetData></worksheet>`,
		}
		for name, body := range entries {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(w, body); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := Check(writeCheckZip(t, buf.Bytes())); err == nil {
			t.Fatal("Check accepted missing relationship by opening empty-named zip entry")
		}
	})
}

func TestOfficeConcurrentRaceFree(t *testing.T) {
	dir := t.TempDir()
	writePNG(t, dir, "chart.png", 64, 48)
	mdPath := filepath.Join(dir, "doc.md")
	mdContent := []byte("# Title\n\nBody with [link](https://example.com) and **bold**.\n\n![chart](chart.png)\n\n---\n\n## Slide 2\n\n- A\n- B\n")
	if err := os.WriteFile(mdPath, mdContent, 0o600); err != nil {
		t.Fatal(err)
	}
	jsonContent := []byte(`{"sheets":[{"name":"Data","header":["K","V"],"rows":[["a",10],["b","=SUM(B2:B2)*2"]]}]}`)
	csvContent := []byte("K,V\na,10\nb,20\n")

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			outDir := filepath.Join(dir, fmt.Sprintf("w-%d", id))
			if err := os.MkdirAll(outDir, 0o755); err != nil {
				errs <- err
				return
			}
			if _, err := Docx(mdContent, dir, "Concurrent"); err != nil {
				errs <- fmt.Errorf("docx %d: %w", id, err)
				return
			}
			if _, err := Pptx(mdContent, dir, "Concurrent"); err != nil {
				errs <- fmt.Errorf("pptx %d: %w", id, err)
				return
			}
			xData, err := Xlsx(jsonContent, "Concurrent")
			if err != nil {
				errs <- fmt.Errorf("xlsx %d: %w", id, err)
				return
			}
			if _, err := XlsxFromCSV(csvContent, "CSV", "Concurrent"); err != nil {
				errs <- fmt.Errorf("csv %d: %w", id, err)
				return
			}
			xFile := filepath.Join(outDir, "book.xlsx")
			if err := os.WriteFile(xFile, xData, 0o600); err != nil {
				errs <- err
				return
			}
			if _, err := Check(xFile); err != nil {
				errs <- fmt.Errorf("check %d: %w", id, err)
				return
			}
			var stdout, stderr bytes.Buffer
			if code := Main([]string{"docx", mdPath, "-o", filepath.Join(outDir, "out.docx")}, &stdout, &stderr); code != 0 {
				errs <- fmt.Errorf("main %d: exit %d: %s", id, code, stderr.String())
				return
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// TestOfficeBoundsSeededProperty runs bounded deterministic property checks with explicit
// anti-vacuity coverage assertions across strict JSON decoding, formula parsing, and worksheet
// row/error coordinate state transitions.
func TestOfficeBoundsSeededProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x0ff1ce2026, 0x5eed1234))

	t.Run("strict workbook JSON decoder invariants", func(t *testing.T) {
		var validHits, duplicateHits, unknownHits, nullElemHits, negWidthHits int
		for i := range 200 {
			switch i % 5 {
			case 0:
				// Valid random workbook with optional fields and null cells.
				w := float64(rng.IntN(300))
				fr := rng.IntN(2) == 1
				raw := fmt.Sprintf(`{"sheets":[{"name":"S%d","header":["A","B"],"rows":[["x",%d],[null,%t]],"widths":[0,%.1f],"formats":["","#,##0"],"freeze":%t}]}`,
					i, rng.IntN(1000), rng.IntN(2) == 1, w, fr)
				if _, err := Xlsx([]byte(raw), "Prop"); err != nil {
					t.Fatalf("iter %d valid JSON rejected: %v\n%s", i, err, raw)
				}
				validHits++
			case 1:
				// Duplicate key mutation must always be rejected.
				raw := fmt.Sprintf(`{"sheets":[{"name":"S%d","rows":[[%d]],"rows":[[1]]}]}`, i, rng.IntN(100))
				if _, err := Xlsx([]byte(raw), "Prop"); err == nil {
					t.Fatalf("iter %d duplicate key accepted: %s", i, raw)
				}
				duplicateHits++
			case 2:
				// Unknown or case-folded key mutation must always be rejected.
				badKey := []string{"headers", "format", "width", "FREEZE", "Rows"}[rng.IntN(5)]
				raw := fmt.Sprintf(`{"sheets":[{"name":"S%d",%q:["x"],"rows":[[1]]}]}`, i, badKey)
				if _, err := Xlsx([]byte(raw), "Prop"); err == nil {
					t.Fatalf("iter %d unknown/folded key %q accepted: %s", i, badKey, raw)
				}
				unknownHits++
			case 3:
				// Null element inside sheets/rows/header/formats/widths must always be rejected.
				muts := []string{
					`{"sheets":[null]}`,
					`{"sheets":[{"rows":[null]}]}`,
					`{"sheets":[{"header":[null],"rows":[[1]]}]}`,
					`{"sheets":[{"formats":[null],"rows":[[1]]}]}`,
					`{"sheets":[{"widths":[null],"rows":[[1]]}]}`,
				}
				raw := muts[rng.IntN(len(muts))]
				if _, err := Xlsx([]byte(raw), "Prop"); err == nil {
					t.Fatalf("iter %d null element accepted: %s", i, raw)
				}
				nullElemHits++
			case 4:
				// Negative column width must always be rejected.
				neg := -(rng.Float64()*50 + 0.1)
				raw := fmt.Sprintf(`{"sheets":[{"widths":[%.2f],"rows":[[1]]}]}`, neg)
				if _, err := Xlsx([]byte(raw), "Prop"); err == nil {
					t.Fatalf("iter %d negative width accepted: %s", i, raw)
				}
				negWidthHits++
			}
		}
		if validHits == 0 || duplicateHits == 0 || unknownHits == 0 || nullElemHits == 0 || negWidthHits == 0 {
			t.Fatalf("vacuous JSON property coverage: valid=%d dup=%d unknown=%d null=%d neg=%d",
				validHits, duplicateHits, unknownHits, nullElemHits, negWidthHits)
		}
	})

	t.Run("sheetErrors and worksheet row coordinate state machine invariants", func(t *testing.T) {
		var validRowHits, badRowHits, overflowRowHits, errorSampleHits int
		for iter := range 80 {
			var xmlRows strings.Builder
			modelRow := 0
			modelValid := false
			wantErrs := 0
			for step := range 12 {
				kind := rng.IntN(4)
				switch kind {
				case 0: // explicit valid row (monotonic)
					if modelRow < maxRows-10 {
						modelRow += 1 + rng.IntN(5)
					}
					if modelRow > maxRows {
						modelRow = maxRows
					}
					modelValid = true
					validRowHits++
					if step%2 == 0 {
						fmt.Fprintf(&xmlRows, `<row r="%d"><c t="e"><v>#DIV/0!</v></c></row>`, modelRow)
						wantErrs++
						errorSampleHits++
					} else {
						fmt.Fprintf(&xmlRows, `<row r="%d"><c><v>%d</v></c></row>`, modelRow, iter+step)
					}
				case 1: // implicit row
					if modelRow <= maxRows {
						modelRow++
					}
					modelValid = modelRow > 0 && modelRow <= maxRows
					fmt.Fprintf(&xmlRows, `<row><c t="e"><v>#REF!</v></c></row>`)
					if modelValid {
						wantErrs++
						errorSampleHits++
					}
				case 2: // malformed explicit row attribute
					if modelRow <= maxRows {
						modelRow++
					}
					modelValid = false
					badRowHits++
					bad := []string{"bad", "0", "-7"}[rng.IntN(3)]
					fmt.Fprintf(&xmlRows, `<row r="%s"><c t="e"><v>#NUM!</v></c></row>`, bad)
				case 3: // overflow row attribute (> maxRows)
					modelRow = maxRows + 1
					modelValid = false
					overflowRowHits++
					big := []string{strconv.Itoa(maxRows + 1), "9223372036854775807", "9999999999999999999999"}[rng.IntN(3)]
					fmt.Fprintf(&xmlRows, `<row r="%s"><c t="e"><v>#VALUE!</v></c></row>`, big)
				}
			}
			report := decodeXlsxCheck(t, makeMinimalXlsx(t, xmlRows.String(), nil))
			s := report.Sheets[0]
			if s.ErrorCount != wantErrs {
				t.Fatalf("iter %d error_count = %d, want %d\nxml: %s", iter, s.ErrorCount, wantErrs, xmlRows.String())
			}
			if len(s.ErrorSamples) > errorSampleLimit {
				t.Fatalf("iter %d error_samples len %d exceeds %d", iter, len(s.ErrorSamples), errorSampleLimit)
			}
			for _, sample := range s.ErrorSamples {
				col, row := parseSheetRef(sample.Cell)
				if col < 1 || col > maxCols || row < 1 || row > maxRows {
					t.Fatalf("iter %d out-of-bounds error sample cell %q", iter, sample.Cell)
				}
			}
		}
		if validRowHits == 0 || badRowHits == 0 || overflowRowHits == 0 || errorSampleHits == 0 {
			t.Fatalf("vacuous row-state coverage: valid=%d bad=%d overflow=%d errors=%d",
				validRowHits, badRowHits, overflowRowHits, errorSampleHits)
		}
	})
}
