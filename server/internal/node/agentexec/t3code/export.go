package t3code

import (
	"context"
	"net"
	"path/filepath"

	visit "github.com/nwverse/persona/server/internal/node/agentexec/t3code/visit"
)

// Bridge is the in-process T3 Code bridge over one end of a net.Pipe.
type Bridge = t3codeBridge

// MCP is the bridge's MCP client to the T3 Code server.
type MCP = t3codeMCP

// ServerState is the running T3 server's server-runtime.json state.
type ServerState = t3codeServerState

// MCPEndpoint is the parsed loopback MCP endpoint.
func (s ServerState) MCPEndpoint() string { return s.mcpEndpoint }

// Settings is the server's settings file path.
func (s ServerState) Settings() string { return s.settings }

// StateDB is the server's state database path.
func (s ServerState) StateDB() string { return s.stateDB }

// NewMCP builds the MCP client for the given loopback endpoint and issued token.
func NewMCP(endpoint, token string) *MCP { return newT3CodeMCP(endpoint, token) }

// Home resolves the T3 Code home directory.
func Home() string { return t3codeHome() }

// ServerOf reads the running server state under home.
func ServerOf(home string) (ServerState, bool) { return t3codeServerOf(home) }

// NewBridge constructs a bridge with the RuntimeHost-owned wiring and restores
// its kept waiting sessions. seen tells T3 Code which threads Persona has seen;
// settings and stateDB are the T3 Code settings/state paths; waitDir is the
// RuntimeHost data directory holding the kept-waiting-session file.
func NewBridge(mcp *MCP, conn net.Conn, logf func(string, ...any), seen *visit.Visitor, settings, stateDB, waitDir string) *Bridge {
	b := newT3CodeBridge(mcp, conn, logf)
	b.seen = seen
	b.settings = settings
	b.stateDB = stateDB
	if waitDir != "" {
		b.waitFile = filepath.Join(waitDir, WaitingFile)
	}
	b.loadWaiting()
	return b
}

// Run serves the bridge until ctx ends or the connection fails.
func (b *Bridge) Run(ctx context.Context, version string) error { return b.run(ctx, version) }

// LaunchedClaude accepts direct children and one T3 process launcher. A grandparent match or argv alone
// would let an unrelated child of the server stand in for that launcher.
func (s ServerState) LaunchedClaude(pid int, parent func(int) (int, error), argv func(int) ([]string, error), executable func(int) string) bool {
	return s.launchedChild(pid, parent, argv, executable)
}

// LaunchedCodex reports whether lineage line descends from a Codex app-server
// started by this T3 server directly or through its process launcher. Matching
// the launched Codex ancestor (not just any server descendant) keeps unrelated
// T3 children such as Claude threads or integrated terminals from spoofing
// CODEX_THREAD_ID.
func (s ServerState) LaunchedCodex(line []int, parent func(int) (int, error), argv func(int) ([]string, error), executable func(int) string, isCodex func([]string, string) bool) bool {
	if s.PID <= 1 || isCodex == nil {
		return false
	}
	for _, pid := range line {
		if pid <= 1 || pid == s.PID || !s.launchedChild(pid, parent, argv, executable) {
			continue
		}
		args, err := argv(pid)
		if err == nil && len(args) > 0 && isCodex(args, executable(pid)) {
			return true
		}
	}
	return false
}

func (s ServerState) launchedChild(pid int, parent func(int) (int, error), argv func(int) ([]string, error), executable func(int) string) bool {
	server := s.PID
	if server <= 1 {
		return false
	}
	p, err := parent(pid)
	if err != nil || p <= 1 {
		return false
	}
	if p == server {
		return true
	}
	if pp, err := parent(p); err != nil || pp != server {
		return false
	}
	args, err := argv(p)
	if err != nil || len(args) != 2 || args[1] != "__process-launcher" {
		return false
	}
	exe := executable(server)
	return filepath.Base(exe) == "t3" && executable(p) == exe
}
