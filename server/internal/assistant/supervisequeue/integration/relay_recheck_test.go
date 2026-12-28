package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func recheckService(st *backlogStore) (*assistant.Service, *backlogHub) {
	return newBacklogService(st, proto.Session{SessionID: scanTarget, MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "sender", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
}

func recheckTick(t *testing.T, svc *assistant.Service, h *backlogHub) {
	svc.SessionsChanged(t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: h.sessions})
	synctest.Wait()
}

func recheckPages(tail int, appendDuring bool) func(json.RawMessage) (json.RawMessage, error) {
	return func(raw json.RawMessage) (json.RawMessage, error) {
		var p struct {
			Before int `json:"before_seq"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		end := tail
		if p.Before > 0 {
			end = p.Before - 1
			if appendDuring {
				tail = 14
			}
		}
		item := proto.Item{Seq: end, TS: time.Now(), Role: "user", Kind: proto.KindText, Text: "other"}
		if appendDuring && end == 14 {
			item.Text = prompts.RelayMessageText("first", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "sender"}, "relay-first")
		}
		return json.Marshal(map[string]any{"items": []proto.Item{item}, "has_more": end > 1})
	}
}

func TestRelayPartialPage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Now().Add(-time.Minute)
		m := scanMessage("sender", "first", at)
		m["tried_at"], m["looks"] = at, 2
		st := scanStore(m)
		svc, h := recheckService(st)
		defer svc.Close()
		h.readPage = func(json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"partial":true,"has_more":false,"items":[{"seq":9}]}`), nil
		}
		recheckTick(t, svc, h)
		if len(h.snapshotSends()) != 0 || queueLenFor(st, scanTarget) != 1 {
			t.Fatal("incomplete page caused retry or retirement")
		}
	})
}

func TestRelayRestartTail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Now().Add(-time.Minute)
		m := scanMessage("sender", "first", at)
		m["tried_at"], m["looks"] = at, 2
		st := scanStore(m)
		svc, h := recheckService(st)
		h.readPage = recheckPages(13, false)
		recheckTick(t, svc, h)
		svc.Close()
		if !strings.Contains(string(st.rawSetting(relaySettingKey)), `"scan_from":4`) {
			t.Fatal("missing first batch")
		}
		<-time.After(time.Minute)
		svc, h = recheckService(st)
		defer svc.Close()
		h.readPage = recheckPages(13, true)
		recheckTick(t, svc, h)
		if len(h.snapshotSends()) != 0 || queueLenFor(st, scanTarget) != 0 {
			t.Fatal("missed an arrival during the final batch")
		}
	})
}

func TestRelayRetryBudget(t *testing.T) {
	checkDigestBudget(t, false)
}

func TestRelayMismatchBudget(t *testing.T) {
	checkDigestBudget(t, true)
}

func checkDigestBudget(t *testing.T, changed bool) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Now().Add(-time.Hour)
		m := scanMessage("sender", "first", at)
		m["tool"] = "supervise"
		st := scanStore(m)
		if changed {
			st.todos = []db.TodoRow{{ID: "ready", Title: "Ready", CreatedAt: at, UpdatedAt: at}}
			st.supervision = []db.TodoSupervisionRow{{TodoID: "ready", Supervisor: scanTarget, State: "pending_review", UpdatedAt: at}}
			m["signals"] = mustMarshalSignals(t, []map[string]any{{"Todo": "ready", "Kind": "review", "Key": "review", "At": at}, {"Todo": "gone", "Kind": "review", "Key": "other", "At": at}})
			m["tried_at"], m["doubted_at"], m["looks"] = at, at, 2
			st.seedSetting(relaySettingKey, map[string]any{"queue": map[string][]map[string]any{scanTarget: {m}}})
		}
		svc, h := recheckService(st)
		defer svc.Close()
		h.readPage = recheckPages(13, false)
		recheckTick(t, svc, h)
		<-time.After(7 * time.Minute)
		synctest.Wait()
		want := 4
		if changed {
			want = 0
		}
		if len(h.snapshotSends()) != want || queueLenFor(st, scanTarget) != 0 {
			t.Fatalf("sends %d, want %d, queue %s", len(h.snapshotSends()), want, st.rawSetting(relaySettingKey))
		}
	})
}

