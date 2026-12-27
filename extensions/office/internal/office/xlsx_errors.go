package office

import (
	"encoding/xml"
	"strings"
)

const errorSampleLimit = 5

type cellErrorSample struct {
	Cell string `json:"cell"`
	Code string `json:"code,omitempty"`
}

// Follow worksheet/sheetData/row/c/v in the existing XML stream. Track the
// address separately from the preview, since extension markup can contain
// unrelated row and c elements that would move an implicit address.
type sheetErrors struct {
	depth                    int
	namespace                string
	inData, inRow, errorCell bool
	rowValid                 bool
	row, col, cellRow        int
	valueStart               int
	count                    int
	samples                  []cellErrorSample
}

// Worksheet addresses and cell types are unqualified attributes.
func sheetAttr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Space == "" && a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

func (e *sheetErrors) start(t xml.StartElement, valueLen int) {
	e.depth++
	switch e.depth {
	case 1:
		if t.Name.Local == "worksheet" {
			switch t.Name.Space {
			case "http://schemas.openxmlformats.org/spreadsheetml/2006/main", "http://purl.oclc.org/ooxml/spreadsheetml/main":
				e.namespace = t.Name.Space
			}
		}
	case 2:
		e.inData = e.namespace != "" && t.Name == (xml.Name{Space: e.namespace, Local: "sheetData"})
	case 3:
		e.inRow = e.inData && t.Name == (xml.Name{Space: e.namespace, Local: "row"})
		if e.inRow {
			e.col = 0
			if rawR := sheetAttr(t, "r"); rawR != "" {
				r := parseRowNumber(rawR)
				switch {
				case r > 0 && r <= maxRows:
					e.row = r
					e.rowValid = true
				case r > maxRows:
					e.row = maxRows + 1
					e.rowValid = false
				default:
					if e.row <= maxRows {
						e.row++
					}
					e.rowValid = false
				}
			} else {
				if e.row <= maxRows {
					e.row++
				}
				e.rowValid = e.row > 0 && e.row <= maxRows
			}
		}
	case 4:
		e.errorCell = false
		if !e.inRow || t.Name != (xml.Name{Space: e.namespace, Local: "c"}) {
			return
		}
		e.col++
		e.cellRow = e.row
		if ref := sheetAttr(t, "r"); ref != "" {
			col, row := parseSheetRef(ref)
			if col <= 0 || row <= 0 || row > maxRows {
				return
			}
			e.col, e.cellRow = col, row
		} else if !e.rowValid {
			return
		}
		e.errorCell = e.col <= maxCols && e.cellRow > 0 && e.cellRow <= maxRows && sheetAttr(t, "t") == "e"
	case 5:
		e.valueStart = -1
		if e.errorCell && t.Name == (xml.Name{Space: e.namespace, Local: "v"}) {
			e.valueStart = valueLen
		}
	case 6:
		// A stored value must contain only text.
		e.valueStart = -1
	}
}

func (e *sheetErrors) end(value *strings.Builder) {
	e.depth--
	if e.depth != 4 || e.valueStart < 0 {
		return
	}
	// Reuse the preview buffer, excluding any earlier, unrelated values.
	code := strings.TrimSpace(value.String()[e.valueStart:])
	if code == "" {
		return
	}
	e.errorCell = false // At most one error per cell.
	e.count++
	if len(e.samples) >= errorSampleLimit {
		return
	}
	sample := cellErrorSample{Cell: cellRef(e.col-1, e.cellRow-1)}
	// Never echo arbitrary workbook text as a diagnostic.
	switch code {
	case "#DIV/0!", "#N/A", "#NAME?", "#NULL!", "#NUM!", "#REF!", "#VALUE!", "#SPILL!", "#CALC!", "#GETTING_DATA":
		sample.Code = strings.Clone(code)
	}
	e.samples = append(e.samples, sample)
}
