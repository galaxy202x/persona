//go:build !windows

package planstarttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

func writeMCPStatusFakeClaude(t *testing.T, h *visitorNodeHarness, stateDir, mode string) {
	t.Helper()
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then echo '2.1.325 (Claude Code)'; exit 0; fi
if [ "$1" != "-p" ]; then echo '2.1.325 (Claude Code)'; exit 0; fi
sid="00000000-0000-4000-8000-000000000000"
prev=""
for a in "$@"; do
  if [ "$prev" = "--session-id" ] || [ "$prev" = "--resume" ]; then sid="$a"; fi
  prev="$a"
done
STATE_DIR="` + stateDir + `"
MODE="` + mode + `"
if [ -f "$STATE_DIR/recovered" ]; then MODE=healthy; fi
printf '%s\n' "$$" >> "$STATE_DIR/starts"
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      req_id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      case "$line" in
        *'"subtype":"mcp_status"'*)
          printf '%s\n' "mcp_status" >> "$STATE_DIR/controls"
          case "$MODE" in
            zero_tools)
              printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{"mcpServers":[{"name":"persona","status":"connected","tools":[]}]}}}\n' "$req_id"
              ;;
            fail_then_recover)
              if [ -f "$STATE_DIR/reconnected" ]; then
                printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{"mcpServers":[{"name":"persona","status":"connected","tools":[{"name":"kb_search"}]}]}}}\n' "$req_id"
              else
                printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{"mcpServers":[{"name":"persona","status":"failed","error":"Connection closed","tools":[]}]}}}\n' "$req_id"
              fi
              ;;
            space_partial)
              printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{"mcpServers":[{"name":"persona","status":"connected","tools":[{"name":"kb_search"}]}]}}}\n' "$req_id"
              ;;
            healthy)
              printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{"mcpServers":[{"name":"persona","status":"connected","tools":[{"name":"kb_search"},{"name":"kb_get"},{"name":"decisions_query"}]}]}}}\n' "$req_id"
              ;;
          esac
          ;;
        *'"subtype":"mcp_reconnect"'*)
          printf '%s\n' "mcp_reconnect" >> "$STATE_DIR/controls"
          case "$MODE" in
            fail_then_recover)
              : > "$STATE_DIR/reconnected"
              printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$req_id"
              ;;
            *)
              printf '{"type":"control_response","response":{"subtype":"error","request_id":"%s","error":"reconnect failed"}}\n' "$req_id"
              ;;
          esac
          ;;
        *)
          printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$req_id"
          ;;
      esac
      ;;
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$STATE_DIR/delivered-users"
      printf '{"type":"system","subtype":"init","session_id":"%s","claude_code_version":"2.1.325","permissionMode":"default","tools":["Bash","mcp__persona__kb_search"]}\n' "$sid"
      printf '{"type":"assistant","session_id":"%s","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}\n' "$sid"
      printf '{"type":"result","subtype":"success","session_id":"%s","is_error":false,"result":"ok"}\n' "$sid"
      ;;
  esac
