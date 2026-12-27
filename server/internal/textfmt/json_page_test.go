package textfmt

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

type bytePageEnvelope struct {
	Format     string `json:"format"`
	Offset     int    `json:"offset"`
	NextOffset int    `json:"next_offset"`
	TotalBytes int    `json:"total_bytes"`
	Complete   bool   `json:"complete"`
	Data       string `json:"data"`
}

// rebuildJSONPages follows next_offset and concatenates data until complete,
// mirroring the model's reconstruction path.
func rebuildJSONPages(t *testing.T, text string, maxBytes int, offset int) string {
	t.Helper()
	var joined strings.Builder
	seen := map[int]bool{}
	for {
		if seen[offset] {
			t.Fatalf("offset %d revisited; continuation did not advance", offset)
		}
		seen[offset] = true
		raw := JSONBytePage(text, offset, maxBytes, "persona_settings", "appearance.ui_placements")
		if !utf8.ValidString(raw) {
			t.Fatalf("page is not valid UTF-8 at offset %d", offset)
		}
		var page bytePageEnvelope
		if err := json.Unmarshal([]byte(raw), &page); err != nil {
			t.Fatalf("page at offset %d is not valid JSON: %v\n%s", offset, err, raw)
		}
		if len(raw) > maxBytes {
			t.Fatalf("page at offset %d is %d bytes, over cap %d", offset, len(raw), maxBytes)
		}
		if page.TotalBytes != len(text) {
			t.Fatalf("total_bytes = %d, want %d", page.TotalBytes, len(text))
		}
		if page.Offset != offset {
			t.Fatalf("page offset = %d, want %d", page.Offset, offset)
		}
		joined.WriteString(page.Data)
		if page.Complete {
			if page.NextOffset != len(text) {
				t.Fatalf("final next_offset = %d, want %d", page.NextOffset, len(text))
			}
			return joined.String()
		}
		if page.NextOffset <= offset {
			t.Fatalf("next_offset %d did not advance from %d", page.NextOffset, offset)
		}
		offset = page.NextOffset
	}
}

func TestJSONBytePageReconstructsLargeJSONExactly(t *testing.T) {
	// Synthetic >70 KiB layout-shaped value with multibyte content so chunk
	// boundaries can split a rune.
	entry := strings.Repeat("slot_visibility_", 20) + "色" + strings.Repeat("x", 200)
	var b strings.Builder
	b.WriteString(`{"format":"entries","surfaces":{"main":{"regions":[`)
	for i := 0; i < 400; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":"region_`)
		b.WriteString(strings.Repeat("a", 12))
		b.WriteString(`_` + strings.Repeat("0123456789", 4) + `","rows":["`)
		b.WriteString(entry)
		b.WriteString(`"]}`)
	}
	b.WriteString(`]}}}`)
	text := b.String()
	if len(text) <= 70*1024 {
		t.Fatalf("fixture must exceed 70 KiB, got %d", len(text))
	}
	if !json.Valid([]byte(text)) {
		t.Fatal("fixture is not valid JSON")
	}

	for _, maxBytes := range []int{4096, 48 * 1024} {
		got := rebuildJSONPages(t, text, maxBytes, 0)
		if got != text {
			t.Fatalf("reconstruction at cap %d differs (%d vs %d bytes)", maxBytes, len(got), len(text))
		}
		if !json.Valid([]byte(got)) {
			t.Fatalf("reconstructed text at cap %d is not valid JSON", maxBytes)
		}
	}
}

func TestJSONBytePagePreservesOffsetAndEnd(t *testing.T) {
	text := `{"a":"` + strings.Repeat("é", 5000) + `"}`
	first := JSONBytePage(text, 0, 2048, "persona_settings", "")
	var page bytePageEnvelope
	if err := json.Unmarshal([]byte(first), &page); err != nil {
		t.Fatal(err)
	}
	if page.Complete || page.NextOffset == 0 || page.NextOffset >= len(text) {
		t.Fatalf("unexpected first page: %+v", page)
	}
	// An offset inside a rune is snapped to a rune boundary and data matches the range.
	mid := page.NextOffset + 1
	snapped := JSONBytePage(text, mid, 2048, "", "")
	var p2 bytePageEnvelope
	if err := json.Unmarshal([]byte(snapped), &p2); err != nil {
		t.Fatal(err)
	}
	if p2.Offset < page.NextOffset {
		t.Fatalf("offset moved backwards: page1=%d got=%d", page.NextOffset, p2.Offset)
	}
	if !utf8.ValidString(text[p2.Offset:]) {
		t.Fatal("snapped offset does not start at a rune boundary")
	}
	if p2.NextOffset <= p2.Offset || text[p2.Offset:p2.NextOffset] != p2.Data {
		t.Fatal("data does not match the advertised byte range")
	}

	// Past-the-end offset returns a valid empty final page.
	end := JSONBytePage(text, len(text)+99, 2048, "", "")
	var last bytePageEnvelope
	if err := json.Unmarshal([]byte(end), &last); err != nil {
		t.Fatal(err)
	}
	if !last.Complete || last.Offset != len(text) || last.NextOffset != len(text) || last.Data != "" {
		t.Fatalf("bad end page: %+v", last)
	}
}

func TestJSONBytePageKeepsSmallText(t *testing.T) {
	text := `{"ok":true}`
	if got := JSONBytePage(text, 0, 4096, "x", ""); got != text {
		t.Fatalf("small text changed: %q", got)
	}
}

func TestJSONBytePageHonorsOffsetOnSmallText(t *testing.T) {
	text := `{"ok":true,"n":1}`
	// Positive continuation offset must page even though the whole value fits.
	got := JSONBytePage(text, 4, 4096, "x", "")
	var page bytePageEnvelope
	if err := json.Unmarshal([]byte(got), &page); err != nil {
		t.Fatalf("offset page is not JSON: %v\n%s", err, got)
	}
	if page.Offset != 4 || page.Data != text[4:] || !page.Complete {
		t.Fatalf("unexpected page for offset 4: %+v", page)
	}

	// An offset at/after the end is a valid empty final page.
	end := JSONBytePage(text, len(text), 4096, "x", "")
	var last bytePageEnvelope
	if err := json.Unmarshal([]byte(end), &last); err != nil {
		t.Fatal(err)
	}
	if !last.Complete || last.Data != "" || last.NextOffset != len(text) {
		t.Fatalf("bad end page: %+v", last)
	}
}
