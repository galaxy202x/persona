package assistantwire

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

type testWireRefusal struct {
	code string
	data json.RawMessage
}

func (e testWireRefusal) Error() string { return "coded send refusal" }

func (e testWireRefusal) WireError() (string, json.RawMessage) { return e.code, e.data }

func TestDeadTerminalRefusal(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{
			"not running with agent exited reason",
			&rpc.Error{Code: refusalCodeNotRunning, Message: "exited", Data: json.RawMessage(`{"reason":"agent_exited"}`)},
			true,
		},
		{
			"not delivered with terminal finished reason",
			&rpc.Error{Code: "not_delivered", Message: "finished", Data: json.RawMessage(`{"reason":"terminal_finished"}`)},
			true,
		},
		{"terminal finished code alone", &rpc.Error{Code: "terminal_finished", Message: "send refused"}, true},
		{
			"wrapped wire refusal with agent exited reason",
			fmt.Errorf("session.send: %w", testWireRefusal{code: refusalCodeNotRunning, data: json.RawMessage(`{"reason":"agent_exited"}`)}),
			true,
		},
		{"flattened agent exited text", errors.New("session.send: not_running_agent_exited"), true},
		{"terminal finished text", errors.New("session.send: terminal_finished"), true},
		{"nil", nil, false},
		{
			"resume timeout reason overrides text",
			&rpc.Error{
				Code: refusalCodeNotRunning, Message: "agent_exited marker in a retryable refusal",
				Data: json.RawMessage(`{"reason":"resume_timeout"}`),
			},
			false,
		},
		{
			"bare not running code without reason",
			&rpc.Error{Code: refusalCodeNotRunning, Message: "not_running: runtime handover timed out"},
			false,
		},
		{
			"empty reason does not make bare not running dead",
			&rpc.Error{Code: refusalCodeNotRunning, Message: "not_running: omp wait timed out", Data: json.RawMessage(`{"reason":""}`)},
			false,
		},
		{"plain handover timeout", errors.New("not_running: handover timed out"), false},
		{"herdr server not running", errors.New("server_not_running: no server"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DeadTerminalRefusal(tc.err); got != tc.want {
				t.Fatalf("DeadTerminalRefusal(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