done
`
	if err := os.WriteFile(filepath.Join(h.home, ".local", "bin", "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeMCPStartupFailClosedAndRecoveryEndToEnd(t *testing.T) {
	t.Run("zero_mcp_tools_refuses_before_user_delivery", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		stateDir := t.TempDir()
		writeMCPStatusFakeClaude(t, h, stateDir, "zero_tools")

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var out map[string]any
		req := map[string]any{
			"cwd":            h.cwd,
			"launcher":       "claude",
			"new_session_id": "00000000-0000-4000-8000-000000000042",
			"client_msg_id":  "retry-first-turn",
			"text":           "deliver once tools are ready",
		}
		err := h.peer.Call(ctx, "assistant.send", req, &out)
		var re *rpc.Error
		if !errors.As(err, &re) {
			t.Fatalf("assistant.send err = %v, want *rpc.Error", err)
		}
		if re.Code != "persona_tools_startup_failed" {
			t.Fatalf("rpc error code = %q, want persona_tools_startup_failed (msg=%q)", re.Code, re.Message)
		}
		var data struct {
			Delivered string `json:"delivered"`
			Retryable bool   `json:"retryable"`
			Reason    string `json:"reason"`
		}
		if uerr := json.Unmarshal(re.Data, &data); uerr != nil {
			t.Fatalf("unmarshal rpc.Error.Data: %v", uerr)
		}
		if data.Delivered != "none" || !data.Retryable || data.Reason != "startup_failed" {
			t.Fatalf("error data = %+v, want delivered=none retryable=true reason=startup_failed", data)
		}
		if _, statErr := os.Stat(filepath.Join(stateDir, "delivered-users")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("user message must NOT be delivered when Persona MCP has 0 tools")
		}
		starts, err := os.ReadFile(filepath.Join(stateDir, "starts"))
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(starts)))
		if err != nil || pid <= 0 {
			t.Fatalf("expected one process, got %q", starts)
		}
		waitUntil(t, "refused process exit", func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
		if err := os.WriteFile(filepath.Join(stateDir, "recovered"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := h.peer.Call(ctx, "assistant.send", req, &out); err != nil {
			t.Fatalf("same message should succeed on a new process: %v", err)
		}
		waitUntil(t, "recovered delivery", func() bool {
			delivered, _ := os.ReadFile(filepath.Join(stateDir, "delivered-users"))
			return strings.Contains(string(delivered), req["text"].(string))
		})
		delivered, err := os.ReadFile(filepath.Join(stateDir, "delivered-users"))
		if err != nil || strings.Count(string(delivered), `"type":"user"`) != 1 {
			t.Fatalf("expected one delivery across both sends, got %q, err=%v", delivered, err)
		}
		controls, err := os.ReadFile(filepath.Join(stateDir, "controls"))
		if err != nil || string(controls) != "mcp_status\nmcp_reconnect\nmcp_status\n" {
			t.Fatalf("expected a fresh status check on retry, got %q, err=%v", controls, err)
		}
	})

	t.Run("failed_mcp_recovers_via_reconnect_and_delivers", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		stateDir := t.TempDir()
		writeMCPStatusFakeClaude(t, h, stateDir, "fail_then_recover")

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var out map[string]any
		if err := h.peer.Call(ctx, "assistant.send", map[string]any{
			"cwd":      h.cwd,
			"launcher": "claude",
			"text":     "deliver after reconnect recovery",
		}, &out); err != nil {
			t.Fatalf("assistant.send should succeed after mcp_reconnect recovery: %v", err)
		}
		controls, err := os.ReadFile(filepath.Join(stateDir, "controls"))
		if err != nil {
			t.Fatalf("read controls: %v", err)
		}
		if !strings.Contains(string(controls), "mcp_reconnect") {
			t.Fatalf("expected mcp_reconnect in control log, got:\n%s", controls)
		}
		delivered, err := os.ReadFile(filepath.Join(stateDir, "delivered-users"))
		if err != nil || !strings.Contains(string(delivered), "deliver after reconnect recovery") {
			t.Fatalf("expected user input delivery after reconnect, err=%v data=%q", err, delivered)
		}
	})

	t.Run("space_missing_required_tools_refuses_deterministically", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		spaceCwd := filepath.Join(h.dir, "health")
		if err := os.MkdirAll(spaceCwd, 0o700); err != nil {
			t.Fatal(err)
		}
		stateDir := t.TempDir()
		writeMCPStatusFakeClaude(t, h, stateDir, "space_partial")

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var out map[string]any
		err := h.peer.Call(ctx, "assistant.send", map[string]any{
			"cwd":      spaceCwd,
			"launcher": "claude",
			"text":     "space turn missing required tools",
		}, &out)
		var re *rpc.Error
		if !errors.As(err, &re) {
			t.Fatalf("assistant.send err = %v, want *rpc.Error", err)
		}
		if re.Code != "persona_tools_missing_tools" {
			t.Fatalf("rpc error code = %q, want persona_tools_missing_tools", re.Code)
		}
		var data struct {
			Delivered string   `json:"delivered"`
			Retryable bool     `json:"retryable"`
			Reason    string   `json:"reason"`
			Missing   []string `json:"missing"`
		}
		if uerr := json.Unmarshal(re.Data, &data); uerr != nil {
			t.Fatalf("unmarshal rpc.Error.Data: %v", uerr)
		}
		if data.Delivered != "none" || data.Retryable || data.Reason != "missing_tools" || len(data.Missing) == 0 {
			t.Fatalf("error data = %+v, want deterministic missing_tools refusal", data)
		}
		if _, statErr := os.Stat(filepath.Join(stateDir, "delivered-users")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("space user message must NOT be delivered when required Space tools are missing")
		}
	})

	t.Run("guest_session_without_persona_mcp_is_not_blocked", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		stateDir := t.TempDir()
		writeMCPStatusFakeClaude(t, h, stateDir, "zero_tools")

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var out map[string]any
		if err := h.peer.Call(ctx, "assistant.send", map[string]any{
			"cwd":      h.cwd,
			"launcher": "claude",
			"guest":    map[string]any{"tools": []string{"lark_agent_reply"}},
			"text":     "guest session must not require persona mcp",
		}, &out); err != nil {
			t.Fatalf("guest session should not be blocked by Persona MCP startup gate: %v", err)
		}
		if controls, err := os.ReadFile(filepath.Join(stateDir, "controls")); err == nil && strings.Contains(string(controls), "mcp_status") {
			t.Fatalf("guest session must not poll mcp_status, got controls:\n%s", controls)
		}
		delivered, err := os.ReadFile(filepath.Join(stateDir, "delivered-users"))
		if err != nil || !strings.Contains(string(delivered), "guest session must not require persona mcp") {
			t.Fatalf("expected guest message delivery, err=%v data=%q", err, delivered)
		}
	})

	t.Run("healthy_tool_injection_passes_first_try", func(t *testing.T) {
		h := newVisitorNodeHarness(t, "", nil)
		stateDir := t.TempDir()
		writeMCPStatusFakeClaude(t, h, stateDir, "healthy")

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var out map[string]any
		if err := h.peer.Call(ctx, "assistant.send", map[string]any{
			"cwd":      h.cwd,
			"launcher": "claude",
			"text":     "healthy session proceeds immediately",
		}, &out); err != nil {
			t.Fatalf("healthy session failed: %v", err)
		}
		delivered, err := os.ReadFile(filepath.Join(stateDir, "delivered-users"))
		if err != nil || !strings.Contains(string(delivered), "healthy session proceeds immediately") {
			t.Fatalf("expected healthy message delivery, err=%v data=%q", err, delivered)
		}
	})
}
