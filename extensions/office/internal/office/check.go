package office

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/office/internal/lazyre"
)

// Boundaries for checking an untrusted Office archive. They sit far above the
// size of any ordinary document while stopping a small, highly compressed file
// from expanding into gigabytes of XML or an enormous member table.
const (
	maxCheckZipBytes   int64 = 100 << 20 // at most 100 MiB on disk
	maxCheckZipEntries       = 4096
	maxCheckPartBytes  int64 = 16 << 20 // at most 16 MiB decompressed per XML part
	maxCheckTotalBytes int64 = 64 << 20 // at most 64 MiB decompressed across all parts
	maxCheckSheets           = 256
	maxCheckSlides           = 500
	maxDocxParaDepth         = 64
	maxCheckXMLDepth         = 256
)

// errCheckLimitExceeded marks an archive that crosses one of the check bounds.
// Callers wrap it with context so errors.Is still finds the sentinel.
var errCheckLimitExceeded = errors.New("office check limit exceeded")

// checkLimits are the bounds one Check run enforces. Production uses
// defaultCheckLimits; tests substitute smaller values to exercise the same
// code paths with compact fixtures without changing the shipped defaults.
type checkLimits struct {
	zipBytes   int64
	zipEntries int
	partBytes  int64
	totalBytes int64
	sheets     int
	slides     int
	paraDepth  int
	xmlDepth   int
}

func defaultCheckLimits() checkLimits {
	return checkLimits{
		zipBytes:   maxCheckZipBytes,
		zipEntries: maxCheckZipEntries,
		partBytes:  maxCheckPartBytes,
		totalBytes: maxCheckTotalBytes,
		sheets:     maxCheckSheets,
		slides:     maxCheckSlides,
		paraDepth:  maxDocxParaDepth,
		xmlDepth:   maxCheckXMLDepth,
	}
}

// checkGuard owns the archive-wide decompression budget. The budget is spent on
// bytes actually read, so a part that is referenced repeatedly (several sheets
// or slides pointing at one target) draws down the same pool, and a header that
// understates the real size cannot bypass the stream bound.
type checkGuard struct {
	lim       checkLimits
	totalLeft int64
}

func newCheckGuard(lim checkLimits) *checkGuard {
	return &checkGuard{lim: lim, totalLeft: lim.totalBytes}
}

// checkPartReader caps one XML part at both the per-part bound and whatever
// remains of the archive-wide budget. It never trusts the zip header for the
// cap: bytes are counted from the underlying decompression stream.
type checkPartReader struct {
	r        io.Reader
	g        *checkGuard
	partLeft int64
}

