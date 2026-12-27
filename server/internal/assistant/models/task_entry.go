package models

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// TaskToolEntry identifies how an agent reaches its scoped tools. The zero value offers neither entry.
type TaskToolEntry struct {
	mcp, cli bool
}

// UsesMCP reports whether this host injects the scoped Persona tools.
func (e TaskToolEntry) UsesMCP() bool { return e.mcp }

// NeedsExecutable reports whether to resolve a node executable for CLI calls.
func (e TaskToolEntry) NeedsExecutable() bool { return e.cli }

func isAgyMCPSource(source, agent string) bool {
	return agent == "agy" && (source == proto.HostAgy || source == "antigravity" || source == "agy-remote")
}

// TaskEntryHost follows the resolved start, including companion launches. A pane
// stays on the terminal even when the machine defaults to a runtime.
func TaskEntryHost(m assistantwire.Device, params map[string]any, inPane bool) string {
	if host, _ := params["host"].(string); host != "" {
		return host
	}
	if inPane {
		return proto.EngineHerdr
	}
	return AgentStartHost(m, "")
}

// Claude and Codex both have verified CLI bindings to the T3 thread.
func t3TaskEntry(agent string) TaskToolEntry {
	return TaskToolEntry{cli: agent == "claude" || agent == "codex"}
}

// TaskEntry selects the scoped tools offered by the fitted launcher and its host.
func TaskEntry(fit StartAgent, host string) TaskToolEntry {
	source := compat.Source(fit.Source)
	// T3 runs Claude and Codex itself even when the fitted launcher came from the shell.
	if host == proto.EngineT3Code || host == "" && source == proto.EngineT3Code {
		return t3TaskEntry(fit.Agent)
	}
	// A runtime or app's same-family agent does not establish terminal caller identity.
	// Paseo injects the existing Persona MCP server into its Claude and Codex providers.
	// Antigravity ACP sessions mount mcp-proxy.mjs --agent with Persona MCP.
	if host == proto.HostAgy && fit.Agent == "agy" {
		return TaskToolEntry{mcp: true}
	}
	forcedTerminal := host != "" && host != proto.HostAgy && !proto.RuntimeEngine(host)
	terminal := IsTerminalLauncherSource(source, fit.Agent) || forcedTerminal && fit.Agent == "agy"
	mcp := terminal && fit.Agent == "claude" || source == proto.EnginePaseo && (fit.Agent == "claude" || fit.Agent == "codex") || !forcedTerminal && isAgyMCPSource(source, fit.Agent)
	return taskEntryFor(fit.Agent, mcp, terminal)
}

// AdoptedTaskEntry uses the running session's provenance. A Codex app-server thread
// can identify its caller through CODEX_THREAD_ID even when it has no terminal pane.
func AdoptedTaskEntry(c proto.Session) TaskToolEntry {
	if c.Host == proto.EngineT3Code || c.Host == "" && c.SourceKind == proto.SourceRuntime && c.SourceInstanceID == proto.EngineT3Code {
		return t3TaskEntry(c.Agent)
	}
	paseo := c.Host == proto.EnginePaseo
	agyMCP := c.SourceKind == proto.SourceRuntime && isAgyMCPSource(c.SourceInstanceID, c.Agent)
	terminal := !proto.RuntimeEngine(c.Host) && (c.SourceKind == "" || c.SourceKind == proto.SourceClaudeTerminal ||
		c.Agent == "codex" && c.SourceThreadID != "" && (c.SourceKind == "codex_app_server" || c.SourceKind == "codex_history"))
	mcp := terminal && c.Agent == "claude" || paseo && (c.Agent == "claude" || c.Agent == "codex") || agyMCP
	return taskEntryFor(c.Agent, mcp, terminal)
}

func taskEntryFor(agent string, mcp, terminal bool) TaskToolEntry {
	if mcp {
		return TaskToolEntry{mcp: true}
	}
	if terminal && (agent == "codex" || proto.IsWorkAgentType(agent) || proto.IsNoModeAgentType(agent)) {
		return TaskToolEntry{cli: true}
	}
	return TaskToolEntry{}
}
