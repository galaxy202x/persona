package subagentlife_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestTrackerTaskStartedAndNotificationWithoutSnapshot(t *testing.T) {
	var tr subagentlife.Tracker
	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	start1 := []byte(`{"type":"system","subtype":"task_started","task_id":"ag1","task_type":"local_agent","description":"review api","is_backgrounded":true}`)
	tasks, details, handled, changed := tr.ApplyStreamEvent("task_started", start1, nil, t0)
	if !handled || !changed || !slices.Equal(tasks, []string{"review api"}) {
		t.Fatalf("after task_started 1: handled=%v changed=%v tasks=%v", handled, changed, tasks)
	}
	if len(details) != 1 || details[0].ID != "ag1" || details[0].Kind != proto.BackgroundTaskKindAgent {
		t.Fatalf("details 1 = %+v", details)
	}

	start2 := []byte(`{"type":"system","subtype":"task_started","task_id":"ag2","task_type":"local_agent","description":"review storage","is_backgrounded":true}`)
	tasks, details, handled, changed = tr.ApplyStreamEvent("task_started", start2, details, t0.Add(time.Second))
	if !handled || !changed || !slices.Equal(tasks, []string{"review api", "review storage"}) {
		t.Fatalf("after task_started 2: handled=%v changed=%v tasks=%v", handled, changed, tasks)
	}

	done1 := []byte(`{"type":"system","subtype":"task_notification","task_id":"ag1","status":"completed"}`)
	tasks, details, handled, changed = tr.ApplyStreamEvent("task_notification", done1, details, t0.Add(2*time.Second))
	if !handled || !changed || !slices.Equal(tasks, []string{"review storage"}) {
		t.Fatalf("after task_notification 1: handled=%v changed=%v tasks=%v", handled, changed, tasks)
	}

	done2 := []byte(`{"type":"system","subtype":"task_updated","task_id":"ag2","patch":{"status":"completed"}}`)
	tasks, details, handled, changed = tr.ApplyStreamEvent("task_updated", done2, details, t0.Add(3*time.Second))
	if !handled || !changed || len(tasks) != 0 || len(details) != 0 {
		t.Fatalf("after task_updated 2: handled=%v changed=%v tasks=%v details=%+v", handled, changed, tasks, details)
	}
}

func TestTrackerShellOnlySnapshotPreservesStreamSubagent(t *testing.T) {
	var tr subagentlife.Tracker
	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	start := []byte(`{"type":"system","subtype":"task_started","task_id":"ag1","task_type":"local_agent","description":"parallel review","is_backgrounded":true}`)
	tasks, details, handled, _ := tr.ApplyStreamEvent("task_started", start, nil, t0)
	if !handled || len(tasks) != 1 {
		t.Fatalf("task_started failed: handled=%v tasks=%v", handled, tasks)
	}

	// A background_tasks_changed snapshot that only reports shells (empty list)
	// must NOT erase a stream-tracked subagent that never appeared in any snapshot.
	tasks, details, err := tr.ApplySnapshot(json.RawMessage(`[]`), details, t0.Add(time.Second))
	if err != nil {
		t.Fatalf("ApplySnapshot empty: %v", err)
	}
	if !slices.Equal(tasks, []string{"parallel review"}) || len(details) != 1 || details[0].ID != "ag1" {
		t.Fatalf("shell-only empty snapshot erased stream subagent: tasks=%v details=%+v", tasks, details)
	}

	// A snapshot with a background shell keeps both the shell and the stream subagent.
	tasks, details, err = tr.ApplySnapshot(json.RawMessage(`[{"task_id":"sh1","task_type":"local_bash","description":"go test"}]`), details, t0.Add(2*time.Second))
	if err != nil {
		t.Fatalf("ApplySnapshot shell: %v", err)
	}
	if !slices.Equal(tasks, []string{"go test", "parallel review"}) {
		t.Fatalf("combined tasks = %v, want shell + subagent", tasks)
	}

	// Shell ends via empty snapshot; stream subagent still stays protected until its notification.
	tasks, details, err = tr.ApplySnapshot(json.RawMessage(`[]`), details, t0.Add(3*time.Second))
	if err != nil {
		t.Fatalf("ApplySnapshot empty 2: %v", err)
	}
	if !slices.Equal(tasks, []string{"parallel review"}) {
		t.Fatalf("after shell ended, tasks = %v, want [parallel review]", tasks)
	}

	// Notification clears the stream subagent cleanly.
	done := []byte(`{"type":"system","subtype":"task_notification","task_id":"ag1","status":"completed"}`)
	tasks, details, handled, changed := tr.ApplyStreamEvent("task_notification", done, details, t0.Add(4*time.Second))
	if !handled || !changed || len(tasks) != 0 || len(details) != 0 {
		t.Fatalf("after notification: handled=%v changed=%v tasks=%v", handled, changed, tasks)
	}
}

