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
	"github.com/nwverse/persona/server/internal/prompts"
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

func TestSupervisionRequestLeavesNextOwnerSendOnMainPick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const main, review = "gemini-4-neon-high", "gemini-helium-medium"
		st := newSetupTestStore()
		st.seedSetting(models.ModelPicksKey, map[string]models.ModelPick{"main": {MachineID: "server", Launcher: "agy", Model: main}})
		st.seedSetting(models.ModelRecordKey(models.PurposeSupervise), models.ModelRecord{
			Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: review},
		})
		st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{"main": {
			{"from": "supervise", "tool": "supervise", "text": "Review progress", "at": time.Now(), "once_id": "review"},
		}}})
		hub := newSetupTestHub(newFakeClock(time.Now()))
		hub.launchers = []proto.Launcher{{Name: "agy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true}}
		hub.sessions = []proto.Session{{
			SessionID: "main", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
			SourceKind: proto.SourceRuntime, Agent: "agy", Launcher: "agy", Model: main,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true, SupervisionPolicy: true},
		}}
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
		defer svc.Close()
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		synctest.Wait()
		sent := hub.deliveredTo("main")
		if len(sent) != 1 {
			t.Fatalf("expected one review, got %v", sent)
		}
		src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: sent[0].Text})
		if src == nil || src.TurnModel != review {
			t.Fatalf("supervision request in transcript: %+v", src)
		}
		// The companion still reports the last model until the next explicit send.
		hub.sessions[0].Model = review
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		synctest.Wait()
		next, err := svc.SendParams(t.Context(), assistant.SendParams{
			MachineID: "server", SessionID: "main", Lang: "en", Params: map[string]any{"text": "Continue"},
		})
		if err != nil || next["model"] != main || next["message_source"] != nil {
			t.Fatalf("next owner send: %v %v", next, err)
		}
	})
}
