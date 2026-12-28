package conversationhistory

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func wakeBaseSession(id string, base time.Time, rev int64) proto.Session {
	return proto.Session{
		MachineID: "m1",
		SessionID: id,
		Assistant: true,
		Status:    proto.StatusIdle,
		State:     proto.StateIdle,
		Rev:       rev,
		UpdatedAt: base,
		Title:     "Chat " + id,
	}
}

func setWakeSwitch(s *proto.Session, ps *proto.PendingSwitch) {
	if ps == nil {
		s.SessionPending = nil
		return
	}
	s.SessionPending = &proto.SessionPending{PendingSwitch: ps}
}

func mutateWakeRow(row proto.Session, kind int, base time.Time) (proto.Session, bool, string) {
	switch kind {
	case 0:
		row.Rev++
		return row, true, "rev"
	case 1:
		row.UpdatedAt = row.UpdatedAt.Add(time.Minute)
		return row, true, "updated increase"
	case 2:
		row.UpdatedAt = row.UpdatedAt.Add(-time.Minute)
		return row, false, "updated decrease with non-zero rev"
	case 3:
		row.Archived = !row.Archived
		return row, true, "archived"
	case 4:
		row.Assistant = !row.Assistant
		return row, true, "assistant"
	case 5:
		row.LogicalPlaceholder = !row.LogicalPlaceholder
		return row, true, "logical placeholder"
	case 6:
		row.Status = proto.StatusOffline
		return row, true, "offline"
	case 7:
		if ps := row.PendingSwitchValue(); ps == nil {
			setWakeSwitch(&row, &proto.PendingSwitch{Launcher: "claude", Model: "opus", At: base.Add(time.Hour)})
		} else {
			setWakeSwitch(&row, &proto.PendingSwitch{Launcher: ps.Launcher + "-x", Model: ps.Model, Effort: ps.Effort, Agent: ps.Agent, At: ps.At.Add(time.Minute)})
		}
		return row, true, "pending switch"
	case 8:
		row.Title = "Changed title"
		row.State = proto.StateWorking
		row.Activity = "running checks"
		row.ContextTokens = 12345
		row.PendingInteractions = 1
		row.Queued = []string{"later"}
		row.LastText = "preview"
		row.SeenAt = base.Add(time.Hour)
		return row, false, "UI jitter"
	case 9:
		row.SetDeleted(true)
		return row, true, "deleted membership"
	case 10:
		row.SessionID = ""
		return row, true, "empty id membership"
	default:
		return row, false, ""
	}
}

