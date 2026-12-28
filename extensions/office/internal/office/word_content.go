package office

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

var (
	errWordContent   = errors.New("cannot compare this Word document reliably")
	errWordStructure = errors.New("the main body contains unsupported alternate content, embedded documents or text boxes")
)

type wordContentLimits struct {
	checkLimits
	paragraphs     int
	textBytes      int
	paragraphBytes int
}

const maxWordParagraphs = 20000

func defaultContentLimits() wordContentLimits {
	return wordContentLimits{checkLimits: defaultCheckLimits(), paragraphs: maxWordParagraphs, textBytes: 8 << 20, paragraphBytes: 256 << 10}
}

type paragraphPosition struct {
	Paragraph int `json:"paragraph"`
	Table     int `json:"table,omitempty"`
	Row       int `json:"row,omitempty"`
	Column    int `json:"column,omitempty"`
	InCell    int `json:"paragraph_in_cell,omitempty"`
}

type bodyParagraph struct {
	projected tablePosition
	at        paragraphPosition
	value     string
}

type bodySummary struct {
	DeletedRows       int `json:"excluded_deleted_rows"`
	DeletedCells      int `json:"excluded_deleted_cells"`
	DeletedParagraphs int `json:"excluded_deleted_table_paragraphs"`
	Paragraphs        int `json:"paragraphs"`
	Compared          int `json:"compared_paragraphs"`
	Empty             int `json:"empty_or_excluded_paragraphs"`
	Characters        int `json:"characters"`
	Tables            int `json:"tables"`
	Rows              int `json:"table_rows"`
	Cells             int `json:"table_cells"`
	Hidden            int `json:"excluded_hidden_runs"`
	Deleted           int `json:"excluded_revision_containers"`
	Fields            int `json:"stored_fields"`
	Drawings          int `json:"drawing_elements"`
}

type wordContent struct {
	digest     string
	summary    bodySummary
	paragraphs []bodyParagraph
}

type bodyParser struct {
	comparisonTables int
	propertyDepth    int
	revisionMarker   bool
	out              wordContent
	limits           wordContentLimits
	body             bool
	skip             int
	tables           []wordTableCursor
	position         paragraphPosition
	inText           bool
	hidden           bool
	runDepth         int
	paragraph        strings.Builder
	run              strings.Builder
	fields           []bool // true while reading an instruction, false for its stored result
	instructions     int
}

func (p *bodyParser) fieldMarker(t xml.StartElement) error {
	if p.runDepth == 0 {
		return errWordContent
	}
	n := len(p.fields)
	switch wordAttribute(t, "fldCharType") {
	case "begin":
		if n >= maxCheckXMLDepth {
			return errCheckLimitExceeded
		}
		p.out.summary.Fields++
		p.fields = append(p.fields, true)
		p.instructions++
	case "separate":
		if n == 0 || !p.fields[n-1] {
			return errWordContent
		}
		p.fields[n-1] = false
		p.instructions--
	case "end":
		if n == 0 {
			return errWordContent
		}
		if p.fields[n-1] {
			p.instructions--
		}
		p.fields = p.fields[:n-1]
	default:
		return errWordContent
	}
	return nil
}

func (p *bodyParser) appendValue(data []byte) error {
	if p.runDepth == 0 || p.position.Paragraph == 0 {
		return errWordContent
	}
	if p.instructions > 0 || p.hidden {
		return nil
	}
	if len(data) > p.limits.textBytes || len(data) > p.limits.paragraphBytes-p.paragraph.Len()-p.run.Len() {
		return errCheckLimitExceeded
	}
	p.limits.textBytes -= len(data)
	p.run.Write(data)
	return nil
}

