package transcript_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

func TestSilentFinishSuppressesTrailingGenerationErrors(t *testing.T) {
	// Mirrors the production ee229c91 incident: a silent supervision_finish receipt
	// followed by repeated empty-content PLANNER_RESPONSE generation errors.
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","model":"gemini-4-neon-medium","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"Created At: 2026-12-21T19:20:08+08:00\nCompleted At: 2026-12-21T19:20:09+08:00\n{\"hint\":\"output one short closing sentence\",\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:09Z","model":"gemini-4-neon-medium","thinking":"Confirming completion."}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:45Z","model":"gemini-4-neon-medium","thinking":"Finalizing."}`,
	}, "\n") + "\n"

	steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-silent-gen-err")
	turn := agytranscript.SummarizeTurn(steps)
	if turn.TurnError() != "" || turn.TurnErrorKind() != "" {
		t.Fatalf("expected silent finish tail noise suppressed, got turn_error=%q kind=%q", turn.TurnError(), turn.TurnErrorKind())
	}
	if turn.CancelledSeq() != 0 {
		t.Fatalf("CancelledSeq = %d, want 0", turn.CancelledSeq())
	}

	history := agytranscript.MapHistory(steps, time.Date(2026, 12, 21, 11, 21, 0, 0, time.UTC), nil)
	for _, it := range history.Items() {
		if strings.Contains(it.Text, "API Error") || strings.Contains(it.Text, "generation error") {
			t.Fatalf("unexpected trailing error item projected after silent finish: %+v", it)
		}
	}
}

func TestSilentFinishDoesNotSuppressCancelOrInterrupt(t *testing.T) {
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_CANCELLED","created_at":"2026-12-21T11:20:09Z"}`,
		`{"step_index":4,"type":"ERROR_MESSAGE","status":"DONE","error":"the stream was interrupted","created_at":"2026-12-21T11:20:09Z"}`,
	}, "\n") + "\n"

	steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-silent-cancel")
	turn := agytranscript.SummarizeTurn(steps)
	if turn.CancelledSeq() == 0 {
		t.Fatalf("user cancel/interrupt after silent finish must remain visible, CancelledSeq = 0")
	}
}

func TestSilentFinishDoesNotSuppressOrdinaryOrPromotedErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "ordinary turn without supervision_finish",
			raw: strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"hello"}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:09Z"}`,
			}, "\n") + "\n",
		},
		{
			name: "promoted visibility=user receipt",
			raw: strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"Visible.","visibility":"silent"}}]}`,
				`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"ok\":true,\"noop\":true,\"downgraded\":true,\"visibility\":\"user\",\"level\":\"user\"}"}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:09Z"}`,
			}, "\n") + "\n",
		},
		{
			name: "non-tail-noise quota error after silent finish",
			raw: strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}}]}`,
				`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","status":"ERROR","error":"quota_exhausted: usage limit reached","created_at":"2026-12-21T11:20:09Z"}`,
			}, "\n") + "\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps, _ := agytranscript.ParseSteps([]byte(tc.raw), "conv-keep-err")
			turn := agytranscript.SummarizeTurn(steps)
			if turn.TurnError() == "" {
				t.Fatalf("expected TurnError to be preserved for %s", tc.name)
			}
			history := agytranscript.MapHistory(steps, time.Date(2026, 12, 21, 11, 21, 0, 0, time.UTC), nil)
			found := false
			for _, it := range history.Items() {
				if strings.HasPrefix(it.Text, "API Error:") {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected API Error item to be preserved for %s", tc.name)
			}
		})
	}
}

func markSteered(t *testing.T, steps []agytranscript.AgyStep, stepIndex int) []agytranscript.AgyStep {
	t.Helper()
	for i := range steps {
		if steps[i].Index() != nil && *steps[i].Index() == stepIndex {
			steps[i].SetSteered(true)
			return steps
		}
	}
	t.Fatalf("step_index %d not found", stepIndex)
	return steps
}

