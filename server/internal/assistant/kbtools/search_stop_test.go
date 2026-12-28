package kbtools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
)

func stopSearchHeader(t *testing.T, out string) map[string]any {
	t.Helper()
	first, _, ok := strings.Cut(out, "\n")
	if !ok {
		t.Fatalf("tool output has no header newline: %q", out)
	}
	var header map[string]any
	if err := json.Unmarshal([]byte(first), &header); err != nil {
		t.Fatalf("tool header is not JSON: %v\n%s", err, first)
	}
	return header
}

func TestSearchToolOnlyUsesCompletedEmptyWording(t *testing.T) {
	h := newHost(t)
	c := New(h)
	ctx := context.Background()
	const query = "private-query-term"
	lang := c.host.Lang(ctx)
	normalEmpty := i18n.T(lang, "assistant-kb_tools.search_empty", i18n.Args{"query": query})
	incompleteEmpty := i18n.T(lang, "assistant-kb_tools.search_incomplete_empty")
	partialNote := i18n.T(lang, "assistant-kb_tools.search_partial")

	t.Run("completed empty", func(t *testing.T) {
		out, err := c.formatSearchToolOutput(ctx, nil, query, "", 0, 0, nil, false, false, false, true,
			kbwire.SearchStopComplete, kbwire.SearchCauseNone)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, normalEmpty) || strings.Contains(out, incompleteEmpty) {
			t.Fatalf("completed empty wording wrong:\n%s", out)
		}
		header := stopSearchHeader(t, out)
		if header["stop_reason"] != kbwire.SearchStopComplete || header["stop_cause"] != kbwire.SearchCauseNone {
			t.Fatalf("header stop fields: %+v", header)
		}
		if _, found := header["partial"]; found {
			t.Fatalf("completed empty marked partial: %+v", header)
		}
	})

	t.Run("scan truncated zero hits", func(t *testing.T) {
		// A non-empty notice must not pass for a rendered hit or hide the incomplete-empty explanation.
		out, err := c.formatSearchToolOutput(ctx, nil, query, "[skipped] 1 extra notes folder was not searched", 0, 0, nil, false, false, false, true,
			kbwire.SearchStopScanTruncated, kbwire.SearchCauseDeadline)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, normalEmpty) || !strings.Contains(out, incompleteEmpty) {
			t.Fatalf("interrupted zero used a completed-empty message:\n%s", out)
		}
		if strings.Contains(out, "[skipped]") {
			t.Fatalf("the skipped-folder notice masked the incomplete-empty result:\n%s", out)
		}
		if strings.Contains(out, partialNote) {
			t.Fatalf("zero displayed hits must not get the partial-results sentence:\n%s", out)
		}
		header := stopSearchHeader(t, out)
		if header["stop_reason"] != kbwire.SearchStopScanTruncated || header["partial"] != true {
			t.Fatalf("header stop fields: %+v", header)
		}
		if strings.Contains(out, query) {
			t.Fatalf("incomplete diagnostic echoed the query:\n%s", out)
		}
	})

	t.Run("partial results keep hits", func(t *testing.T) {
		const hits = "docs/example.md: synthetic matching line"
		out, err := c.formatSearchToolOutput(ctx, nil, query, hits, 1, 1, nil, false, false, false, true,
			kbwire.SearchStopPartialResults, kbwire.SearchCauseDeadline)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, hits) || !strings.Contains(out, partialNote) {
			t.Fatalf("partial results did not stay visible:\n%s", out)
		}
		header := stopSearchHeader(t, out)
		if header["stop_reason"] != kbwire.SearchStopPartialResults || header["partial"] != true {
			t.Fatalf("header stop fields: %+v", header)
		}
	})

	t.Run("result cap is explicit but not an interrupted scan", func(t *testing.T) {
		const hits = "docs/example.md: synthetic matching line"
		out, err := c.formatSearchToolOutput(ctx, nil, query, hits, 20, 20, nil, true, false, false, true,
			kbwire.SearchStopResultLimit, kbwire.SearchCauseResultLimit)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, hits) || strings.Contains(out, partialNote) {
			t.Fatalf("result-cap output changed unexpectedly:\n%s", out)
		}
		header := stopSearchHeader(t, out)
		if header["stop_reason"] != kbwire.SearchStopResultLimit || header["truncated_by_limit"] != true {
			t.Fatalf("header stop fields: %+v", header)
		}
		if _, found := header["partial"]; found {
			t.Fatalf("result cap should keep its existing truncated_by_limit meaning: %+v", header)
		}
	})

	t.Run("unknown reason fails closed without echoing it", func(t *testing.T) {
		const unexpected = "unclassified-internal-stop-text"
		out, err := c.formatSearchToolOutput(ctx, nil, query, "", 0, 0, nil, false, false, false, true, unexpected, unexpected)
		if err != nil {
			t.Fatal(err)
		}
		header := stopSearchHeader(t, out)
		if header["stop_reason"] != kbwire.SearchStopIncomplete || header["stop_cause"] != kbwire.SearchCauseUnknown {
			t.Fatalf("unknown stop was not normalized: %+v", header)
		}
		if strings.Contains(out, unexpected) {
			t.Fatalf("adapter echoed an unclassified reason:\n%s", out)
		}
	})
}

func TestScopedSearchEmptyIsIndistinguishableFromCompletedEmpty(t *testing.T) {
	h := newHost(t)
	secretPath := filepath.Join(h.e.Store.Dir, "docs", "secret-existence-id.md")
	if err := os.MkdirAll(filepath.Dir(secretPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretPath, []byte("CANARY_SCOPE_SECRET in a document outside the scope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := WithScope(context.Background(), NewScope([]string{"allowed-project"}, nil, nil))
	out, err := New(h).Tool(ctx, "kb_search", json.RawMessage(`{"query":"CANARY_SCOPE_SECRET"}`))
	if err != nil {
		t.Fatal(err)
	}
	header := stopSearchHeader(t, out)
	if header["stop_reason"] != kbwire.SearchStopComplete || header["stop_cause"] != kbwire.SearchCauseNone {
		t.Fatalf("scoped empty must look like an ordinary completed empty: %+v", header)
	}
	if _, found := header["partial"]; found {
		t.Fatalf("scoped empty exposed a skipped/incomplete state: %+v", header)
	}
	for _, private := range []string{"secret-existence-id", "CANARY_SCOPE_SECRET in a document", "index_excluded"} {
		if strings.Contains(out, private) {
			t.Fatalf("scoped empty leaked %q:\n%s", private, out)
		}
	}
}
