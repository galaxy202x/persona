// Package agentdesc holds the read-only DriverDescriptor table for the agent
// families Persona ships in core. It is the converged fact source for
// presentation, vocabulary and affordance facts previously duplicated across
// proto, assistant/models and assistant/dispatchcap.
//
// The table is plane-neutral shared contract data: it imports only proto and
// the standard library, and never imports an assistant, node or nodecmd
// package. Both the control plane and the device plane may link it directly.
//
//persona:layer contract
package agentdesc

import (
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// typedModes copies the canonical proto mode word list into the contract's
// closed PermissionMode type, giving each package global its own backing array.
func typedModes(in []string) []PermissionMode {
	out := make([]PermissionMode, len(in))
	for i, id := range in {
		out[i] = ParsePermissionMode(id)
	}
	return out
}

// typedEfforts is typedModes for the closed EffortLevel vocabulary. Its input
// is proto's closed DriverEffortLevel enum (the model-run vocabulary carries
// the typed set), so the bridge is an enum-to-enum projection rather than a
// cast back from arbitrary strings.
func typedEfforts(in []proto.DriverEffortLevel) []EffortLevel {
	out := make([]EffortLevel, len(in))
	for i, id := range in {
		out[i] = EffortLevelFromWire(id)
	}
	return out
}

// effortLevels projects the canonical per-family effort word list from the
// proto model.run vocabulary table into the descriptor's closed EffortLevel
// type. proto is the dependency-free vocabulary layer; the descriptor aligns
// to it one-way rather than keeping a second word list.
func effortLevels(family Family) []EffortLevel {
	return typedEfforts(proto.ModelRunEffortVocabulary(string(family)).Levels)
}

// effortAllowAuto projects the per-family "auto" selection bit.
func effortAllowAuto(family Family) bool {
	return proto.ModelRunEffortVocabulary(string(family)).AllowAuto
}

// inboxModesAgent is the effective inbox.agent set shared by Claude, Codex and
// TRAE: the full start vocabulary minus the universally rejected plan mode
// (dispatchcap matrix PurposeAgent rule). Order follows proto.PermissionModes.
var inboxModesAgent = []PermissionMode{
	PermissionModeDefault,
	PermissionModeAccept,
	PermissionModeAuto,
	PermissionModeBypass,
}

// Claude is the Claude Code descriptor. Facts: proto.PermissionModes and
// proto.EffortLevels, ValidModelRunEffort's default branch (auto accepted),
// BuiltinRuntimeCaps claude row and the dispatchcap "claude" profile.
var Claude = DriverDescriptor{
	Version: DescriptorVersion,
	Identity: Identity{
		Family:   FamilyClaude,
		Protocol: ProtocolCLI,
	},
	Presentation: Presentation{
		DisplayName: "Claude Code",
		Aliases:     []string{"claude-code", "claudecode"},
		Icon:        IconRef{Kind: IconKindBuiltin, Key: "claude"},
	},
	Vocabulary: Vocabulary{
		PermissionModes:      typedModes(proto.PermissionModes),
		InboxPermissionModes: slices.Clone(inboxModesAgent),
		EffortLevels:         effortLevels(FamilyClaude),
		AllowAutoEffort:      effortAllowAuto(FamilyClaude),
	},
	Uses: Uses{
		InteractiveSession: true,
		HostedAssistant:    true,
		ModelInvocation:    true,
		ModelDiscovery:     true,
		HealthProbe:        true,
		TerminalPane:       true,
		ResumeSession:      true,
		OwnService:         true,
		LauncherRepair:     true,
	},
	Dispatch: DispatchCapabilities{
		NativeInbox:  true,
		NativeReview: true,
		Headless:     true,
	},
	Runtime: RuntimeProfile{
		WireProtocols:       []proto.WireProtocol{proto.ProtocolAnthropicMessages},
		EffortVia:           proto.EffortCLIFlag,
		LiveSwitch:          []string{"model", "effort"},
		ResumeAcrossChannel: true,
		ModelFamilies:       []string{"claude"},
		Managed:             true,
	},
	Behaviors: SessionBehaviors{
		RunHere:         true,
		History:         true,
		Assistant:       true,
		ModelRun:        true,
		ModelCatalog:    true,
		TranscriptKinds: []TranscriptKind{TranscriptClaudeJSONL},
	},
	Takeover: TakeoverCapability{Supported: true, Kind: TakeoverClaude},
}

// Codex is the Codex descriptor. Facts: proto.PermissionModes,
// proto.CodexEffortLevels plus the accepted "auto", BuiltinRuntimeCaps codex
// row and the dispatchcap "codex" profile.
var Codex = DriverDescriptor{
	Version: DescriptorVersion,
	Identity: Identity{
		Family:   FamilyCodex,
		Protocol: ProtocolAppServer,
	},
	Presentation: Presentation{
		DisplayName: "Codex",
		Aliases:     []string{"codex-cli", "codexcli"},
		Icon:        IconRef{Kind: IconKindBuiltin, Key: "codex"},
	},
	Vocabulary: Vocabulary{
		PermissionModes:      typedModes(proto.PermissionModes),
		InboxPermissionModes: slices.Clone(inboxModesAgent),
		EffortLevels:         effortLevels(FamilyCodex),
		AllowAutoEffort:      effortAllowAuto(FamilyCodex),
	},
	Uses: Uses{
		InteractiveSession: true,
		HostedAssistant:    true,
		ModelInvocation:    true,
		ModelDiscovery:     true,
		HealthProbe:        true,
		TerminalPane:       true,
		ResumeSession:      true,
		OwnService:         true,
	},
	Dispatch: DispatchCapabilities{
		NativeInbox:  true,
		NativeReview: true,
		Headless:     true,
	},
	Runtime: RuntimeProfile{
		WireProtocols:       []proto.WireProtocol{proto.ProtocolOpenAIResponses},
		EffortVia:           proto.EffortCLIFlag,
		LiveSwitch:          []string{"model", "effort"},
		ResumeAcrossChannel: true,
		ModelFamilies:       []string{"gpt"},
		Managed:             true,
	},
	Behaviors: SessionBehaviors{
		FirstMessageDirectStart: true, // Launcher.PromptOptional for Codex
		RunHere:                 true,
		History:                 true,
		Assistant:               true,
		ModelRun:                true,
		ModelCatalog:            true,
		TranscriptKinds: []TranscriptKind{
			TranscriptCodexRollout,
			TranscriptCodexSQLite,
		},
	},
	Takeover: TakeoverCapability{Supported: true, Kind: TakeoverCodex},
}

// AGY is the Antigravity descriptor. Facts: proto.PermissionModes and
// proto.EffortLevels (no "auto" in ValidModelRunEffort's agy branch), the
// BuiltinRuntimeCaps agy row, and the dispatchcap "agy" profile including the
// companion/needs-assistant bits and the narrower inbox mode set.
var AGY = DriverDescriptor{
	Version: DescriptorVersion,
	Identity: Identity{
		Family:   FamilyAGY,
		Protocol: ProtocolACP,
	},
	Presentation: Presentation{
		DisplayName: "Antigravity",
		Aliases:     []string{"antigravity"},
		Icon:        IconRef{Kind: IconKindBuiltin, Key: "agy"},
	},
	Vocabulary: Vocabulary{
		PermissionModes: typedModes(proto.PermissionModes),
		EffortLevels:    effortLevels(FamilyAGY),
		AllowAutoEffort: effortAllowAuto(FamilyAGY),
		// dispatchcap agy inboxModes mask: default, acceptEdits,
		// bypassPermissions; plan is universally rejected and auto is masked out.
		InboxPermissionModes: []PermissionMode{
			PermissionModeDefault,
			PermissionModeAccept,
			PermissionModeBypass,
		},
	},
	Uses: Uses{
		InteractiveSession: true,
		HostedAssistant:    true,
		ModelInvocation:    true,
		ModelDiscovery:     true,
		HealthProbe:        true,
		TerminalPane:       true,
		ResumeSession:      true,
	},
	Dispatch: DispatchCapabilities{
		Companion:             true,
		Headless:              true,
		NeedsAssistantBackend: true,
	},
	Runtime: RuntimeProfile{
		WireProtocols:       []proto.WireProtocol{proto.ProtocolGeminiNative},
		EffortVia:           proto.EffortACPConfig,
		LiveSwitch:          []string{"model"},
		ResumeAcrossChannel: true,
		ModelFamilies:       []string{"gemini"},
		Managed:             true,
	},
	Behaviors: SessionBehaviors{
		History:         true,
		Assistant:       true,
		ModelRun:        true,
		ModelCatalog:    true,
		TranscriptKinds: []TranscriptKind{TranscriptAgyJSON},
	},
}

// TraeX is the TRAE CLI descriptor. It is a Codex-compatible CLI with its own
// home and rollout store. Facts: ValidModelRunEffort's traex branch uses
// proto.CodexEffortLevels without "auto"; the dispatchcap "traex" profile
// refuses start permission modes but accepts the full Persona mode set on the
// chat/app-server surface, reports native inbox and chat modes. The hub and
// node already brand it "TRAE CLI"; AgentDisplayName gains the matching row in
// this slice so the golden table is value-equal.
var TraeX = DriverDescriptor{
	Version: DescriptorVersion,
	Identity: Identity{
		Family:   FamilyTraex,
		Protocol: ProtocolCLI,
	},
	Presentation: Presentation{
		DisplayName: "TRAE CLI",
		// Observed spellings in the node's program recognition and voice target.
		Aliases: []string{"traecli", "trae-cli", "trae_cli"},
		Icon:    IconRef{Kind: IconKindBuiltin, Key: "traex"},
	},
	Vocabulary: Vocabulary{
		// The terminal start takes no permission mode (dispatchcap refuseMode).
		PermissionModes:             nil,
		RefusesStartPermissionModes: true,
		ChatPermissionModes:         typedModes(proto.PermissionModes),
		// inbox.agent reaches traex through the chat-mode branch, which accepts
		// every canonical mode except the universal plan rejection.
		InboxPermissionModes: slices.Clone(inboxModesAgent),
		EffortLevels:         effortLevels(FamilyTraex),
		AllowAutoEffort:      effortAllowAuto(FamilyTraex),
	},
	Uses: Uses{
		InteractiveSession: true,
		HostedAssistant:    true,
		// model.run is not wired for traex: modelRunAgentSupported excludes it
		// and node modelrunreg registers only claude/codex/agy. Keep both the
		// invocation and behavior flags false until that path exists.
		ModelInvocation: false,
		ModelDiscovery:  true,
		HealthProbe:     true,
		TerminalPane:    true,
		ResumeSession:   true,
	},
	Dispatch: DispatchCapabilities{
		NativeInbox: true,
		ChatModes:   true,
	},
	Behaviors: SessionBehaviors{
		History:         true,
		Assistant:       true,
		ModelRun:        false,
		ModelCatalog:    true,
		TranscriptKinds: []TranscriptKind{TranscriptCodexRollout},
	},
}

// Descriptors returns the four built-in descriptors in canonical family
// order. Every nested slice/map/pointer is deep-copied per call, so callers
// can mutate a returned descriptor without reaching the package globals or a
// registry that registered these values.
func Descriptors() []DriverDescriptor {
	return []DriverDescriptor{
		Claude.Clone(),
		Codex.Clone(),
		AGY.Clone(),
		TraeX.Clone(),
	}
}
