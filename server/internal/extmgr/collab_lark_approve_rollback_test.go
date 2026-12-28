package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/collabport"
	"github.com/nwverse/persona/server/internal/collabwire"
	"pgregory.net/rapid"
)

type hookCollabPutStore struct {
	Store
	mu    sync.Mutex
	onPut func(key string, raw json.RawMessage)
}

func (s *hookCollabPutStore) setOnPut(fn func(key string, raw json.RawMessage)) {
	s.mu.Lock()
	s.onPut = fn
	s.mu.Unlock()
}

func (s *hookCollabPutStore) PutSetting(ctx context.Context, key string, v any) error {
	if err := s.Store.PutSetting(ctx, key, v); err != nil {
		return err
	}
	raw, _ := json.Marshal(v)
	s.mu.Lock()
	fn := s.onPut
	s.mu.Unlock()
	if fn != nil {
		fn(key, raw)
	}
	return nil
}

type failConfirmEngine struct {
	collabport.Engine
	fail atomic.Bool
}

func (e *failConfirmEngine) ConfirmRoundtableAgenda(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, actorID collabwire.ParticipantID, agenda []string) (collabwire.GroupRun, error) {
	if e.fail.Load() {
		return collabwire.GroupRun{}, errors.New("simulated confirm agenda failure")
	}
	return e.Engine.ConfirmRoundtableAgenda(ctx, groupID, runID, actorID, agenda)
}

func wrapFailConfirmEngine(lw *larkWorld) *failConfirmEngine {
	lw.h.collab.mu.Lock()
	defer lw.h.collab.mu.Unlock()
	w := &failConfirmEngine{Engine: lw.h.collab.engine}
	lw.h.collab.engine = w
	return w
}

func persistedCollabLarkBindings(t testing.TB, st Store) []collabLarkBinding {
	t.Helper()
	var saved collabLarkState
	if _, err := st.Setting(context.Background(), collabLarkKey, &saved); err != nil {
		t.Fatalf("read persisted collab.lark: %v", err)
	}
	return saved.Bindings
}

func TestCollabLarkApproveRollsBackBindingOnPostSaveFailure(t *testing.T) {
	needsLarkModule(t)

	t.Run("bot_disabled_after_save", func(t *testing.T) {
		lw := newLarkWorld(t, true)
		baseStore := lw.h.store
		hooked := &hookCollabPutStore{Store: baseStore}
		lw.h.store = hooked

		lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable release plan", atBot))
		reqID := lw.request(t)["id"].(string)

		var triggered sync.Once
		hooked.setOnPut(func(key string, raw json.RawMessage) {
			if key != collabLarkKey {
				return
			}
			var st collabLarkState
			if json.Unmarshal(raw, &st) == nil && len(st.Bindings) > 0 {
				triggered.Do(func() {
					// Simulate the bot being disabled concurrently right after the binding was saved.
					lw.h.bots.mu.Lock()
					lw.h.bots.set.Enabled = false
					lw.h.bots.mu.Unlock()
				})
			}
		})

		lw.decision(t, "approve_request", reqID, http.StatusConflict)

		if lw.h.collabLarkHasChat(larkRoundChat) {
			t.Fatal("failed approval left dead binding in memory (collabLarkHasChat == true)")
		}
		if got := lw.settings(t)["bindings"].([]any); len(got) != 0 {
			t.Fatalf("settings bindings = %v, want empty after failed approval", got)
		}
		if persisted := persistedCollabLarkBindings(t, baseStore); len(persisted) != 0 {
			t.Fatalf("persisted collab.lark bindings = %+v, want empty after failed approval", persisted)
		}
	})

	t.Run("confirm_agenda_fails_after_save", func(t *testing.T) {
		lw := newLarkWorld(t, true)
		baseStore := lw.h.store
		wrapped := wrapFailConfirmEngine(lw)

		lw.send(t, roundtableEvent(larkTopicRoot, "ou_me", "@_user_1 /roundtable confirm failure", atBot))
		reqID := lw.request(t)["id"].(string)

		wrapped.fail.Store(true)
		lw.decision(t, "approve_request", reqID, http.StatusConflict)

		if lw.h.collabLarkHasChat(larkRoundChat) {
			t.Fatal("failed ConfirmRoundtableAgenda left dead binding in memory")
		}
		if got := lw.settings(t)["bindings"].([]any); len(got) != 0 {
			t.Fatalf("settings bindings = %v, want empty after ConfirmRoundtableAgenda failure", got)
		}
		if persisted := persistedCollabLarkBindings(t, baseStore); len(persisted) != 0 {
			t.Fatalf("persisted collab.lark bindings = %+v, want empty after ConfirmRoundtableAgenda failure", persisted)
		}
	})
}

