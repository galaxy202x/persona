package main

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestNormalizeDocKeyFeishuAndCommonDocs(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"https://team.feishu.cn/docx/doxcnValid888", "feishu:docx/doxcnValid888"},
		{"https://team.feishu.cn/docs/doccnAbc123?from=share#x", "feishu:docs/doccnAbc123"},
		{"https://team.larksuite.com/wiki/wikcnXyz789", "feishu:wiki/wikcnXyz789"},
		{"https://open.feishu.cn/open-apis/docx/v1/documents/DOCTOKEN123/blocks", "feishu:docx/DOCTOKEN123"},
		{"https://open.feishu.cn/open-apis/doc/v2/DOCTOKEN456/batch_update", "feishu:docs/DOCTOKEN456"},
		{"feishu:docx/doxcnCanonical", "feishu:docx/doxcnCanonical"},
		{"https://team.notion.so/Proposal-abc", "url:team.notion.so/Proposal-abc"},
		{"https://docs.example.org/specs/99", "url:docs.example.org/specs/99"},
		{"  ", ""},
		{"not-a-url", ""},
		// Reserved segments fall through to a generic url: key (normalization
		// succeeds), but ExtractDocRefKeys/isLikelyDocURL reject them as docs.
		{"https://team.feishu.cn/wiki/settings", "url:team.feishu.cn/wiki/settings"},
		{"https://team.feishu.cn/docs/new", "url:team.feishu.cn/docs/new"},
		{"https://fake-notion.so.evil.com/page/abc", "url:fake-notion.so.evil.com/page/abc"},
	}
	for _, tc := range cases {
		if got := NormalizeDocKey(tc.raw); got != tc.want {
			t.Errorf("NormalizeDocKey(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestExtractDocRefKeysSkipsPollutionAndDedupes(t *testing.T) {
	nonDoc := "Links: https://team.feishu.cn/wiki/settings https://team.feishu.cn/wiki/spaces " +
		"https://team.feishu.cn/docs/new https://team.feishu.cn/drive/folder/docs/abc123 " +
		"https://open.feishu.cn/open-apis/docx/v1/documents/blocks/convert " +
		"https://fake-notion.so.evil.com/page/abc https://evil-docs.google.com.attacker.test/edit"
	if keys := ExtractDocRefKeys(nonDoc); len(keys) != 0 {
		t.Fatalf("non-doc/spoofed URLs extracted keys %v, want empty", keys)
	}

	valid := "See https://team.feishu.cn/docx/doxcnValid888 and https://team.notion.so/Proposal-abc " +
		"again https://team.feishu.cn/docx/doxcnValid888"
	keys := ExtractDocRefKeys(valid)
	if len(keys) != 2 || keys[0] != "feishu:docx/doxcnValid888" || keys[1] != "url:team.notion.so/Proposal-abc" {
		t.Fatalf("valid doc URL extraction = %v", keys)
	}
}

func TestHashDocKey32MatchesCore(t *testing.T) {
	// Pinned to Core's HashDocKey32("feishu:docx/DOCTOKEN123") so a Core-produced
	// observe hash and the extension's text-extracted key collide.
	const want = "ae8a3fe21a5a1d24d41538bd30e33b14"
	if got := HashDocKey32("https://open.feishu.cn/open-apis/docx/v1/documents/DOCTOKEN123/blocks"); got != want {
		t.Fatalf("hash = %s, want %s", got, want)
	}
	if HashDocKey32("not-a-doc") != "" {
		t.Fatal("unnormalizable key must hash to empty")
	}
}

func TestWriteLedgerCountsTimestampsAndAnonymousKeys(t *testing.T) {
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	l := newWriteLedger(func() time.Time { return base })

	url := "https://team.feishu.cn/docx/doxcnOrderRace1"
	key1 := l.Record(url, base)
	if key1 == "" || len(key1) != 32 {
		t.Fatalf("anonymous key = %q, want 32 hex chars", key1)
	}
	if key1 == "doxcnOrderRace1" {
		t.Fatal("ledger key must not be the raw token")
	}
	l.Record(url, base.Add(time.Hour))
	// A Core-style 32-hex ref for the same document must collide.
	coreHash := HashDocKey32("feishu:docx/doxcnOrderRace1")
	l.Record(coreHash, base.Add(2*time.Hour))

	if l.Total() != 3 {
		t.Fatalf("total = %d, want 3", l.Total())
	}
	at, count, ok := l.Lookup(url)
	if !ok || count != 3 || !at.Equal(base.Add(2*time.Hour)) {
		t.Fatalf("lookup = %v/%d/%v, want count 3 at +2h", at, count, ok)
	}
	if l.Len() != 1 {
		t.Fatalf("distinct keys = %d, want 1 (normalization collision)", l.Len())
	}
	if _, _, ok := l.Lookup(""); ok {
		t.Fatal("empty ref must not look up")
	}
}

func TestWriteLedgerBoundsDistinctKeys(t *testing.T) {
	l := newWriteLedger(time.Now)
	l.maxCap = 128
	for i := 0; i < 200; i++ {
		l.Record("https://team.feishu.cn/docx/TOKEN"+itoa(i), time.Now())
	}
	if l.Len() > 128 {
		t.Fatalf("keys = %d, bound 128", l.Len())
	}
	if l.Total() != 200 {
		t.Fatalf("total = %d, want every event counted", l.Total())
	}
}

func TestWriteLedgerConcurrent(t *testing.T) {
	l := newWriteLedger(time.Now)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.Record("https://team.feishu.cn/docx/shared", time.Now())
		}()
	}
	wg.Wait()
	if l.Total() != 32 {
		t.Fatalf("total = %d, want 32", l.Total())
	}
	if _, count, ok := l.Lookup("feishu:docx/shared"); !ok || count != 32 {
		t.Fatalf("shared count = %d ok=%v", count, ok)
	}
}

