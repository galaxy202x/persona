package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type promptSurfaceExtensions struct {
	*activeQueryTestExtensions
}

func (*promptSurfaceExtensions) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) {
	return nil, nil
}
func (*promptSurfaceExtensions) ConnectorTool(string) bool      { return false }
func (*promptSurfaceExtensions) ToolAccess(string) (bool, bool) { return false, false }

type localeRecallTestHub struct {
	*recallTestHub
	localeMu sync.RWMutex
	locale   string
}

func (h *localeRecallTestHub) setLocale(locale string) {
	h.localeMu.Lock()
	h.locale = locale
	h.localeMu.Unlock()
}

func (h *localeRecallTestHub) Hello(ctx context.Context) (assistantwire.Hello, error) {
	hello, err := h.recallTestHub.Hello(ctx)
	if err != nil {
		return hello, err
	}
	h.localeMu.RLock()
	hello.Locale = h.locale
	h.localeMu.RUnlock()
	return hello, nil
}

func findToolByName(tools []proto.Tool, name string) (proto.Tool, bool) {
	for _, tool := range tools {
		if tool.Name == name {
			return tool, true
		}
	}
	return proto.Tool{}, false
}

func assertDecisionsQueryToolSurface(t *testing.T, label string, tools []proto.Tool, wantActiveOn bool) {
	t.Helper()

	for _, kbTool := range []string{"kb_search", "kb_get"} {
		if _, ok := findToolByName(tools, kbTool); !ok {
			t.Fatalf("%s: expected %s in tool catalog", label, kbTool)
		}
	}

	dq, ok := findToolByName(tools, "decisions_query")
	if !ok {
		t.Fatalf("%s: missing decisions_query in tool catalog", label)
	}
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
		Required             []string `json:"required"`
		AdditionalProperties bool     `json:"additionalProperties"`
	}
	if err := json.Unmarshal(dq.InputSchema, &schema); err != nil {
		t.Fatalf("%s: unmarshal decisions_query schema: %v", label, err)
	}
	if schema.AdditionalProperties {
		t.Fatalf("%s: decisions_query schema must keep additionalProperties=false", label)
	}

	descLower := strings.ToLower(dq.Description)
	if wantActiveOn {
		if !strings.Contains(descLower, "query: 3-8 keywords") {
			t.Fatalf("%s: active-on decisions_query description missing query guidance: %q", label, dq.Description)
		}
		if schema.Properties["query"].Type != "string" || slices.Contains(schema.Required, "query") {
			t.Fatalf("%s: active-on decisions_query query schema = %+v required=%v", label, schema.Properties["query"], schema.Required)
		}
		return
	}

	if strings.Contains(descLower, "query") {
		t.Fatalf("%s: active-off decisions_query description must omit query: %q", label, dq.Description)
	}
	if _, hasQuery := schema.Properties["query"]; hasQuery {
		t.Fatalf("%s: active-off decisions_query schema must omit query property: %s", label, dq.InputSchema)
	}
}

func standingMemoryLine(ctxText string) string {
	for _, line := range strings.Split(ctxText, "\n") {
		if strings.HasPrefix(line, "- 记忆（") || strings.HasPrefix(line, "- Memory (") || strings.HasPrefix(line, "- 記憶（") {
			return line
		}
	}
	return ""
}

