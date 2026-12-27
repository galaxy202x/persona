package turnread

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// SupervisorReport is what an Agent's report_to_supervisor call says; nil for any other item.
func SupervisorReport(it proto.Item) json.RawMessage {
	if it.Kind != proto.KindToolUse {
		return nil
	}
	name, args := compat.MCPToolIdentity(it.ToolName), it.ToolInput
	if inner, innerArgs, ok := compat.FoldInnerCall(it.ToolName, args); ok {
		name, args = inner, innerArgs
	}
	if name == "report_to_supervisor" {
		return args
	}
	return nil
}
