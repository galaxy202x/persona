package agy_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

const (
	stoppedTestID  = "11111111-2222-4333-8444-555555555555"
	stoppedTestRow = "agy-w1-p1"
)

// What the conversation does in the minute after the close is the close's own; after it, work, a change or a live
// pane says it runs again, and its mark goes. A pane the close did not take away is one after that minute.
func TestAgyStopMarkGoesWhenItRunsAgain(t *testing.T) {
	const conv = "agy-" + stoppedTestID
	for _, c := range []struct {
		name    string
		ago     time.Duration
		status  string
		changed bool
		live    map[string]string
		stopped bool
	}{
		{"done after the close", 0, proto.StatusDone, false, nil, true},
		{"working in the close's minute", 0, proto.StatusWorking, false, nil, true},
		{"changed in the close's minute", 0, proto.StatusDone, true, nil, true},
		{"its pane still there in that minute", 0, proto.StatusDone, false, map[string]string{stoppedTestRow: conv}, true},
		{"working after it", 2 * time.Minute, proto.StatusWorking, false, nil, false},
		{"waiting on the user after it", 2 * time.Minute, proto.StatusBlocked, false, nil, false},
		{"changed after it", 2 * time.Minute, proto.StatusDone, true, nil, false},
		{"its pane still there after it", 2 * time.Minute, proto.StatusDone, false, map[string]string{stoppedTestRow: conv}, false},
		{"another pane shows it", 0, proto.StatusDone, false, map[string]string{"agy-w1-p2": conv}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			now := time.Now()
			closed := now.Add(-c.ago)
			marks := map[string]agy.StopMark{stoppedTestID: agy.NewStopMark(stoppedTestRow, closed)}
			row := proto.Session{SessionID: conv, Agent: "agy", Status: c.status, UpdatedAt: closed.Add(-time.Hour)}
			if c.changed {
				row.UpdatedAt = now
			}
			list := []proto.Session{row}
			agy.ApplyStopMarks(marks, list, c.live, now)
			stopped := list[0].Status == proto.StatusOffline && list[0].Capabilities != nil && list[0].Capabilities.StopCause == proto.StopUser
			if _, kept := marks[stoppedTestID]; stopped != c.stopped || kept != c.stopped {
				t.Fatalf("stopped %v (row %+v), mark kept %v; want %v", stopped, list[0], kept, c.stopped)
			}
		})
	}
}

func TestNoteStopMarkEvictsOldestBeyondCap(t *testing.T) {
	var marks map[string]agy.StopMark
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	for i := range agy.StopMarksMax + 5 {
		conv := fmt.Sprintf("conv-%04d", i)
		agy.NoteStopMark(&marks, conv, "agy-w1-p1", base.Add(time.Duration(i)*time.Second))
	}
	if len(marks) != agy.StopMarksMax {
		t.Fatalf("len(marks) = %d, want %d", len(marks), agy.StopMarksMax)
	}
	if _, ok := marks["conv-0000"]; ok {
		t.Fatal("oldest stop mark was not evicted")
	}
	if _, ok := marks[fmt.Sprintf("conv-%04d", agy.StopMarksMax+4)]; !ok {
		t.Fatal("newest stop mark was lost")
	}
}

func TestClearStopMarkTimestampOrdering(t *testing.T) {
	t0 := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	marks := map[string]agy.StopMark{stoppedTestID: agy.NewStopMark(stoppedTestRow, t0)}
	if agy.ClearStopMark(marks, "agy-"+stoppedTestID, t0.Add(-time.Second)) {
		t.Fatal("earlier send cleared newer stop mark")
	}
	if _, ok := marks[stoppedTestID]; !ok {
		t.Fatal("stop mark missing after refused clear")
	}
	if !agy.ClearStopMark(marks, "agy-"+stoppedTestID, t0) {
		t.Fatal("equal-or-later send did not clear stop mark")
	}
	if _, ok := marks[stoppedTestID]; ok {
		t.Fatal("stop mark remained after clear")
	}
}