// A first non-empty list wakes once, the same list never wakes again, and a single-field change wakes exactly when
// the documented fingerprint says it must while status/UI jitter stays quiet.
func TestSessionWakeTrackerSteadyAndChangeProperties(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	sawRev, sawIncrease, sawDecreaseQuiet, sawArchived, sawAssistant, sawLogical, sawOffline := false, false, false, false, false, false, false
	sawPending, sawJitter, sawDelete, sawEmptyID, sawAdded := false, false, false, false, false
	{
		baseList := []proto.Session{wakeBaseSession("d-0", base, 1), wakeBaseSession("d-1", base, 2)}
		for kind := 0; kind <= 10; kind++ {
			var tr SessionWakeTracker
			if !tr.Observe("m1", slices.Clone(baseList), assistantOnly) {
				t.Fatalf("deterministic baseline kind %d did not wake", kind)
			}
			mutated := slices.Clone(baseList)
			row, want, desc := mutateWakeRow(mutated[0], kind, base)
			mutated[0] = row
			if got := tr.Observe("m1", mutated, assistantOnly); got != want {
				t.Fatalf("deterministic %s: Observe = %v, want %v", desc, got, want)
			}
			if tr.Observe("m1", slices.Clone(mutated), assistantOnly) {
				t.Fatalf("deterministic %s: steady follow-up woke again", desc)
			}
			switch kind {
			case 0:
				sawRev = true
			case 1:
				sawIncrease = true
			case 2:
				sawDecreaseQuiet = true
			case 3:
				sawArchived = true
			case 4:
				sawAssistant = true
			case 5:
				sawLogical = true
			case 6:
				sawOffline = true
			case 7:
				sawPending = true
			case 8:
				sawJitter = true
			case 9:
				sawDelete = true
			case 10:
				sawEmptyID = true
			}
		}
		var tr SessionWakeTracker
		if !tr.Observe("m1", slices.Clone(baseList), assistantOnly) {
			t.Fatal("deterministic added baseline did not wake")
		}
		addedList := append(slices.Clone(baseList), wakeBaseSession("added", base, 9))
		if !tr.Observe("m1", addedList, assistantOnly) {
			t.Fatal("deterministic added row did not wake")
		}
		sawAdded = true
	}

	rapid.Check(t, func(rt *rapid.T) {
		var tracker SessionWakeTracker
		n := rapid.IntRange(0, 6).Draw(rt, "sessions")
		list := make([]proto.Session, n)
		for i := range list {
			id := fmt.Sprintf("s-%d", i)
			row := wakeBaseSession(id, base.Add(time.Duration(rapid.IntRange(0, 30).Draw(rt, "age"))*time.Minute), int64(rapid.IntRange(1, 5).Draw(rt, "rev")))
			row.Archived = rapid.Bool().Draw(rt, "archived")
			row.LogicalPlaceholder = rapid.Bool().Draw(rt, "logical")
			if rapid.IntRange(0, 2).Draw(rt, "switch_kind") == 1 {
				setWakeSwitch(&row, &proto.PendingSwitch{Launcher: "claude", Model: "sonnet", At: base})
			} else if rapid.IntRange(0, 2).Draw(rt, "switch_kind2") == 2 {
				setWakeSwitch(&row, &proto.PendingSwitch{Launcher: "codex", Effort: "high", Agent: "codex", At: base.Add(time.Minute)})
			}
			list[i] = row
		}
		if got := tracker.Observe("m1", list, assistantOnly); got != (n > 0) {
			rt.Fatalf("first Observe on %d sessions = %v, want %v", n, got, n > 0)
		}
		if tracker.Observe("m1", slices.Clone(list), assistantOnly) {
			rt.Fatalf("identical steady-state list woke again")
		}
		if tracker.HasMachine("m1") != (n > 0) || tracker.HasMachines() != (n > 0) {
			rt.Fatalf("snapshot presence = %v/%v for %d sessions", tracker.HasMachine("m1"), tracker.HasMachines(), n)
		}

		kind := rapid.IntRange(0, 11).Draw(rt, "mutation")
		mutated := slices.Clone(list)
		want := false
		desc := ""
		if n == 0 {
			// Adding the first row is the only meaningful mutation on an empty baseline.
			kind = 11
		}
		if kind == 11 {
			row := wakeBaseSession("added", base, 9)
			mutated = append(mutated, row)
			want = true
			desc = "added"
			sawAdded = true
		} else {
			idx := rapid.IntRange(0, n-1).Draw(rt, "row")
			row := mutated[idx]
			switch kind {
			case 0:
				row.Rev++
				want, desc = true, "rev"
				sawRev = true
			case 1:
				row.UpdatedAt = row.UpdatedAt.Add(time.Minute)
				want, desc = true, "updated increase"
				sawIncrease = true
			case 2:
				row.UpdatedAt = row.UpdatedAt.Add(-time.Minute)
				want, desc = false, "updated decrease with non-zero rev"
				sawDecreaseQuiet = true
			case 3:
				row.Archived = !row.Archived
				want, desc = true, "archived"
				sawArchived = true
			case 4:
				row.Assistant = !row.Assistant
				want, desc = true, "assistant"
				sawAssistant = true
			case 5:
				row.LogicalPlaceholder = !row.LogicalPlaceholder
				want, desc = true, "logical placeholder"
				sawLogical = true
			case 6:
				row.Status = proto.StatusOffline
				want, desc = true, "offline"
				sawOffline = true
			case 7:
				if ps := row.PendingSwitchValue(); ps == nil {
					setWakeSwitch(&row, &proto.PendingSwitch{Launcher: "claude", Model: "opus", At: base.Add(time.Hour)})
				} else {
					setWakeSwitch(&row, &proto.PendingSwitch{Launcher: ps.Launcher + "-x", Model: ps.Model, Effort: ps.Effort, Agent: ps.Agent, At: ps.At.Add(time.Minute)})
				}
				want, desc = true, "pending switch"
				sawPending = true
			case 8:
				row.Title = "Changed title"
				row.State = proto.StateWorking
				row.Activity = "running checks"
				row.ContextTokens = 12345
				row.PendingInteractions = 1
				row.Queued = []string{"later"}
				row.LastText = "preview"
				row.SeenAt = base.Add(time.Hour)
				want, desc = false, "UI jitter"
				sawJitter = true
			case 9:
				row.SetDeleted(true)
				want, desc = true, "deleted membership"
				sawDelete = true
			case 10:
				row.SessionID = ""
				want, desc = true, "empty id membership"
				sawEmptyID = true
			}
			mutated[idx] = row
		}
		if got := tracker.Observe("m1", mutated, assistantOnly); got != want {
			rt.Fatalf("%s: Observe = %v, want %v (baseline %d rows)", desc, got, want, n)
		}
		if tracker.Observe("m1", slices.Clone(mutated), assistantOnly) {
			rt.Fatalf("%s: identical follow-up list woke again", desc)
		}
	})
	if !sawRev || !sawIncrease || !sawDecreaseQuiet || !sawArchived || !sawAssistant || !sawLogical || !sawOffline ||
		!sawPending || !sawJitter || !sawDelete || !sawEmptyID || !sawAdded {
		t.Fatalf("coverage missing: rev=%v increase=%v decreaseQuiet=%v archived=%v assistant=%v logical=%v offline=%v pending=%v jitter=%v delete=%v empty=%v added=%v",
			sawRev, sawIncrease, sawDecreaseQuiet, sawArchived, sawAssistant, sawLogical, sawOffline, sawPending, sawJitter, sawDelete, sawEmptyID, sawAdded)
	}
}

