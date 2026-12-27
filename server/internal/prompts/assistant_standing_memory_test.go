package prompts

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestRenderLeaderKBMemory(t *testing.T) {
	if got := RenderLeaderKBMemory(LeaderProjectMemory{Language: "English", Project: "Persona"}); got != "" {
		t.Fatalf("empty entries must return empty string, got %q", got)
	}
	for _, tc := range []struct {
		lang string
		want string
	}{
		{"", "本方向项目的决策、踩坑与经验（Persona）"},
		{"English", "Direction project decisions, pitfalls & lessons (Persona):"},
		{"日本語", "この方向のプロジェクト記録・教訓（Persona）"},
	} {
		got := RenderLeaderKBMemory(LeaderProjectMemory{
			Language: tc.lang,
			Project:  "Persona",
			Entries:  []MemoryEntry{{Text: "[decision|accepted] Use strict mode"}},
		})
		if !strings.Contains(got, tc.want) || !strings.Contains(got, "[decision|accepted] Use strict mode") {
			t.Fatalf("lang=%q got=%q want=%q", tc.lang, got, tc.want)
		}
	}
}

func TestRenderStandingMemoryActiveRecallToggle(t *testing.T) {
	entries := []MemoryEntry{{Text: "[m-1] Keep deployment checklists concise"}}

	t.Run("active recall off points to kb_search and kb_get across all languages", func(t *testing.T) {
		for _, tc := range []struct {
			lang       string
			wantPrefix string
			wantGuide  string
		}{
			{
				lang:       "",
				wantPrefix: "- 记忆（",
				wantGuide:  "上下文里没有的旧事，用 kb_search 查，命中后用 kb_get 读原文，没查到换词再查一次",
			},
			{
				lang:       "English",
				wantPrefix: "- Memory (",
				wantGuide:  "for past matters not in context, search with kb_search, read the source with kb_get on a hit, and retry once with different terms if nothing matches.",
			},
			{
				lang:       "日本語",
				wantPrefix: "- 記憶（",
				wantGuide:  "文脈にない過去の出来事は kb_search で検索し、ヒットしたら kb_get で原文を読み、見つからなければ語句を変えてもう一度検索してください。",
			},
		} {
			got := RenderStandingMemory(StandingMemory{Language: tc.lang, Entries: entries, ActiveRecall: false})
			if !strings.HasPrefix(got, tc.wantPrefix) {
				t.Fatalf("lang=%q missing prefix %q: %q", tc.lang, tc.wantPrefix, got)
			}
			if !strings.Contains(got, tc.wantGuide) {
				t.Fatalf("lang=%q missing KB guidance %q: %q", tc.lang, tc.wantGuide, got)
			}
			if !strings.Contains(got, "kb_search") || !strings.Contains(got, "kb_get") {
				t.Fatalf("lang=%q must reference both kb_search and kb_get: %q", tc.lang, got)
			}
			if strings.Contains(strings.ToLower(got), "decisions_query") || strings.Contains(strings.ToLower(got), "query") {
				t.Fatalf("lang=%q must omit decisions_query/query when active recall is off: %q", tc.lang, got)
			}
		}
	})

	t.Run("active recall on preserves decisions_query keyword recall across all languages", func(t *testing.T) {
		for _, tc := range []struct {
			lang      string
			wantGuide string
		}{
			{
				lang:      "",
				wantGuide: "用 decisions_query 传 3–8 个关键词的 query 回想，没查到可换词再查一次",
			},
			{
				lang:      "English",
				wantGuide: "recall them with decisions_query using 3-8 keywords in query, and retry once with different terms if nothing matches.",
			},
			{
				lang:      "日本語",
				wantGuide: "decisions_query の query に3〜8語のキーワードを入れて思い出し、見つからなければ語句を変えてもう一度試してください。",
			},
		} {
			got := RenderStandingMemory(StandingMemory{Language: tc.lang, Entries: entries, ActiveRecall: true})
			if !strings.Contains(got, tc.wantGuide) {
				t.Fatalf("lang=%q missing active recall guidance %q: %q", tc.lang, tc.wantGuide, got)
			}
			if strings.Contains(got, "kb_search") || strings.Contains(got, "kb_get") {
				t.Fatalf("lang=%q active recall on should keep original decisions_query wording: %q", tc.lang, got)
			}
		}
	})
}

