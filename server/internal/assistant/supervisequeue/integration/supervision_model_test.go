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

func TestDedicatedSupervisionModelPausesAndResumesForBackground(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const bg, conv, once = "bg", "chat", "supervision-update"
		st := newSetupTestStore()
		st.seedSetting("assistant", map[string]any{
			"main":                             "main",
			"machine_id":                       "server",
			"background_supervisor":            bg,
			"background_supervisor_machine_id": "server",
		})
		st.seedSetting(models.ModelRecordKey(models.PurposeSupervise), models.ModelRecord{
			Binding: assistantwire.ModelBinding{Provider: "launcher.claude", Model: "opus"},
		})
		st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{
			bg: {{
				"from": "supervise", "tool": "supervise", "text": "Review progress", "at": time.Now(), "once_id": once,
			}},
			conv: {{
				"from": "sender", "tool": "conversation_send", "text": "Status?", "at": time.Now(), "once_id": "ordinary",
			}},
		}})
		hub := newSetupTestHub(newFakeClock(time.Now()))
		hub.launchers = []proto.Launcher{{Name: "agy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true}}
		hub.sessions = []proto.Session{
			{
				SessionID: bg, MachineID: "server", Title: "Background", Assistant: true, Status: proto.StatusIdle,
				SourceKind: proto.SourceRuntime, Agent: "agy", Launcher: "agy",
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true, SupervisionPolicy: true},
			},
			{
				SessionID: conv, MachineID: "server", Title: "Research", Assistant: true, Status: proto.StatusIdle,
				SourceKind: proto.SourceRuntime, Agent: "agy", Launcher: "agy",
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true, SupervisionPolicy: true},
			},
		}
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
		defer svc.Close()
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		synctest.Wait()
		notices := func(conversation string) []string {
			var saved struct {
				Notified map[string][]string `json:"setup_notified"`
			}
			if err := json.Unmarshal(st.rawSetting(relaySettingKey), &saved); err != nil {
				t.Fatal(err)
			}
			return saved.Notified[conversation]
		}
		if got := notices(bg); len(got) != 1 || got[0] != "supervision_model_incompatible" {
			t.Fatalf("first refusal saved setup notices %v, want one supervision model mismatch", got)
		}
		// An ordinary conversation uses its own runtime. Its success cannot establish
		// that the background supervision binding has been fixed.
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		synctest.Wait()
		if sent := hub.deliveredTo(conv); len(sent) != 1 || sent[0].OnceID != "ordinary" {
			t.Fatalf("ordinary delivery during background hold: %v", sent)
		}

		// The first retry still fails. Clear the dedicated binding and give the
		// background purpose a compatible inherited default, without a change event,
		// to prove the next retry waits and recovers on its own.
		<-time.After(30 * time.Second)
		synctest.Wait()
		st.seedSetting(models.ModelRecordKey(models.PurposeSupervise), models.ModelRecord{})
		st.seedSetting(models.ModelRecordKey("assistant"), models.ModelRecord{
			Binding: assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-4-neon-high"},
		})
		<-time.After(59 * time.Second)
		synctest.Wait()
		heads := savedQueueHeads(st, bg)
		if len(heads) != 1 || heads[0]["once_id"] != once || heads[0]["tried_at"] != nil || hub.attemptCount(bg) != 0 {
			t.Fatalf("delivery changed during backoff: queue=%v attempts=%v", heads, hub.attemptsFor(bg))
		}
		pushes := hub.pushSnapshot()
		if len(pushes) != 1 || !strings.Contains(pushes[0].Notification.Body, "Background") || !strings.Contains(pushes[0].Notification.Body, "assistant.supervise") {
			t.Fatalf("want one actionable setup notice, got %v", pushes)
		}
		<-time.After(time.Second)
		synctest.Wait()
		if sent := hub.deliveredTo(bg); len(sent) != 1 || sent[0].OnceID != once || len(savedQueueHeads(st, bg)) != 0 || len(notices(bg)) != 0 {
			t.Fatalf("recovery: sends=%v queue=%v notices=%v", sent, savedQueueHeads(st, bg), notices(bg))
		}
	})
}

// The background supervisor session runs assistant.supervise's dedicated model (#41500: "only an actual background
// supervisor session ... may resolve assistant.supervise"), while a conversation's own pick serves the supervision
// relays sent to it (internal/assistant TestSupervisionRelayKeepsMainChatsPick).
func TestBackgroundSupervisorRunsTheDedicatedSupervisionModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const bg, once = "bg", "supervision-dedicated"
		st := newSetupTestStore()
		st.seedSetting("assistant", map[string]any{
			"main":                             "main",
			"machine_id":                       "server",
			"background_supervisor":            bg,
			"background_supervisor_machine_id": "server",
		})
		st.seedSetting(models.ModelRecordKey(models.PurposeSupervise), models.ModelRecord{
			Binding: assistantwire.ModelBinding{Provider: "launcher.claude", Model: "haiku"},
		})
		st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{
			bg: {{"from": "supervise", "tool": "supervise", "text": "Review progress", "at": time.Now(), "once_id": once}},
		}})
		hub := newSetupTestHub(newFakeClock(time.Now()))
		hub.launchers = []proto.Launcher{{Name: "claude", Agent: "claude", Source: "claude", Assistant: true}}
		hub.sessions = []proto.Session{{
			SessionID: bg, MachineID: "server", Title: "Background", Assistant: true, Status: proto.StatusIdle,
			SourceKind: proto.SourceRuntime, Agent: "claude", Launcher: "claude",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true, SupervisionPolicy: true},
		}}
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
		defer svc.Close()
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		synctest.Wait()
		if sent := hub.deliveredTo(bg); len(sent) != 1 || sent[0].OnceID != once || sent[0].Model != "haiku" {
			t.Fatalf("background supervision sends = %+v, want one on the dedicated haiku", sent)
		}
	})
}

