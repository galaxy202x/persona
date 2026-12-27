package entrysources

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type queryCapableHost struct {
	*fakeHost
	queryResults []proto.AssistantEntry
	queryOmitted string
	queryCalls   []struct {
		machine string
		session string
		project string
		q       RecallQuery
	}
}

func (h *queryCapableHost) RecallExtensionMemoryQuery(_ context.Context, machine, session, project string, q RecallQuery) ([]proto.AssistantEntry, string) {
	h.queryCalls = append(h.queryCalls, struct {
		machine string
		session string
		project string
		q       RecallQuery
	}{machine, session, project, q})
	return h.queryResults, h.queryOmitted
}

func TestDecisionsQuerySchemaIncludesOptionalQuery(t *testing.T) {
	type toolSchema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
		Required             []string `json:"required"`
		AdditionalProperties bool     `json:"additionalProperties"`
	}

	t.Run("default and active-recall-off omit query from description and schema", func(t *testing.T) {
		for _, tool := range []prompts.MCPTool{prompts.Tool("decisions_query"), prompts.DecisionsQueryTool("", false)} {
			desc := strings.ToLower(tool.Description)
			if strings.Contains(desc, "query") {
				t.Fatalf("decisions_query description must omit query when active recall is off: %q", tool.Description)
			}
			if !strings.Contains(desc, "project") {
				t.Fatalf("decisions_query description missing project: %q", tool.Description)
			}
			var schema toolSchema
			if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
				t.Fatal(err)
			}
			if _, hasQuery := schema.Properties["query"]; hasQuery {
				t.Fatalf("decisions_query schema must omit query property when active recall is off: %s", tool.InputSchema)
			}
			if schema.AdditionalProperties {
				t.Fatal("additionalProperties must remain false")
			}
		}
	})

	t.Run("active-recall-on exposes optional query in description and schema", func(t *testing.T) {
		tool := prompts.DecisionsQueryTool("", true)
		desc := strings.ToLower(tool.Description)
		for _, want := range []string{"query", "3-8 keywords", "retry", "project"} {
			if !strings.Contains(desc, want) {
				t.Fatalf("decisions_query description missing %q: %q", want, tool.Description)
			}
		}
		var schema toolSchema
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		if schema.Properties["query"].Type != "string" || slices.Contains(schema.Required, "query") {
			t.Fatalf("query property = %+v required=%v", schema.Properties["query"], schema.Required)
		}
		if schema.AdditionalProperties {
			t.Fatal("additionalProperties must remain false")
		}
	})
}

