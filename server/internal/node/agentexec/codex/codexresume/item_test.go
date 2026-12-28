package codexresume_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexresume"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

type rolloutTurn struct {
	id    string
	users [][2]string // item id, text
}

func rollout(t *testing.T, spec []rolloutTurn) *transcript.File {
	t.Helper()
	var lines []string
	add := func(kind string, payload map[string]any) {
		raw, err := json.Marshal(map[string]any{"type": kind, "payload": payload})
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(raw))
	}
	add("session_meta", map[string]any{"id": "thr-1", "cwd": t.TempDir()})
	for _, tr := range spec {
		item := func(kind, id, text string) {
			add("event_msg", map[string]any{"type": "item_completed", "turn_id": tr.id, "item": map[string]any{
				"type": kind, "id": id, "content": []map[string]any{{"type": "text", "text": text}},
			}})
		}
		add("event_msg", map[string]any{"type": "task_started", "turn_id": tr.id})
		for _, u := range tr.users {
			item("UserMessage", u[0], u[1])
		}
		item("AgentMessage", "a-"+tr.id, "Reply "+tr.id)
		add("event_msg", map[string]any{"type": "task_complete", "turn_id": tr.id})
	}
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFile(path)
	if _, _, err := f.RefreshSpan(); err != nil {
		t.Fatal(err)
	}
	return f
}

func turnsOf(spec []rolloutTurn, clean func(string) string) []codexresume.Turn {
	var out []codexresume.Turn
	for _, tr := range spec {
		var texts []string
		for _, u := range tr.users {
			texts = append(texts, clean(u[1]))
		}
		out = append(out, turn(tr.id, "completed", texts...))
	}
	return out
}

func codeOf(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// An item's prompt, occurrence and prompts-after line up with the app-server's turns when others wrote messages after it, with
// Persona's context blocks and without, and a message the user did not type is no target.
func TestResolveItemAlignsWithCodexTurns(t *testing.T) {
	const context = "<persona-context>live snapshot</persona-context>\n"
	spec := []rolloutTurn{
		{"t1", [][2]string{{"u-t1", context + "first ask"}, {"u-t1-steer", "first ask"}, {"u-t1-refused", prompts.RenderRefused("Blocked by task boundary_constraints (write_denied): writes are off.")}}},
		{"t2", [][2]string{{"u-t2", "<heartbeat><automation_id>auto-1</automation_id><current_time_iso>2026-12-08T09:00:00Z</current_time_iso><instructions>first ask</instructions></heartbeat>"}}},
		{"t3", [][2]string{{"u-t3", "<paseo-system version=\"1\" kind=\"agent-message\" source-agent-id=\"peer-1\" message-id=\"m1\">\nfirst ask\n</paseo-system>"}}},
		{"t4", [][2]string{{"u-t4", "<paseo-system version=\"1\" kind=\"agent-notification\" source-agent-id=\"child-1\" message-id=\"m2\" event=\"finished\">\nAgent child-1 (helper) finished.\n</paseo-system>"}}},
		{"t5", [][2]string{{"u-t5", prompts.RenderSupervise(prompts.Supervise{Fresh: true, Entries: []prompts.SuperviseEntry{{ID: "todo_1", Title: "deploy", Kind: "review"}}})}}},
		{"t6", [][2]string{{"u-t6", context + "second ask"}}},
	}
	f := rollout(t, spec)
	spec[0].users = spec[0].users[:2] // Persona's word on a refused action is in neither (Items.UserTexts)
	prompt, occ, after, id, err := codexresume.ResolveItem(f, "u-t1#0")
	if err != nil || prompt != "first ask" || occ != 1 || after != 5 || id != "u-t1#0" {
		t.Fatalf("ResolveItem = %q occ=%d after=%d id=%q, %v", prompt, occ, after, id, err)
	}
	o := codexresume.NewOptions(prompt, occ, &after)
	asWritten := turnsOf(spec, func(s string) string { return s })
	if idx, matched, err := codexresume.PlanAssistantTarget(asWritten, o); err != nil || idx != 0 || matched != "first ask" {
		t.Fatalf("PlanAssistantTarget = %d %q, %v", idx, matched, err)
	}
	native := turnsOf(spec, func(s string) string { return strings.TrimPrefix(s, context) })
	if idx, matched, err := codexresume.PlanTarget(native, o); err != nil || idx != 0 || matched != "first ask" {
		t.Fatalf("PlanTarget = %d %q, %v", idx, matched, err)
	}
	for _, other := range []string{"u-t1-steer#0", "u-t1-refused#0", "u-t2#0", "u-t3#0", "u-t4#0", "u-t5#0"} {
		if _, _, _, _, err := codexresume.ResolveItem(f, other); codeOf(err) != codexresume.CodeUnsupported {
			t.Fatalf("ResolveItem(%s): %v", other, err)
		}
	}
	if _, _, err := codexresume.PlanAssistantTarget(append(asWritten, turn("t7", "completed", "concurrent ask")), o); codeOf(err) != codexresume.CodeMismatch {
		t.Fatalf("a turn added meanwhile: %v", err)
	}
}
