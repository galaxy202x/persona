package extmgr

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/hostmodule"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/identity"
)

// healthManifestWithTools declares the five device tools exactly like the
// compatibility manifest: read tools plus the two write tools, agents false.
func healthManifestWithTools(platform string) string {
	tool := func(id, access string) string {
		return fmt.Sprintf(`{"id":%q,"description":"%s","access":%q,"agents":false,
		  "input_schema":{"type":"object","properties":{}}}`, id, id, access)
	}
	var tools []string
	for _, name := range healthhost.DeviceToolNames() {
		access := wire.MCPToolAccessRead
		if healthhost.DeviceWriteTool(name) {
			access = wire.MCPToolAccessWrite
		}
		tools = append(tools, tool(name, access))
	}
	return fmt.Sprintf(`{
  "manifest_version": 1,
  "id": "health",
  "name": "Health",
  "version": "0.1.0",
  "engines": {"plugin_protocol": 1},
  "runtime": {"command": {%q: "mcptest"}},
  "contributes": {"mcp_tools": [%s]}
}`, platform, joinJSON(tools))
}

func joinJSON(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += ","
		}
		out += p
	}
	return out
}

// TestHostToolsDeduplicateRestoredManifestDeclarations proves the mixed-version
// contract: the compatibility manifest still declares the five names for older
// managers, but on a manager with the host seam each name is offered exactly once
// as a host-managed tool and never through the manifest path.
func TestHostToolsDeduplicateRestoredManifestDeclarations(t *testing.T) {
	h, _ := extensionTestHub(t)

	// Host seam is configured before preview/install: the registry lets the
	// implementing health extension carry the reserved names for old managers.
	h.opts.HostTools = func(extensionID string) []HostToolDecl {
		if extensionID != healthhost.ProviderID {
			return nil
		}
		out := make([]HostToolDecl, 0, len(healthhost.DeviceToolNames()))
		for _, name := range healthhost.DeviceToolNames() {
			access := wire.MCPToolAccessRead
			if healthhost.DeviceWriteTool(name) {
				access = wire.MCPToolAccessWrite
			}
			out = append(out, HostToolDecl{ID: hostmodule.HostToolID(name), Access: access})
		}
		return out
	}
	h.opts.HostSpaceBound = func(extensionID, toolID string) bool {
		return extensionID == healthhost.ProviderID && slices.Contains(healthhost.DeviceToolNames(), toolID)
	}
	admit := true
	h.opts.HostSpaceAdmit = func(_ context.Context, extensionID, toolID string, call exttools.SpaceCall, got exttools.SpaceBinding) bool {
		// Mirrors the Health claim/space predicate: guests and visitors never pass.
		return extensionID == healthhost.ProviderID &&
			slices.Contains(healthhost.DeviceToolNames(), toolID) &&
			!call.Guest() && !call.Visitor() &&
			got.Space() == identity.SpaceHealth && admit
	}

	dir := declarativePackage(t, healthManifestWithTools(runtime.GOOS+"-"+runtime.GOARCH))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := fmt.Sprintf("#!/bin/sh\nPERSONA_TEST_PLUGIN=mcptools exec %q \"$@\"\n", self)
	if err := os.WriteFile(filepath.Join(dir, "mcptest"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	installForTest(t, h, dir)
	waitLong(t, "health extension registered", func() bool {
		hp := h.extensions.get(healthhost.ProviderID)
		return hp != nil && hp.proc != nil
	})

	// Exactly one offer per name, and it is the host-managed one.
	seen := map[string]offeredTool{}
	for _, tool := range h.offeredTools(t.Context()) {
		name := string(tool.item.ID)
		if !slices.Contains(healthhost.DeviceToolNames(), name) {
			continue
		}
		if _, dup := seen[name]; dup {
			t.Fatalf("duplicate offer for %s", name)
		}
		if !tool.hostManaged {
			t.Fatalf("%s must be host-managed, got manifest offer", name)
		}
		seen[name] = tool
	}
	if len(seen) != len(healthhost.DeviceToolNames()) {
		t.Fatalf("offers = %v, want all five names", seen)
	}

	// AgentTools emits no duplicate manifest schema for host-owned names.
	_, assistantOnly := h.AgentTools(t.Context(), true)
	for _, name := range healthhost.DeviceToolNames() {
		if mcpTestHasTool(assistantOnly, name) {
			t.Fatalf("manifest definition leaked into assistant tools for %s", name)
		}
	}

	// The direct manifest read path must not serve a host-owned name without the gate.
	provider := h.extensions.reg.SnapshotExact(healthhost.ProviderID)
	if provider == nil {
		t.Fatal("health provider missing")
	}
	slot := Installation{host: h, provider: provider}
	// Ownership is withheld before runtime readiness, so the direct read path
	// cannot serve the manifest copy even in a harness without a reconciled slot.
	if _, ok := slot.ReadTool(t.Context(), healthhost.DeviceQueryTool); ok {
		t.Fatal("ReadTool must not expose a host-managed name from the manifest")
	}

	// Discovery/execution decisions stay fail-closed through the shared space policy.
	scope := db.ExtensionInstallationScope(provider.Record.StorageKey(), provider.Record.InstalledAt)
	binding := exttools.NewSpaceBinding(identity.SpaceHealth, identity.SpaceHealth, provider.Record.ID, scope)
	offers := h.ToolOffers()
	for _, name := range healthhost.DeviceToolNames() {
		if _, ok := offers[name]; !ok {
			t.Fatalf("ToolOffers missing %s", name)
		}
	}
	healthCall := exttools.NewSpaceCall(true, identity.SpaceHealth, true, "conv-1", false, false)
	if !exttools.SpaceCallAllowed(t.Context(), h, healthCall, healthhost.DeviceQueryTool, binding) {
		t.Fatal("owner in the Health space must be admitted")
	}
	negative := []struct {
		name string
		call exttools.SpaceCall
	}{
		{"main chat", exttools.NewSpaceCall(true, "", false, "conv-1", false, false)},
		{"coding agent", exttools.NewSpaceCall(false, identity.SpaceHealth, true, "agent-1", false, false)},
		{"wrong space", exttools.NewSpaceCall(true, "travel", true, "conv-1", false, false)},
		{"guest", exttools.NewSpaceCall(true, identity.SpaceHealth, true, "conv-1", true, false)},
	}
	for _, tc := range negative {
		t.Run(tc.name, func(t *testing.T) {
			if exttools.SpaceCallAllowed(t.Context(), h, tc.call, healthhost.DeviceQueryTool, binding) {
				t.Fatalf("%s must not see the host tool", tc.name)
			}
			if exttools.SpaceCallAllowed(t.Context(), h, tc.call, healthhost.WorkoutReportTool, binding) {
				t.Fatalf("%s must not see the write host tool", tc.name)
			}
		})
	}

	admit = false
	if exttools.SpaceCallAllowed(t.Context(), h, healthCall, healthhost.DeviceQueryTool, binding) {
		t.Fatal("a false domain admission must deny even with a valid binding")
	}
}

// The atomic dispatch gate refuses an unauthorized call even when the manifest
// contribution was restored: the resolved offer is host-managed and bound.
func TestHostDedupeDispatchGateRejectsUnauthorizedScope(t *testing.T) {
	h, _ := extensionTestHub(t)
	h.opts.HostTools = func(extensionID string) []HostToolDecl {
		if extensionID != healthhost.ProviderID {
			return nil
		}
		out := make([]HostToolDecl, 0, len(healthhost.DeviceToolNames()))
		for _, name := range healthhost.DeviceToolNames() {
			access := wire.MCPToolAccessRead
			if healthhost.DeviceWriteTool(name) {
				access = wire.MCPToolAccessWrite
			}
			out = append(out, HostToolDecl{ID: hostmodule.HostToolID(name), Access: access})
		}
		return out
	}
	h.opts.HostSpaceBound = func(extensionID, toolID string) bool {
		return extensionID == healthhost.ProviderID && toolID == healthhost.TellListTool
	}
	h.opts.HostSpaceAdmit = func(context.Context, string, string, exttools.SpaceCall, exttools.SpaceBinding) bool {
		return true
	}
	dir := declarativePackage(t, healthManifestWithTools(runtime.GOOS+"-"+runtime.GOARCH))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := fmt.Sprintf("#!/bin/sh\nPERSONA_TEST_PLUGIN=mcptools exec %q \"$@\"\n", self)
	if err := os.WriteFile(filepath.Join(dir, "mcptest"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	installForTest(t, h, dir)
	waitLong(t, "health extension registered", func() bool {
		hp := h.extensions.get(healthhost.ProviderID)
		return hp != nil && hp.proc != nil
	})

	provider := h.extensions.reg.SnapshotExact(healthhost.ProviderID)
	scope := db.ExtensionInstallationScope(provider.Record.StorageKey(), provider.Record.InstalledAt)
	binding := exttools.NewSpaceBinding(identity.SpaceHealth, identity.SpaceHealth, provider.Record.ID, scope)

	// Main-chat scope: CallTool resolves the offer so the atomic gate can refuse it.
	mainCtx := connector.WithToolCallScope(t.Context(), true, false)
	res, handled := h.CallTool(mainCtx, "server", "conv-main", healthhost.TellListTool, nil, true)
	if !handled {
		t.Fatal("the host offer must resolve before the gate refuses it")
	}
	if !res.IsError {
		t.Fatalf("main chat must not reach the tool: %+v", res)
	}

	// Coding agents never resolve a host-bound offer (agents=false), so the name
	// is unknown to them and no manifest path executes it either.
	agentCtx := connector.WithSpaceToolCallScope(
		t.Context(), true, identity.SpaceHealth, true, false, "conv-agent", binding)
	res, handled = h.CallTool(agentCtx, "server", "conv-agent", healthhost.TellListTool, nil, false)
	if handled && !res.IsError {
		t.Fatalf("coding agent must not reach the host tool: handled=%v %+v", handled, res)
	}
}

// A contribution switched off in the extension details must remove the
// host-managed offer as well: the HostTools walk reads the live record, not the
// effective manifest, so it has to honor DisabledContributions explicitly.
func TestHostToolsHonorDisabledContributionSwitch(t *testing.T) {
	h, _ := extensionTestHub(t)
	hostDecls := func(extensionID string) []HostToolDecl {
		if extensionID != healthhost.ProviderID {
			return nil
		}
		out := make([]HostToolDecl, 0, len(healthhost.DeviceToolNames()))
		for _, name := range healthhost.DeviceToolNames() {
			access := wire.MCPToolAccessRead
			if healthhost.DeviceWriteTool(name) {
				access = wire.MCPToolAccessWrite
			}
			out = append(out, HostToolDecl{ID: hostmodule.HostToolID(name), Access: access})
		}
		return out
	}
	h.opts.HostTools = hostDecls
	h.opts.HostSpaceBound = func(extensionID, toolID string) bool {
		return extensionID == healthhost.ProviderID &&
			slices.Contains(healthhost.DeviceToolNames(), toolID)
	}
	h.opts.HostSpaceAdmit = func(context.Context, string, string, exttools.SpaceCall, exttools.SpaceBinding) bool {
		return true
	}

	dir := declarativePackage(t, healthManifestWithTools(runtime.GOOS+"-"+runtime.GOARCH))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := fmt.Sprintf("#!/bin/sh\nPERSONA_TEST_PLUGIN=mcptools exec %q \"$@\"\n", self)
	if err := os.WriteFile(filepath.Join(dir, "mcptest"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	installForTest(t, h, dir)
	waitLong(t, "health extension registered", func() bool {
		hp := h.extensions.get(healthhost.ProviderID)
		return hp != nil && hp.proc != nil
	})

	if known, _ := h.ToolAccess(healthhost.TellListTool); !known {
		t.Fatal("host tool must be offered before the contribution switch is turned off")
	}

	mux := h.routes()
	token := h.cfg.Token
	path := "/api/v1/extensions/" + healthhost.ProviderID +
		"/-/contributions/mcp_tools/" + healthhost.TellListTool
	if code, out := call(t, mux, "PUT", path, token, `{"enabled":false}`); code != 200 {
		t.Fatalf("disable contribution: code=%d out=%v", code, out)
	}

	if known, _ := h.ToolAccess(healthhost.TellListTool); known {
		t.Fatal("disabled host contribution must not be offered")
	}
	if _, ok := h.ToolOffers()[healthhost.TellListTool]; ok {
		t.Fatal("ToolOffers still contains the disabled host tool")
	}
	for _, tool := range h.offeredTools(t.Context()) {
		if string(tool.item.ID) == healthhost.TellListTool {
			t.Fatalf("offeredTools still emits %s: %+v", healthhost.TellListTool, tool)
		}
	}
	if known, _ := h.ToolAccess(healthhost.DeviceQueryTool); !known {
		t.Fatal("the other device tools must stay offered")
	}

	provider := h.extensions.reg.SnapshotExact(healthhost.ProviderID)
	scope := db.ExtensionInstallationScope(provider.Record.StorageKey(), provider.Record.InstalledAt)
	binding := exttools.NewSpaceBinding(identity.SpaceHealth, identity.SpaceHealth, provider.Record.ID, scope)
	healthCtx := connector.WithSpaceToolCallScope(
		t.Context(), true, identity.SpaceHealth, true, false, "conv-health", binding)
	if res, handled := h.CallTool(healthCtx, "server", "conv-health", healthhost.TellListTool, nil, true); handled {
		t.Fatalf("disabled host tool must not resolve or execute: result=%+v", res)
	}

	if code, out := call(t, mux, "PUT", path, token, `{"enabled":true}`); code != 200 {
		t.Fatalf("enable contribution: code=%d out=%v", code, out)
	}
	if known, _ := h.ToolAccess(healthhost.TellListTool); !known {
		t.Fatal("re-enabled host contribution must be offered again")
	}
}

// TestHostContributionEnabledOnlyHonorsDeclaredItems covers the 0.1.0 -> 0.1.1 upgrade regression: a stored
// mcp_tools/<name> disable key suppresses the host offer only while the installed full manifest still declares that
// item. Once the upgraded manifest drops the item, the stale key has no effect (docs/extensions/extensions.md,
// "Turning contributions on and off").
func TestHostContributionEnabledOnlyHonorsDeclaredItems(t *testing.T) {
	name := healthhost.DeviceToolNames()[0]
	key := extension.ContributionKey(mcpToolsPoint, name)

	declared, err := extension.Parse([]byte(healthManifestWithTools(runtime.GOOS + "-" + runtime.GOARCH)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(declared.Items(mcpToolsPoint), name) {
		t.Fatalf("test manifest must declare %s", name)
	}

	disabled := &extension.Extension{
		Record: extension.Record{DisabledContributions: []string{key}},
		Full:   declared,
	}
	if disabled.HostMCPToolEnabled(name) {
		t.Fatal("a declared mcp_tools item carrying a stored disable key must be suppressed")
	}

	enabled := &extension.Extension{Full: declared}
	if !enabled.HostMCPToolEnabled(name) {
		t.Fatal("a declared mcp_tools item without a disable key must stay offered")
	}

	raw, err := os.ReadFile("../../../extensions/health/persona-extension.json")
	if err != nil {
		t.Fatal(err)
	}
	upgraded, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(upgraded.Items(mcpToolsPoint), name) {
		t.Fatalf("the published Health manifest must no longer declare %s", name)
	}
	staleKey := &extension.Extension{
		Record: extension.Record{DisabledContributions: []string{key}},
		Full:   upgraded,
	}
	if !staleKey.HostMCPToolEnabled(name) {
		t.Fatal("a disable key for an mcp_tools item removed by the upgrade must have no effect")
	}
}
