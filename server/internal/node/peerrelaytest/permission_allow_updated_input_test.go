//go:build !windows

package peerrelaytest_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func permHookReplyDecision(t *testing.T, reply gateReply) map[string]any {
	t.Helper()
	var out struct {
		Hook struct {
			Event    string         `json:"hookEventName"`
			Decision map[string]any `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(reply.Output, &out); err != nil {
		t.Fatalf("unmarshal PermissionRequest output %s: %v", reply.Output, err)
	}
	if out.Hook.Event != "PermissionRequest" {
		t.Fatalf("hookEventName = %q, want PermissionRequest (%s)", out.Hook.Event, reply.Output)
	}
	return out.Hook.Decision
}

func sendPermHook(t *testing.T, sid, cwd, permMode, tool, toolUseID, attempt string, toolInput map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"session_id":      sid,
		"cwd":             cwd,
		"permission_mode": permMode,
		"hook_event_name": "PermissionRequest",
		"tool_name":       tool,
		"tool_use_id":     toolUseID,
		"tool_input":      toolInput,
	})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	reply := openGateCall(t, nodeclient.Request{
		Kind:      "hook",
		Input:     raw,
		Attempt:   attempt,
		CreatedAt: &at,
	}).wait(t)
	return permHookReplyDecision(t, reply)
}

// Regression for #43204: ordinary PermissionRequest allows (one-shot allow, always-allow,
// ordinary MCP, folded meta-tool + fold grant, and assistant auto-allow) must omit
// redundant updatedInput so Claude Code 2.1.353+ does not re-run safetyCheck/dangerousRemoval
// and reject the approved call. ExitPlanMode and AskUserQuestion retain updatedInput.
func TestPermissionRequestAllowOmitsRedundantUpdatedInput(t *testing.T) {
	const (
		agentSID     = "11111111-1111-4111-8111-111111114320"
		assistantSID = "22222222-2222-4222-8222-222222224320"
	)

	t.Run("ordinary Bash, MCP, folded meta-tool, ExitPlanMode, and AskUserQuestion", func(t *testing.T) {
		var nextRes func(proto.Interaction) proto.Resolution
		h := startTaintNode(t, "", nil, func(h *taintNodeHarness) {
			h.answer = func(_ context.Context, ix proto.Interaction) (any, error) {
				return nextRes(ix), nil
			}
		})

		// 1. Ordinary Bash one-shot allow and Always allow omit updatedInput.
		for _, tc := range []struct {
			name   string
			always bool
			att    string
		}{
			{"one-shot", false, "a-bash-1"},
			{"always", true, "a-bash-2"},
		} {
			yes := true
			nextRes = func(proto.Interaction) proto.Resolution {
				return proto.Resolution{Allow: &yes, Always: tc.always}
			}
			d := sendPermHook(t, agentSID, bashGateCwd, "bypassPermissions", "Bash", "toolu_bash_"+tc.name, tc.att,
				map[string]any{"command": `x='PROBE_OK'; for i in ${(f)x}; do echo "$i"; done`})
			if d["behavior"] != "allow" {
				t.Fatalf("%s: behavior = %v, want allow", tc.name, d["behavior"])
			}
			if _, ok := d["updatedInput"]; ok {
				t.Fatalf("%s: ordinary Bash allow must omit redundant updatedInput: %v", tc.name, d)
			}
			_, hasPerms := d["updatedPermissions"]
			if hasPerms != tc.always {
				t.Fatalf("%s: updatedPermissions present = %v, want %v (%v)", tc.name, hasPerms, tc.always, d)
			}
		}

		// 2. Plain MCP tool and folded meta-tool (card + fold grant hit) omit updatedInput.
		yes := true
		nextRes = func(proto.Interaction) proto.Resolution {
			return proto.Resolution{Allow: &yes, Always: true}
		}
		dPlain := sendPermHook(t, agentSID, bashGateCwd, "default", "mcp__probe__echo_msg", "toolu_mcp_1", "a-mcp-1",
			map[string]any{"text": "hello"})
		if dPlain["behavior"] != "allow" || dPlain["updatedInput"] != nil || dPlain["updatedPermissions"] == nil {
			t.Fatalf("plain MCP always-allow = %v, want allow + updatedPermissions without updatedInput", dPlain)
		}

		foldTool := "mcp__persona__" + compat.FoldCallTool
		h.mu.Lock()
		beforeCards := len(h.interactions)
		h.mu.Unlock()
		dFold1 := sendPermHook(t, agentSID, bashGateCwd, "default", foldTool, "toolu_fold_1", "a-fold-1",
			map[string]any{"name": "todo_list", "arguments": map[string]any{"limit": 3}})
		if dFold1["behavior"] != "allow" || dFold1["updatedInput"] != nil || dFold1["updatedPermissions"] != nil {
			t.Fatalf("first folded allow = %v, want bare allow without updatedInput or updatedPermissions", dFold1)
		}
		dFold2 := sendPermHook(t, agentSID, bashGateCwd, "default", foldTool, "toolu_fold_2", "a-fold-2",
			map[string]any{"name": "todo_list", "arguments": map[string]any{"limit": 5}})
		if dFold2["behavior"] != "allow" || dFold2["updatedInput"] != nil || dFold2["updatedPermissions"] != nil {
			t.Fatalf("fold grant-hit allow = %v, want bare allow without updatedInput or updatedPermissions", dFold2)
		}
		h.mu.Lock()
		newCards := len(h.interactions) - beforeCards
		h.mu.Unlock()
		if newCards != 1 {
			t.Fatalf("folded tool created %d cards across initial + grant hit, want 1", newCards)
		}

		// 3. ExitPlanMode and AskUserQuestion retain updatedInput.
		nextRes = func(ix proto.Interaction) proto.Resolution {
			switch ix.Kind {
			case proto.IxPlan:
				return proto.Resolution{Approve: &yes, Mode: "acceptEdits"}
			case proto.IxQuestion:
				return proto.Resolution{Answers: map[string]string{"Pick one?": "Alpha"}}
			default:
				t.Errorf("unexpected interaction kind: %s", ix.Kind)
				return proto.Resolution{}
			}
		}
		dPlan := sendPermHook(t, agentSID, bashGateCwd, "plan", "ExitPlanMode", "toolu_plan_1", "a-plan-1",
			map[string]any{"plan": "Ship it"})
		planUpdated, _ := dPlan["updatedInput"].(map[string]any)
		if dPlan["behavior"] != "allow" || planUpdated["plan"] != "Ship it" || dPlan["updatedPermissions"] == nil {
			t.Fatalf("ExitPlanMode allow lost updatedInput or setMode: %v", dPlan)
		}

		dAsk := sendPermHook(t, agentSID, bashGateCwd, "default", "AskUserQuestion", "toolu_ask_1", "a-ask-1",
			map[string]any{"questions": []any{map[string]any{
				"question": "Pick one?", "header": "Choice",
				"options": []any{map[string]any{"label": "Alpha"}, map[string]any{"label": "Beta"}},
			}}})
		askUpdated, _ := dAsk["updatedInput"].(map[string]any)
		answers, _ := askUpdated["answers"].(map[string]any)
		if dAsk["behavior"] != "allow" || answers["Pick one?"] != "Alpha" {
			t.Fatalf("AskUserQuestion allow lost updatedInput.answers: %v", dAsk)
		}
	})

	t.Run("assistant auto-allow omits updatedInput", func(t *testing.T) {
		home, err := os.MkdirTemp("/tmp", "tp-asst-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(home) })
		assistantCwd := filepath.Join(home, "p", "assistant")
		outsideFile := filepath.Join(home, "proj", "README.md")
		if err := os.MkdirAll(assistantCwd, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(outsideFile), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(outsideFile, []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}
		h := startTaintNode(t, home, map[string]json.RawMessage{
			assistantSID: gateSeed(false, map[string]any{"cwd": assistantCwd}),
		}, func(hn *taintNodeHarness) {
			hn.answer = func(_ context.Context, ix proto.Interaction) (any, error) {
				t.Errorf("assistant auto-allow unexpectedly asked hub: %+v", ix)
				yes := true
				return proto.Resolution{Allow: &yes}, nil
			}
		})
		dWrite := sendPermHook(t, assistantSID, assistantCwd, "default", "Write", "toolu_asst_w", "a-asst-w",
			map[string]any{"file_path": filepath.Join(assistantCwd, "notes.md"), "content": "ok"})
		if dWrite["behavior"] != "allow" || dWrite["updatedInput"] != nil {
			t.Fatalf("assistant workspace Write allow = %v, want bare allow without updatedInput", dWrite)
		}
		dRead := sendPermHook(t, assistantSID, assistantCwd, "default", "Read", "toolu_asst_r", "a-asst-r",
			map[string]any{"file_path": outsideFile})
		if dRead["behavior"] != "allow" || dRead["updatedInput"] != nil {
			t.Fatalf("assistant read-outside Read allow = %v, want bare allow without updatedInput", dRead)
		}
		h.mu.Lock()
		cards := len(h.interactions)
		h.mu.Unlock()
		if cards != 0 {
			t.Fatalf("assistant auto-allow created %d cards, want 0", cards)
		}
	})
}
