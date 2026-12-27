package exttools

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeAccessProvider struct {
	known    map[string]bool
	readOnly map[string]bool
}

func (f *fakeAccessProvider) ToolAccess(name string) (bool, bool) {
	k := f.known[name]
	return k, f.readOnly[name]
}

func (f *fakeAccessProvider) ConnectorTool(name string) bool {
	return f.known[name]
}

func (f *fakeAccessProvider) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) {
	return nil, nil
}

func (f *fakeAccessProvider) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}

func TestAccessForAuthorityFirstAndFailClosed(t *testing.T) {
	p := &fakeAccessProvider{known: map[string]bool{"lark_messages": true, "computer_run": true},
		readOnly: map[string]bool{"lark_messages": true}}
	cases := []struct {
		name string
		want proto.ToolAccess
	}{
		{"lark_messages", proto.ToolAccessRead},         // registry authority
		{"computer_run", proto.ToolAccessWrite},         // registry says write
		{"kb_search", proto.ToolAccessRead},             // built-in read table
		{"totally_unknown_tool", proto.ToolAccessWrite}, // fail closed
		{"todo_create", proto.ToolAccessWrite},          // state-changing never read
	}
	for _, tc := range cases {
		if got := AccessFor(tc.name, p); got != tc.want {
			t.Errorf("AccessFor(%s) = %s, want %s", tc.name, got, tc.want)
		}
	}
	// A nil provider still falls back to the built-in table and fails closed.
	if got := AccessFor("kb_get", nil); got != proto.ToolAccessRead {
		t.Fatalf("nil provider kb_get = %s", got)
	}
	if got := AccessFor("mystery", nil); got != proto.ToolAccessWrite {
		t.Fatalf("nil provider mystery = %s", got)
	}
}

func TestAccessForRejectsMixedOrUnprovenBuiltinTools(t *testing.T) {
	// These tools can write, approve, record progress/decisions, advance resources,
	// spend model requests, notify a session, or have no read-only implementation to prove.
	// A missing authoritative registry classification must never admit them to code_exec.
	names := []string{
		"agent_modes", "browser_fetch_download", "browser_look", "computer_state",
		"connector_inbox_things", "decision_record", "decisions_query", "direction_name",
		"health_intake", "health_strength", "iphone_status", "kb_relations",
		"leader_progress", "meeting_upcoming", "model_probe", "persona_settings",
		"resource_get", "resource_lane", "resource_status", "space_local_review",
		"task_decisions", "task_gates", "task_links", "task_trace", "todo_workspace",
		"view_show", "voice_answer_card", "watch_source", "workspace_attention_prefs",
		"workspace_directions", "workspace_profiles", "workspace_progress_read",
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			if got := AccessFor(name, nil); got != proto.ToolAccessWrite {
				t.Fatalf("AccessFor(%q, nil) = %q, want fail-closed write", name, got)
			}
			if builtinReadOnly[name] {
				t.Fatalf("%s remains in builtinReadOnly", name)
			}
		})
	}
}

func TestAccessForKeepsReadOnlyReads(t *testing.T) {
	for _, name := range []string{
		"kb_search", "todo_list", "task_get", "conversation_read", "agent_read",
		"expand_event",
		"direction_get", "inbox_get", "mail_read", "mail_mailboxes", "meeting_bookings", "github_read",
		"subscription_dry_run", "rulebook_read", "cloud_hosts", "phone_write_queue_list",
		"model_profile_get", "view_get", "owner_messages", "bgjob_status", "dispatch_read",
	} {
		if got := AccessFor(name, nil); got != proto.ToolAccessRead {
			t.Errorf("AccessFor(%q, nil) = %q, want read", name, got)
		}
	}
}

func TestCodeModeAllowedProjection(t *testing.T) {
	if CodeModeEnabled(nil) {
		t.Fatal("unset must be off")
	}
	on := true
	if !CodeModeEnabled(&on) {
		t.Fatal("explicit true must be on")
	}
	// Only owner assistant, non-guest, full tool set.
	if !CodeModeAllowed(true, true, false, "") {
		t.Fatal("owner full set should allow")
	}
	for _, tc := range []struct {
		enabled, assistant, guest bool
		toolSet                   string
	}{
		{false, true, false, ""},
		{true, false, false, ""},
		{true, true, true, ""},
		{true, true, false, "supervise"},
		{true, true, false, "desktop"},
	} {
		if CodeModeAllowed(tc.enabled, tc.assistant, tc.guest, tc.toolSet) {
			t.Errorf("must deny %+v", tc)
		}
	}
}

func TestDiscoveryToolsProjectsAccessAndFlag(t *testing.T) {
	out := map[string]any{}
	raw := []proto.Tool{{Name: "kb_search"}, {Name: "todo_create"}, {Name: "expand_event"}}
	p := &fakeAccessProvider{known: map[string]bool{}, readOnly: map[string]bool{}}
	tools, ok, guest := DiscoveryTools(out, raw, p, true, true, false, "")
	if !ok || guest {
		t.Fatalf("ok=%v guest=%v", ok, guest)
	}
	if len(tools) != 3 || tools[0].Access != proto.ToolAccessRead || tools[1].Access != proto.ToolAccessWrite ||
		tools[2].Name != "expand_event" || tools[2].Access != proto.ToolAccessRead {
		t.Fatalf("access projection wrong: %+v", tools)
	}
	if out[CodeModeWireKey] != true {
		t.Fatalf("code_mode flag = %v", out[CodeModeWireKey])
	}
	// Restricted tool set projects false but still fills access.
	out2 := map[string]any{}
	_, _, _ = DiscoveryTools(out2, raw, p, true, true, false, "supervise")
	if out2[CodeModeWireKey] != false {
		t.Fatal("restricted tool set must not enable code_mode")
	}
}