func TestSessionWakeTrackerTurnEndAndRevZeroProperties(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	var tracker SessionWakeTracker
	row := wakeBaseSession("turn", base, 7)
	row.Status = proto.StatusWorking
	if !tracker.Observe("m1", []proto.Session{row}, assistantOnly) {
		t.Fatal("initial working row did not wake")
	}
	blocked := row
	blocked.Status = proto.StatusBlocked
	if tracker.Observe("m1", []proto.Session{blocked}, assistantOnly) {
		t.Fatal("working -> blocked mid-turn must stay quiet")
	}
	unknown := row
	unknown.Status = proto.StatusUnknown
	unknown.TurnError = ""
	if tracker.Observe("m1", []proto.Session{unknown}, assistantOnly) {
		t.Fatal("working -> transient unknown must stay quiet")
	}
	if tracker.Observe("m1", []proto.Session{row}, assistantOnly) {
		t.Fatal("blocked/unknown -> working must stay quiet")
	}
	done := row
	done.Status = proto.StatusDone
	if !tracker.Observe("m1", []proto.Session{done}, assistantOnly) {
		t.Fatal("working -> done turn end must wake")
	}
	idle := row
	idle.Status = proto.StatusIdle
	if tracker.Observe("m1", []proto.Session{idle}, assistantOnly) {
		t.Fatal("done -> idle with same rev must stay quiet")
	}

	// A failed turn (unknown with TurnError) is not a transient pause: it ends the turn.
	var failedTracker SessionWakeTracker
	if !failedTracker.Observe("m1", []proto.Session{row}, assistantOnly) {
		t.Fatal("initial working row did not wake")
	}
	failed := row
	failed.Status = proto.StatusUnknown
	failed.TurnError = "provider error"
	if !failedTracker.Observe("m1", []proto.Session{failed}, assistantOnly) {
		t.Fatal("working -> failed unknown must wake as a turn end")
	}

	// With rev 0, any timestamp change counts, in either direction.
	var revZero SessionWakeTracker
	zero := wakeBaseSession("zero", base, 0)
	if !revZero.Observe("m1", []proto.Session{zero}, assistantOnly) {
		t.Fatal("initial rev-0 row did not wake")
	}
	later := zero
	later.UpdatedAt = base.Add(time.Minute)
	if !revZero.Observe("m1", []proto.Session{later}, assistantOnly) {
		t.Fatal("rev-0 timestamp increase must wake")
	}
	earlier := zero
	earlier.UpdatedAt = base.Add(-time.Minute)
	if !revZero.Observe("m1", []proto.Session{earlier}, assistantOnly) {
		t.Fatal("rev-0 timestamp decrease must wake")
	}
}

