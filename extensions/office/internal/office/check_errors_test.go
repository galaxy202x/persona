package office

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestXlsxSavedErrorsOnWriteAndCheck(t *testing.T) {
	dir := t.TempDir()
	src, book := filepath.Join(dir, "input.json"), filepath.Join(dir, "out.xlsx")
	data := `{"sheets":[
  {"name":"Report","header":["Item","Result"],"rows":[["A","=1/0"],["B","=IFERROR(1/0,7)"]]},
  {"name":"Text","rows":[["#DIV/0!","=\"#DIV/0!\"","=VLOOKUP(A1,A1:B2,2,FALSE)"]]}
 ]}`
	if err := os.WriteFile(src, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) map[string]any {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := Main(args, &out, &errOut); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errOut.String())
		}
		var result map[string]any
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	generated := run("xlsx", src, "-o", book)["check"]
	inspected := run("check", book)
	if !reflect.DeepEqual(generated, inspected) {
		t.Fatalf("generated %v, inspected %v", generated, inspected)
	}
	sheets := inspected["sheets"].([]any)
	report := sheets[0].(map[string]any)
	want := []any{map[string]any{"cell": "B2", "code": "#DIV/0!"}}
	if report["error_count"] != 1.0 || !reflect.DeepEqual(report["error_samples"], want) {
		t.Fatalf("wrong error report: %v", report)
	}
	clean := sheets[1].(map[string]any)
	for _, key := range []string{"error_count", "error_samples"} {
		if _, found := clean[key]; found {
			t.Errorf("unexpected %s in %v", key, clean)
		}
	}
}

func TestXlsxSavedErrorsOnlyFromCellValues(t *testing.T) {
	data := makeMinimalXlsx(t, `<row r="3" xmlns:x="urn:other">
  <c x:r="Z99" r="C3" t="e"><v>#REF!</v></c>
  <c t="e"><v>#N<![CDATA[/A]]></v></c>
  <c r="E3" t="e"><v>private-value</v></c>
  <c r="F3" t="e"><f>1/0</f></c>
  <c r="G3" t="e"><v>   </v></c>
  <c r="H3" t="e"><extLst><ext><v>#REF!</v></ext></extLst></c>
  <c r="I3" t="e"><x:v>#REF!</x:v></c>
  <c r="J3" x:t="e"><v>#REF!</v></c>
  <x:c r="K3" t="e"><v>#REF!</v></x:c>
  <c r="L3" t="e"><v><x:v>#VALUE!</x:v></v></c>
  <c r="XFE3" t="e"><v>#REF!</v></c>
  <c r="XFD1048577" t="e"><v>#REF!</v></c>
  <c r="bad" t="e"><v>#REF!</v></c>
  <c r="$XFD$1048576" t="e"><v>#VALUE!</v></c>
 </row><ext><row><c t="e"><v>#N/A</v></c></row></ext>`, nil)
	sheet := check(t, data, ".xlsx")["sheets"].([]any)[0].(map[string]any)
	want := []any{
		map[string]any{"cell": "C3", "code": "#REF!"},
		map[string]any{"cell": "D3", "code": "#N/A"},
		map[string]any{"cell": "E3"},
		map[string]any{"cell": "XFD1048576", "code": "#VALUE!"},
	}
	if sheet["error_count"] != 4.0 || !reflect.DeepEqual(sheet["error_samples"], want) {
		t.Fatalf("wrong error report: %v", sheet)
	}
}

func TestXlsxSavedErrorsCapSamplesOnly(t *testing.T) {
	var rows strings.Builder
	for i := 2; i <= 13; i++ {
		fmt.Fprintf(&rows, `<row r="%d"><c t="e"><v>#NUM!</v></c></row>`, i)
	}
	sheet := check(t, makeMinimalXlsx(t, rows.String(), nil), ".xlsx")["sheets"].([]any)[0].(map[string]any)
	samples, _ := sheet["error_samples"].([]any)
	if sheet["error_count"] != 12.0 || len(samples) != 5 || samples[4].(map[string]any)["cell"] != "A6" {
		t.Fatalf("wrong error summary: %v", sheet)
	}
}

func TestXlsxErrorLocationsIgnoreNestedExtensionCells(t *testing.T) {
	data := makeMinimalXlsx(t, `<row r="3" xmlns:x="urn:other">
  <c r="C3" t="e"><v>#REF!</v><extLst><ext uri="urn:test"><x:c r="Z99"/></ext></extLst></c>
  <c t="e"><v>#N/A</v></c>
 </row>`, nil)
	sheet := check(t, data, ".xlsx")["sheets"].([]any)[0].(map[string]any)
	want := []any{map[string]any{"cell": "C3", "code": "#REF!"}, map[string]any{"cell": "D3", "code": "#N/A"}}
	if !reflect.DeepEqual(sheet["error_samples"], want) {
		t.Fatalf("wrong cell locations: %v", sheet)
	}
}
