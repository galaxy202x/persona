package office

import (
	"encoding/xml"
	"errors"
	"io"
)

const (
	wordNamespace       = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	strictWordNamespace = "http://purl.oclc.org/ooxml/wordprocessingml/main"
	maxWordFindings     = 10000
	maxReviewExcerpt    = 120
)

func wordAttribute(t xml.StartElement, key string) string {
	for _, attr := range t.Attr {
		if attr.Name.Space == t.Name.Space && attr.Name.Local == key {
			return attr.Value
		}
	}
	return ""
}

func wordToggle(t xml.StartElement) (bool, error) {
	switch wordAttribute(t, "val") {
	case "", "1", "true", "on":
		return true, nil
	case "0", "false", "off":
		return false, nil
	default:
		return false, errWordReview
	}
}

type reportCapture struct {
	depth   int
	index   int
	excerpt []rune
	clipped bool
}

func (c *reportCapture) append(s string) {
	for _, r := range s {
		if len(c.excerpt) >= maxReviewExcerpt {
			c.clipped = true
			return
		}
		c.excerpt = append(c.excerpt, r)
	}
}

type hiddenRun struct {
	depth    int
	hidden   bool
	captured bool
}

type wordPartScan struct {
	fieldCodes fieldScanner
	*wordScan
	wordLocation
	path           []xml.Name
	captures       []reportCapture
	trackingSeen   bool
	paragraphs     int
	paragraphStack []int
	body           bool
	runs           []hiddenRun
}

func (p *wordPartScan) field(name string) bool {
	i := len(p.path) - 2
	return i >= 0 && p.path[i].Space == p.path[0].Space && p.path[i].Local == name
}

func (p *wordPartScan) capture(kind string, depth int) error {
	i := len(p.report.Findings)
	if i >= maxWordFindings {
		return errCheckLimitExceeded
	}
	p.report.Findings = append(p.report.Findings, wordFinding{wordLocation: p.wordLocation, Kind: kind})
	if p.opts.excerpts {
		p.captures = append(p.captures, reportCapture{depth: depth, index: i})
	}
	return nil
}

func (p *wordPartScan) begin(t xml.StartElement) error {
	depth := len(p.path)
	if p.Part == "settings" {
		if depth == 2 && t.Name.Local == "trackRevisions" {
			if p.trackingSeen {
				return errWordReview
			}
			p.trackingSeen = true
			var err error
			p.report.Tracking, err = wordToggle(t)
			return err
		}
		return nil
	}
	if err := p.beginField(t); err != nil {
		return err
	}
	switch t.Name.Local {
	case "body":
		if depth == 2 && p.Part == "document" {
			if p.body {
				return errWordReview
			}
			p.body = true
		}
	case "p":
		if len(p.paragraphStack) >= p.guard.lim.paraDepth {
			return errCheckLimitExceeded
		}
		p.paragraphStack = append(p.paragraphStack, p.Paragraph)
		p.paragraphs++
		p.Paragraph = p.paragraphs
	case "r":
		p.runs = append(p.runs, hiddenRun{depth: depth})
	case "vanish", "webHidden", "specVanish":
		if len(p.runs) > 0 && p.runs[len(p.runs)-1].depth+2 == depth && p.field("rPr") {
			run := &p.runs[len(p.runs)-1]
			enabled, err := wordToggle(t)
			if err != nil {
				return err
			}
			run.hidden = run.hidden || enabled
		}
	case "comment", "commentRangeStart", "commentRangeEnd", "commentReference":
		return p.comment(t)
	case "delText", "delInstrText":
		for _, node := range p.path {
			if node.Space == p.path[0].Space && (node.Local == "del" || node.Local == "moveFrom") {
				return nil
			}
		}
		p.report.Totals.DetachedDeletion++
		return p.capture("deleted_text", depth)
	case "ins", "cellIns":
		p.report.Totals.Insertions++
		return p.capture("insertion", depth)
	case "del", "cellDel":
		p.report.Totals.Deletions++
		return p.capture("deletion", depth)
	case "moveFrom":
		p.report.Totals.MovedFrom++
		return p.capture("move_source", depth)
	case "moveTo":
		p.report.Totals.MovedTo++
		return p.capture("move_destination", depth)
	case "cellMerge", "tblPrExChange", "rPrChange", "pPrChange", "sectPrChange", "tblPrChange", "tblGridChange", "trPrChange", "tcPrChange", "numberingChange":
		p.report.Totals.Formatting++
		return p.capture("property_change", depth)
	}
	return nil
}

