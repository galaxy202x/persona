package platformtest

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	relayText    = "Placeholder ID TEST-0001"
	opsKeyPrompt = "Ops cleanup: revoke the deprecated gateway api_key (redacted ***) in the password vault and remove the obsolete secret config."
)

func cardDest(target string) string {
	return i18n.T(i18n.Default, "assistant-health.outbound_destination", i18n.Args{"target": target})
}
func cardContent(content string) string {
	return i18n.T(i18n.Default, "assistant-health.outbound_content", i18n.Args{"content": content})
}
func cardTarget(key, name string) string {
	return i18n.T(i18n.Default, "assistant-health.outbound_target_"+key, i18n.Args{"name": name})
}
func cardReasonPrefix() string {
	return i18n.T(i18n.Default, "assistant-health.outbound_reason", i18n.Args{"reason": ""})
}
func cardCat(cat string) string { return i18n.T(i18n.Default, "assistant-health.outbound_cat_"+cat) }

func RelayTracks() []db.Track {
	return []db.Track{
		{Slug: "other-plain", Template: "space"},
		{Slug: "confirm", Template: "space", ConfigOverride: []byte(`{"usage":[{"scene":"hand_off","category":"*","rule":"confirm"}]}`)},
		{Slug: "redact", Template: "space", ConfigOverride: []byte(`{"usage":[{"scene":"lock_screen","category":"*","rule":"redact"}]}`)},
		{Slug: "restricted", Template: "space", ConfigOverride: []byte(`{"usage":[{"scene":"elsewhere","category":"*","rule":"minimal"}]}`)},
	}
}

func RelayDevices() []assistantwire.Device {
	return []assistantwire.Device{
		{ID: "qa-machine", Name: "qa-machine", Online: true, Reachable: true},
		{ID: "box", Name: "box", Online: true, Reachable: true},
		{ID: "member-hub", Name: "member-hub", Kind: "hub", Online: true, Reachable: true},
	}
}

func RelayChannelState() map[string]any {
	return map[string]any{
		"runs": []map[string]any{{
			"id":         "run_topic_1",
			"channel":    "feishu",
			"reply_to":   "om_1",
			"machine_id": "qa-machine",
			"session_id": "qa-main",
			"ext":        map[string]string{assistantwire.FeishuTopicMayOpenTodo: "1"},
		}},
	}
}

func SetupRelaySessions(set func(string, ...proto.Session), link func(string, string, string, string, string)) {
	set("qa-machine", RelayConversations()...)
	set("box", RelayAgents()...)
	set("member-hub", proto.Session{SessionID: "hub-worker", MachineID: "member-hub", Status: proto.StatusIdle})
	link("box", "child-plain", "qa-machine", "qa-plain-1", proto.SubagentOriginA2A)
	link("box", "child-health", "qa-machine", "qa-health-1", proto.SubagentOriginA2A)
	link("box", "task-child", "qa-machine", "task-parent", proto.SubagentOriginA2A)
}

func RelayConversations() []proto.Session {
	var rows []proto.Session
	add := func(id, space string) {
		rows = append(rows, proto.Session{SessionID: id, MachineID: "qa-machine", Space: space, Assistant: true, Status: proto.StatusIdle})
	}
	for _, id := range []string{"qa-main", "other", "outward", "private", "guest", "noted", "noted-restricted", "noted-plain", "main-segment"} {
		add(id, "")
	}
	for _, id := range []string{"qa-plain-1", "peer", "outward-source", "private-source", "guest-source", "noted-health-source", "noted-plain-source", "noted-restricted-source"} {
		add(id, "qa-plain")
	}
	for _, tc := range relayTaskCases {
		add("sender-"+tc.name, "qa-plain")
		add("recipient-"+tc.name, "")
	}
	add("task-parent", "qa-plain")
	add("qa-health-1", "health")
	add("other_plain", "other-plain")
	for _, space := range []string{"", "qa-plain"} {
		suffix := ""
		if space != "" {
			suffix = "-source"
			add("agent-source", space)
			rows[len(rows)-1].Assistant = false
			add("foreign-source", space)
			rows[len(rows)-1].Manager = "other-manager"
		}
		add("deleted"+suffix, space)
		rows[len(rows)-1].SetDeleted(true)
		add("hidden"+suffix, space)
		rows[len(rows)-1].SetHiddenByDirectory(true)
	}
	for _, slug := range []string{"confirm", "redact", "restricted", "unregistered"} {
		add(slug, slug)
	}
	return append(rows, proto.Session{MachineID: "qa-machine", SessionID: "agent"},
		proto.Session{MachineID: "qa-machine", SessionID: "foreign", Assistant: true, Manager: "other-manager"})
}

func RelayAgents() []proto.Session {
	return []proto.Session{
		{SessionID: "task-child", MachineID: "box", Status: proto.StatusIdle, IsSubagent: true},
		{SessionID: "child-plain", MachineID: "box", Cwd: "/work/research", Status: proto.StatusIdle, IsSubagent: true},
		{SessionID: "child-health", MachineID: "box", Cwd: "/work/health-sub", Status: proto.StatusIdle, IsSubagent: true},
		{SessionID: "stranger-agent", MachineID: "box", Cwd: "/code/app", Status: proto.StatusIdle},
		{SessionID: "own-worker", MachineID: "box", Cwd: "/code/app", Status: proto.StatusIdle},
		{SessionID: "noted-health-agent", MachineID: "box", Cwd: "/code/app", Status: proto.StatusIdle},
		{SessionID: "noted-restricted-agent", MachineID: "box", Cwd: "/code/app", Status: proto.StatusIdle},
		{SessionID: "qa-main", MachineID: "box", Assistant: true, Status: proto.StatusIdle},
	}
}

