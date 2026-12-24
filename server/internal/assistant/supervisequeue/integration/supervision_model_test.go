package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestIncompatibleSupervisionModelPausesAndResumes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const conv, once = "chat", "supervision-update"
		st := newSetupTestStore()
		key := models.ModelRecordKey(models.PurposeSupervise)
		st.seedSetting(key, models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: "launcher.claude", Model: "opus"}})
		st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{conv: {
			{"from": "supervise", "tool": "supervise", "text": "Review progress", "at": time.Now(), "once_id": once},
			{"from": "sender", "tool": "conversation_send", "text": "Status?", "at": time.Now(), "once_id": "ordinary"},
		}}})
		hub := newSetupTestHub(newFakeClock(time.Now()))
		hub.sessions = []proto.Session{{
			SessionID: conv, MachineID: "server", Title: "Research", Assistant: true, Status: proto.StatusIdle,
			SourceKind: proto.SourceRuntime, Agent: "agy", Launcher: "agy",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true, SupervisionPolicy: true},
		}}
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
		defer svc.Close()
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		synctest.Wait()
		notices := func() []string {
			var saved struct {
				Notified map[string][]string `json:"setup_notified"`
			}
			if err := json.Unmarshal(st.rawSetting(relaySettingKey), &saved); err != nil {
				t.Fatal(err)
			}
			return saved.Notified[conv]
		}
		if got := notices(); len(got) != 1 || got[0] != "supervision_model_incompatible" {
			t.Fatalf("first refusal saved setup notices %v, want one supervision model mismatch", got)
		}
		// A normal queued relay uses the conversation's own model. Its success
		// cannot establish that the supervision binding has been fixed.
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		synctest.Wait()
		if sent := hub.deliveredTo(conv); len(sent) != 1 || sent[0].OnceID != "ordinary" || len(notices()) != 1 {
			t.Fatalf("ordinary delivery during supervision hold: sends=%v notices=%v", sent, notices())
		}

		// The first retry still fails. Clear the binding without a change event
		// to prove the next retry waits a full minute and recovers on its own.
		<-time.After(30 * time.Second)
		synctest.Wait()
		st.seedSetting(key, models.ModelRecord{})
		<-time.After(59 * time.Second)
		synctest.Wait()
		heads := savedQueueHeads(st, conv)
		if len(heads) != 1 || heads[0]["once_id"] != once || heads[0]["tried_at"] != nil || hub.attemptCount(conv) != 1 {
			t.Fatalf("delivery changed during backoff: queue=%v attempts=%v", heads, hub.attemptsFor(conv))
		}
		pushes := hub.pushSnapshot()
		if len(pushes) != 1 || !strings.Contains(pushes[0].Notification.Body, "Research") || !strings.Contains(pushes[0].Notification.Body, "assistant.supervise") {
			t.Fatalf("want one actionable setup notice, got %v", pushes)
		}
		<-time.After(time.Second)
		synctest.Wait()
		if sent := hub.deliveredTo(conv); len(sent) != 2 || sent[1].OnceID != once || len(savedQueueHeads(st, conv)) != 0 || len(notices()) != 0 {
			t.Fatalf("recovery: sends=%v queue=%v notices=%v", sent, savedQueueHeads(st, conv), notices())
		}
	})
}
