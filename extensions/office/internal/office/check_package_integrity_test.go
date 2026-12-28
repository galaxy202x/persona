package office

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"
)

func zipWithEntries(t *testing.T, entries []part) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, entry := range entries {
		w, err := zw.Create(entry.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCheckRejectsDuplicateArchiveMembers(t *testing.T) {
	raw := zipWithEntries(t, []part{
		{"word/document.xml", validDocxXML()},
		{"word/document.xml", validDocxXML()},
	})
	if _, err := Check(writeCheckZip(t, raw)); err == nil {
		t.Fatal("Check accepted an archive with duplicate members")
	} else if !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate member error = %v", err)
	}
}

func TestCheckRejectsDuplicateRelationshipIDs(t *testing.T) {
	sheet := func(value string) string {
		return `<worksheet ` + spreadMLNS + `><sheetData><row r="1"><c r="A1"><v>` + value + `</v></c></row></sheetData></worksheet>`
	}
	raw := makeZip(t, map[string]string{
		"xl/workbook.xml": `<workbook ` + spreadMLNS +
			` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Sheet1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships ` + relsNS + `>` +
			`<Relationship Id="rId1" Target="worksheets/sheet1.xml"/>` +
			`<Relationship Id="rId1" Target="worksheets/sheet2.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml": sheet("1"),
		"xl/worksheets/sheet2.xml": sheet("2"),
	})
	if _, err := Check(writeCheckZip(t, raw)); err == nil {
		t.Fatal("Check accepted duplicate relationship IDs")
	} else if !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("duplicate relationship error = %v", err)
	}
}

func TestCheckWorksheetScopesToSpreadsheetStructure(t *testing.T) {
	t.Run("extension markup and foreign attributes", func(t *testing.T) {
		sheetXML := `<row r="1" xmlns:x="urn:other">` +
			`<c x:r="Z99" r="A1" x:t="s" t="inlineStr"><is><t>Head</t></is></c>` +
			`<c r="B1" x:t="e"><v>2</v></c>` +
			`<extLst><ext uri="urn:test"><x:f>1+1</x:f><x:c r="Z99"><x:v>9</x:v></x:c></ext></extLst>` +
			`</row>` +
			`<ext><row r="9"><c r="Z99"><v>9</v></c></row></ext>`
		report := decodeXlsxCheck(t, makeMinimalXlsx(t, sheetXML, nil))
		s := report.Sheets[0]
		if s.Cells != 2 || s.Formulas != 0 || s.Range != "A1:B1" || strings.Join(s.FirstRow, "|") != "Head|2" {
			t.Fatalf("sheet report = %+v, want cells=2 formulas=0 range=A1:B1 first_row=[Head 2]", s)
		}
	})

	t.Run("shared string extension text", func(t *testing.T) {
		raw := makeZip(t, map[string]string{
			"xl/workbook.xml": `<workbook ` + spreadMLNS +
				` xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Sheet1" r:id="rId1"/></sheets></workbook>`,
			"xl/_rels/workbook.xml.rels": `<Relationships ` + relsNS + `>` +
				`<Relationship Id="rId1" Target="worksheets/sheet1.xml"/></Relationships>`,
			"xl/sharedStrings.xml": `<sst ` + spreadMLNS + `>` +
				`<si><t>Real</t><extLst><ext uri="urn:test"><t>Fake</t></ext></extLst></si></sst>`,
			"xl/worksheets/sheet1.xml": `<worksheet ` + spreadMLNS + `><sheetData>` +
				`<row r="1"><c r="A1" t="s"><v>0</v></c></row></sheetData></worksheet>`,
		})
		report := decodeXlsxCheck(t, raw)
		if got := report.Sheets[0].FirstRow; len(got) != 1 || got[0] != "Real" {
			t.Fatalf("first_row = %q, want [Real]", got)
		}
	})
}
