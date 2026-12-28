package office

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func trackedTable(rows ...string) string { return "<w:tbl>" + strings.Join(rows, "") + "</w:tbl>" }
func trackedRow(parts ...string) string  { return "<w:tr>" + strings.Join(parts, "") + "</w:tr>" }
func trackedCell(parts ...string) string { return "<w:tc>" + strings.Join(parts, "") + "</w:tc>" }
func rowRevision(value string) string    { return "<w:trPr>" + value + "</w:trPr>" }
func cellRevision(value string) string   { return "<w:tcPr>" + value + "</w:tcPr>" }

func revisedTableDoc(t *testing.T, body, namespace string) string {
	t.Helper()
	files := wordParts(body)
	files["word/document.xml"] = strings.ReplaceAll(files["word/document.xml"], wordTestNS, namespace)
	return reviewDoc(t, files)
}

func TestDraftComparisonExcludesDeletedRowsCellsAndTheirNestedContents(t *testing.T) {
	for _, namespace := range []string{wordNamespace, strictWordNamespace} {
		dropped := trackedRow(
			rowRevision(`<w:del w:id="20"/>`),
			trackedCell(bodyP("private row"), bodyP("private second paragraph")),
			trackedCell(trackedTable(trackedRow(trackedCell(bodyP("private inner row"))))),
		)
		removed := trackedCell(
			cellRevision(`<w:cellDel w:id="42"/>`),
			bodyP("private cell"),
			trackedTable(trackedRow(trackedCell(bodyP("private inner cell")))),
		)
		first := trackedRow(trackedCell(bodyP("opening")))
		survivor := trackedCell(bodyP("kept"))
		tail := trackedTable(trackedRow(trackedCell(bodyP("next table"))))
		retained := trackedTable(first, dropped, trackedRow(removed, survivor)) + tail
		accepted := trackedTable(first, trackedRow(survivor)) + tail
		old := revisedTableDoc(t, retained, namespace)
		clean := revisedTableDoc(t, accepted, namespace)
		r, text := wordVersion(t, old, clean, "--excerpts")
		if r.Different || r.Totals.Identical != 3 || r.Before.Paragraphs != 8 || r.Before.Compared != 3 || r.Before.Empty != 5 ||
			r.Before.DeletedRows != 1 || r.Before.DeletedCells != 1 || r.Before.DeletedParagraphs != 5 || r.Before.Characters != len("openingkeptnext table") ||
			r.Before.Tables != 4 || strings.Contains(text, "private") {
			t.Fatal(text)
		}
		empty := reviewDoc(t, wordParts(""))
		for _, order := range [][]string{{old, empty}, {empty, old}} {
			page, data := wordVersion(t, append(order, "--section", "tables", "--excerpts")...)
			if page.Matches != 3 || strings.Contains(data, "private") {
				t.Fatal(data)
			}
			side := page.Changes[1].After
			if side == nil {
				side = page.Changes[1].Before
			}
			if side.Excerpt != "kept" || side.paragraphPosition != (paragraphPosition{7, 1, 3, 2, 1}) {
				t.Fatal(data)
			}
		}
	}
}

func TestVisibleParagraphEditsUsePhysicalCoordinatesAfterTrackedDeletions(t *testing.T) {
	removedRow := trackedRow(rowRevision("<w:del/>"), trackedCell(bodyP("private row")))
	removedCell := trackedCell(cellRevision("<w:cellDel/>"), bodyP("private cell"))
	original := trackedTable(removedRow, trackedRow(removedCell, trackedCell(bodyP("before"))))
	accepted := trackedTable(trackedRow(trackedCell(bodyP("after"))))
	a := reviewDoc(t, wordParts(original))
	b := reviewDoc(t, wordParts(accepted))
	saved, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	r, data := wordVersion(t, a, b, "--excerpts", "--section", "tables")
	if r.Matches != 1 || r.Totals.Replaced != 1 || r.Before.DeletedParagraphs != 2 || strings.Contains(data, "private") {
		t.Fatal(data)
	}
	x, y := r.Changes[0].Before, r.Changes[0].After
	if x.Excerpt != "before" || y.Excerpt != "after" || x.paragraphPosition != (paragraphPosition{3, 1, 2, 2, 1}) ||
		y.paragraphPosition != (paragraphPosition{1, 1, 1, 1, 1}) {
		t.Fatal(data)
	}
	check := reviewed(t, a, "--section", "changes")
	if check.Totals.Deletions != 2 {
		t.Fatal("separate review missed revision markers", check)
	}
	current, err := os.ReadFile(a)
	if err != nil || !slices.Equal(current, saved) {
		t.Fatal("comparison changed the archive")
	}
}

func TestDeletedWholeTableDoesNotConsumeALaterMatch(t *testing.T) {
	removed := trackedTable(
		trackedRow(rowRevision("<w:del/>"), trackedCell(bodyP("private"))),
		trackedRow(rowRevision("<w:del/>"), trackedCell(trackedTable(trackedRow(trackedCell(bodyP("private nested")))))),
	)
	remaining := trackedTable(trackedRow(trackedCell(bodyP("stable"))))
	a := reviewDoc(t, wordParts(removed+remaining))
	b := reviewDoc(t, wordParts(remaining))
	r, text := wordVersion(t, a, b, "--excerpts")
	if r.Different || r.Totals.Identical != 1 || r.Before.Tables != 3 || r.Before.DeletedRows != 2 || r.Before.DeletedParagraphs != 2 {
		t.Fatal(text)
	}
	empty := reviewDoc(t, wordParts(""))
	r, text = wordVersion(t, empty, a, "--section", "added", "--excerpts")
	if r.Matches != 1 || r.Changes[0].After.Table != 3 || r.Changes[0].After.Paragraph != 3 || strings.Contains(text, "private") {
		t.Fatal(text)
	}
}

