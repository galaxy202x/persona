package mcpcatalog

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// DefaultClaudeStartupWait bounds the pre-delivery wait for Claude Code's Persona MCP server.
// It matches DefaultCodexStartupWait so Claude's own server startup verdict arrives first under load.
const DefaultClaudeStartupWait = 65 * time.Second

// DefaultClaudeReloadWait bounds the single mcp_reconnect recovery attempt for a failed or empty server.
const DefaultClaudeReloadWait = 45 * time.Second

// ClaudeCaller sends one Claude stream-json control_request and returns its response payload.
type ClaudeCaller func(ctx context.Context, request map[string]any) (json.RawMessage, error)

// ClaudeStartup tracks whether a Claude Code process that mounts Persona's MCP server has
// connected with Persona tools before its first user message is delivered. Its zero value is
// unarmed and never blocks (for tool-disabled, guest, TUI, external-adapter, or legacy starts).
type ClaudeStartup struct {
	// wait, reloadWait, and pollInterval override the defaults above in tests.
	wait, reloadWait, pollInterval time.Duration

	mu    sync.Mutex
	armed bool
	logf  func(string, ...any)
	ready bool
}

// Arm marks this Claude process as expecting Persona MCP tools before its first turn.
func (s *ClaudeStartup) Arm(logf func(string, ...any)) {
	s.mu.Lock()
	s.armed, s.logf = true, logf
	s.mu.Unlock()
}

// EnsureReady verifies that Persona MCP tools are available on this Claude process before
// any user message is written. On unavailability it returns the same structured pre-delivery
// RPC refusal contract as CodexStartup so callers and the scheduler retry transient startup
// failures cleanly without running a zero-tool turn.
func (s *ClaudeStartup) EnsureReady(ctx context.Context, space bool, call ClaudeCaller) error {
	if err := s.Await(ctx, space, call); err != nil {
		var u *Unavailable
		if !errors.As(err, &u) {
			return err
		}
		s.mu.Lock()
		logf := s.logf
		s.mu.Unlock()
		return u.rpcError(ctx, "claude", space, logf)
	}
	return nil
}

type claudeMCPServerStatus struct {
	Name   string             `json:"name"`
	Status string             `json:"status"`
	Error  string             `json:"error"`
	Tools  *[]json.RawMessage `json:"tools"`
}

