package transcript

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/transcript"
)

// TestObserveContextStepPlannerToolCallsCountAsToolOutput covers a transcript
// that only contains a PLANNER_RESPONSE with tool_calls and no GENERIC
// tool-result step. The call name and arguments are historical tool activity
// and must be attributed to ToolOutputBytes, never ToolsBytes (which is
// reserved for tool/MCP definition schemas), matching Claude/Codex semantics.
func TestObserveContextStepPlannerToolCallsCountAsToolOutput(t *testing.T) {
	usage := ExtractUsage([]AgyStep{
		*NewAgyStep().SetType("PLANNER_RESPONSE").SetContent("Calling the tool.").SetToolCalls([]*AgyToolCall{
			NewAgyToolCall().SetName("read_file").SetArgs(json.RawMessage(`{"path":"sample.txt"}`)),
		}),
	})
	stats := usage.ContextStats()
	if stats.ToolsBytes != 0 {
		t.Fatalf("ToolsBytes = %d, want 0 for historical tool calls", stats.ToolsBytes)
	}
	wantName := transcript.SampleContextBytes("read_file")
	wantArgs := transcript.SampleContextBytes(`{"path":"sample.txt"}`)
	if want := wantName + wantArgs; stats.ToolOutputBytes != want {
		t.Fatalf("ToolOutputBytes = %d, want %d (name %d + args %d)", stats.ToolOutputBytes, want, wantName, wantArgs)
	}
}
