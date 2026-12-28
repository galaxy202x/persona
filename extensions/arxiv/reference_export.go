package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func (r referenceRecord) url() string { return "https://arxiv.org/abs/" + r.id.String() }

func (r referenceRecord) citationKey() string {
	return "arxiv-" + strings.ReplaceAll(r.id.String(), "/", "-")
}

type literalAuthor struct {
	Literal string `json:"literal"`
}
type referenceDate struct {
	Parts [1][3]int `json:"date-parts"`
}

func dated(at time.Time) referenceDate {
	y, m, d := at.Date()
	return referenceDate{Parts: [1][3]int{{y, int(m), d}}}
}

type cslArticle struct {
	Key        string          `json:"id"`
	Kind       string          `json:"type"`
	Title      string          `json:"title"`
	Authors    []literalAuthor `json:"author"`
	Issued     referenceDate   `json:"issued"`
	Original   referenceDate   `json:"original-date"`
	Archive    string          `json:"archive"`
	Identifier string          `json:"archive_location"`
	Version    string          `json:"version"`
	URL        string          `json:"URL"`
}

func (r referenceRecord) csl() cslArticle {
	out := cslArticle{
		Key: r.citationKey(), Kind: "article", Title: r.title,
		Issued: dated(r.updated), Original: dated(r.published),
		Archive: "arXiv", Identifier: r.id.String(),
		Version: strconv.Itoa(r.id.version), URL: r.url(),
	}
	for _, name := range r.authors {
		out.Authors = append(out.Authors, literalAuthor{name})
	}
	return out
}

// Keep Atom text literal. In particular an unmatched brace must not
// terminate a field and a title containing TeX must stay plain text.
var bibliographyText = strings.NewReplacer(
	`\`, `\textbackslash{}`,
	"{", `\textbraceleft{}`, "}", `\textbraceright{}`,
	"^", `\textasciicircum{}`, "~", `\textasciitilde{}`,
	"#", `\#`, "$", `\$`, "%", `\%`, "&", `\&`, "_", `\_`,
)

func (r referenceRecord) bibtex() string {
	names := make([]string, len(r.authors))
	for i, name := range r.authors {
		names[i] = "{" + bibliographyText.Replace(name) + "}"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "@misc{%s,\n", r.citationKey())
	fmt.Fprintf(&b, "  title = {{%s}},\n", bibliographyText.Replace(r.title))
	fmt.Fprintf(&b, "  author = {%s},\n", strings.Join(names, " and "))
	fmt.Fprintf(&b, "  year = {%04d},\n", r.updated.Year())
	fmt.Fprintf(&b, "  eprint = {%s},\n", r.id.String())
	b.WriteString("  archivePrefix = {arXiv},\n")
	if r.category != "" {
		fmt.Fprintf(&b, "  primaryClass = {%s},\n", r.category)
	}
	fmt.Fprintf(&b, "  url = {%s}\n}\n", r.url())
	return b.String()
}

func (a *app) selectedReferences(in referenceSelection) ([]referenceRecord, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.purgeReferencesLocked(a.referenceTime())
	for _, set := range a.references {
		if set.token != in.preview {
			continue
		}
		chosen := make([]referenceRecord, 0, len(in.positions))
		for _, position := range in.positions {
			record, ok := set.records[position]
			if !ok {
				return nil, errReferenceSelection
			}
			chosen = append(chosen, record)
		}
		return chosen, nil
	}
	return nil, errReferenceExpired
}

type referenceExport struct {
	Format    string   `json:"format"`
	Positions []int    `json:"positions"`
	IDs       []string `json:"paper_ids"`
	Data      string   `json:"data"`
}

func (a *app) exportReferences(ctx context.Context, raw json.RawMessage) (string, error) {
	in, err := readReferenceSelection(raw)
	if err != nil {
		return "", err
	}
	records, err := a.selectedReferences(in)
	if err != nil {
		return "", err
	}
	out := referenceExport{Format: in.format, Positions: in.positions}
	var b strings.Builder
	if in.format == "csl-json" {
		b.WriteByte('[')
	}
	for i, r := range records {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		out.IDs = append(out.IDs, r.id.String())
		switch in.format {
		case "csl-json":
			if i != 0 {
				b.WriteByte(',')
			}
			data, err := json.Marshal(r.csl())
			if err != nil {
				return "", errReferenceFeed
			}
			b.Write(data)
		case "bibtex":
			if i != 0 {
				b.WriteByte('\n')
			}
			b.WriteString(r.bibtex())
		}
		if b.Len() > maxReferenceResult {
			return "", errReferenceSize
		}
	}
	if in.format == "csl-json" {
		b.WriteString("]\n")
	}
	out.Data = b.String()
	data, err := json.Marshal(out)
	if err != nil || len(data) > maxReferenceResult {
		return "", errReferenceSize
	}
	return string(data), nil
}
