package integration_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
)

func TestNonSpaceMainChatSkipsLegacyEntityMemoryButKeepsKBCommunicationStyle(t *testing.T) {
	ctx := t.Context()
	f := newBackfillFixture(t, false)
	t.Setenv(memrecall.EnvMemoryRecall, "")

	const (
		standingMarker = "Standing rule: keep audit trail intact"
		entityMarker   = "Legacy entity fact: service-alpha listens on port 9090"
		sceneMarker    = "Legacy scene stance: freeze schema before release"
		bodyMarker     = "Legacy body match: canary telemetry checklist verifies rollback latency"
		styleMarker    = "Lead with status then blockers"
	)

	got := f.svc.Context(ctx, assistant.ContextParams{
		MachineID: "qa-machine",
		SessionID: "qa-main",
		Query:     "Check service-alpha canary telemetry rollback checklist with Morgan Avery",
	}).Text

	for _, want := range []string{standingMarker, styleMarker} {
		if !strings.Contains(got, want) {
			t.Fatalf("main chat context missing %q:\n%s", want, got)
		}
	}
	for _, forbidden := range []string{entityMarker, sceneMarker, bodyMarker} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("main chat context unexpectedly included legacy memory %q:\n%s", forbidden, got)
		}
	}
	if f.ext.snapshotSceneCalls() != 0 {
		t.Fatalf("non-space main chat sceneCalls = %d, want 0", f.ext.snapshotSceneCalls())
	}
	if calls := f.ext.snapshotCalls(); len(calls) != 0 {
		t.Fatalf("expected 0 memory.recall calls when switch is off, got %d", len(calls))
	}
}

func TestInSpaceConversationSkipsLegacyEntityBackfill(t *testing.T) {
	ctx := t.Context()
	f := newBackfillFixture(t, false)
	t.Setenv(memrecall.EnvMemoryRecall, "")

	const (
		standingMarker = "Standing rule: keep audit trail intact"
		entityMarker   = "Legacy entity fact: service-alpha listens on port 9090"
		sceneMarker    = "Legacy scene stance: freeze schema before release"
		bodyMarker     = "Legacy body match: canary telemetry checklist verifies rollback latency"
		styleMarker    = "Lead with status then blockers"
	)

	got := f.svc.Context(ctx, assistant.ContextParams{
		MachineID: "qa-machine",
		SessionID: "qa-ops-1",
		Query:     "Check service-alpha canary telemetry rollback checklist with Morgan Avery",
	}).Text

	for _, want := range []string{standingMarker} {
		if !strings.Contains(got, want) {
			t.Fatalf("in-space context missing %q:\n%s", want, got)
		}
	}
	for _, forbidden := range []string{entityMarker, sceneMarker, bodyMarker} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("in-space context unexpectedly included legacy memory %q:\n%s", forbidden, got)
		}
	}
	if strings.Contains(got, styleMarker) {
		t.Fatalf("in-space context must not include KB communication style:\n%s", got)
	}
	if f.ext.snapshotSceneCalls() != 0 {
		t.Fatalf("in-space context sceneCalls = %d, want 0", f.ext.snapshotSceneCalls())
	}
}

func TestNonSpaceNonMainSwitchEnabledStillSkipsLegacyEntityMemory(t *testing.T) {
	ctx := t.Context()
	f := newBackfillFixture(t, true)
	t.Setenv(memrecall.EnvMemoryRecall, "")

	const (
		standingMarker = "Standing rule: keep audit trail intact"
		entityMarker   = "Legacy entity fact: service-alpha listens on port 9090"
		sceneMarker    = "Legacy scene stance: freeze schema before release"
		bodyMarker     = "Legacy body match: canary telemetry checklist verifies rollback latency"
		styleMarker    = "Lead with status then blockers"
	)

	// Verify an ordinary non-main session with memory_entity_non_main enabled
	// omits legacy entity entries while still keeping KB communication style.
	sideGot := f.svc.Context(ctx, assistant.ContextParams{
		MachineID: "qa-machine",
		SessionID: "qa-side",
		Query:     "Check service-alpha canary telemetry rollback checklist with Morgan Avery",
	}).Text

	for _, want := range []string{standingMarker, styleMarker} {
		if !strings.Contains(sideGot, want) {
			t.Fatalf("non-main context missing %q:\n%s", want, sideGot)
		}
	}
	for _, forbidden := range []string{entityMarker, sceneMarker, bodyMarker} {
		if strings.Contains(sideGot, forbidden) {
			t.Fatalf("non-main context unexpectedly included legacy memory %q:\n%s", forbidden, sideGot)
		}
	}

	// Verify a non-space task session with memory_entity_non_main enabled
	// also omits legacy entity entries while preserving KB communication style.
	taskSID := startSyntheticTaskSession(t, f.svc, "", "TASK_SYNTH_NONMAIN_MARKER")
	taskGot := f.svc.Context(ctx, assistant.ContextParams{
		MachineID: "qa-machine",
		SessionID: taskSID,
		Query:     "Check service-alpha canary telemetry rollback checklist with Morgan Avery",
	}).Text

	for _, want := range []string{"TASK_SYNTH_NONMAIN_MARKER", standingMarker, styleMarker} {
		if !strings.Contains(taskGot, want) {
			t.Fatalf("non-space task context missing %q:\n%s", want, taskGot)
		}
	}
	for _, forbidden := range []string{entityMarker, sceneMarker, bodyMarker} {
		if strings.Contains(taskGot, forbidden) {
			t.Fatalf("non-space task context unexpectedly included legacy memory %q:\n%s", forbidden, taskGot)
		}
	}
	if f.ext.snapshotSceneCalls() != 0 {
		t.Fatalf("non-space non-main sceneCalls = %d, want 0", f.ext.snapshotSceneCalls())
	}
}
