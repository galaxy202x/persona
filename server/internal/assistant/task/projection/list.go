package projection

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Leave room below Antigravity's 9600-byte head-and-tail cut, as agents_list does.
const taskListMaxBytes = 9000

// TaskListReply fits whole tasks into the MCP result. Always return the first
// available task, even if it alone exceeds the budget, so the cursor advances.
func TaskListReply(page assistantwire.TaskPage, result assistantwire.TaskList) (string, error) {
	result.Tasks, result.NextCursor = page.Slice(result.Tasks, false)
	rows := result.Tasks

	// Bound the candidate prefix by encoded rows and commas before rendering
	// the envelope. A large limit need not marshal the entire remaining list.
	n, remaining := len(rows), taskListMaxBytes
	for i := range rows {
		row, err := json.Marshal(&rows[i])
		if err != nil {
			return "", err
		}
		if len(row) > remaining {
			n = max(1, i)
			break
		}
		remaining -= len(row) + 1
	}

	// Check the exact reply including counts and the cursor, which can vary
	// with the last row and is absent on a complete final page.
	for {
		if n < len(rows) {
			result.Tasks, result.NextCursor = page.Slice(rows[:n], true)
		}
		reply, err := ReplyJSON(result, nil)
		if err != nil || len(reply) <= taskListMaxBytes || n <= 1 {
			return reply, err
		}
		n--
	}
}