func TestTrackerSnapshotClearsSubagentPreviouslySeenInSnapshot(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	snapWith := json.RawMessage(`[{"task_id":"ag1","task_type":"local_agent","description":"worker 1"}]`)
	startEv := []byte(`{"type":"system","subtype":"task_started","task_id":"ag1","task_type":"local_agent","description":"worker 1","is_backgrounded":true}`)

	for _, order := range []string{"snapshot_then_started", "started_then_snapshot"} {
		t.Run(order, func(t *testing.T) {
			var tr subagentlife.Tracker
			var details []proto.BackgroundTask
			var err error
			if order == "snapshot_then_started" {
				_, details, err = tr.ApplySnapshot(snapWith, details, t0)
				if err != nil {
					t.Fatal(err)
				}
				_, details, _, _ = tr.ApplyStreamEvent("task_started", startEv, details, t0.Add(time.Millisecond))
			} else {
				_, details, _, _ = tr.ApplyStreamEvent("task_started", startEv, details, t0)
				_, details, err = tr.ApplySnapshot(snapWith, details, t0.Add(time.Millisecond))
				if err != nil {
					t.Fatal(err)
				}
			}
			if len(details) != 1 || details[0].ID != "ag1" {
				t.Fatalf("expected deduplicated single task, got %+v", details)
			}
			// Because ag1 was seen in background_tasks_changed, an empty snapshot
			// authoritatively clears it even if task_notification was never emitted.
			tasks, details, err := tr.ApplySnapshot(json.RawMessage(`[]`), details, t0.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if len(tasks) != 0 || len(details) != 0 {
				t.Fatalf("expected empty inventory after snapshot cleared ag1, got tasks=%v details=%+v", tasks, details)
			}
		})
	}
}

func TestTrackerIgnoresSubagentOwnedAndForegroundTasks(t *testing.T) {
	var tr subagentlife.Tracker
	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	// Subagent's own foreground Bash command (observed in live Claude Code 2.1.332).
	subBash := []byte(`{"type":"system","subtype":"task_started","task_id":"b1","owned_by_subagent":true,"is_backgrounded":false,"task_type":"local_bash","description":"sleep 3"}`)
	if _, _, handled, _ := tr.ApplyStreamEvent("task_started", subBash, nil, t0); handled {
		t.Fatal("subagent-owned task must not be tracked as a top-level background task")
	}

	// Explicit foreground task on parent.
	fgTask := []byte(`{"type":"system","subtype":"task_started","task_id":"b2","is_backgrounded":false,"task_type":"local_agent","description":"fg"}`)
	if _, _, handled, _ := tr.ApplyStreamEvent("task_started", fgTask, nil, t0); handled {
		t.Fatal("explicit foreground task must not be tracked")
	}

	// Foreground task later promoted to background via task_updated.
	promoted := []byte(`{"type":"system","subtype":"task_updated","task_id":"b2","task_type":"local_agent","patch":{"is_backgrounded":true,"description":"promoted worker"}}`)
	tasks, details, handled, changed := tr.ApplyStreamEvent("task_updated", promoted, nil, t0.Add(time.Second))
	if !handled || !changed || !slices.Equal(tasks, []string{"promoted worker"}) || len(details) != 1 || details[0].ID != "b2" {
		t.Fatalf("promoted task = handled:%v changed:%v tasks:%v details:%+v", handled, changed, tasks, details)
	}

	// Subagent-owned completion notification for an untracked task is a no-op.
	subDone := []byte(`{"type":"system","subtype":"task_notification","task_id":"b1","owned_by_subagent":true,"status":"completed"}`)
	if _, _, handled, _ := tr.ApplyStreamEvent("task_notification", subDone, details, t0.Add(2*time.Second)); handled {
		t.Fatal("untracked subagent-owned notification should be a no-op")
	}
}

func TestHasRunningSubagentOnDisk(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	if subagentlife.HasRunningSubagentOnDisk(dir, now, nil) {
		t.Fatal("empty dir reported running subagent")
	}

	// Unfinished meta even before .jsonl exists must be detected as running.
	metaPath := filepath.Join(dir, "agent-sub1.meta.json")
	if err := os.WriteFile(metaPath, []byte(`{"agentType":"general-purpose","description":"worker","toolUseId":"tu_1","requestShape":"background"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !subagentlife.HasRunningSubagentOnDisk(dir, now, nil) {
		t.Fatal("expected unfinished recent subagent meta to report running")
	}

	// Parent transcript already recorded subagent completion -> not running.
	if subagentlife.HasRunningSubagentOnDisk(dir, now, func(id, toolUseID string) bool {
		return id == "sub1" && toolUseID == "tu_1"
	}) {
		t.Fatal("subagent marked ended in transcript should not report running")
	}

	// Stale unfinished meta (> 20m old) -> treated as gone (never wedges).
	old := now.Add(-subagentlife.SubagentStaleAfter - time.Minute)
	if err := os.Chtimes(metaPath, old, old); err != nil {
		t.Fatal(err)
	}
	if subagentlife.HasRunningSubagentOnDisk(dir, now, nil) {
		t.Fatal("stale unfinished meta should not report running")
	}

	// Fresh .jsonl activity keeps an older meta file alive.
	jsonlPath := filepath.Join(dir, "agent-sub1.jsonl")
	if err := os.WriteFile(jsonlPath, []byte(`{"type":"assistant"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !subagentlife.HasRunningSubagentOnDisk(dir, now, nil) {
		t.Fatal("subagent with recent .jsonl activity should report running")
	}

	// Finished meta -> not running.
	if err := os.WriteFile(metaPath, []byte(`{"agentType":"general-purpose","finished":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if subagentlife.HasRunningSubagentOnDisk(dir, now, nil) {
		t.Fatal("finished subagent should not report running")
	}
}

func TestTrackerNilReceiver(t *testing.T) {
	var tr *subagentlife.Tracker
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	tr.Reset()
	if tasks, details, err := tr.ApplySnapshot(json.RawMessage(`[]`), nil, now); err == nil || tasks != nil || details != nil {
		t.Fatalf("nil ApplySnapshot = (%v, %v, %v), want nil slices and error", tasks, details, err)
	}
	start := []byte(`{"type":"system","subtype":"task_started","task_id":"ag1","task_type":"local_agent","description":"worker","is_backgrounded":true}`)
	if tasks, details, handled, changed := tr.ApplyStreamEvent("task_started", start, nil, now); handled || changed || tasks != nil || details != nil {
		t.Fatalf("nil ApplyStreamEvent = (%v, %v, %v, %v), want (nil, nil, false, false)", tasks, details, handled, changed)
	}
}

func TestHasRunningSubagentOnDiskIgnoresSymlinkDirAndZeroClock(t *testing.T) {
	now := time.Now()
	stale := now.Add(-subagentlife.SubagentStaleAfter - time.Minute)

	t.Run("symlink_jsonl_ignored", func(t *testing.T) {
		dir := t.TempDir()
		extDir := t.TempDir()
		metaPath := filepath.Join(dir, "agent-sub1.meta.json")
		if err := os.WriteFile(metaPath, []byte(`{"agentType":"general-purpose","toolUseId":"tu_1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(metaPath, stale, stale); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(extDir, "fresh.log")
		if err := os.WriteFile(target, []byte("fresh\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "agent-sub1.jsonl")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if subagentlife.HasRunningSubagentOnDisk(dir, now, nil) {
			t.Fatal("symlinked .jsonl must not extend subagent activity")
		}
	})

	t.Run("directory_jsonl_ignored", func(t *testing.T) {
		dir := t.TempDir()
		metaPath := filepath.Join(dir, "agent-sub2.meta.json")
		if err := os.WriteFile(metaPath, []byte(`{"agentType":"general-purpose","toolUseId":"tu_2"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(metaPath, stale, stale); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "agent-sub2.jsonl"), 0o700); err != nil {
			t.Fatal(err)
		}
		if subagentlife.HasRunningSubagentOnDisk(dir, now, nil) {
			t.Fatal("directory named .jsonl must not extend subagent activity")
		}
	})

	t.Run("zero_now_defaults_to_current_time", func(t *testing.T) {
		dir := t.TempDir()
		metaPath := filepath.Join(dir, "agent-sub3.meta.json")
		if err := os.WriteFile(metaPath, []byte(`{"agentType":"general-purpose","toolUseId":"tu_3"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(metaPath, stale, stale); err != nil {
			t.Fatal(err)
		}
		if subagentlife.HasRunningSubagentOnDisk(dir, time.Time{}, nil) {
			t.Fatal("zero now must not bypass staleness threshold for stale subagent")
		}
	})
}

func TestRapidHasRunningSubagentOnDiskStalenessAndSymlink(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		extDir := t.TempDir()
		baseNow := time.Now().Truncate(time.Second)

		metaAgeMin := rapid.IntRange(0, 40).Draw(rt, "metaAgeMin")
		jsonlKind := rapid.IntRange(0, 3).Draw(rt, "jsonlKind") // 0=none, 1=regular, 2=symlink, 3=dir
		jsonlAgeMin := rapid.IntRange(0, 40).Draw(rt, "jsonlAgeMin")
		useZeroNow := rapid.Bool().Draw(rt, "useZeroNow")

		metaPath := filepath.Join(dir, "agent-r1.meta.json")
		if err := os.WriteFile(metaPath, []byte(`{"agentType":"general-purpose","toolUseId":"tu_r1"}`), 0o600); err != nil {
			rt.Fatal(err)
		}
		metaTime := baseNow.Add(-time.Duration(metaAgeMin) * time.Minute)
		if err := os.Chtimes(metaPath, metaTime, metaTime); err != nil {
			rt.Fatal(err)
		}

		latest := metaTime
		jsonlPath := filepath.Join(dir, "agent-r1.jsonl")
		jsonlTime := baseNow.Add(-time.Duration(jsonlAgeMin) * time.Minute)
		switch jsonlKind {
		case 1:
			if err := os.WriteFile(jsonlPath, []byte("{}\n"), 0o600); err != nil {
				rt.Fatal(err)
			}
			if err := os.Chtimes(jsonlPath, jsonlTime, jsonlTime); err != nil {
				rt.Fatal(err)
			}
			if jsonlTime.After(latest) {
				latest = jsonlTime
			}
		case 2:
			target := filepath.Join(extDir, "target.jsonl")
			if err := os.WriteFile(target, []byte("{}\n"), 0o600); err != nil {
				rt.Fatal(err)
			}
			if err := os.Chtimes(target, jsonlTime, jsonlTime); err != nil {
				rt.Fatal(err)
			}
			if err := os.Symlink(target, jsonlPath); err != nil {
				return
			}
		case 3:
			if err := os.Mkdir(jsonlPath, 0o700); err != nil {
				rt.Fatal(err)
			}
			if err := os.Chtimes(jsonlPath, jsonlTime, jsonlTime); err != nil {
				rt.Fatal(err)
			}
		}

		checkNow := baseNow
		if useZeroNow {
			// Skip boundary minute 20 when comparing against wall-clock time.Now().
			if metaAgeMin == 20 || (jsonlKind == 1 && jsonlAgeMin == 20) {
				return
			}
			checkNow = time.Time{}
		}
		want := baseNow.Sub(latest) < subagentlife.SubagentStaleAfter
		got := subagentlife.HasRunningSubagentOnDisk(dir, checkNow, nil)
		if got != want {
			rt.Fatalf("got=%v want=%v (metaAgeMin=%d jsonlKind=%d jsonlAgeMin=%d useZeroNow=%v)", got, want, metaAgeMin, jsonlKind, jsonlAgeMin, useZeroNow)
		}
	})
}

func TestRapidTrackerReconciliationInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var tr subagentlife.Tracker
		var details []proto.BackgroundTask
		now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

		steps := rapid.IntRange(1, 25).Draw(rt, "steps")
		for step := range steps {
			now = now.Add(time.Second)
			id := fmt.Sprintf("t%d", rapid.IntRange(1, 4).Draw(rt, fmt.Sprintf("id_%d", step)))
			op := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("op_%d", step))
			var tasks []string
			switch op {
			case 0: // task_started background agent
				ev := []byte(fmt.Sprintf(`{"type":"system","subtype":"task_started","task_id":%q,"task_type":"local_agent","description":"desc-%s","is_backgrounded":true}`, id, id))
				var handled bool
				tasks, details, handled, _ = tr.ApplyStreamEvent("task_started", ev, details, now)
				if !handled {
					rt.Fatalf("step %d: background task_started not handled", step)
				}
			case 1: // task_notification terminal
				ev := []byte(fmt.Sprintf(`{"type":"system","subtype":"task_notification","task_id":%q,"status":"completed"}`, id))
				tOut, dOut, handled, _ := tr.ApplyStreamEvent("task_notification", ev, details, now)
				if handled {
					tasks, details = tOut, dOut
				} else {
					continue
				}
			case 2: // snapshot with subset
				n := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("snapn_%d", step))
				entries := make([]map[string]string, 0, n)
				for j := range n {
					sid := fmt.Sprintf("t%d", rapid.IntRange(1, 4).Draw(rt, fmt.Sprintf("sid_%d_%d", step, j)))
					entries = append(entries, map[string]string{"task_id": sid, "task_type": "local_bash", "description": "snap-" + sid})
				}
				raw, err := json.Marshal(entries)
				if err != nil {
					rt.Fatal(err)
				}
				tasks, details, err = tr.ApplySnapshot(raw, details, now)
				if err != nil {
					rt.Fatalf("step %d: ApplySnapshot error: %v", step, err)
				}
			case 3: // task_updated terminal
				ev := []byte(fmt.Sprintf(`{"type":"system","subtype":"task_updated","task_id":%q,"patch":{"status":"stopped"}}`, id))
				tOut, dOut, handled, _ := tr.ApplyStreamEvent("task_updated", ev, details, now)
				if handled {
					tasks, details = tOut, dOut
				} else {
					continue
				}
			case 4: // reset + empty snapshot must clear everything
				tr.Reset()
				var err error
				tasks, details, err = tr.ApplySnapshot(json.RawMessage(`[]`), nil, now)
				if err != nil || len(tasks) != 0 || len(details) != 0 {
					rt.Fatalf("step %d: after Reset+empty snapshot got (%v, %v, %v)", step, tasks, details, err)
				}
			}
			if len(tasks) != len(details) {
				rt.Fatalf("step %d: len(tasks)=%d != len(details)=%d", step, len(tasks), len(details))
			}
			seen := make(map[proto.BackgroundTaskID]bool, len(details))
			for i, d := range details {
				if tasks[i] != d.Description {
					rt.Fatalf("step %d: tasks[%d]=%q != details[%d].Description=%q", step, i, tasks[i], i, d.Description)
				}
				if d.ID != "" {
					if seen[d.ID] {
						rt.Fatalf("step %d: duplicate task ID %q in %+v", step, d.ID, details)
					}
					seen[d.ID] = true
				}
			}
		}
	})
}

func TestTrackerTaskUpdatedPreservesKindAndUpdatesTrackedDescriptions(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	t.Run("task_updated_without_task_type_preserves_agent_kind", func(t *testing.T) {
		var tr subagentlife.Tracker
		start := []byte(`{"type":"system","subtype":"task_started","task_id":"ag1","task_type":"local_agent","description":"initial","is_backgrounded":true}`)
		_, details, handled, _ := tr.ApplyStreamEvent("task_started", start, nil, t0)
		if !handled || len(details) != 1 || details[0].Kind != proto.BackgroundTaskKindAgent {
			t.Fatalf("after start: handled=%v details=%+v", handled, details)
		}

		// Patch repeating is_backgrounded without task_type must keep BackgroundTaskKindAgent.
		patch := []byte(`{"type":"system","subtype":"task_updated","task_id":"ag1","patch":{"is_backgrounded":true,"description":"step 2"}}`)
		tasks, details, handled, changed := tr.ApplyStreamEvent("task_updated", patch, details, t0.Add(time.Second))
		if !handled || !changed || !slices.Equal(tasks, []string{"step 2"}) || len(details) != 1 || details[0].Kind != proto.BackgroundTaskKindAgent {
			t.Fatalf("after patch: handled=%v changed=%v tasks=%v details=%+v", handled, changed, tasks, details)
		}
	})

	t.Run("description_patch_without_is_backgrounded_updates_stream_and_snapshot_tasks", func(t *testing.T) {
		var tr subagentlife.Tracker
		snap := json.RawMessage(`[{"task_id":"ag1","task_type":"local_agent","description":"worker v1"}]`)
		tasks, details, err := tr.ApplySnapshot(snap, nil, t0)
		if err != nil || !slices.Equal(tasks, []string{"worker v1"}) {
			t.Fatalf("snapshot: tasks=%v err=%v", tasks, err)
		}

		// Untracked task without is_backgrounded:true must still be ignored.
		untracked := []byte(`{"type":"system","subtype":"task_updated","task_id":"fg9","patch":{"description":"foreground step"}}`)
		if _, _, handled, _ := tr.ApplyStreamEvent("task_updated", untracked, details, t0.Add(time.Second)); handled {
			t.Fatal("untracked task_updated without is_backgrounded=true must not be tracked")
		}

		// Already-tracked snapshot task patched with a new description (and no is_backgrounded/task_type).
		patch := []byte(`{"type":"system","subtype":"task_updated","task_id":"ag1","patch":{"description":"worker v2"}}`)
		tasks, details, handled, changed := tr.ApplyStreamEvent("task_updated", patch, details, t0.Add(2*time.Second))
		if !handled || !changed || !slices.Equal(tasks, []string{"worker v2"}) || len(details) != 1 || details[0].Kind != proto.BackgroundTaskKindAgent {
			t.Fatalf("snapshot-backed patch: handled=%v changed=%v tasks=%v details=%+v", handled, changed, tasks, details)
		}
	})

	t.Run("apply_snapshot_preserves_stream_started_at_when_prev_empty", func(t *testing.T) {
		var tr subagentlife.Tracker
		start := []byte(`{"type":"system","subtype":"task_started","task_id":"ag1","task_type":"local_agent","description":"worker","is_backgrounded":true}`)
		_, _, handled, _ := tr.ApplyStreamEvent("task_started", start, nil, t0)
		if !handled {
			t.Fatal("expected task_started handled")
		}
		_, details, err := tr.ApplySnapshot(json.RawMessage(`[{"task_id":"ag1","task_type":"local_agent","description":"worker"}]`), nil, t0.Add(5*time.Minute))
		if err != nil || len(details) != 1 || !details[0].StartedAt.Equal(t0) {
			t.Fatalf("snapshot StartedAt = %+v (err=%v), want %v", details, err, t0)
		}
	})
}

func TestRapidTrackerTaskUpdatedPreservesKindAndReflectsPatch(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var tr subagentlife.Tracker
		t0 := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

		taskType := rapid.SampledFrom([]string{"local_agent", "workflow", "monitor", "local_bash"}).Draw(rt, "taskType")
		wantKind := subagentlife.TaskKind(taskType)
		fromSnapshot := rapid.Bool().Draw(rt, "fromSnapshot")
		repeatBg := rapid.Bool().Draw(rt, "repeatBg")
		newDesc := rapid.StringMatching(`[a-z0-9][a-z0-9 ]{0,18}[a-z0-9]`).Draw(rt, "newDesc")

		var details []proto.BackgroundTask
		if fromSnapshot {
			raw, _ := json.Marshal([]map[string]string{{"task_id": "t1", "task_type": taskType, "description": "initial"}})
			var err error
			_, details, err = tr.ApplySnapshot(raw, nil, t0)
			if err != nil {
				rt.Fatal(err)
			}
		} else {
			ev, _ := json.Marshal(map[string]any{
				"type": "system", "subtype": "task_started", "task_id": "t1",
				"task_type": taskType, "description": "initial", "is_backgrounded": true,
			})
			_, details, _, _ = tr.ApplyStreamEvent("task_started", ev, nil, t0)
		}

		patchObj := map[string]any{"description": newDesc}
		if repeatBg {
			patchObj["is_backgrounded"] = true
		}
		updEv, _ := json.Marshal(map[string]any{
			"type": "system", "subtype": "task_updated", "task_id": "t1", "patch": patchObj,
		})
		tasks, details, handled, _ := tr.ApplyStreamEvent("task_updated", updEv, details, t0.Add(time.Second))
		if !handled || len(details) != 1 || len(tasks) != 1 {
			rt.Fatalf("expected tracked patch handled: handled=%v tasks=%v details=%+v", handled, tasks, details)
		}
		if details[0].Kind != wantKind {
			rt.Fatalf("kind clobbered: got=%q want=%q", details[0].Kind, wantKind)
		}
		if details[0].Description != newDesc || tasks[0] != newDesc {
			rt.Fatalf("description not applied: tasks=%v details=%+v want=%q", tasks, details, newDesc)
		}
		if !details[0].StartedAt.Equal(t0) {
			rt.Fatalf("StartedAt changed: got=%v want=%v", details[0].StartedAt, t0)
		}
	})
}
