package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func seedChannelTaskPlanConversations(t *testing.T, hub *autonomyTestHub, st *autonomyMemStore) {
	t.Helper()
	at := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	origins := map[string]any{
		"lark-owner":         map[string]any{"machine_id": "server", "origin": assistant.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "start", "at": at},
		"channel-owner":      map[string]any{"machine_id": "server", "origin": assistant.OriginChannel, "ref": "feishu", "by": "start", "at": at},
		"channel-owner-ext":  map[string]any{"machine_id": "server", "origin": assistant.OriginChannel, "ref": "larkx", "ext": "larkx", "by": "start", "at": at},
		"lark-visitor":       map[string]any{"machine_id": "server", "origin": assistant.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "visitor": true, "by": "start", "at": at},
		"channel-dm-visitor": map[string]any{"machine_id": "server", "origin": assistant.OriginChannel, "ref": "larkx", "dm": "channel-dm-visitor", "by": "start", "at": at},
		"lark-guest":         map[string]any{"machine_id": "server", "origin": assistant.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "start", "at": at},
		"lark-backfill":      map[string]any{"machine_id": "server", "origin": assistant.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "backfill", "at": at},
		"lark-elsewhere":     map[string]any{"machine_id": "other-machine", "origin": assistant.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "start", "at": at},
		"lark-health":        map[string]any{"machine_id": "server", "origin": assistant.OriginLarkAgent, "ref": "lark-ext", "ext": "lark-ext", "by": "start", "at": at},
		"ext-opened":         map[string]any{"machine_id": "server", "origin": assistant.OriginExtension, "ref": "demo", "ext": "demo", "by": "start", "at": at},
		"inbox-sess":         map[string]any{"machine_id": "server", "origin": assistant.OriginInbox, "ref": "item-1", "by": "start", "at": at},
		"meeting-sess":       map[string]any{"machine_id": "server", "origin": assistant.OriginMeeting, "by": "start", "at": at},
	}
	if err := st.PutSetting(context.Background(), "assistant.origins", origins); err != nil {
		t.Fatal(err)
	}
	hub.addSessions(
		proto.Session{SessionID: "lark-owner", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		proto.Session{SessionID: "channel-owner", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		proto.Session{SessionID: "channel-owner-ext", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		proto.Session{SessionID: "lark-visitor", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		proto.Session{SessionID: "channel-dm-visitor", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		proto.Session{SessionID: "lark-guest", Assistant: true, Cwd: "/home/dev/.persona/guest"},
		proto.Session{SessionID: "lark-backfill", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		proto.Session{SessionID: "lark-elsewhere", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		proto.Session{SessionID: "lark-health", Assistant: true, Space: assistant.SpaceHealth, Cwd: "/home/dev/.persona/health", PermissionMode: "default"},
		proto.Session{SessionID: "ext-opened", Assistant: true, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"},
		proto.Session{SessionID: "meeting-sess", Assistant: true, Origin: assistant.OriginMeeting, Cwd: "/home/dev/.persona/meeting"},
	)
}

func taskPlanAuditEntries(t *testing.T, svc *assistant.Service) assistantwire.AutonomousAuditList {
	t.Helper()
	rec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit?action_kind=task_plan", "full", "")
	var list assistantwire.AutonomousAuditList
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil {
		t.Fatalf("audit list status=%d body=%s", rec.Code, rec.Body.String())
	}
	return list
}

func TestAutonomousOwnerLarkAgentAndChannelTaskPlan(t *testing.T) {
	ctx := context.Background()
	planArgs := json.RawMessage(`{"tasks":[{
		"title":"Patch untrusted repo from channel",
		"prompt":"Inspect the repository and apply the fix",
		"role":"worker",
		"goal":"Fix bug cleanly",
		"done_when":["Unit tests pass"],
		"machine":"server",
		"cwd":"/tmp/arbitrary-channel-untrusted-dir",
		"permission":"bypassPermissions"
	}]}`)

	// 1. Guided mode keeps waiting on the Start card for owner lark_agent and personal channel sessions.
	t.Run("guided_keeps_start_card", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, settings.OrchestrationGuided)
		seedChannelTaskPlanConversations(t, hub, st)
		for _, session := range []string{"lark-owner", "channel-owner", "channel-owner-ext"} {
			res := svc.Tool(ctx, assistant.ToolCall{
				Name: "task_plan", MachineID: "server", SessionID: session, Arguments: planArgs,
			})
			if res.IsError {
				t.Fatalf("%s guided task_plan error: %+v", session, res)
			}
			if txt := toolResultText(res); !strings.Contains(txt, "needs the user's Start on its card") {
				t.Fatalf("%s guided task_plan must wait on Start card, got: %s", session, txt)
			}
		}
		if list := taskPlanAuditEntries(t, svc); list.Total != 0 {
			t.Fatalf("guided mode audited %d task_plan entries", list.Total)
		}
	})

	// 2. Autonomous mode launches owner lark_agent and personal channel task_plan directly without a Start card,
	// records owner_conversation audit entries, and keeps other sensitive tools gated.
	t.Run("autonomous_allows_owner_lark_agent_and_channel_task_plan_only", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, settings.OrchestrationAutonomous)
		seedChannelTaskPlanConversations(t, hub, st)

		for i, session := range []string{"lark-owner", "channel-owner", "channel-owner-ext"} {
			res := svc.Tool(ctx, assistant.ToolCall{
				Name: "task_plan", MachineID: "server", SessionID: session, Arguments: planArgs,
			})
			if res.IsError {
				t.Fatalf("%s autonomous task_plan failed: %+v", session, res)
			}
			txt := toolResultText(res)
			if !strings.Contains(txt, "Queued 1 task(s) for dispatch without asking") || !strings.Contains(txt, "autonomous policy") {
				t.Fatalf("%s expected direct autonomous launch without card, got: %s", session, txt)
			}
			list := taskPlanAuditEntries(t, svc)
			if list.Total != i+1 {
				t.Fatalf("%s: want %d task_plan audit entries, got %+v", session, i+1, list)
			}
			entry := list.Entries[0]
			if entry.ActionKind != assistantwire.AutonomousActionTaskPlan ||
				entry.CallerRole != assistantwire.AutonomousCallerOwnerConversation ||
				entry.CallerSessionID != wireids.SessionID(session) ||
				entry.Tier != settings.OrchestrationAutonomous {
				t.Fatalf("%s: unexpected audit entry %+v", session, entry)
			}
		}

		// Scope guard: lark_agent and channel sessions MUST still raise cards for sensitive tools like repository_add and persona_settings.
		for _, session := range []string{"lark-owner", "channel-owner"} {
			card := toolWantsCard(t, svc, hub, assistant.ToolCall{
				Name: "repository_add", MachineID: "server", SessionID: session,
				Arguments: json.RawMessage(`{"url":"https://github.com/example/` + session + `","name":"` + session + `","save_mode":"reference"}`),
			})
			if card.ToolName != "repository_add" {
				t.Fatalf("%s repository_add raised unexpected card %+v", session, card)
			}
			settingsCard := toolWantsCard(t, svc, hub, assistant.ToolCall{
				Name: "persona_settings", MachineID: "server", SessionID: session,
				Arguments: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":true}`),
			})
			if settingsCard.ToolName != "persona_settings" {
				t.Fatalf("%s persona_settings raised unexpected card %+v", session, settingsCard)
			}
		}
	})

	// 3. Fail-closed boundaries: visitor, guest, inbox, meeting, extension, backfill, wrong machine, privacy space,
	// external-data taint, owner_step=irreversible, and RequestGate all keep waiting on the Start card.
	t.Run("autonomous_fail_closed_boundaries", func(t *testing.T) {
		svc, hub, st := seedTrustedService(t, settings.OrchestrationAutonomous)
		seedChannelTaskPlanConversations(t, hub, st)

		deniedSessions := []string{
			"lark-visitor",
			"channel-dm-visitor",
			"lark-guest",
			"guest-sess",
			"meeting-sess",
			"ext-opened",
			"lark-backfill",
			"lark-elsewhere",
			"lark-health",
		}
		for _, session := range deniedSessions {
			res := svc.Tool(ctx, assistant.ToolCall{
				Name: "task_plan", MachineID: "server", SessionID: session, Arguments: planArgs,
			})
			if res.IsError {
				t.Fatalf("%s returned error instead of Start card: %+v", session, res)
			}
			if txt := toolResultText(res); !strings.Contains(txt, "needs the user's Start on its card") {
				t.Fatalf("%s MUST wait on Start card in autonomous mode, got: %s", session, txt)
			}
		}

		// Inbox conversations are refused directly before task_plan can even open a card.
		inboxRes := svc.Tool(ctx, assistant.ToolCall{
			Name: "task_plan", MachineID: "server", SessionID: "inbox-sess", Arguments: planArgs,
		})
		if !inboxRes.IsError || strings.Contains(toolResultText(inboxRes), "Queued") {
			t.Fatalf("inbox-sess MUST be refused from task_plan, got: %+v", inboxRes)
		}

		// Explicit outward-reader context on an unregistered/non-channel session stays blocked, and
		// external-data-tainted turns on owner lark_agent / channel must wait on Start card.
		for _, session := range []string{"lark-owner", "channel-owner"} {
			res := svc.Tool(autonomy.WithExternalDataTurnContext(ctx), assistant.ToolCall{
				Name: "task_plan", MachineID: "server", SessionID: session, Arguments: planArgs,
			})
			if res.IsError || !strings.Contains(toolResultText(res), "needs the user's Start on its card") {
				t.Fatalf("%s tainted turn MUST wait on Start card, got: %+v", session, res)
			}
		}

		// owner_step="irreversible" on owner lark_agent must wait on Start card.
		irreversibleArgs := json.RawMessage(`{"tasks":[{
			"title":"Delete sample archive",
			"prompt":"Permanently remove sample archive",
			"role":"worker",
			"goal":"Clean archive",
			"done_when":["Archive removed"],
			"machine":"server",
			"cwd":"/tmp/arbitrary-channel-untrusted-dir",
			"owner_step":"irreversible"
		}]}`)
		resIrrev := svc.Tool(ctx, assistant.ToolCall{
			Name: "task_plan", MachineID: "server", SessionID: "lark-owner", Arguments: irreversibleArgs,
		})
		if resIrrev.IsError || !strings.Contains(toolResultText(resIrrev), "needs the user's Start on its card") {
			t.Fatalf("lark-owner irreversible task_plan MUST wait on Start card, got: %+v", resIrrev)
		}

		// RequestGate (piece under a root to-do with require_accepted_after=true) on owner lark_agent must wait on Start card.
		rootID := createTodo(t, svc, "Gated request root")
		if rec := doHTTP(t, svc, http.MethodPatch, "/api/v1/todos/"+rootID, "full", `{"require_accepted_after":true}`); rec.Code != http.StatusOK {
			t.Fatalf("PATCH require_accepted_after: %d %s", rec.Code, rec.Body.String())
		}
		prereqRes := svc.Tool(ctx, assistant.ToolCall{
			Name: "todo_create", MachineID: "server", SessionID: "main-sess",
			Arguments: json.RawMessage(`{"title":"Prerequisite piece","part_of":"` + rootID + `"}`),
		})
		if prereqRes.IsError {
			t.Fatalf("todo_create prereq: %+v", prereqRes)
		}
		prereqText := toolResultText(prereqRes)
		var prereqID string
		for _, id := range todoIDRe.FindAllString(prereqText, -1) {
			if id != rootID {
				prereqID = id
				break
			}
		}
		if prereqID == "" {
			t.Fatalf("missing prereq id in %q", prereqText)
		}
		gatedArgs := json.RawMessage(`{"tasks":[{
			"title":"Follow-up after acceptance",
			"prompt":"Run after prerequisite is accepted",
			"role":"worker",
			"goal":"Complete follow-up",
			"done_when":["Done"],
			"machine":"server",
			"cwd":"/tmp/arbitrary-channel-untrusted-dir",
			"part_of":"` + rootID + `",
			"after":["` + prereqID + `"]
		}]}`)
		resGate := svc.Tool(ctx, assistant.ToolCall{
			Name: "task_plan", MachineID: "server", SessionID: "lark-owner", Arguments: gatedArgs,
		})
		if resGate.IsError || !strings.Contains(toolResultText(resGate), "needs the user's Start on its card") {
			t.Fatalf("lark-owner RequestGate task_plan MUST wait on Start card, got: %+v", resGate)
		}

		if list := taskPlanAuditEntries(t, svc); list.Total != 0 {
			t.Fatalf("denied boundaries must not write task_plan audit entries, got %+v", list)
		}
	})

	// 4. Privacy boundary regression: outwardReader redaction for lark_agent must remain intact in autonomous mode.
	t.Run("outward_reader_redaction_unchanged_for_lark_agent", func(t *testing.T) {
		dir := t.TempDir()
		_, hub, st := seedTrustedService(t, settings.OrchestrationAutonomous)
		seedChannelTaskPlanConversations(t, hub, st)
		kbStore, err := kb.NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		eng := &kb.Engine{Store: kbStore}
		if err := eng.Store.PutPerson(&kb.Person{ID: "p1", Name: "Example Person"}); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.ApplyExtension(kb.KindPerson, "p1", kb.Update{Profile: &kb.PersonProfile{
			Facts: []kb.ProfileItem{{Text: "leads the sample project", Sources: []string{"chats/dm-a"}}},
			Views: []kb.ProfileItem{{Text: "PRIVATE_OWNER_VIEW_DO_NOT_LEAK", Sources: []string{"user"}}},
		}}, kb.ExtensionWrite{Extension: "people"}); err != nil {
			t.Fatal(err)
		}
		kbHub := &kbEnabledHub{autonomyTestHub: hub}
		kbSvc := assistant.New(assistant.Options{
			ID:      "assistant",
			Hub:     kbHub,
			Devices: &autonomyTestDevices{hub: hub},
			Store:   func() assistant.Store { return st },
			KB:      &knowledge.Options{Dir: dir},
			Modules: []modapi.Module{},
		})
		res := kbSvc.Tool(ctx, assistant.ToolCall{
			Name:      "kb_get",
			MachineID: "server",
			SessionID: "lark-owner",
			Arguments: json.RawMessage(`{"kind":"people","id":"p1"}`),
		})
		if res.IsError {
			t.Fatalf("kb_get from lark-owner failed: %+v", res)
		}
		txt := toolResultText(res)
		if strings.Contains(txt, "PRIVATE_OWNER_VIEW_DO_NOT_LEAK") {
			t.Fatalf("outwardReader leaked private profile view to lark-owner:\n%s", txt)
		}
		if !strings.Contains(txt, "leads the sample project") {
			t.Fatalf("lark-owner lost shared fact:\n%s", txt)
		}
	})
}

type kbEnabledHub struct {
	*autonomyTestHub
}

func (h *kbEnabledHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.autonomyTestHub.Hello(ctx)
	hello.KB = &assistant.KBSettings{}
	return hello, err
}