func TestManagedProfileStopMarksApplyAndClear(t *testing.T) {
	now := time.Now()
	marks := map[string]agy.StopMark{stoppedTestID: agy.NewStopMark(stoppedTestRow, now)}
	list := []proto.Session{
		{SessionID: "agy-work-" + stoppedTestID, Agent: "agy", SourceInstanceID: "agy-work", Status: proto.StatusWorking, UpdatedAt: now.Add(-time.Hour)},
		{SessionID: "agywrap-" + stoppedTestID, Agent: "agy", SourceInstanceID: "agy-wrap", Status: proto.StatusWorking, UpdatedAt: now.Add(-time.Hour)},
		{SessionID: "agy-remote-" + stoppedTestID, Agent: "agy", SourceInstanceID: "agy-remote", Status: proto.StatusWorking, UpdatedAt: now.Add(-time.Hour)},
		{SessionID: "claude-" + stoppedTestID, Agent: "claude", SourceInstanceID: "claude", Status: proto.StatusWorking, UpdatedAt: now.Add(-time.Hour)},
		{SessionID: "desktop-agy-" + stoppedTestID, Agent: "", Status: proto.StatusWorking, UpdatedAt: now.Add(-time.Hour)},
		{SessionID: "desktop-agy-" + stoppedTestID, Agent: "agy", SourceInstanceID: "desktop-agy", Status: proto.StatusWorking, UpdatedAt: now.Add(-time.Hour)},
	}
	agy.ApplyStopMarks(marks, list, map[string]string{"other-pane": "desktop-agy-" + stoppedTestID}, now)
	if list[0].Status != proto.StatusOffline || list[0].Capabilities == nil || list[0].Capabilities.StopCause != proto.StopUser {
		t.Fatalf("managed profile row not marked stopped: %+v", list[0])
	}
	if list[1].Status != proto.StatusOffline || list[1].Capabilities == nil || list[1].Capabilities.StopCause != proto.StopUser {
		t.Fatalf("custom-prefix profile row not marked stopped: %+v", list[1])
	}
	if list[2].Status != proto.StatusWorking {
		t.Fatalf("remote agy row unexpectedly marked stopped: %+v", list[2])
	}
	if list[3].Status != proto.StatusWorking {
		t.Fatalf("non-agy row unexpectedly marked stopped: %+v", list[3])
	}
	if list[4].Status != proto.StatusWorking {
		t.Fatalf("desktop-agy row without agent unexpectedly marked stopped: %+v", list[4])
	}
	if list[5].Status != proto.StatusWorking {
		t.Fatalf("desktop-agy row with desktop runtime unexpectedly marked stopped: %+v", list[5])
	}
	if agy.ClearStopMark(marks, "agy-remote-"+stoppedTestID, now) {
		t.Fatal("remote agy id unexpectedly cleared stop mark")
	}
	if !agy.ClearStopMark(marks, "agywrap_"+stoppedTestID, now) {
		t.Fatal("custom-prefix profile id failed to clear stop mark")
	}
	if _, ok := marks[stoppedTestID]; ok {
		t.Fatal("stop mark remained after custom-prefix clear")
	}
	marks[stoppedTestID] = agy.NewStopMark(stoppedTestRow, now)
	if !agy.ClearStopMark(marks, "desktop-agy-"+stoppedTestID, now) {
		t.Fatal("desktop-agy id failed to clear stop mark")
	}
	if _, ok := marks[stoppedTestID]; ok {
		t.Fatal("stop mark remained after desktop-agy clear")
	}
}

