package livesnapshot

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"pgregory.net/rapid"
)

func missedTestTask() schedule.Task {
	return schedule.Task{ID: "routine_example", Title: "Example review", Repeat: schedule.RepeatDaily, Time: "09:00",
		Enabled: true, ArmedAt: time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC)}
}

func assertMissedCount(t *testing.T, task schedule.Task, runs []schedule.ScheduleRun, now time.Time, sending map[string]bool, want int) []schedule.RadarFailure {
	t.Helper()
	got := missedRoutineFailures([]schedule.Task{task}, runs, sending, now, func(task schedule.Task) string { return task.SessionID })
	if len(got) != want {
		t.Fatalf("missed failures=%+v, want %d rows", got, want)
	}
	return got
}

func TestMissedRoutineGraceNormalRunAndDisabled(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	assertMissedCount(t, task, nil, now, nil, 1)

	normal := schedule.ScheduleRun{ID: "run_ok", RefID: task.ID, At: time.Date(2030, 1, 10, 9, 5, 0, 0, time.UTC),
		Status: schedule.RunOK, Phase: "succeeded"}
	assertMissedCount(t, task, []schedule.ScheduleRun{normal}, now, nil, 0)

	early := time.Date(2030, 1, 10, 9, 20, 0, 0, time.UTC)
	yesterdayOK := normal
	yesterdayOK.At = time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC)
	assertMissedCount(t, task, []schedule.ScheduleRun{yesterdayOK}, early, nil, 0)

	disabled := task
	disabled.Enabled = false
	assertMissedCount(t, disabled, nil, now, nil, 0)
}

func TestMissedRoutineSuppressions(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	yesterdayOK := schedule.ScheduleRun{ID: "run_ok", RefID: task.ID,
		At: time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC), Status: schedule.RunOK}
	due := time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC)

	skip := task
	skip.SkipNextAt = due
	assertMissedCount(t, skip, []schedule.ScheduleRun{yesterdayOK}, now, nil, 0)
	assertMissedCount(t, task, []schedule.ScheduleRun{yesterdayOK}, now, map[string]bool{task.ID: true}, 0)

	active := schedule.ScheduleRun{ID: "run_active", RefID: task.ID, At: due.Add(time.Minute), Phase: "running"}
	assertMissedCount(t, task, []schedule.ScheduleRun{active}, now, nil, 0)

	conditionSkip := schedule.ScheduleRun{ID: "run_condition", RefID: task.ID, At: due.Add(time.Minute),
		Status: schedule.RunSkipped, ConditionSkipped: true}
	assertMissedCount(t, task, []schedule.ScheduleRun{conditionSkip}, now, nil, 0)

	opted := task
	opted.CatchUpMinutes = 120
	ten := time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC)
	assertMissedCount(t, opted, []schedule.ScheduleRun{yesterdayOK}, ten, nil, 0)
}

func TestMissedRoutineExplicitAckAndFutureOccurrence(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	task.RadarMissedAck = &schedule.RadarAck{At: now, By: "conv_supervisor",
		AlertAt: time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC)}
	assertMissedCount(t, task, nil, now, nil, 0)

	task.RadarMissedAck.At = time.Date(2030, 1, 9, 12, 0, 0, 0, time.UTC)
	task.RadarMissedAck.AlertAt = time.Date(2030, 1, 9, 9, 0, 0, 0, time.UTC)
	yesterdayOK := schedule.ScheduleRun{ID: "run_ok", RefID: task.ID,
		At: time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC), Status: schedule.RunOK}
	got := assertMissedCount(t, task, []schedule.ScheduleRun{yesterdayOK}, now, nil, 1)
	if got[0].Kind != schedule.RadarAlertMissed || got[0].Reason != "not_triggered" {
		t.Fatalf("alert=%+v", got[0])
	}
}

func TestMissedRoutineRecordedMissCooldownAndAggregation(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	task.Repeat = schedule.RepeatCron
	task.Cron = "0 * * * *"

	recent := schedule.ScheduleRun{ID: "run_missed_recent", RefID: task.ID,
		At: time.Date(2030, 1, 10, 10, 45, 0, 0, time.UTC), Due: time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC),
		Status: schedule.RunSkipped}
	recentRow := assertMissedCount(t, task, []schedule.ScheduleRun{recent}, now, nil, 1)
	if !recentRow[0].At.Equal(recent.Due) {
		t.Fatalf("cooldown replaced the recorded miss with a newer occurrence: %+v", recentRow[0])
	}

	older := recent
	older.At = time.Date(2030, 1, 10, 5, 0, 0, 0, time.UTC)
	older.Due = older.At
	got := assertMissedCount(t, task, []schedule.ScheduleRun{older}, now, nil, 1)
	if !got[0].At.Equal(time.Date(2030, 1, 10, 6, 0, 0, 0, time.UTC)) {
		t.Fatalf("after cooldown alert at %s, want the next untriggered occurrence", got[0].At)
	}

	latest := recent
	latest.ID = "run_missed_latest"
	latest.At = time.Date(2030, 1, 10, 11, 50, 0, 0, time.UTC)
	latest.Due = time.Date(2030, 1, 10, 11, 0, 0, 0, time.UTC)
	got = assertMissedCount(t, task, []schedule.ScheduleRun{recent, latest}, now, nil, 1)
	if got[0].Count != 2 {
		t.Fatalf("burst count=%d, want 2 aggregated occurrences", got[0].Count)
	}
}

