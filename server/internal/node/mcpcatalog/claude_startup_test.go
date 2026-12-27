package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeClaudeControl struct {
	calls         []string
	reconnectArgs []string
	statuses      []json.RawMessage
	statusErr     error
	reconnectErr  error
	onStatus      func(step int)
	onReconnect   func()
}

func (f *fakeClaudeControl) call(ctx context.Context, req map[string]any) (json.RawMessage, error) {
	subtype, _ := req["subtype"].(string)
	f.calls = append(f.calls, subtype)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch subtype {
	case "mcp_reconnect":
		name, _ := req["serverName"].(string)
		f.reconnectArgs = append(f.reconnectArgs, name)
		if f.onReconnect != nil {
			f.onReconnect()
		}
		if f.reconnectErr != nil {
			return nil, f.reconnectErr
		}
		return json.RawMessage(`null`), nil
	case "mcp_status":
		if f.onStatus != nil {
			f.onStatus(len(f.calls))
		}
		if f.statusErr != nil {
			return nil, f.statusErr
		}
		if len(f.statuses) == 0 {
			return json.RawMessage(`{"mcpServers":[]}`), nil
		}
		ans := f.statuses[0]
		if len(f.statuses) > 1 {
			f.statuses = f.statuses[1:]
		}
		return ans, nil
	default:
		return json.RawMessage(`null`), nil
	}
}

func claudeStatusPayload(status, errMsg string, tools ...string) json.RawMessage {
	toolObjs := make([]map[string]any, 0, len(tools))
	for _, name := range tools {
		toolObjs = append(toolObjs, map[string]any{"name": name})
	}
	b, _ := json.Marshal(map[string]any{
		"mcpServers": []map[string]any{{
			"name":   "persona",
			"status": status,
			"error":  errMsg,
			"tools":  toolObjs,
		}},
	})
	return b
}

func armedClaude(events *[]string) *ClaudeStartup {
	s := &ClaudeStartup{
		wait:         500 * time.Millisecond,
		reloadWait:   500 * time.Millisecond,
		pollInterval: 10 * time.Millisecond,
	}
	s.Arm(func(format string, args ...any) {
		*events = append(*events, fmt.Sprintf(format, args...))
	})
	return s
}

func TestClaudeStartupUnarmedNeverBlocks(t *testing.T) {
	var s ClaudeStartup
	called := false
	err := s.EnsureReady(context.Background(), true, func(context.Context, map[string]any) (json.RawMessage, error) {
		called = true
		return nil, errors.New("unexpected call")
	})
	if err != nil {
		t.Fatalf("unarmed EnsureReady returned error: %v", err)
	}
	if called {
		t.Fatal("unarmed EnsureReady must not issue control requests")
	}
}

func TestClaudeStartupConnectedWithToolsPassesAndCaches(t *testing.T) {
	var events []string
	f := &fakeClaudeControl{
		statuses: []json.RawMessage{
			claudeStatusPayload("pending", ""),
			claudeStatusPayload("connected", "", "kb_search", "kb_get", "decisions_query"),
		},
	}
	s := armedClaude(&events)
	for range 2 {
		if err := s.EnsureReady(context.Background(), true, f.call); err != nil {
			t.Fatalf("EnsureReady failed: %v", err)
		}
	}
	want := []string{"mcp_status", "mcp_status"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %v, want %v (second call must be cached)", f.calls, want)
	}
	if len(events) != 0 {
		t.Fatalf("unexpected events on healthy startup: %v", events)
	}
}

func TestClaudeStartupDistinguishesOmittedAndEmptyTools(t *testing.T) {
	for _, status := range []string{"connected", "ready"} {
		t.Run(status, func(t *testing.T) {
			var events []string
			s := armedClaude(&events)
			omitted := json.RawMessage(fmt.Sprintf(`{"mcpServers":[{"name":"persona","status":%q}]}`, status))
			f := &fakeClaudeControl{statuses: []json.RawMessage{omitted}}
			for range 2 {
				if err := s.EnsureReady(context.Background(), true, f.call); err != nil {
					t.Fatalf("omitted tools should defer to ObserveStart: %v", err)
				}
			}
			if !slices.Equal(f.calls, []string{"mcp_status"}) || !slices.Equal(events, []string{
				"event=persona_mcp_unverified runtime=claude space=true reason=tools_omitted",
			}) {
				t.Fatalf("want one cached unverified start, got calls=%v events=%v", f.calls, events)
			}

			events = nil
			f = &fakeClaudeControl{statuses: []json.RawMessage{claudeStatusPayload(status, "")}}
			err := armedClaude(&events).EnsureReady(context.Background(), true, f.call)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != "persona_tools_startup_failed" || !sessionexec.ConfirmedNotDelivered(err) ||
				!slices.Equal(f.calls, []string{"mcp_status", "mcp_reconnect", "mcp_status"}) {
				t.Fatalf("explicit empty tools must fail after one reconnect: calls=%v err=%v", f.calls, err)
			}
		})
	}
}

