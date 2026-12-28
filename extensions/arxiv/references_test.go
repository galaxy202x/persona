package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func refEntry(id, title string) string {
	return fmt.Sprintf(`<entry>
    <id>http://arxiv.org/abs/%s</id>
    <title>%s</title>
    <author><name>Research Group</name></author>
    <author><name>Example, A.</name></author>
    <published>2026-01-07T08:00:00Z</published>
    <updated>2027-03-15T10:00:00Z</updated>
    <arxiv:primary_category term="cs.HC"/>
    <category term="cs.AI"/>
    <summary>Unrelated abstract</summary>
    <link href="https://example.com/never-open"/>
    </entry>`, id, title)
}

func refFeed(items ...string) string {
	return `<feed xmlns="http://www.w3.org/2005/Atom" xmlns:arxiv="http://arxiv.org/schemas/atom">` + strings.Join(items, "") + "</feed>"
}

type referenceSource struct {
	mu    sync.Mutex
	calls []string
	app   *app
}

func referenceFixture(t *testing.T, data string) *referenceSource {
	t.Helper()
	f := &referenceSource{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/api/query" || q.Get("id_list") == "" ||
			q.Get("max_results") == "" || len(q) != 2 || r.Header.Get("Accept") != "application/atom+xml" {
			t.Error("unexpected reference request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.calls = append(f.calls, q.Get("id_list"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/atom+xml")
		fmt.Fprint(w, data)
	}))
	f.app = &app{client: newClient(srv.URL)}
	t.Cleanup(srv.Close)
	t.Cleanup(func() { f.app.clearReferences() })
	return f
}

