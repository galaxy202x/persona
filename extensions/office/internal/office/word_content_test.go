package office

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestWordTextKeepsResultsAndSuppressesInstructionsAndDeletedWords(t *testing.T) {
	body := `<w:p><w:pPr><w:tabs><w:tab w:val="left" w:pos="720"/></w:tabs></w:pPr>
    <w:del><w:r><w:t>private deletion</w:t></w:r></w:del>
    <w:moveFrom><w:r><w:delText>private source</w:delText></w:r></w:moveFrom>
    <w:moveTo><w:r><w:t>moved</w:t><w:tab/></w:r></w:moveTo>
    <w:ins><w:r><w:t>new</w:t></w:r></w:ins>
    <w:r><w:rPr><w:vanish/></w:rPr><w:t>private hidden</w:t></w:r>
    <w:r><w:t>private late</w:t><w:rPr><w:webHidden/></w:rPr></w:r>
    <w:r><w:rPr><w:specVanish w:val="off"/></w:rPr><w:br/><w:t>line</w:t></w:r>
    <w:r><w:cr/><w:softHyphen/><w:noBreakHyphen/></w:r>
    <w:hyperlink><w:r><w:t>link</w:t></w:r></w:hyperlink>
    <w:fldSimple w:instr="private simple"><w:r><w:t>simple</w:t></w:r></w:fldSimple>
    <w:r><w:fldChar w:fldCharType="begin"/><w:instrText>private formula</w:instrText></w:r>
    <w:r><w:t>private malformed</w:t></w:r>
    <w:r><w:fldChar w:fldCharType="begin"/><w:fldChar w:fldCharType="separate"/><w:t>private nested result</w:t><w:fldChar w:fldCharType="end"/></w:r>
    </w:p>
    <w:p><w:r><w:fldChar w:fldCharType="separate"/><w:t>stored</w:t><w:fldChar w:fldCharType="end"/></w:r>
    <w:r><w:drawing><d:t xmlns:d="urn:stub">private drawing</d:t></w:drawing></w:r></w:p>
    <w:p><w:r><w:instrText>private orphan</w:instrText><w:delText>private detached</w:delText></w:r></w:p>`
	empty := reviewDoc(t, wordParts(""))
	parts := wordParts(body)
	parts["word/header1.xml"] = wordPart("hdr", bodyP("private header"))
	parts["word/comments.xml"] = wordPart("comments", bodyP("private comment"))
	for _, namespace := range []string{wordNamespace, strictWordNamespace} {
		parts["word/document.xml"] = strings.ReplaceAll(wordParts(body)["word/document.xml"], wordTestNS, namespace)
		file := reviewDoc(t, parts)
		r, data := wordVersion(t, empty, file, "--excerpts")
		if r.After.Fields != 3 || r.After.Deleted != 2 || r.After.Hidden != 2 || r.After.Empty != 1 || r.After.Drawings != 1 || r.Totals.Added != 2 ||
			r.Changes[0].After.Excerpt != "moved\tnew\nline\n\u00ad\u2011linksimple" || r.Changes[1].After.Excerpt != "stored" ||
			strings.Contains(data, "private") {
			t.Fatal(data)
		}
	}
}

