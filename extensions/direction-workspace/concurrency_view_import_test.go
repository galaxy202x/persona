package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestConcurrentInitAndHandlersRaceFree(t *testing.T) {
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	command(t, store(dir1), "create", "w1", `{"title":"Dir One"}`)
	command(t, store(dir2), "create", "w2", `{"title":"Dir Two"}`)

	prog := program()
	makeInit := func(dir, locale string) *ext.Init {
		return &ext.Init{
			InitializeParams: wire.InitializeParams{
				Extension: &wire.ExtensionInfo{DataDir: dir},
				Hub:       wire.HubInfo{Locale: locale},
			},
		}
	}
	if _, err := prog.Init(context.Background(), makeInit(dir1, "en"), nil); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				switch id % 3 {
				case 0:
					if j%2 == 0 {
						_, _ = prog.Init(context.Background(), makeInit(dir1, "zh-Hans"), nil)
					} else {
						_, _ = prog.Init(context.Background(), makeInit(dir2, "en-US"), nil)
					}
				case 1:
					_, _ = prog.UI["workspace"].Render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en"}})
				case 2:
					_, _ = prog.Namespaces[ext.MCPToolsNamespace](
						context.Background(),
						"experimental_project_context",
						json.RawMessage(`{"contribution":"`+projectionTool+`"}`),
					)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestNilInitRenderAndProjectContextSafety(t *testing.T) {
	prog := program()
	if _, err := prog.Init(context.Background(), nil, nil); err == nil {
		t.Fatal("Init(nil) succeeded, want error")
	}

	dir := t.TempDir()
	if _, err := prog.Init(context.Background(), &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{DataDir: dir},
			Hub:       wire.HubInfo{Locale: "EN-US"},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}

	// Render with nil *ext.UIRequest must not panic and must satisfy wire.CheckView.
	v, err := prog.UI["workspace"].Render(context.Background(), nil)
	if err != nil {
		t.Fatalf("render(nil) error: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("render(nil) view failed CheckView: %v", err)
	}

	// Fresh installation without directions/ directory must return empty list, not error.
	res, err := prog.Namespaces[ext.MCPToolsNamespace](
		nil,
		"experimental_project_context",
		json.RawMessage(`{"contribution":"`+projectionTool+`"}`),
	)
	if err != nil {
		t.Fatalf("projectContext on fresh store failed: %v", err)
	}
	rows, ok := res.([]publication)
	if !ok || len(rows) != 0 {
		t.Fatalf("projectContext on fresh store = %#v, want empty []publication", res)
	}
}

func TestRenderBoundsLongTitleAndManyWorkspaces(t *testing.T) {
	s := store(t.TempDir())
	longTitle := strings.Repeat("方向标题", 700) // 2800 runes > wire.StringMost (2000)
	command(t, s, "create", "w-000", fmt.Sprintf(`{"title":%q}`, longTitle))
	command(t, s, "current", "w-000", `{"text":"Active brief"}`)
	command(t, s, "decision", "w-000", `{"id":"d1","text":"Keep it bounded","status":"confirmed","reason":"UI limits"}`)
	command(t, s, "artifact", "w-000", `{"id":"a1","summary":"Spec","source":"doc","status":"ready","date":"2026-01-02"}`)

	// Create 90 workspaces (up to 360 items if unbounded > wire.ItemsMost=300).
	for i := 1; i < 90; i++ {
		id := fmt.Sprintf("w-%03d", i)
		command(t, s, "create", id, fmt.Sprintf(`{"title":"Direction %d"}`, i))
		command(t, s, "current", id, `{"text":"Brief"}`)
		command(t, s, "decision", id, `{"id":"d1","text":"Decided","status":"confirmed","reason":"Reason"}`)
		command(t, s, "artifact", id, `{"id":"a1","summary":"Artifact","source":"src","status":"ready","date":"2026-01-02"}`)
	}

	a := &app{store: s, locale: "en"}
	v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "ZH-Hans"}})
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("render produced view violating wire.CheckView: %v", err)
	}
	if v.Title != wordsFor("zh-Hans").title {
		t.Fatalf("mixed-case zh locale got title %q, want %q", v.Title, wordsFor("zh-Hans").title)
	}
}

func TestMappingRejectsExcessiveNestingDepth(t *testing.T) {
	const depth = 40
	var b strings.Builder
	for i := 0; i < depth; i++ {
		b.WriteString(`{"projects":`)
	}
	b.WriteString(`{"walk":"park"}`)
	for i := 0; i < depth; i++ {
		b.WriteByte('}')
	}
	if _, err := mapping([]byte(b.String()), []string{"walk"}, nil); err == nil {
		t.Fatalf("mapping accepted %d levels of nesting, want error", depth)
	}
}

func TestRapidRenderAlwaysSatisfiesCheckView(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := store(t.TempDir())
		count := rapid.SampledFrom([]int{0, 1, 5, 76, 85}).Draw(rt, "workspaces")
		titleRunes := rapid.IntRange(1, 2400).Draw(rt, "titleRunes")
		locale := rapid.SampledFrom([]string{"", "zh", "ZH-HANS", "ja-JP", "JA", "en-US"}).Draw(rt, "locale")

		longTitle := strings.Repeat("T", titleRunes)
		for i := 0; i < count; i++ {
			id := fmt.Sprintf("ws-%03d", i)
			title := fmt.Sprintf("Dir %d", i)
			if i == 0 {
				title = longTitle
			}
			w := workspace{
				ID:      id,
				Title:   title,
				Current: strings.Repeat("C", 700),
				Decisions: []decision{{
					ID: "d1", Text: "Dec", Status: "confirmed", Reason: "Why",
				}},
				Index: []artifact{{
					ID: "a1", Summary: "Art", Source: "src", Status: "ready", Date: "2026-01-02",
				}},
			}
			dir := filepath.Join(string(s), "directions", id)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				rt.Fatal(err)
			}
			raw, err := json.Marshal(w)
			if err != nil {
				rt.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "workspace.json"), raw, 0o600); err != nil {
				rt.Fatal(err)
			}
		}

		a := &app{store: s, locale: locale}
		v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale}})
		if err != nil {
			rt.Fatalf("render failed: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			rt.Fatalf("CheckView failed for count=%d titleRunes=%d: %v", count, titleRunes, err)
		}
	})
}

func TestRapidMappingDepthLimitProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		depth := rapid.IntRange(0, 32).Draw(rt, "depth")
		group := rapid.SampledFrom([]string{"directions", "projects", "workspaces"}).Draw(rt, "group")
		var b strings.Builder
		for i := 0; i < depth; i++ {
			b.WriteString(`{"` + group + `":`)
		}
		b.WriteString(`{"walk":"park"}`)
		for i := 0; i < depth; i++ {
			b.WriteByte('}')
		}
		got, err := mapping([]byte(b.String()), []string{"walk"}, nil)
		if depth > 16 {
			if err == nil {
				rt.Fatalf("depth %d > 16 unexpectedly succeeded: %+v", depth, got)
			}
			return
		}
		if err != nil || got.Project != "park" {
			rt.Fatalf("depth %d <= 16 failed: got=%+v err=%v", depth, got, err)
		}
	})
}
