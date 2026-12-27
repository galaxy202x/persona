package office

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tightCheckLimits shrinks the decompression budgets so a few kilobytes of
// highly repetitive XML exercise the same checks a real zip bomb would hit at
// the shipped defaults. Container and structural limits stay at production
// values unless a test narrows them on purpose.
func tightCheckLimits() checkLimits {
	return checkLimits{
		zipBytes:   maxCheckZipBytes,
		zipEntries: maxCheckZipEntries,
		partBytes:  1024,
		totalBytes: 4096,
		sheets:     maxCheckSheets,
		slides:     maxCheckSlides,
		paraDepth:  maxDocxParaDepth,
	}
}

func writeCheckZip(t *testing.T, data []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "archive.zip")
	if err := os.WriteFile(name, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return name
}

func checkZipWithLimits(t *testing.T, data []byte, lim checkLimits) (map[string]any, error) {
	t.Helper()
	return checkFile(writeCheckZip(t, data), lim)
}

const (
	wordMLNS   = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`
	spreadMLNS = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"`
	presMLNS   = `xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"` +
		` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	relsNS = `xmlns="http://schemas.openxmlformats.org/package/2006/relationships"`
)

func bombDocxEntries(repeated int) map[string]string {
	body := strings.Repeat("A", repeated)
	return map[string]string{
		"word/document.xml": `<w:document ` + wordMLNS + `><w:body><w:p><w:r><w:t>` +
			body + `</w:t></w:r></w:p></w:body></w:document>`,
	}
}

func bombSlideXML(repeated int) string {
	chunk := `<a:p><a:r><a:t>` + strings.Repeat("B", repeated) + `</a:t></a:r></a:p>`
	return `<p:sld ` + presMLNS + `><p:cSld><p:spTree><p:sp><p:txBody><a:bodyPr/>` +
		chunk + `</p:txBody></p:sp></p:spTree></p:cSld></p:sld>`
}

func bombPptxEntries(repeated int) map[string]string {
	return map[string]string{
		"ppt/presentation.xml":            `<p:presentation ` + presMLNS + `><p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst></p:presentation>`,
		"ppt/_rels/presentation.xml.rels": `<Relationships ` + relsNS + `><Relationship Id="rId1" Target="slides/slide1.xml"/></Relationships>`,
		"ppt/slides/slide1.xml":           bombSlideXML(repeated),
	}
}

// TestCheckPartDecompressionBombs verifies that a small, highly compressible
// XML part is rejected by the declared-size check before any large expansion,
// for every supported Office kind.
func TestCheckPartDecompressionBombs(t *testing.T) {
	const bombPayload = 64 << 10 // 64 KiB of repeated text, far above the tight part limit.

	cases := []struct {
		kind string
		data []byte
	}{
		{"docx", makeZip(t, bombDocxEntries(bombPayload))},
		{"xlsx", makeMinimalXlsx(t, strings.Repeat(`<c><v>1</v></c>`, 2000), nil)},
		{"pptx", makeZip(t, bombPptxEntries(bombPayload))},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			data := tc.data
			// The on-disk archive must stay small even though the part expands:
			// this is the zip-bomb shape the bounds exist to stop.
			if len(data) > bombPayload/8 {
				t.Fatalf("%s archive is %d bytes, expected high compression under %d", tc.kind, len(data), bombPayload/8)
			}
			_, err := checkZipWithLimits(t, data, tightCheckLimits())
			if !errors.Is(err, errCheckLimitExceeded) {
				t.Fatalf("%s bomb error = %v, want %v", tc.kind, err, errCheckLimitExceeded)
			}
		})
	}
}

// TestCheckDefaultPartLimitRejectsRealBomb proves the shipped defaults (not
// only injected test budgets) stop a member that expands past 16 MiB.
func TestCheckDefaultPartLimitRejectsRealBomb(t *testing.T) {
	repeated := int(maxCheckPartBytes) + (1 << 20)
	data := makeZip(t, bombDocxEntries(repeated))
	if int64(len(data)) > maxCheckZipBytes {
		t.Fatalf("compressed bomb %d bytes exceeds the on-disk zip bound", len(data))
	}
	_, err := Check(writeCheckZip(t, data))
	if !errors.Is(err, errCheckLimitExceeded) {
		t.Fatalf("default-limit bomb error = %v, want %v", err, errCheckLimitExceeded)
	}
}

// TestCheckForgedUncompressedSizeStillBounded feeds an archive whose central
// directory understates the member size while the real deflate stream is much
// larger. The archive must be rejected; archive/zip's own checksum reader may
// detect the lie first, while TestCheckPartReaderStreamBudget proves the
// package's own stream cap is independent of the header.
func TestCheckForgedUncompressedSizeStillBounded(t *testing.T) {
	actual := 8 << 10
	data := makeZip(t, bombDocxEntries(actual))
	forged := forgeEntryUncompressedSize(t, data, "word/document.xml", 64)

	lim := tightCheckLimits()
	lim.totalBytes = 1 << 20 // only the per-part bound should matter.
	_, err := checkZipWithLimits(t, forged, lim)
	if err == nil {
		t.Fatal("forged uncompressed size was accepted")
	}
	if !errors.Is(err, errCheckLimitExceeded) && !errors.Is(err, zip.ErrFormat) {
		t.Fatalf("forged-header error = %v, want %v or %v", err, errCheckLimitExceeded, zip.ErrFormat)
	}
}

// endlessReader supplies bytes forever without trusting any header.
type endlessReader struct{}

func (endlessReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'A'
	}
	return len(p), nil
}

// TestCheckPartReaderStreamBudget exercises the bounded reader directly: it
// must stop at the per-part cap and at the shared total even when the source
// stream never ends and no zip metadata is involved.
func TestCheckPartReaderStreamBudget(t *testing.T) {
	t.Run("per-part cap", func(t *testing.T) {
		g := newCheckGuard(checkLimits{partBytes: 64, totalBytes: 1 << 20})
		pr := &checkPartReader{r: endlessReader{}, g: g, partLeft: g.lim.partBytes}
		read, err := drainPartReader(pr)
		if !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("error = %v, want %v", err, errCheckLimitExceeded)
		}
		if read != 64 {
			t.Fatalf("read %d bytes, want exactly 64 before the cap", read)
		}
	})

	t.Run("shared total cap", func(t *testing.T) {
		g := newCheckGuard(checkLimits{partBytes: 1 << 20, totalBytes: 100})
		pr := &checkPartReader{r: endlessReader{}, g: g, partLeft: g.lim.partBytes}
		read, err := drainPartReader(pr)
		if !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("error = %v, want %v", err, errCheckLimitExceeded)
		}
		if read != 100 {
			t.Fatalf("read %d bytes, want exactly 100 before the total cap", read)
		}
	})

	t.Run("exact EOF at the cap is not an overrun", func(t *testing.T) {
		g := newCheckGuard(checkLimits{partBytes: 64, totalBytes: 1 << 20})
		pr := &checkPartReader{r: bytes.NewReader(make([]byte, 64)), g: g, partLeft: g.lim.partBytes}
		read, err := drainPartReader(pr)
		if read != 64 || !errors.Is(err, io.EOF) {
			t.Fatalf("read=%d err=%v, want 64 and EOF", read, err)
		}
	})
}

func drainPartReader(pr *checkPartReader) (int, error) {
	var total int
	buf := make([]byte, 4096)
	for {
		n, err := pr.Read(buf)
		total += n
		if err != nil {
			return total, err
		}
	}
}

// TestCheckTotalBudgetRepeatedPart makes every sheet/slide reference the same
// large target. Re-reading it must spend one shared archive budget until the
// aggregate limit rejects the next reference.
func TestCheckTotalBudgetRepeatedPart(t *testing.T) {
	sheetXML := `<worksheet ` + spreadMLNS + `><sheetData><row r="1">` +
		strings.Repeat(`<c><v>7</v></c>`, 150) + `</row></sheetData></worksheet>`
	slideXML := `<p:sld ` + presMLNS + `><p:cSld><p:spTree><p:sp><p:txBody><a:bodyPr/>` +
		strings.Repeat(`<a:p><a:r><a:t>x</a:t></a:r></a:p>`, 68) +
		`</p:txBody></p:sp></p:spTree></p:cSld></p:sld>`

	lim := tightCheckLimits()
	lim.partBytes = 1 << 20 // per-part bound is generous; the shared total is the trap.
	lim.totalBytes = 8192

	t.Run("xlsx repeated sheets", func(t *testing.T) {
		entries := repeatedTargetXlsx(6, "worksheets/big.xml", sheetXML)
		data := makeZip(t, entries)
		_, err := checkZipWithLimits(t, data, lim)
		if !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("repeated sheets error = %v, want %v", err, errCheckLimitExceeded)
		}
		if !strings.Contains(err.Error(), "budget") {
			t.Fatalf("error should name the archive budget, got %v", err)
		}
	})

	t.Run("pptx repeated slides", func(t *testing.T) {
		entries := repeatedTargetPptx(6, "slides/big.xml", slideXML)
		data := makeZip(t, entries)
		_, err := checkZipWithLimits(t, data, lim)
		if !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("repeated slides error = %v, want %v", err, errCheckLimitExceeded)
		}
		if !strings.Contains(err.Error(), "budget") {
			t.Fatalf("error should name the archive budget, got %v", err)
		}
	})
}

func repeatedTargetXlsx(count int, target string, partXML string) map[string]string {
	var workbook, rels strings.Builder
	workbook.WriteString(`<workbook ` + spreadMLNS + ` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>`)
	rels.WriteString(`<Relationships ` + relsNS + `>`)
	for i := 1; i <= count; i++ {
		rID := fmt.Sprintf("rId%d", i)
		fmt.Fprintf(&workbook, `<sheet name="Sheet%d" r:id="%s"/>`, i, rID)
		fmt.Fprintf(&rels, `<Relationship Id="%s" Target="%s"/>`, rID, target)
	}
	workbook.WriteString(`</sheets></workbook>`)
	rels.WriteString(`</Relationships>`)
	return map[string]string{
		"xl/workbook.xml":            workbook.String(),
		"xl/_rels/workbook.xml.rels": rels.String(),
		"xl/" + target:               partXML,
	}
}

func repeatedTargetPptx(count int, target string, partXML string) map[string]string {
	var presentation, rels strings.Builder
	presentation.WriteString(`<p:presentation ` + presMLNS + `><p:sldIdLst>`)
	rels.WriteString(`<Relationships ` + relsNS + `>`)
	for i := 1; i <= count; i++ {
		rID := fmt.Sprintf("rId%d", i)
		fmt.Fprintf(&presentation, `<p:sldId id="%d" r:id="%s"/>`, 255+i, rID)
		fmt.Fprintf(&rels, `<Relationship Id="%s" Target="%s"/>`, rID, target)
	}
	presentation.WriteString(`</p:sldIdLst></p:presentation>`)
	rels.WriteString(`</Relationships>`)
	return map[string]string{
		"ppt/presentation.xml":            presentation.String(),
		"ppt/_rels/presentation.xml.rels": rels.String(),
		"ppt/" + target:                   partXML,
	}
}

// TestCheckEntryCountBound rejects archives with more members than allowed and
// accepts the boundary count with a real document part.
func TestCheckEntryCountBound(t *testing.T) {
	tooMany := maxCheckZipEntries + 1
	entries := make(map[string]string, tooMany)
	for i := range tooMany {
		entries[fmt.Sprintf("junk/part-%05d.xml", i)] = `<j/>`
	}
	data := makeZip(t, entries)
	_, err := Check(writeCheckZip(t, data))
	if !errors.Is(err, errCheckLimitExceeded) || !strings.Contains(err.Error(), "too many entries") {
		t.Fatalf("entry-count error = %v, want entry limit", err)
	}

	atBound := make(map[string]string, maxCheckZipEntries)
	atBound["word/document.xml"] = validDocxXML()
	for i := range maxCheckZipEntries - 1 {
		atBound[fmt.Sprintf("junk/part-%05d.xml", i)] = `<j/>`
	}
	boundData := makeZip(t, atBound)
	if _, err := Check(writeCheckZip(t, boundData)); err != nil {
		t.Fatalf("exactly %d entries should pass, got %v", maxCheckZipEntries, err)
	}
}

// TestCheckParagraphNestingDepthBound verifies the docx paragraph stack cap and
// its inclusive boundary.
func TestCheckParagraphNestingDepthBound(t *testing.T) {
	nested := func(depth int) string {
		return `<w:document ` + wordMLNS + `><w:body>` +
			strings.Repeat(`<w:p>`, depth) +
			strings.Repeat(`</w:p>`, depth) +
			`</w:body></w:document>`
	}

	if _, err := Check(writeCheckZip(t, makeZip(t, map[string]string{
		"word/document.xml": nested(maxDocxParaDepth + 1),
	}))); !errors.Is(err, errCheckLimitExceeded) {
		t.Fatalf("deep nesting error = %v, want %v", err, errCheckLimitExceeded)
	}

	if _, err := Check(writeCheckZip(t, makeZip(t, map[string]string{
		"word/document.xml": nested(maxDocxParaDepth),
	}))); err != nil {
		t.Fatalf("depth at the limit should pass, got %v", err)
	}
}

// TestCheckSheetAndSlideCountBounds checks the structural count caps.
func TestCheckSheetAndSlideCountBounds(t *testing.T) {
	sheets := make([]string, maxCheckSheets+1)
	for i := range sheets {
		sheets[i] = fmt.Sprintf(`<sheet name="Sheet%d" r:id="rId%d"/>`, i+1, i+1)
	}
	xlsx := makeZip(t, map[string]string{
		"xl/workbook.xml": `<workbook ` + spreadMLNS +
			` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>` +
			strings.Join(sheets, "") + `</sheets></workbook>`,
	})
	if _, err := Check(writeCheckZip(t, xlsx)); !errors.Is(err, errCheckLimitExceeded) {
		t.Fatalf("sheet count error = %v, want %v", err, errCheckLimitExceeded)
	}

	slides := make([]string, maxCheckSlides+1)
	for i := range slides {
		slides[i] = fmt.Sprintf(`<p:sldId id="%d" r:id="rId%d"/>`, 256+i, i+1)
	}
	pptx := makeZip(t, map[string]string{
		"ppt/presentation.xml": `<p:presentation ` + presMLNS + `><p:sldIdLst>` +
			strings.Join(slides, "") + `</p:sldIdLst></p:presentation>`,
	})
	if _, err := Check(writeCheckZip(t, pptx)); !errors.Is(err, errCheckLimitExceeded) {
		t.Fatalf("slide count error = %v, want %v", err, errCheckLimitExceeded)
	}
}

// TestCheckFileLevelBounds covers the regular-file and on-disk size prechecks.
func TestCheckFileLevelBounds(t *testing.T) {
	dir := t.TempDir()
	if _, err := checkFile(dir, defaultCheckLimits()); err == nil ||
		!strings.Contains(err.Error(), "regular file") {
		t.Fatalf("directory error = %v, want regular-file rejection", err)
	}

	small := makeZip(t, map[string]string{"word/document.xml": validDocxXML()})
	lim := defaultCheckLimits()
	lim.zipBytes = 1
	if _, err := checkZipWithLimits(t, small, lim); err == nil ||
		!strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized file error = %v, want size rejection", err)
	}

	textPath := writeCheckZip(t, []byte("this is not a zip"))
	if _, err := Check(textPath); err == nil || !strings.Contains(err.Error(), "not an Office file") {
		t.Fatalf("non-zip error = %v, want not-an-Office-file", err)
	}
}

// TestCheckAcceptsValidOffice ensures ordinary documents of all three kinds
// still check successfully under the tightened reader.
func TestCheckAcceptsValidOffice(t *testing.T) {
	docx := makeZip(t, map[string]string{"word/document.xml": validDocxXML()})
	info := check(t, docx, ".docx")
	if info["type"] != "docx" || info["headings"] == nil {
		t.Fatalf("docx report = %v", info)
	}

	xlsx := makeMinimalXlsx(t, `<row r="1"><c r="A1" t="inlineStr"><is><t>Cell</t></is></c></row>`, nil)
	xInfo := check(t, xlsx, ".xlsx")
	if xInfo["type"] != "xlsx" {
		t.Fatalf("xlsx report = %v", xInfo)
	}
	if sheets, _ := xInfo["sheets"].([]any); len(sheets) != 1 {
		t.Fatalf("xlsx sheets = %#v, want 1", xInfo["sheets"])
	}

	pptx := makeZip(t, minimalPptxEntries())
	pInfo := check(t, pptx, ".pptx")
	if pInfo["type"] != "pptx" {
		t.Fatalf("pptx report = %v", pInfo)
	}
	if slides, _ := pInfo["slides"].([]any); len(slides) != 1 {
		t.Fatalf("pptx slides = %#v, want 1", pInfo["slides"])
	}
}

func validDocxXML() string {
	return `<w:document ` + wordMLNS + `><w:body>` +
		`<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Head</w:t></w:r></w:p>` +
		`<w:p><w:r><w:t>Body</w:t></w:r></w:p>` +
		`</w:body></w:document>`
}

func minimalPptxEntries() map[string]string {
	return map[string]string{
		"ppt/presentation.xml": `<p:presentation ` + presMLNS + `><p:sldIdLst>` +
			`<p:sldId id="256" r:id="rId1"/></p:sldIdLst></p:presentation>`,
		"ppt/_rels/presentation.xml.rels": `<Relationships ` + relsNS + `>` +
			`<Relationship Id="rId1" Target="slides/slide1.xml"/></Relationships>`,
		"ppt/slides/slide1.xml": `<p:sld ` + presMLNS + `><p:cSld><p:spTree><p:sp>` +
			`<p:txBody><a:bodyPr/><a:p><a:r><a:t>Slide</a:t></a:r></a:p></p:txBody></p:sp>` +
			`</p:spTree></p:cSld></p:sld>`,
	}
}

// forgeEntryUncompressedSize rewrites the uncompressed-size field of one
// central-directory entry (and its local header) to a smaller value while
// leaving the real deflate stream intact. It simulates a malicious zip header.
func forgeEntryUncompressedSize(t *testing.T, data []byte, member string, forged uint32) []byte {
	t.Helper()
	out := append([]byte(nil), data...)
	eocd := bytes.LastIndex(out, []byte{0x50, 0x4b, 0x05, 0x06})
	if eocd < 0 {
		t.Fatal("end of central directory record not found")
	}
	commentLen := int(binary.LittleEndian.Uint16(out[eocd+20 : eocd+22]))
	if eocd+22+commentLen != len(out) {
		t.Fatalf("EOCD at %d does not end at file length %d", eocd, len(out))
	}
	count := int(binary.LittleEndian.Uint16(out[eocd+10 : eocd+12]))
	cdOffset := int(binary.LittleEndian.Uint32(out[eocd+16 : eocd+20]))
	off := cdOffset
	for i := range count {
		if off+46 > len(out) || binary.LittleEndian.Uint32(out[off:off+4]) != 0x02014b50 {
			t.Fatalf("central directory entry %d at offset %d is invalid", i, off)
		}
		nameLen := int(binary.LittleEndian.Uint16(out[off+28 : off+30]))
		extraLen := int(binary.LittleEndian.Uint16(out[off+30 : off+32]))
		commentLen := int(binary.LittleEndian.Uint16(out[off+32 : off+34]))
		name := string(out[off+46 : off+46+nameLen])
		if name == member {
			binary.LittleEndian.PutUint32(out[off+24:off+28], forged)
			local := int(binary.LittleEndian.Uint32(out[off+42 : off+46]))
			binary.LittleEndian.PutUint32(out[local+22:local+26], forged)
			return out
		}
		off += 46 + nameLen + extraLen + commentLen
	}
	t.Fatalf("member %q not found in central directory", member)
	return nil
}
