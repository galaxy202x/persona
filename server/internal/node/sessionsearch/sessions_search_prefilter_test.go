package sessionsearch

import (
	"context"
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/nwverse/persona/server/internal/chatsearch/searchtext"
	"pgregory.net/rapid"
)

// PrefilterLineHolds may only say a line cannot hold every word; it must never rule out a line whose real,
// Markdown-aware match (searchtext.IndexText + searchtext.Matches) would find every word. These two cases are
// the ones docs/plans/plan-session-search.md names by name: "foo**bar**" for the query "foobar" (the reduction
// strips the emphasis markers) and "[foo](u)bar" for "foobar" (a link target's "](" spares the whole line from the
// reduction, since stripping its punctuation could as easily eat a real letter as a markup character).
func TestPrefilterLineHoldsNamedCases(t *testing.T) {
	cases := []struct {
		name, line, query string
	}{
		{"double-star emphasis", "foo**bar**", "foobar"},
		{"link target brackets", "[foo](u)bar", "foobar"},
		{"reference label brackets", "see [the fix][ref] here", "thefix"},
		{"html tag adjacent letters", "<b>foo</b>bar", "foobar"},
		{"html entity", "foo&amp;bar", "foobar"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			words := searchtext.Words(c.query)
			if !prefilterLineHolds(c.line, words) {
				t.Errorf("prefilterLineHolds(%q, %q) = false, want true (must never rule out a real match)", c.line, c.query)
			}
		})
	}
}

// A line that plainly cannot hold the query (no letters in common at all) is ruled out, so the prefilter actually
// saves work; otherwise it would be a no-op and sessions.search's scan would parse every candidate regardless.
func TestPrefilterLineHoldsRulesOutAClearMiss(t *testing.T) {
	words := searchtext.Words("zzzznotpresent")
	if prefilterLineHolds(`{"type":"user","message":{"content":"hello world, nothing like that here"}}`, words) {
		t.Fatal("PrefilterLineHolds ruled nothing out for a line with no letters in common with the query")
	}
}

// Case, full/half width and Chinese text all fold the same way as the real match (searchtext.Fold: NFKC + lower).
func TestPrefilterLineHoldsFoldsLikeTheRealMatch(t *testing.T) {
	cases := []struct {
		name, line, query string
	}{
		{"upper case query, lower case line", "the retry budget is RELAY_RETRY_BUDGET", "relay_retry_budget"},
		{"fullwidth digits in line", "错误码４０４已修复", "错误码404"}, // ４０４ (fullwidth) vs 404
		{"chinese words split across punctuation", "修复了，登录，页面的问题", "登录 页面"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			words := searchtext.Words(c.query)
			if !prefilterLineHolds(c.line, words) {
				t.Errorf("prefilterLineHolds(%q, %q) = false, want true", c.line, c.query)
			}
		})
	}
}

// JSON escapes in the raw line (as a transcript actually stores a multi-line message) are undone before the
// reduction, so a match split across an escaped newline or an escaped quote is not missed.
func TestPrefilterLineHoldsUnescapesJSON(t *testing.T) {
	raw := `{"text":"line one\nthe RELAY_RETRY_BUDGET fix\nline three"}`
	words := searchtext.Words("RELAY_RETRY_BUDGET")
	if !prefilterLineHolds(raw, words) {
		t.Fatalf("PrefilterLineHolds did not see the word across a JSON-escaped newline/\\u escape: %q", raw)
	}
}

// No words at all (an empty or all-stopword-like query) holds trivially: there is nothing to rule out.
func TestPrefilterLineHoldsEmptyWords(t *testing.T) {
	if !prefilterLineHolds("anything at all", nil) {
		t.Fatal("PrefilterLineHolds with no words must hold")
	}
}

// Property test: over many generated lines mixing the Markdown/HTML/JSON-escape constructs the plan calls out
// (emphasis, code spans, links, images, reference links, fullwidth letters, JSON escapes) and a literal query drawn
// from the same line, PrefilterLineHolds must never rule out a line containing that literal word.
// The searchtext tests cover Markdown stripping separately.
func TestPrefilterLineHoldsPropertyNeverFalseNegative(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	templates := []string{
		"foo**%s**bar",
		"*%s* plain",
		"`%s` in code",
		"[%s](https://example.com/x)",
		"![%s](https://example.com/img.png)",
		"[%s][ref]",
		"~~%s~~ strike",
		"<b>%s</b>",
		"%s &amp; more",
		"plain %s text",
		"行内文字 %s 结束",
		"\\n%s\\nescaped",
	}
	words := []string{"foobar", "重试预算", "RELAY_BUDGET", "login", "退款"}
	for i := 0; i < 500; i++ {
		w := words[rng.Intn(len(words))]
		tmpl := templates[rng.Intn(len(templates))]
		line := strings.Replace(tmpl, "%s", w, 1)
		q := searchtext.Words(w)
		if !prefilterLineHolds(line, q) {
			t.Fatalf("PrefilterLineHolds ruled out a line that contains its own query literally: line=%q query=%q", line, w)
		}
	}
}