func TestSilentFinishSteeredInputInvalidatesTailNoise(t *testing.T) {
	cases := []struct {
		name    string
		steerAt int
		raw     string
	}{
		{
			name:    "steer before the receipt result",
			steerAt: 2,
			raw: strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}}]}`,
				`{"step_index":2,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:05Z","content":"Also check the queue."}`,
				`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
				`{"step_index":4,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:09Z"}`,
			}, "\n") + "\n",
		},
		{
			name:    "steer after the receipt result",
			steerAt: 3,
			raw: strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}}]}`,
				`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
				`{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:09Z","content":"Also check the queue."}`,
				`{"step_index":4,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:10Z"}`,
			}, "\n") + "\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps, _ := agytranscript.ParseSteps([]byte(tc.raw), "conv-steer")
			steps = markSteered(t, steps, tc.steerAt)
			turn := agytranscript.SummarizeTurn(steps)
			if !strings.Contains(turn.TurnError(), "generation error") {
				t.Fatalf("interjection must keep the generation error visible, got turn_error=%q", turn.TurnError())
			}

			history := agytranscript.MapHistory(steps, time.Date(2026, 12, 21, 11, 21, 0, 0, time.UTC), nil)
			apiErrors, steerTexts := 0, 0
			for _, it := range history.Items() {
				if strings.HasPrefix(it.Text, "API Error:") {
					apiErrors++
				}
				if it.Role == "user" && strings.Contains(it.Text, "Also check the queue.") {
					steerTexts++
				}
			}
			if apiErrors != 1 {
				t.Fatalf("want exactly one preserved API error item, got %d", apiErrors)
			}
			if steerTexts != 1 {
				t.Fatalf("want the steered input projected exactly once, got %d", steerTexts)
			}
		})
	}
}

func TestSilentFinishToolErrorInvalidatesTailNoise(t *testing.T) {
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}},{"name":"mcp_persona_agent_send","args":{"text":"continue"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
		`{"step_index":3,"type":"GENERIC","status":"ERROR","error":"tool execution failed","created_at":"2026-12-21T11:20:09Z"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:10Z"}`,
	}, "\n") + "\n"

	steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-tool-error")
	turn := agytranscript.SummarizeTurn(steps)
	if !strings.Contains(turn.TurnError(), "generation error") {
		t.Fatalf("tool error in the round must block tail-noise suppression, got %q", turn.TurnError())
	}
}

func TestSilentFinishNoopAndDowngradedReceiptsKeepTailError(t *testing.T) {
	cases := []struct {
		name    string
		receipt string
	}{
		{"noop", `{"visibility":"silent","noop":true,"summary":"Done."}`},
		{"downgraded", `{"visibility":"silent","downgraded":true,"summary":"Done."}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"Done.","visibility":"silent"}}]}`,
				`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":` + strconv.Quote(tc.receipt) + `}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:09Z"}`,
			}, "\n") + "\n"
			steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-"+tc.name)
			turn := agytranscript.SummarizeTurn(steps)
			if !strings.Contains(turn.TurnError(), "generation error") {
				t.Fatalf("%s receipt must not enable suppression, got %q", tc.name, turn.TurnError())
			}
		})
	}
}

func TestSilentFinishNewToolCallAfterReceiptKeepsTailError(t *testing.T) {
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:09Z","tool_calls":[{"name":"mcp_persona_agent_send","args":{"text":"continue"}}]}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:10Z"}`,
	}, "\n") + "\n"

	steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-new-tool")
	turn := agytranscript.SummarizeTurn(steps)
	if !strings.Contains(turn.TurnError(), "generation error") {
		t.Fatalf("new tool call after the receipt must invalidate suppression, got %q", turn.TurnError())
	}
}

func TestSilentFinishInvalidReceiptLocksEvenAfterLaterValidReceipt(t *testing.T) {
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"Done.","visibility":"silent"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"visibility\":\"silent\",\"noop\":true,\"summary\":\"Done.\"}"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:09Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"Done again.","visibility":"silent"}}]}`,
		`{"step_index":4,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:10Z","content":"{\"visibility\":\"silent\",\"summary\":\"Done again.\"}"}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:11Z"}`,
	}, "\n") + "\n"

	steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-invalid-then-valid")
	turn := agytranscript.SummarizeTurn(steps)
	if !strings.Contains(turn.TurnError(), "generation error") {
		t.Fatalf("an earlier noop/downgraded receipt must keep the tail error visible, got %q", turn.TurnError())
	}
}

