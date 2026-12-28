package syncread

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
	"pgregory.net/rapid"
)

func TestPendingLinkedFileAndMetadataDocsRetryAfterTransientBatchMetaError(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	s := newTestSyncer(t, clk)
	b := binding(f, "primary~a1", wire.TierFull)
	idx := newMemIndex()

	var msgsServed atomic.Bool
	var metaDown atomic.Bool
	metaDown.Store(true)

	f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{map[string]any{"chat_id": "oc_1"}}})
	f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, _ *http.Request) {
		if msgsServed.Swap(true) {
			syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			return
		}
		syncreadtest.WriteData(w, map[string]any{"items": []any{
			textMsg("om_1", "oc_1", "ou_peer",
				"1. https://my.feishu.cn/file/boxMeta503file01\n"+
					"2. https://my.feishu.cn/slides/sldMeta503deck01\n"+
					"3. https://my.feishu.cn/docx/doxMeta503pass01xxxxxxxxxxx",
				syncreadtest.Now.Add(-5*time.Minute)),
		}})
	})
	emptySearch(f)
	syncreadtest.EmptyDocs(f)

	f.Handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, _ *http.Request) {
		if metaDown.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":1,"msg":"service unavailable"}`))
			return
		}
		syncreadtest.WriteData(w, map[string]any{"metas": []any{
			map[string]any{
				"doc_token":          "boxMeta503file01",
				"doc_type":           "file",
				"title":              "release-notes.md",
				"latest_modify_time": syncreadtest.Secs(syncreadtest.Now),
				"url":                "https://my.feishu.cn/file/boxMeta503file01",
			},
			map[string]any{
				"doc_token":          "sldMeta503deck01",
				"doc_type":           "slides",
				"title":              "Q4 Launch Deck",
				"latest_modify_time": syncreadtest.Secs(syncreadtest.Now),
				"url":                "https://my.feishu.cn/slides/sldMeta503deck01",
			},
		}})
	})
	f.Handle("/open-apis/drive/v1/files/boxMeta503file01/download", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("# Release Notes\nAll services healthy."))
	})
	f.Data("/open-apis/docx/v1/documents/doxMeta503pass01xxxxxxxxxxx", map[string]any{
		"document": map[string]any{"revision_id": 2, "title": "Direct Docx"},
	})
	f.Data("/open-apis/docx/v1/documents/doxMeta503pass01xxxxxxxxxxx/blocks", map[string]any{"items": []any{
		map[string]any{"block_id": "doxMeta503pass01xxxxxxxxxxx", "block_type": 1, "children": []string{"p1"}},
		map[string]any{"block_id": "p1", "parent_id": "doxMeta503pass01xxxxxxxxxxx", "block_type": 2, "text": map[string]any{"elements": []any{
			map[string]any{"text_run": map[string]any{"content": "docx body ok"}},
		}}},
	}})

	// Run 1: batch_query returns transient 503.
	// - docx has its own metadata endpoint and should still succeed in Run 1.
	// - file and slides cannot be classified/recorded without Drive metadata, so they must stay queued
	//   as failed (retryable) rather than being misclassified as non-text or dropped as empty stubs.
	res1, err := s.Run(t.Context(), b, staticToken("tok"), nil, idx)
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := docByKey(res1.Docs, wire.KeyDoc+"doxMeta503pass01xxxxxxxxxxx"); !ok || d.Body != "docx body ok" {
		t.Fatalf("run 1 docx = %+v, want docx body ok", d)
	}
	if d, ok := docByKey(res1.Docs, wire.KeyDoc+"boxMeta503file01"); ok {
		t.Fatalf("run 1 prematurely emitted file doc during transient batch_query 503: %+v", d)
	}
	if d, ok := docByKey(res1.Docs, wire.KeyDoc+"sldMeta503deck01"); ok {
		t.Fatalf("run 1 prematurely emitted slides stub during transient batch_query 503: %+v", d)
	}
	q1 := parsePendingLinksState(res1.Cursors[wire.PendingLinksCursor])
	byTok1 := map[string]pendingLink{}
	for _, it := range q1.Items {
		byTok1[it.Token] = it
	}
	for _, tok := range []string{"boxMeta503file01", "sldMeta503deck01"} {
		it, ok := byTok1[tok]
		if !ok || it.Status != linkStatusFailed {
			t.Fatalf("run 1 queue[%s] = %+v (present=%v), want status=%s", tok, it, ok, linkStatusFailed)
		}
	}

	// Run 2: after transient retry wait elapses and batch_query recovers, both links retry and succeed.
	clk.Advance(transientLinkRetryWait + time.Minute)
	metaDown.Store(false)
	bIM := b
	bIM.Mode = wire.ModeIM

	res2, err := s.Run(t.Context(), bIM, staticToken("tok"), res1.Cursors, idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Errors) != 0 {
		t.Fatalf("run 2 errors = %+v", res2.Errors)
	}
	fileDoc, ok := docByKey(res2.Docs, wire.KeyDoc+"boxMeta503file01")
	if !ok || fileDoc.Title != "release-notes.md" || !strings.Contains(fileDoc.Body, "All services healthy.") || fileDoc.Note != "" {
		t.Fatalf("run 2 recovered file doc = %+v", fileDoc)
	}
	slideDoc, ok := docByKey(res2.Docs, wire.KeyDoc+"sldMeta503deck01")
	if !ok || slideDoc.Title != "Q4 Launch Deck" {
		t.Fatalf("run 2 recovered slides doc = %+v", slideDoc)
	}
	if res2.Cursors[wire.PendingLinksCursor] != "{}" {
		t.Fatalf("run 2 links_queue = %q, want cleared \"{}\"", res2.Cursors[wire.PendingLinksCursor])
	}
}