func TestFileMayMatchPlainZstAndCancel(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "chat.jsonl")
	content := "{\"text\":\"nothing relevant here\"}\n{\"text\":\"fix RELAY_RETRY_BUDGET now\"}\n"
	if err := os.WriteFile(plain, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	zstPath := filepath.Join(dir, "chat.jsonl.zst")
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zstPath, enc.EncodeAll([]byte(content), nil), 0o600); err != nil {
		t.Fatal(err)
	}
	enc.Close()

	hit := NewPrefilter(searchtext.Words("relay_retry_budget"))
	miss := NewPrefilter(searchtext.Words("zzzzabsenttoken"))
	ctx := context.Background()
	for _, p := range []string{plain, zstPath} {
		if !FileMayMatch(ctx, p, hit) {
			t.Fatalf("FileMayMatch(%s, hit) = false, want true", p)
		}
		if FileMayMatch(ctx, p, miss) {
			t.Fatalf("FileMayMatch(%s, miss) = true, want false", p)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if FileMayMatch(canceled, plain, hit) {
		t.Fatal("FileMayMatch with cancelled context should return false")
	}
	if !FileMayMatch(ctx, filepath.Join(dir, "missing.jsonl"), miss) {
		t.Fatal("FileMayMatch on unreadable file must return true so caller reports the read error")
	}
}

func TestPrefilterLineHoldsJSONBackspaceAndFormFeed(t *testing.T) {
	if got := jsonUnescapeLoose(`foo\bbar\fbaz`); got != "foo\bbar\fbaz" {
		t.Fatalf("jsonUnescapeLoose(`foo\\bbar\\fbaz`) = %q, want %q", got, "foo\bbar\fbaz")
	}

	// Node.js, Python, and Rust JSON encoders serialize U+0008 as \b and U+000C as \f.
	// Backspace is not Unicode whitespace, so searchtext.Words keeps "foo\bbar" as one word.
	decoded := "foo\bbar"
	words := searchtext.Words(decoded)
	if !searchtext.Matches(decoded, words) {
		t.Fatalf("sanity: searchtext.Matches(%q, %v) = false", decoded, words)
	}
	if !prefilterLineHolds(`{"text":"foo\bbar"}`, words) {
		t.Fatal("prefilter falsely excluded JSON line with \\b escape")
	}
	if !NewPrefilter([]string{"foo\fbar"}).LineHolds(`{"text":"foo\fbar"}`) {
		t.Fatal("prefilter falsely excluded JSON line with \\f escape")
	}
}

func TestPrefilterLineHoldsRejectsSignedUnicodeEscapes(t *testing.T) {
	raw := `pattern \u-041 and \u+042 here`
	if got := jsonUnescapeLoose(raw); got != raw {
		t.Fatalf("jsonUnescapeLoose(%q) = %q, want unchanged", raw, got)
	}
	if !prefilterLineHolds(raw, searchtext.Words("u041 u042")) {
		t.Fatal("prefilter falsely excluded line containing non-JSON \\u-041 / \\u+042")
	}
}

func TestPrefilterNeverFalseExcludesJSONEscapes_Rapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		parts := rapid.SliceOfN(
			rapid.SampledFrom([]string{
				"alpha", "beta", "重试", "404", "\b", "\f", "\n", "\r", "\t",
				"\\", "\"", "/", "😀", " ", "**", "\\u-041", "\\u+042",
			}),
			1, 8,
		).Draw(t, "parts")
		msg := strings.Join(parts, "")
		words := searchtext.Words(msg)
		if len(words) == 0 || !searchtext.Matches(msg, words) {
			return
		}
		// Encode like Node/Python/Rust JSON serializers that emit \b and \f.
		rawBytes, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		jsonLine := `{"text":` + strings.NewReplacer(`\u0008`, `\b`, `\u000c`, `\f`).Replace(string(rawBytes)) + `}`
		if !NewPrefilter(words).LineHolds(jsonLine) {
			t.Fatalf("false exclusion: msg=%q jsonLine=%q words=%v", msg, jsonLine, words)
		}
	})
}
