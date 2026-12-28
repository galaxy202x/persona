package cardpolicy

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestQuietPlanIsOnlyASharedCodexPlan(t *testing.T) {
	plan := proto.Interaction{ID: "ix_0a1b2c3d4e5f6071", Agent: "codex", Kind: proto.IxPlan, ToolName: "ExitPlanMode",
		SessionTitle: "Worker", TaskTitle: "Clean up the notes", Plan: "1. Read secret-note.md"}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		title, body, ok := QuietPlan(l, plan)
		if !ok || title != i18n.T(l, "push.plan_title") || !strings.Contains(body, plan.TaskTitle) || strings.Contains(title+body, "secret-note") {
			t.Fatalf("%s: %v, %q, %q", l, ok, title, body)
		}
	}
	question, command, claudes, hook, private, untitled := plan, plan, plan, plan, plan, plan
	question.ID, question.Kind = "codex-1", proto.IxQuestion
	command.ID, command.Kind = "codex-1", proto.IxPermission
	claudes.Agent, hook.ID, private.Private, untitled.TaskTitle = "claude", "hook-1", true, ""
	for name, ix := range map[string]proto.Interaction{"a question": question, "a command": command, "another Agent's plan": claudes, "a Codex of its own": hook, "a private turn": private} {
		if _, _, ok := QuietPlan(i18n.En, ix); ok || PlanRings(ix) || AlertedNote(ix) != "" {
			t.Errorf("%s breaks the quiet of its task", name)
		}
	}
	if note := AlertedNote(plan); !PlanRings(plan) || !strings.Contains(note, "a push of your own") {
		t.Errorf("its supervisor is told %q", note)
	}
	if _, body, _ := QuietPlan(i18n.En, untitled); !strings.Contains(body, "Worker") {
		t.Errorf("without a task it says %q", body)
	}
}