func TestCodeModeLevelProjectionKeepsLegacyBool(t *testing.T) {
	out := map[string]any{}
	_, _, _ = DiscoveryToolsWithLevel(out, []proto.Tool{}, nil, codemode.LevelWrite, true, false, "")
	if out[CodeModeWireKey] != true || out[CodeModeLevelWireKey] != codemode.LevelWrite {
		t.Fatalf("write projection = %#v", out)
	}
	legacy := true
	if got := codemode.Resolve("", &legacy); got != codemode.LevelRead {
		t.Fatalf("legacy true level = %q, want read", got)
	}
	if got := codemode.Resolve("primary", &legacy); got != codemode.LevelPrimary {
		t.Fatalf("explicit level = %q, want primary", got)
	}
}

func TestCodeWriteOfferAcceptsAdvertisedTaskUpdateAndLegacyAlias(t *testing.T) {
	for _, name := range []string{"task_update", "todo_update"} {
		t.Run(name, func(t *testing.T) {
			digest, err := CodeWriteOffer(t.Context(), "machine", "session", name, nil, func(context.Context, string, string, bool, bool) ([]proto.Tool, error) {
				return []proto.Tool{{Name: name, InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`)}}, nil
			})
			if err != nil || digest == "" {
				t.Fatalf("CodeWriteOffer(%q) = %q, %v", name, digest, err)
			}
		})
	}
}

func TestCodeWriteTargetNamesProjectsOnlyOfferableWrites(t *testing.T) {
	p := &fakeAccessProvider{
		known:    map[string]bool{"connector_write": true, "connector_read": true},
		readOnly: map[string]bool{"connector_read": true},
	}
	tools := []proto.Tool{
		{Name: "task_update", Access: proto.ToolAccessWrite},
		{Name: "todo_update", Access: proto.ToolAccessWrite},
		{Name: "message_send", Access: proto.ToolAccessWrite},
		{Name: "persona_settings", Access: proto.ToolAccessWrite},
		{Name: "connector_write", Access: proto.ToolAccessWrite},
		{Name: "connector_read", Access: proto.ToolAccessRead},
		{Name: "kb_update", Access: proto.ToolAccessWrite},
		{Name: "kb_search", Access: proto.ToolAccessRead},
	}
	got := CodeWriteTargetNames(p, tools)
	want := []string{"connector_write", "message_send", "persona_settings", "task_update", "todo_update"}
	if !slices.Equal(got, want) {
		t.Fatalf("CodeWriteTargetNames = %v, want %v", got, want)
	}
	// A plan cannot prepare a message, so the plan list leaves it out.
	want = []string{"connector_write", "persona_settings", "task_update", "todo_update"}
	if got := CodePlanTargetNames(p, tools); !slices.Equal(got, want) {
		t.Fatalf("CodePlanTargetNames = %v, want %v", got, want)
	}

	// A nil provider still projects the built-in offers and never panics.
	if got := CodeWriteTargetNames(nil, []proto.Tool{{Name: "task_update", Access: proto.ToolAccessWrite}}); !slices.Equal(got, []string{"task_update"}) {
		t.Fatalf("nil provider targets = %v", got)
	}
}

func TestCodeWriteTargetsForReplyOnlyOnWriteLevels(t *testing.T) {
	tools := []proto.Tool{{Name: "task_update", Access: proto.ToolAccessWrite}}
	for _, level := range []codemode.Level{codemode.LevelOff, codemode.LevelRead} {
		out := map[string]any{CodeModeLevelWireKey: level}
		CodeWriteTargetsForReply(out, nil, tools)
		if len(out) != 1 {
			t.Fatalf("level %q must omit write and plan targets: %v", level, out)
		}
	}

	out := map[string]any{CodeModeLevelWireKey: codemode.LevelWrite}
	CodeWriteTargetsForReply(out, nil, tools)
	got, ok := out[CodeModeWriteToolsWireKey].([]string)
	if !ok || !slices.Equal(got, []string{"task_update"}) {
		t.Fatalf("write reply targets = %#v", out[CodeModeWriteToolsWireKey])
	}
	// The manager always writes a non-nil slice, including the empty case, so an
	// older MCP process can distinguish an empty target set from an old manager.
	out = map[string]any{CodeModeLevelWireKey: codemode.LevelWrite}
	CodeWriteTargetsForReply(out, nil, nil)
	if _, ok := out[CodeModeWriteToolsWireKey].([]string); !ok {
		t.Fatalf("empty targets must be a non-nil slice: %#v", out)
	}
	if got, ok := out[CodeModePlanToolsWireKey].([]string); !ok || got == nil {
		t.Fatalf("empty plan targets must be a non-nil slice: %#v", out)
	}
}
