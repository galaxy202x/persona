package assembly

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type blockingHistoryPageStore struct {
	platform.Store
}

func (blockingHistoryPageStore) Setting(context.Context, string, any) (bool, error) {
	return false, nil
}
func (blockingHistoryPageStore) ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error) {
	return nil, nil
}
func (blockingHistoryPageStore) PutConversationPage(context.Context, db.ConversationPage) error {
	return nil
}
func (blockingHistoryPageStore) ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]logwire.Item, error) {
	return nil, nil
}
func (blockingHistoryPageStore) ConversationItem(context.Context, string, string, string, string) (*logwire.Item, error) {
	return nil, nil
}
func (blockingHistoryPageStore) PutConversationSummary(context.Context, string, string, string, int64, string) error {
	return nil
}
func (blockingHistoryPageStore) ConversationHistoryStats(context.Context) (db.ConversationHistoryStats, error) {
	return db.ConversationHistoryStats{}, nil
}

type stubHistoryBase struct {
	platform.Base
	store platform.Store
}

func (b stubHistoryBase) Store() platform.Store { return b.store }
func (stubHistoryBase) Logf(string, ...any)     {}
func (stubHistoryBase) Call(context.Context, string, string, any, any) error {
	return nil
}
func (stubHistoryBase) DeviceList(context.Context) []assistantwire.Device {
	return []assistantwire.Device{{ID: "pc", Online: true, Reachable: true}}
}

func TestRunHistoryLoopDoesNotBlockLogicalSweepBehindHistorySweep(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	st := blockingHistoryPageStore{}

	base := stubHistoryBase{store: st}
	routes := struct{ platform.Routes }{}
	history := NewDurableHistory(base, routes, DurableHistoryPorts{
		ConversationAvailable: func(context.Context, string, string) error { return nil },
		Eligible:              func(context.Context, string, string) bool { return true },
		ListedSession:         func(context.Context, string, string) (proto.Session, bool) { return proto.Session{}, false },
		ListedSessions: func(ctx context.Context, _ string) ([]proto.Session, bool) {
			enterOnce.Do(func() { close(entered) })
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, false
		},
		LogicalConversation: func(context.Context, string, string) (*db.LogicalConversation, error) { return nil, nil },
		ObserveLogical:      func(context.Context, string, string, string, string, int, int64) error { return nil },
		PhysicalAliases:     func(m string) []string { return []string{m} },
		SameMachine:         func(a, b string) bool { return a == b },
		Shadows:             func(context.Context) func(string, string) bool { return func(string, string) bool { return false } },
		AfterHistorySync:    func(context.Context, durablehistory.PageStore, string, proto.Session) {},
	})

	var logicalRuns atomic.Int32
	secondRun := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunHistoryLoop(ctx, history, HistoryLoopPorts{
			Store: func() platform.Store { return st },
			LogicalSweep: func(context.Context) {
				if logicalRuns.Add(1) == 2 {
					close(secondRun)
				}
			},
			ConvSwitchWake:       func() {},
			MachineFallbackSweep: func(context.Context, time.Time) {},
			HasLogicalIndex:      func(context.Context) bool { return true },
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-release:
		default:
			close(release)
		}
		<-done
	})

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("history.Sweep did not start")
	}

	// Wake the loop while history.Sweep is still blocked on the slow node read.
	history.Wake()

	select {
	case <-secondRun:
	case <-time.After(3 * time.Second):
		t.Fatalf("LogicalSweep stayed blocked behind history.Sweep (runs=%d)", logicalRuns.Load())
	}

	close(release)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("RunHistoryLoop did not exit cleanly after context cancellation")
	}
}