func TestWordDiffRejectsAmbiguousMarkupWithoutLeakingText(t *testing.T) {
	valid := reviewDoc(t, wordParts(bodyP("ok")))
	for _, body := range []string{
		`<w:altChunk/>`,
		`<w:subDoc/>`,
		`<mc:AlternateContent xmlns:mc="urn:example"><mc:Choice/></mc:AlternateContent>`,
		`<w:p><w:r><w:drawing><v:frame xmlns:v="urn:example"><w:txbxContent/></v:frame></w:drawing></w:r></w:p>`,
		`<w:p><w:r><w:fldChar w:fldCharType="begin"/></w:r></w:p>`,
		`<w:p><w:r><w:fldChar w:fldCharType="end"/></w:r></w:p>`,
		`<w:p><w:r><w:fldChar w:fldCharType="separate"/></w:r></w:p>`,
		`<w:p><w:r><w:rPr><w:vanish w:val="private"/></w:rPr></w:r></w:p>`,
		`<w:p><w:r><w:t>private<bad/></w:t></w:r></w:p>`,
		`<w:p><w:r><w:t>private &hidden;</w:t></w:r></w:p>`,
		`<w:p><w:r><w:t a="private" a="duplicate"/></w:r></w:p>`,
		`<w:p><w:p/></w:p>`, `<w:r/>`, `<w:t/>`, `<w:tc/>`, `<w:tbl><w:p/></w:tbl>`,
		`<w:tbl><w:tr><w:tr/></w:tr></w:tbl>`, `<w:tbl><w:tr><w:tc><w:tc/></w:tc></w:tr></w:tbl>`,
	} {
		file := reviewDoc(t, wordParts(bodyP("private data")+body))
		msg := versionRun(t, 1, valid, file, "--excerpts")
		if strings.Contains(msg, "private") || strings.Contains(msg, file) || strings.Contains(msg, "<") || strings.Contains(msg, "&hidden") {
			t.Fatal(msg)
		}
	}
	for _, xml := range []string{
		wordPart("document", ""), wordPart("document", "<w:body/><w:body/>"),
		wordPart("notDocument", "<w:body/>"), `<document xmlns="urn:private"><body/></document>`,
		`<!DOCTYPE private>` + wordPart("document", "<w:body/>"),
	} {
		versionRun(t, 1, reviewDoc(t, map[string]string{"word/document.xml": xml}), valid)
	}
	versionRun(t, 1, reviewDoc(t, map[string]string{"private.xml": "<data/>"}), valid)
	if msg := versionRun(t, 1, valid, "missing-private.docx"); strings.Contains(msg, "private") {
		t.Fatal(msg)
	}
	data, err := pack([]part{{"word/document.xml", wordPart("document", "<w:body/>")}, {"word/document.xml", "<private/>"}})
	if err != nil {
		t.Fatal(err)
	}
	bad := reviewDoc(t, wordParts(""))
	if err := os.WriteFile(bad, data, 0600); err != nil {
		t.Fatal(err)
	}
	versionRun(t, 1, bad, valid)
}

func TestWordComparisonBoundsUseActualParagraphBytes(t *testing.T) {
	parts := wordParts(bodyP("éé") + `<w:tbl><w:tr><w:tc><w:p><w:r><w:t>ab</w:t><w:tab/></w:r><w:r><w:t>cd</w:t></w:r></w:p></w:tc></w:tr></w:tbl>`)
	parts["ignored.xml"] = "<extra/>"
	file := reviewDoc(t, parts)
	lim := defaultContentLimits()
	lim.paragraphBytes = 5
	lim.textBytes = 9
	lim.paragraphs = 2
	r, err := readWordContent(file, lim)
	if err != nil || r.summary.Characters != 7 || r.paragraphs[1].value != "ab\tcd" {
		t.Fatal(err, r.summary)
	}
	for i, reduce := range []func(*wordContentLimits){
		func(l *wordContentLimits) { l.paragraphBytes-- },
		func(l *wordContentLimits) { l.textBytes-- },
		func(l *wordContentLimits) { l.paragraphs-- },
		func(l *wordContentLimits) { l.paraDepth = 0 },
		func(l *wordContentLimits) { l.zipEntries = 1 },
		func(l *wordContentLimits) { l.zipBytes = 1 },
		func(l *wordContentLimits) { l.partBytes = 32 },
		func(l *wordContentLimits) { l.totalBytes = 32 },
		func(l *wordContentLimits) { l.xmlDepth = 3 },
	} {
		small := lim
		reduce(&small)
		if _, err := readWordContent(file, small); !errors.Is(err, errCheckLimitExceeded) {
			t.Fatal(i, err)
		}
	}
}