func cancelledError() error {
	return &rpc.Error{Code: "cancelled", Message: "request cancelled", Data: json.RawMessage(`{"delivered":"unknown"}`)}
}

func TestRelayCancellationEnd(t *testing.T) {
	for _, mode := range []string{"expired", "young", "four", "partial", "read error", "pending", "busy", "offline", "timeout", "matched"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				at := time.Now().Add(-25 * time.Hour)
				if mode == "young" {
					at = time.Now().Add(-time.Hour)
				}
				m := scanMessage("sender", "first", at)
				m["tried_at"], m["looks"], m["cancellation_count"] = at, 2, 4
				if mode == "four" {
					m["cancellation_count"] = 3
				}
				if mode == "read error" || mode == "partial" || mode == "pending" || mode == "matched" {
					m["cancellation_count"] = 5
				}
				st := scanStore(m)
				if mode == "expired" {
					st = scanStore(m, scanMessage("sender", "next", time.Now()))
				}
				svc, h := recheckService(st)
				h.sendError = func(id string) error {
					if id != "relay-first" {
						return nil
					}
					switch mode {
					case "busy", "offline", "timeout":
						return &rpc.Error{Code: mode, Message: mode, Data: json.RawMessage(`{"delivered":"unknown"}`)}
					}
					return cancelledError()
				}
				switch mode {
				case "pending":
					h.readPage = recheckPages(13, false)
				case "read error", "partial":
					h.readPage = func(json.RawMessage) (json.RawMessage, error) {
						if mode == "partial" {
							return json.RawMessage(`{"partial":true}`), nil
						}
						return nil, errors.New("read failed")
					}
				case "matched":
					h.transcript[scanTarget] = []proto.Item{{Seq: 1, TS: at, Role: "user", Kind: proto.KindText, Text: prompts.RelayMessageText("first", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "sender"}, "relay-first")}}
				}
				recheckTick(t, svc, h)
				if mode == "expired" {
					<-time.After(45 * time.Second)
					recheckTick(t, svc, h)
				}
				svc.Close()
				if mode != "expired" {
					var state mixedDigestState
					if err := json.Unmarshal(st.rawSetting(relaySettingKey), &state); err != nil {
						t.Fatal(err)
					}
					if entries := state.Queue[scanTarget]; len(entries) != 0 {
						expected := map[string]int{"young": 5, "four": 4, "pending": 5}
						if entries[0].CancellationCount != expected[mode] {
							t.Fatalf("saved streak = %d, want %d", entries[0].CancellationCount, expected[mode])
						}
					}
					want := 1
					if mode == "matched" {
						want = 0
					}
					if queueLenFor(st, scanTarget) != want || queueLenFor(st, "sender") != 0 {
						t.Fatalf("unsafe retirement: %s", st.rawSetting(relaySettingKey))
					}
					return
				}
				restarted, other := recheckService(st)
				defer restarted.Close()
				recheckTick(t, restarted, other)
				var notes, next, attempts int
				for _, send := range append(h.snapshotSends(), other.snapshotSends()...) {
					switch send.OnceID {
					case "relay-first":
						attempts++
					case "relay-next":
						next++
					default:
						if send.SessionID != "sender" || !strings.Contains(send.Text, "first") || !strings.Contains(send.Text, "could not confirm") || strings.Contains(send.Text, "not delivered") {
							t.Fatalf("wrong notice: %v", send)
						}
						notes++
					}
				}
				if notes != 1 || next != 1 || attempts != 1 || queueLenFor(st, scanTarget)+queueLenFor(st, "sender") != 0 {
					t.Fatalf("notes=%d next=%d attempts=%d queue=%s", notes, next, attempts, st.rawSetting(relaySettingKey))
				}
			})
		})
	}
}

