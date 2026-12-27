package mcpserver

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/toolfold"
)

const (
	// defaultMCPMaxResultBytes caps runaway MCP tool outputs at the Go stdio boundary while staying
	// above explicit 40 KB read requests (agent_read/conversation_read/a2a_read/kb_get/agents_list).
	// Callers on hosts with tighter truncation caps (e.g. ~10 KB) can override via PERSONA_MCP_MAX_RESULT_BYTES.
	defaultMCPMaxResultBytes = 48 * 1024
	minMCPMaxResultBytes     = 512
	maxMCPMaxResultBytes     = 256 * 1024
)

func configuredMCPMaxResultBytes() int {
	raw := strings.TrimSpace(os.Getenv("PERSONA_MCP_MAX_RESULT_BYTES"))
	if raw == "" {
		return defaultMCPMaxResultBytes
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < minMCPMaxResultBytes {
		return defaultMCPMaxResultBytes
	}
	return min(n, maxMCPMaxResultBytes)
}

func skipResultGuard(toolName string) bool {
	if plain() {
		return true
	}
	switch toolName {
	case "persona_tools_search", workSearchName:
		return true
	default:
		return false
	}
}

// settingsReadArgs is the subset of persona_settings arguments the guard reads to
// page an oversized JSON get/list result. The owner still validates and executes the
// call; unknown fields are ignored here.
type settingsReadArgs struct {
	Action   string `json:"action"`
	Key      string `json:"key"`
	Offset   int    `json:"offset"`
	MaxBytes int    `json:"max_bytes"`
}

// isSettingsReadAction is a positive allowlist: only reads may receive a
// continuation page, so a model is never told to repeat a mutating call. An empty
// action defaults to list per the tool schema.
func isSettingsReadAction(action string) bool {
	switch action {
	case "", "list", "get":
		return true
	default:
		return false
	}
}

// settingsPageLimit applies the caller's optional max_bytes while keeping the
// configured guard cap as the hard ceiling and a usable envelope floor.
func settingsPageLimit(globalCap, requested int) int {
	limit := globalCap
	if requested > 0 {
		// The JSON page envelope needs room; schema documents minimum 512.
		if requested < minMCPMaxResultBytes && globalCap >= minMCPMaxResultBytes {
			requested = minMCPMaxResultBytes
		}
		limit = min(limit, requested)
	}
	return limit
}

// guardToolResult applies a defensive head+tail + error-line guard to oversized Persona MCP
// text results so host runtimes do not head-truncate away conclusions, links, or error lines.
// args, when available, lets JSON settings reads continue byte pages with their offset.
func guardToolResult(toolName string, res *proto.ToolResult, args ...json.RawMessage) {
	guardToolResultWithLimit(toolName, res, configuredMCPMaxResultBytes(), args...)
}

func guardToolResultWithLimit(toolName string, res *proto.ToolResult, maxBytes int, args ...json.RawMessage) {
	if res == nil || maxBytes <= 0 || skipResultGuard(toolName) {
		return
	}
	label := toolName
	if label == "" {
		label = "mcp tool"
	}
	var callArgs settingsReadArgs
	if len(args) > 0 && len(args[0]) > 0 {
		_ = json.Unmarshal(args[0], &callArgs)
	}
	for i := range res.Content {
		text := res.Content[i].Text
		if res.Content[i].Type != "text" || text == "" {
			continue
		}
		// A head/tail marker spliced inside JSON makes a successful envelope unparseable.
		// Read-only persona_settings calls get a bounded JSON byte page whose data chunks
		// reconstruct the exact value; writes and other tools keep the head+tail guard.
		if !res.IsError && toolName == toolfold.SettingsToolName &&
			isSettingsReadAction(callArgs.Action) && json.Valid([]byte(text)) {
			pageLimit := settingsPageLimit(maxBytes, callArgs.MaxBytes)
			// A continuation may omit max_bytes: its offset still requires paging
			// even when the whole value fits the global cap.
			if len(text) > pageLimit || callArgs.Offset > 0 {
				page := textfmt.JSONBytePage(text, callArgs.Offset, pageLimit, label, callArgs.Key)
				if len(page) <= pageLimit {
					res.Content[i].Text = page
					continue
				}
			}
		}
		if len(text) > maxBytes {
			res.Content[i].Text = textfmt.ShapeHeadTail(text, maxBytes, label)
		}
	}
}