func TestClaudeStartupConnectedZeroToolsReconnectsAndRecovers(t *testing.T) {
	var events []string
	f := &fakeClaudeControl{
		statuses: []json.RawMessage{
			claudeStatusPayload("connected", ""),
			claudeStatusPayload("connected", "", "kb_search"),
		},
	}
	if err := armedClaude(&events).EnsureReady(context.Background(), false, f.call); err != nil {
		t.Fatalf("EnsureReady should recover via mcp_reconnect: %v", err)
	}
	want := []string{"mcp_status", "mcp_reconnect", "mcp_status"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
	if !slices.Equal(f.reconnectArgs, []string{"persona"}) {
		t.Fatalf("reconnect serverName = %v, want [persona]", f.reconnectArgs)
	}
}

func TestClaudeStartupFailedServerReconnectsAndRecovers(t *testing.T) {
	var events []string
	f := &fakeClaudeControl{
		statuses: []json.RawMessage{
			claudeStatusPayload("failed", "Connection closed"),
			claudeStatusPayload("connected", "", "kb_search"),
		},
	}
	if err := armedClaude(&events).EnsureReady(context.Background(), false, f.call); err != nil {
		t.Fatalf("EnsureReady should recover failed server via mcp_reconnect: %v", err)
	}
	want := []string{"mcp_status", "mcp_reconnect", "mcp_status"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
}

func TestClaudeStartupNeverPassesWithoutTools(t *testing.T) {
	for name, tc := range map[string]struct {
		statuses     []json.RawMessage
		reconnectErr error
		space        bool
		wantCode     string
		wantReason   string
		wantRetry    bool
		wantMissing  bool
		wantReconn   int
	}{
		"connected_zero_tools_persists": {
			statuses:   []json.RawMessage{claudeStatusPayload("connected", ""), claudeStatusPayload("connected", "")},
			wantCode:   "persona_tools_startup_failed",
			wantReason: "startup_failed",
			wantRetry:  true,
			wantReconn: 1,
		},
		"failed_status_persists": {
			statuses:   []json.RawMessage{claudeStatusPayload("failed", "Connection closed"), claudeStatusPayload("failed", "Connection closed")},
			wantCode:   "persona_tools_startup_failed",
			wantReason: "startup_failed",
			wantRetry:  true,
			wantReconn: 1,
		},
		"failed_reconnect_error": {
			statuses:     []json.RawMessage{claudeStatusPayload("failed", "Connection closed")},
			reconnectErr: &rpc.Error{Code: "assistant_control_failed", Message: "Failed to reconnect persona"},
			wantCode:     "persona_tools_startup_failed",
			wantReason:   "startup_failed",
			wantRetry:    true,
			wantReconn:   1,
		},
		"space_missing_required_tools": {
			statuses:    []json.RawMessage{claudeStatusPayload("connected", "", "kb_search")},
			space:       true,
			wantCode:    "persona_tools_missing_tools",
			wantReason:  "missing_tools",
			wantRetry:   false,
			wantMissing: true,
			wantReconn:  0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var events []string
			f := &fakeClaudeControl{statuses: tc.statuses, reconnectErr: tc.reconnectErr}
			err := armedClaude(&events).EnsureReady(context.Background(), tc.space, f.call)
			var re *rpc.Error
			if !errors.As(err, &re) {
				t.Fatalf("err = %v, want *rpc.Error", err)
			}
			if re.Code != tc.wantCode {
				t.Fatalf("code = %q, want %q", re.Code, tc.wantCode)
			}
			if sessionexec.MaybeDelivered(err) {
				t.Fatalf("refusal must mark delivered=none so callers may retry safely: %s", re.Data)
			}
			var data struct {
				Delivered string   `json:"delivered"`
				Retryable bool     `json:"retryable"`
				Reason    string   `json:"reason"`
				Missing   []string `json:"missing"`
			}
			if err := json.Unmarshal(re.Data, &data); err != nil {
				t.Fatalf("unmarshal rpc.Error.Data: %v", err)
			}
			if data.Delivered != "none" || data.Retryable != tc.wantRetry || data.Reason != tc.wantReason {
				t.Fatalf("data = %+v, want delivered=none retryable=%v reason=%q", data, tc.wantRetry, tc.wantReason)
			}
			if tc.wantMissing && len(data.Missing) == 0 {
				t.Fatalf("expected non-empty missing tools list, got %+v", data)
			}
			if len(f.reconnectArgs) != tc.wantReconn {
				t.Fatalf("reconnect attempts = %d, want %d", len(f.reconnectArgs), tc.wantReconn)
			}
			if len(events) == 0 || !strings.Contains(events[0], "event=persona_mcp_unavailable runtime=claude") {
				t.Fatalf("expected structured unavailability event, got %v", events)
			}
		})
	}
}

func TestClaudeStartupTimeoutUnderHighLoadRefusesRetryable(t *testing.T) {
	for name, payload := range map[string]json.RawMessage{
		"pending_forever": claudeStatusPayload("pending", ""),
		"absent_forever":  json.RawMessage(`{"mcpServers":[]}`),
	} {
		t.Run(name, func(t *testing.T) {
			var events []string
			f := &fakeClaudeControl{statuses: []json.RawMessage{payload}}
			s := &ClaudeStartup{
				wait:         60 * time.Millisecond,
				reloadWait:   60 * time.Millisecond,
				pollInterval: 10 * time.Millisecond,
			}
			s.Arm(func(format string, args ...any) {
				events = append(events, fmt.Sprintf(format, args...))
			})
			err := s.EnsureReady(context.Background(), false, f.call)
			var re *rpc.Error
			if !errors.As(err, &re) {
				t.Fatalf("err = %v, want *rpc.Error", err)
			}
			if re.Code != "persona_tools_startup_timeout" {
				t.Fatalf("code = %q, want persona_tools_startup_timeout", re.Code)
			}
			var data struct {
				Delivered string `json:"delivered"`
				Retryable bool   `json:"retryable"`
				Reason    string `json:"reason"`
			}
			if err := json.Unmarshal(re.Data, &data); err != nil {
				t.Fatalf("unmarshal rpc.Error.Data: %v", err)
			}
			if data.Delivered != "none" || !data.Retryable || data.Reason != "startup_timeout" {
				t.Fatalf("data = %+v, want delivered=none retryable=true reason=startup_timeout", data)
			}
			if len(events) == 0 || !strings.Contains(events[0], "reason=startup_timeout") {
				t.Fatalf("expected startup_timeout event, got %v", events)
			}
		})
	}
}

func TestClaudeStartupLegacyCLIFallsThroughUnverified(t *testing.T) {
	for name, f := range map[string]*fakeClaudeControl{
		"control_unsupported": {
			statusErr: &rpc.Error{Code: "assistant_control_failed", Message: "unknown control subtype"},
		},
		"empty_response_payload": {
			statuses: []json.RawMessage{json.RawMessage(`{}`)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var events []string
			s := armedClaude(&events)
			if err := s.EnsureReady(context.Background(), false, f.call); err != nil {
				t.Fatalf("legacy CLI should fall through unverified: %v", err)
			}
			if len(events) != 1 || !strings.Contains(events[0], "event=persona_mcp_unverified runtime=claude space=false reason=legacy_cli") {
				t.Fatalf("events = %v, want legacy_cli unverified log", events)
			}
		})
	}
}

func TestClaudeStartupPreservesProcessEOFAndParentCancel(t *testing.T) {
	var events []string
	f := &fakeClaudeControl{statusErr: io.EOF}
	if err := armedClaude(&events).EnsureReady(context.Background(), false, f.call); !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want io.EOF", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f2 := &fakeClaudeControl{statuses: []json.RawMessage{claudeStatusPayload("pending", "")}}
	if err := armedClaude(&events).EnsureReady(ctx, false, f2.call); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestObserveStartNonSpaceZeroPersonaToolsProducesNotice(t *testing.T) {
	var g MissingGuard
	var events []string
	logf := func(format string, args ...any) { events = append(events, fmt.Sprintf(format, args...)) }

	if notice := g.ObserveStart("non-space-zero", []string{"Bash", "Read"}, true, false, logf); notice == "" {
		t.Fatal("eligible non-Space start with 0 Persona MCP tools must produce a non-empty notice")
	}
	if !g.RebuildPending("non-space-zero") {
		t.Fatal("eligible non-Space start with 0 Persona MCP tools must mark process for rebuild")
	}
	joined := strings.Join(events, "\n")
	if !strings.Contains(joined, "event=missing_persona_mcp persona_tools=0") || !strings.Contains(joined, "event=persona_mcp_unavailable runtime=claude space=false") {
		t.Fatalf("unexpected logs:\n%s", joined)
	}

	// Non-eligible sessions (guest, tool-disabled, legacy) must stay silent.
	events = nil
	if notice := g.ObserveStart("disabled-session", []string{}, false, false, logf); notice != "" || len(events) != 0 {
		t.Fatalf("ineligible session must stay silent: notice=%q events=%v", notice, events)
	}

	// Healthy non-Space start with at least one Persona MCP tool must stay silent.
	if notice := g.ObserveStart("healthy-non-space", []string{"Bash", "mcp__persona__kb_search"}, true, false, logf); notice != "" || len(events) != 0 {
		t.Fatalf("healthy session must stay silent: notice=%q events=%v", notice, events)
	}
}

func TestClaudeStartupControlRefusals(t *testing.T) {
	for _, message := range []string{"unsupported", "Unsupported control request: mcp_status", "UNKNOWN control subtype",
		"Unrecognized subtype", "mcp_status is not supported", "mcp_status not implemented"} {
		t.Run(message, func(t *testing.T) {
			if !isClaudeControlUnsupported(&rpc.Error{Code: "assistant_control_failed", Message: message}) {
				t.Fatal("expected an unsupported control")
			}
		})
	}
	for _, message := range []string{"", "Permission denied", "Unknown server", "Connection failed",
		"mcp_status failed: unknown server", "Unsupported authentication method"} {
		t.Run(message, func(t *testing.T) {
			var events []string
			s := armedClaude(&events)
			f := &fakeClaudeControl{statusErr: fmt.Errorf("wrapped: %w", &rpc.Error{Code: "assistant_control_failed", Message: message})}
			err := s.EnsureReady(context.Background(), false, f.call)
			var re *rpc.Error
			var data struct{ Retryable bool }
			if !errors.As(err, &re) || re.Code != "persona_tools_startup_failed" || !sessionexec.ConfirmedNotDelivered(err) ||
				json.Unmarshal(re.Data, &data) != nil || !data.Retryable {
				t.Fatalf("want a retryable pre-delivery failure, got %#v", err)
			}
			if len(events) != 1 || !strings.Contains(events[0], fmt.Sprintf("detail=%q", message)) {
				t.Fatalf("expected the original failure detail, got %v", events)
			}
			f.statusErr = nil
			f.statuses = []json.RawMessage{claudeStatusPayload("connected", "", "kb_search")}
			if err := s.EnsureReady(context.Background(), false, f.call); err != nil || len(f.calls) != 2 {
				t.Fatalf("refusal must not cache readiness: calls=%v err=%v", f.calls, err)
			}
		})
	}
	if isClaudeControlUnsupported(&rpc.Error{Code: "other", Message: "unknown control subtype"}) {
		t.Fatal("an unrelated error cannot prove a legacy CLI")
	}
}

func TestClaudeStartupReconnectSharesDeadline(t *testing.T) {
	for _, stalled := range []bool{false, true} {
		t.Run(fmt.Sprintf("stalled=%t", stalled), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var s ClaudeStartup
				s.Arm(nil)
				start := time.Now()
				var reloadDeadline time.Time
				calls := 0
				err := s.Await(context.Background(), false, func(ctx context.Context, req map[string]any) (json.RawMessage, error) {
					calls++
					deadline, ok := ctx.Deadline()
					if !ok {
						t.Fatal("missing control deadline")
					}
					switch calls {
					case 1:
						if deadline.Sub(start) != 65*time.Second {
							t.Fatalf("initial budget = %v", deadline.Sub(start))
						}
						<-time.After(time.Until(deadline) - time.Second)
						return claudeStatusPayload("failed", "old failure"), nil
					case 2:
						if req["subtype"] != "mcp_reconnect" || time.Until(deadline) != 45*time.Second {
							t.Fatalf("reconnect request = %v, budget = %v", req, time.Until(deadline))
						}
						reloadDeadline = deadline
						if stalled {
							<-ctx.Done()
							return nil, ctx.Err()
						}
						<-time.After(time.Until(deadline) - time.Second)
						return nil, nil
					default:
						if stalled || req["subtype"] != "mcp_status" || !deadline.Equal(reloadDeadline) {
							t.Fatalf("unexpected post-reconnect request %v, deadline %v", req, deadline)
						}
						return claudeStatusPayload("pending", ""), nil
					}
				})
				var u *Unavailable
				if !errors.As(err, &u) || u.reason != "startup_timeout" || strings.Contains(u.detail, "old failure") {
					t.Fatalf("want timeout without stale detail, got %v", err)
				}
				if !time.Now().Equal(reloadDeadline) || time.Since(start) > 110*time.Second {
					t.Fatalf("elapsed = %v, recovery deadline = %v", time.Since(start), reloadDeadline)
				}
			})
		})
	}
}

func TestObserveStartWithoutLogger(t *testing.T) {
	var guard MissingGuard
	for id, tools := range map[string][]string{"empty": {"Bash"}, "partial": {"mcp__persona__kb_search"}} {
		if guard.ObserveStart(id, tools, true, true, nil) == "" || !guard.RebuildPending(id) {
			t.Fatalf("missing notice or rebuild for %s", id)
		}
	}
}
