package runtimeextras

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var agyAuthRequiredRe = lazyre.New(`(?i)\bauth(?:entication)?[ _-]required\b`)

// BackendStartGrace returns the cancel grace window held on a workspace-backed runtime session.start.
func BackendStartGrace(hasBackendLaunch bool) time.Duration {
	if hasBackendLaunch {
		return 2 * time.Second
	}
	return 0
}

// PickLauncher returns own when known and non-empty, or "agy" as the fallback Antigravity launcher name.
func PickLauncher(own string, known bool) string {
	if known {
		if trimmed := strings.TrimSpace(own); trimmed != "" {
			return trimmed
		}
	}
	return "agy"
}

// NormalizeAgyPreExecError preserves refusals that happen before an Antigravity prompt.
// For sign-in failures (including uncoded ACP -32000), expose only safe launcher
// metadata. Never downgrade evidence of possible delivery.
func NormalizeAgyPreExecError(isAgy bool, err error, launcher string) error {
	if !isAgy || err == nil {
		return err
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		return err
	}
	// A bare busy code alone says nothing about delivery. Match only the
	// exact prepareEntry refusals emitted by older Antigravity companions.
	if err == re && len(re.Data) == 0 {
		switch {
		case re.Code == proto.CodeOrchestratorOverrideUnsupported || re.Code == "invalid_orchestrator_model" ||
			re.Code == proto.CodeAgyChannelRequired || re.Code == proto.CodeAgyChannelMismatch:
			return &rpc.Error{Code: re.Code, Message: re.Message, Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
		case re.Code == assistantwire.CodeConversationBusy && (re.Message == "Wait for the current turn to finish before changing supervision policy" || re.Message == "Antigravity session is busy"),
			re.Code == "rewind_busy" && re.Message == "The conversation is being rewound",
			re.Code == "fork_turn_running" && re.Message == "The conversation is being forked":
			return &rpc.Error{Code: re.Code, Message: re.Message, Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}
		}
	}
	if len(re.Data) > 0 {
		var meta struct {
			Delivered string `json:"delivered"`
		}
		if json.Unmarshal(re.Data, &meta) == nil && (meta.Delivered == "unknown" || meta.Delivered == "yes") {
			return err
		}
	}
	matched := proto.IsAgySignInRefusal(re.Code) ||
		(re.Code == "" && agyAuthRequiredRe.MatchString(re.Message))
	if !matched {
		return err
	}
	safe := proto.SignInLauncher(launcher)
	payload := map[string]any{
		"delivered": "none",
		"retryable": false,
	}
	msg := "Antigravity is not signed in on this computer; sign in before retrying. Nothing was sent."
	if safe != "" {
		payload["launcher"] = safe
		msg = fmt.Sprintf("Antigravity launcher %q is not signed in on this computer; sign in before retrying. Nothing was sent.", safe)
	}
	data, _ := json.Marshal(payload)
	return &rpc.Error{
		Code:    proto.CodeAgyNotLoggedIn,
		Message: msg,
		Data:    data,
	}
}

// CopyStartLaunchParams mirrors shared launch parameters from turn into start before opening a new runtime session.
func CopyStartLaunchParams(start, turn map[string]any, mode, system string, includePolicy bool) {
	for _, key := range []string{"env", "channel", "model", "effort", "orchestrator"} {
		if v, ok := turn[key]; ok {
			start[key] = v
		}
	}
	if mode != "" {
		start["permission_mode"] = mode
	}
	if includePolicy && system != "" {
		start["supervision_instructions"] = system
	}
}

// IsUndeliveredAgyMCPUnavailable reports whether err is a confirmed-unsent agy_mcp_unavailable refusal.
func IsUndeliveredAgyMCPUnavailable(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeAgyMCPUnavailable || len(re.Data) == 0 {
		return false
	}
	var meta struct {
		Delivered string `json:"delivered"`
	}
	return json.Unmarshal(re.Data, &meta) == nil && meta.Delivered == "none"
}

// ReclaimFailedNewAgySession invokes reclaim(id) when a brand-new Antigravity session failed its first send with an
// undelivered agy_mcp_unavailable refusal, preventing retries from accumulating orphan empty sessions.
func ReclaimFailedNewAgySession(freshNewAgy bool, id string, err error, reclaim func(string)) bool {
	if !freshNewAgy || id == "" || !IsUndeliveredAgyMCPUnavailable(err) {
		return false
	}
	if reclaim != nil {
		reclaim(id)
	}
	return true
}