func TestLookupNormalizedHitsCanonicalUrlAndFeishuKeys(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	old := now.Add(-10 * 24 * time.Hour)

	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"notion", "https://team.notion.so/Proposal-abc", "url:team.notion.so/Proposal-abc"},
		{"google_docs", "https://docs.google.com/document/d/1234567890abcdef/edit", "url:docs.google.com/document/d/1234567890abcdef/edit"},
		{"generic_docs_path", "https://docs.example.org/docs/44332211", "url:docs.example.org/docs/44332211"},
		{"feishu_docx", "https://team.feishu.cn/docx/doxcnLookupNorm01", "feishu:docx/doxcnLookupNorm01"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			norm := NormalizeDocKey(tc.raw)
			if norm != tc.want {
				t.Fatalf("NormalizeDocKey(%q) = %q, want %q", tc.raw, norm, tc.want)
			}

			// The double-normalization trap: HashDocKey32 on an already canonical
			// url: key returns "" because NormalizeDocKey rejects the url: scheme.
			if len(tc.want) > 4 && tc.want[:4] == "url:" && HashDocKey32(norm) != "" {
				t.Fatalf("HashDocKey32 must stay the raw-input helper and reject a canonical url: key")
			}

			// Write from the raw URL (the Observe path), look up by the extracted
			// canonical key (the stale-reference path): must collide.
			l := newWriteLedger(func() time.Time { return now })
			l.Record(tc.raw, old)
			at, count, ok := l.LookupNormalized(norm)
			if !ok {
				t.Fatalf("LookupNormalized(%q) missed a record written from %q", norm, tc.raw)
			}
			if count != 1 || !at.Equal(old) {
				t.Fatalf("LookupNormalized = at %v count %d, want %v/1", at, count, old)
			}

			// Bidirectional: recording the canonical key itself must hit the same
			// canonical-key lookup for both feishu: and url: prefixes.
			l2 := newWriteLedger(func() time.Time { return now })
			l2.Record(norm, old)
			if _, _, ok := l2.LookupNormalized(norm); !ok {
				t.Fatalf("Record(%q) then LookupNormalized(%q) did not hit", norm, norm)
			}
		})
	}
}

func TestLookupNormalizedEmptyKey(t *testing.T) {
	l := newWriteLedger(time.Now)
	if _, _, ok := l.LookupNormalized(""); ok {
		t.Fatal("empty normalized key must not resolve")
	}
}