func TestAgyStopMarkBackwardClockStepExpires(t *testing.T) {
	// NoteStopMark must tolerate a nil map pointer.
	agy.NoteStopMark(nil, stoppedTestID, stoppedTestRow, time.Now())

	const conv = "agy-" + stoppedTestID
	closed := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	backwardNow := closed.Add(-5 * time.Minute)

	// Working row after a backward wall-clock jump must expire the stop mark instead of staying forced offline.
	marks1 := map[string]agy.StopMark{stoppedTestID: agy.NewStopMark(stoppedTestRow, closed)}
	list1 := []proto.Session{{SessionID: conv, Agent: "agy", Status: proto.StatusWorking, UpdatedAt: closed.Add(-time.Hour)}}
	agy.ApplyStopMarks(marks1, list1, nil, backwardNow)
	if list1[0].Status != proto.StatusWorking {
		t.Fatalf("working row after backward clock step forced to %q, want %q", list1[0].Status, proto.StatusWorking)
	}
	if _, kept := marks1[stoppedTestID]; kept {
		t.Fatal("stop mark kept on working row after backward clock step")
	}

	// Same pane still live after a backward wall-clock jump must expire the stop mark.
	marks2 := map[string]agy.StopMark{stoppedTestID: agy.NewStopMark(stoppedTestRow, closed)}
	list2 := []proto.Session{{SessionID: conv, Agent: "agy", Status: proto.StatusDone, UpdatedAt: closed.Add(-time.Hour)}}
	agy.ApplyStopMarks(marks2, list2, map[string]string{stoppedTestRow: conv}, backwardNow)
	if list2[0].Status != proto.StatusDone {
		t.Fatalf("live-pane row after backward clock step forced to %q, want %q", list2[0].Status, proto.StatusDone)
	}
	if _, kept := marks2[stoppedTestID]; kept {
		t.Fatal("stop mark kept on live pane after backward clock step")
	}
}

func TestRapidApplyStopMarksGraceOracle(t *testing.T) {
	t.Setenv("RAPID_CHECKS", "80")
	const conv = "agy-" + stoppedTestID
	closed := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		var delta time.Duration
		switch rapid.IntRange(0, 4).Draw(rt, "deltaMode") {
		case 0:
			delta = -time.Nanosecond
		case 1:
			delta = 0
		case 2:
			delta = agy.StopGrace
		case 3:
			delta = agy.StopGrace + time.Nanosecond
		default:
			delta = time.Duration(rapid.Int64Range(-3*int64(agy.StopGrace), 3*int64(agy.StopGrace)).Draw(rt, "delta"))
		}
		now := closed.Add(delta)
		status := rapid.SampledFrom([]string{proto.StatusDone, proto.StatusIdle, proto.StatusWorking, proto.StatusBlocked}).Draw(rt, "status")
		updatedPastGrace := rapid.Bool().Draw(rt, "updatedPastGrace")
		liveMode := rapid.SampledFrom([]string{"none", "same-pane", "other-pane"}).Draw(rt, "liveMode")

		var live map[string]string
		switch liveMode {
		case "same-pane":
			live = map[string]string{stoppedTestRow: conv}
		case "other-pane":
			live = map[string]string{"agy-w1-p2": conv}
		}
		updatedAt := closed.Add(-time.Hour)
		if updatedPastGrace {
			updatedAt = closed.Add(agy.StopGrace + time.Second)
		}
		marks := map[string]agy.StopMark{stoppedTestID: agy.NewStopMark(stoppedTestRow, closed)}
		list := []proto.Session{{SessionID: conv, Agent: "agy", Status: status, UpdatedAt: updatedAt}}
		agy.ApplyStopMarks(marks, list, live, now)

		expired := delta < 0 || delta > agy.StopGrace
		busy := status == proto.StatusWorking || status == proto.StatusBlocked
		wantCleared := liveMode == "other-pane" ||
			(liveMode == "same-pane" && expired) ||
			(busy && expired) ||
			updatedPastGrace
		gotStopped := list[0].Status == proto.StatusOffline && list[0].Capabilities != nil && list[0].Capabilities.StopCause == proto.StopUser
		_, kept := marks[stoppedTestID]
		if gotStopped != !wantCleared || kept != !wantCleared {
			rt.Fatalf("delta=%v status=%s live=%s updatedPast=%v: stopped=%v kept=%v, want %v",
				delta, status, liveMode, updatedPastGrace, gotStopped, kept, !wantCleared)
		}
	})
}
