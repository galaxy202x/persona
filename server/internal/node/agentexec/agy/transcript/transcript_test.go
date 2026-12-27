package transcript_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

const sampleTranscript = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-01-01T00:00:00Z","content":"hello"}
{"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-01-01T00:00:01Z","model":"test-model","content":"working on it","input_tokens":10,"output_tokens":5}
{"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"tool output"}
`

func TestParseStepsAssignsSequenceAndIdentity(t *testing.T) {
	steps, rev := agytranscript.ParseSteps([]byte(sampleTranscript), "conv-1")
	if len(steps) != 3 {
		t.Fatalf("len(steps) = %d, want 3", len(steps))
	}
	for i, s := range steps {
		if s.Seq() != i+1 {
			t.Fatalf("step %d Seq = %d, want %d", i, s.Seq(), i+1)
		}
		if s.Key() == "" {
			t.Fatalf("step %d has empty key", i)
		}
		if s.Rendered() == [32]byte{} {
			t.Fatalf("step %d has zero rendered hash", i)
		}
	}
	if rev.Length() != len(sampleTranscript) {
		t.Fatalf("revision length = %d, want %d", rev.Length(), len(sampleTranscript))
	}
	if agytranscript.StepIndex(steps[0]) != 0 {
		t.Fatalf("StepIndex(first) = %d, want 0", agytranscript.StepIndex(steps[0]))
	}
}

func TestMapHistoryProjectsUserAndAssistant(t *testing.T) {
	steps, _ := agytranscript.ParseSteps([]byte(sampleTranscript), "conv-1")
	history := agytranscript.MapHistory(steps, time.Date(2026, 1, 1, 0, 0, 3, 0, time.UTC), nil)
	if len(history.Items()) == 0 {
		t.Fatal("MapHistory produced no items")
	}
	var sawUser, sawAssistant bool
	for _, it := range history.Items() {
		switch it.Role {
		case "user":
			if it.Text == "hello" {
				sawUser = true
			}
		case "assistant":
			if it.Text == "working on it" {
				sawAssistant = true
			}
		}
	}
	if !sawUser {
		t.Fatal("history missing the explicit user text")
	}
	if !sawAssistant {
		t.Fatal("history missing the planner reply text")
	}
}

func TestSummarizeTurnTracksInputAndReply(t *testing.T) {
	steps, _ := agytranscript.ParseSteps([]byte(sampleTranscript), "conv-1")
	turn := agytranscript.SummarizeTurn(steps)
	if turn.InputSeq() != 1 {
		t.Fatalf("InputSeq = %d, want 1", turn.InputSeq())
	}
	if turn.LastText() != "working on it" {
		t.Fatalf("LastText = %q, want the planner reply", turn.LastText())
	}
	if turn.CancelledSeq() != 0 {
		t.Fatalf("CancelledSeq = %d, want 0", turn.CancelledSeq())
	}
}

func TestExtractUsageCountsTurnsAndTokens(t *testing.T) {
	steps, _ := agytranscript.ParseSteps([]byte(sampleTranscript), "conv-1")
	usage := agytranscript.ExtractUsage(steps)
	if usage.Turns() != 1 {
		t.Fatalf("Turns = %d, want 1", usage.Turns())
	}
	if usage.Model() != "test-model" {
		t.Fatalf("Model = %q, want test-model", usage.Model())
	}
	if usage.OutputTokens() != 5 {
		t.Fatalf("OutputTokens = %d, want 5", usage.OutputTokens())
	}
}

func TestDigestStable(t *testing.T) {
	if a, b := agytranscript.Digest("same"), agytranscript.Digest("same"); a != b || a == "" {
		t.Fatalf("Digest not stable: %q %q", a, b)
	}
	if agytranscript.Digest("a") == agytranscript.Digest("b") {
		t.Fatal("Digest collided for distinct inputs")
	}
}

func TestAgyPaneRejectsStaleFullText(t *testing.T) {
	const preview = "Same beginning\n<truncated 4 bytes>\nRight ending"
	for _, tc := range []struct {
		name, created, text string
	}{
		{"different step after rewind", "2026-01-01T00:00:01Z", "Same beginningtextRight ending"},
		{"different suffix", "2026-01-01T00:00:00Z", "Same beginningtextWrong ending"},
		{"different omitted length", "2026-01-01T00:00:00Z", "Same beginningextraRight ending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const record = `{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"content":%q%s}`
			compact := fmt.Sprintf(record, "2026-01-01T00:00:00Z", preview, `,"truncated_fields":["content"]`)
			steps, rev := agytranscript.ParseSteps([]byte(compact), "conv-1")
			full, _ := agytranscript.ParseSteps([]byte(fmt.Sprintf(record, tc.created, tc.text, "")), "conv-1")
			if agytranscript.RestoreFullText(steps, full, rev.Steps()) || steps[0].Content() != preview {
				t.Fatal("the full record replaced the compact preview without a match")
			}
		})
	}
}

func TestTruncatedTurnInputOnlyFollowsCurrentPrompt(t *testing.T) {
	const record = `{"step_index":0,"type":"USER_INPUT","content":"Read\n<truncated 10 bytes>","truncated_fields":["content"]}`
	steps := agytranscript.ParseStepsMeta([]byte(record), "conv-1")
	if got := agytranscript.TruncatedTurnInput(steps); got != 0 {
		t.Fatalf("tail-truncated prompt index = %d", got)
	}
	for _, next := range []string{
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"short"}`,
		`{"step_index":1,"type":"USER_INPUT","source":"SYSTEM","content":"automatic"}`,
	} {
		if agytranscript.TruncatedTurnInput(agytranscript.ParseStepsMeta([]byte(record+"\n"+next), "conv-1")) != -1 {
			t.Fatal("an older truncated prompt triggered a full export read")
		}
	}
}

func TestNotFoundRecoveryKeepsSpecificFailure(t *testing.T) {
	dir := t.TempDir()
	const markers = `{"version":1,"retries":[{"recovery":"stop","base":-1,"inputCount":1,"text":"Read.","startedAt":1000,"retriedAt":5000,"endedAt":5000}]}`
	if err := os.WriteFile(filepath.Join(dir, agyinput.RetryFileName), []byte(markers), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const raw = `{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"1970-01-01T00:00:01Z","content":"Read."}
{"step_index":1,"type":"ERROR_MESSAGE","status":"DONE","created_at":"1970-01-01T00:00:02Z","error":"MODEL_NOT_FOUND"}
{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"1970-01-01T00:00:03Z","content":""}
{"step_index":3,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"1970-01-01T00:00:04Z","content":"⚠ NOT_FOUND (code 404): Requested entity was not found."}
`
	steps, _ := agytranscript.ParseSteps([]byte(raw), "conv-1")
	filtered := agytranscript.PrepareInputs(steps, nil, agyinput.ReadRetries(root))
	if got := agytranscript.SummarizeTurn(filtered).TurnError(); got != "MODEL_NOT_FOUND" {
		t.Fatalf("terminal planner displaced the actual failure: %q", got)
	}
	if len(filtered) != 2 || len(steps) != 4 {
		t.Fatalf("unexpected filter result: %d of %d steps", len(filtered), len(steps))
	}
}