func TestNormalizeDocKeyPercentEncodedDelimitersMatchCoreHash(t *testing.T) {
	cases := []struct {
		raw      string
		wantNorm string
		wantHash string
	}{
		{
			raw:      "https://docs.example.org/proposals/spec%3Fdraft",
			wantNorm: "url:docs.example.org/proposals/spec%3Fdraft",
			wantHash: hash32("url:docs.example.org/proposals/spec%3Fdraft"),
		},
		{
			raw:      "https://docs.example.org/proposals/spec%23v2",
			wantNorm: "url:docs.example.org/proposals/spec%23v2",
			wantHash: hash32("url:docs.example.org/proposals/spec%23v2"),
		},
		{
			raw:      "https://docs.example.org/proposals/spec%0Adraft",
			wantNorm: "url:docs.example.org/proposals/spec%0Adraft",
			wantHash: hash32("url:docs.example.org/proposals/spec%0Adraft"),
		},
		{
			raw:      "https://docs.example.org/proposals/spec%253Fdraft",
			wantNorm: "url:docs.example.org/proposals/spec%253Fdraft",
			wantHash: hash32("url:docs.example.org/proposals/spec%253Fdraft"),
		},
		{
			raw:      "https://docs.example.org/proposals/spec%20/",
			wantNorm: "url:docs.example.org/proposals/spec",
			wantHash: hash32("url:docs.example.org/proposals/spec"),
		},
	}

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	old := now.Add(-10 * 24 * time.Hour)

	for _, tc := range cases {
		if got := NormalizeDocKey(tc.raw); got != tc.wantNorm {
			t.Fatalf("NormalizeDocKey(%q) = %q, want %q", tc.raw, got, tc.wantNorm)
		}
		if got := HashDocKey32(tc.raw); got != tc.wantHash {
			t.Fatalf("HashDocKey32(%q) = %q, want %q", tc.raw, got, tc.wantHash)
		}

		// Simulate Core sending the 32-hex hash in outbound.observe, then
		// Prepare reading the raw URL from document text.
		h := newBriefHandler()
		h.now = func() time.Time { return now }
		if err := h.Observe(context.Background(), wire.OutboundObserveParams{
			Surface:   surfaceDocument,
			Kind:      kindDocWrite,
			DocRef:    tc.wantHash,
			Timestamp: old,
		}); err != nil {
			t.Fatalf("Observe(%q): %v", tc.raw, err)
		}
		res, err := h.Prepare(context.Background(), wire.OutboundPrepareParams{
			Surface: surfaceDocument,
			Purpose: "review",
			Ask:     "Review",
			Text:    "New proposal referencing " + tc.raw + " for context.",
		})
		if err != nil {
			t.Fatalf("Prepare(%q): %v", tc.raw, err)
		}
		foundStale := false
		for _, a := range res.Annotations {
			if a.Code == "brief.referenced_doc_stale" {
				foundStale = true
			}
		}
		if !foundStale {
			t.Fatalf("Core-hashed observe for %q missed stale lookup in Prepare: annotations=%+v", tc.raw, res.Annotations)
		}
	}

	// Encoded delimiter %3F must never collide with literal percent %253F.
	if HashDocKey32("https://docs.example.org/proposals/spec%3Fdraft") ==
		HashDocKey32("https://docs.example.org/proposals/spec%253Fdraft") {
		t.Fatal("percent-encoded ? collided with a literal percent sign")
	}
}

func TestExtractDocRefKeysUnicodeSpaceTerminators(t *testing.T) {
	text := "参考\u3000https://docs.example.org/docs/cjkSpace01\u3000和\u00a0https://docs.example.org/proposals/nbsp02\u00a0的背景"
	got := ExtractDocRefKeys(text)
	want := []string{
		"url:docs.example.org/docs/cjkSpace01",
		"url:docs.example.org/proposals/nbsp02",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ExtractDocRefKeys = %v, want %v", got, want)
	}
}

func TestWriteLedgerZeroValueAndBoundedCompaction(t *testing.T) {
	// Zero-value writeLedger must not panic on Record or Lookup.
	var zero writeLedger
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	key := zero.Record("https://docs.example.org/docs/zeroVal1", now)
	if key == "" || zero.Len() != 1 || zero.Total() != 1 {
		t.Fatalf("zero-value record failed: key=%q len=%d total=%d", key, zero.Len(), zero.Total())
	}

	// Compaction must keep FIFO backing-array capacity bounded across thousands of evictions.
	l := newWriteLedger(func() time.Time { return now })
	l.maxCap = 64
	for i := 0; i < 5000; i++ {
		l.Record("https://docs.example.org/docs/TOKEN"+itoa(i), now.Add(time.Duration(i)*time.Second))
	}
	if l.Len() != 64 || l.Total() != 5000 {
		t.Fatalf("len=%d total=%d, want 64/5000", l.Len(), l.Total())
	}
	if cap(l.order) > 256 {
		t.Fatalf("FIFO order slice capacity leaked to %d (maxCap=64)", cap(l.order))
	}
	// Exactly the newest 64 entries [4936..4999] must remain present.
	if _, _, ok := l.Lookup("https://docs.example.org/docs/TOKEN4935"); ok {
		t.Fatal("evicted entry TOKEN4935 unexpectedly present")
	}
	if _, count, ok := l.Lookup("https://docs.example.org/docs/TOKEN4936"); !ok || count != 1 {
		t.Fatalf("oldest retained entry TOKEN4936 missing: ok=%v count=%d", ok, count)
	}

	// Lowering maxCap dynamically must evict excess entries down to the new cap.
	l.maxCap = 8
	l.Record("https://docs.example.org/docs/TOKEN5000", now.Add(5000*time.Second))
	if l.Len() != 8 {
		t.Fatalf("after lowering maxCap to 8, len = %d, want 8", l.Len())
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	n := len(b)
	for i > 0 {
		n--
		b[n] = byte('0' + i%10)
		i /= 10
	}
	return string(b[n:])
}