func RegisterRelayReaders(t *testing.T, ctx context.Context, guest func(context.Context, string, string, []string) error,
	origin func(context.Context, string, string, string, string, string), outward string) {
	t.Helper()
	for _, id := range []string{"guest", "guest-source"} {
		if err := guest(ctx, "qa-machine", id, []string{"kb_read"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"outward", "outward-source"} {
		origin(ctx, "qa-machine", id, outward, "", "")
	}
}

func RelayNotes() []db.ConversationSpace {
	return []db.ConversationSpace{
		{MachineID: "qa-machine", SessionID: "noted", Space: "health"},
		{MachineID: "qa-machine", SessionID: "noted-restricted", Space: "restricted"},
		{MachineID: "qa-machine", SessionID: "noted-plain", Space: "other-plain"},
		{MachineID: "qa-machine", SessionID: "noted-health-source", Space: "health"},
		{MachineID: "qa-machine", SessionID: "noted-restricted-source", Space: "restricted"},
		{MachineID: "qa-machine", SessionID: "noted-plain-source", Space: "other-plain"},
		{MachineID: "box", SessionID: "noted-health-agent", Space: "health"},
		{MachineID: "box", SessionID: "noted-restricted-agent", Space: "restricted"},
	}
}

func RelayLogicalIndex() map[[2]string]*db.LogicalConversation {
	return map[[2]string]*db.LogicalConversation{
		{"qa-machine", "qa-main"}: {
			MachineID: "qa-machine", SessionID: "qa-main", Epoch: 2,
			Segments: []logwire.Segment{
				{ID: "first", Ordinal: 1, MachineID: "qa-machine", SessionID: "qa-main", State: "retired"},
				{ID: "second", Ordinal: 2, MachineID: "qa-machine", SessionID: "main-segment", State: "active"},
			},
		},
	}
}

// OutboundChecks exercises the real conversation tool and the gate behind its destination lookup.
// The gate can see a stale destination even when a fresh tool lookup would refuse it earlier.
type OutboundChecks struct {
	Confirm     func(context.Context, string, string, string, string, bool, string, string, string, json.RawMessage) (bool, string, error)
	Mutate      func(context.Context, string, proto.Session, string, string, string, json.RawMessage, string) error
	Send        func(context.Context, string, json.RawMessage) (string, error)
	RunTool     func(context.Context, string, string, string, json.RawMessage) (string, error)
	PlanConfirm func(context.Context, string, string, string, string, string, string) bool
	// Follow says how caller may write to an Agent without the gate: "o" on its own open task, "i" inside the owner's
	// workspace, "-" neither.
	Follow   func(ctx context.Context, machine, caller, targetMachine, targetSession string) string
	Await    func() (proto.Interaction, bool)
	Action   func(context.Context, assistantwire.Action) (assistantwire.ActionResult, error)
	Kept     func(target, source, text string) bool
	Main     func(*testing.T, string)
	Pending  func() []proto.Interaction
	TagCalls func() int
}

func (c OutboundChecks) answer(t *testing.T, ctx context.Context, source, tool string, expired bool) {
	t.Helper()
	card, got := c.Await()
	if !got || !card.OwnerProposal || card.ToolName != tool || card.SessionID != source || card.ExpiresAt.Sub(card.CreatedAt) != 15*time.Minute {
		t.Fatalf("expected a 15 minute owner proposal for %s from %s, got %+v", tool, source, card)
	}
	answer := json.RawMessage(`{"allow":false}`)
	if expired {
		answer, _ = json.Marshal(proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired})
	}
	if _, err := c.Action(ctx, assistantwire.Action{Op: "answer", InteractionID: card.ID, Answer: answer}); err != nil {
		t.Fatal(err)
	}
}

func (c OutboundChecks) CheckTagTimeout(t *testing.T, ctx context.Context) {
	t.Helper()
	for i := range 2 {
		ok, outcome, err := c.Confirm(ctx, "qa-machine", "qa-plain-1", "box", "stranger-agent", false,
			"agent_send", "Summarize the findings.", "summary", nil)
		if err != nil || !ok || outcome != "" {
			t.Fatalf("attempt %d: timeout in ordinary space got ok=%v outcome=%q err=%v", i+1, ok, outcome, err)
		}
	}
	if len(c.Pending()) != 0 {
		t.Fatalf("timeout in ordinary space raised unexpected card: %+v", c.Pending())
	}
	// An unlisted source has no track defaults to fall back to, even when its empty slug matches main.
	c.checkMutation(t, ctx, "missing_source_tag_timeout", "missing-source", "qa-main", "qa-main", "conversation_send")
}

func (c OutboundChecks) CheckDescendant(t *testing.T, ctx context.Context) {
	t.Helper()
	for _, tool := range []string{"agent_send", "conversation_send"} {
		ok, outcome, err := c.Confirm(ctx, "qa-machine", "qa-plain-1", "box", "child-plain", false, tool, relayText, "summary", nil)
		if err != nil || !ok || outcome != "" {
			t.Fatalf("%s to own custody descendant got ok=%v outcome=%q err=%v", tool, ok, outcome, err)
		}
	}
}

func (c OutboundChecks) CheckLocalTask(t *testing.T, ctx context.Context,
	confirm func(context.Context, string, string, string, string, string, json.RawMessage) (bool, string, error),
	add func(context.Context, string, string, []string, string, string) error) {
	t.Helper()
	if ok, _, err := confirm(ctx, "qa-machine", "qa-main", "task_create", "Local task", "summary", nil); err != nil || !ok {
		t.Fatalf("local task: allowed=%v err=%v", ok, err)
	}
	if err := add(ctx, db.InfoCategoryConversation, "qa-main", []string{"health", "finance", "legal_id"}, db.InfoCategoryByUser, ""); err != nil {
		t.Fatal(err)
	}
}

func (c OutboundChecks) CheckTrackPolicies(t *testing.T, policy func(string) (confirm, redact, denyMain bool)) {
	t.Helper()
	for slug, want := range map[string][3]bool{"confirm": {true, false, false}, "redact": {false, true, false}, "restricted": {false, false, true}} {
		cf, rd, dm := policy(slug)
		if [3]bool{cf, rd, dm} != want {
			t.Fatalf("track %s policy = (%v,%v,%v), want %v", slug, cf, rd, dm, want)
		}
	}
}

func (c OutboundChecks) CheckHandoffsAndRelays(t *testing.T, ctx, outwardCtx context.Context) {
	t.Helper()
	c.CheckHandoffs(t, ctx)
	c.CheckRelays(t, ctx)
	c.CheckOutwardContext(t, outwardCtx)
}

func (c OutboundChecks) CheckHandoffs(t *testing.T, ctx context.Context) {
	t.Helper()
	destPrefix := cardDest("")
	contentPrefix := cardContent("")
	reasonPrefix := cardReasonPrefix()
	legalCat := cardCat("legal_id")
	for _, tc := range []struct {
		source, machine, target, tool, text string
		wantCard                            []string
	}{
		{"qa-main", "", "", "agent_start", relayText, []string{destPrefix, contentPrefix, relayText, reasonPrefix, legalCat}},
		{"qa-plain-1", "box", "stranger-agent", "agent_send", relayText, []string{destPrefix, "stranger-agent", contentPrefix, relayText, reasonPrefix, legalCat}},
		{"qa-health-1", "box", "child-health", "agent_send", "Sleep duration 7h", []string{destPrefix, "child-health", contentPrefix, "Sleep duration 7h", reasonPrefix, "health"}},
		{"qa-health-1", "", "", "task_create", "Sleep duration 7h", []string{cardDest(cardTarget("todo", "summary")), contentPrefix, "Sleep duration 7h", reasonPrefix, "health"}},
		{"qa-main", "qa-machine", "qa-health-1", "a2a_send", relayText, []string{destPrefix, "qa-health-1", contentPrefix, relayText, reasonPrefix, legalCat}},
		{"qa-main", "", "", "message_send", opsKeyPrompt, []string{cardDest(i18n.T(i18n.Default, "assistant-health.outbound_target_message")), contentPrefix, opsKeyPrompt, reasonPrefix, legalCat}},
		{"qa-main", "", "", "web_publish", opsKeyPrompt, []string{cardDest(cardTarget("web_publish", "summary")), contentPrefix, opsKeyPrompt, reasonPrefix, legalCat}},
		{"qa-main", "", "", "page", relayText, []string{cardDest(cardTarget("page", "summary")), contentPrefix, relayText, reasonPrefix, legalCat}},
	} {
		done := make(chan bool, 1)
		go func() {
			allowed, outcome, err := c.Confirm(ctx, "qa-machine", tc.source, tc.machine, tc.target, false, tc.tool, tc.text, "summary", nil)
			done <- !allowed && err == nil && outcome == proto.OutcomeDeclined
		}()
		c.answerWith(t, ctx, tc.source, tc.tool, false, tc.wantCard...)
		if !<-done {
			t.Fatalf("expected a declined transfer for %+v", tc)
		}
	}
}

func (c OutboundChecks) answerWith(t *testing.T, ctx context.Context, source, tool string, expired bool, wants ...string) {
	t.Helper()
	card, got := c.Await()
	if !got || !card.OwnerProposal || card.ToolName != tool || card.SessionID != source || card.ExpiresAt.Sub(card.CreatedAt) != 15*time.Minute {
		t.Fatalf("expected a 15 minute owner proposal for %s from %s, got %+v", tool, source, card)
	}
	for _, want := range wants {
		if !strings.Contains(card.Summary, want) {
			t.Fatalf("card for %s from %s missing %q:\n%s", tool, source, want, card.Summary)
		}
	}
	if !strings.Contains(card.Reason, "(") || strings.Contains(card.Reason, relayText) {
		t.Fatalf("card reason for %s from %s must carry non-sensitive enum token without body text: %q", tool, source, card.Reason)
	}
	answer := json.RawMessage(`{"allow":false}`)
	if expired {
		answer, _ = json.Marshal(proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired})
	}
	if _, err := c.Action(ctx, assistantwire.Action{Op: "answer", InteractionID: card.ID, Answer: answer}); err != nil {
		t.Fatal(err)
	}
}