func TestMissedRoutineInvalidStoredCronAlerts(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	task.Repeat = schedule.RepeatCron
	task.Cron = "not-a-cron-expression"
	got := assertMissedCount(t, task, nil, now, nil, 1)
	if got[0].Reason != "invalid_cron" {
		t.Fatalf("invalid cron alert=%+v", got[0])
	}
	task.Enabled = false
	assertMissedCount(t, task, nil, now, nil, 0)
}

func TestMissedRoutineUnrecordedRestartStart(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	task.StatusRun = time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC)
	task.LastRun = time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC)
	got := assertMissedCount(t, task, nil, now, nil, 1)
	if got[0].Reason != "unrecorded_start" || !got[0].At.Equal(task.LastRun) {
		t.Fatalf("lost restart start alert=%+v", got[0])
	}
	assertMissedCount(t, task, nil, now, map[string]bool{task.ID: true}, 0)

	recorded := schedule.ScheduleRun{ID: "run_recorded", RefID: task.ID, At: task.LastRun, Status: schedule.RunFailed}
	assertMissedCount(t, task, []schedule.ScheduleRun{recorded}, now, nil, 0)

	task.StatusRun = time.Time{}
	got = assertMissedCount(t, task, nil, now, nil, 1)
	if got[0].Reason != "unrecorded_start" || !got[0].At.Equal(task.LastRun) {
		t.Fatalf("zero StatusRun first-start loss was not detected: %+v", got[0])
	}
}

func TestMissedRoutineAcknowledgedRecordedSkipDoesNotResurrect(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	run := schedule.ScheduleRun{ID: "run_late_skip", RefID: task.ID, Status: schedule.RunSkipped,
		Due: time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC), At: time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC)}
	task.RadarMissedAck = &schedule.RadarAck{At: time.Date(2030, 1, 10, 9, 30, 0, 0, time.UTC), AlertAt: run.Due}
	assertMissedCount(t, task, []schedule.ScheduleRun{run}, now, nil, 0)
}

func TestMissedRoutineRecoveryEndsCooldownForNewMiss(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	task.Repeat = schedule.RepeatCron
	task.Cron = "0 * * * *"
	missed := schedule.ScheduleRun{ID: "run_missed", RefID: task.ID, Status: schedule.RunSkipped,
		Due: time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC), At: time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC)}
	recovered := schedule.ScheduleRun{ID: "run_ok", RefID: task.ID, Status: schedule.RunOK,
		At: time.Date(2030, 1, 10, 10, 45, 0, 0, time.UTC), Phase: "succeeded"}
	got := assertMissedCount(t, task, []schedule.ScheduleRun{missed, recovered}, now, nil, 1)
	if !got[0].At.Equal(time.Date(2030, 1, 10, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("new miss after recovery alert at %s", got[0].At)
	}
}

func TestMissedRoutineBackoffExpiryDoesNotReplayOldOccurrence(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	for _, field := range []string{"failure", "empty"} {
		t.Run(field, func(t *testing.T) {
			task := missedTestTask()
			task.LastRun = time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC)
			until := time.Date(2030, 1, 10, 11, 30, 0, 0, time.UTC)
			if field == "failure" {
				task.FailureBackoffUntil = until
			} else {
				task.EmptyAnswerUntil = until
			}
			assertMissedCount(t, task, nil, now, nil, 0)
		})
	}
}

func TestMissedRoutineBusySkipIsNotMissed(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := missedTestTask()
	run := schedule.ScheduleRun{ID: "run_busy", RefID: task.ID, Status: schedule.RunSkipped, BusySkipped: true,
		Due: time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC), At: time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC)}
	assertMissedCount(t, task, []schedule.ScheduleRun{run}, now, nil, 0)
}

type staticScheduleReader struct {
	tasks []schedule.Task
	runs  []schedule.ScheduleRun
}

func (r staticScheduleReader) PeekSchedule(context.Context) ([]schedule.Task, []schedule.ScheduleRun, map[string]bool, error) {
	return r.tasks, r.runs, nil, nil
}