func (f *referenceSource) ids() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func referenceCall(t *testing.T, a *app, name string, args any, out any) string {
	t.Helper()
	data, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.callTool(t.Context(), name, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(result), out); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestReferenceCheckReconcilesOrderDuplicatesAndVersions(t *testing.T) {
	f := referenceFixture(t, refFeed(
		refEntry("hep-th/9901001v3", "Archive paper"),
		refEntry("2601.00012v4", "Wrong revision"),
		refEntry("2601.00011v2", "A title"),
	))
	requested := []string{"arXiv:2601.00011", "https://arxiv.org/abs/hep-th/9901001v3", "2601.00011",
		"2601.00012v3", "2601.00013", "2601.00014v1", "2601.00014", "https://example.com/private", "2600.00015"}
	var r referenceReport
	result := referenceCall(t, f.app, checkReferencesTool, map[string]any{"paper_ids": requested}, &r)
	if r.Ready != 2 || r.Requested != 9 || len(r.Rows) != 9 || len(r.Preview) != 32 || r.Expires == nil ||
		!slices.Equal(f.ids(), []string{"2601.00011,hep-th/9901001v3,2601.00012v3,2601.00013"}) {
		t.Fatal(result, f.ids())
	}
	for i, status := range []string{"ready", "ready", "duplicate", "version_mismatch", "missing", "version_conflict", "version_conflict", "invalid_id", "invalid_id"} {
		if r.Rows[i].Position != i+1 || r.Rows[i].Status != status {
			t.Fatal(i, result)
		}
	}
	if r.Rows[2].DuplicateOf != 1 || r.Rows[0].Resolved != "2601.00011v2" || r.Rows[0].VersionDate != "2027-03-15" ||
		r.Rows[0].FirstDate != "2026-01-07" || r.Rows[1].Resolved != "hep-th/9901001v3" ||
		strings.Contains(result, "example.com") || strings.Contains(result, "Unrelated abstract") || strings.Contains(result, "Wrong revision") {
		t.Fatal(result)
	}
}

func referencePreview(t *testing.T, f *referenceSource, ids ...string) referenceReport {
	t.Helper()
	var out referenceReport
	referenceCall(t, f.app, checkReferencesTool, map[string]any{"paper_ids": ids}, &out)
	return out
}

func referenceArgs(preview string, positions []int, format string) map[string]any {
	return map[string]any{"preview": preview, "positions": positions, "format": format}
}

func TestTwoBibliographyFormatsPreserveVersionDatesAndLiteralNames(t *testing.T) {
	longTitle := strings.Repeat("é", 215) + " &amp; continued"
	item := strings.Replace(refEntry("2601.00011v3", longTitle), "Research Group", "Example and Test Group", 1)
	f := referenceFixture(t, refFeed(refEntry("math.GT/0309136v1", "Older paper"), item))
	preview := referencePreview(t, f, "2601.00011", "math.GT/0309136v1")
	if preview.Ready != 2 || !preview.Rows[0].Clipped || preview.Rows[0].Category != "cs.HC" {
		t.Fatal(preview)
	}
	for _, format := range []string{"bibtex", "csl-json"} {
		var result referenceExport
		raw := referenceCall(t, f.app, exportReferencesTool, referenceArgs(preview.Preview, []int{2, 1}, format), &result)
		if !slices.Equal(result.Positions, []int{1, 2}) || !slices.Equal(result.IDs, []string{"2601.00011v3", "math.GT/0309136v1"}) ||
			strings.Contains(raw, "Unrelated abstract") || strings.Contains(raw, "example.com") || strings.Contains(raw, preview.Preview) {
			t.Fatal(raw)
		}
		switch format {
		case "bibtex":
			for _, piece := range []string{
				"@misc{arxiv-2601.00011v3,", "@misc{arxiv-math.GT-0309136v1,",
				"author = {{Example and Test Group} and {Example, A.}}", "year = {2027}", "eprint = {2601.00011v3}",
				"primaryClass = {cs.HC}", strings.Repeat("é", 215) + ` \& continued`,
				"https://arxiv.org/abs/math.GT/0309136v1",
			} {
				if !strings.Contains(result.Data, piece) {
					t.Fatal(piece, result.Data)
				}
			}
			if strings.Count(result.Data, "@misc{") != 2 {
				t.Fatal(result.Data)
			}
		case "csl-json":
			var entries []cslArticle
			if json.Unmarshal([]byte(result.Data), &entries) != nil || len(entries) != 2 ||
				entries[0].Original.Parts[0] != [3]int{2026, 1, 7} || entries[0].Issued.Parts[0] != [3]int{2027, 3, 15} ||
				entries[0].Authors[0].Literal != "Example and Test Group" || entries[0].Authors[1].Literal != "Example, A." ||
				entries[0].Version != "3" || entries[0].Title != strings.Repeat("é", 215)+" & continued" ||
				entries[0].Identifier != "2601.00011v3" || entries[1].URL != "https://arxiv.org/abs/math.GT/0309136v1" {
				t.Fatal(result.Data)
			}
		}
	}
	if len(f.ids()) != 1 {
		t.Fatal("export performed another lookup", f.ids())
	}
}

func TestBibTeXMetadataIsPlainTextEvenWithSpecialCharacters(t *testing.T) {
	title := `Test } % ^ ~ # $ _ &amp; \example{value}`
	f := referenceFixture(t, refFeed(refEntry("2601.00011v2", title)))
	got := referencePreview(t, f, "2601.00011v2")
	var out referenceExport
	referenceCall(t, f.app, exportReferencesTool, referenceArgs(got.Preview, []int{1}, "bibtex"), &out)
	want := `Test \textbraceright{} \% \textasciicircum{} \textasciitilde{} \# \$ \_ \& \textbackslash{}example\textbraceleft{}value\textbraceright{}`
	if !strings.Contains(out.Data, want) || strings.Contains(out.Data, `\example{`) ||
		strings.Count(out.Data, "{") != strings.Count(out.Data, "}") {
		t.Fatal(out.Data)
	}
}

func TestReferenceCheckRejectionsAndUnavailableSelectionsStayLocal(t *testing.T) {
	f := referenceFixture(t, refFeed(refEntry("2601.00011v2", "Chapter")))
	invalid := referencePreview(t, f, "2601.00011", "2601.00011v3", "private draft", "https://example.com/abs/2601.00011")
	if invalid.Queried != 0 || invalid.Ready != 0 || invalid.Preview != "" || invalid.Expires != nil || len(f.ids()) != 0 {
		t.Fatal(invalid)
	}
	for _, raw := range []string{
		`{}`, `[]`, `{"paper_ids":[""]}`, `{"paper_ids":["2601.00011"],"paper_ids":[]}`,
		`{"paper_ids":[]}`, `{"paper_ids":[null]}`, `{"PAPER_IDS":["2601.00011"]}`, `{"paper_ids":[1]}`,
		`{"paper_ids":["2601.00011"],"start":0}`, `{"paper_ids":["2601.00011"]}{}`,
		`{"paper_ids":["` + strings.Repeat("a", 141) + `"]}`,
	} {
		if result, err := f.app.callTool(t.Context(), checkReferencesTool, json.RawMessage(raw)); err != errReferenceArgs || result != "" {
			t.Fatal(raw, err)
		}
	}
	if len(f.ids()) != 0 {
		t.Fatal(f.ids())
	}
	p := referencePreview(t, f, "2601.00011", "2601.00012", "2601.00011")
	for _, selection := range [][]int{nil, {}, {0}, {-1}, {1, 2}, {1, 3}, {1, 1}, {4}, {21}} {
		raw, _ := json.Marshal(referenceArgs(p.Preview, selection, "bibtex"))
		if text, err := f.app.callTool(t.Context(), exportReferencesTool, raw); text != "" || !errors.Is(err, errReferenceSelection) {
			t.Fatal(selection, err)
		}
	}
	for _, raw := range []string{
		`{"preview":"invalid","format":"bibtex","positions":[1]}`,
		`{"preview":"` + p.Preview + `","format":"blob","positions":[1]}`,
		`{"preview":"` + p.Preview + `","format":"bibtex","positions":[1],"positions":[2]}`,
		`{"preview":"` + p.Preview + `","format":"bibtex","positions":[1],"url":"https://example.com"}`,
	} {
		if text, err := f.app.callTool(t.Context(), exportReferencesTool, json.RawMessage(raw)); text != "" || err == nil {
			t.Fatal(err)
		}
	}
	if len(f.ids()) != 1 {
		t.Fatal("rejected local selection made a request")
	}
}

func TestReferenceExpiryEvictionAndRestart(t *testing.T) {
	f := referenceFixture(t, refFeed(refEntry("2601.00011v1", "Sample")))
	now := time.Date(2028, 1, 1, 9, 0, 0, 0, time.UTC)
	f.app.referenceClock = func() time.Time { return now }
	first := referencePreview(t, f, "2601.00011")
	var recent referenceReport
	for range maxReferenceSets {
		recent = referencePreview(t, f, "2601.00011")
	}
	if len(f.app.references) != maxReferenceSets || recent.Preview == first.Preview {
		t.Fatal("unbounded or shared reference sets")
	}
	expectExpired := func(a *app, preview string) {
		raw, _ := json.Marshal(referenceArgs(preview, []int{1}, "bibtex"))
		if result, err := a.callTool(t.Context(), exportReferencesTool, raw); result != "" || !errors.Is(err, errReferenceExpired) {
			t.Fatal(err)
		}
	}
	expectExpired(f.app, first.Preview)
	expectExpired(&app{client: f.app.client}, recent.Preview)
	now = now.Add(referenceLifetime)
	expectExpired(f.app, recent.Preview)
	if len(f.app.references) != 0 {
		t.Fatal("expired sets retained")
	}
	final := referencePreview(t, f, "2601.00011")
	now = now.Add(-time.Second)
	expectExpired(f.app, final.Preview)
}

func TestReferenceQueueSerializesAndCancelsWithoutAnotherRequest(t *testing.T) {
	q := newApp().client.queue
	if q == nil || atomRequestInterval != 3*time.Second {
		t.Fatal("public API queue not installed")
	}
	now := time.Date(2028, 4, 1, 0, 0, 0, 0, time.UTC)
	var pauses []time.Duration
	q.clock = func() time.Time { return now }
	q.pause = func(_ context.Context, d time.Duration) error {
		now = now.Add(d)
		pauses = append(pauses, d)
		return nil
	}
	release, err := q.acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := q.acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	release()
	release, err = q.acquire(t.Context())
	if err != nil || !slices.Equal(pauses, []time.Duration{2 * time.Second}) {
		t.Fatal(err, pauses)
	}
	release()
	q.pause = func(context.Context, time.Duration) error { return context.Canceled }
	if _, err := q.acquire(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(q.slot) != 0 {
		t.Fatal("aborted delay kept the connection reserved")
	}
	now = now.Add(4 * time.Second)
	release, err = q.acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestReferenceIdentityAppliesToSinglePaperReads(t *testing.T) {
	f := referenceFixture(t, refFeed(refEntry("2601.00011v2", "A title")))
	got, err := f.app.client.paper(t.Context(), "2601.00011")
	if err != nil || paperID(got) != "2601.00011v2" {
		t.Fatal(got, err)
	}
	for _, requested := range []string{"2601.00012", "2601.00011v1", "2601.00011v20"} {
		if _, err := f.app.client.paper(t.Context(), requested); !errors.Is(err, errReferenceIdentity) {
			t.Fatal(requested, err)
		}
	}
}
