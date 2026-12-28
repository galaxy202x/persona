package integration_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// countingSweepStore wraps switchHealthMemStore so a test can observe how many logicalSweep passes were needed
// and gate subsequent sweeps to prove a single sweep pass completed the work.
type countingSweepStore struct {
	*switchHealthMemStore
	sweepReads  atomic.Int32
	blockSecond chan struct{}
}

func (s *countingSweepStore) ConversationsWithPendingInput(ctx context.Context) (map[[2]string]bool, error) {
	n := s.sweepReads.Add(1)
	if n >= 2 && s.blockSecond != nil {
		select {
		case <-s.blockSecond:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.switchHealthMemStore.ConversationsWithPendingInput(ctx)
}

func TestIdleActiveSwitchesDoNotStarveTrailingSwitchInSingleSweep(t *testing.T) {
	ctx := t.Context()
	sessions := []string{"a-01", "a-02", "a-03", "a-04", "a-05", "a-06", "z-target"}
	hub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true, Agent: "codex", Model: "gpt-5"}, sessions...)
	svc, baseStore := setupSwitchHealthService(t, hub, []models.LauncherHealth{
		{Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative, Agent: "codex", State: models.HealthOK, CheckedAt: time.Now().UTC()},
		{Machine: "server", Launcher: "claude", Channel: proto.NativeChannel("claude"), ChannelKind: proto.ChannelNative, Agent: "claude", State: models.HealthOK, CheckedAt: time.Now().UTC()},
	}, nil)

	// Wrap store so only ONE LogicalSweep pass is allowed to read LogicalConversations.
	blockSecond := make(chan struct{})
	store := &countingSweepStore{switchHealthMemStore: baseStore, blockSecond: blockSecond}
	svc = assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
	})

	// Seed 6 idle zero-turn activated switches ahead of z-target in lexical order (> logicalSweepAdvanceLimit=4).
	baseStore.mu.Lock()
	for i := 1; i <= 6; i++ {
		sid := fmt.Sprintf("a-%02d", i)
		baseStore.convs[[2]string{"server", sid}] = &db.LogicalConversation{
			MachineID: "server",
			SessionID: sid,
			Epoch:     2,
			History:   "h1",
			Segments: []logwire.Segment{
				{ID: sid + "-seg-1", Ordinal: 1, MachineID: "server", SessionID: sid, Engine: "claude", Launcher: "claude", State: "retired"},
				{ID: sid + "-seg-2", Ordinal: 2, MachineID: "server", SessionID: sid + "-target", Engine: "codex", Launcher: "codex", State: "active"},
			},
			Switch: &db.ConversationSwitch{
				OperationID:   "op-idle-" + sid,
				ExpectedEpoch: 1,
				SourceSegment: sid + "-seg-1",
				TargetSegment: sid + "-seg-2",
				Phase:         "active",
				CreatedAt:     time.Now().Add(-24 * time.Hour),
			},
		}
	}
	baseStore.mu.Unlock()

	w := postSwitch(ctx, svc, "z-target", "op-z-target", "codex", 1)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
		t.Fatalf("POST /switch = %d %s, want 200 preparing", w.Code, w.Body)
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		close(blockSecond)
		cancelRun()
		<-runDone
	})

	// z-target must be activated on the very first sweep pass (before blockSecond opens).
	select {
	case activated := <-hub.activateCh:
		if activated != "z-target" {
			t.Fatalf("activated = %q, want z-target", activated)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("z-target switch was starved behind 6 idle phase=active switches in the first logicalSweep pass")
	}
}

func TestExpiredSwitchDrainsQueuedInputInSameSweepPass(t *testing.T) {
	ctx := t.Context()
	hub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true, Agent: "codex", Model: "gpt-5"}, "chat")
	svc, baseStore := setupSwitchHealthService(t, hub, []models.LauncherHealth{
		{Machine: "server", Launcher: "codex", Channel: proto.NativeChannel("codex"), ChannelKind: proto.ChannelNative, Agent: "codex", State: models.HealthOK, CheckedAt: time.Now().UTC()},
		{Machine: "server", Launcher: "claude", Channel: proto.NativeChannel("claude"), ChannelKind: proto.ChannelNative, Agent: "claude", State: models.HealthOK, CheckedAt: time.Now().UTC()},
	}, nil)

	blockSecond := make(chan struct{})
	store := &countingSweepStore{switchHealthMemStore: baseStore, blockSecond: blockSecond}
	svc = assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
	})

	w := postSwitch(ctx, svc, "chat", "op-expired-drain", "codex", 1)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"phase":"preparing"`) {
		t.Fatalf("POST /switch = %d %s, want 200 preparing", w.Code, w.Body)
	}

	var reply struct {
		OK     bool `json:"ok"`
		Queued bool `json:"queued"`
	}
	if err := svc.Call(ctx, "server", assistant.DeviceAssistantSend, map[string]any{
		"session_id": "chat", "text": "hello after expiry", "client_msg_id": "msg-expired-1",
	}, &reply); err != nil || !reply.OK || !reply.Queued {
		t.Fatalf("queue send = %+v, err=%v", reply, err)
	}

	// Age the switch past the 5m preparation limit before the first sweep runs.
	baseStore.setSwitchCreatedAt("server", "chat", "op-expired-drain", time.Now().Add(-10*time.Minute))

	runCtx, cancelRun := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		close(blockSecond)
		cancelRun()
		<-runDone
	})

	// Both switch expiration AND queued input delivery must happen on the very first sweep pass.
	select {
	case msgID := <-baseStore.drainedCh:
		if msgID != "msg-expired-1" {
			t.Fatalf("drained msg = %q, want msg-expired-1", msgID)
		}
	case <-time.After(3 * time.Second):
		phase, errText := getSwitchPhase(t, ctx, svc, "chat", "op-expired-drain")
		t.Fatalf("queued input was not drained in the same sweep pass as switch expiration (phase=%q err=%q)", phase, errText)
	}

	_, _, _, sends := hub.stats()
	if len(sends) != 1 || sends[0].SessionID != "chat" || sends[0].ClientMsgID != "msg-expired-1" {
		t.Fatalf("expected queued message delivered to source chat, got %+v", sends)
	}
}