func TestScheduleHealthTerminalTodoClearsFailure(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	task := schedule.Task{ID: "routine_linked", TodoID: "todo_example", Title: "Linked work", Enabled: true}
	failed := schedule.ScheduleRun{ID: "run_failed", RefID: task.ID, TodoID: task.TodoID, At: now.Add(-time.Hour),
		Status: schedule.RunFailed, Error: "502"}
	src := staticScheduleReader{tasks: []schedule.Task{task}, runs: []schedule.ScheduleRun{failed}}
	for _, done := range []bool{false, true} {
		got := ScheduleHealth(context.Background(), src, now, "", func(context.Context, schedule.Task) (string, bool) { return "main", true }, func(string) TodoFacts {
			return TodoFacts{ID: "todo_example", Done: done}
		}, nil)
		if done && len(got) != 0 {
			t.Fatalf("terminal to-do did not clear radar rows: %+v", got)
		}
		if !done && len(got) != 1 {
			t.Fatalf("open to-do should keep the failure visible: %+v", got)
		}
	}
}

func TestMissedRoutineRespectsCalendarCursorAndManualRuns(t *testing.T) {
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
	due := time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC)
	manualAt := time.Date(2030, 1, 10, 9, 5, 0, 0, time.UTC)
	manualRun := schedule.ScheduleRun{
		ID:     "run_manual",
		RefID:  "routine_example",
		At:     manualAt,
		Status: schedule.RunOK,
		Phase:  "succeeded",
		Manual: true,
	}

	t.Run("manual run with prior CalendarCursor does not hide missed scheduled slot", func(t *testing.T) {
		prev := time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC)
		task := missedTestTask()
		task.LastRun = manualAt
		task.StatusRun = manualAt
		task.CalendarCursor = &prev

		got := assertMissedCount(t, task, []schedule.ScheduleRun{manualRun}, now, nil, 1)
		if got[0].Reason != "not_triggered" || !got[0].At.Equal(due) {
			t.Fatalf("alert = %+v, want not_triggered at %v", got[0], due)
		}
	})

	t.Run("manual run with zero CalendarCursor on newly armed routine preserves first slot", func(t *testing.T) {
		zero := time.Time{}
		task := missedTestTask()
		task.ArmedAt = time.Date(2030, 1, 10, 8, 0, 0, 0, time.UTC)
		task.LastRun = manualAt
		task.StatusRun = manualAt
		task.CalendarCursor = &zero

		got := assertMissedCount(t, task, []schedule.ScheduleRun{manualRun}, now, nil, 1)
		if got[0].Reason != "not_triggered" || !got[0].At.Equal(due) {
			t.Fatalf("alert = %+v, want not_triggered at %v", got[0], due)
		}
	})

	t.Run("unrecorded manual start does not trigger false unrecorded_start alert", func(t *testing.T) {
		prev := time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC)
		task := missedTestTask()
		task.LastRun = manualAt
		task.StatusRun = prev
		task.CalendarCursor = &prev

		// Within grace (09:20): neither unrecorded_start nor not_triggered should fire.
		assertMissedCount(t, task, nil, time.Date(2030, 1, 10, 9, 20, 0, 0, time.UTC), nil, 0)
		// Past grace (12:00): reports not_triggered for the missed 09:00 slot.
		got := assertMissedCount(t, task, nil, now, nil, 1)
		if got[0].Reason != "not_triggered" || !got[0].At.Equal(due) {
			t.Fatalf("alert = %+v, want not_triggered at %v", got[0], due)
		}
	})

	t.Run("unrecorded automatic start followed by manual run still detects unrecorded_start", func(t *testing.T) {
		prev := time.Date(2030, 1, 9, 9, 5, 0, 0, time.UTC)
		lostAuto := due
		task := missedTestTask()
		task.StatusRun = prev
		task.LastRun = manualAt
		task.CalendarCursor = &lostAuto

		got := assertMissedCount(t, task, []schedule.ScheduleRun{manualRun}, now, nil, 1)
		if got[0].Reason != "unrecorded_start" || !got[0].At.Equal(due) {
			t.Fatalf("alert = %+v, want unrecorded_start at %v", got[0], due)
		}
	})

	t.Run("manual briefing refresh still satisfies scheduled briefing slot", func(t *testing.T) {
		task := missedTestTask()
		task.Facts = true
		task.LastRun = manualAt
		task.StatusRun = manualAt
		task.CalendarCursor = nil // startManual leaves CalendarCursor nil for briefings

		assertMissedCount(t, task, []schedule.ScheduleRun{manualRun}, now, nil, 0)
	})
}

