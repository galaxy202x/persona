package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	atomNS              = "http://www.w3.org/2005/Atom"
	arxivNS             = "http://arxiv.org/schemas/atom"
	maxMetadataBytes    = 8 << 10
	maxReferenceAuthors = 128
	maxReferenceFeed    = 2 << 20
)

var (
	errReferenceIdentity = errors.New("arXiv returned a different or ambiguous paper identifier")
	errReferenceFeed     = errors.New("could not verify this arXiv metadata response")
	referenceClass       = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9.-]{0,63}$`)
)

type referenceRecord struct {
	id                 referenceID
	title, category    string
	authors            []string
	published, updated time.Time
	issue              string
}

type metadataReader struct {
	record        referenceRecord
	seen          map[string]bool
	bytes         int
	field         string
	depth         int
	value         strings.Builder
	authorHasName bool
}

func metadataValue(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func invalidMetadata(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) >= 0
}

func (r *metadataReader) open(path []xml.Name, t xml.StartElement) error {
	if r.depth > 0 {
		if r.field == "id" {
			return errReferenceIdentity
		}
		r.record.issue = "invalid_metadata"
		return nil
	}
	depth := len(path)
	var field string
	switch {
	case depth == 3 && t.Name.Space == atomNS:
		switch t.Name.Local {
		case "id", "published", "updated", "title":
			field = t.Name.Local
		case "author":
			r.authorHasName = false
			return nil
		}
		if field == "title" {
			for _, attr := range t.Attr {
				if attr.Name.Space == "" && attr.Name.Local == "type" && attr.Value != "text" {
					r.record.issue = "invalid_metadata"
				}
			}
		}
	case depth == 3 && t.Name == (xml.Name{Space: arxivNS, Local: "primary_category"}):
		if r.seen["category"] {
			r.record.issue = "invalid_metadata"
		}
		r.seen["category"] = true
		for _, attr := range t.Attr {
			if attr.Name.Space == "" && attr.Name.Local == "term" {
				if !referenceClass.MatchString(attr.Value) {
					r.record.issue = "invalid_metadata"
				} else {
					r.record.category = attr.Value
				}
			}
		}
		return nil
	case depth == 4 && path[2] == (xml.Name{Space: atomNS, Local: "author"}) && t.Name == (xml.Name{Space: atomNS, Local: "name"}):
		if r.authorHasName {
			r.record.issue = "invalid_metadata"
		}
		r.authorHasName = true
		field = "name"
	}
	if field == "" {
		return nil
	}
	if field != "name" && r.seen[field] {
		if field == "id" {
			return errReferenceIdentity
		}
		r.record.issue = "invalid_metadata"
	}
	r.seen[field] = true
	r.field, r.depth = field, depth
	return nil
}

func (r *metadataReader) text(data xml.CharData) error {
	if r.depth == 0 {
		return nil
	}
	// Always read the identity independently so an oversized title or
	// author list can be reported against the correct requested item.
	if r.field == "id" {
		if r.value.Len()+len(data) > 256 {
			return errReferenceIdentity
		}
	} else {
		r.bytes += len(data)
		if r.bytes > maxMetadataBytes {
			r.record.issue = "metadata_limit"
			return nil
		}
	}
	r.value.Write(data)
	return nil
}

func (r *metadataReader) close(path []xml.Name) error {
	depth := len(path)
	if depth == 3 && path[2] == (xml.Name{Space: atomNS, Local: "author"}) && !r.authorHasName {
		r.record.issue = "invalid_metadata"
	}
	if r.depth != depth {
		return nil
	}
	field := r.field
	value := metadataValue(r.value.String())
	r.field, r.depth = "", 0
	r.value.Reset()
	if field == "id" {
		id, ok := splitReference(paperID(paper{ID: value}))
		if !ok {
			return errReferenceIdentity
		}
		r.record.id = id
		return nil
	}
	if r.record.issue != "" {
		return nil
	}
	if value == "" || invalidMetadata(value) {
		r.record.issue = "invalid_metadata"
		return nil
	}
	switch field {
	case "title":
		r.record.title = value
	case "name":
		if len(r.record.authors) >= maxReferenceAuthors {
			r.record.issue = "metadata_limit"
			return nil
		}
		r.record.authors = append(r.record.authors, value)
	case "published", "updated":
		date, err := time.Parse(time.RFC3339, value)
		if err != nil || date.UTC().Year() < 1 || date.UTC().Year() > 9999 {
			r.record.issue = "invalid_metadata"
			return nil
		}
		if field == "published" {
			r.record.published = date.UTC()
		} else {
			r.record.updated = date.UTC()
		}
	}
	return nil
}

func (r *metadataReader) finish() (referenceRecord, error) {
	result := r.record
	if result.id.base == "" {
		return referenceRecord{}, errReferenceIdentity
	}
	if result.issue == "" && (result.title == "" || len(result.authors) == 0 || result.published.IsZero() ||
		result.updated.IsZero() || result.updated.Before(result.published)) {
		result.issue = "incomplete_metadata"
	}
	return result, nil
}

// Only selected direct Atom fields contribute. In particular summaries,
// PDF links, author affiliations and optional journal URLs are never
// followed or copied into a preview.
func parseReferences(ctx context.Context, data []byte, limit int) ([]referenceRecord, error) {
	if len(data) > maxReferenceFeed {
		return nil, errReferenceFeed
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	var path []xml.Name
	var records []referenceRecord
	var entry *metadataReader
	root := false
	for n := 0; ; n++ {
		if n%128 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			if !root || len(path) != 0 {
				return nil, errReferenceFeed
			}
			return records, nil
		}
		if err != nil {
			return nil, errReferenceFeed
		}
		switch t := token.(type) {
		case xml.Directive:
			return nil, errReferenceFeed
		case xml.StartElement:
			if len(path) >= 32 || len(t.Attr) > 32 {
				return nil, errReferenceFeed
			}
			attrs := make(map[xml.Name]bool, len(t.Attr))
			for _, attr := range t.Attr {
				if attrs[attr.Name] {
					return nil, errReferenceFeed
				}
				attrs[attr.Name] = true
			}
			path = append(path, t.Name)
			if len(path) == 1 {
				if root || t.Name != (xml.Name{Space: atomNS, Local: "feed"}) {
					return nil, errReferenceFeed
				}
				root = true
			} else if len(path) == 2 && t.Name == (xml.Name{Space: atomNS, Local: "entry"}) {
				if len(records) >= limit {
					return nil, errReferenceIdentity
				}
				entry = &metadataReader{seen: map[string]bool{}}
			} else if entry != nil {
				if err := entry.open(path, t); err != nil {
					return nil, err
				}
			}
		case xml.CharData:
			if len(path) == 0 && len(bytes.TrimSpace(t)) != 0 {
				return nil, errReferenceFeed
			}
			if entry != nil {
				if err := entry.text(t); err != nil {
					return nil, err
				}
			}
		case xml.EndElement:
			if entry != nil {
				if len(path) == 2 {
					record, err := entry.finish()
					if err != nil {
						return nil, err
					}
					records = append(records, record)
					entry = nil
				} else if err := entry.close(path); err != nil {
					return nil, err
				}
			}
			path = path[:len(path)-1]
		}
	}
}

func (c *client) references(ctx context.Context, ids []string) ([]referenceRecord, error) {
	q := url.Values{"id_list": {strings.Join(ids, ",")}, "max_results": {strconv.Itoa(len(ids))}}
	data, err := c.atom(ctx, q, maxReferenceFeed)
	if err != nil {
		return nil, err
	}
	return parseReferences(ctx, data, len(ids))
}
