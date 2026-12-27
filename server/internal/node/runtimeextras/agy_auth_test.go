package runtimeextras

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestNormalizeAgyOrchestratorRefusal(t *testing.T) {
	for _, code := range []string{proto.CodeOrchestratorOverrideUnsupported, "invalid_orchestrator_model"} {
		legacy := &rpc.Error{Code: code, Message: "role unavailable"}
		var receipts sessionexec.Deliveries
		err := receipts.Once("follow-up", func() error {
			return NormalizeAgyPreExecError(true, legacy, "agy")
		})
		var refusal *rpc.Error
		if !errors.As(err, &refusal) || refusal.Code != code || !sessionexec.ConfirmedNotDelivered(err) {
			t.Fatalf("receipt changed %s into an uncertain send: %+v", code, err)
		}
		if prior, _ := receipts.Completed("follow-up"); prior != nil {
			t.Fatalf("cached a refused send for %s", code)
		}
		if NormalizeAgyPreExecError(false, legacy, "other") != legacy {
			t.Fatal("changed a non-Antigravity refusal")
		}
		for _, raw := range []string{`{"delivered":"unknown"}`, `{"delivered":"yes"}`} {
			e := &rpc.Error{Code: code, Data: json.RawMessage(raw)}
			if NormalizeAgyPreExecError(true, e, "agy") != e {
				t.Fatalf("downgraded evidence of possible delivery for %s: %s", code, raw)
			}
		}
	}
}

