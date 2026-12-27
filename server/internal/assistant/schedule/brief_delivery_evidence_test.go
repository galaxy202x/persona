package schedule_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/schedule/scheduletest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// briefingLogHost is the schedule's Host with a store and a readable log; any other call reaches the nil Host and panics.
type briefingLogHost struct {
	schedule.Host
	store platform.Store
	logs  []string
}

func (h *briefingLogHost) Store() platform.Store { return h.store }

func (h *briefingLogHost) Logf(format string, args ...any) {
	h.logs = append(h.logs, fmt.Sprintf(format, args...))
}

// The scheduler's receipts and the briefing adapter together. It is in the external test package because the adapter
// reaches the schedule through the extension manager, so the schedule's own test package cannot import it.
func TestBriefingPostgresDeliveryEvidence(t *testing.T) {
	store := scheduletest.Store(t, schedule.TasksKey, schedule.RoutinesKey, schedule.FollowupsKey, schedule.RunsKey)
	scheduletest.Writer(t, store)
	task := schedule.Task{ID: "check", Prompt: "Check", Repeat: schedule.RepeatInterval, EveryMinutes: 15, Enabled: true,
		At: time.Now().UTC().Add(-time.Second), MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant"}
	ctx := t.Context()
	if err := store.PutSettings(ctx, map[string]any{schedule.TasksKey: []schedule.Task{task}, schedule.BriefFallbacksKey: map[string]time.Time{}}); err != nil {
		t.Fatal(err)
	}
	id := briefingadapt.FallbackID(task.ID, task.At)
	key, mirror := "sent:push:"+id, "sent:mirror:"+id
	logged := &briefingLogHost{store: store}
	component := schedule.NewWithFeatures(logged, nil, nil, nil)
	if err := component.ScheduleReadable(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		for _, line := range logged.logs {
			if strings.Contains(line, key) && strings.Contains(line, want) {
				logged.logs = nil
				return
			}
		}
		t.Fatalf("missing %q in %v", want, logged.logs)
	}

	// A stale writer must not reserve a receipt. A successor can still submit.
	scheduletest.Writer(t, store)
	if component.ClaimFallbackReceipt(ctx, key) {
		t.Fatal("stale writer admitted a delivery")
	}
	check("receipt=not_submitted")
	first := schedule.NewWithFeatures(logged, nil, nil, nil)
	attach := func(c *schedule.Component) *briefingadapt.Runner {
		r := briefingadapt.New(nil, logged.Logf, nil, nil, nil, nil, nil, c, nil, nil, nil)
		r.SetTaskRun(task.ID, &modapi.BriefRun{Facts: &modapi.BriefSnapshot{At: task.At}})
		r.Sent(modapi.BriefScheduleRun{RefID: task.ID, SessionID: task.SessionID, Due: task.At})
		return r
	}
	runner := attach(first)
	_, receipt, blocked := runner.ClaimPush(task.SessionID, "en", true)
	if blocked || receipt != key {
		t.Fatalf("unexpected push reservation %q after takeover", receipt)
	}
	check("receipt=committed delivery=unknown")
	records := 0
	after := runner.ObservePush(receipt, func(_ context.Context, _ assistantwire.NotifyResult, err error) {
		if errors.Is(err, context.DeadlineExceeded) {
			records++
		}
	})
	after(ctx, assistantwire.NotifyResult{}, context.DeadlineExceeded)
	check("delivery=unknown timeout=true")
	if _, _, blocked := runner.ClaimPush(task.SessionID, "en", true); !blocked || records != 1 {
		t.Fatalf("timeout allowed another push or lost the notification record: %d", records)
	}

	// An old writer knows only the timestamp map. It must retain this key
	// while claiming another channel, even if it crashes before sending.
	var receipts map[string]time.Time
	rev, _, err := store.SettingWithRevision(ctx, schedule.BriefFallbacksKey, &receipts)
	if err != nil || len(receipts) != 1 || receipts[key].IsZero() {
		t.Fatalf("legacy receipt: %v %v", receipts, err)
	}
	receipts[mirror] = task.At
	rev, saved, err := store.CompareSettingRevision(ctx, schedule.BriefFallbacksKey, rev, receipts)
	if err != nil || !saved {
		t.Fatalf("legacy write: %v %v", saved, err)
	}
	restarted := schedule.NewWithFeatures(logged, nil, nil, nil)
	if _, _, blocked := attach(restarted).ClaimPush(task.SessionID, "en", true); !blocked || first.ClaimFallbackReceipt(ctx, mirror) {
		t.Fatal("replay sent again")
	}
	check("receipt=existing")
	var got map[string]time.Time
	gotRev, _, err := store.SettingWithRevision(ctx, schedule.BriefFallbacksKey, &got)
	if err != nil || gotRev != rev || !maps.Equal(got, receipts) {
		t.Fatalf("duplicate rewrote receipts: rev=%d map=%v err=%v", gotRev, got, err)
	}
}
