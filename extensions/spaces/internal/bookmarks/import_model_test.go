package bookmarks_test

import (
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/bookmarks"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/templates"
)

func bookmarkNest(folders []string, body string) string {
	var open, close strings.Builder
	for _, name := range folders {
		open.WriteString("<DT><H3>" + name + "</H3><DL><p>")
		close.WriteString("</DL><p>")
	}
	return open.String() + body + close.String()
}

func TestBookmarkImportModel(t *testing.T) {
	coverage := map[string]int{}
	urls := []string{
		"https://example.com/private-path-1",
		"https://EXAMPLE.com:443/private-path-1",
		"http://example.org/private-path-2?private-query=1",
		"http://example.org/private-path-2?private-query=2",
		"https://example.net/private-path-3#frag-a",
		"https://example.net/private-path-3#frag-b",
		"https://example.net/private%2Fpath-4",
		"https://example.net/private/path-4",
		"https://sub.example.com:8443/private-path-5",
		"javascript:void(0)",
		"file:///etc/private-path-6",
		"https://user:secret@example.com/private-path-7",
		"https://example.com/private path-8",
		"https://example.com/\u202eprivate-path-9",
		"//example.com/private-path-10",
	}
	titles := []string{"Guide", "A &amp; B", "", "https://private-title.example/secret?x=1", strings.Repeat("T", 201), "Short <b>bold</b>"}
	folders := []string{"Reading", "Work &amp; life", "Archive"}
	for seed := uint64(0); seed < 12; seed++ {
		rng := rand.New(rand.NewPCG(6061, seed+1))
		b, sp := reading(t, false)
		for round := 0; round < 10; round++ {
			var body strings.Builder
			rows := 4 + rng.IntN(11)
			for i := 0; i < rows; i++ {
				u := urls[rng.IntN(len(urls))]
				title := titles[rng.IntN(len(titles))]
				href := strings.ReplaceAll(u, "&", "&amp;")
				body.WriteString(link(href, title))
				if rng.IntN(5) == 0 {
					// Exact duplicate row in the same export.
					body.WriteString(link(href, title))
				}
				if i == 2 && rng.IntN(2) == 0 {
					body.WriteString(bookmarkNest([]string{folders[rng.IntN(len(folders))]}, link("https://nested.example/private-path-n", "Nested")))
				}
			}
			content := body.String()
			if rng.IntN(2) == 0 {
				content = bookmarkNest([]string{folders[rng.IntN(len(folders))], folders[rng.IntN(len(folders))]}, content)
			}
			source := export(content)
			before := encoded(t, b)
			first, err := bookmarks.Preview(b, sp.ID, source, "", 0)
			if err != nil {
				t.Fatal(seed, round, err)
			}
			if encoded(t, b) != before {
				t.Fatal(seed, round, "preview modified the base")
			}
			// Page through the whole export with its revision.
			var allRows []bookmarks.Row
			page := first
			for {
				allRows = append(allRows, page.Rows...)
				if page.Next == 0 {
					break
				}
				coverage["pages"]++
				next, err := bookmarks.Preview(b, sp.ID, source, first.Revision, page.Next)
				if err != nil {
					t.Fatal(seed, round, err)
				}
				if next.Next == 0 && len(next.Rows) == 0 {
					t.Fatal(seed, round, "empty final page")
				}
				page = next
			}
			if len(allRows) != first.Total || first.New+first.Existing+first.Duplicates+first.Rejected != first.Total {
				t.Fatalf("seed %d round %d counts %+v rows %d", seed, round, first, len(allRows))
			}
			for i, row := range allRows {
				if row.Number != i+1 {
					t.Fatalf("seed %d round %d row number %d want %d", seed, round, row.Number, i+1)
				}
				coverage[string(row.Result)]++
				if row.Result == bookmarks.Rejected {
					coverage["reject_"+row.Reason]++
					if row.Host != "" || row.Title != "" || row.Folder != "" {
						t.Fatalf("seed %d round %d rejected row disclosed %+v", seed, round, row)
					}
				} else if row.Result == bookmarks.Duplicate && (row.SameAs < 1 || row.SameAs >= row.Number) {
					t.Fatalf("seed %d round %d duplicate pointer %+v", seed, round, row)
				}
				if strings.Contains(row.Title, "private-title") {
					t.Fatalf("seed %d round %d URL-like title leaked: %+v", seed, round, row)
				}
			}
			previewJSON := encoded(t, first)
			for _, secret := range []string{"private-path", "private-query", "frag-a", "frag-b", "secret", "javascript:", "file://", "private-title", "\u202e"} {
				if strings.Contains(previewJSON, secret) {
					t.Fatalf("seed %d round %d preview leaked %q", seed, round, secret)
				}
			}
			// Pick distinct new rows and apply them.
			var choices []int
			for _, row := range allRows {
				if row.Result == bookmarks.New && len(choices) < 25 && rng.IntN(2) == 0 {
					choices = append(choices, row.Number)
				}
			}
			if len(choices) == 0 {
				continue
			}
			// Invalid selections are refused without changing the base.
			if _, err := bookmarks.Apply(b, sp.ID, source, first.Revision, []int{choices[0], choices[0]}, at); !errors.Is(err, bookmarks.ErrSelection) {
				t.Fatalf("seed %d round %d accepted duplicate selection: %v", seed, round, err)
			}
			if encoded(t, b) != before {
				t.Fatal(seed, round, "invalid selection modified the base")
			}
			oldClips := len(sp.Entities)
			existingBefore := map[string]string{}
			for _, e := range sp.Entities {
				if e.Type == "clip" {
					existingBefore[e.ID] = encoded(t, e)
				}
			}
			receipt, err := bookmarks.Apply(b, sp.ID, source, first.Revision, choices, at.Add(time.Duration(round)*time.Minute))
			if err != nil {
				t.Fatal(seed, round, err)
			}
			if len(receipt.Added) != len(choices) || len(sp.Entities) != oldClips+len(choices) {
				t.Fatalf("seed %d round %d receipt %+v entities %d -> %d", seed, round, receipt, oldClips, len(sp.Entities))
			}
			receiptJSON := encoded(t, receipt)
			if strings.Contains(receiptJSON, "private-path") || strings.Contains(receiptJSON, "private-query") || strings.Contains(receiptJSON, "frag-") {
				t.Fatalf("seed %d round %d receipt leaked URL", seed, round)
			}
			for _, e := range sp.Entities {
				if e.Type != "clip" {
					continue
				}
				if prior, ok := existingBefore[e.ID]; ok && encoded(t, e) != prior {
					t.Fatalf("seed %d round %d modified existing clip %s", seed, round, e.ID)
				}
				if _, ok := existingBefore[e.ID]; !ok {
					if e.Values["read"] != false {
						t.Fatalf("seed %d round %d new clip read state %+v", seed, round, e)
					}
					coverage["clips"]++
				}
			}
			// Replaying the same revision must fail; the next preview sees the saved clips.
			after := encoded(t, b)
			if _, err := bookmarks.Apply(b, sp.ID, source, first.Revision, choices, at); !errors.Is(err, bookmarks.ErrStale) {
				t.Fatalf("seed %d round %d replay accepted: %v", seed, round, err)
			}
			if encoded(t, b) != after {
				t.Fatal(seed, round, "replay modified the base")
			}
			again, err := bookmarks.Preview(b, sp.ID, source, "", 0)
			if err != nil {
				t.Fatal(seed, round, err)
			}
			chosen := map[int]bool{}
			for _, n := range choices {
				chosen[n] = true
			}
			for _, row := range again.Rows {
				if chosen[row.Number] {
					if row.Result != bookmarks.Existing && row.Result != bookmarks.Duplicate {
						t.Fatalf("seed %d round %d saved row %d came back as %+v", seed, round, row.Number, row)
					}
				}
			}
			coverage["applied_rounds"]++
		}
		coverage["seeds"]++
	}
	// Stable revision guards across pages and spaces.
	b, sp := reading(t, false)
	source := export(link("https://example.com/one", "One"))
	p, err := bookmarks.Preview(b, sp.ID, source, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bookmarks.Preview(b, sp.ID, source, p.Revision, 1); !errors.Is(err, bookmarks.ErrPage) {
		t.Fatal("accepted unaligned offset")
	}
	if _, err := bookmarks.Preview(b, sp.ID, source, "wrong", 0); !errors.Is(err, bookmarks.ErrStale) {
		t.Fatal("accepted wrong revision")
	}
	otherSpace, err := templates.Apply(b, "reading", "Other", false, at)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bookmarks.Apply(b, otherSpace.ID, source, p.Revision, []int{1}, at); !errors.Is(err, bookmarks.ErrStale) {
		t.Fatal("accepted cross-space revision")
	}
	for _, key := range []string{"new", "already_saved", "duplicate_in_export", "skipped", "reject_unsupported_link", "reject_invalid_title", "pages", "clips", "applied_rounds", "seeds"} {
		if coverage[key] == 0 {
			t.Fatalf("vacuous coverage %q: %v", key, coverage)
		}
	}
	if coverage["seeds"] != 12 {
		t.Fatalf("seeds: %v", coverage)
	}
	t.Logf("coverage %v", coverage)
}