func TestRelayCancellationSequence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Now().Add(-25 * time.Hour)
		m := scanMessage("sender", "first", at)
		m["tried_at"], m["looks"] = at, 2
		st := scanStore(m)
		svc, h := recheckService(st)
		defer svc.Close()
		h.sendError = func(id string) error {
			if id == "relay-first" {
				return cancelledError()
			}
			return nil
		}
		recheckTick(t, svc, h)
		<-time.After(30 * time.Minute)
		synctest.Wait()
		sends := h.snapshotSends()
		if len(sends) != 6 || sends[5].OnceID != "relay-unconfirmed-relay-first" || queueLenFor(st, scanTarget)+queueLenFor(st, "sender") != 0 {
			t.Fatalf("expected five cancellations and one notice, got %d sends", len(sends))
		}
		for _, send := range sends[:5] {
			if send.OnceID != "relay-first" {
				t.Fatal("changed identity or sent a premature notice")
			}
		}
	})
}

func TestRelayCancellationBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Now().Add(-time.Hour)
		m := scanMessage("sender", "first", at)
		m["tried_at"], m["looks"] = at, 2
		st := scanStore(m)
		svc, h := recheckService(st)
		defer svc.Close()
		h.sendError = func(string) error { return cancelledError() }
		recheckTick(t, svc, h)
		<-time.After(10 * time.Minute)
		synctest.Wait()
		if n := len(h.snapshotSends()); n < 2 || n > 5 || queueLenFor(st, scanTarget) != 1 {
			t.Fatalf("expected progressive backoff, got %d attempts", n)
		}
	})
}

type noticeCheckpointStore struct {
	*backlogStore
	reject bool
	saved  []byte
}

func (st *noticeCheckpointStore) CompareSettingRevision(ctx context.Context, key string, rev int64, v any) (int64, bool, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return 0, false, err
	}
	if key == relaySettingKey && strings.Contains(string(raw), `"retry_stopped":true`) {
		if st.reject {
			return 0, false, errors.New("notice write failed")
		}
		if st.saved == nil {
			st.saved = raw
		}
	}
	return st.backlogStore.CompareSettingRevision(ctx, key, rev, v)
}

func TestRelayCancellationCheckpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at := time.Now().Add(-25 * time.Hour)
		m := scanMessage("sender", "first", at)
		m["tried_at"], m["looks"], m["cancellation_count"] = at, 2, 5
		st := &noticeCheckpointStore{backlogStore: scanStore(m), reject: true}
		row := proto.Session{SessionID: scanTarget, MachineID: "server", Assistant: true, Status: proto.StatusIdle}
		svc, h := newBacklogService(st, row)
		recheckTick(t, svc, h)
		svc.Close()
		if queueLenFor(st.backlogStore, scanTarget) != 1 || queueLenFor(st.backlogStore, "sender") != 0 || len(h.snapshotSends()) != 0 {
			t.Fatal("failed write must preserve the original without a notice")
		}
		st.reject = false
		<-time.After(time.Minute)
		svc, h = newBacklogService(st, row)
		recheckTick(t, svc, h)
		svc.Close()
		var snapshot mixedDigestState
		if err := json.Unmarshal(st.saved, &snapshot); err != nil || len(snapshot.Queue[scanTarget]) != 1 || len(snapshot.Queue["sender"]) != 1 {
			t.Fatalf("missing joint checkpoint: %s", st.saved)
		}
		// Restart while both the notice and the stopped original are still durable.
		st.seedSetting(relaySettingKey, snapshot)
		svc, h = recheckService(st.backlogStore)
		recheckTick(t, svc, h)
		svc.Close()
		if sends := h.snapshotSends(); len(sends) != 1 || sends[0].OnceID != "relay-unconfirmed-relay-first" {
			t.Fatalf("expected only the saved notice: %v", sends)
		}
		// Restart after the sender already consumed the notice but before the original retired.
		delete(snapshot.Queue, "sender")
		st.seedSetting(relaySettingKey, snapshot)
		svc, h = recheckService(st.backlogStore)
		defer svc.Close()
		recheckTick(t, svc, h)
		if len(h.snapshotSends()) != 0 || queueLenFor(st.backlogStore, scanTarget)+queueLenFor(st.backlogStore, "sender") != 0 {
			t.Fatalf("replayed after restart: %s", st.rawSetting(relaySettingKey))
		}
	})
}