// CheckInternalTaskWrites verifies that owned internal task/to-do mutations stay inside the privacy
// boundary across non-isolated spaces while isolated spaces, guests, outward readers, private turns,
// cross-supervisor/cross-manager tasks, and supervision transfers still require owner confirmation.
func (c OutboundChecks) CheckInternalTaskWrites(t *testing.T, ctx context.Context, outwardCtx context.Context,
	seed func(id, origin, supervisor, space, agentMachine, agentSession string)) {
	t.Helper()
	c.Main(t, "qa-main") // CheckRelays tests temporary Main overrides; restore main before internal-write checks.
	seed("todo-main-owned", "qa-main", "", "", "", "")
	seed("todo-main-supervised", "other", "qa-main", "", "", "")
	seed("todo-plain-owned", "qa-plain-1", "", "", "", "")
	seed("todo-other-owned", "other", "", "", "", "")
	seed("todo-other-supervised", "qa-main", "other", "", "", "")
	seed("todo-health-owned", "qa-health-1", "", "health", "", "")
	seed("todo-restricted-owned", "restricted", "", "restricted", "", "")
	seed("todo-unowned", "", "", "", "", "")
	seed("todo-main-worker", "qa-main", "", "", "box", "own-worker")
	seed("todo-foreign-agent", "qa-main", "", "", "qa-machine", "foreign")
	seed("todo-hub-agent", "qa-main", "", "", "member-hub", "hub-worker")
	seed("todo-unknown-machine-agent", "qa-main", "", "", "ghost-box", "worker-1")
	seed("todo-noted-health-agent", "qa-main", "", "", "box", "noted-health-agent")
	seed("todo-noted-restricted-agent", "qa-main", "", "", "box", "noted-restricted-agent")

	// 1. Owned/supervised internal task create & writes in main (even with accumulated legal_id) and plain space pass without cards or model calls.
	for _, tc := range []struct {
		caller, targetMachine, tool, todoID string
		args                                map[string]any
	}{
		{"qa-main", "", "task_create", "", map[string]any{"title": "Follow up", "notes": relayText}},
		{"qa-plain-1", "", "task_create", "", map[string]any{"title": "Space note", "notes": relayText}},
		{"qa-main", "", "todo_create", "", map[string]any{"title": "Own todo", "direction_id": "qa-main", "notes": relayText}},
		{"qa-main", "qa-machine", "agent_start", "", map[string]any{"prompt": opsKeyPrompt}},
		{"qa-main", "box", "agent_start", "", map[string]any{"prompt": opsKeyPrompt}},
		{"qa-plain-1", "box", "agent_start", "", map[string]any{"prompt": opsKeyPrompt}},
		{"qa-main", "", "task_update", "todo-main-owned", map[string]any{"id": "todo-main-owned", "notes": relayText, "waiting_on": "review"}},
		{"qa-main", "", "task_update", "todo-main-supervised", map[string]any{"id": "todo-main-supervised", "notes": relayText}},
		{"qa-plain-1", "", "task_update", "todo-plain-owned", map[string]any{"id": "todo-plain-owned", "notes": relayText}},
		{"qa-main", "", "task_gates", "todo-main-owned", map[string]any{"id": "todo-main-owned", "action": "add", "target": relayText}},
		{"qa-main", "", "task_links", "todo-main-owned", map[string]any{"id": "todo-main-owned", "action": "add", "link": map[string]any{"url": "https://example.com/1", "title": relayText}}},
		{"qa-main", "", "task_decisions", "todo-main-owned", map[string]any{"id": "todo-main-owned", "action": "record", "question": "Q", "choice": relayText}},
		{"qa-main", "", "task_external_run", "todo-main-owned", map[string]any{"id": "todo-main-owned", "action": "link", "run": map[string]any{"summary": relayText}}},
		{"qa-main", "", "todo_update", "todo-main-owned", map[string]any{"id": "todo-main-owned", "notes": relayText}},
		{"qa-main", "", "todo_complete", "todo-main-owned", map[string]any{"id": "todo-main-owned"}},
		{"qa-main", "", "todo_reopen", "todo-main-owned", map[string]any{"id": "todo-main-owned"}},
		{"qa-main", "", "todo_workspace", "todo-main-owned", map[string]any{"id": "todo-main-owned", "action": "prepare"}},
		{"qa-main", "", "todo_repositories_set", "todo-main-owned", map[string]any{"id": "todo-main-owned"}},
		{"qa-main", "", "todo_repository_links_set", "todo-main-owned", map[string]any{"id": "todo-main-owned"}},
		{"qa-main", "", "todo_repository_links_add", "todo-main-owned", map[string]any{"id": "todo-main-owned"}},
	} {
		t.Run("allow_"+tc.caller+"_"+tc.tool+"_"+tc.todoID, func(t *testing.T) {
			raw, _ := json.Marshal(tc.args)
			before := c.TagCalls()
			ok, outcome, err := c.Confirm(ctx, "qa-machine", tc.caller, tc.targetMachine, "", false, tc.tool, string(raw), "Owned task", raw)
			if err != nil || !ok || outcome != "" || c.TagCalls() != before || len(c.Pending()) != 0 {
				t.Fatalf("internal %s from %s on %s: ok=%v outcome=%q err=%v tagDelta=%d pending=%d",
					tc.tool, tc.caller, tc.todoID, ok, outcome, err, c.TagCalls()-before, len(c.Pending()))
			}
		})
	}
	t.Run("allow_main_same_space_conversation_send_with_categories", func(t *testing.T) {
		raw, _ := json.Marshal(map[string]any{"id": "other", "text": relayText, "wake": false})
		before := c.TagCalls()
		out, err := c.Send(ctx, "qa-main", raw)
		if err != nil || !strings.Contains(out, "without waking it") || c.TagCalls() != before || len(c.Pending()) != 0 || !c.Kept("other", "qa-main", relayText) {
			t.Fatalf("same-space main conversation_send with accumulated categories: out=%q err=%v tagDelta=%d pending=%d", out, err, c.TagCalls()-before, len(c.Pending()))
		}
	})
	// Own-computer task_plan, agent_start, and agent_send from a long main conversation with accumulated categories
	// (len(cats) > 0) dispatching ops key-revocation text must never raise privacy cards or invoke the tagging model.
	t.Run("allow_own_computer_agent_dispatch_with_categories", func(t *testing.T) {
		for _, tc := range []struct{ caller, machine string }{
			{"qa-main", "qa-machine"},
			{"qa-main", "box"},
			{"qa-plain-1", "box"},
		} {
			before := c.TagCalls()
			if c.PlanConfirm(ctx, "qa-machine", tc.caller, tc.machine, "/code/gateway", "Revoke deprecated key", opsKeyPrompt) || c.TagCalls() != before || len(c.Pending()) != 0 {
				t.Fatalf("task_plan from %s to own machine %s should not require privacy confirm (tagDelta=%d pending=%d)", tc.caller, tc.machine, c.TagCalls()-before, len(c.Pending()))
			}
		}
		for _, targetMachine := range []string{"qa-machine", "box"} {
			startArgs, _ := json.Marshal(map[string]any{"machine": targetMachine, "cwd": "/code/gateway", "prompt": opsKeyPrompt})
			before := c.TagCalls()
			if out, err := c.RunTool(ctx, "qa-machine", "qa-main", "agent_start", startArgs); err != nil || strings.Contains(out, "declined") || c.TagCalls() != before || len(c.Pending()) != 0 {
				t.Fatalf("agent_start from main with categories to own machine %s: out=%q err=%v tagDelta=%d pending=%d", targetMachine, out, err, c.TagCalls()-before, len(c.Pending()))
			}
		}
		sendArgs, _ := json.Marshal(map[string]any{"machine": "box", "session_id": "stranger-agent", "text": opsKeyPrompt})
		before := c.TagCalls()
		if out, err := c.RunTool(ctx, "qa-machine", "qa-main", "agent_send", sendArgs); err != nil || strings.Contains(out, "declined") || c.TagCalls() != before || len(c.Pending()) != 0 {
			t.Fatalf("agent_send from main with categories to own machine worker: out=%q err=%v tagDelta=%d pending=%d", out, err, c.TagCalls()-before, len(c.Pending()))
		}
	})
	t.Run("block_isolated_and_guest_task_plan", func(t *testing.T) {
		for _, tc := range []struct {
			name, callerMachine, caller, target, cwd string
			callCtx                                  context.Context
		}{
			{"health", "qa-machine", "qa-health-1", "box", "/code/gateway", ctx},
			{"confirm", "qa-machine", "confirm", "box", "/code/gateway", ctx},
			{"redact", "qa-machine", "redact", "box", "/code/gateway", ctx},
			{"restricted_to_ordinary", "qa-machine", "restricted", "box", "/code/gateway", ctx},
			{"noted_health", "qa-machine", "noted", "box", "/code/gateway", ctx},
			{"noted_restricted", "qa-machine", "noted-restricted", "box", "/code/gateway", ctx},
			{"noted_health_source", "qa-machine", "noted-health-source", "box", "/code/gateway", ctx},
			{"unregistered", "qa-machine", "unregistered", "box", "/code/gateway", ctx},
			{"guest", "qa-machine", "guest", "box", "/code/gateway", ctx},
			{"outward_session", "qa-machine", "outward", "box", "/code/gateway", ctx},
			{"outward_ctx", "qa-machine", "qa-main", "box", "/code/gateway", outwardCtx},
			{"private_just_me", "qa-machine", "private", "box", "/code/gateway", ctx},
			{"foreign_manager", "qa-machine", "foreign", "box", "/code/gateway", ctx},
			{"spoofed_machine", "rogue-box", "qa-main", "box", "/code/gateway", ctx},
			{"member_hub_target", "qa-machine", "qa-main", "member-hub", "/code/gateway", ctx},
			{"unknown_machine_target", "qa-machine", "qa-main", "unknown-box", "/code/gateway", ctx},
			{"main_to_health_dir", "qa-machine", "qa-main", "box", "/home/u/.persona/health/work", ctx},
			{"main_to_restricted_dir", "qa-machine", "qa-main", "box", "/home/u/.persona/tracks/restricted/work", ctx},
			{"plain_to_other_plain_dir", "qa-machine", "qa-plain-1", "box", "/home/u/.persona/tracks/other-plain/work", ctx},
		} {
			if !c.PlanConfirm(tc.callCtx, tc.callerMachine, tc.caller, tc.target, tc.cwd, "Revoke deprecated key", opsKeyPrompt) {
				t.Fatalf("task_plan for %s must stay privacy-gated", tc.name)
			}
		}
	})
	t.Run("block_runtool_todo_create_and_agent_start_boundaries", func(t *testing.T) {
		reasonPrefix := cardReasonPrefix()
		legalCat := cardCat("legal_id")
		for _, tc := range []struct {
			name, caller, tool string
			callCtx            context.Context
			args               map[string]any
			wants              []string
		}{
			{"todo_create_lark_topic", "qa-main", "todo_create", ctx, map[string]any{"title": "Topic follow-up", "topic_message_id": "om_1", "notes": relayText}, []string{cardContent("title: Topic follow-up"), relayText, reasonPrefix, legalCat}},
			{"todo_create_cross_conv", "qa-main", "todo_create", ctx, map[string]any{"title": "Other conv item", "conversation_id": "other", "notes": relayText}, []string{relayText, reasonPrefix, legalCat}},
			{"todo_create_audience", "qa-main", "todo_create", ctx, map[string]any{"title": "Auto audience item", "audience": "autonomous", "notes": relayText}, []string{relayText, reasonPrefix, legalCat}},
			{"todo_create_part_of_other", "qa-main", "todo_create", ctx, map[string]any{"title": "Child piece item", "part_of": "todo-other-owned", "notes": relayText}, []string{relayText, reasonPrefix, legalCat}},
			{"todo_create_guest", "guest", "todo_create", ctx, map[string]any{"title": "Guest item", "notes": relayText}, []string{relayText, reasonPrefix, legalCat}},
			{"todo_create_outward", "outward", "todo_create", ctx, map[string]any{"title": "Outward item", "notes": relayText}, []string{relayText, reasonPrefix, legalCat}},
			{"todo_create_outward_ctx", "qa-main", "todo_create", outwardCtx, map[string]any{"title": "Outward ctx item", "notes": relayText}, []string{relayText, reasonPrefix, legalCat}},
			{"todo_create_private", "private", "todo_create", ctx, map[string]any{"title": "Private item", "notes": relayText}, []string{relayText, reasonPrefix, legalCat}},
			{"todo_create_foreign", "foreign", "todo_create", ctx, map[string]any{"title": "Foreign item", "notes": relayText}, []string{relayText, reasonPrefix, legalCat}},
			{"todo_create_restricted", "restricted", "todo_create", ctx, map[string]any{"title": "Restricted item", "notes": relayText}, []string{relayText, reasonPrefix, legalCat}},
			{"agent_start_restricted_to_ordinary", "restricted", "agent_start", ctx, map[string]any{"machine": "box", "cwd": "/code/gateway", "prompt": opsKeyPrompt}, []string{opsKeyPrompt, reasonPrefix, legalCat}},
			{"agent_start_health_to_ordinary", "qa-health-1", "agent_start", ctx, map[string]any{"machine": "box", "cwd": "/code/gateway", "prompt": "Checkup prep"}, []string{reasonPrefix, "health"}},
			{"agent_start_confirm_to_ordinary", "confirm", "agent_start", ctx, map[string]any{"machine": "box", "cwd": "/code/gateway", "prompt": "Regular note"}, []string{reasonPrefix, "confirm"}},
			{"agent_start_redact_to_ordinary", "redact", "agent_start", ctx, map[string]any{"machine": "box", "cwd": "/code/gateway", "prompt": opsKeyPrompt}, []string{reasonPrefix, legalCat}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw, _ := json.Marshal(tc.args)
				type res struct {
					out string
					err error
				}
				done := make(chan res, 1)
				go func() {
					out, err := c.RunTool(tc.callCtx, "qa-machine", tc.caller, tc.tool, raw)
					done <- res{out, err}
				}()
				c.answerWith(t, ctx, tc.caller, tc.tool, false, tc.wants...)
				r := <-done
				if r.err != nil || (!strings.Contains(r.out, "did not allow") && !strings.Contains(r.out, "declined")) {
					t.Fatalf("RunTool(%s) for %s = (%q, %v), want declined", tc.tool, tc.name, r.out, r.err)
				}
			})
		}
		for _, tc := range []struct {
			name, caller, cwd string
		}{
			{"agent_start_main_to_health_dir", "qa-main", "/home/u/.persona/health/work"},
			{"agent_start_main_to_restricted_dir", "qa-main", "/home/u/.persona/tracks/restricted/work"},
			{"agent_start_plain_to_other_plain_dir", "qa-plain-1", "/home/u/.persona/tracks/other-plain/work"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw, _ := json.Marshal(map[string]any{"machine": "box", "cwd": tc.cwd, "prompt": opsKeyPrompt})
				out, err := c.RunTool(ctx, "qa-machine", tc.caller, "agent_start", raw)
				if err == nil || len(c.Pending()) != 0 {
					t.Fatalf("RunTool(agent_start) for %s = (%q, %v) pending=%d, want hard workspace refusal", tc.name, out, err, len(c.Pending()))
				}
			})
		}
	})

	// 2. Protected boundaries MUST still raise an OwnerProposal card with destination, content, and privacy reason.
	todoDest := cardDest(cardTarget("todo", "Protected task"))
	agentDestPrefix := cardDest(cardTarget("agent", ""))
	contentPrefix := cardContent("")
	reasonPrefix := cardReasonPrefix()
	legalCat := cardCat("legal_id")
	unknownReason := i18n.T(i18n.Default, "assistant-health.outbound_reason_unknown_space")
	for _, tc := range []struct {
		name, machine, caller, tool string
		callCtx                     context.Context
		args                        map[string]any
		wants                       []string
	}{
		{"health_own_task_update", "qa-machine", "qa-health-1", "task_update", ctx, map[string]any{"id": "todo-health-owned", "notes": "Checkup prep"}, []string{todoDest, cardContent("notes: Checkup prep"), reasonPrefix, "health"}},
		{"confirm_space_task_create", "qa-machine", "confirm", "task_create", ctx, map[string]any{"title": "Confirm task", "notes": "Note"}, []string{todoDest, contentPrefix, reasonPrefix, "confirm"}},
		{"unregistered_space_task_create", "qa-machine", "unregistered", "task_create", ctx, map[string]any{"title": "Unknown", "notes": "Note"}, []string{todoDest, reasonPrefix, unknownReason}},
		{"main_edits_health_task", "qa-machine", "qa-main", "task_update", ctx, map[string]any{"id": "todo-health-owned", "notes": relayText}, []string{todoDest, cardContent("notes: " + relayText), reasonPrefix, legalCat}},
		{"main_edits_restricted_task", "qa-machine", "qa-main", "task_update", ctx, map[string]any{"id": "todo-restricted-owned", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"main_edits_other_owned_task", "qa-machine", "qa-main", "task_update", ctx, map[string]any{"id": "todo-other-owned", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"main_edits_other_supervised_task", "qa-machine", "qa-main", "task_update", ctx, map[string]any{"id": "todo-other-supervised", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"main_edits_unowned_task", "qa-machine", "qa-main", "task_update", ctx, map[string]any{"id": "todo-unowned", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"main_edits_foreign_manager_agent_task", "qa-machine", "qa-main", "task_update", ctx, map[string]any{"id": "todo-foreign-agent", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"main_edits_hub_agent_task", "qa-machine", "qa-main", "task_update", ctx, map[string]any{"id": "todo-hub-agent", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"main_edits_unknown_machine_agent_task", "qa-machine", "qa-main", "task_update", ctx, map[string]any{"id": "todo-unknown-machine-agent", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"main_edits_noted_health_agent_task", "qa-machine", "qa-main", "task_update", ctx, map[string]any{"id": "todo-noted-health-agent", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"main_edits_noted_restricted_agent_task", "qa-machine", "qa-main", "task_update", ctx, map[string]any{"id": "todo-noted-restricted-agent", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"guest_task_create", "qa-machine", "guest", "task_create", ctx, map[string]any{"title": "Guest", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"outward_session_task_create", "qa-machine", "outward", "task_create", ctx, map[string]any{"title": "Outward", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"outward_ctx_task_update", "qa-machine", "qa-main", "task_update", outwardCtx, map[string]any{"id": "todo-main-owned", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"private_just_me_task_create", "qa-machine", "private", "task_create", ctx, map[string]any{"title": "Private", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"foreign_manager_task_create", "qa-machine", "foreign", "task_create", ctx, map[string]any{"title": "Foreign", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"spoofed_machine_task_update", "rogue-box", "qa-main", "task_update", ctx, map[string]any{"id": "todo-main-owned", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"lark_topic_todo_create", "qa-machine", "qa-main", "todo_create", ctx, map[string]any{"title": "Topic", "topic_message_id": "om_1", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"cross_direction_todo_create", "qa-machine", "qa-main", "todo_create", ctx, map[string]any{"title": "Other dir", "direction_id": "other", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"audience_todo_create", "qa-machine", "qa-main", "todo_create", ctx, map[string]any{"title": "Auto", "audience": "autonomous", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"part_of_todo_create", "qa-machine", "qa-main", "todo_create", ctx, map[string]any{"title": "Child", "part_of": "todo-other-owned", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"part_of_todo_update", "qa-machine", "qa-main", "todo_update", ctx, map[string]any{"id": "todo-main-owned", "part_of": "todo-other-owned", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"audience_todo_update", "qa-machine", "qa-main", "todo_update", ctx, map[string]any{"id": "todo-main-owned", "audience": "autonomous", "notes": relayText}, []string{todoDest, reasonPrefix, legalCat}},
		{"transfer_supervision_todo_update", "qa-machine", "qa-main", "todo_update", ctx, map[string]any{"id": "todo-main-owned", "direction_id": "other", "transfer_supervision": true, "notes": relayText}, []string{todoDest, contentPrefix, relayText, reasonPrefix, legalCat}},
		{"pure_transfer_supervision_todo_update", "qa-machine", "qa-main", "todo_update", ctx, map[string]any{"id": "todo-main-owned", "transfer_supervision": true}, []string{todoDest, cardContent("transfer_supervision: true"), reasonPrefix, legalCat}},
		{"health_local_agent_start", "qa-machine", "qa-health-1", "agent_start", ctx, map[string]any{"prompt": "Checkup summary"}, []string{agentDestPrefix, reasonPrefix, "health"}},
		{"guest_local_agent_start", "qa-machine", "guest", "agent_start", ctx, map[string]any{"prompt": opsKeyPrompt}, []string{agentDestPrefix, reasonPrefix, legalCat}},
		{"restricted_local_agent_start", "qa-machine", "restricted", "agent_start", ctx, map[string]any{"prompt": opsKeyPrompt}, []string{agentDestPrefix, reasonPrefix, legalCat}},
		{"member_hub_agent_start", "qa-machine", "qa-main", "agent_start", ctx, map[string]any{"prompt": opsKeyPrompt, "target_machine": "member-hub"}, []string{agentDestPrefix, reasonPrefix, legalCat}},
	} {
		t.Run("block_"+tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.args)
			text := relayText
			targetMachine := ""
			if tc.tool == "task_update" {
				text = string(raw)
			} else if tc.tool == "todo_create" || tc.tool == "todo_update" {
				text = ""
			} else if tc.tool == "agent_start" {
				targetMachine = tc.machine
				if tm, ok := tc.args["target_machine"].(string); ok {
					targetMachine = tm
				}
			}
			done := make(chan bool, 1)
			go func() {
				allowed, outcome, err := c.Confirm(tc.callCtx, tc.machine, tc.caller, targetMachine, "", false, tc.tool, text, "Protected task", raw)
				done <- !allowed && err == nil && outcome == proto.OutcomeDeclined
			}()
			c.answerWith(t, ctx, tc.caller, tc.tool, false, tc.wants...)
			if !<-done {
				t.Fatalf("expected declined confirmation for %s", tc.name)
			}
		})
	}
}

func (c OutboundChecks) CheckRelays(t *testing.T, ctx context.Context) {
	const source, main, send = "qa-plain-1", "qa-main", "conversation_send"
	for _, target := range []string{main, "peer"} {
		t.Run("keep_"+target, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{"id": target, "text": relayText, "wake": false})
			before := c.TagCalls()
			out, err := c.Send(ctx, source, raw)
			if c.TagCalls() != before || len(c.Pending()) != 0 {
				t.Fatal("internal relay invoked the handoff classifier or requested approval")
			}
			if err != nil || !strings.Contains(out, "without waking it") || !c.Kept(target, source, relayText) {
				t.Fatalf("quiet relay was not kept for %s: %q %v", target, out, err)
			}
		})
	}
	for _, expire := range []bool{false, true} {
		done := make(chan error, 1)
		go func() {
			raw, _ := json.Marshal(map[string]any{"id": "other", "text": relayText, "wake": false})
			_, err := c.Send(ctx, source, raw)
			done <- err
		}()
		c.answer(t, ctx, source, send, expire)
		err := <-done
		if err == nil || !strings.Contains(err.Error(), "nothing was sent") || c.Kept("other", source, relayText) {
			t.Fatalf("refused relay, expired=%t: %v", expire, err)
		}
		if expire {
			if strings.Contains(err.Error(), "declined") || !strings.Contains(err.Error(), "did NOT decline") {
				t.Fatalf("expiry was reported as a decision: %v", err)
			}
		} else if err.Error() != "The user declined on the phone: nothing was sent." {
			t.Fatalf("unexpected decline: %v", err)
		}
	}
	for _, from := range []string{"qa-health-1", "confirm", "redact", "restricted", "unregistered", "missing-source", "guest-source", "outward-source"} {
		c.checkMutation(t, ctx, "from_"+from, from, main, main, send)
	}
	for _, kind := range []string{"foreign", "agent", "deleted", "hidden", "noted-health", "noted-restricted", "noted-plain"} {
		c.checkMutation(t, ctx, "from_"+strings.ReplaceAll(kind, "-", "_"), kind+"-source", main, main, send)
	}
	for _, to := range []string{"missing", "agent", "foreign", "outward", "guest", "noted", "qa-health-1",
		"deleted", "hidden", "restricted", "other_plain", "noted-restricted", "noted-plain"} {
		c.checkMutation(t, ctx, "to_"+to, source, to, to, send)
	}
	c.checkTarget(t, ctx, "to_wrong_machine", source, proto.Session{MachineID: "box", SessionID: main, Assistant: true}, main, send)
	c.checkTarget(t, ctx, "same_space_stale_main", source, proto.Session{MachineID: "qa-machine", SessionID: "peer", Space: "qa-plain", Assistant: true}, "peer", send)
	c.checkMutation(t, ctx, "unknown_to_other", "missing-source", "other", main, send)
	c.checkMutation(t, ctx, "unknown_rename", "missing-source", main, main, "conversation_rename")
	for _, id := range []string{"noted-restricted", "other_plain"} {
		t.Run("quiet_to_"+id, func(t *testing.T) {
			c.Main(t, id)
			raw, _ := json.Marshal(map[string]any{"id": id, "text": relayText, "wake": false})
			done := make(chan error, 1)
			go func() {
				_, err := c.Send(ctx, source, raw)
				done <- err
			}()
			c.answer(t, ctx, source, send, false)
			if err := <-done; err == nil || !strings.Contains(err.Error(), "declined") || c.Kept(id, source, relayText) {
				t.Fatalf("unexpected delivery result for %s: %v", id, err)
			}
		})
	}
	c.checkMutation(t, ctx, "unconfigured", source, main, "", send)
	c.checkMutation(t, ctx, "from_main", main, source, main, send)
	for _, tool := range []string{"conversation_rename", "conversation_archive", "conversation_unarchive", "conversation_tags_set"} {
		c.checkMutation(t, ctx, tool, source, main, main, tool)
	}
}

func (c OutboundChecks) CheckPrivate(t *testing.T, ctx context.Context, requireRecording func(testing.TB),
	sent func(string, string), started func(string, string, bool, bool), active func(string, string) bool) {
	t.Run("Just me", func(t *testing.T) {
		requireRecording(t)
		for _, id := range []string{"private", "private-source"} {
			sent("qa-machine", id)
			started("qa-machine", id, true, false)
			if !active("qa-machine", id) {
				t.Fatal("private turn did not start")
			}
		}
		c.checkMutation(t, ctx, "private_source", "private-source", "qa-main", "qa-main", "conversation_send")
		c.checkMutation(t, ctx, "private_main", "qa-plain-1", "private", "private", "conversation_send")
	})
}

func (c OutboundChecks) CheckOutwardContext(t *testing.T, ctx context.Context) {
	c.checkMutation(t, ctx, "outward_context", "qa-plain-1", "qa-main", "qa-main", "conversation_send")
}

func (c OutboundChecks) checkMutation(t *testing.T, ctx context.Context, name, from, to, configured, tool string) {
	target := proto.Session{MachineID: "qa-machine", SessionID: to, Assistant: true}
	if to == "qa-plain-1" {
		target.Space = "qa-plain"
	}
	c.checkTarget(t, ctx, name, from, target, configured, tool)
}

func (c OutboundChecks) checkTarget(t *testing.T, ctx context.Context, name, from string, target proto.Session, configured, tool string) {
	t.Run(name, func(t *testing.T) {
		c.Main(t, configured)
		done := make(chan error, 1)
		go func() { done <- c.Mutate(ctx, from, target, tool, relayText, "summary", nil, "nothing changed") }()
		c.answer(t, ctx, from, tool, false)
		if err := <-done; err == nil || !strings.Contains(err.Error(), "declined") {
			t.Fatalf("expected the owner decline, got %v", err)
		}
	})
}

func (c OutboundChecks) CheckSegment(t *testing.T, ctx context.Context, root func(context.Context, string) string) {
	if root(ctx, "main-segment") != "qa-main" {
		t.Fatal("fixture must resolve the physical segment to main")
	}
	c.checkMutation(t, ctx, "to_main_physical_segment", "qa-plain-1", "main-segment", "qa-main", "conversation_send")
}

func (c OutboundChecks) CheckUnavailableTodos(t *testing.T, ctx context.Context, load func(context.Context) error) {
	if load(ctx) == nil {
		t.Fatal("expected the task inventory to be unavailable")
	}
	c.checkMutation(t, ctx, "todos_unavailable", "qa-plain-1", "qa-main", "qa-main", "conversation_send")
}

func (c OutboundChecks) CheckStaleSource(t *testing.T, ctx context.Context) {
	c.checkMutation(t, ctx, "from_stale_space", "qa-health-1", "qa-main", "qa-main", "conversation_send")
}

var relayTaskCases = []struct {
	name, space, origin string
	internal            bool
}{
	{name: "health", space: "health"},
	{name: "confirm", space: "confirm"},
	{name: "redact", space: "redact"},
	{name: "restricted", space: "restricted"},
	{name: "restricted-origin", space: "other-plain", origin: "restricted"},
	{name: "restricted-note", space: "other-plain", origin: "noted-restricted"},
	{name: "ordinary", space: "other-plain", internal: true},
}

// Each case starts with a fresh conversation so a prior approval or queued report cannot satisfy the check.
func (c OutboundChecks) CheckTaskRelays(t *testing.T, ctx context.Context, bind func(machine, session, space, origin string) bool) {
	for _, tc := range relayTaskCases {
		for _, endpoint := range []string{"sender", "recipient"} {
			id := endpoint + "-" + tc.name
			t.Run("active_task_"+id, func(t *testing.T) {
				from, to := "qa-plain-1", "qa-main"
				if endpoint == "sender" {
					from = id
				} else {
					to = id
				}
				c.Main(t, to)
				if !bind("qa-machine", id, tc.space, tc.origin) {
					t.Fatal("expected an active task with the requested Space link")
				}
				text := relayText + " for " + id // A distinct input also tests the classifier on a cache miss.
				raw, _ := json.Marshal(map[string]any{"id": to, "text": text, "wake": false})
				before := c.TagCalls()
				if tc.internal {
					out, err := c.Send(ctx, from, raw)
					if err != nil || c.TagCalls() != before || len(c.Pending()) != 0 || !c.Kept(to, from, text) {
						t.Fatalf("ordinary task report was not kept internally: %q %v", out, err)
					}
					return
				}
				done := make(chan error, 1)
				go func() {
					_, err := c.Send(ctx, from, raw)
					done <- err
				}()
				c.answer(t, ctx, from, "conversation_send", false)
				if err := <-done; err == nil || !strings.Contains(err.Error(), "declined") || c.TagCalls() <= before || c.Kept(to, from, text) {
					t.Fatalf("expected a screened, declined report with no delivery: %v", err)
				}
			})
		}
	}
	c.Main(t, "qa-main")
	t.Run("descendant_keeps_existing_policy", func(t *testing.T) {
		c.Main(t, "task-parent")
		defer c.Main(t, "qa-main")
		if !bind("qa-machine", "task-parent", "health", "") || !bind("box", "task-child", "restricted", "") {
			t.Fatal("missing task links for the custody check")
		}
		ok, outcome, err := c.Confirm(ctx, "qa-machine", "task-parent", "box", "task-child", false, "conversation_send", relayText, "summary", nil)
		if err != nil || !ok || outcome != "" {
			t.Fatalf("custody descendant: allowed=%v outcome=%q err=%v", ok, outcome, err)
		}
	})
}