func TestNormalizeAgyAuthError(t *testing.T) {
	t.Run("normalizes coded, legacy auth_required, and uncoded ACP auth refusals while stripping raw data", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			err      error
			launcher string
			wantLn   string
		}{
			{
				name:     "new companion agy_not_logged_in",
				err:      &rpc.Error{Code: proto.CodeAgyNotLoggedIn, Message: "Authentication required", Data: json.RawMessage(`{"delivered":"none","retryable":false,"private":"drop-me"}`)},
				launcher: "agy@work",
				wantLn:   "agy@work",
			},
			{
				name:     "older companion auth_required",
				err:      &rpc.Error{Code: "auth_required", Message: "Native Antigravity authentication refresh failed.", Data: json.RawMessage(`{"secret":"tok"}`)},
				launcher: "agy",
				wantLn:   "agy",
			},
			{
				name:     "older companion uncoded ACP -32000 Authentication required",
				err:      &rpc.Error{Code: "", Message: "Authentication required", Data: json.RawMessage(`{"private":"sensitive-payload"}`)},
				launcher: "agy@personal",
				wantLn:   "agy@personal",
			},
			{
				name:     "unsafe launcher path is dropped rather than leaked",
				err:      &rpc.Error{Code: "", Message: "Authentication required"},
				launcher: "/home/alice/.gemini/antigravity-cli",
				wantLn:   "",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got := NormalizeAgyPreExecError(true, tc.err, tc.launcher)
				var re *rpc.Error
				if !errors.As(got, &re) {
					t.Fatalf("got %T, want *rpc.Error", got)
				}
				if re.Code != proto.CodeAgyNotLoggedIn {
					t.Fatalf("code = %q, want %q", re.Code, proto.CodeAgyNotLoggedIn)
				}
				var data map[string]any
				if err := json.Unmarshal(re.Data, &data); err != nil {
					t.Fatalf("unmarshal data: %v", err)
				}
				if data["delivered"] != "none" || data["retryable"] != false {
					t.Fatalf("data = %v, want delivered=none retryable=false", data)
				}
				if tc.wantLn != "" {
					if data["launcher"] != tc.wantLn || !strings.Contains(re.Message, tc.wantLn) {
						t.Fatalf("launcher metadata = %v msg=%q, want %q", data["launcher"], re.Message, tc.wantLn)
					}
				} else if _, has := data["launcher"]; has {
					t.Fatalf("unsafe launcher leaked into data: %v", data)
				}
				raw := string(re.Data) + " " + re.Message
				for _, forbidden := range []string{"drop-me", "sensitive-payload", "tok", "/home/alice"} {
					if strings.Contains(raw, forbidden) {
						t.Fatalf("sanitized error leaked %q: %s", forbidden, raw)
					}
				}
			})
		}
	})

	t.Run("preserves non-agy, transport, unrelated, and uncertain-delivery errors", func(t *testing.T) {
		uncertain := &rpc.Error{Code: "auth_required", Message: "Authentication required", Data: json.RawMessage(`{"delivered":"unknown"}`)}
		if got := NormalizeAgyPreExecError(true, uncertain, "agy"); got != uncertain {
			t.Fatalf("uncertain delivery must never be downgraded: got %v", got)
		}
		nonAgy := &rpc.Error{Code: "", Message: "Authentication required"}
		if got := NormalizeAgyPreExecError(false, nonAgy, "claude"); got != nonAgy {
			t.Fatalf("non-agy error must stay untouched: got %v", got)
		}
		if got := NormalizeAgyPreExecError(true, io.EOF, "agy"); !errors.Is(got, io.EOF) {
			t.Fatalf("transport error must stay untouched: got %v", got)
		}
		if got := NormalizeAgyPreExecError(true, context.DeadlineExceeded, "agy"); !errors.Is(got, context.DeadlineExceeded) {
			t.Fatalf("deadline error must stay untouched: got %v", got)
		}
		unrelated := &rpc.Error{Code: "", Message: "Unknown model ID: synthetic"}
		if got := NormalizeAgyPreExecError(true, unrelated, "agy"); got != unrelated {
			t.Fatalf("unrelated error must stay untouched: got %v", got)
		}
	})

	t.Run("PickLauncher and BackendStartGrace", func(t *testing.T) {
		if got := PickLauncher("agy@work", true); got != "agy@work" {
			t.Fatalf("PickLauncher known = %q, want agy@work", got)
		}
		if got := PickLauncher("claude", false); got != "agy" {
			t.Fatalf("PickLauncher unknown = %q, want agy", got)
		}
		if got := BackendStartGrace(true); got != 2*time.Second {
			t.Fatalf("BackendStartGrace(true) = %v, want 2s", got)
		}
		if got := BackendStartGrace(false); got != 0 {
			t.Fatalf("BackendStartGrace(false) = %v, want 0", got)
		}
	})
}