func TestRapidMissedRoutineManualRunsNeverHideDueSlot(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		hour := rapid.IntRange(0, 20).Draw(t, "hour")
		minute := rapid.IntRange(0, 59).Draw(t, "minute")
		due := time.Date(2030, 1, 10, hour, minute, 0, 0, time.UTC)
		manualDelay := rapid.IntRange(1, 120).Draw(t, "manualDelayMin")
		nowDelay := rapid.IntRange(46, 180).Draw(t, "nowDelayMin")
		manualAt := due.Add(time.Duration(manualDelay) * time.Minute)
		now := due.Add(time.Duration(nowDelay) * time.Minute)
		if manualAt.After(now) {
			manualAt = now.Add(-time.Minute)
		}

		prior := due.Add(-24 * time.Hour)
		useZeroCursor := rapid.Bool().Draw(t, "zeroCursor")
		task := schedule.Task{
			ID:        "rapid_routine",
			Title:     "Daily check",
			Repeat:    schedule.RepeatDaily,
			Time:      fmt.Sprintf("%02d:%02d", hour, minute),
			Enabled:   true,
			ArmedAt:   due.Add(-2 * time.Hour),
			LastRun:   manualAt,
			StatusRun: manualAt,
		}
		if useZeroCursor {
			z := time.Time{}
			task.CalendarCursor = &z
		} else {
			task.CalendarCursor = &prior
		}

		runs := []schedule.ScheduleRun{
			{ID: "run_manual", RefID: task.ID, At: manualAt, Status: schedule.RunOK, Phase: "succeeded", Manual: true},
		}
		got := missedRoutineFailures([]schedule.Task{task}, runs, nil, now, func(schedule.Task) string { return "main" })
		if len(got) != 1 || got[0].Reason != "not_triggered" || !got[0].At.Equal(due) {
			t.Fatalf("manual run hid missed slot %v (now=%v, manualAt=%v, zeroCursor=%v): got %+v", due, now, manualAt, useZeroCursor, got)
		}
	})
}

func TestMissedRoutineSkipNextAdvancesOnlySkippedOccurrence(t *testing.T) {
	t.Run("subsequent unskipped occurrence past grace alerts", func(t *testing.T) {
		task := missedTestTask()
		task.Repeat = schedule.RepeatCron
		task.Cron = "0 * * * *"
		task.SkipNextAt = time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC)
		lastOK := schedule.ScheduleRun{
			ID:     "run_0805",
			RefID:  task.ID,
			At:     time.Date(2030, 1, 10, 8, 5, 0, 0, time.UTC),
			Status: schedule.RunOK,
			Phase:  "succeeded",
		}

		// At 09:50, 09:00 was skipped and 10:00 is still in the future: no alert.
		assertMissedCount(t, task, []schedule.ScheduleRun{lastOK}, time.Date(2030, 1, 10, 9, 50, 0, 0, time.UTC), nil, 0)

		// At 11:00, 10:00 was NOT skipped and is past grace: must alert at 10:00 even if SkipNextAt was not yet consumed.
		got := assertMissedCount(t, task, []schedule.ScheduleRun{lastOK}, time.Date(2030, 1, 10, 11, 0, 0, 0, time.UTC), nil, 1)
		wantAt := time.Date(2030, 1, 10, 10, 0, 0, 0, time.UTC)
		if got[0].Reason != "not_triggered" || !got[0].At.Equal(wantAt) {
			t.Fatalf("alert = %+v, want not_triggered at %v", got[0], wantAt)
		}
	})

	t.Run("unacknowledged recorded miss stays visible across skipped next slot", func(t *testing.T) {
		task := missedTestTask()
		task.Repeat = schedule.RepeatCron
		task.Cron = "0 * * * *"
		task.SkipNextAt = time.Date(2030, 1, 10, 9, 0, 0, 0, time.UTC)
		recordedMiss := schedule.ScheduleRun{
			ID:     "run_missed_0800",
			RefID:  task.ID,
			Due:    time.Date(2030, 1, 10, 8, 0, 0, 0, time.UTC),
			At:     time.Date(2030, 1, 10, 8, 40, 0, 0, time.UTC),
			Status: schedule.RunSkipped,
		}

		// At 09:50, 09:00 is skipped and 10:00 is not due yet, but the unacknowledged 08:00 outage must stay surfaced.
		got := assertMissedCount(t, task, []schedule.ScheduleRun{recordedMiss}, time.Date(2030, 1, 10, 9, 50, 0, 0, time.UTC), nil, 1)
		if !got[0].At.Equal(recordedMiss.Due) {
			t.Fatalf("alert = %+v, want recorded miss at %v", got[0], recordedMiss.Due)
		}
	})
}
