package askround

import (
	"context"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/livesnapshot"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"strings"
	"testing"
	"time"
)

type routineHost struct{ schedule.Host }

func (routineHost) Store() platform.Store          { return nil }
func (routineHost) Lang(context.Context) i18n.Lang { return i18n.En }

func TestCheckHandoff(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	task := schedule.Task{ID: "rt_patrol", Enabled: true, Repeat: schedule.RepeatInterval, RunMachineID: "m", RunSessionID: "next", CreatedAt: now.Add(-10 * 24 * time.Hour)}
	sc := schedule.New(routineHost{})
	sc.LoadSchedule(ctx).Tasks = []schedule.Task{task}
	sc.NoteRound("m", "next", task.ID, "", now)
	spaces := map[[2]string]string{{"m", "next"}: "", {"m", "old"}: ""}
	checks := NewRoutineChecks(sc, func(machine, session, id string) time.Time {
		if id == task.ID && machine == "m" {
			if session == "next" {
				return now
			}
			if session == "old" {
				return now.Add(-8 * 24 * time.Hour)
			}
		}
		return time.Time{}
	}, func(context.Context, [][2]string) (map[[2]string]string, error) { return spaces, nil })
	var lines []prompts.SnapshotAsked
	for i := range 11 {
		lines = append(lines, prompts.SnapshotAsked{Asker: "old", AskerMachine: "m", TodoID: fmt.Sprintf("todo_ask_%d", i), NeedsRecheck: true, At: now.Add(-5 * 24 * time.Hour)})
	}
	lines = append(lines, prompts.SnapshotAsked{Asker: "old", AskerMachine: "m", TodoID: "recent", At: now.Add(-time.Hour)}, prompts.SnapshotAsked{Asker: "other", AskerMachine: "m", TodoID: "unrelated", NeedsRecheck: true, At: now.Add(-5 * 24 * time.Hour)})

	var rot livesnapshot.AskRotation
	seen := map[string]bool{}
	for range 3 {
		snap := prompts.Snapshot{Asked: lines, Now: now}
		rot.SelectForRound(&snap, "m", "next", 8, false, checks.Select(ctx, "m", "next", lines))
		if len(snap.AskChecks()) != 0 || len(snap.RoutineChecks()) != 4 {
			t.Fatalf("wrong scope: %v %v", snap.AskChecks(), snap.RoutineChecks())
		}
		for _, id := range snap.RoutineChecks() {
			seen[id] = true
		}
		for _, body := range []string{prompts.RenderSnapshot(snap), prompts.RenderSnapshotDirect(snap, "en")} {
			if !strings.Contains(body, "Source checks for this routine") || strings.Contains(body, "Recheck your questions this turn") {
				t.Fatal("missing check-only instructions")
			}
		}
	}
	if len(seen) != 11 || seen["recent"] || seen["unrelated"] {
		t.Fatalf("unexpected handoff: %v", seen)
	}
	own := prompts.SnapshotAsked{Asker: "next", AskerMachine: "m", TodoID: "todo_ask_mine", NeedsRecheck: true, At: now}
	batch := func(hidden map[string]bool) prompts.Snapshot {
		return checks.batch(ctx, "m", "next", []prompts.SnapshotAsked{own, lines[0]}, hidden, &rot)
	}
	if snap := batch(nil); len(snap.AskChecks()) != 1 || len(snap.RoutineChecks()) != 1 {
		t.Fatal("same task should check own and inherited asks")
	}
	if snap := batch(map[string]bool{"old": true}); len(snap.AskChecks()) != 1 || len(snap.RoutineChecks()) != 0 {
		t.Fatal("hidden predecessor entered the batch")
	}
	for _, ref := range [][2]string{{"m", "next"}, {"m", "old"}} {
		spaces[ref] = "private"
		if ref[1] == "next" && batch(nil).RenderQuestionChecks("") != "" {
			t.Fatal("no questions should be offered across a space boundary")
		}
		if got := checks.Select(ctx, "m", "next", lines); len(got) != 0 {
			t.Fatal("cross-space check")
		}
		delete(spaces, ref)
		if got := checks.Select(ctx, "m", "next", lines); len(got) != 0 {
			t.Fatal("missing space proof")
		}
		spaces[ref] = ""
	}
	checks.started = func(string, string, string) time.Time { return time.Time{} }
	if snap := batch(nil); len(snap.AskChecks()) != 1 || len(snap.RoutineChecks()) != 0 {
		t.Fatal("lost the asker's own check or granted a predecessor without a task origin")
	}
	sc.EndRound("m", "next", task.ID)
	if len(checks.Select(ctx, "m", "next", lines)) != 0 {
		t.Fatal("ordinary turn took over")
	}
}
