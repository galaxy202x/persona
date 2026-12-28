package kbtools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
)

type toolHit struct {
	Path, Kind, ID, Snippet, Layer string
	Start                          int `json:"start_line"`
	End                            int `json:"end_line"`
}

func readToolHits(t *testing.T, out string) []toolHit {
	t.Helper()
	var result struct {
		Hits  []toolHit
		Total *int `json:"total_candidates"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.Hits == nil || result.Total == nil || *result.Total != len(result.Hits) {
		t.Fatalf("invalid coverage %v: %s", err, out)
	}
	return result.Hits
}

func TestKBStructuredLineEvidence(t *testing.T) {
	h := newHost(t)
	for id, body := range map[string]string{"one": "head\n\n中文片段 needle-id\nneedle-id again", "two": "needle-id 中文片段"} { // i18n-ignore
		if err := h.e.Store.PutProject(&kb.Project{Slug: id, Name: id, Status: "active"}); err != nil {
			t.Fatal(err)
		}
		if err := h.e.Store.PutSummary(kb.KindProject, id, body); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		q     string
		count int
	}{{"needle-id", 3}, {"中文片段", 2}} { // i18n-ignore
		hits := readToolHits(t, h.tool(t, t.Context(), "kb_search", `{"kind":"projects","format":"structured","query":"`+tc.q+`"}`))
		if len(hits) != tc.count {
			t.Fatalf("hits: %+v", hits)
		}
		want := map[string]map[int]string{"one": {3: "中文片段 needle-id", 4: "needle-id again"}, "two": {1: "needle-id 中文片段"}} // i18n-ignore
		for _, x := range hits {
			if x.Kind != "projects" || x.Path != "projects/"+x.ID+"/summary.md" || x.Start != x.End || x.Snippet != want[x.ID][x.Start] || !strings.Contains(x.Snippet, tc.q) || x.Layer != "derived" {
				t.Fatalf("bad citation %+v", x)
			}
			delete(want[x.ID], x.Start)
		}
	}
	legacy := h.tool(t, t.Context(), "kb_search", `{"query":"needle-id","kind":"projects"}`)
	if got := h.tool(t, t.Context(), "kb_search", `{"query":"needle-id","kind":"projects","format":"text","since":"","until":null,"source":"","status":"","tag":"","body_state":[]}`); got != legacy || !strings.Contains(got, "projects/one/summary.md: needle-id again") {
		t.Fatalf("legacy output changed: %s", got)
	}
}

func TestKBStructuredProximityAndStatus(t *testing.T) {
	h := newHost(t)
	for id, status := range map[string]string{"one": "paused", "two": "active"} {
		if err := h.e.Store.PutProject(&kb.Project{Slug: id, Name: id, Status: status}); err != nil {
			t.Fatal(err)
		}
		if err := h.e.Store.PutSummary(kb.KindProject, id, "head\nalpha-key\n\n中文 beta-key"); err != nil {
			t.Fatal(err)
		} // i18n-ignore
	}
	ctx := WithScope(t.Context(), NewScope([]string{"one", "two"}, nil, nil))
	hits := readToolHits(t, h.tool(t, ctx, "kb_search", `{"kind":"projects","query":"alpha-key beta-key","format":"structured","status":"paused"}`))
	if len(hits) != 1 || hits[0].ID != "one" || hits[0].Start != 2 || hits[0].End != 4 || hits[0].Snippet != "alpha-key | 中文 beta-key" {
		t.Fatalf("window: %+v", hits)
	} // i18n-ignore
	if got := h.tool(t, ctx, "kb_list", `{"kind":"projects","status":"paused"}`); !strings.Contains(got, "- one ") || strings.Contains(got, "- two ") {
		t.Fatal(got)
	}
}

func TestKBEntryFilters(t *testing.T) {
	h := newHost(t)
	start := time.Date(2026, 1, 1, 16, 0, 0, 0, time.UTC)
	for id, offset := range map[string]time.Duration{"first": 0, "before": -1, "end": time.Hour, "other": 1, "untagged": 2, "undated": 3} {
		item := kb.Item{Kind: kb.KindDoc, ID: id, Title: id, Content: "needle-id", At: start.Add(offset), Source: "feed", BodyState: "complete"}
		item.Tags = []string{"blue"}
		switch id {
		case "other":
			item.Source = "other"
		case "untagged":
			item.Tags = nil
		case "undated":
			item.At = time.Time{}
		}
		if err := h.e.Store.PutItem(&item); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"kb_search", "kb_list"} {
		args := `{"kind":"docs","query":"needle-id","format":"structured","since":"2026-01-02T00:00:00+08:00","until":"2026-01-01T17:00:00Z","tag":"blue","source":"feed","body_state":["complete"],"limit":1}`
		out := h.tool(t, t.Context(), tool, args)
		if tool == "kb_search" {
			if hits := readToolHits(t, out); len(hits) != 1 || hits[0].Path != "docs/first.json" {
				t.Fatal(out)
			}
		} else if !strings.HasPrefix(out, "- first ") {
			t.Fatal(out)
		}
		for _, bad := range []string{`"since":"7d"`, `"since":"2026-01-02T00:00:00+08:60"`, `"until":"2026-01-02T00:00:00+24:00"`, `"until":"2026-01-01T00:00:00"`, `"source":1`, `"status":"wrong"`, `"body_state":["unknown"]`, `"since":"2026-01-02T00:00:00+08:00","until":"2026-01-01T16:00:00Z"`, `"since":"2026-01-02T00:00:00Z","until":"2026-01-01T17:00:00Z"`} {
			if _, err := New(h).Tool(t.Context(), tool, json.RawMessage(`{"kind":"docs","query":"needle-id",`+bad+`}`)); err == nil {
				t.Fatalf("%s accepted %s", tool, bad)
			}
		}
		for _, filter := range []string{`"body_state":["pending_sync"]`, `"tag":"red"`, `"source":"absent"`, `"until":"2025-01-01T00:00:00Z"`} {
			got := h.tool(t, t.Context(), tool, `{"kind":"docs","query":"needle-id","format":"structured",`+filter+`}`)
			if tool == "kb_search" && len(readToolHits(t, got)) != 0 || strings.HasPrefix(got, "- ") {
				t.Fatal(got)
			}
		}
	}
}

func TestKBStructuredScopeAndValidation(t *testing.T) {
	h := newHost(t)
	if err := h.e.Store.PutProject(&kb.Project{Slug: "hidden", Name: "hidden", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := h.e.Store.PutSummary(kb.KindProject, "hidden", "private-marker"); err != nil {
		t.Fatal(err)
	}
	ctx := WithScope(t.Context(), NewScope([]string{"visible"}, nil, nil))
	for _, kind := range []string{"projects", "chats"} {
		got := h.tool(t, ctx, "kb_search", `{"query":"private-marker","format":"structured","status":"active","kind":"`+kind+`"}`)
		if len(readToolHits(t, got)) != 0 || strings.Contains(got, "hidden") {
			t.Fatal(got)
		}
	}
	if _, err := New(h).Tool(t.Context(), "kb_search", json.RawMessage(`{"query":"private-marker","format":"html"}`)); err == nil {
		t.Fatal("accepted invalid format")
	}
}
