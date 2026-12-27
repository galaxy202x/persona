package assistantwire

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	refusalCodeNotRunning         = "not_running"
	refusalReasonAgentExited      = "agent_exited"
	refusalReasonTerminalFinished = "terminal_finished"
)

type wireRefusalError interface {
	WireError() (string, json.RawMessage)
}

// DeadTerminalRefusal reports whether a node send was refused because the session's agent or terminal is gone.
// Replaying the same message cannot bring that agent back, so wake delivery must stop instead of scheduling another
// retry. Only terminal_finished is dead by code alone. A structured data.reason is authoritative: agent_exited and
// terminal_finished are dead, while any other nonempty reason (resume_timeout, for example) is retryable. Without a
// reason, only an explicit agent_exited or terminal_finished marker in the text is dead: bare not_running also covers
// transient resume, runtime-handover and daemon-delivery timeouts.
func DeadTerminalRefusal(err error) bool {
	if err == nil {
		return false
	}
	code, data := "", json.RawMessage(nil)
	var re *rpc.Error
	if errors.As(err, &re) && re != nil {
		code, data = re.Code, re.Data
	} else {
		var we wireRefusalError
		if errors.As(err, &we) && we != nil {
			code, data = we.WireError()
		}
	}
	code = strings.ToLower(strings.TrimSpace(code))
	if code == refusalReasonTerminalFinished {
		return true
	}
	if len(data) > 0 {
		var body struct {
			Reason string `json:"reason"`
		}
		if json.Unmarshal(data, &body) == nil {
			reason := strings.ToLower(strings.TrimSpace(body.Reason))
			if reason == refusalReasonAgentExited || reason == refusalReasonTerminalFinished {
				return true
			}
			if reason != "" {
				return false
			}
		}
	}
	return deadTerminalRefusalText(err.Error())
}

func deadTerminalRefusalText(text string) bool {
	text = strings.ToLower(text)
	// These two name an exited agent or finished terminal wherever an older peer put them, including as the suffix
	// of not_running_agent_exited. Neither appears in a transient network, handover or rate-limit failure.
	return strings.Contains(text, refusalReasonAgentExited) || strings.Contains(text, refusalReasonTerminalFinished)
}
