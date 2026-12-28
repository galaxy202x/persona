package assistant

import (
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
)

// SharedAssistantStub is the short constant text written to shared CLAUDE.md and AGENTS.md in
// Persona-managed assistant and space directories. It never varies with devices, connectors,
// phone tools, extensions, or hub prompt revisions, so preparing a directory for one
// conversation cannot invalidate another conversation's KV cache.
const SharedAssistantStub = "# Persona Assistant\n\nFollow the session instructions delivered by Persona for this conversation.\n"

// PreparedClaudeInstructionsFile and PreparedAgentsInstructionsFile store a directory's latest
// rendered instructions for newly created conversations and post-compaction refreshes. They are
// dot-prefixed so Claude Code, Codex, and Antigravity do not auto-load them from disk.
const (
	PreparedClaudeInstructionsFile = ".persona-assistant-prepared-claude.md"
	PreparedAgentsInstructionsFile = ".persona-assistant-prepared-agents.md"
)

// JoinOpeningSystemLayer joins the opening components in canonical order without trimming source whitespace.
func JoinOpeningSystemLayer(fixed, supervision, style, systemPrompt, skillList string) string {
	return JoinInstructionRemainderAndPolicy(
		JoinInstructionRemainderAndPolicy(
			JoinInstructionRemainderAndPolicy(
				JoinInstructionRemainderAndPolicy(fixed, supervision),
				style,
			),
			systemPrompt,
		),
		skillList,
	)
}

// WritePreparedInstructions atomically stores the directory's latest rendered instructions for new
// conversations and post-compaction refreshes.
func WritePreparedInstructions(cwd, claude, nonClaude string) error {
	if nonClaude == "" {
		nonClaude = claude
	}
	if err := WriteIfChanged(filepath.Join(cwd, PreparedClaudeInstructionsFile), []byte(claude)); err != nil {
		return err
	}
	return WriteIfChanged(filepath.Join(cwd, PreparedAgentsInstructionsFile), []byte(nonClaude))
}

// ReadPreparedInstructions reads the directory's latest prepared instructions from disk.
// ok is false when the directory has no prepared instruction file (for example a user repo or
// an older unprepared directory).
func ReadPreparedInstructions(cwd string, nonClaude bool) (string, bool) {
	if cwd == "" {
		return "", false
	}
	name := PreparedClaudeInstructionsFile
	if nonClaude {
		name = PreparedAgentsInstructionsFile
	}
	b, err := os.ReadFile(filepath.Join(cwd, name))
	if err != nil {
		return "", false
	}
	return string(b), true
}

// ResolveExecutionOpening captures a new record.OpeningRecord on creation (!resume) or resolves the
// stored record on an existing conversation (resume).
func ResolveExecutionOpening(resume bool, stored *record.OpeningRecord, isolated bool, current record.OpeningInputs) (record.OpeningInputs, *record.OpeningRecord, bool) {
	if !resume {
		eff, rec := record.CaptureOpening(isolated, current)
		return eff, rec, rec != nil
	}
	return record.ResolveOpening(stored, isolated, current)
}

// RuntimeContextFixed returns the fixed-instruction block that runtimes without caps.supervision_policy
// carry via turn context. Runtimes with caps.supervision_policy already deliver fixed instructions
// out of band and receive "". When effectiveFixed is empty and no prepared file exists in cwd, it
// preserves the legacy AssistantInstructionRemainder fallback.
func RuntimeContextFixed(supportsPolicy, isolated bool, effectiveFixed, cwd string, nonClaude bool) (string, error) {
	if supportsPolicy || isolated {
		return "", nil
	}
	if effectiveFixed != "" {
		return effectiveFixed, nil
	}
	if _, hasPrepared := ReadPreparedInstructions(cwd, nonClaude); hasPrepared {
		return "", nil
	}
	return AssistantInstructionRemainder(cwd, nonClaude)
}

// CodexFallbackRemainder returns the legacy split remainder for an unprepared Codex directory.
// When fixed is non-empty or cwd already holds prepared instructions, it returns "".
func CodexFallbackRemainder(fixed, cwd string) (string, error) {
	if fixed != "" {
		return "", nil
	}
	if _, hasPrepared := ReadPreparedInstructions(cwd, true); hasPrepared {
		return "", nil
	}
	return AssistantInstructionRemainder(cwd, true)
}

// ApplyColdCompactOpening populates an execution's opening fields for a cold compaction spawn.
// Frozen records keep their exact bytes until compaction completes; legacy or already-compacted
// sessions use current inputs (excluding isolated guests and visitors).
func ApplyColdCompactOpening(stored *record.OpeningRecord, isolated bool, cwd string, nonClaude bool,
	curSupResolved bool, curSup string, curRoleResolved bool, curRole assistantwire.SupervisionRole,
	curStyleResolved bool, curStyle string,
	fixedOut, supOut *string, roleOut *assistantwire.SupervisionRole, styleOut, sysOut *string, frozenOut *bool) {
	if stored.Frozen() {
		*fixedOut, *supOut, *roleOut, *styleOut, *sysOut = stored.Inputs().Parts()
		*frozenOut = true
		return
	}
	if !isolated {
		if fixed, ok := ReadPreparedInstructions(cwd, nonClaude); ok {
			*fixedOut = fixed
		}
	}
	if curSupResolved {
		*supOut = curSup
	}
	if curRoleResolved {
		*roleOut = curRole
	}
	if curStyleResolved {
		*styleOut = curStyle
	}
	if isolated {
		*fixedOut, *styleOut = "", ""
	}
}

// ResolveRuntimeOpening resolves the effective opening fields and previous policy baseline for
// a runtime session start or send.
func ResolveRuntimeOpening(startedNew bool, stored *record.OpeningRecord, isolated bool, cwd string, nonClaude bool,
	resolvedPolicy string, role assistantwire.SupervisionRole, roleKnown bool, style, customPrompt, fallbackPrevPolicy string) (
	effFixed, effPolicy string, effRole assistantwire.SupervisionRole, effRoleKnown bool,
	effStyle, effCustom, prevFixed, prevPolicy string, next *record.OpeningRecord) {
	var curFixed string
	if !isolated {
		curFixed, _ = ReadPreparedInstructions(cwd, nonClaude)
	}
	eff, next, _ := ResolveExecutionOpening(!startedNew, stored, isolated, record.NewOpeningInputs(
		curFixed, resolvedPolicy, role, style, customPrompt,
	))
	effFixed, effPolicy, effRole, effStyle, effCustom = eff.Parts()
	effRoleKnown = roleKnown
	if effRole != assistantwire.SupervisionRoleNone {
		effRoleKnown = true
	} else {
		effRole = role
	}
	prevPolicy = fallbackPrevPolicy
	prevFixed, storedPolicy, _, _, _ := stored.Inputs().Parts()
	if stored.Revision() > 0 {
		prevPolicy = storedPolicy
	}
	return effFixed, effPolicy, effRole, effRoleKnown, effStyle, effCustom, prevFixed, prevPolicy, next
}
