// MCP discovery queries, catalog snapshots and visibility-cache helpers for
// resident processes.
package localext

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A watch cursor is not caller identity. Always use the node's current resolution
// and discard the cursor when an initially unknown pane becomes identifiable.
func Query(input json.RawMessage, session string, assistant, guest bool) assistantwire.MCPToolsQuery {
	var cursor struct {
		Revision string `json:"revision"`
		Session  string `json:"session"`
	}
	_ = json.Unmarshal(input, &cursor)
	params := assistantwire.MCPToolsQuery{Assistant: assistant, SessionID: wireids.SessionID(session), Guest: guest, WithVisibility: true}
	if cursor.Session == session {
		params.Revision = cursor.Revision
	}
	return params
}

// claudeDiscoveryBudgetBytes is the default Claude Code discovery budget negotiated by the MCP connection.
const claudeDiscoveryBudgetBytes = 40_000

// agyDiscoveryBudgetBytes is the discovery budget injected by integrations/antigravity/mcp-proxy.mjs (AGENT_BUDGET).
const agyDiscoveryBudgetBytes = 26_000

// PrewarmQuery builds the ordinary discovery snapshot a runtime launch can warm before its first MCP list.
// An override carries the exact query shape of a specific runtime; the canonical session always wins.
func PrewarmQuery(session string, assistant bool, override ...assistantwire.MCPToolsQuery) assistantwire.MCPToolsQuery {
	if len(override) > 0 {
		query := override[0]
		query.SessionID = wireids.SessionID(session)
		return query
	}
	return assistantwire.MCPToolsQuery{SessionID: wireids.SessionID(session), Assistant: assistant, WithVisibility: true}
}

// ClaudePrewarmQuery matches the query local_routes builds for a non-guest Claude Code MCP process. CallerCwd and
// ToolSet are part of the snapshot key, as are the compact-surface flags and the client budget, so omitting any of
// them would start a discovery that the real tools/list caller can never join.
func ClaudePrewarmQuery(session, cwd, toolSet string) assistantwire.MCPToolsQuery {
	return assistantwire.MCPToolsQuery{
		SessionID:            wireids.SessionID(session),
		Assistant:            true,
		CallerCwd:            cwd,
		ToolSet:              toolSet,
		WithVisibility:       true,
		WithSOTASurface:      true,
		WithSOTASurfaceScene: true,
		SOTAClient: &assistantwire.SOTAClientBudget{
			Client:      assistantwire.CapabilityBudgetClaudeCode,
			BudgetBytes: claudeDiscoveryBudgetBytes,
		},
	}
}

// AgyAssistantPrewarmQuery matches the query local_routes builds for a non-guest Antigravity assistant MCP process
// (mcp-proxy.mjs injects persona/toolBudgetBytes=26000 and personad mcp sends the compact-surface flags with client
// antigravity). Without these fields, prewarmMCPDiscovery caches under a different key than the real tools/list call.
func AgyAssistantPrewarmQuery(session string) assistantwire.MCPToolsQuery {
	return assistantwire.MCPToolsQuery{
		SessionID:            wireids.SessionID(session),
		Assistant:            true,
		WithVisibility:       true,
		WithSOTASurface:      true,
		WithSOTASurfaceScene: true,
		SOTAClient: &assistantwire.SOTAClientBudget{
			Client:      assistantwire.CapabilityBudgetAntigravity,
			BudgetBytes: agyDiscoveryBudgetBytes,
		},
	}
}

// AgyPrewarmQuery returns the Antigravity prewarm query matching local_routes for assistant or coding-agent sessions.
func AgyPrewarmQuery(session string, assistant bool) assistantwire.MCPToolsQuery {
	if assistant {
		return AgyAssistantPrewarmQuery(session)
	}
	return PrewarmQuery(session, false)
}

func Clone(res assistantwire.MCPToolsReply) assistantwire.MCPToolsReply {
	out := res
	out.SOTALoading = slices.Clone(res.SOTALoading)
	if res.Tools != nil {
		tools := make([]proto.Tool, len(res.Tools))
		for i, t := range res.Tools {
			t.InputSchema = bytes.Clone(t.InputSchema)
			t.Shell = slices.Clone(t.Shell)
			tools[i] = t
		}
		out.Tools = tools
	}
	if res.SOTABudgets != nil {
		b := *res.SOTABudgets
		out.SOTABudgets = &b
	}
	if res.ToolVisibility != nil {
		v := *res.ToolVisibility
		v.Allowlist = slices.Clone(v.Allowlist)
		v.Denylist = slices.Clone(v.Denylist)
		out.ToolVisibility = &v
	}
	return out
}

// probeTimeout is the most a start or a message waits for its catalog check.
const probeTimeout = 2 * time.Second

// Probe bypasses the directory cache. A failed probe or an older hub provides
// no evidence of a change, so leave the resident process alone.
// Only the check before a message to an idle process sets idleSend (Stale): a start needs what the hub lists now.
func Probe(ctx context.Context, discover func(context.Context, assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error), session, cwd, set string, guest, idleSend bool) string {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	q := assistantwire.MCPToolsQuery{SessionID: wireids.SessionID(session), Assistant: true, Guest: guest, CallerCwd: cwd, ToolSet: set, WithVisibility: true, CatalogOnly: true, IdleSendCheck: idleSend}
	res, err := discover(ctx, q)
	if err != nil || res.Error != "" {
		return ""
	}
	return res.CatalogDigest
}

// Stale reports whether the catalog is no longer the one a process started with, whose digest startup returns.
// The check before an idle send can be answered with the phones' tools as listed a moment ago. Those may differ from
// the process's while the phones' current ones do not, so a difference counts only when a probe without the mark, which
// always asks the hub, finds one too. The two share one timeout. When a slow first leaves the second too little of it,
// the message goes in as if nothing changed, and the next one's check starts from the list the first fetched.
func Stale(ctx context.Context, discover func(context.Context, assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error), session, cwd, set string, guest, idleSend bool, startup func() string) bool {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	differs := func(idleSend bool) bool {
		digest := Probe(ctx, discover, session, cwd, set, guest, idleSend)
		return digest != "" && digest != startup()
	}
	return differs(idleSend) && (!idleSend || differs(false))
}