func TestReclaimFailedNewAgySessionAndCopyStartLaunchParams(t *testing.T) {
	t.Run("CopyStartLaunchParams copies shared keys and optional mode/policy", func(t *testing.T) {
		turn := map[string]any{
			"env":          map[string]string{"K": "V"},
			"channel":      "default",
			"model":        "m1",
			"effort":       "high",
			"orchestrator": "orch-1",
			"extra":        "ignored",
		}
		start := map[string]any{}
		CopyStartLaunchParams(start, turn, "bypass", "policy text", true)
		for _, key := range []string{"env", "channel", "model", "effort", "orchestrator"} {
			if _, ok := start[key]; !ok {
				t.Fatalf("missing copied key %q in %v", key, start)
			}
		}
		if start["permission_mode"] != "bypass" || start["supervision_instructions"] != "policy text" {
			t.Fatalf("mode/policy = %v", start)
		}
		if _, leaked := start["extra"]; leaked {
			t.Fatalf("unexpected non-launch key copied: %v", start)
		}
		noPolicy := map[string]any{}
		CopyStartLaunchParams(noPolicy, map[string]any{}, "", "policy text", false)
		if _, has := noPolicy["supervision_instructions"]; has {
			t.Fatalf("supervision_instructions must be omitted when includePolicy=false: %v", noPolicy)
		}
	})

	t.Run("ReclaimFailedNewAgySession reclaims only fresh undelivered agy_mcp_unavailable", func(t *testing.T) {
		undelivered := &rpc.Error{
			Code:    proto.CodeAgyMCPUnavailable,
			Message: "Antigravity could not load Persona tools.",
			Data:    json.RawMessage(`{"delivered":"none","retryable":true,"reason":"preload_timeout"}`),
		}
		var reclaimed []string
		if !ReclaimFailedNewAgySession(true, "agy-new-1", undelivered, func(id string) { reclaimed = append(reclaimed, id) }) {
			t.Fatal("expected fresh undelivered agy_mcp_unavailable to be reclaimed")
		}
		if len(reclaimed) != 1 || reclaimed[0] != "agy-new-1" {
			t.Fatalf("reclaimed = %v, want [agy-new-1]", reclaimed)
		}

		for _, tc := range []struct {
			name  string
			fresh bool
			id    string
			err   error
		}{
			{"existing session", false, "agy-1", undelivered},
			{"empty id", true, "", undelivered},
			{"delivered unknown", true, "agy-2", &rpc.Error{Code: proto.CodeAgyMCPUnavailable, Data: json.RawMessage(`{"delivered":"unknown"}`)}},
			{"missing data", true, "agy-3", &rpc.Error{Code: proto.CodeAgyMCPUnavailable}},
			{"other rpc code", true, "agy-4", &rpc.Error{Code: "busy", Data: json.RawMessage(`{"delivered":"none"}`)}},
			{"plain error", true, "agy-5", io.EOF},
		} {
			called := false
			if ReclaimFailedNewAgySession(tc.fresh, tc.id, tc.err, func(string) { called = true }) || called {
				t.Errorf("%s: must not reclaim", tc.name)
			}
		}
	})
}

func TestNormalizeAgyBusyBeforePrompt(t *testing.T) {
	for code, messages := range map[string][]string{
		"busy":              {"Wait for the current turn to finish before changing supervision policy", "Antigravity session is busy"},
		"rewind_busy":       {"The conversation is being rewound"},
		"fork_turn_running": {"The conversation is being forked"},
	} {
		for _, msg := range messages {
			legacy := &rpc.Error{Code: code, Message: msg}
			var receipts sessionexec.Deliveries
			var calls int
			send := func() (sessionexec.QueueReceipt, error) {
				calls++
				if calls == 1 {
					return sessionexec.QueueReceipt{}, NormalizeAgyPreExecError(true, legacy, "agy")
				}
				return sessionexec.QueueReceipt{}, nil
			}
			_, err := receipts.OnceQueued("same-id", send)
			var re *rpc.Error
			var data struct{ Retryable bool }
			if !errors.As(err, &re) || re.Code != code || re.Message != msg || !sessionexec.ConfirmedNotDelivered(err) || json.Unmarshal(re.Data, &data) != nil || !data.Retryable {
				t.Errorf("missing retryable refusal for %q: %+v", msg, re)
			}
			if q, err := receipts.OnceQueued("same-id", send); err != nil || q.Replayed() || calls != 2 {
				t.Errorf("idle retry hit cached %q: calls=%d err=%v", msg, calls, err)
			}
			if NormalizeAgyPreExecError(false, legacy, "other") != legacy || len(legacy.Data) != 0 {
				t.Fatal("changed the original or another runtime's error")
			}
			for _, raw := range []string{`{"delivered":"yes"}`, `{"delivered":"unknown"}`, `{"reason":"other"}`} {
				e := &rpc.Error{Code: code, Message: msg, Data: json.RawMessage(raw)}
				if NormalizeAgyPreExecError(true, e, "agy") != e {
					t.Fatalf("overrode %s", raw)
				}
			}
		}
		e := &rpc.Error{Code: code, Message: "busy after prompt"}
		if NormalizeAgyPreExecError(true, e, "agy") != e {
			t.Fatalf("guessed delivery from code %q", code)
		}
	}
}