func (pr *checkPartReader) Read(p []byte) (int, error) {
	allowed := min(pr.partLeft, pr.g.totalLeft)
	if allowed <= 0 {
		// The quota is spent. Probe the stream once to tell a part that ended
		// exactly at the limit (real EOF) from one that still has bytes (bomb).
		var probe [1]byte
		n, err := pr.r.Read(probe[:])
		if n == 0 && errors.Is(err, io.EOF) {
			return 0, io.EOF
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		return 0, errCheckLimitExceeded
	}
	if int64(len(p)) > allowed {
		p = p[:allowed]
	}
	n, err := pr.r.Read(p)
	if n > 0 {
		pr.partLeft -= int64(n)
		pr.g.totalLeft -= int64(n)
		if pr.g.totalLeft < 0 {
			pr.g.totalLeft = 0
		}
	}
	return n, err
}

// Check says what is in a .docx, .xlsx or .pptx (Persona's or anyone's), for whoever made it to look over: a
// document's headings and how many paragraphs, list items, tables and pictures; a workbook's sheets with their range,
// cells, formulas and first row; a deck's slides with their titles, pictures and tables.
func Check(file string) (map[string]any, error) {
	return checkFile(file, defaultCheckLimits())
}

func checkFile(file string, lim checkLimits) (map[string]any, error) {
	base := filepath.Base(file)
	// Stat before Open so a FIFO/named pipe is rejected without blocking.
	info, err := os.Stat(file)
	if err != nil {
		return nil, fmt.Errorf("%s is not an Office file: %w", base, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", base)
	}
	if info.Size() > lim.zipBytes {
		return nil, fmt.Errorf("%s is too large: %d bytes (limit %d): %w",
			base, info.Size(), lim.zipBytes, errCheckLimitExceeded)
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("%s is not an Office file: %w", base, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%s is not an Office file: %w", base, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", base)
	}
	if fi.Size() > lim.zipBytes {
		return nil, fmt.Errorf("%s is too large: %d bytes (limit %d): %w",
			base, fi.Size(), lim.zipBytes, errCheckLimitExceeded)
	}
	files, err := openCheckZip(f, fi.Size(), base, lim)
	if err != nil {
		return nil, err
	}
	g := newCheckGuard(lim)
	switch {
	case files["word/document.xml"] != nil:
		return checkDocx(files, g)
	case files["xl/workbook.xml"] != nil:
		return checkXlsx(files, g)
	case files["ppt/presentation.xml"] != nil:
		return checkPptx(files, g)
	}
	return nil, fmt.Errorf("%s is not a Word, Excel or PowerPoint file", base)
}

func checkBytes(data []byte, name string, lim checkLimits) (any, error) {
	if int64(len(data)) > lim.zipBytes {
		return nil, fmt.Errorf("%s is too large: %d bytes (limit %d): %w",
			name, len(data), lim.zipBytes, errCheckLimitExceeded)
	}
	files, err := openCheckZip(bytes.NewReader(data), int64(len(data)), name, lim)
	if err != nil {
		return nil, err
	}
	g := newCheckGuard(lim)
	switch {
	case files["word/document.xml"] != nil:
		return checkDocx(files, g)
	case files["xl/workbook.xml"] != nil:
		return checkXlsx(files, g)
	case files["ppt/presentation.xml"] != nil:
		return checkPptx(files, g)
	}
	return nil, fmt.Errorf("%s is not a Word, Excel or PowerPoint file", name)
}

func openCheckZip(r io.ReaderAt, size int64, name string, lim checkLimits) (map[string]*zip.File, error) {
	z, err := zip.NewReader(r, size)
	if err != nil {
		return nil, fmt.Errorf("%s is not an Office file: %w", name, err)
	}
	if len(z.File) > lim.zipEntries {
		return nil, fmt.Errorf("%s has too many entries: %d (limit %d): %w",
			name, len(z.File), lim.zipEntries, errCheckLimitExceeded)
	}
	files := make(map[string]*zip.File, len(z.File))
	for _, f := range z.File {
		if files[f.Name] != nil {
			return nil, fmt.Errorf("%s: duplicate archive member", name)
		}
		files[f.Name] = f
	}
	return files, nil
}

// nextToken reads the next XML token while enforcing the archive's element nesting depth bound.
func (g *checkGuard) nextToken(d *xml.Decoder, depth *int) (xml.Token, error) {
	tok, err := d.Token()
	if err != nil {
		return nil, err
	}
	limit := g.lim.xmlDepth
	if limit <= 0 {
		limit = maxCheckXMLDepth
	}
	switch tok.(type) {
	case xml.StartElement:
		*depth++
		if *depth > limit {
			return nil, fmt.Errorf("%w: XML nesting deeper than %d", errCheckLimitExceeded, limit)
		}
	case xml.EndElement:
		if *depth > 0 {
			*depth--
		}
	}
	return tok, nil
}

// open returns a bounded XML decoder for one archive member. A declared size
// above the per-part bound or the remaining archive budget is rejected before
// decompression; the stream reader enforces both bounds even when the header
// lies about the size.
func (g *checkGuard) open(files map[string]*zip.File, name string) (*xml.Decoder, func(), error) {
	f := files[name]
	if f == nil {
		return nil, nil, fmt.Errorf("%s is missing", name)
	}
	if size := f.UncompressedSize64; size > 0 {
		if size > uint64(g.lim.partBytes) {
			return nil, nil, fmt.Errorf("%s: %w: declared %d bytes exceeds the %d-byte part limit",
				name, errCheckLimitExceeded, size, g.lim.partBytes)
		}
		if size > uint64(g.totalLeft) {
			return nil, nil, fmt.Errorf("%s: %w: declared %d bytes exceeds the %d bytes left in the archive budget",
				name, errCheckLimitExceeded, size, g.totalLeft)
		}
	}
	r, err := f.Open()
	if err != nil {
		return nil, nil, err
	}
	part := &checkPartReader{r: r, g: g, partLeft: g.lim.partBytes}
	return xml.NewDecoder(part), func() { r.Close() }, nil
}

func checkDocx(files map[string]*zip.File, g *checkGuard) (map[string]any, error) {
	d, done, err := g.open(files, "word/document.xml")
	if err != nil {
		return nil, err
	}
	defer done()
	type docxPara struct {
		style    string
		numbered bool
		depth    int
		inBox    bool
		text     strings.Builder
	}
	var headings []string
	var stack []*docxPara
	paras, items, tables, pictures, chars := 0, 0, 0, 0, 0
	inT, depth, boxDepth, xmlDepth := false, 0, 0, 0
	for {
		tok, err := g.nextToken(d, &xmlDepth)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("word/document.xml: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "tbl":
				if depth == 0 && boxDepth == 0 {
					tables++
				}
				depth++
			case "txbxContent":
				boxDepth++
			case "p":
				if len(stack) >= g.lim.paraDepth {
					return nil, fmt.Errorf("word/document.xml: %w: paragraph nesting deeper than %d",
						errCheckLimitExceeded, g.lim.paraDepth)
				}
				stack = append(stack, &docxPara{depth: depth, inBox: boxDepth > 0})
			case "pStyle":
				if len(stack) > 0 {
					stack[len(stack)-1].style = attr(t, "val")
				}
			case "numId":
				if len(stack) > 0 {
					v := attr(t, "val")
					stack[len(stack)-1].numbered = v != "" && v != "0"
				}
			case "t":
				inT = true
			case "tab", "br", "cr":
				if len(stack) > 0 {
					stack[len(stack)-1].text.WriteByte(' ')
				}
			case "drawing", "pict":
				pictures++
			}
		case xml.CharData:
			if inT && len(stack) > 0 {
				stack[len(stack)-1].text.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "tbl":
				if depth > 0 {
					depth--
				}
			case "txbxContent":
				if boxDepth > 0 {
					boxDepth--
				}
			case "p":
				inT = false
				if len(stack) == 0 {
					continue
				}
				cur := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				s := strings.TrimSpace(cur.text.String())
				chars += len([]rune(s))
				if s == "" || cur.inBox {
					continue
				}
				switch l := strings.ToLower(cur.style); {
				case strings.HasPrefix(l, "heading") || l == "title":
					headings = append(headings, s)
				case cur.numbered:
					items++
				case cur.depth == 0:
					paras++
				}
			}
		}
	}
	return map[string]any{"type": "docx", "headings": capped(headings, 40), "paragraphs": paras, "list_items": items,
		"tables": tables, "pictures": pictures, "characters": chars}, nil
}

var refRE = lazyre.New(`^\$?([A-Z]+)\$?(\d+)$`)

const firstRowLimit = 30

func checkXlsx(files map[string]*zip.File, g *checkGuard) (map[string]any, error) {
	sheets, err := readWorkbookSheets(files, g)
	if err != nil {
		return nil, err
	}
	targets, err := relTargets(files, g, "xl/_rels/workbook.xml.rels", "xl")
	if err != nil {
		return nil, err
	}
	shared, err := sharedStrings(files, g)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, s := range sheets {
		rel := targets[s.id]
		if rel.target == "" {
			return nil, fmt.Errorf("sheet %q: missing relationship target %q", s.name, s.id)
		}
		root, ok := sheetRelationshipRoot(rel.typ)
		if !ok {
			return nil, fmt.Errorf("sheet %q: unsupported relationship type", s.name)
		}
		info, err := checkSheetWith(files, g, rel.target, shared, root)
		if err != nil {
			return nil, fmt.Errorf("sheet %q: %w", s.name, err)
		}
		info["name"] = s.name
		if s.state == "hidden" || s.state == "veryHidden" {
			info["visibility"] = s.state
		}
		out = append(out, info)
	}
	return map[string]any{"type": "xlsx", "sheets": out}, nil
}

type workbookSheetRef struct {
	name  string
	id    string
	state string
}

func readWorkbookSheets(files map[string]*zip.File, g *checkGuard) ([]workbookSheetRef, error) {
	d, done, err := g.open(files, "xl/workbook.xml")
	if err != nil {
		return nil, err
	}
	defer done()
	var sheets []workbookSheetRef
	xmlDepth, inSheets := 0, false
	for {
		tok, err := g.nextToken(d, &xmlDepth)
		if errors.Is(err, io.EOF) {
			return sheets, nil
		}
		if err != nil {
			return nil, fmt.Errorf("xl/workbook.xml: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case xmlDepth == 2 && t.Name.Local == "sheets":
				inSheets = true
			case inSheets && xmlDepth == 3 && t.Name.Local == "sheet":
				sheets = append(sheets, workbookSheetRef{
					name:  sheetAttr(t, "name"),
					id:    relIDAttr(t),
					state: sheetAttr(t, "state"),
				})
				if len(sheets) > g.lim.sheets {
					return nil, fmt.Errorf("xl/workbook.xml: %w: %d sheets exceeds the %d limit",
						errCheckLimitExceeded, len(sheets), g.lim.sheets)
				}
			}
		case xml.EndElement:
			if xmlDepth == 1 {
				inSheets = false
			}
		}
	}
}

func parseSheetRef(ref string) (col, row int) {
	m := refRE.FindStringSubmatch(ref)
	if m == nil {
		return 0, 0
	}
	return colNumber(m[1]), atoi(m[2])
}

// checkSheet keeps the historical signature used by direct package tests; the
// production path shares one guard across every sheet via checkSheetWith.
func checkSheet(files map[string]*zip.File, name string, shared []string) (map[string]any, error) {
	return checkSheetWith(files, newCheckGuard(defaultCheckLimits()), name, shared, "worksheet")
}

// sheetRelationshipRoot maps a workbook sheet relationship type to the root
// element its target part must have. A missing type keeps the historical
// worksheet behavior used by simplified producers and fixtures.
func sheetRelationshipRoot(typ string) (string, bool) {
	if typ == "" {
		return "worksheet", true
	}
	for _, prefix := range []string{
		"http://schemas.openxmlformats.org/officeDocument/2006/relationships/",
		"http://purl.oclc.org/ooxml/officeDocument/relationships/",
	} {
		kind, ok := strings.CutPrefix(typ, prefix)
		if !ok {
			continue
		}
		switch kind {
		case "worksheet", "chartsheet", "dialogsheet":
			return kind, true
		}
		return "", false
	}
	const microsoftPrefix = "http://schemas.microsoft.com/office/2006/relationships/"
	if kind, ok := strings.CutPrefix(typ, microsoftPrefix); ok {
		switch kind {
		case "xlMacrosheet", "xlIntlMacrosheet":
			return "macrosheet", true
		}
		return "", false
	}
	return "", false
}

// sheetRootNamespace reports whether space is valid for the expected sheet
// root. Excel 4.0 macro sheets use the Microsoft Excel 2006 namespace.
func sheetRootNamespace(root, space string) bool {
	if root == "macrosheet" && space == "http://schemas.microsoft.com/office/excel/2006/main" {
		return true
	}
	return space == sheetNamespace || space == strictSheetNamespace
}

func checkSheetWith(files map[string]*zip.File, g *checkGuard, name string, shared []string, root string) (map[string]any, error) {
	validRoot := func(n xml.Name) bool {
		return n.Local == root && sheetRootNamespace(root, n.Space)
	}
	if root == "chartsheet" || root == "dialogsheet" || root == "macrosheet" {
		err := g.walkPart(files, name, validRoot, fmt.Errorf("%s is not a %s", name, root), func(partPath, xml.Token) error {
			return nil
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"cells": 0, "formulas": 0, "first_row": capped(nil, 30)}, nil
	}
	cells, formulas, maxCol, maxRow, curRow, curCol, firstCols := 0, 0, 0, 0, 0, 0, 0
	var first []string
	var ref, typ string
	var val, inline strings.Builder
	var saved sheetErrors
	rowInvalid := false
	err := g.walkPart(files, name, validRoot, fmt.Errorf("%s is not a %s", name, root), func(p partPath, token xml.Token) error {
		switch t := token.(type) {
		case xml.StartElement:
			saved.start(t, val.Len())
			switch {
			case p.matches("sheetData", "row"):
				if rawR := sheetAttr(t, "r"); rawR != "" {
					r := parseRowNumber(rawR)
					switch {
					case r > 0 && r <= maxRows:
						curRow = r
						rowInvalid = false
					case r > maxRows:
						curRow = maxRows + 1
						rowInvalid = true
					default:
						if curRow <= maxRows {
							curRow++
						}
						rowInvalid = true
					}
				} else {
					if curRow <= maxRows {
						curRow++
					}
					rowInvalid = curRow <= 0 || curRow > maxRows
				}
				curCol = 0
			case p.matches("sheetData", "row", "c"):
				ref, typ = sheetAttr(t, "r"), sheetAttr(t, "t")
				curCol++
				val.Reset()
				inline.Reset()
			case p.matches("sheetData", "row", "c", "f"):
				formulas++
			}
		case xml.CharData:
			switch {
			case p.matches("sheetData", "row", "c", "v"):
				val.Write(t)
			case p.matches("sheetData", "row", "c", "is", "t"),
				p.matches("sheetData", "row", "c", "is", "r", "t"):
				inline.Write(t)
			}
		case xml.EndElement:
			saved.end(&val)
			if !p.matches("sheetData", "row", "c") {
				return nil
			}
			cells++
			col, row := curCol, curRow
			if ref != "" {
				col, row = parseSheetRef(ref)
				if col <= 0 || row <= 0 || row > maxRows {
					return nil
				}
				curCol = col
			} else if rowInvalid {
				return nil
			} else if row <= 0 {
				row = 1
			}
			if col <= 0 || col > maxCols || row <= 0 || row > maxRows {
				return nil
			}
			maxCol, maxRow = max(maxCol, col), max(maxRow, row)
			if row == 1 {
				firstCols = max(firstCols, col)
				if col <= firstRowLimit {
					s := val.String()
					switch typ {
					case "s":
						if i := atoi(s); i >= 0 && i < len(shared) {
							s = shared[i]
						} else {
							s = ""
						}
					case "inlineStr":
						s = inline.String()
					}
					for len(first) < col {
						first = append(first, "")
					}
					first[col-1] = s
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	info := map[string]any{"cells": cells, "formulas": formulas, "first_row": capped(first, 30)}
	if saved.count > 0 {
		info["error_count"] = saved.count
		info["error_samples"] = saved.samples
	}
	if firstCols > firstRowLimit {
		// firstCols counts the columns' positions, so a sparse far-right cell reports the omitted span even though
		// only the retained prefix was built.
		info["first_row"] = cappedCount(first, firstRowLimit, firstCols)
	}
	if maxRow > 0 {
		info["range"] = "A1:" + cellRef(maxCol-1, maxRow-1)
	}
	return info, nil
}

// colNumber is the 1-based column index of an OOXML column name (A=1..XFD=16384),
// or 0 when s is empty, contains non-A..Z bytes, or exceeds maxCols.
func colNumber(s string) int {
	if s == "" {
		return 0
	}
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 'A' || c > 'Z' {
			return 0
		}
		d := int(c-'A') + 1
		if n > (maxCols-d)/26 {
			return 0
		}
		n = n*26 + d
	}
	return n
}

func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return -1
	}
	return n
}

// parseRowNumber parses a 1-based worksheet row number, saturating oversized positive integers
// to maxRows+1 so huge coordinates never wrap around or look like invalid text.
func parseRowNumber(s string) int {
	if s == "" {
		return -1
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return -1
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) {
			return maxRows + 1
		}
		return -1
	}
	if n == 0 {
		return -1
	}
	return n
}

func relIDAttr(t xml.StartElement) string {
	for _, a := range t.Attr {
		if a.Name.Local == "id" && (a.Name.Space == "http://schemas.openxmlformats.org/officeDocument/2006/relationships" ||
			a.Name.Space == "http://purl.oclc.org/ooxml/officeDocument/relationships") {
			return a.Value
		}
	}
	return ""
}

func sharedStrings(files map[string]*zip.File, g *checkGuard) ([]string, error) {
	if files["xl/sharedStrings.xml"] == nil {
		return nil, nil
	}
	var out []string
	var cur strings.Builder
	validRoot := func(n xml.Name) bool {
		return n.Local == "sst" && (n.Space == sheetNamespace || n.Space == strictSheetNamespace)
	}
	err := g.walkPart(files, "xl/sharedStrings.xml", validRoot, fmt.Errorf("xl/sharedStrings.xml is not valid shared strings"), func(p partPath, token xml.Token) error {
		switch t := token.(type) {
		case xml.StartElement:
			if p.matches("si") {
				cur.Reset()
			}
		case xml.CharData:
			if p.matches("si", "t") || p.matches("si", "r", "t") {
				cur.Write(t)
			}
		case xml.EndElement:
			if p.matches("si") {
				out = append(out, cur.String())
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func checkPptx(files map[string]*zip.File, g *checkGuard) (map[string]any, error) {
	slideIDs, err := readPresentationSlides(files, g)
	if err != nil {
		return nil, err
	}
	targets, err := relTargets(files, g, "ppt/_rels/presentation.xml.rels", "ppt")
	if err != nil {
		return nil, err
	}
	var slides []map[string]any
	for i, id := range slideIDs {
		rel := targets[id]
		if rel.target == "" {
			return nil, fmt.Errorf("slide %d: missing relationship target %q", i+1, id)
		}
		info, err := checkSlide(files, g, rel.target)
		if err != nil {
			return nil, fmt.Errorf("slide %d: %w", i+1, err)
		}
		slides = append(slides, info)
	}
	return map[string]any{"type": "pptx", "slides": slides}, nil
}

func readPresentationSlides(files map[string]*zip.File, g *checkGuard) ([]string, error) {
	d, done, err := g.open(files, "ppt/presentation.xml")
	if err != nil {
		return nil, err
	}
	defer done()
	var slideIDs []string
	xmlDepth, inSlideList := 0, false
	for {
		tok, err := g.nextToken(d, &xmlDepth)
		if errors.Is(err, io.EOF) {
			return slideIDs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("ppt/presentation.xml: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case xmlDepth == 2 && t.Name.Local == "sldIdLst":
				inSlideList = true
			case inSlideList && xmlDepth == 3 && t.Name.Local == "sldId":
				slideIDs = append(slideIDs, relIDAttr(t))
				if len(slideIDs) > g.lim.slides {
					return nil, fmt.Errorf("ppt/presentation.xml: %w: %d slides exceeds the %d limit",
						errCheckLimitExceeded, len(slideIDs), g.lim.slides)
				}
			}
		case xml.EndElement:
			if xmlDepth == 1 {
				inSlideList = false
			}
		}
	}
}

func checkSlide(files map[string]*zip.File, g *checkGuard, name string) (map[string]any, error) {
	d, done, err := g.open(files, name)
	if err != nil {
		return nil, err
	}
	defer done()
	title, pictures, tables, paras := "", 0, 0, 0
	var text strings.Builder
	inShape, isTitle, inT := false, false, false
	hidden := false
	xmlDepth := 0
	for {
		tok, err := g.nextToken(d, &xmlDepth)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if xmlDepth == 1 {
				hidden = slideHidden(t)
			}
			switch t.Name.Local {
			case "sp":
				inShape, isTitle = true, false
				text.Reset()
			case "ph":
				typ := attr(t, "type")
				isTitle = typ == "title" || typ == "ctrTitle"
			case "pic":
				pictures++
			case "tbl":
				tables++
			case "t":
				inT = true
			case "p":
				if inShape && !isTitle {
					paras++
				}
			}
		case xml.CharData:
			if inT && inShape {
				text.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "sp":
				if isTitle && title == "" {
					title = strings.TrimSpace(text.String())
				}
				inShape = false
			}
		}
	}
	info := map[string]any{"title": title, "paragraphs": paras, "pictures": pictures, "tables": tables}
	if hidden {
		info["hidden"] = true
	}
	return info, nil
}

// Only an explicit false value on the slide root hides it from the default show.
func slideHidden(root xml.StartElement) bool {
	if root.Name.Local != "sld" {
		return false
	}
	switch root.Name.Space {
	case "http://schemas.openxmlformats.org/presentationml/2006/main", "http://purl.oclc.org/ooxml/presentationml/main":
		for _, a := range root.Attr {
			if a.Name == (xml.Name{Local: "show"}) {
				show := strings.TrimSpace(a.Value)
				return show == "0" || show == "false"
			}
		}
	}
	return false
}

type relTarget struct {
	target string
	typ    string
}

// relTargets are a relationships file's targets and types by id, as part names (relative ones from dir).
func relTargets(files map[string]*zip.File, g *checkGuard, name, dir string) (map[string]relTarget, error) {
	d, done, err := g.open(files, name)
	if err != nil {
		return nil, err
	}
	defer done()
	out := map[string]relTarget{}
	seen := map[string]bool{}
	xmlDepth := 0
	for {
		tok, err := g.nextToken(d, &xmlDepth)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		t, ok := tok.(xml.StartElement)
		if !ok || xmlDepth != 2 || t.Name.Local != "Relationship" {
			continue
		}
		id := sheetAttr(t, "Id")
		if id == "" {
			continue
		}
		if seen[id] {
			return nil, fmt.Errorf("%s: duplicate relationship id", name)
		}
		seen[id] = true
		if strings.EqualFold(sheetAttr(t, "TargetMode"), "External") {
			continue
		}
		target := strings.ReplaceAll(sheetAttr(t, "Target"), "\\", "/")
		if target == "" {
			continue
		}
		if strings.HasPrefix(target, "/") {
			target = strings.TrimPrefix(path.Clean(target), "/")
		} else {
			target = path.Clean(path.Join(dir, target))
		}
		if target == "" || target == "." || target == ".." || strings.HasPrefix(target, "../") {
			continue
		}
		out[id] = relTarget{target: target, typ: sheetAttr(t, "Type")}
	}
}

func attr(t xml.StartElement, local string) string {
	for _, a := range t.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

func capped(s []string, n int) []string {
	return cappedCount(s, n, len(s))
}

func cappedCount(s []string, n, total int) []string {
	if total > n {
		out := make([]string, n+1)
		copy(out, s[:min(len(s), n)])
		out[n] = fmt.Sprintf("…（还有 %d 个）", total-n)
		return out
	}
	return s
}
