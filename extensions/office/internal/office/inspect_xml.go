package office

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"io"
	"strings"
)

// All XML goes through the same per-member, archive-wide and depth
// budgets as check. Only exact paths from the part's root supply data.
type partPath []xml.Name

func (p partPath) matches(names ...string) bool {
	if len(p) != len(names)+1 {
		return false
	}
	for i, name := range names {
		if p[i+1].Space != p[0].Space || p[i+1].Local != name {
			return false
		}
	}
	return true
}

func packageRelationshipNS(space string) bool {
	return space == "http://schemas.openxmlformats.org/package/2006/relationships" ||
		space == "http://purl.oclc.org/ooxml/package/relationships"
}

// isXMLPreamble reports whether text outside the root element is allowed:
// whitespace, or a UTF-8 byte order mark at the very start of the part followed
// by whitespace. XML 1.0 permits a BOM at the beginning of an entity.
func isXMLPreamble(text string, first bool) bool {
	if strings.TrimSpace(text) == "" {
		return true
	}
	return first && strings.HasPrefix(text, "\ufeff") &&
		strings.TrimSpace(strings.TrimPrefix(text, "\ufeff")) == ""
}

// Pass an exact root predicate for each file family. The visitor sees the
// element path including the current start or end tag, valid only for this call.
func (g *checkGuard) walkPart(files map[string]*zip.File, name string, validRoot func(xml.Name) bool,
	invalid error, visit func(partPath, xml.Token) error) error {
	decoder, closePart, err := g.open(files, name)
	if err != nil {
		return err
	}
	defer closePart()
	depth := 0
	var path partPath
	started := false
	first := true
	for {
		token, err := g.nextToken(decoder, &depth)
		if errors.Is(err, io.EOF) {
			if !started || len(path) != 0 {
				return invalid
			}
			return nil
		}
		if err != nil {
			return err
		}
		isFirst := first
		first = false
		switch t := token.(type) {
		case xml.StartElement:
			if len(path) == 0 {
				if started || !validRoot(t.Name) {
					return invalid
				}
				started = true
			}
			if len(t.Attr) > 128 {
				return errCheckLimitExceeded
			}
			names := make(map[xml.Name]bool, len(t.Attr))
			for _, a := range t.Attr {
				if names[a.Name] {
					return invalid
				}
				names[a.Name] = true
			}
			path = append(path, t.Name)
		case xml.CharData:
			if len(path) == 0 && !isXMLPreamble(string(t), isFirst) {
				return invalid
			}
		case xml.Directive:
			return invalid
		}
		if len(path) > 0 {
			if err := visit(path, token); err != nil {
				return err
			}
		}
		if _, ok := token.(xml.EndElement); ok {
			path = path[:len(path)-1]
		}
	}
}