func (p *wordPartScan) text(data xml.CharData) error {
	current := p.path[len(p.path)-1]
	if current.Space != p.path[0].Space {
		return nil
	}
	switch current.Local {
	case "t", "delText", "instrText", "delInstrText":
	default:
		return nil
	}
	if c := p.fieldCodes.current; c != nil && (current.Local == "instrText" || current.Local == "delInstrText") {
		c.feed(string(data), p.opts.excerpts)
	}
	depth := 0
	if len(p.runs) > 0 {
		run := &p.runs[len(p.runs)-1]
		depth = run.depth
		if run.hidden && !run.captured && len(data) > 0 {
			run.captured = true
			p.report.Totals.Hidden++
			if err := p.capture("hidden_run", depth); err != nil {
				return err
			}
		}
	}
	if len(p.captures) > 0 {
		text := string(data)
		for i := range p.captures {
			c := &p.captures[i]
			if c.clipped || p.report.Findings[c.index].Kind == "hidden_run" && c.depth != depth {
				continue
			}
			c.append(text)
		}
	}
	return nil
}

func (p *wordPartScan) end(t xml.EndElement) {
	p.endField(t)
	// A hidden run starts capturing lazily. Its first text may already
	// be inside a deletion. Finish every capture owned by this exact
	// element, regardless of when nested captures were registered.
	keep := p.captures[:0]
	for _, c := range p.captures {
		if c.depth != len(p.path) {
			keep = append(keep, c)
			continue
		}
		f := &p.report.Findings[c.index]
		f.Excerpt = string(c.excerpt)
		f.Clipped = c.clipped
	}
	clear(p.captures[len(keep):])
	p.captures = keep
	if t.Name.Space == p.path[0].Space && p.Part != "settings" {
		switch t.Name.Local {
		case "r":
			p.runs = p.runs[:len(p.runs)-1]
		case "p":
			n := len(p.paragraphStack) - 1
			p.Paragraph = p.paragraphStack[n]
			p.paragraphStack = p.paragraphStack[:n]
		}
	}
	p.path = p.path[:len(p.path)-1]
}

func (s *wordScan) readPart(file, root, kind string, index int) error {
	d, done, err := s.guard.open(s.files, file)
	if err != nil {
		return err
	}
	defer done()
	p := wordPartScan{wordScan: s, wordLocation: wordLocation{Part: kind, PartNumber: index}}
	depth := 0
	started := false
	first := true
	for {
		token, err := s.guard.nextToken(d, &depth)
		if errors.Is(err, io.EOF) {
			if !started || depth != 0 || kind == "document" && !p.body {
				return errWordReview
			}
			return nil
		}
		if err != nil {
			return err
		}
		isFirst := first
		first = false
		switch v := token.(type) {
		case xml.StartElement:
			if err := wordAttrs(v); err != nil {
				return err
			}
			if depth == 1 {
				if started || v.Name.Local != root || v.Name.Space != wordNamespace && v.Name.Space != strictWordNamespace {
					return errWordReview
				}
				started = true
			}
			p.path = append(p.path, v.Name)
			if v.Name.Space == p.path[0].Space {
				if err := p.begin(v); err != nil {
					return err
				}
			}
		case xml.CharData:
			if depth == 0 {
				if !isXMLPreamble(string(v), isFirst) {
					return errWordReview
				}
			} else if err := p.text(v); err != nil {
				return err
			}
		case xml.EndElement:
			p.end(v)
		case xml.Directive:
			return errWordReview
		}
	}
}
