package office

// Locations refer to the supplied file. The comparison uses ordinals
// after removing marked rows and cells so accepting those same deletions
// in a later draft does not turn the following cells into edits.
type tablePosition struct {
	table, row, column int
}

type wordTableCursor struct {
	number, row, column, paragraph             int
	rowOpen, cellOpen                          bool
	inherited                                  bool
	rowProperties, cellProperties, cellStarted bool
	rowDeleted, cellDeleted                    bool
	projected                                  tablePosition
}

func (c *wordTableCursor) excluded() bool {
	return c.inherited || c.rowDeleted || c.cellDeleted
}

func (p *bodyParser) openTablePart(name string) error {
	if p.position.Paragraph != 0 || p.propertyDepth != 0 {
		return errWordContent
	}
	n := len(p.tables)
	if name == "tbl" {
		if n >= p.limits.paraDepth {
			return errCheckLimitExceeded
		}
		inherited := false
		if n != 0 {
			parent := &p.tables[n-1]
			if !parent.cellOpen {
				return errWordContent
			}
			parent.cellStarted = true
			inherited = parent.excluded()
		}
		p.out.summary.Tables++
		cur := wordTableCursor{number: p.out.summary.Tables, inherited: inherited}
		if !inherited {
			p.comparisonTables++
			cur.projected.table = p.comparisonTables
		}
		p.tables = append(p.tables, cur)
		return nil
	}
	if n == 0 {
		return errWordContent
	}
	cur := &p.tables[n-1]
	switch name {
	case "tr":
		if cur.rowOpen {
			return errWordContent
		}
		cur.rowOpen = true
		cur.rowDeleted, cur.rowProperties = false, false
		cur.row++
		cur.column = 0
		cur.projected.row++
		cur.projected.column = 0
		p.out.summary.Rows++
	case "tc":
		if !cur.rowOpen || cur.cellOpen {
			return errWordContent
		}
		cur.cellOpen = true
		cur.cellDeleted, cur.cellProperties, cur.cellStarted = false, false, false
		cur.column++
		cur.projected.column++
		cur.paragraph = 0
		p.out.summary.Cells++
	}
	return nil
}

func (p *bodyParser) closeTablePart(name string) error {
	n := len(p.tables)
	if n == 0 || p.propertyDepth != 0 {
		return errWordContent
	}
	cur := &p.tables[n-1]
	switch name {
	case "tc":
		if !cur.cellOpen {
			return errWordContent
		}
		cur.cellOpen = false
		cur.cellDeleted = false
	case "tr":
		if !cur.rowOpen || cur.cellOpen {
			return errWordContent
		}
		cur.rowOpen = false
		cur.rowDeleted = false
	case "tbl":
		if cur.rowOpen {
			return errWordContent
		}
		if !cur.inherited && cur.row > 0 && cur.projected.row == 0 {
			// All rows were deleted, so any nested tables were excluded
			// as well and the next comparable table may reuse this number.
			p.comparisonTables--
		}
		p.tables = p.tables[:n-1]
	}
	return nil
}

// Only current, direct row and cell properties own these markers.
// Reject late or repeated blocks before returning any document text.
func (p *bodyParser) openTableProperties(path partPath) error {
	depth, n := len(path), len(p.tables)
	if n == 0 || p.propertyDepth != 0 || depth < 2 || p.position.Paragraph != 0 {
		return errWordContent
	}
	cur := &p.tables[n-1]
	parent := path[depth-2].Local
	switch path[depth-1].Local {
	case "trPr":
		if parent != "tr" || !cur.rowOpen || cur.rowProperties || cur.column != 0 {
			return errWordContent
		}
		cur.rowProperties = true
	case "tcPr":
		if parent != "tc" || !cur.cellOpen || cur.cellProperties || cur.cellStarted {
			return errWordContent
		}
		cur.cellProperties = true
	}
	p.propertyDepth = depth
	p.revisionMarker = false
	return nil
}

func (p *bodyParser) tableRevision(path partPath) error {
	depth, n := len(path), len(p.tables)
	if n == 0 || depth < 2 || p.propertyDepth == 0 || p.propertyDepth != depth-1 || p.revisionMarker {
		return errWordContent
	}
	cur := &p.tables[n-1]
	parent, name := path[depth-2].Local, path[depth-1].Local
	switch {
	case parent == "trPr" && name == "del":
		cur.rowDeleted = true
		cur.projected.row--
		p.out.summary.DeletedRows++
	case parent == "tcPr" && name == "cellDel":
		cur.cellDeleted = true
		cur.projected.column--
		p.out.summary.DeletedCells++
	case parent == "trPr" && name == "ins", parent == "tcPr" && name == "cellIns":
		// Current insertions remain visible.
	default:
		return errWordContent
	}
	p.revisionMarker = true
	p.skip = depth
	return nil
}

func (p *bodyParser) startParagraph(depth int) error {
	if p.position.Paragraph != 0 || p.propertyDepth != 0 {
		return errWordContent
	}
	if p.out.summary.Paragraphs >= p.limits.paragraphs {
		return errCheckLimitExceeded
	}
	p.out.summary.Paragraphs++
	p.position = paragraphPosition{Paragraph: p.out.summary.Paragraphs}
	if n := len(p.tables); n > 0 {
		cur := &p.tables[n-1]
		if !cur.cellOpen {
			return errWordContent
		}
		cur.cellStarted = true
		cur.paragraph++
		if cur.excluded() {
			// Still charge the paragraph limit and preserve physical
			// coordinates. Skip runs and field markers as one unit.
			p.position = paragraphPosition{}
			p.out.summary.Empty++
			p.out.summary.DeletedParagraphs++
			p.skip = depth
			return nil
		}
		p.position.Table, p.position.Row, p.position.Column, p.position.InCell = cur.number, cur.row, cur.column, cur.paragraph
	}
	return nil
}

func (p *bodyParser) retainParagraph(value string) {
	entry := bodyParagraph{at: p.position, value: value}
	if n := len(p.tables); n > 0 {
		entry.projected = p.tables[n-1].projected
	}
	p.out.paragraphs = append(p.out.paragraphs, entry)
}
