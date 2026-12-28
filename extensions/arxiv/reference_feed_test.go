package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestReferenceIDShapesAndInputLinks(t *testing.T) {
	for _, id := range []string{"0704.1234", "1412.0123v4", "1501.01234", "2601.00011v2", "math.GT/0309136v3", "solv-int/9901001"} {
		for _, prefix := range []string{"", "arXiv:", "https://arxiv.org/abs/"} {
			actual, ok := normalizeReference(prefix + id)
			if !ok || actual.String() != id {
				t.Fatal(prefix, id, actual)
			}
		}
	}
	for _, id := range []string{
		"2601.0001", "1412.00123", "0703.0123", "2600.00012", "2613.00123", "2601.00000",
		"2601.00011v0", "2601.00011v01", "2601.00011v9999999999999", "hep-th/9900001",
		"http://arxiv.org/abs/2601.00011", "https://arxiv.org/abs/2601.00011#part",
		"https://arxiv.org/pdf/2601.00011", "https://example.com/abs/2601.00011", "2601.00011,2601.00012",
	} {
		if _, ok := normalizeReference(id); ok {
			t.Fatal("unexpected reference accepted", id)
		}
	}
}

func TestReferenceReaderRejectsAmbiguousIdentityAndStructure(t *testing.T) {
	entry := refEntry("2601.00011v2", "Paper")
	for _, data := range []string{
		"", "<feed/>", refFeed() + refFeed(), "<!DOCTYPE fake>" + refFeed(), refFeed() + "private",
		refFeed(strings.Replace(entry, "<id>", "<id>http://arxiv.org/abs/2601.00012v1</id><id>", 1)),
		refFeed(strings.Replace(entry, "arxiv.org", "example.com", 1)),
		refFeed(strings.Replace(entry, "<id>", "<id xmlns=\"urn:source\">", 1)),
		refFeed(strings.Replace(entry, "<id>", "<id><data/>", 1)),
		refFeed(strings.Replace(entry, "<title>", "<title type=\"text\" type=\"text\">", 1)),
		refFeed(strings.Repeat("<x>", 33) + strings.Repeat("</x>", 33)),
		refFeed(entry, entry), refFeed(refEntry("2601.00012v2", "Unexpected")),
		refFeed(refEntry("2601.00011v2", "A"), refEntry("2601.00011v3", "B")),
	} {
		f := referenceFixture(t, data)
		text, err := f.app.callTool(t.Context(), checkReferencesTool, json.RawMessage(`{"paper_ids":["2601.00011","2601.00013"]}`))
		if err == nil || text != "" || len(f.app.references) != 0 || strings.Contains(err.Error(), "private") ||
			strings.Contains(err.Error(), "example.com") {
			t.Fatal(err, text)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := parseReferences(ctx, []byte(refFeed(entry)), 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestIneligibleMetadataNeverYieldsAnExport(t *testing.T) {
	good := refEntry("2601.00011v2", "Title")
	for _, tc := range []struct{ item, status string }{
		{refEntry("2601.00011", "Unversioned"), "version_missing"},
		{strings.Replace(good, "<title>Title</title>", "", 1), "incomplete_metadata"},
		{strings.Replace(good, "<name>Research Group</name>", "", 1), "invalid_metadata"},
		{strings.Replace(good, "<name>", "<name>Other</name><name>", 1), "invalid_metadata"},
		{strings.Replace(good, "<title>", "<title type=\"html\">", 1), "invalid_metadata"},
		{strings.Replace(good, "Title", "<b>Rich</b>", 1), "invalid_metadata"},
		{strings.Replace(good, "2027-03-15", "2024-03-15", 1), "incomplete_metadata"},
		{strings.Replace(good, "2027-03-15", "bad", 1), "invalid_metadata"},
		{strings.Replace(good, "cs.HC", "bad}", 1), "invalid_metadata"},
		{strings.Replace(good, "Title", strings.Repeat("x", maxMetadataBytes+1), 1), "metadata_limit"},
		{strings.Replace(good, "</entry>", strings.Repeat("<author><name>A</name></author>", maxReferenceAuthors)+"</entry>", 1), "metadata_limit"},
	} {
		f := referenceFixture(t, refFeed(tc.item))
		out := referencePreview(t, f, "2601.00011")
		if out.Preview != "" || out.Ready != 0 || out.Rows[0].Status != tc.status || out.Rows[0].Title != "" {
			t.Fatal(tc.status, out)
		}
	}
}

func TestBibliographySizeFailureIsAtomicAndSelectionRemainsReusable(t *testing.T) {
	var ids, entries []string
	for i := range 8 {
		id := fmt.Sprintf("2601.%05d", i+1)
		ids = append(ids, id)
		entries = append(entries, refEntry(id+"v1", strings.Repeat("a", 6600)))
	}
	f := referenceFixture(t, refFeed(entries...))
	preview := referencePreview(t, f, ids...)
	if preview.Ready != 8 || !preview.Rows[0].Clipped {
		t.Fatal(preview)
	}
	for _, format := range []string{"bibtex", "csl-json"} {
		large, _ := json.Marshal(referenceArgs(preview.Preview, []int{1, 2, 3, 4, 5, 6, 7, 8}, format))
		if text, err := f.app.callTool(t.Context(), exportReferencesTool, large); text != "" || !errors.Is(err, errReferenceSize) {
			t.Fatal(len(text), err)
		}
		var result referenceExport
		referenceCall(t, f.app, exportReferencesTool, referenceArgs(preview.Preview, []int{2}, format), &result)
		if len(result.Data) < 6600 || !slices.Equal(result.IDs, []string{"2601.00002v1"}) {
			t.Fatal("truncated smaller selection")
		}
	}
	if len(f.ids()) != 1 {
		t.Fatal(f.ids())
	}
}

func TestReferenceToolsAtConnectorHost(t *testing.T) {
	f := referenceFixture(t, refFeed(refEntry("2601.00011v2", "Paper")))
	h := exttest.StartWith(t, manifest, exttest.Serve(t, program(f.app)), func(p *wire.InitializeParams) { p.Hub.Locale = "en" })
	call := func(name string, args any, out any) {
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		var result wire.ConnectorCallResult
		if err := h.Call("connector.tools.call", wire.ConnectorCallParams{Contribution: connectorID, Name: name, Args: raw}, &result); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(result.Text), out); err != nil {
			t.Fatal(err)
		}
	}
	var report referenceReport
	call(checkReferencesTool, map[string]any{"paper_ids": []string{"2601.00011"}}, &report)
	var result referenceExport
	call(exportReferencesTool, referenceArgs(report.Preview, []int{1}, "bibtex"), &result)
	if report.Ready != 1 || !strings.Contains(result.Data, "eprint = {2601.00011v2}") || len(f.ids()) != 1 {
		t.Fatal(result)
	}
	for _, name := range []string{checkReferencesTool, exportReferencesTool} {
		if !slices.ContainsFunc(readTools, func(d tool) bool { return d.Name == name && d.InputSchema["additionalProperties"] == false }) {
			t.Fatal(name)
		}
	}
	var installed wire.Manifest
	if json.Unmarshal(manifest, &installed) != nil || !slices.Equal(installed.Permissions.Network, []string{"export.arxiv.org"}) ||
		len(installed.Secrets) != 0 || len(installed.Contributes.Connectors) != 1 {
		t.Fatal("unexpected privileges")
	}
}
