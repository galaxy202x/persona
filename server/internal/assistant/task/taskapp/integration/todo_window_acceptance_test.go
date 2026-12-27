package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type acceptanceReadFault struct{ *windowStore }

func (s acceptanceReadFault) TodoGroup(ctx context.Context, id string) ([]string, error) {
	if id == "retry_unknown" || id == "remind_unknown" {
		return nil, errors.New("temporary task read failure")
	}
	return s.windowStore.TodoGroup(ctx, id)
}

// Each loop visits the unavailable task before its missing control in a
// sorted sweep. Wait for both control deletions to be durable before reading.
func TestTodoWindowAcceptanceReadFailure(t *testing.T) {
	st := acceptanceReadFault{newWindowStore(t)}
	now := time.Now().UTC()
	asks := map[string]any{}
	for _, suffix := range []string{"unknown", "verified_missing"} {
		asks["retry_"+suffix] = map[string]any{"asked_at": now.Add(-time.Minute), "changed": "Example result", "how": "Check the report"}
		asks["remind_"+suffix] = map[string]any{"asked_at": now.Add(-48 * time.Hour), "message_id": "sample_card", "changed": "Example result", "how": "Check the report"}
	}
	saved := runAcceptanceSweep(t, st, asks, func(saved map[string]json.RawMessage) bool {
		return saved["retry_verified_missing"] == nil && saved["remind_verified_missing"] == nil
	})
	if len(saved) != 2 || saved["retry_unknown"] == nil || saved["remind_unknown"] == nil {
		t.Fatal("unavailable tasks lost acceptance cards")
	}
}

func TestTodoWindowAcceptanceReleasesObsoleteRounds(t *testing.T) {
	st := acceptanceReadFault{newWindowStore(t)}
	ctx := t.Context()
	cutoff := time.Now().UTC().Truncate(time.Second).Add(-records.ResidentAge)
	done := cutoff.Add(-72 * time.Hour)
	reopened := done.Add(-time.Hour)
	asked := reopened.Add(-time.Hour)
	ids := []string{"remind_ended", "remind_stale", "retry_ended", "retry_stale"}
	asks := map[string]any{}
	for i, id := range ids {
		row := db.TodoRow{ID: id, Title: "Verify a closed task", ItemType: db.ItemTypeTask, CreatedAt: asked, UpdatedAt: done, DoneAt: &done, DoneBy: db.DoneByCancelled}
		if i%2 == 1 {
			// An automatic completion alone leaves verification open. This
			// round is obsolete only because the task reopened after it.
			row.DoneBy, row.ReopenedAt = db.DoneByAuto, &reopened
		}
		mustSeedSetting(t, st.CreateTodo(ctx, row))
		ask := map[string]any{"asked_at": asked, "changed": "Example result", "how": "Check the report"}
		if i < 2 {
			ask["message_id"] = "card_" + id
		}
		asks[id] = ask
	}
	resident := func() []string {
		t.Helper()
		got, err := st.ResidentTodoIDs(ctx, cutoff)
		mustSeedSetting(t, err)
		slices.Sort(got)
		return got
	}
	mustSeedSetting(t, st.PutSetting(ctx, "assistant.acceptance", asks))
	if got := resident(); !slices.Equal(got, ids) {
		t.Fatalf("pending cards did not protect tasks: %v", got)
	}
	saved := runAcceptanceSweep(t, st, asks, func(saved map[string]json.RawMessage) bool { return len(saved) == 0 })
	if len(saved) != 0 || len(resident()) != 0 {
		t.Fatal("obsolete cards still protect tasks")
	}
	var cold []string
	mustSeedSetting(t, st.VisitColdTodos(ctx, cutoff, ids, func(id string, _ int64, _, _ time.Time, _ bool) { cold = append(cold, id) }))
	slices.Sort(cold)
	if !slices.Equal(ids, cold) {
		t.Fatalf("sweep candidates %v", cold)
	}
	for _, id := range ids {
		row, err := st.GetTodo(ctx, id)
		if err != nil || row == nil || row.DoneAt == nil {
			t.Fatalf("closed task %s lost: %v", id, err)
		}
	}
}

func runAcceptanceSweep(t *testing.T, st acceptanceReadFault, asks map[string]any, complete func(map[string]json.RawMessage) bool) map[string]json.RawMessage {
	t.Helper()
	ctx := t.Context()
	mustSeedSetting(t, st.PutSetting(ctx, "assistant.acceptance", asks))
	mustSeedSetting(t, st.PutSetting(ctx, schedule.TasksKey, []schedule.Task{{ID: "morning", Title: "Morning briefing", Enabled: true, Repeat: schedule.RepeatDaily, Time: "00:00"}}))
	hub := newStopGateHub(t)
	hub.hookMu.Lock()
	hub.onAppCall = func(ctx context.Context, call assistant.AppCall) (bool, json.RawMessage, error) {
		if call.AppID == assistantwire.AppFeishu && call.Method == assistantwire.FeishuStatusGet {
			return true, feishuReadyStatusJSON(), nil
		}
		return false, nil, nil
	}
	hub.hookMu.Unlock()
	svc := newStopGateService(t, hub, st, &testTaskTimings{AcceptTick: 20 * time.Millisecond}, nil)
	stop, stopped, _ := startBusHubRun(t, svc, helloHub(t))
	defer stop()
	read := func() map[string]json.RawMessage {
		t.Helper()
		var saved map[string]json.RawMessage
		if ok, err := st.Setting(ctx, "assistant.acceptance", &saved); !ok || err != nil {
			t.Fatal("missing acceptance book", err)
		}
		return saved
	}
	waitUntil(t, "durable acceptance cleanup", func() bool { return complete(read()) })
	stop()
	waitChan(t, "manager stop", 8*time.Second, stopped)
	return read()
}