func TestDecisionsQueryOptionalQueryRoutingAndBounds(t *testing.T) {
	t.Run("empty or whitespace query preserves legacy RecallExtensionMemory path", func(t *testing.T) {
		for _, args := range []string{`{"tag":"deploy"}`, `{"tag":"deploy","query":"   \t\n  "}`} {
			base := newRig()
			base.host.extension = []proto.AssistantEntry{{ID: "memory-extension:legacy-1", Text: "legacy note", MemoryExtension: "qa-mem"}}
			qh := &queryCapableHost{fakeHost: base.host}
			c := New(qh)
			raw, err := c.Tool(t.Context(), "box", "conv-main", "decisions_query", json.RawMessage(args))
			if err != nil {
				t.Fatalf("%s: %v", args, err)
			}
			if len(qh.queryCalls) != 0 {
				t.Fatalf("%s unexpectedly invoked active query recall", args)
			}
			if !strings.Contains(raw, `"memory-extension:legacy-1"`) {
				t.Fatalf("%s did not return legacy memory: %s", args, raw)
			}
		}
	})

	t.Run("non-empty query trims caps at 1024B routes to active recall and journals", func(t *testing.T) {
		base := newRig()
		base.host.extension = []proto.AssistantEntry{{ID: "memory-extension:legacy-only", Text: "must not leak"}}
		qh := &queryCapableHost{
			fakeHost: base.host,
			queryResults: []proto.AssistantEntry{
				{ID: "memory-extension:act-1", Text: "active rule one", MemoryExtension: "qa-mem"},
			},
		}
		c := New(qh)
		longQuery := "  " + strings.Repeat("keyword ", 200) + "  "
		args, err := json.Marshal(map[string]any{"query": longQuery, "project": "Alpha", "domain": "work"})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := c.Tool(t.Context(), "box", "conv-main", "decisions_query", args)
		if err != nil {
			t.Fatal(err)
		}
		if len(qh.queryCalls) != 1 {
			t.Fatalf("active query calls = %d, want 1", len(qh.queryCalls))
		}
		gotQ := qh.queryCalls[0].q.Query()
		if len(gotQ) == 0 || len(gotQ) > memrecall.ActiveRecallQueryBytesMost || !utf8.ValidString(gotQ) || strings.HasPrefix(gotQ, " ") {
			t.Fatalf("trimmed/capped query invalid: len=%d valid=%v", len(gotQ), utf8.ValidString(gotQ))
		}
		if qh.queryCalls[0].project != "Alpha" || qh.queryCalls[0].q.Domain() != "work" {
			t.Fatalf("forwarded project=%q domain=%q", qh.queryCalls[0].project, qh.queryCalls[0].q.Domain())
		}
		if strings.Contains(strings.Join(base.host.calls, "\n"), "RecallExtensionMemory ") {
			t.Fatalf("active query must never invoke legacy RecallExtensionMemory: %v", base.host.calls)
		}
		if !strings.Contains(raw, `"memory-extension:act-1"`) || strings.Contains(raw, "legacy-only") {
			t.Fatalf("unexpected response: %s", raw)
		}
		wantJournal := `JournalMemory conv-main "" recall [memory-extension:act-1/qa-mem]`
		if !slices.Contains(base.host.calls, wantJournal) {
			t.Fatalf("calls = %v, want %q", base.host.calls, wantJournal)
		}
	})

	t.Run("failure reason codes return empty memory without legacy fallback", func(t *testing.T) {
		for _, reason := range []string{
			memrecall.ActiveRecallOmittedUnsupported,
			memrecall.ActiveRecallOmittedTimeout,
			memrecall.ActiveRecallOmittedError,
		} {
			base := newRig()
			base.host.extension = []proto.AssistantEntry{{ID: "memory-extension:legacy-fallback", Text: "must not appear"}}
			qh := &queryCapableHost{fakeHost: base.host, queryOmitted: reason}
			c := New(qh)
			raw, err := c.Tool(t.Context(), "box", "conv-main", "decisions_query", json.RawMessage(`{"query":"deploy rule"}`))
			if err != nil {
				t.Fatalf("%s: %v", reason, err)
			}
			var decoded struct {
				Memory        []recalledMemory `json:"memory"`
				MemoryOmitted string           `json:"memory_omitted"`
			}
			if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
				t.Fatal(err)
			}
			if len(decoded.Memory) != 0 || decoded.MemoryOmitted != reason {
				t.Fatalf("%s: decoded = %+v (raw=%s)", reason, decoded, raw)
			}
			if strings.Contains(strings.Join(base.host.calls, "\n"), "JournalMemory ") {
				t.Fatalf("%s must not journal empty result: %v", reason, base.host.calls)
			}
			if strings.Contains(strings.Join(base.host.calls, "\n"), "RecallExtensionMemory ") {
				t.Fatalf("%s fell back to legacy RecallExtensionMemory", reason)
			}
		}
	})

	t.Run("host without active query capability returns recall_unsupported without legacy fallback", func(t *testing.T) {
		base := newRig()
		base.host.extension = []proto.AssistantEntry{{ID: "memory-extension:legacy-fallback", Text: "must not appear"}}
		raw, err := base.c.Tool(t.Context(), "box", "conv-main", "decisions_query", json.RawMessage(`{"query":"deploy rule"}`))
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			Memory        []recalledMemory `json:"memory"`
			MemoryOmitted string           `json:"memory_omitted"`
		}
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			t.Fatal(err)
		}
		if len(decoded.Memory) != 0 || decoded.MemoryOmitted != memrecall.ActiveRecallOmittedUnsupported {
			t.Fatalf("decoded = %+v", decoded)
		}
		if strings.Contains(strings.Join(base.host.calls, "\n"), "RecallExtensionMemory ") {
			t.Fatalf("host without active recall fell back to legacy path")
		}
	})
}
