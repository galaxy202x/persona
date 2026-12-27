package assistant

import (
	"encoding/json"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Kept replaceable so launch-boundary tests exercise the Windows file lifecycle on any host.
var CLIMCPFlags = func(flags []string) ([]string, func(), error) {
	return CLIMCPFlagsForOS(runtime.GOOS, flags)
}

// CLIMCPFlagsForOS keeps JSON out of Windows shell argv: Git Bash/MSYS can consume its doubled
// backslashes while parsing the incoming native command line (even builtin printf sees the loss).
// This happens before Bash launches a child; reproduced with native Claude, not an npm shim (#3402).
// The caller removes the file on failed start or process exit. Use a slash path for argv, without changing the JSON
// inside the file.
func CLIMCPFlagsForOS(goos string, flags []string) ([]string, func(), error) {
	return sessionassistant.CLIMCPFlagsForOS(goos, flags)
}

// PrivateAssistantMCPFlags also keeps credential-bearing registrations out of argv on Unix.
func PrivateAssistantMCPFlags(flags []string) ([]string, func(), error) {
	return sessionassistant.PrivateMCPFlags(flags)
}

// BuildClaudeMCPFlags assembles the --mcp-config, --allowedTools, --tools and --disallowedTools
// flags for an owner Claude assistant process and reports whether private custom MCP mounts require
// a private config file.
func BuildClaudeMCPFlags(
	bin, dir, id, cwd string,
	legacyMCP bool,
	toolSet string,
	inbox bool,
	mounts assistantwire.AssistantMCPMounts,
	builtins, assistantTools string,
	extensions []proto.AssistantMCPServer,
	inboxReadRules, inboxSecretDenyRules, healthDenyRules []string,
) ([]string, bool) {
	// Per-process MCP config: the assistant-only tools (ask_user, agents_*, lark_*...) and the conversation they act for.
	env := nodekit.AssistantMCPEnv(id, dir)
	if toolSet != "" {
		env["PERSONA_TOOL_SET"] = toolSet
	}
	servers := map[string]any{"persona": map[string]any{
		"command": bin, "args": []string{"mcp"}, "env": env,
	}}
	// The extensions' MCP servers whose command is on this machine.
	var allow, deny []string
	var privateConfig bool
	if toolSet == "" {
		var extra map[string]any
		extra, allow, deny = MCPServers(ExtensionMCPMounts(extensions, mounts.ExtensionPins))
		for name, s := range extra {
			servers[name] = s
		}
		if !inbox {
			privateConfig = AddCustomMCPMounts(servers, mounts.Servers, extensions)
		}
	}
	builtins = nodekit.ClaudeShellBuiltins(runtime.GOOS, builtins)
	mcp, _ := json.Marshal(map[string]any{"mcpServers": compat.MCPRegistrationServers(servers, legacyMCP)})
	if inbox {
		// Local Read is investigation. Network, shell and mutation tools keep their normal permission flow. Credential
		// denies are appended below as individual arguments, after the legacy comma-joined MCP rules.
		allow = append(allow, "Read")
		allow = append(allow, inboxReadRules...)
	}
	allow = append(allow, HealthReportRules(cwd)...)
	toolFlags := []string{"--mcp-config", string(mcp), "--allowedTools", strings.Join(append([]string{assistantTools}, allow...), ","), "--tools", builtins}
	if toolSet != "" {
		toolFlags = append(toolFlags, "--strict-mcp-config")
	}
	// One --disallowedTools with a word per rule (it takes several, up to the next flag): a path may hold a comma.
	if len(deny) > 0 {
		deny = []string{strings.Join(deny, ",")}
	}
	if inbox {
		deny = append(deny, inboxSecretDenyRules...)
	}
	deny = append(deny, healthDenyRules...)
	deny = append(deny, SpaceSystemDenyRules(cwd)...) // Space system files stay manager-owned (#29846)
	if len(deny) > 0 {
		toolFlags = append(toolFlags, append([]string{"--disallowedTools"}, deny...)...)
	}
	return toolFlags, privateConfig
}