func TestActiveRecallSwitchGovernsStandingPromptAndToolCatalog(t *testing.T) {
	ctx := t.Context()
	mem := &platformtest.MemStore{}
	if err := mem.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"main": "qa-main",
	}); err != nil {
		t.Fatal(err)
	}

	st := &activeQueryTestStore{
		recallTestStore: &recallTestStore{MemStore: mem},
	}
	ext := &promptSurfaceExtensions{
		activeQueryTestExtensions: &activeQueryTestExtensions{
			extID: "qa-memory-ext-id",
			recallTestExtensions: &recallTestExtensions{
				reads: []extmgr.MemorySourceRead{{
					Extension: "qa-memory-ext-id",
					Name:      "QA Memory",
					Pages: []wire.MemoryEntriesResult{{
						Tagged: true,
						Entries: []wire.MemoryEntry{
							{ID: "stand-1", Text: "qa: keep deployment notes factual", Standing: true, Status: "active", Rank: 900},
						},
					}},
				}},
			},
		},
	}
	hub := &localeRecallTestHub{recallTestHub: &recallTestHub{}, locale: "en"}
	node := grouptest.Inventory("qa-machine")
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: node.Fleet(),
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	t.Cleanup(svc.Close)
	svc.SetExtensions(ext)

	// Warm the asynchronous extension memory cache deterministically before assertions.
	t.Setenv(memrecall.EnvMemoryRecall, "")
	t.Setenv(memrecall.EnvMemoryActiveRecall, "")
	warmCtx, warmCancel := context.WithTimeout(ctx, 2*time.Second)
	defer warmCancel()
	warmTick := time.NewTicker(5 * time.Millisecond)
	defer warmTick.Stop()
	for {
		warm := svc.Context(ctx, assistant.ContextParams{MachineID: "qa-machine", SessionID: "qa-main", Query: "warmup"}).Text
		if strings.Contains(warm, "qa: keep deployment notes factual") {
			break
		}
		select {
		case <-warmCtx.Done():
			t.Fatalf("extension memory cache did not warm in time:\n%s", warm)
		case <-warmTick.C:
		}
	}

	discoverAssistantTools := func(t *testing.T, locale string) []proto.Tool {
		t.Helper()
		hub.setLocale(locale)
		svc.ProfileChanged(ctx)
		params, _ := json.Marshal(map[string]any{"assistant": true, "session_id": "qa-main"})
		out, handled, err := svc.NodeRequest(ctx, "qa-machine", "mcp.tools", params)
		if err != nil || !handled {
			t.Fatalf("mcp.tools locale=%s failed: handled=%v err=%v", locale, handled, err)
		}
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatalf("marshal mcp.tools reply: %v", err)
		}
		var reply struct {
			Tools []proto.Tool `json:"tools"`
		}
		if err := json.Unmarshal(raw, &reply); err != nil {
			t.Fatalf("unmarshal mcp.tools reply: %v", err)
		}
		return reply.Tools
	}

	switchCases := []struct {
		name         string
		recallEnv    string
		activeEnv    string
		wantActiveOn bool
	}{
		{name: "both unset", recallEnv: "", activeEnv: "", wantActiveOn: false},
		{name: "recall false active unset", recallEnv: "false", activeEnv: "", wantActiveOn: false},
		{name: "recall true active false", recallEnv: "true", activeEnv: "false", wantActiveOn: false},
		{name: "recall 1 active 0", recallEnv: "1", activeEnv: "0", wantActiveOn: false},
		{name: "recall true active unset", recallEnv: "true", activeEnv: "", wantActiveOn: true},
		{name: "recall false active true", recallEnv: "false", activeEnv: "true", wantActiveOn: true},
	}

	locales := []struct {
		locale   string
		offGuide string
		onGuide  string
	}{
		{
			locale:   "zh-Hans",
			offGuide: "上下文里没有的旧事，用 kb_search 查，命中后用 kb_get 读原文，没查到换词再查一次",
			onGuide:  "decisions_query 传 3–8 个关键词的 query 回想",
		},
		{
			locale:   "en",
			offGuide: "for past matters not in context, search with kb_search, read the source with kb_get on a hit, and retry once with different terms if nothing matches.",
			onGuide:  "recall them with decisions_query using 3-8 keywords in query",
		},
		{
			locale:   "ja",
			offGuide: "文脈にない過去の出来事は kb_search で検索し、ヒットしたら kb_get で原文を読み、見つからなければ語句を変えてもう一度検索してください。",
			onGuide:  "decisions_query の query に3〜8語のキーワードを入れて思い出し",
		},
	}

	for _, sc := range switchCases {
		t.Run(sc.name, func(t *testing.T) {
			t.Setenv(memrecall.EnvMemoryRecall, sc.recallEnv)
			t.Setenv(memrecall.EnvMemoryActiveRecall, sc.activeEnv)

			for _, loc := range locales {
				hub.setLocale(loc.locale)
				svc.ProfileChanged(ctx)

				// 1. Direct Service.Tools catalog.
				assertDecisionsQueryToolSurface(t, sc.name+"/Tools/"+loc.locale, svc.Tools(ctx), sc.wantActiveOn)

				// 2. Node mcp.tools discovery catalog (what the model actually receives).
				assertDecisionsQueryToolSurface(t, sc.name+"/mcp.tools/"+loc.locale, discoverAssistantTools(t, loc.locale), sc.wantActiveOn)

				// 3. Assembled assistant turn context for a past-matter question.
				assembled := svc.Context(ctx, assistant.ContextParams{
					MachineID: "qa-machine",
					SessionID: "qa-main",
					Query:     "What did we decide last quarter about deployment freezes?",
				}).Text
				header := standingMemoryLine(assembled)
				if header == "" {
					t.Fatalf("%s/%s: assembled context missing standing memory section:\n%s", sc.name, loc.locale, assembled)
				}
				if !strings.Contains(assembled, "qa: keep deployment notes factual") {
					t.Fatalf("%s/%s: assembled context missing standing memory entry:\n%s", sc.name, loc.locale, assembled)
				}
				if sc.wantActiveOn {
					if !strings.Contains(header, loc.onGuide) {
						t.Fatalf("%s/%s: active-on standing header missing %q: %q", sc.name, loc.locale, loc.onGuide, header)
					}
					if strings.Contains(header, "kb_search") {
						t.Fatalf("%s/%s: active-on standing header unexpectedly mentions kb_search: %q", sc.name, loc.locale, header)
					}
				} else {
					if !strings.Contains(header, loc.offGuide) {
						t.Fatalf("%s/%s: active-off standing header missing %q: %q", sc.name, loc.locale, loc.offGuide, header)
					}
					if !strings.Contains(header, "kb_search") || !strings.Contains(header, "kb_get") {
						t.Fatalf("%s/%s: active-off standing header must guide past-matter search to kb_search + kb_get: %q", sc.name, loc.locale, header)
					}
					if strings.Contains(strings.ToLower(header), "decisions_query") || strings.Contains(strings.ToLower(header), "query") {
						t.Fatalf("%s/%s: active-off standing header must not mention decisions_query/query: %q", sc.name, loc.locale, header)
					}
				}
			}
		})
	}

	t.Run("concurrent tool catalog and context reads stay race-free", func(t *testing.T) {
		t.Setenv(memrecall.EnvMemoryRecall, "false")
		t.Setenv(memrecall.EnvMemoryActiveRecall, "")
		hub.setLocale("en")
		svc.ProfileChanged(ctx)

		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				assertDecisionsQueryToolSurface(t, "race/Tools", svc.Tools(ctx), false)
				assembled := svc.Context(ctx, assistant.ContextParams{
					MachineID: "qa-machine",
					SessionID: "qa-main",
					Query:     "Recall our prior release policy",
				}).Text
				header := standingMemoryLine(assembled)
				if !strings.Contains(header, "kb_search") || strings.Contains(strings.ToLower(header), "decisions_query") {
					t.Errorf("concurrent active-off header mismatch: %q", header)
				}
			}()
		}
		wg.Wait()
	})
}
