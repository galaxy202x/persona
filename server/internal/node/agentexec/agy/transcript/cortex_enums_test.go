package transcript

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestCortexPrefixedEnumsAndFinishedStatus(t *testing.T) {
	lines := []string{
		`{"step_index":0,"type":"CORTEX_STEP_TYPE_USER_INPUT","source":"CORTEX_STEP_SOURCE_USER_EXPLICIT","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-12-26T10:00:00Z","content":"Inspect config"}`,
		`{"step_index":1,"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_FINISHED","created_at":"2026-12-26T10:00:01Z","model":"gemini-4-neon","input_tokens":100,"output_tokens":25,"tool_calls":[{"name":"default_api:update_steps","args":{"steps":[{"title":"Inspect","status":"done"}]}}]}`,
		`{"step_index":2,"type":"CORTEX_STEP_TYPE_GENERIC","status":"CORTEX_STEP_STATUS_FINISHED","created_at":"2026-12-26T10:00:02Z","content":"OK"}`,
		`{"step_index":3,"type":"CORTEX_STEP_TYPE_PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_FINISHED","created_at":"2026-12-26T10:00:03Z","model":"gemini-4-neon","input_tokens":120,"output_tokens":30,"content":"All clear."}`,
	}
	raw := []byte(strings.Join(lines, "\n") + "\n")
	steps, _ := ParseSteps(raw, "conv-cortex")
	if len(steps) != 4 {
		t.Fatalf("ParseSteps len = %d, want 4", len(steps))
	}
	if !ExplicitInput(steps[0]) {
		t.Fatal("ExplicitInput(CORTEX_STEP_TYPE_USER_INPUT + CORTEX_STEP_SOURCE_USER_EXPLICIT) = false, want true")
	}

	ev := SummarizeTurn(steps)
	if ev.FinalSeq() != 4 {
		t.Fatalf("SummarizeTurn.FinalSeq() = %d, want 4", ev.FinalSeq())
	}
	if ev.LastText() != "All clear." {
		t.Fatalf("SummarizeTurn.LastText() = %q, want %q", ev.LastText(), "All clear.")
	}
	if ev.InputSeq() != 1 {
		t.Fatalf("SummarizeTurn.InputSeq() = %d, want 1", ev.InputSeq())
	}

	usage := ExtractUsage(steps)
	if usage.Turns() != 1 {
		t.Fatalf("ExtractUsage.Turns() = %d, want 1", usage.Turns())
	}
	if usage.First() != "Inspect config" {
		t.Fatalf("ExtractUsage.First() = %q, want %q", usage.First(), "Inspect config")
	}
	if usage.OutputTokens() != 55 {
		t.Fatalf("ExtractUsage.OutputTokens() = %d, want 55", usage.OutputTokens())
	}
	if usage.ContextStats().ConversationBytes == 0 || usage.ContextStats().ToolOutputBytes == 0 {
		t.Fatalf("ExtractUsage.ContextStats() missing bytes: %+v", usage.ContextStats())
	}
	if usage.Plan() == nil || usage.Plan().Done != 1 || usage.Plan().Total != 1 {
		t.Fatalf("ExtractUsage.Plan() = %+v, want 1/1 done", usage.Plan())
	}

	hist := MapHistory(steps, time.Now().UTC(), nil)
	if hist.Usage().Turns() != 1 || len(hist.Items()) < 4 {
		t.Fatalf("MapHistory turns=%d items=%d, want turns=1 items>=4", hist.Usage().Turns(), len(hist.Items()))
	}

	// RestoreFullText and NeedsFullText with CORTEX_STEP_TYPE_USER_INPUT.
	preview := "prefix\n<truncated 10 bytes>\nsuffix"
	fullText := "prefix0123456789suffix"
	compactSteps, _ := ParseSteps([]byte(`{"step_index":0,"type":"CORTEX_STEP_TYPE_USER_INPUT","source":"CORTEX_STEP_SOURCE_USER_EXPLICIT","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-12-26T10:00:00Z","content":`+mustMarshalString(t, preview)+`,"truncated_fields":["content"]}`+"\n"), "conv-ft")
	fullSteps, _ := ParseSteps([]byte(`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-12-26T10:00:00Z","content":`+mustMarshalString(t, fullText)+`}`+"\n"), "conv-ft")
	if !NeedsFullText(compactSteps[0]) {
		t.Fatal("NeedsFullText(CORTEX_STEP_TYPE_USER_INPUT) = false, want true")
	}
	if idx := TruncatedTurnInput(compactSteps); idx != 0 {
		t.Fatalf("TruncatedTurnInput(CORTEX_STEP_TYPE_USER_INPUT) = %d, want 0", idx)
	}
	if !RestoreFullText(compactSteps, fullSteps, nil) || compactSteps[0].Content() != fullText {
		t.Fatalf("RestoreFullText failed to match prefixed compact step against short full step: content=%q", compactSteps[0].Content())
	}

	// Non-explicit agent source with Cortex prefix must NOT be treated as explicit input.
	agentSteps, _ := ParseSteps([]byte(`{"step_index":0,"type":"CORTEX_STEP_TYPE_USER_INPUT","source":"CORTEX_STEP_SOURCE_AGENT","status":"CORTEX_STEP_STATUS_DONE","created_at":"2026-12-26T10:00:00Z","content":"Subagent"}`+"\n"), "conv-ag")
	if ExplicitInput(agentSteps[0]) {
		t.Fatal("ExplicitInput(CORTEX_STEP_SOURCE_AGENT) = true, want false")
	}
}

func TestCortexPrefixedEquivalenceRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		prefixType := rapid.Bool().Draw(t, "prefix_type")
		prefixSource := rapid.Bool().Draw(t, "prefix_source")
		doneStatus := rapid.SampledFrom([]string{"DONE", "FINISHED", "CORTEX_STEP_STATUS_DONE", "CORTEX_STEP_STATUS_FINISHED"}).Draw(t, "done_status")
		prompt := rapid.StringMatching(`[A-Za-z][A-Za-z0-9 ]{2,20}`).Draw(t, "prompt")
		reply := rapid.StringMatching(`[A-Za-z][A-Za-z0-9 .]{2,20}`).Draw(t, "reply")

		mkType := func(short string) string {
			if prefixType {
				return "CORTEX_STEP_TYPE_" + short
			}
			return short
		}
		src := "USER_EXPLICIT"
		if prefixSource {
			src = "CORTEX_STEP_SOURCE_USER_EXPLICIT"
		}

		mkJSONL := func(ut, us, pt, st string) []byte {
			u, _ := json.Marshal(map[string]any{
				"step_index": 0, "type": ut, "source": us, "status": st,
				"created_at": "2026-12-26T10:00:00Z", "content": prompt,
			})
			p, _ := json.Marshal(map[string]any{
				"step_index": 1, "type": pt, "status": st,
				"created_at": "2026-12-26T10:00:01Z", "model": "gemini-4-neon",
				"input_tokens": 50, "output_tokens": 12, "content": reply,
			})
			return append(append(u, '\n'), append(p, '\n')...)
		}

		shortSteps, _ := ParseSteps(mkJSONL("USER_INPUT", "USER_EXPLICIT", "PLANNER_RESPONSE", "DONE"), "conv-eq")
		varSteps, _ := ParseSteps(mkJSONL(mkType("USER_INPUT"), src, mkType("PLANNER_RESPONSE"), doneStatus), "conv-eq")

		shortEv := SummarizeTurn(shortSteps)
		varEv := SummarizeTurn(varSteps)
		if shortEv.FinalSeq() != varEv.FinalSeq() || shortEv.LastText() != varEv.LastText() || shortEv.InputSeq() != varEv.InputSeq() {
			t.Fatalf("SummarizeTurn mismatch: short=%+v variant=%+v", shortEv, varEv)
		}

		shortUsage := ExtractUsage(shortSteps)
		varUsage := ExtractUsage(varSteps)
		if shortUsage.Turns() != varUsage.Turns() || shortUsage.OutputTokens() != varUsage.OutputTokens() || shortUsage.First() != varUsage.First() {
			t.Fatalf("ExtractUsage mismatch: short=%+v variant=%+v", shortUsage, varUsage)
		}
	})
}

func mustMarshalString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