func TestRapidNeedsMetaBeforeReadAndTransientMetaRecovery(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		objType := rapid.SampledFrom([]string{"file", "slides", "mindnote", "doc", "docx", "sheet", "bitable"}).Draw(rt, "objType")
		hasTitle := rapid.Bool().Draw(rt, "hasTitle")
		title := ""
		if hasTitle {
			title = rapid.SampledFrom([]string{"notes.md", "archive.zip", "Quarterly Plan"}).Draw(rt, "title")
		}
		got := needsMetaBeforeRead(objType, title)
		want := !hasTitle && objType != "docx" && objType != "sheet" && objType != "bitable"
		if got != want {
			rt.Fatalf("needsMetaBeforeRead(%q, %q) = %v, want %v", objType, title, got, want)
		}

		// Verify end-to-end that any type requiring metadata with an empty title is preserved in links_queue
		// on a transient 503 batch_query response and never permanently dropped as a non-text or blank stub.
		if !want {
			return
		}
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierFull)
		b.Mode = wire.ModeIM
		idx := newMemIndex()

		pathSeg := objType
		if objType == "mindnote" {
			pathSeg = "mindnotes"
		}
		tok := "boxRapidMeta00001"
		linkURL := "https://my.feishu.cn/" + pathSeg + "/" + tok
		seeded, added := s.MergePendingLinks("", []wire.PendingLinkCandidate{
			{Token: tok, ObjType: wire.LinkObjType(objType), URL: linkURL, MessageAt: syncreadtest.Now},
		})
		if added != 1 {
			rt.Fatalf("MergePendingLinks added = %d, want 1", added)
		}
		f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{}})
		emptySearch(f)
		f.Handle("/open-apis/drive/v1/metas/batch_query", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"code":1,"msg":"bad gateway"}`))
		})

		res, err := s.Run(t.Context(), b, staticToken("tok"), map[string]string{
			wire.PendingLinksCursor: seeded,
		}, idx)
		if err != nil {
			rt.Fatalf("Run error: %v", err)
		}
		if d, ok := docByKey(res.Docs, wire.KeyDoc+tok); ok {
			rt.Fatalf("type %s prematurely emitted doc on transient 502: %+v", objType, d)
		}
		q := parsePendingLinksState(res.Cursors[wire.PendingLinksCursor])
		if len(q.Items) != 1 || q.Items[0].Token != tok || q.Items[0].Status != linkStatusFailed {
			rt.Fatalf("type %s queue after 502 = %+v, want 1 failed retryable item", objType, q.Items)
		}
	})
}