func TestRapidCollabLarkApproveBindingAtomicity(t *testing.T) {
	needsLarkModule(t)

	lw := newLarkWorld(t, true)
	baseStore := lw.h.store
	hooked := &hookCollabPutStore{Store: baseStore}
	lw.h.store = hooked
	wrapped := wrapFailConfirmEngine(lw)
	iter := 0

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		// 0=succeed, 1=bot_disabled_after_save, 2=chat_blocked_after_save, 3=confirm_agenda_fails
		mode := rapid.IntRange(0, 3).Draw(rt, "mode")
		hasUnrelated := rapid.Bool().Draw(rt, "has_unrelated_binding")

		hooked.setOnPut(nil)
		wrapped.fail.Store(false)
		lw.h.bots.mu.Lock()
		lw.h.bots.set.Enabled = true
		lw.h.bots.set.GroupAccess = nil
		pair := collabLarkPair(lw.h.bots.set)
		lw.h.bots.mu.Unlock()

		var baseBindings []collabLarkBinding
		if hasUnrelated {
			baseBindings = []collabLarkBinding{{
				ID:      fmt.Sprintf("other-%d", iter),
				ChatID:  "oc_unrelated",
				RootID:  fmt.Sprintf("om_other_%d", iter),
				Mode:    "topic",
				Pair:    pair,
				GroupID: "grp_unrelated",
				RunID:   "run_unrelated",
			}}
		}
		lw.h.collabLark.mu.Lock()
		next := lw.h.collabLark.state
		next.Bindings = baseBindings
		next.Requests = nil
		if err := lw.h.collabLarkSaveLocked(context.Background(), next); err != nil {
			lw.h.collabLark.mu.Unlock()
			rt.Fatalf("reset collab.lark state: %v", err)
		}
		lw.h.collabLark.mu.Unlock()

		rootID := fmt.Sprintf("om_rapid_%d", iter)
		extra := map[string]any{"chat_type": "group", "chat_id": larkRoundChat, "thread_id": fmt.Sprintf("omt_rapid_%d", iter), "mentions": atBot}
		lw.send(t, botMessageEvent(rootID, "ou_me", "text", textContent("@_user_1 /roundtable rapid topic"), extra))
		reqID := lw.request(t)["id"].(string)

		if mode == 3 {
			wrapped.fail.Store(true)
		} else if mode == 1 || mode == 2 {
			var triggered sync.Once
			hooked.setOnPut(func(key string, raw json.RawMessage) {
				if key != collabLarkKey {
					return
				}
				var st collabLarkState
				if json.Unmarshal(raw, &st) != nil {
					return
				}
				for _, b := range st.Bindings {
					if b.ID == reqID {
						triggered.Do(func() {
							lw.h.bots.mu.Lock()
							if mode == 1 {
								lw.h.bots.set.Enabled = false
							} else {
								lw.h.bots.set.GroupAccess = &botGroupAccess{
									BlockedChats: []botGroupMember{{ID: larkRoundChat}},
								}
							}
							lw.h.bots.mu.Unlock()
						})
						return
					}
				}
			})
		}

		wantStatus := http.StatusOK
		if mode != 0 {
			wantStatus = http.StatusConflict
		}
		lw.decision(t, "approve_request", reqID, wantStatus)
		lw.settle(t)

		wantTarget := mode == 0
		if got := lw.h.collabLarkHasChat(larkRoundChat); got != wantTarget {
			rt.Fatalf("mode=%d hasUnrelated=%v: collabLarkHasChat=%v want %v", mode, hasUnrelated, got, wantTarget)
		}
		if got := lw.h.collabLarkHasChat("oc_unrelated"); got != hasUnrelated {
			rt.Fatalf("mode=%d hasUnrelated=%v: unrelated chat binding=%v want %v", mode, hasUnrelated, got, hasUnrelated)
		}
		wantTotal := len(baseBindings)
		if wantTarget {
			wantTotal++
		}
		persisted := persistedCollabLarkBindings(t, baseStore)
		if len(persisted) != wantTotal {
			rt.Fatalf("mode=%d hasUnrelated=%v: persisted bindings=%d want %d (%+v)", mode, hasUnrelated, len(persisted), wantTotal, persisted)
		}
	})
}
