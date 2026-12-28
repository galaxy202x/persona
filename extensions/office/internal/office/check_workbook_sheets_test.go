package office

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

const (
	transitionalOfficeRel = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"
	strictOfficeRel       = "http://purl.oclc.org/ooxml/officeDocument/relationships/"
	transitionalPkgRel    = "http://schemas.openxmlformats.org/package/2006/relationships"
	strictPkgRel          = "http://purl.oclc.org/ooxml/package/relationships"
	microsoftOfficeRel    = "http://schemas.microsoft.com/office/2006/relationships/"
	excelMacrosheetNS     = "http://schemas.microsoft.com/office/excel/2006/main"
)

type workbookSheetFixture struct {
	name    string
	id      string
	relType string
	target  string
	content string
	state   string
}

func workbookZip(t *testing.T, officeRel, pkgRel, sheetNS string, sheets []workbookSheetFixture) []byte {
	t.Helper()
	var workbook, rels strings.Builder
	workbook.WriteString(`<workbook xmlns="` + sheetNS + `" xmlns:r="` + strings.TrimSuffix(officeRel, "/") + `"><sheets>`)
	rels.WriteString(`<Relationships xmlns="` + pkgRel + `">`)
	entries := map[string]string{}
	for i, s := range sheets {
		state := ""
		if s.state != "" {
			state = ` state="` + s.state + `"`
		}
		workbook.WriteString(`<sheet name="` + s.name + `" sheetId="` + strconv.Itoa(i+1) + `" r:id="` + s.id + `"` + state + `/>`)
		typ := ""
		if s.relType != "" {
			typ = ` Type="` + s.relType + `"`
		}
		rels.WriteString(`<Relationship Id="` + s.id + `"` + typ + ` Target="` + s.target + `"/>`)
		entries["xl/"+s.target] = s.content
	}
	workbook.WriteString(`</sheets></workbook>`)
	rels.WriteString(`</Relationships>`)
	entries["xl/workbook.xml"] = workbook.String()
	entries["xl/_rels/workbook.xml.rels"] = rels.String()
	return makeZip(t, entries)
}

func TestCheckWorkbookAcceptsChartsheetsAndDialogsheets(t *testing.T) {
	for _, tc := range []struct {
		name     string
		office   string
		pkg      string
		sheetNS  string
		chartXML string
		dialog   string
	}{
		{
			name:    "transitional",
			office:  transitionalOfficeRel,
			pkg:     transitionalPkgRel,
			sheetNS: "http://schemas.openxmlformats.org/spreadsheetml/2006/main",
			chartXML: `<chartsheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
				`<sheetViews><sheetView workbookViewId="0"/></sheetViews><sheetFormatPr defaultRowHeight="15"/></chartsheet>`,
			dialog: `<dialogsheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
				`<sheetViews><sheetView workbookViewId="0"/></sheetViews><sheetFormatPr defaultRowHeight="15"/></dialogsheet>`,
		},
		{
			name:    "strict",
			office:  strictOfficeRel,
			pkg:     strictPkgRel,
			sheetNS: "http://purl.oclc.org/ooxml/spreadsheetml/main",
			chartXML: `<chartsheet xmlns="http://purl.oclc.org/ooxml/spreadsheetml/main">` +
				`<sheetViews><sheetView workbookViewId="0"/></sheetViews><sheetFormatPr defaultRowHeight="15"/></chartsheet>`,
			dialog: `<dialogsheet xmlns="http://purl.oclc.org/ooxml/spreadsheetml/main">` +
				`<sheetViews><sheetView workbookViewId="0"/></sheetViews><sheetFormatPr defaultRowHeight="15"/></dialogsheet>`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sheet := `<worksheet xmlns="` + tc.sheetNS + `"><sheetData>` +
				`<row r="1"><c r="A1"><v>1</v></c><c r="B1"><f>1+1</f><v>2</v></c></row>` +
				`</sheetData></worksheet>`
			raw := workbookZip(t, tc.office, tc.pkg, tc.sheetNS, []workbookSheetFixture{
				{name: "Data", id: "rId1", relType: tc.office + "worksheet", target: "worksheets/sheet1.xml", content: sheet},
				{name: "Chart1", id: "rId2", relType: tc.office + "chartsheet", target: "chartsheets/chart1.xml", content: tc.chartXML},
				{name: "Dialog1", id: "rId3", relType: tc.office + "dialogsheet", target: "dialogsheets/sheet1.xml", content: tc.dialog, state: "hidden"},
			})
			report := decodeXlsxCheck(t, raw)
			if len(report.Sheets) != 3 {
				t.Fatalf("sheets = %+v, want 3", report.Sheets)
			}
			data := report.Sheets[0]
			if data.Name != "Data" || data.Cells != 2 || data.Formulas != 1 || data.Range != "A1:B1" ||
				strings.Join(data.FirstRow, "|") != "1|2" {
				t.Fatalf("worksheet report = %+v", data)
			}
			for i, want := range []string{"Chart1", "Dialog1"} {
				got := report.Sheets[i+1]
				if got.Name != want || got.Cells != 0 || got.Formulas != 0 || got.Range != "" || len(got.FirstRow) != 0 {
					t.Fatalf("%s report = %+v, want an empty sheet entry", want, got)
				}
			}
			var visibility struct {
				Sheets []struct {
					Name       string `json:"name"`
					Visibility string `json:"visibility"`
				} `json:"sheets"`
			}
			encoded, err := json.Marshal(check(t, raw, ".xlsx"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &visibility); err != nil {
				t.Fatal(err)
			}
			if visibility.Sheets[2].Visibility != "hidden" {
				t.Fatalf("dialogsheet visibility = %+v", visibility.Sheets)
			}
		})
	}
}