func (p *bodyParser) start(path partPath, t xml.StartElement) error {
	// A drawing may wrap Word text in a foreign namespace. Check for
	// unsupported content even when the enclosing payload is skipped.
	if t.Name.Local == "AlternateContent" || t.Name.Space == path[0].Space && t.Name.Local == "txbxContent" {
		return errWordStructure
	}
	if p.skip != 0 {
		return nil
	}
	if p.inText {
		return errWordContent
	}
	depth := len(path)
	if depth == 1 {
		return nil
	}
	if t.Name.Space != path[0].Space {
		if t.Name.Space == wordNamespace || t.Name.Space == strictWordNamespace {
			return errWordContent
		}
		p.skip = depth
		return nil
	}
	name := t.Name.Local
	if depth == 2 {
		if name == "background" && !p.body {
			p.skip = depth
			return nil
		}
		if name != "body" || p.body {
			return errWordContent
		}
		p.body = true
		return nil
	}
	if !p.body {
		return errWordContent
	}
	switch name {
	case "body", "document":
		return errWordContent
	case "altChunk", "subDoc":
		return errWordStructure
	case "trPrChange", "tcPrChange", "tblPrChange", "tblPrExChange", "tblGridChange", "rPrChange", "pPrChange", "sectPrChange":
		// These snapshots describe prior formatting, not current content.
		p.skip = depth
	case "trPr", "tcPr":
		return p.openTableProperties(path)
	case "cellDel", "cellIns":
		return p.tableRevision(path)
	case "ins":
		if p.propertyDepth != 0 {
			return p.tableRevision(path)
		}
	case "del", "moveFrom":
		if p.propertyDepth != 0 {
			return p.tableRevision(path)
		}
		p.out.summary.Deleted++
		p.skip = depth
	case "tbl", "tr", "tc":
		return p.openTablePart(name)
	case "p":
		return p.startParagraph(depth)
	case "drawing", "object", "pict":
		p.out.summary.Drawings++
	case "r":
		if p.position.Paragraph == 0 || p.runDepth != 0 {
			return errWordContent
		}
		p.runDepth = depth
		p.hidden = false
	case "vanish", "webHidden", "specVanish":
		if p.runDepth != 0 && p.runDepth+2 == depth && path[depth-2].Local == "rPr" {
			enabled, err := wordToggle(t)
			if err != nil {
				return errWordContent
			}
			p.hidden = p.hidden || enabled
		}
	case "fldSimple":
		p.out.summary.Fields++
	case "fldChar":
		return p.fieldMarker(t)
	case "t", "tab", "br", "cr", "softHyphen", "noBreakHyphen":
		// Tab stops in paragraph properties have the same local name
		// as a tab inside a run. Only direct run children contribute.
		if p.runDepth == 0 || depth != p.runDepth+1 {
			if name == "tab" {
				return nil
			}
			return errWordContent
		}
		switch name {
		case "t":
			p.inText = true
		case "tab":
			return p.appendValue([]byte("\t"))
		case "br", "cr":
			return p.appendValue([]byte("\n"))
		case "softHyphen":
			return p.appendValue([]byte("\u00ad"))
		case "noBreakHyphen":
			return p.appendValue([]byte("\u2011"))
		}
	}
	return nil
}

func (p *bodyParser) end(path partPath, t xml.EndElement) error {
	if p.skip != 0 {
		if len(path) == p.skip {
			p.skip = 0
		}
		return nil
	}
	switch t.Name.Local {
	case "t":
		p.inText = false
	case "r":
		// Accumulate the whole run before publishing it. A late property
		// that hides the run must cover its earlier text as well.
		if p.hidden {
			p.out.summary.Hidden++
		} else {
			p.paragraph.WriteString(p.run.String())
		}
		p.run.Reset()
		p.hidden = false
		p.runDepth = 0
	case "p":
		value := p.paragraph.String()
		if value == "" {
			p.out.summary.Empty++
		} else {
			p.out.summary.Compared++
			p.out.summary.Characters += utf8.RuneCountInString(value)
			p.retainParagraph(value)
		}
		p.paragraph.Reset()
		p.position = paragraphPosition{}
	case "trPr", "tcPr":
		if p.propertyDepth != len(path) {
			return errWordContent
		}
		p.propertyDepth = 0
		p.revisionMarker = false
	case "tc", "tr", "tbl":
		return p.closeTablePart(t.Name.Local)
	}
	return nil
}

func (p *bodyParser) visit(path partPath, t xml.Token) error {
	switch v := t.(type) {
	case xml.StartElement:
		return p.start(path, v)
	case xml.EndElement:
		return p.end(path, v)
	case xml.CharData:
		if p.inText && p.skip == 0 {
			return p.appendValue(v)
		}
	}
	return nil
}

func readWordContent(name string, lim wordContentLimits) (wordContent, error) {
	f, before, err := openInspectionFile(name, lim.checkLimits)
	if err != nil {
		return wordContent{}, err
	}
	defer f.Close()
	hash := sha256.New()
	if n, err := io.Copy(hash, io.NewSectionReader(f, 0, before.Size())); err != nil || n != before.Size() {
		return wordContent{}, errWordContent
	}
	archive, err := zip.NewReader(f, before.Size())
	if err != nil {
		return wordContent{}, errWordContent
	}
	if len(archive.File) > lim.zipEntries {
		return wordContent{}, errCheckLimitExceeded
	}
	members := make(map[string]*zip.File, len(archive.File))
	for _, part := range archive.File {
		if members[part.Name] != nil {
			return wordContent{}, errWordContent
		}
		members[part.Name] = part
	}
	valid := func(root xml.Name) bool {
		return root.Local == "document" && (root.Space == wordNamespace || root.Space == strictWordNamespace)
	}
	p := bodyParser{limits: lim}
	guard := newCheckGuard(lim.checkLimits)
	if err := guard.walkPart(members, "word/document.xml", valid, errWordContent, p.visit); err != nil {
		return wordContent{}, err
	}
	if !p.body || len(p.fields) != 0 {
		return wordContent{}, errWordContent
	}
	after, err := f.Stat()
	if err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return wordContent{}, errWordChanged
	}
	named, err := os.Stat(name)
	if err != nil || !os.SameFile(before, named) {
		return wordContent{}, errWordChanged
	}
	p.out.digest = hex.EncodeToString(hash.Sum(nil))
	return p.out, nil
}