func TestSupervisionRelayUsesAttestedBackgroundForkPurpose(t *testing.T) {
	const review = "fork-review-model"
	t.Run("explicit model", func(t *testing.T) {
		testBackgroundForkRelay(t, assistantwire.ModelBinding{Provider: "launcher.agy", Model: review, Effort: "high"})
	})
	t.Run("launcher default", func(t *testing.T) {
		testBackgroundForkRelay(t, assistantwire.ModelBinding{Provider: "launcher.agy"})
	})
}

func testBackgroundForkRelay(t *testing.T, binding assistantwire.ModelBinding) {
	synctest.Test(t, func(t *testing.T) {
		const base, fork, once = "bg", "fork", "fork-review"
		st := newSetupTestStore()
		st.seedSetting("assistant", map[string]any{
			"main":                             "main",
			"machine_id":                       "server",
			"background_supervisor":            base,
			"background_supervisor_machine_id": "server",
		})
		st.seedSetting(models.ModelRecordKey(models.PurposeSupervise), models.ModelRecord{
			Binding: binding,
		})
		st.seedSetting("assistant.background_round_forks", map[string]any{
			fork: map[string]any{"base": base, "machine": "server", "at": time.Now()},
		})
		st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{fork: {
			{"from": "supervise", "tool": "supervise", "text": "Review the fork", "at": time.Now(), "once_id": once},
		}}})
		hub := newSetupTestHub(newFakeClock(time.Now()))
		hub.launchers = []proto.Launcher{{Name: "agy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true}}
		hub.sessions = []proto.Session{{
			SessionID: fork, MachineID: "server", Assistant: true, Status: proto.StatusIdle,
			SourceKind: proto.SourceRuntime, Agent: "agy", Launcher: "agy", Model: "fork-review-model",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true, SupervisionPolicy: true},
		}}
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
		defer svc.Close()
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		synctest.Wait()

		sent := hub.deliveredTo(fork)
		if len(sent) != 1 || sent[0].OnceID != once {
			t.Fatalf("fork delivery = %v, want once %q", sent, once)
		}
		source := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: sent[0].Text})
		if source == nil || source.TurnModel != binding.Model {
			t.Fatalf("attested fork must use the background supervisor purpose model %q: %+v", binding.Model, source)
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
		if src == nil || src.TurnModel != "" {
			t.Fatalf("main supervision request must not claim the background purpose model: %+v", src)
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

func TestSupervisionQueueRevalidatesKeptPickQuotaBeforeRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const main, once = "main", "quota-retry"
		now := time.Now()
		reset := now.Add(time.Minute)
		st := newSetupTestStore()
		st.seedSetting("assistant", map[string]any{"main": main, "machine_id": "server"})
		st.seedSetting(models.ModelPicksKey, map[string]models.ModelPick{
			main: {MachineID: "server", Launcher: "agy", Model: main, Effort: "high"},
		})
		st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{main: {
			{"from": "supervise", "tool": "supervise", "text": "Review progress", "at": now, "once_id": once},
		}}})
		hub := newSetupTestHub(newFakeClock(now))
		hub.launchers = []proto.Launcher{{Name: "agy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true}}
		hub.sessions = []proto.Session{{
			SessionID: main, MachineID: "server", Assistant: true, Status: proto.StatusIdle,
			Agent: "agy", Launcher: "agy", Model: main, UpdatedAt: now,
			TurnErrorKind:     proto.TurnErrorUsageLimit,
			TurnError:         "API Error: 429 usage limit reached",
			TurnErrorResetsAt: &reset,
			Capabilities:      &proto.SessionCapabilities{Read: true, Send: true, SupervisionPolicy: true},
		}}
		svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: t.Logf})
		defer svc.Close()
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		synctest.Wait()

		if sent := hub.deliveredTo(main); len(sent) != 0 {
			t.Fatalf("quota wait sent before recovery: %v", sent)
		}
		heads := savedQueueHeads(st, main)
		if len(heads) != 1 || heads[0]["once_id"] != once {
			t.Fatalf("quota wait dropped the queue head: %v", heads)
		}

		// The next attempt must read the final pick and the current session quota,
		// not reuse a stale resolution or fall back to another model.
		<-time.After(30 * time.Second)
		synctest.Wait()
		hub.sessions[0].TurnErrorKind = ""
		hub.sessions[0].TurnError = ""
		hub.sessions[0].TurnErrorResetsAt = nil
		svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: hub.sessions})
		<-time.After(31 * time.Second)
		synctest.Wait()

		if sent := hub.deliveredTo(main); len(sent) != 1 || sent[0].OnceID != once {
			t.Fatalf("quota recovery retry: sends=%v", sent)
		}
		if heads := savedQueueHeads(st, main); len(heads) != 0 {
			t.Fatalf("retry left the queue head: %v", heads)
		}
	})
}