func TestDecisionsQueryToolActiveRecallAndLocalization(t *testing.T) {
	type toolSchema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
		Required             []string `json:"required"`
		AdditionalProperties bool     `json:"additionalProperties"`
	}
	langs := []string{"", "zh-Hans", "en", "ja"}

	for _, lang := range langs {
		offTool := DecisionsQueryTool(lang, false)
		defaultTool := Tool("decisions_query", lang)
		if !reflect.DeepEqual(offTool, defaultTool) {
			t.Fatalf("lang=%q DecisionsQueryTool(false) diverged from Tool(decisions_query)", lang)
		}
		if strings.Contains(strings.ToLower(offTool.Description), "query") {
			t.Fatalf("lang=%q off description unexpectedly mentions query: %q", lang, offTool.Description)
		}
		var offSchema toolSchema
		if err := json.Unmarshal(offTool.InputSchema, &offSchema); err != nil {
			t.Fatalf("lang=%q unmarshal off schema: %v", lang, err)
		}
		if _, exists := offSchema.Properties["query"]; exists {
			t.Fatalf("lang=%q off schema unexpectedly exposes query: %s", lang, offTool.InputSchema)
		}
		if offSchema.AdditionalProperties {
			t.Fatalf("lang=%q off schema must keep additionalProperties=false", lang)
		}

		onTool := DecisionsQueryTool(lang, true)
		if !strings.Contains(strings.ToLower(onTool.Description), "query: 3-8 keywords") {
			t.Fatalf("lang=%q on description missing query guidance: %q", lang, onTool.Description)
		}
		var onSchema toolSchema
		if err := json.Unmarshal(onTool.InputSchema, &onSchema); err != nil {
			t.Fatalf("lang=%q unmarshal on schema: %v", lang, err)
		}
		if onSchema.Properties["query"].Type != "string" || slices.Contains(onSchema.Required, "query") {
			t.Fatalf("lang=%q on schema query = %+v required=%v", lang, onSchema.Properties["query"], onSchema.Required)
		}
		if onSchema.AdditionalProperties {
			t.Fatalf("lang=%q on schema must keep additionalProperties=false", lang)
		}

		// LocalizeTool must preserve both the active-recall-off and active-recall-on variants across languages.
		for _, dst := range langs {
			if got := LocalizeTool(offTool, dst); !reflect.DeepEqual(got, DecisionsQueryTool(dst, false)) {
				t.Fatalf("LocalizeTool(off %q -> %q) mismatch", lang, dst)
			}
			if got := LocalizeTool(onTool, dst); !reflect.DeepEqual(got, DecisionsQueryTool(dst, true)) {
				t.Fatalf("LocalizeTool(on %q -> %q) mismatch", lang, dst)
			}
		}

		// Custom descriptions remain untouched.
		custom := onTool
		custom.Description += " Custom note."
		if got := LocalizeTool(custom, "en"); !reflect.DeepEqual(got, custom) {
			t.Fatalf("LocalizeTool rewrote customized decisions_query definition")
		}
	}

	// Mutating returned schema bytes must not poison the cached active definition.
	mut := DecisionsQueryTool("en", true)
	mut.InputSchema[0] = 'X'
	if DecisionsQueryTool("en", true).InputSchema[0] != '{' {
		t.Fatal("DecisionsQueryTool returned uncloned cached InputSchema")
	}

	// WireAssistantTools followed by LocalizeWireTools applies ActiveMemoryRecall consistently across languages.
	for _, active := range []bool{false, true} {
		for _, lang := range langs {
			wired := LocalizeWireTools(WireAssistantTools([]string{"decisions_query"}, AssistantWireToolOptions{
				Lang:               lang,
				ActiveMemoryRecall: active,
			}), lang)
			if len(wired) != 1 {
				t.Fatalf("active=%v lang=%q wired len = %d", active, lang, len(wired))
			}
			want := DecisionsQueryTool(lang, active)
			if wired[0].Description != want.Description || string(wired[0].InputSchema) != string(want.InputSchema) {
				t.Fatalf("active=%v lang=%q WireAssistantTools mismatch:\ngot=%+v\nwant=%+v", active, lang, wired[0], want)
			}
		}
	}
}
