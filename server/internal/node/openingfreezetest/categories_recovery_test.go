//go:build !windows

package openingfreezetest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestRestartRecoveryPreservesCategoriesAndAllowsSendWithBackgroundTasks verifies end-to-end through the real Node RPC
// boundary (#42723):
//   - When a node restarts and recovers a conversation with lost background tasks (state.load ->
//     recoverAssistantTasksAfterConfig -> recoverAssistantSend -> recoveryExecution -> assistant.model), the recovered
//     process receives PERSONA_CATEGORIES from assistant.model (or fails closed with PERSONA_CATEGORIES unset when
//     assistant.model returns categories_unknown: true, empty {}, or is unavailable).
//   - While the recovered process re-attaches and runs a background task (Monitor / task_started), a subsequent normal
//     assistant.send carrying categories: ["health"] is delivered onto the live process instead of being refused with
//     assistant_categories_background_tasks.
func TestRestartRecoveryPreservesCategoriesAndAllowsSendWithBackgroundTasks(t *testing.T) {
	for _, tc := range []struct {
		name         string
		modelReply   map[string]any
		wantEnvLine  string // "SET:<val>" or "UNSET"
		followUpCats []string
	}{
		{
			name:         "assistant.model attests health categories",
			modelReply:   map[string]any{"launcher": "claude", "origin_known": true, "categories": []string{"health"}},
			wantEnvLine:  "SET:health",
			followUpCats: []string{"health"},
		},
		{
			name:         "assistant.model attests categories_unknown",
			modelReply:   map[string]any{"launcher": "claude", "origin_known": true, "categories_unknown": true},
			wantEnvLine:  "UNSET",
			followUpCats: []string{"health"},
		},
		{
			name:         "assistant.model empty scope reply fails closed",
			modelReply:   map[string]any{},
			wantEnvLine:  "UNSET",
			followUpCats: []string{"health"},
		},
		{
			name:         "assistant.model unavailable fails closed",
			modelReply:   nil,
			wantEnvLine:  "UNSET",
			followUpCats: []string{"health"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, err := os.MkdirTemp("/tmp", "cat-rec-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(home) })
			setupIsolatedEnv(t, home)

			binDir := filepath.Join(home, "bin")
			outDir := filepath.Join(home, "out")
			cwd := identity.AssistantDir(home)
			for _, d := range []string{binDir, outDir, cwd} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
			t.Setenv("OUT_DIR", outDir)

			// Fake claude records PERSONA_CATEGORIES and PID on startup, emits a background task_started on the
			// recovered turn (simulating re-attaching a Monitor task), and records every received user message.
			fakeClaude := `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "--version" ] || [ "$arg" = "-v" ]; then
    printf '2.1.332 (Claude Code)\n'
    exit 0
  fi
done
sid=""
prev=""
for arg in "$@"; do
  case "$prev" in
    --session-id|--resume) sid="$arg"; prev="" ;;
    *)
      case "$arg" in
        --session-id|--resume) prev="$arg" ;;
      esac
      ;;
  esac
done
if [ "${PERSONA_CATEGORIES+x}" = "x" ]; then
  printf 'SET:%s\n' "$PERSONA_CATEGORIES" >> "$OUT_DIR/categories.log"
else
  printf 'UNSET\n' >> "$OUT_DIR/categories.log"
fi
printf '%s\n' "$$" >> "$OUT_DIR/pids.log"
printf '{"type":"system","subtype":"init","session_id":"%s","claude_code_version":"2.1.332"}\n' "$sid"
turn=0
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      req=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$req"
      ;;
    *'"type":"user"'*)
      turn=$((turn + 1))
      printf '%s\n' "$line" >> "$OUT_DIR/stdin.log"
      if [ "$turn" = "1" ]; then
        printf '{"type":"system","subtype":"task_started","task_id":"mon-1","task_type":"local_agent","description":"Monitor background task","is_backgrounded":true}\n'
      fi
      printf '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"%s"}\n' "$sid"
      ;;
  esac
done
`
			if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(fakeClaude), 0o700); err != nil {
				t.Fatal(err)
			}

			const sid = "11111111-1111-4111-8111-111111111123"
			// Seed a prior Claude transcript on disk so --resume succeeds after node restart.
			projDir := filepath.Join(home, ".claude", "projects", "test-proj")
			if err := os.MkdirAll(projDir, 0o700); err != nil {
				t.Fatal(err)
			}
			transcriptPath := filepath.Join(projDir, sid+".jsonl")
			if err := os.WriteFile(transcriptPath, []byte(`{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"earlier health turn"}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			stateJSON, err := json.Marshal(map[string]any{
				"launcher":     "claude",
				"cwd":          cwd,
				"app_mode":     "default",
				"origin_known": true,
				"tasks":        []string{"Monitor background task"},
			})
			if err != nil {
				t.Fatal(err)
			}

			store := newHubStore()
			store.setState(sid, stateJSON)
			store.mu.Lock()
			store.modelReply = tc.modelReply
			store.mu.Unlock()

			// Gate assistant.model until assistant.prepare has registered the directory's general default
			// categories ([] -> PERSONA_CATEGORIES=). That deterministically reproduces the production trap
			// where an unattested recovery would inherit "" (general) from the prepared directory.
			prepDone := make(chan struct{})
			store.mu.Lock()
			store.modelGate = prepDone
			store.mu.Unlock()
			h := startNodeHarness(t, store, false, nil)
			if err := h.call("assistant.prepare", map[string]any{
				"dir":        ".persona/assistant",
				"claude_md":  "# General assistant dir",
				"categories": []string{},
			}, nil); err != nil {
				t.Fatalf("assistant.prepare: %v", err)
			}
			close(prepDone)

			// Wait for autonomous lost-task recovery to start the process and finish its recovery turn.
			waitUntil(t, 15*time.Second, "recovered process started and wrote categories", func() bool {
				b, err := os.ReadFile(filepath.Join(outDir, "categories.log"))
				return err == nil && strings.TrimSpace(string(b)) != ""
			})
			// Wait until the recovered process reports its re-attached background task.
			waitUntil(t, 10*time.Second, "recovered process reports running background task", func() bool {
				var list struct {
					Sessions []proto.Session `json:"sessions"`
				}
				if err := h.call("sessions.list", struct{}{}, &list); err != nil {
					return false
				}
				for _, s := range list.Sessions {
					if s.SessionID == sid {
						return len(s.Background) > 0 && (s.Status == proto.StatusIdle || s.Status == proto.StatusDone)
					}
				}
				return false
			})

			gotEnvBytes, err := os.ReadFile(filepath.Join(outDir, "categories.log"))
			if err != nil {
				t.Fatalf("read categories.log: %v", err)
			}
			gotEnv := strings.TrimSpace(string(gotEnvBytes))
			if gotEnv != tc.wantEnvLine {
				t.Fatalf("recovered process PERSONA_CATEGORIES = %q, want %q", gotEnv, tc.wantEnvLine)
			}
			pidsBefore, err := os.ReadFile(filepath.Join(outDir, "pids.log"))
			if err != nil {
				t.Fatalf("read pids.log: %v", err)
			}

			// Normal user assistant.send arrives carrying categories: ["health"] while the Monitor background task runs.
			// Must succeed on the SAME recovered process and NOT fail with assistant_categories_background_tasks.
			if err := h.call("assistant.send", map[string]any{
				"session_id":   sid,
				"cwd":          cwd,
				"launcher":     "claude",
				"text":         "normal follow-up during monitor",
				"origin_known": true,
				"categories":   tc.followUpCats,
			}, nil); err != nil {
				t.Fatalf("follow-up assistant.send while background task runs was refused: %v", err)
			}

			waitUntil(t, 10*time.Second, "follow-up message delivered to recovered process", func() bool {
				b, err := os.ReadFile(filepath.Join(outDir, "stdin.log"))
				return err == nil && strings.Contains(string(b), "normal follow-up during monitor")
			})
			pidsAfter, err := os.ReadFile(filepath.Join(outDir, "pids.log"))
			if err != nil {
				t.Fatalf("read pids.log after follow-up: %v", err)
			}
			if string(pidsAfter) != string(pidsBefore) {
				t.Fatalf("follow-up assistant.send restarted the recovered process: pids before=%q after=%q", string(pidsBefore), string(pidsAfter))
			}
		})
	}
}

// TestColdCompactionPreservesOrFailsClosedCategories verifies that cold assistant.compact queries assistant.model,
// applies attested categories to the spawned compaction process, and fails closed (PERSONA_CATEGORIES unset) when
// assistant.model does not attest categories.
func TestColdCompactionPreservesOrFailsClosedCategories(t *testing.T) {
	for _, tc := range []struct {
		name        string
		modelReply  map[string]any
		wantEnvLine string
	}{
		{
			name:        "attested health categories",
			modelReply:  map[string]any{"launcher": "claude", "origin_known": true, "categories": []string{"health"}},
			wantEnvLine: "SET:health",
		},
		{
			name:        "attested explicit general categories",
			modelReply:  map[string]any{"launcher": "claude", "origin_known": true, "categories": []string{}},
			wantEnvLine: "SET:",
		},
		{
			name:        "attested categories_unknown",
			modelReply:  map[string]any{"launcher": "claude", "origin_known": true, "categories_unknown": true},
			wantEnvLine: "UNSET",
		},
		{
			name:        "unavailable assistant.model fails closed",
			modelReply:  nil,
			wantEnvLine: "UNSET",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, err := os.MkdirTemp("/tmp", "cat-cmp-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(home) })
			setupIsolatedEnv(t, home)

			binDir := filepath.Join(home, "bin")
			outDir := filepath.Join(home, "out")
			cwd := identity.AssistantDir(home)
			for _, d := range []string{binDir, outDir, cwd} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
			t.Setenv("OUT_DIR", outDir)

			fakeClaude := `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "--version" ] || [ "$arg" = "-v" ]; then
    printf '2.1.332 (Claude Code)\n'
    exit 0
  fi
done
sid=""
prev=""
for arg in "$@"; do
  case "$prev" in
    --session-id|--resume) sid="$arg"; prev="" ;;
    *)
      case "$arg" in
        --session-id|--resume) prev="$arg" ;;
      esac
      ;;
  esac
done
if [ "${PERSONA_CATEGORIES+x}" = "x" ]; then
  printf 'SET:%s\n' "$PERSONA_CATEGORIES" >> "$OUT_DIR/categories.log"
else
  printf 'UNSET\n' >> "$OUT_DIR/categories.log"
fi
printf '{"type":"system","subtype":"init","session_id":"%s","claude_code_version":"2.1.332"}\n' "$sid"
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      req=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$req"
      ;;
    *'"type":"user"'*)
      printf '{"type":"system","subtype":"compact_boundary","compact_metadata":{"post_tokens":100}}\n'
      printf '{"type":"result","subtype":"success","is_error":false,"result":"compacted","session_id":"%s"}\n' "$sid"
      ;;
  esac
done
`
			if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(fakeClaude), 0o700); err != nil {
				t.Fatal(err)
			}

			const sid = "11111111-1111-4111-8111-111111111124"
			projDir := filepath.Join(home, ".claude", "projects", "test-proj")
			if err := os.MkdirAll(projDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(projDir, sid+".jsonl"), []byte(`{"type":"user","cwd":"`+cwd+`","message":{"role":"user","content":"earlier turn"}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			stateJSON, err := json.Marshal(map[string]any{
				"launcher":     "claude",
				"cwd":          cwd,
				"app_mode":     "default",
				"origin_known": true,
			})
			if err != nil {
				t.Fatal(err)
			}
			store := newHubStore()
			store.setState(sid, stateJSON)
			store.mu.Lock()
			store.modelReply = tc.modelReply
			store.mu.Unlock()

			h := startNodeHarness(t, store, false, nil)
			if err := h.call("assistant.prepare", map[string]any{
				"dir":        ".persona/assistant",
				"claude_md":  "# General assistant dir",
				"categories": []string{},
			}, nil); err != nil {
				t.Fatalf("assistant.prepare: %v", err)
			}
			if err := h.call("assistant.compact", map[string]any{
				"session_id": sid,
			}, nil); err != nil {
				t.Fatalf("assistant.compact: %v", err)
			}
			waitUntil(t, 10*time.Second, "cold compaction wrote categories", func() bool {
				b, err := os.ReadFile(filepath.Join(outDir, "categories.log"))
				return err == nil && strings.TrimSpace(string(b)) != ""
			})
			gotEnvBytes, err := os.ReadFile(filepath.Join(outDir, "categories.log"))
			if err != nil {
				t.Fatalf("read categories.log: %v", err)
			}
			if got := strings.TrimSpace(string(gotEnvBytes)); got != tc.wantEnvLine {
				t.Fatalf("cold compaction PERSONA_CATEGORIES = %q, want %q", got, tc.wantEnvLine)
			}
		})
	}
}