func parseClaudeMCPServers(raw json.RawMessage) ([]claudeMCPServerStatus, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var payload struct {
		MCPServers      []claudeMCPServerStatus `json:"mcpServers"`
		MCPServersSnake []claudeMCPServerStatus `json:"mcp_servers"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return nil, false
	}
	if payload.MCPServers != nil {
		return payload.MCPServers, true
	}
	if payload.MCPServersSnake != nil {
		return payload.MCPServersSnake, true
	}
	return nil, false
}

func claudeServerToolNames(rawTools []json.RawMessage) []string {
	if len(rawTools) == 0 {
		return nil
	}
	names := make([]string, 0, len(rawTools))
	for _, entry := range rawTools {
		var name string
		if json.Unmarshal(entry, &name) == nil {
			if trimmed := strings.TrimSpace(name); trimmed != "" {
				names = append(names, trimmed)
			}
			continue
		}
		var obj struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(entry, &obj) == nil {
			if trimmed := strings.TrimSpace(obj.Name); trimmed != "" {
				names = append(names, trimmed)
			}
		}
	}
	return names
}

func isClaudeControlUnsupported(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "assistant_control_failed" {
		return false
	}
	// A server or transport failure can also say "unknown". Only a rejection
	// of the control itself identifies a CLI without mcp_status support.
	msg := strings.TrimRight(strings.ToLower(strings.TrimSpace(re.Message)), ".!")
	switch msg {
	case "unsupported", "not supported", "not implemented":
		return true
	}
	for _, subject := range []string{"mcp_status", "subtype", "control subtype", "control request", "request type"} {
		for _, marker := range []string{"unsupported", "unknown", "unrecognized", "not supported", "not implemented"} {
			if strings.Contains(msg, marker+" "+subject) || strings.HasSuffix(msg, subject+" is "+marker) ||
				strings.HasSuffix(msg, subject+" "+marker) {
				return true
			}
		}
	}
	return false
}

func claudePollPause(fixed time.Duration, step int) time.Duration {
	if fixed > 0 {
		return fixed
	}
	switch step {
	case 0:
		return 100 * time.Millisecond
	case 1:
		return 200 * time.Millisecond
	case 2:
		return 500 * time.Millisecond
	default:
		return time.Second
	}
}

func (s *ClaudeStartup) markReady() {
	s.mu.Lock()
	s.ready = true
	s.mu.Unlock()
}

// Await polls Claude's mcp_status control request until the Persona MCP server reports connected
// with at least one tool (and all required Space tools when space is true). On a failed or
// zero-tool server it attempts one mcp_reconnect recovery with its own budget. Older CLIs that
// omit mcp_status or the connected server's tools list are logged as unverified and allowed
// through so ObserveStart can check the actual first turn.
func (s *ClaudeStartup) Await(parent context.Context, space bool, call ClaudeCaller) error {
	s.mu.Lock()
	armed, ready, wait, reloadWait, poll, logf := s.armed, s.ready, s.wait, s.reloadWait, s.pollInterval, s.logf
	s.mu.Unlock()
	if !armed || ready {
		return nil
	}
	unverified := func(reason string) error {
		if logf != nil {
			logf("event=persona_mcp_unverified runtime=claude space=%t reason=%s", space, reason)
		}
		s.markReady()
		return nil
	}
	wait = cmp.Or(wait, DefaultClaudeStartupWait)
	reloadWait = cmp.Or(reloadWait, DefaultClaudeReloadWait)
	deadline := time.Now().Add(wait)
	tick := time.NewTimer(time.Second)
	defer tick.Stop()
	reloaded := false
	lastStatus, lastDetail := "", ""
	for step := 0; ; step++ {
		ctx, cancel := context.WithDeadline(parent, deadline)
		raw, statusErr := call(ctx, map[string]any{"subtype": "mcp_status"})
		expired := ctx.Err() != nil
		cancel()
		if err := parent.Err(); err != nil {
			return err
		}
		if expired {
			return &Unavailable{reason: "startup_timeout", detail: firstText(lastDetail, "status="+lastStatus)}
		}
		if statusErr != nil {
			switch {
			case isClaudeControlUnsupported(statusErr):
				return unverified("legacy_cli")
			case errors.Is(statusErr, io.EOF):
				// Preserve process-exit classification (missing command, refused session ID, stderr tail).
				return statusErr
			case errors.Is(statusErr, context.DeadlineExceeded):
				return &Unavailable{reason: "startup_timeout", detail: firstText(lastDetail, statusErr.Error())}
			default:
				var re *rpc.Error
				if errors.As(statusErr, &re) && re.Code == "assistant_control_failed" {
					return &Unavailable{reason: "startup_failed", detail: re.Message}
				}
				return &Unavailable{reason: "startup_failed", detail: statusErr.Error()}
			}
		}
		servers, supported := parseClaudeMCPServers(raw)
		if !supported {
			return unverified("legacy_cli")
		}
		var server claudeMCPServerStatus
		found := false
		if i := slices.IndexFunc(servers, func(v claudeMCPServerStatus) bool { return v.Name == "persona" }); i >= 0 {
			server, found = servers[i], true
		}
		status := ""
		var tools []string
		if !found {
			lastStatus = "absent"
		} else {
			status = strings.ToLower(strings.TrimSpace(server.Status))
			lastStatus = cmp.Or(status, "pending")
			if detail := strings.TrimSpace(server.Error); detail != "" {
				lastDetail = detail
			}
			if server.Tools != nil {
				tools = claudeServerToolNames(*server.Tools)
			}
		}
		pending := !found || status == "" || status == "pending" || status == "connecting" || status == "starting"
		connected := found && (status == "connected" || status == "ready")
		if connected && server.Tools == nil {
			return unverified("tools_omitted")
		}
		emptyConnected := connected && len(tools) == 0
		failed := found && !pending && (!connected || emptyConnected)
		var missing []string
		if connected && len(tools) > 0 && space {
			missing = MissingSpaceTools(tools)
		}
		switch {
		case failed && !reloaded:
			reloaded = true
			lastStatus, lastDetail = "", ""
			// Reconnect and the status probes that follow share one recovery budget.
			deadline = time.Now().Add(reloadWait)
			rctx, rcancel := context.WithDeadline(parent, deadline)
			_, rerr := call(rctx, map[string]any{"subtype": "mcp_reconnect", "serverName": server.Name})
			expired := rctx.Err() != nil
			rcancel()
			if perr := parent.Err(); perr != nil {
				return perr
			}
			if expired || errors.Is(rerr, context.DeadlineExceeded) || !time.Now().Before(deadline) {
				return &Unavailable{reason: "startup_timeout", detail: "mcp_reconnect"}
			}
			if rerr != nil {
				if errors.Is(rerr, io.EOF) {
					return rerr
				}
				return &Unavailable{reason: "startup_failed", detail: rerr.Error()}
			}
			continue
		case failed:
			detail := firstText(strings.TrimSpace(server.Error), lastDetail, "status="+status)
			if emptyConnected {
				detail = firstText(strings.TrimSpace(server.Error), "connected with 0 Persona MCP tools")
			}
			return &Unavailable{reason: "startup_failed", detail: detail}
		case len(missing) > 0:
			return &Unavailable{reason: "missing_tools", missing: missing}
		case connected && len(tools) > 0:
			s.markReady()
			return nil
		}
		if !tick.Stop() {
			select {
			case <-tick.C:
			default:
			}
		}
		pause := min(claudePollPause(poll, step), time.Until(deadline))
		tick.Reset(pause)
		select {
		case <-tick.C:
		case <-parent.Done():
			return parent.Err()
		}
		if !time.Now().Before(deadline) {
			return &Unavailable{reason: "startup_timeout", detail: firstText(lastDetail, "status="+lastStatus)}
		}
	}
}
