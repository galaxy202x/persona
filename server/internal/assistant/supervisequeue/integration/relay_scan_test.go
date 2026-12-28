package integration_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const scanTarget = "target"

func scanMessage(from, text string, at time.Time) map[string]any {
	return map[string]any{"once_id": "relay-" + text, "tool": "conversation_send", "from": from, "text": text, "at": at, "queued_at": at}
}

func scanStore(queue ...map[string]any) *backlogStore {
	st := newBacklogStore(false)
	st.seedSetting("assistant.settings", map[string]any{"machine_id": "server", "main": "main-conv"})
	st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{scanTarget: queue}})
	return st
}

func scanDrain(t *testing.T, st *backlogStore, items []proto.Item) *backlogHub {
	t.Helper()
	svc, h := newBacklogService(st, proto.Session{SessionID: scanTarget, MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	h.readPage = func(raw json.RawMessage) (json.RawMessage, error) {
		if items == nil {
			return nil, errors.New("unavailable")
		}
		var in struct {
			Before int `json:"before_seq"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
		end := len(items)
		if in.Before > 0 {
			end = in.Before - 1
		}
		return json.Marshal(map[string]any{"items": items[end-1 : end], "has_more": end > 1})
	}
	svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: h.sessions})
	synctest.Wait()
	return h
}

func TestRelayScanAcrossRestart(t *testing.T) {
	for _, scenario := range []string{"found", "missing", "late", "read failure"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				at := time.Now().UTC()
				head := scanMessage("source", "first", at)
				head["tried_at"], head["looks"] = at, 2
				st := scanStore(head)
				items := make([]proto.Item, 13)
				for i := range items {
					items[i] = proto.Item{Seq: i + 1, TS: at, Role: "user", Kind: proto.KindText, Text: "other"}
				}
				text := prompts.RelayMessageText("first", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "source"}, "relay-first")
				if scenario == "found" {
					items[1].Text = text
				}
				h := scanDrain(t, st, items)
				var saved struct {
					Queue map[string][]map[string]any `json:"queue"`
				}
				if err := json.Unmarshal(st.rawSetting(relaySettingKey), &saved); err != nil {
					t.Fatal(err)
				}
				q := saved.Queue[scanTarget]
				if len(h.snapshotSends()) != 0 || len(q) != 1 || q[0]["scan_from"] != float64(4) || q[0]["looks"] != float64(2) {
					t.Fatalf("partial scan: sends=%v queue=%v", h.snapshotSends(), q)
				}
				delete(q[0], "look_after")
				restarted := scanStore(q...)
				if scenario == "late" {
					items = append(items, proto.Item{Seq: 14, TS: at, Role: "user", Kind: proto.KindText, Text: text})
				}
				if scenario == "read failure" {
					items = nil
				}
				h = scanDrain(t, restarted, items)
				sends := h.snapshotSends()
				wantSent, wantQueued := 0, 0
				if scenario == "missing" {
					wantSent = 1
				}
				if scenario == "read failure" {
					wantQueued = 1
				}
				if len(sends) != wantSent || len(sends) > 0 && sends[0].OnceID != "relay-first" || queueLenFor(restarted, scanTarget) != wantQueued {
					t.Fatalf("sends=%v queue=%s", sends, restarted.rawSetting(relaySettingKey))
				}
			})
		})
	}
}

func TestRelayUnknownDoesNotResend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Now().UTC()
		head := scanMessage("source", "first", at)
		head["tried_at"], head["looks"] = at, 2
		st := scanStore(head)
		h := scanDrain(t, st, nil)
		if len(h.snapshotSends()) != 0 || queueLenFor(st, scanTarget) != 1 || !strings.Contains(string(st.rawSetting(relaySettingKey)), `"read_failures":1`) {
			t.Fatalf("read failure: %s", st.rawSetting(relaySettingKey))
		}
	})
}

func TestRelayScanOrderingExpires(t *testing.T) {
	for _, age := range []time.Duration{time.Minute, 5 * time.Minute} {
		synctest.Test(t, func(t *testing.T) {
			at := time.Now().UTC().Add(-age)
			head := scanMessage("source", "first", at)
			head["tried_at"], head["scan_from"], head["scan_through"], head["look_after"] = at, 3, 30, time.Now().Add(time.Hour)
			q := []map[string]any{head, scanMessage("source", "second", at.Add(time.Second))}
			want := "second"
			if age < 5*time.Minute {
				q = append(q, scanMessage("peer", "independent", at.Add(2*time.Second)))
				want = "independent"
			}
			st := scanStore(q...)
			sends := scanDrain(t, st, nil).snapshotSends()
			if len(sends) != 1 || !strings.Contains(sends[0].Text, want) || queueLenFor(st, scanTarget) != len(q)-1 {
				t.Fatalf("age=%v sends=%v queue=%s", age, sends, st.rawSetting(relaySettingKey))
			}
		})
	}
}

func TestReviewUnreadableTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		a := now.Add(-6 * time.Minute)
		first := scanMessage("source", "first", a)
		first["tried_at"], first["looks"] = a, 2
		st := scanStore(first, scanMessage("source", "second", now.Add(-time.Minute)))
		h := scanDrain(t, st, nil)
		<-time.After(12 * time.Minute)
		synctest.Wait()
		var q struct{ Queue map[string][]map[string]any }
		if err := json.Unmarshal(st.rawSetting(relaySettingKey), &q); err != nil {
			t.Fatal(err)
		}
		got := h.snapshotSends()
		messages := q.Queue[scanTarget]
		if len(messages) == 0 {
			t.Fatal("unreadable head dropped")
		}
		t.Logf("sends=%d remaining=%d first=%v failures=%v looks=%v", len(got), len(messages), messages[0]["once_id"], messages[0]["read_failures"], messages[0]["looks"])
		if len(got) != 1 || got[0].OnceID != "relay-second" || len(messages) != 1 || messages[0]["once_id"] != "relay-first" || messages[0]["looks"] != float64(2) {
			t.Fatal("unreadable head must stay and let sibling through")
		}
	})
}
