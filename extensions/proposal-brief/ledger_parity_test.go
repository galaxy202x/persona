package main

import (
	"slices"
	"sync"
	"testing"
	"time"
)

func TestNormalizeDocKeyReservedActionSegmentsMatchCore(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"https://open.feishu.cn/docx/comments", "url:open.feishu.cn/docx/comments"},
		{"https://open.feishu.cn/docx/comment", "url:open.feishu.cn/docx/comment"},
		{"https://open.feishu.cn/docx/replies", "url:open.feishu.cn/docx/replies"},
		{"https://open.feishu.cn/docx/reply", "url:open.feishu.cn/docx/reply"},
		{"https://open.feishu.cn/docx/resolve", "url:open.feishu.cn/docx/resolve"},
		{"https://open.feishu.cn/docx/share", "url:open.feishu.cn/docx/share"},
		{"https://open.feishu.cn/docx/password", "url:open.feishu.cn/docx/password"},
		{"https://open.feishu.cn/docx/table", "url:open.feishu.cn/docx/table"},
		{"https://open.feishu.cn/docx/update", "url:open.feishu.cn/docx/update"},
		{"https://open.feishu.cn/docx/export", "url:open.feishu.cn/docx/export"},
		{"https://open.feishu.cn/docx/import", "url:open.feishu.cn/docx/import"},
		{"https://open.feishu.cn/docx/permissions", "url:open.feishu.cn/docx/permissions"},
		{"https://open.feishu.cn/docx/copy", "url:open.feishu.cn/docx/copy"},
		{"https://open.feishu.cn/docx/move", "url:open.feishu.cn/docx/move"},
		{"https://open.feishu.cn/docx/download", "url:open.feishu.cn/docx/download"},
		{"https://open.feishu.cn/docx/_", "url:open.feishu.cn/docx/_"},
		{"https://open.feishu.cn/open-apis/docx/v1/documents/_", "url:open.feishu.cn/open-apis/docx/v1/documents/_"},
		{"https://open.feishu.cn/open-apis/docx/v1/documents/comments/blocks", "url:open.feishu.cn/open-apis/docx/v1/documents/comments/blocks"},
		{"https://open.feishu.cn/open-apis/doc/v2/export", "url:open.feishu.cn/open-apis/doc/v2/export"},
		{"https://open.feishu.cn/open-apis/docx/v1/documents/doxcnNotReserved/blocks", "feishu:docx/doxcnNotReserved"},
	}
	for _, tc := range cases {
		if got := NormalizeDocKey(tc.raw); got != tc.want {
			t.Errorf("NormalizeDocKey(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		wantHash := hash32(tc.want)
		if got := HashDocKey32(tc.raw); got != wantHash {
			t.Errorf("HashDocKey32(%q) = %q, want %q", tc.raw, got, wantHash)
		}
	}
}

func TestExtractDocRefKeysSkipsLarkReservedActionRoutes(t *testing.T) {
	text := "Routes: https://open.feishu.cn/docx/comments " +
		"https://open.feishu.cn/docx/share " +
		"https://open.feishu.cn/wiki/download " +
		"https://open.feishu.cn/open-apis/docx/v1/documents/comments/blocks " +
		"https://open.feishu.cn/open-apis/docx/v1/documents/_ " +
		"https://open.feishu.cn/open-apis/doc/v2/export " +
		"and the real document https://open.feishu.cn/docx/doxcnRealDoc01."
	got := ExtractDocRefKeys(text)
	want := []string{"feishu:docx/doxcnRealDoc01"}
	if !slices.Equal(got, want) {
		t.Fatalf("ExtractDocRefKeys = %v, want %v", got, want)
	}
}

func TestNormalizeDocKeyCanonicalURLKeyMatchesCore(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"url:docs.example.org/docs/abc", "url:docs.example.org/docs/abc"},
		{"url:DOCS.Example.ORG/docs/abc/", "url:docs.example.org/docs/abc"},
		{"url:docs.example.org/docs/abc//", "url:docs.example.org/docs/abc"},
		{"url:docs.example.org/docs/abc ", "url:docs.example.org/docs/abc"},
		{"url:open.feishu.cn/docx/doxcnCanonical", "feishu:docx/doxcnCanonical"},
		{"url:open.feishu.cn/wiki/comments", "url:open.feishu.cn/wiki/comments"},
		{"url:docs.example.org/proposals/spec%3Fdraft", "url:docs.example.org/proposals/spec%3Fdraft"},
		{"url:", ""},
		{"url:docs.example.org", ""},
		{"url:docs.example.org/a?b", ""},
		{"url:docs.example.org/a#b", ""},
		{"url:docs.example.org/a\nb", ""},
		{"url:bad host/docs/a", ""},
		{"url:docs.example.org:8080/docs/a", ""},
	}
	for _, tc := range cases {
		got := NormalizeDocKey(tc.raw)
		if got != tc.want {
			t.Errorf("NormalizeDocKey(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		wantHash := ""
		if tc.want != "" {
			wantHash = hash32(tc.want)
		}
		if gotHash := HashDocKey32(tc.raw); gotHash != wantHash {
			t.Errorf("HashDocKey32(%q) = %q, want %q", tc.raw, gotHash, wantHash)
		}
	}
}

func TestLookupResolvesCanonicalURLKeyVariants(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	old := base.Add(-2 * time.Hour)

	t.Run("recorded raw URL resolves through canonical variants", func(t *testing.T) {
		l := newWriteLedger(func() time.Time { return base })
		l.Record("https://docs.example.org/docs/abc", old)
		for _, ref := range []string{
			"url:docs.example.org/docs/abc",
			"url:DOCS.example.org/docs/abc/",
			"url:docs.example.org/docs/abc//",
		} {
			at, count, ok := l.Lookup(ref)
			if !ok || count != 1 || !at.Equal(old) {
				t.Fatalf("Lookup(%q) = (%v, %d, %v), want (%v, 1, true)", ref, at, count, ok, old)
			}
		}
	})

	t.Run("recorded canonical variant resolves through canonical lookup", func(t *testing.T) {
		l := newWriteLedger(func() time.Time { return base })
		l.Record("url:DOCS.example.org/docs/abc/", old)
		at, count, ok := l.LookupNormalized("url:docs.example.org/docs/abc")
		if !ok || count != 1 || !at.Equal(old) {
			t.Fatalf("LookupNormalized after canonical variant Record = (%v, %d, %v)", at, count, ok)
		}
		if gotKey := l.Record("https://docs.example.org/docs/abc", old); gotKey != hash32("url:docs.example.org/docs/abc") {
			t.Fatalf("Record key = %q, want %q", gotKey, hash32("url:docs.example.org/docs/abc"))
		}
		if _, count, ok := l.Lookup("url:DOCS.example.org/docs/abc/"); !ok || count != 2 {
			t.Fatalf("canonical variant Lookup count=%d ok=%v, want 2/true", count, ok)
		}
	})

	t.Run("lark canonical url variant resolves to feishu key", func(t *testing.T) {
		l := newWriteLedger(func() time.Time { return base })
		l.Record("https://open.feishu.cn/docx/doxcnLookupVariant", old)
		at, count, ok := l.Lookup("url:OPEN.feishu.cn/docx/doxcnLookupVariant/")
		if !ok || count != 1 || !at.Equal(old) {
			t.Fatalf("Lookup canonical lark variant = (%v, %d, %v)", at, count, ok)
		}
	})
}

func TestConcurrentCanonicalURLLedgerAccess(t *testing.T) {
	l := newWriteLedger(time.Now)
	l.maxCap = 64
	refs := []string{
		"https://docs.example.org/docs/concurrent-1",
		"url:DOCS.example.org/docs/concurrent-1/",
		"https://open.feishu.cn/docx/comments",
		"url:OPEN.feishu.cn/docx/comments/",
		"https://open.feishu.cn/docx/doxcnConcurrent2",
		"url:open.feishu.cn/docx/doxcnConcurrent2",
	}
	const workers = 8
	const iters = 40
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				ref := refs[(worker+i)%len(refs)]
				key := l.Record(ref, time.Now())
				if !isLowerHexOfLen(key, docKeyHashHexLen) {
					t.Errorf("Record(%q) returned non-anonymous key %q", ref, key)
					return
				}
				if _, _, ok := l.Lookup(ref); !ok {
					t.Errorf("Lookup(%q) missed immediately after Record", ref)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	if l.Total() != workers*iters {
		t.Fatalf("total = %d, want %d", l.Total(), workers*iters)
	}
	if l.Len() != 3 {
		t.Fatalf("distinct keys = %d, want 3", l.Len())
	}
	for _, ref := range []string{"url:docs.example.org/docs/concurrent-1", "url:open.feishu.cn/docx/comments", "feishu:docx/doxcnConcurrent2"} {
		if _, _, ok := l.LookupNormalized(ref); !ok {
			t.Fatalf("LookupNormalized(%q) missed", ref)
		}
	}
}
