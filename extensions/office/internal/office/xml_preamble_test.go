package office

import (
	"testing"
)

const utf8BOM = "\ufeff"

func TestOfficeXMLPartsAcceptUTF8ByteOrderMark(t *testing.T) {
	t.Run("review document and content types", func(t *testing.T) {
		parts := wordParts(`<w:p><w:r><w:t>Body</w:t></w:r></w:p>`)
		parts["word/document.xml"] = utf8BOM + parts["word/document.xml"]
		parts["[Content_Types].xml"] = utf8BOM + typesRoot +
			`<Override PartName="/word/comments.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.comments+xml"/></Types>`
		parts["word/comments.xml"] = utf8BOM + wordPart("comments", `<w:comment w:id="1"><w:p><w:r><w:t>Note</w:t></w:r></w:p></w:comment>`)
		reviewRun(t, 0, reviewDoc(t, parts))
	})

	t.Run("notes presentation and slides", func(t *testing.T) {
		parts := deckTestParts()
		for _, name := range []string{
			"ppt/presentation.xml",
			"ppt/_rels/presentation.xml.rels",
			"ppt/slides/slide1.xml",
			"ppt/written/private name.xml",
		} {
			parts[name] = utf8BOM + parts[name]
		}
		notesRun(t, 0, deckTestFile(t, parts))
	})

	t.Run("compare workbook parts", func(t *testing.T) {
		oldParts := comparisonParts()
		for name := range oldParts {
			oldParts[name] = utf8BOM + oldParts[name]
		}
		newParts := comparisonParts()
		for name := range newParts {
			newParts[name] = utf8BOM + newParts[name]
		}
		compareRun(t, 0, compareFile(t, makeZip(t, oldParts)), compareFile(t, makeZip(t, newParts)))
	})

	t.Run("word diff document", func(t *testing.T) {
		oldParts := wordParts(bodyP("Same"))
		oldParts["word/document.xml"] = utf8BOM + oldParts["word/document.xml"]
		newParts := wordParts(bodyP("Same"))
		newParts["word/document.xml"] = utf8BOM + newParts["word/document.xml"]
		wordVersion(t, reviewDoc(t, oldParts), reviewDoc(t, newParts))
	})

	t.Run("byte order mark after the root is rejected", func(t *testing.T) {
		parts := wordParts(bodyP("Same"))
		parts["word/document.xml"] += utf8BOM
		reviewRun(t, 1, reviewDoc(t, parts))
	})
}