func TestSilentFinishUnresolvedSiblingToolKeepsTailError(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "planner generation error while sibling tool is unresolved",
			raw: strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}},{"name":"mcp_persona_agent_send","args":{"text":"continue"}}]}`,
				`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:09Z"}`,
				`{"step_index":4,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:10Z"}`,
			}, "\n") + "\n",
		},
		{
			name: "error message generation error while sibling tool is unresolved",
			raw: strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}},{"name":"mcp_persona_agent_send","args":{"text":"continue"}}]}`,
				`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
				`{"step_index":3,"type":"ERROR_MESSAGE","status":"DONE","error":"response encountered a generation error","created_at":"2026-12-21T11:20:09Z"}`,
			}, "\n") + "\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps, _ := agytranscript.ParseSteps([]byte(tc.raw), "conv-unresolved-sibling")
			turn := agytranscript.SummarizeTurn(steps)
			if !strings.Contains(turn.TurnError(), "generation error") {
				t.Fatalf("unresolved sibling tool must keep generation error visible, got %q", turn.TurnError())
			}
			history := agytranscript.MapHistory(steps, time.Date(2026, 12, 21, 11, 21, 0, 0, time.UTC), nil)
			found := false
			for _, it := range history.Items() {
				if strings.Contains(it.Text, "API Error:") && strings.Contains(it.Text, "generation error") {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected API Error item to remain visible for %s", tc.name)
			}
		})
	}
}

func TestSilentFinishResolvedSiblingToolStillSuppressesTailNoise(t *testing.T) {
	raw := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[{"name":"mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}},{"name":"mcp_persona_agent_send","args":{"text":"continue"}}]}`,
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
		`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:09Z","content":"{\"ok\":true}"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:10Z"}`,
	}, "\n") + "\n"

	steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-resolved-sibling")
	turn := agytranscript.SummarizeTurn(steps)
	if turn.TurnError() != "" {
		t.Fatalf("cleanly resolved sibling batch should still suppress trailing generation error, got %q", turn.TurnError())
	}
	history := agytranscript.MapHistory(steps, time.Date(2026, 12, 21, 11, 21, 0, 0, time.UTC), nil)
	for _, it := range history.Items() {
		if strings.Contains(it.Text, "API Error") || strings.Contains(it.Text, "generation error") {
			t.Fatalf("unexpected trailing error item after cleanly resolved sibling batch: %+v", it)
		}
	}
}

func TestSilentFinishRecognizesDefaultAPIAndCallMCPTool(t *testing.T) {
	for _, tc := range []struct {
		name     string
		toolCall string
	}{
		{
			name:     "default_api prefixed mcp_persona_supervision_finish",
			toolCall: `{"name":"default_api:mcp_persona_supervision_finish","args":{"summary":"All clear.","visibility":"silent"}}`,
		},
		{
			name:     "default_api call_mcp_tool persona supervision_finish",
			toolCall: `{"name":"default_api:call_mcp_tool","args":{"ServerName":"persona","ToolName":"supervision_finish","Arguments":{"summary":"All clear.","visibility":"silent"}}}`,
		},
		{
			name:     "default_api call_mcp_tool hashed persona folded persona_tool_call",
			toolCall: `{"name":"default_api:call_mcp_tool","args":{"ServerName":"persona_19d68ad7","ToolName":"persona_tool_call","Arguments":{"name":"supervision_finish","arguments":{"summary":"All clear.","visibility":"silent"}}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Join([]string{
				`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-12-21T11:20:03Z","content":"supervision ping"}`,
				`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-21T11:20:04Z","tool_calls":[` + tc.toolCall + `]}`,
				`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-12-21T11:20:08Z","content":"{\"level\":\"triage\",\"summary\":\"All clear.\",\"visibility\":\"silent\"}"}`,
				`{"step_index":3,"type":"PLANNER_RESPONSE","status":"ERROR","error":"response encountered a generation error","created_at":"2026-12-21T11:20:09Z"}`,
			}, "\n") + "\n"

			steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-default-api-silent")
			turn := agytranscript.SummarizeTurn(steps)
			if turn.TurnError() != "" || turn.TurnErrorKind() != "" {
				t.Fatalf("expected silent finish tail noise suppressed, got turn_error=%q kind=%q", turn.TurnError(), turn.TurnErrorKind())
			}
			history := agytranscript.MapHistory(steps, time.Date(2026, 12, 21, 11, 21, 0, 0, time.UTC), nil)
			var sawCanonical bool
			for _, it := range history.Items() {
				if it.ToolName == "mcp__persona__supervision_finish" {
					sawCanonical = true
				}
				if strings.Contains(it.Text, "API Error") || strings.Contains(it.Text, "generation error") {
					t.Fatalf("unexpected trailing error item projected after silent finish: %+v", it)
				}
			}
			if !sawCanonical {
				t.Fatalf("expected canonical mcp__persona__supervision_finish item in history: %+v", history.Items())
			}
		})
	}
}