func TestTableRevisionPropertiesDistinguishStoredHistoryAndInlineChanges(t *testing.T) {
	priorRow := `<w:trPrChange><w:trPr><w:del/></w:trPr></w:trPrChange>`
	priorCell := `<w:tcPrChange><w:tcPr><w:cellDel/></w:tcPr></w:tcPrChange>`
	inline := `<w:p><w:pPr><w:rPr><w:del/></w:rPr></w:pPr><w:r><w:t>A</w:t></w:r><w:del><w:r><w:t>private</w:t></w:r></w:del><w:r><w:t>B</w:t></w:r></w:p>`
	lookalike := `<x:del xmlns:x="urn:other"/>`
	revised := trackedTable(
		trackedRow(rowRevision("<w:ins/>"+priorRow), trackedCell(cellRevision("<w:cellIns/>"+priorCell), inline)),
		trackedRow(rowRevision(lookalike), trackedCell(cellRevision(`<x:cellDel xmlns:x="urn:other"/>`), bodyP("C"))),
	)
	other := trackedTable(trackedRow(trackedCell(bodyP("AB"))), trackedRow(trackedCell(bodyP("C"))))
	a := reviewDoc(t, wordParts(revised))
	b := reviewDoc(t, wordParts(other))
	r, data := wordVersion(t, a, b, "--excerpts")
	if r.Different || r.Totals.Identical != 2 || r.Before.DeletedRows != 0 || r.Before.DeletedCells != 0 ||
		r.Before.DeletedParagraphs != 0 || r.Before.Characters != 3 || strings.Contains(data, "private") {
		t.Fatal(data)
	}
}

func TestDeletedRowFieldMarkersCannotHideTheNextRow(t *testing.T) {
	field := `<w:p><w:r><w:fldChar w:fldCharType="begin"/><w:t>private field</w:t></w:r></w:p>`
	nested := trackedTable(
		trackedRow(rowRevision("<w:del/>"), trackedCell(field)),
		trackedRow(trackedCell(bodyP("nested"))),
	)
	outer := trackedTable(
		trackedRow(trackedCell(bodyP("first"), nested, bodyP("last"))),
		trackedRow(trackedCell(cellRevision("<w:cellDel/>"), field), trackedCell(bodyP("new row"))),
	)
	r, data := wordVersion(t, reviewDoc(t, wordParts("")), reviewDoc(t, wordParts(outer)), "--section", "tables", "--excerpts")
	if r.Matches != 4 || r.After.Fields != 0 || r.After.DeletedParagraphs != 2 || r.After.DeletedRows != 1 || r.After.DeletedCells != 1 ||
		r.Changes[1].After.Excerpt != "nested" || r.Changes[1].After.Row != 2 || r.Changes[1].After.Table != 2 ||
		r.Changes[2].After.InCell != 2 || r.Changes[3].After.Excerpt != "new row" ||
		strings.Contains(data, "private") {
		t.Fatal(data)
	}
}

func TestAmbiguousTableRevisionPlacementFailsWithoutAnExcerpt(t *testing.T) {
	rowDeleted := rowRevision("<w:del/>")
	cellDeleted := cellRevision("<w:cellDel/>")
	secret := bodyP("private")
	plain := trackedCell(secret)
	valid := reviewDoc(t, wordParts(bodyP("start")))
	for _, invalid := range []string{
		trackedRow(plain, rowDeleted),
		trackedRow(rowDeleted, rowDeleted, plain),
		trackedRow(rowRevision("<w:del/><w:ins/>"), plain),
		trackedRow(rowRevision("<w:cellDel/>"), plain),
		trackedRow(rowRevision("<w:style><w:del/></w:style>"), plain),
		trackedRow(trackedCell(secret, cellDeleted)),
		trackedRow(trackedCell(trackedTable(trackedRow(plain)), cellDeleted)),
		trackedRow(trackedCell(cellDeleted, cellDeleted, secret)),
		trackedRow(trackedCell(cellRevision("<w:cellIns/><w:cellDel/>"), secret)),
		trackedRow(trackedCell(cellRevision("<w:del/>"), secret)),
		trackedRow(trackedCell("<w:cellDel/>", secret)),
		trackedRow(trackedCell(cellRevision(secret), secret)),
		trackedRow(rowRevision(plain)),
		trackedRow(trackedCell(rowDeleted, secret)),
	} {
		file := reviewDoc(t, wordParts(secret+trackedTable(invalid)))
		if msg := versionRun(t, 1, valid, file, "--excerpts"); strings.Contains(msg, "private") || strings.Contains(msg, file) {
			t.Fatal(msg)
		}
	}
}

func TestDeletedParagraphsRetainInputBudgetsWithoutReadingText(t *testing.T) {
	rows := trackedTable(
		trackedRow(rowRevision("<w:del/>"), trackedCell(bodyP("private")+bodyP("long private value"))),
		trackedRow(trackedCell(bodyP("ok"))),
	)
	file := reviewDoc(t, wordParts(rows))
	lim := defaultContentLimits()
	lim.textBytes, lim.paragraphBytes, lim.paragraphs = 2, 2, 3
	content, err := readWordContent(file, lim)
	if err != nil || content.summary.DeletedParagraphs != 2 || len(content.paragraphs) != 1 || content.paragraphs[0].value != "ok" {
		t.Fatal(err, content.summary)
	}
	less := lim
	less.paragraphs--
	if _, err := readWordContent(file, less); !errors.Is(err, errCheckLimitExceeded) {
		t.Fatal(err)
	}
	less = lim
	less.partBytes = 100
	if _, err := readWordContent(file, less); !errors.Is(err, errCheckLimitExceeded) {
		t.Fatal(err)
	}
}