func TestSessionWakeTrackerIncludeFilterProperties(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	sawWake, sawQuiet := false, false
	{
		var tr SessionWakeTracker
		row := wakeBaseSession("d-f0", base, 1)
		include := func(c proto.Session) bool { return c.Space != "hidden" }
		if !tr.Observe("m1", []proto.Session{row}, include) {
			t.Fatal("deterministic filtered baseline did not wake")
		}
		if tr.Observe("m1", []proto.Session{row}, include) {
			t.Fatal("deterministic filtered steady list woke")
		}
		jitter := row
		jitter.Title = "Renamed"
		if tr.Observe("m1", []proto.Session{jitter}, include) {
			t.Fatal("deterministic title jitter woke")
		}
		hidden := jitter
		hidden.Space = "hidden"
		if !tr.Observe("m1", []proto.Session{hidden}, include) {
			t.Fatal("deterministic include toggle did not wake")
		}
		sawWake, sawQuiet = true, true
	}
	rapid.Check(t, func(rt *rapid.T) {
		var tracker SessionWakeTracker
		n := rapid.IntRange(0, 6).Draw(rt, "sessions")
		list := make([]proto.Session, n)
		tracked := 0
		for i := range list {
			row := wakeBaseSession(fmt.Sprintf("f-%d", i), base, 1)
			row.Space = rapid.SampledFrom([]string{"", "hidden"}).Draw(rt, "space")
			if row.Space != "hidden" {
				tracked++
			}
			list[i] = row
		}
		include := func(c proto.Session) bool { return c.Space != "hidden" }
		if got := tracker.Observe("m1", list, include); got != (tracked > 0) {
			rt.Fatalf("filtered first Observe = %v, want %v (%d tracked)", got, tracked > 0, tracked)
		}
		if tracker.Observe("m1", slices.Clone(list), include) {
			rt.Fatalf("filtered steady list woke again")
		}
		if n == 0 {
			return
		}
		idx := rapid.IntRange(0, n-1).Draw(rt, "row")
		// A title-only change on any row is UI jitter and never wakes.
		jitter := slices.Clone(list)
		jitter[idx].Title = "Renamed"
		if tracker.Observe("m1", jitter, include) {
			rt.Fatalf("title-only change woke the filtered tracker")
		}
		sawQuiet = true
		// Toggling whether one row is included changes the tracked membership count by one.
		mutated := slices.Clone(jitter)
		if mutated[idx].Space != "hidden" {
			mutated[idx].Space = "hidden"
		} else {
			mutated[idx].Space = ""
		}
		if !tracker.Observe("m1", mutated, include) {
			rt.Fatalf("include toggle did not wake")
		}
		sawWake = true
	})
	if !sawWake || !sawQuiet {
		t.Fatalf("filter coverage missing: wake=%v quiet=%v", sawWake, sawQuiet)
	}
}

func TestSessionWakeTrackerConcurrentObserveIsRaceFree(t *testing.T) {
	base := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	var tracker SessionWakeTracker
	if tracker.HasMachines() || tracker.HasMachine("m0") {
		t.Fatal("zero tracker must be empty")
	}
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan string, workers)
	stop := make(chan struct{})
	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			machine := fmt.Sprintf("m%d", w)
			row := wakeBaseSession(fmt.Sprintf("chat-%d", w), base, 1)
			list := []proto.Session{row}
			if !tracker.Observe(machine, list, assistantOnly) {
				errs <- fmt.Sprintf("%s first observe did not wake", machine)
				return
			}
			if tracker.Observe(machine, list, assistantOnly) {
				errs <- fmt.Sprintf("%s steady observe woke", machine)
				return
			}
			for i := range 10 {
				row.Rev = int64(i + 2)
				row.UpdatedAt = base.Add(time.Duration(i+1) * time.Minute)
				if !tracker.Observe(machine, []proto.Session{row}, assistantOnly) {
					errs <- fmt.Sprintf("%s rev %d did not wake", machine, row.Rev)
					return
				}
				if tracker.Observe(machine, []proto.Session{row}, assistantOnly) {
					errs <- fmt.Sprintf("%s rev %d steady woke", machine, row.Rev)
					return
				}
			}
		}(w)
	}
	var reader sync.WaitGroup
	reader.Add(2)
	go func() {
		defer reader.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = tracker.HasMachines()
			}
		}
	}()
	go func() {
		defer reader.Done()
		for {
			select {
			case <-stop:
				return
			default:
				tracker.RetainMachines(func(string) bool { return true })
			}
		}
	}()
	wg.Wait()
	close(stop)
	reader.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
	if !tracker.HasMachines() {
		t.Fatal("tracker lost all machine snapshots")
	}
	for w := range workers {
		if !tracker.HasMachine(fmt.Sprintf("m%d", w)) {
			t.Errorf("missing snapshot for m%d", w)
		}
		tracker.Forget(fmt.Sprintf("m%d", w))
	}
	if tracker.HasMachines() {
		t.Fatal("Forget left machine snapshots behind")
	}
}