func TestCheckWorkbookAcceptsMacrosheets(t *testing.T) {
	const ns = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
	macrosheet := `<xm:macrosheet xmlns:xm="` + excelMacrosheetNS + `">` +
		`<xm:sheetPr/><xm:sheetViews><xm:sheetView workbookViewId="0"/></xm:sheetViews></xm:macrosheet>`
	for _, relType := range []string{microsoftOfficeRel + "xlMacrosheet", microsoftOfficeRel + "xlIntlMacrosheet"} {
		t.Run(relType, func(t *testing.T) {
			raw := workbookZip(t, transitionalOfficeRel, transitionalPkgRel, ns, []workbookSheetFixture{
				{name: "Macro1", id: "rId1", relType: relType, target: "macrosheets/sheet1.xml", content: macrosheet, state: "hidden"},
			})
			report := decodeXlsxCheck(t, raw)
			if len(report.Sheets) != 1 {
				t.Fatalf("sheets = %+v, want 1", report.Sheets)
			}
			got := report.Sheets[0]
			if got.Name != "Macro1" || got.Cells != 0 || got.Formulas != 0 || got.Range != "" || len(got.FirstRow) != 0 {
				t.Fatalf("macrosheet report = %+v, want an empty sheet entry", got)
			}
			var visibility struct {
				Sheets []struct {
					Visibility string `json:"visibility"`
				} `json:"sheets"`
			}
			encoded, err := json.Marshal(check(t, raw, ".xlsx"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &visibility); err != nil {
				t.Fatal(err)
			}
			if visibility.Sheets[0].Visibility != "hidden" {
				t.Fatalf("macrosheet visibility = %+v", visibility.Sheets)
			}
		})
	}
}

func TestCheckWorkbookRejectsMismatchedOrMalformedSheetParts(t *testing.T) {
	const (
		ns       = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
		workshet = `<worksheet xmlns="` + ns + `"><sheetData/></worksheet>`
		chart    = `<chartsheet xmlns="` + ns + `"/>`
	)
	for _, tc := range []struct {
		name    string
		relType string
		content string
	}{
		{"worksheet relation with chartsheet root", transitionalOfficeRel + "worksheet", chart},
		{"chartsheet relation with worksheet root", transitionalOfficeRel + "chartsheet", workshet},
		{"dialogsheet relation with worksheet root", transitionalOfficeRel + "dialogsheet", workshet},
		{"chartsheet relation with foreign namespace root", transitionalOfficeRel + "chartsheet", `<chartsheet xmlns="urn:evil"/>`},
		{"chartsheet relation with wrong local root", transitionalOfficeRel + "chartsheet", `<dialogsheet xmlns="` + ns + `"/>`},
		{"chartsheet relation with truncated XML", transitionalOfficeRel + "chartsheet", `<chartsheet xmlns="` + ns + `"><sheetViews>`},
		{"unknown relation type with worksheet root", "http://example.com/relationships/worksheet", workshet},
		{"empty chartsheet part", transitionalOfficeRel + "chartsheet", ""},
		{"macrosheet relation with foreign namespace root", microsoftOfficeRel + "xlMacrosheet", `<xm:macrosheet xmlns:xm="urn:evil"/>`},
		{"macrosheet relation with worksheet root", microsoftOfficeRel + "xlMacrosheet", workshet},
		{"macrosheet relation with wrong local root", microsoftOfficeRel + "xlMacrosheet", `<worksheet xmlns="` + excelMacrosheetNS + `"/>`},
		{"microsoft prefix with worksheet relation type", microsoftOfficeRel + "worksheet", workshet},
		{"microsoft prefix with chartsheet relation type", microsoftOfficeRel + "chartsheet", chart},
		{"standard prefix with xlMacrosheet relation type", transitionalOfficeRel + "xlMacrosheet", `<xm:macrosheet xmlns:xm="` + excelMacrosheetNS + `"/>`},
		{"standard prefix with macrosheet relation type", transitionalOfficeRel + "macrosheet", `<xm:macrosheet xmlns:xm="` + excelMacrosheetNS + `"/>`},
		{"xlIntlMacrosheet relation with foreign namespace root", microsoftOfficeRel + "xlIntlMacrosheet", `<xm:macrosheet xmlns:xm="urn:evil"/>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := workbookZip(t, transitionalOfficeRel, transitionalPkgRel, ns, []workbookSheetFixture{
				{name: "Sheet1", id: "rId1", relType: tc.relType, target: "chartsheets/chart1.xml", content: tc.content},
			})
			if _, err := Check(writeCheckZip(t, raw)); err == nil {
				t.Fatalf("Check accepted %s", tc.name)
			}
		})
	}

	t.Run("missing relationship type keeps worksheet behavior", func(t *testing.T) {
		raw := workbookZip(t, transitionalOfficeRel, transitionalPkgRel, ns, []workbookSheetFixture{
			{name: "Sheet1", id: "rId1", target: "worksheets/sheet1.xml", content: workshet},
		})
		report := decodeXlsxCheck(t, raw)
		if len(report.Sheets) != 1 || report.Sheets[0].Cells != 0 || report.Sheets[0].Name != "Sheet1" {
			t.Fatalf("report = %+v", report)
		}
	})

	t.Run("chartsheet deep XML is bounded", func(t *testing.T) {
		deep := `<chartsheet xmlns="` + ns + `">` + strings.Repeat("<a>", maxCheckXMLDepth+1) +
			strings.Repeat("</a>", maxCheckXMLDepth+1) + `</chartsheet>`
		raw := workbookZip(t, transitionalOfficeRel, transitionalPkgRel, ns, []workbookSheetFixture{
			{name: "Chart1", id: "rId1", relType: transitionalOfficeRel + "chartsheet", target: "chartsheets/chart1.xml", content: deep},
		})
		if _, err := Check(writeCheckZip(t, raw)); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("deep chartsheet error = %v, want %v", err, errCheckLimitExceeded)
		}
	})

	t.Run("chartsheet part bytes are bounded", func(t *testing.T) {
		raw := workbookZip(t, transitionalOfficeRel, transitionalPkgRel, ns, []workbookSheetFixture{
			{name: "Chart1", id: "rId1", relType: transitionalOfficeRel + "chartsheet", target: "chartsheets/chart1.xml",
				content: `<chartsheet xmlns="` + ns + `">` + strings.Repeat(" ", 2048) + `</chartsheet>`},
		})
		lim := tightCheckLimits()
		lim.partBytes = 512
		if _, err := checkZipWithLimits(t, raw, lim); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatalf("oversized chartsheet error = %v, want %v", err, errCheckLimitExceeded)
		}
	})
}
