package office

import (
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"
)

// Resolve only editor content kept in this archive. Relationship labels,
// targets and producer-generated member names never enter the report.
var wordKinds = map[string]wordStory{
	"header":    {kind: "header", root: "hdr", order: 1},
	"footer":    {kind: "footer", root: "ftr", order: 2},
	"footnotes": {kind: "footnotes", root: "footnotes", order: 3},
	"endnotes":  {kind: "endnotes", root: "endnotes", order: 4},
	"comments":  {kind: "comments", root: "comments", order: 5},
	"settings":  {kind: "settings", root: "settings", order: 6},
}

func wordAttrs(t xml.StartElement) error {
	if len(t.Attr) > 128 {
		return errCheckLimitExceeded
	}
	if len(t.Attr) < 2 {
		return nil
	}
	seen := map[xml.Name]bool{}
	for _, a := range t.Attr {
		if seen[a.Name] {
			return errWordReview
		}
		seen[a.Name] = true
	}
	return nil
}

func wordTarget(raw string, absolute bool) (string, error) {
	if raw == "" || strings.ContainsAny(raw, "\\?#:") {
		return "", errWordReview
	}
	s, err := url.PathUnescape(raw)
	if err != nil || strings.ContainsAny(s, "\\?#:") {
		return "", errWordReview
	}
	if strings.HasPrefix(s, "/") {
		s = s[1:]
	} else if !absolute {
		s = "word/" + s
	} else {
		return "", errWordReview
	}
	if !strings.HasPrefix(s, "word/") {
		return "", errWordReview
	}
	for component := range strings.SplitSeq(s, "/") {
		if component == "." || component == ".." || component == "" {
			return "", errWordReview
		}
	}
	return s, nil
}

func relationshipStory(tag string) (wordStory, bool) {
	for _, prefix := range []string{"http://schemas.openxmlformats.org/officeDocument/2006/relationships/", "http://purl.oclc.org/ooxml/officeDocument/relationships/"} {
		if end, ok := strings.CutPrefix(tag, prefix); ok {
			story, found := wordKinds[end]
			return story, found
		}
	}
	return wordStory{}, false
}

func contentStory(tag string) (wordStory, bool) {
	const prefix = "application/vnd.openxmlformats-officedocument.wordprocessingml."
	tag, ok := strings.CutPrefix(tag, prefix)
	if !ok {
		return wordStory{}, false
	}
	tag, ok = strings.CutSuffix(tag, "+xml")
	if !ok {
		return wordStory{}, false
	}
	story, found := wordKinds[tag]
	return story, found
}

func (s *wordScan) discover(parts map[string]wordStory, relationships bool) error {
	member, root, child := "[Content_Types].xml", "Types", "Override"
	namespaces := []string{"http://schemas.openxmlformats.org/package/2006/content-types", "http://purl.oclc.org/ooxml/package/content-types"}
	if relationships {
		member, root, child = "word/_rels/document.xml.rels", "Relationships", "Relationship"
		namespaces = []string{"http://schemas.openxmlformats.org/package/2006/relationships", "http://purl.oclc.org/ooxml/package/relationships"}
	}
	if s.files[member] == nil {
		return nil
	}
	d, done, err := s.guard.open(s.files, member)
	if err != nil {
		return err
	}
	defer done()
	depth := 0
	namespace := ""
	ids := map[string]bool{}
	first := true
	for {
		tok, err := s.guard.nextToken(d, &depth)
		if errors.Is(err, io.EOF) {
			if namespace == "" || depth != 0 {
				return errWordReview
			}
			return nil
		}
		if err != nil {
			return err
		}
		isFirst := first
		first = false
		switch v := tok.(type) {
		case xml.Directive:
			return errWordReview
		case xml.CharData:
			if depth == 0 && !isXMLPreamble(string(v), isFirst) {
				return errWordReview
			}
		case xml.StartElement:
			if err := wordAttrs(v); err != nil {
				return err
			}
			if depth == 1 {
				if namespace != "" || v.Name.Local != root || !slices.Contains(namespaces, v.Name.Space) {
					return errWordReview
				}
				namespace = v.Name.Space
				continue
			}
			if depth != 2 || v.Name.Space != namespace || v.Name.Local != child {
				continue
			}
			var story wordStory
			var found bool
			raw := sheetAttr(v, "PartName")
			if relationships {
				id := sheetAttr(v, "Id")
				if id == "" || ids[id] {
					return errWordReview
				}
				if len(ids) >= s.guard.lim.zipEntries {
					return errCheckLimitExceeded
				}
				ids[id] = true
				raw = sheetAttr(v, "Target")
				story, found = relationshipStory(sheetAttr(v, "Type"))
				mode := sheetAttr(v, "TargetMode")
				if found && mode != "" && mode != "Internal" {
					return errWordReview
				}
			} else {
				story, found = contentStory(sheetAttr(v, "ContentType"))
			}
			if !found {
				continue
			}
			target, err := wordTarget(raw, !relationships)
			if err != nil || s.files[target] == nil {
				return errWordReview
			}
			story.file = target
			if existing, ok := parts[target]; ok && existing != story {
				return errWordReview
			}
			parts[target] = story
		}
	}
}
