package agentexec_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

func TestWorkStartPolicyForFamilies(t *testing.T) {
	claude := agentexec.WorkStartPolicyFor(agentexec.FamilyClaude, false, false, false)
	if claude.InlinePrompt || !claude.Attachments {
		t.Fatalf("terminal claude = %+v, want inline=false attachments=true", claude)
	}
	codexTerminal := agentexec.WorkStartPolicyFor(agentexec.FamilyCodex, false, false, false)
	if !codexTerminal.InlinePrompt || codexTerminal.PromptRequired {
		t.Fatalf("terminal codex = %+v, want inline=true prompt not required", codexTerminal)
	}
	// A runtime-owned Codex launcher with PromptOptional can start empty.
	optional := agentexec.WorkStartPolicyFor(agentexec.FamilyCodex, true, true, true)
	if optional.PromptRequired || !optional.InlinePrompt {
		t.Fatalf("optional runtime codex = %+v, want no required prompt", optional)
	}
	required := agentexec.WorkStartPolicyFor(agentexec.FamilyCodex, false, true, true)
	if !required.PromptRequired {
		t.Fatalf("non-optional runtime codex = %+v, want required prompt", required)
	}
	// A runtime Codex that is not the runtime's own launcher still needs the prompt.
	foreign := agentexec.WorkStartPolicyFor(agentexec.FamilyCodex, true, false, true)
	if !foreign.PromptRequired {
		t.Fatalf("foreign runtime codex = %+v, want required prompt", foreign)
	}
	traex := agentexec.WorkStartPolicyFor(agentexec.FamilyTraex, false, false, false)
	if !traex.InlinePrompt || traex.Attachments {
		t.Fatalf("traex = %+v, want inline only", traex)
	}
}

func TestWorkStartSupportedGate(t *testing.T) {
	if !agentexec.WorkStartSupported(agentexec.FamilyClaude, "mine", false) {
		t.Fatal("claude supported")
	}
	if agentexec.WorkStartSupported(agentexec.FamilyCodex, "codex", false) {
		t.Fatal("codex without resolved CLI unsupported")
	}
	if !agentexec.WorkStartSupported(agentexec.FamilyCodex, "codex", true) {
		t.Fatal("resolved codex supported")
	}
	if !agentexec.WorkStartSupported(agentexec.FamilyOmp, "omp", false) {
		t.Fatal("exact omp supported")
	}
	if agentexec.WorkStartSupported(agentexec.FamilyOmp, "omp-wrap", false) {
		t.Fatal("omp alias unsupported")
	}
	if agentexec.WorkStartSupported(agentexec.FamilyCursor, "cursor-agent", false) {
		t.Fatal("cursor has no work-start path here")
	}
}
