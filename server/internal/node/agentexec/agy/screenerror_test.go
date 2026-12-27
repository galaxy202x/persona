package agy_test

import (
	"context"
	"errors"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

const (
	screenErrTestID      = "11111111-2222-4333-8444-555555555555"
	screenErrOtherTestID = "22222222-3333-4444-8555-666666666666"
	screenErrQuota       = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 90h39m31s."
	screenErrThirdParty  = "Third-party quota reached. Please switch to Gemini models or upgrade your subscription to increase your limits. Resets in 5h38m11s."
)

var errScreenTruncated = errors.New("screen truncated")

func errorScreen(conversation string, index int, warning ...string) string {
	if len(warning) == 0 {
		warning = []string{"⚠ " + screenErrQuota}
	}
	rows := []string{"● The report is in place.", "", "> what is next?", ""}
	rows = append(rows, warning...)
	rows = append(rows, "Error ID: "+conversation+"-"+strconv.Itoa(index), "",
		"╭──────────────────────────╮", "│ >                        │", "╰──────────────────────────╯", "  gemini · ~/work")
	return strings.Join(rows, "\n")
}

func silentTurn(inputAt time.Time) agytranscript.AgyTurnEvidence {
	created := inputAt.UTC().Format(time.RFC3339Nano)
	zero, one, two := 0, 1, 2
	return agytranscript.SummarizeTurn([]agytranscript.AgyStep{
		*agytranscript.NewAgyStep().SetIndex(&zero).SetSeq(1).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("hello").SetCreatedAt(created),
		*agytranscript.NewAgyStep().SetIndex(&one).SetSeq(2).SetType("PLANNER_RESPONSE").SetStatus("DONE").SetContent("Hi.").SetCreatedAt(created),
		*agytranscript.NewAgyStep().SetIndex(&two).SetSeq(3).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("what is next?").SetCreatedAt(created),
	})
}

// The error read off the screen ends the turn as an exported error step would: a usage limit, with no work before it.
func TestAgyTurnWithScreenError(t *testing.T) {
	at := time.Date(2026, 12, 9, 5, 49, 22, 0, time.UTC)
	turn := silentTurn(at)
	if turn.InputSeq() != 3 || turn.LastSeq() != 3 || turn.TurnError() != "" {
		t.Fatalf("silent turn = %+v", turn)
	}
	step := agy.ScreenErrorStep(screenErrTestID, 3, screenErrQuota, at)
	got := turn.WithScreenError(step)
	if got.TurnError() != screenErrQuota || got.TurnErrorKind() != proto.TurnErrorUsageLimit || got.TurnErrorAfterWork() ||
		got.LastSeq() != 4 || got.LastText() != "" {
		t.Fatalf("with screen error = %+v", got)
	}
	third := turn.WithScreenError(agy.ScreenErrorStep(screenErrTestID, 3, screenErrThirdParty, at))
	if third.TurnErrorKind() != proto.TurnErrorUsageLimit {
		t.Fatalf("third-party quota kind = %q", third.TurnErrorKind())
	}
	// a turn that went on past its input, or an error from before the input, is left as it is
	answered := turn
	answered.SetLastSeq(4)
	if again := answered.WithScreenError(agy.ScreenErrorStep(screenErrTestID, 4, screenErrQuota, at)); again.TurnError() != "" {
		t.Fatalf("a turn with steps after its input took a screen error: %+v", again)
	}
	if early := turn.WithScreenError(agy.ScreenErrorStep(screenErrTestID, 1, screenErrQuota, at)); early.TurnError() != "" {
		t.Fatalf("an earlier turn's screen error was taken: %+v", early)
	}
}

// The screen is read once per input, only once the turn has ended with nothing after its input; a failed read is tried
// again a few times, a pane that moved on to another conversation in between is read again later.
func TestAgyScreenErrorReadOnce(t *testing.T) {
	now := time.Now()
	turn := silentTurn(now.Add(-10 * time.Second))
	var reads []int
	screenText, readErr := errorScreen(screenErrTestID, 3), error(nil)
	readPane := func(_ context.Context, pane string, rows int) (string, error) {
		if pane != "wJ:p1" {
			t.Fatalf("read pane %q", pane)
		}
		reads = append(reads, rows)
		return screenText, readErr
	}
	isTruncated := func(err error) bool { return errors.Is(err, errScreenTruncated) }
	bound := func() bool { return true }
	var book agy.ScreenErrorBook
	read := func(status string, turn agytranscript.AgyTurnEvidence, complete bool, bound func() bool) bool {
		return agy.ReadScreenError("wJ:p1", screenErrTestID, status, turn, complete, now, &book, bound, readPane, isTruncated)
	}

	recent := silentTurn(now.Add(-time.Second))
	answered := turn
	answered.SetLastSeq(4)
	for name, skip := range map[string]func() bool{
		"working":          func() bool { return read(proto.StatusWorking, turn, true, bound) },
		"blocked":          func() bool { return read(proto.StatusBlocked, turn, true, bound) },
		"input just sent":  func() bool { return read(proto.StatusIdle, recent, true, bound) },
		"partial read":     func() bool { return read(proto.StatusIdle, turn, false, bound) },
		"steps after it":   func() bool { return read(proto.StatusIdle, answered, true, bound) },
		"another terminal": func() bool { return read(proto.StatusIdle, turn, true, func() bool { return false }) },
	} {
		if skip() || len(reads) != 0 {
			t.Fatalf("%s: the screen was read (%d reads)", name, len(reads))
		}
	}

	if !read(proto.StatusIdle, turn, true, bound) || len(reads) != 1 || reads[0] != agy.ScreenErrorRows {
		t.Fatalf("idle turn: reads %v", reads)
	}
	if read(proto.StatusDone, turn, true, bound) || len(reads) != 1 {
		t.Fatalf("the screen was read again for a turn whose error is kept: reads %v", reads)
	}
	got, count := book.TurnWithScreenErrors(screenErrTestID, turn)
	if count != 1 || got.TurnErrorKind() != proto.TurnErrorUsageLimit || got.TurnError() != screenErrQuota {
		t.Fatalf("turn with the kept error = %+v (%d kept)", got, count)
	}
	if _, others := book.TurnWithScreenErrors(screenErrOtherTestID, turn); others != 0 {
		t.Fatalf("another conversation has %d errors", others)
	}

	// the next input: a screen without its error is read once, and the turn stays as it was
	next := turn
	next.SetInputSeq(5)
	next.SetLastSeq(5)
	screenText = errorScreen(screenErrTestID, 3) + "\n> again"
	if read(proto.StatusIdle, next, true, bound) || read(proto.StatusIdle, next, true, bound) || len(reads) != 2 {
		t.Fatalf("a screen without the turn's error: reads %v", reads)
	}
	if got, _ := book.TurnWithScreenErrors(screenErrTestID, next); got.TurnError() != "" {
		t.Fatalf("a turn without a screen error took one: %+v", got)
	}

	// a failed read is tried ScreenErrorTries times; a truncated answer is read again with fewer rows
	failing := turn
	failing.SetInputSeq(7)
	failing.SetLastSeq(7)
	readErr = errors.New("unreadable screen")
	for range agy.ScreenErrorTries + 2 {
		read(proto.StatusIdle, failing, true, bound)
	}
	if len(reads) != 2+agy.ScreenErrorTries {
		t.Fatalf("failed reads: %v", reads)
	}
	cut := turn
	cut.SetInputSeq(9)
	cut.SetLastSeq(9)
	readErr = errScreenTruncated
	read(proto.StatusIdle, cut, true, bound)
	if tail := reads[len(reads)-2:]; tail[0] != agy.ScreenErrorRows || tail[1] != agy.ScreenErrorFew {
		t.Fatalf("a cut answer was read with %v rows", tail)
	}

	// the pane moved on to another conversation while its screen was read: read again on a later pass
	moved := turn
	moved.SetInputSeq(11)
	moved.SetLastSeq(11)
	readErr, screenText = nil, errorScreen(screenErrTestID, 11)
	calls := 0
	movesOn := func() bool { calls++; return calls == 1 }
	before := len(reads)
	if read(proto.StatusIdle, moved, true, movesOn) || !read(proto.StatusIdle, moved, true, bound) || len(reads) != before+2 {
		t.Fatalf("a pane that moved on: reads %v", reads[before:])
	}
}

// A history read before an error was kept is not reused after it (PaneFiles.screen).
func TestAgyPaneFilesScreenVersion(t *testing.T) {
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old := agytranscript.NewPaneFiles(agytranscript.TranscriptPath, info, nil, nil, nil, nil, nil, 0)
	current := agytranscript.NewPaneFiles(agytranscript.TranscriptPath, info, nil, nil, nil, nil, nil, 1)
	later := time.Now().Add(time.Hour)
	if !old.Reusable(agytranscript.NewPaneFiles(agytranscript.TranscriptPath, info, nil, nil, nil, nil, nil, 0), later) {
		t.Fatal("unchanged files are not reusable")
	}
	if old.Reusable(current, later) {
		t.Fatal("files read before a screen error are reusable after it")
	}
}

func TestAgyTurnScreenErrorVersionAdvancesPastRetentionCap(t *testing.T) {
	now := time.Date(2026, 12, 9, 5, 49, 22, 0, time.UTC)
	var book agy.ScreenErrorBook
	bound := func() bool { return true }
	var prevRev int64
	for i := range agy.ScreenErrorsKept + 2 {
		inputSeq := (i + 1) * 4
		errIndex := inputSeq // step.seq = errIndex + 1 = inputSeq + 1
		readPane := func(context.Context, string, int) (string, error) {
			return errorScreen(screenErrTestID, errIndex), nil
		}
		turn := *agytranscript.NewAgyTurnEvidence().SetInputSeq(inputSeq).SetLastSeq(inputSeq).SetInputAt(now)
		if !agy.ReadScreenError("wJ:p1", screenErrTestID, proto.StatusIdle, turn, true, now.Add(time.Minute), &book, bound, readPane, nil) {
			t.Fatalf("error %d was not kept", i+1)
		}
		got, rev := book.TurnWithScreenErrors(screenErrTestID, turn)
		if got.TurnErrorKind() != proto.TurnErrorUsageLimit {
			t.Fatalf("error %d: turnErrorKind = %q", i+1, got.TurnErrorKind())
		}
		if rev <= prevRev || rev != int64(i+1) {
			t.Fatalf("error %d: screen-error rev = %d (prev %d), want %d", i+1, rev, prevRev, i+1)
		}
		prevRev = rev
	}
	steps, version := book.Steps(screenErrTestID)
	if len(steps) != agy.ScreenErrorsKept || version != agy.ScreenErrorsKept+2 {
		t.Fatalf("kept %d steps at version %d, want %d steps at version %d", len(steps), version, agy.ScreenErrorsKept, agy.ScreenErrorsKept+2)
	}
}

func TestAgyTurnWithScreenErrorGapAndSystemWakeActivity(t *testing.T) {
	at := time.Date(2026, 12, 9, 5, 49, 22, 0, time.UTC)
	t.Run("gap_bound", func(t *testing.T) {
		turn := silentTurn(at) // inputSeq = 3, lastSeq = 3
		// Exactly at the gap limit (seq = 3 + ScreenErrorGap) still attaches.
		atLimit := turn.WithScreenError(agy.ScreenErrorStep(screenErrTestID, turn.InputSeq()+agy.ScreenErrorGap-1, screenErrQuota, at))
		if atLimit.TurnErrorKind() != proto.TurnErrorUsageLimit {
			t.Fatalf("error at gap limit was ignored: %+v", atLimit)
		}
		// Beyond the gap limit (e.g. retained error from before a rewind) must not attach.
		tooFar := turn.WithScreenError(agy.ScreenErrorStep(screenErrTestID, turn.InputSeq()+agy.ScreenErrorGap, screenErrQuota, at))
		if tooFar.TurnError() != "" {
			t.Fatalf("error beyond ScreenErrorGap attached to earlier turn: %+v", tooFar)
		}
	})

	t.Run("system_wake_clears_activity", func(t *testing.T) {
		// Non-explicit USER_INPUT (e.g. SYSTEM_WAKE) starts a new turn and must clear previous turn's activity.
		created := at.UTC().Format(time.RFC3339Nano)
		zero, one, two := 0, 1, 2
		ev := agytranscript.SummarizeTurn([]agytranscript.AgyStep{
			*agytranscript.NewAgyStep().SetIndex(&zero).SetSeq(1).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("check repo").SetCreatedAt(created),
			*agytranscript.NewAgyStep().SetIndex(&one).SetSeq(2).SetType("PLANNER_RESPONSE").SetStatus("DONE").SetCreatedAt(created).SetToolCalls([]*agytranscript.AgyToolCall{agytranscript.NewAgyToolCall().SetName("run_command").SetArgs([]byte(`{"CommandLine":"git status"}`))}),
			*agytranscript.NewAgyStep().SetIndex(&two).SetSeq(3).SetType("USER_INPUT").SetSource("SYSTEM_WAKE").SetContent("timer fired").SetCreatedAt(created),
		})
		if ev.Activity() != "" || ev.ActivityWords() != "" {
			t.Fatalf("SYSTEM_WAKE leaked previous turn activity: activity=%q words=%q", ev.Activity(), ev.ActivityWords())
		}
	})
}

func TestAgyScreenErrorDueAfterRewindIgnoresDistantError(t *testing.T) {
	now := time.Date(2026, 12, 9, 5, 49, 22, 0, time.UTC)
	var book agy.ScreenErrorBook
	bound := func() bool { return true }

	// First record a screen error at a much later step index (before a rewind).
	laterInput := 3 + agy.ScreenErrorGap + 5
	readLater := func(context.Context, string, int) (string, error) {
		return errorScreen(screenErrTestID, laterInput), nil
	}
	laterTurn := *agytranscript.NewAgyTurnEvidence().SetInputSeq(laterInput).SetLastSeq(laterInput).SetInputAt(now)
	if !agy.ReadScreenError("wJ:p1", screenErrTestID, proto.StatusIdle, laterTurn, true, now.Add(time.Minute), &book, bound, readLater, nil) {
		t.Fatal("initial later screen error was not kept")
	}

	// After a rewind to an earlier silent turn (inputSeq = 3), the retained error is beyond ScreenErrorGap,
	// so ScreenErrorDue must still allow reading the screen for the new silent turn.
	rewoundTurn := silentTurn(now) // inputSeq = 3, lastSeq = 3
	if !agy.ScreenErrorDue("wJ:p1", screenErrTestID, proto.StatusIdle, rewoundTurn, true, now.Add(time.Minute), &book) {
		t.Fatal("ScreenErrorDue blocked reading after rewind due to distant retained error")
	}
	reads := 0
	readRewound := func(context.Context, string, int) (string, error) {
		reads++
		return errorScreen(screenErrTestID, 3, "⚠️ "+screenErrThirdParty), nil
	}
	if !agy.ReadScreenError("wJ:p1", screenErrTestID, proto.StatusIdle, rewoundTurn, true, now.Add(time.Minute), &book, bound, readRewound, nil) || reads != 1 {
		t.Fatalf("ReadScreenError did not read screen after rewind (reads=%d)", reads)
	}
	got, _ := book.TurnWithScreenErrors(screenErrTestID, rewoundTurn)
	if got.TurnError() != screenErrThirdParty || got.TurnErrorKind() != proto.TurnErrorUsageLimit {
		t.Fatalf("rewound turn did not attach newly read error: %+v", got)
	}
	if agy.ScreenErrorDue("wJ:p1", screenErrTestID, proto.StatusIdle, rewoundTurn, true, now.Add(time.Minute), &book) {
		t.Fatal("ScreenErrorDue stayed true after the rewound turn's own error was recorded")
	}
}

func TestScreenErrorBookBoundsAndNilReceiver(t *testing.T) {
	var nilBook *agy.ScreenErrorBook
	step := *agytranscript.NewAgyStep().SetSeq(10).SetType("ERROR_MESSAGE").SetError("quota")
	turn := *agytranscript.NewAgyTurnEvidence().SetInputSeq(5).SetLastSeq(5)

	if nilBook.Due("c1", 5, 32) {
		t.Fatal("nil ScreenErrorBook.Due = true, want false")
	}
	if nilBook.Record("c1", 5, false, true, step, 3, 8, 256) {
		t.Fatal("nil ScreenErrorBook.Record = true, want false")
	}
	if steps, ver := nilBook.Steps("c1"); steps != nil || ver != 0 {
		t.Fatalf("nil ScreenErrorBook.Steps = (%v, %d), want (nil, 0)", steps, ver)
	}
	if gotTurn, ver := nilBook.TurnWithScreenErrors("c1", turn); ver != 0 || gotTurn.InputSeq() != 5 {
		t.Fatalf("nil ScreenErrorBook.TurnWithScreenErrors = (%+v, %d)", gotTurn, ver)
	}

	// Non-positive maxConvs clamps to 1 without panicking.
	for _, maxConvs := range []int{-5, 0} {
		var b agy.ScreenErrorBook
		if !b.Record("c1", 1, false, true, step, 3, 4, maxConvs) {
			t.Fatalf("maxConvs=%d: first Record = false, want true", maxConvs)
		}
		if !b.Record("c2", 1, false, true, step, 3, 4, maxConvs) {
			t.Fatalf("maxConvs=%d: second Record = false, want true", maxConvs)
		}
		if steps, _ := b.Steps("c1"); len(steps) != 0 {
			t.Fatalf("maxConvs=%d: c1 was not evicted (cap should clamp to 1): %v", maxConvs, steps)
		}
		if steps, _ := b.Steps("c2"); len(steps) != 1 {
			t.Fatalf("maxConvs=%d: c2 steps = %d, want 1", maxConvs, len(steps))
		}
	}

	// Non-positive maxKept must not panic, must not bump version, and must return false.
	for _, maxKept := range []int{-2, 0} {
		var b agy.ScreenErrorBook
		if b.Record("c1", 1, false, true, step, 3, maxKept, 4) {
			t.Fatalf("maxKept=%d: Record = true, want false", maxKept)
		}
		if steps, ver := b.Steps("c1"); len(steps) != 0 || ver != 0 {
			t.Fatalf("maxKept=%d: Steps = (%d, %d), want (0, 0)", maxKept, len(steps), ver)
		}
		if b.Due("c1", 1, 32) {
			t.Fatalf("maxKept=%d: Due stayed true after successful read", maxKept)
		}
	}

	// Extreme Seq values must sort cleanly and must not overflow Due gap checks.
	var b agy.ScreenErrorBook
	hi := *agytranscript.NewAgyStep().SetSeq(math.MaxInt).SetType("ERROR_MESSAGE").SetError("hi")
	lo := *agytranscript.NewAgyStep().SetSeq(math.MinInt).SetType("ERROR_MESSAGE").SetError("lo")
	if !b.Record("c1", 1, false, true, hi, 3, 4, 4) {
		t.Fatal("failed to record hi step")
	}
	if !b.Record("c1", 2, false, true, lo, 3, 4, 4) {
		t.Fatal("failed to record lo step")
	}
	steps, _ := b.Steps("c1")
	if len(steps) != 2 || steps[0].Seq() != math.MinInt || steps[1].Seq() != math.MaxInt {
		t.Fatalf("extreme Seq sort order = %v, want [MinInt, MaxInt]", steps)
	}
	if !b.Due("c1", -1, 32) {
		t.Fatal("Due(-1, 32) falsely treated math.MaxInt step as within gap due to signed overflow")
	}
}

func TestScreenErrorBookInvariants_Rapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var b agy.ScreenErrorBook
		maxConvs := rapid.IntRange(-2, 4).Draw(t, "maxConvs")
		maxKept := rapid.IntRange(-2, 4).Draw(t, "maxKept")
		ops := rapid.IntRange(1, 25).Draw(t, "ops")
		keys := []string{"a", "b", "c", "d"}

		for i := 0; i < ops; i++ {
			key := rapid.SampledFrom(keys).Draw(t, "key")
			inputSeq := rapid.SampledFrom([]int{math.MinInt, -1, 0, 1, 5, 100, math.MaxInt}).Draw(t, "inputSeq")
			stepSeq := rapid.SampledFrom([]int{math.MinInt, -1, 0, 1, 5, 100, math.MaxInt}).Draw(t, "stepSeq")
			readErr := rapid.Bool().Draw(t, "readErr")
			found := rapid.Bool().Draw(t, "found")
			maxTries := rapid.IntRange(-1, 3).Draw(t, "maxTries")

			_, verBefore := b.Steps(key)
			step := *agytranscript.NewAgyStep().SetSeq(stepSeq).SetType("ERROR_MESSAGE").SetError("err")
			added := b.Record(key, inputSeq, readErr, found, step, maxTries, maxKept, maxConvs)
			if maxKept <= 0 && added {
				t.Fatalf("Record returned true with maxKept=%d", maxKept)
			}
			steps, ver := b.Steps(key)
			if maxKept > 0 && len(steps) > maxKept {
				t.Fatalf("len(steps)=%d exceeds maxKept=%d", len(steps), maxKept)
			}
			for j := 1; j < len(steps); j++ {
				if steps[j-1].Seq() >= steps[j].Seq() {
					t.Fatalf("steps not strictly sorted: %d >= %d", steps[j-1].Seq(), steps[j].Seq())
				}
			}
			if added && ver != verBefore+1 {
				t.Fatalf("version mismatch on added step: before=%d after=%d", verBefore, ver)
			}
			if !added && ver != verBefore {
				t.Fatalf("version changed without adding step: before=%d after=%d", verBefore, ver)
			}
			_ = b.Due(key, inputSeq, rapid.IntRange(-2, 64).Draw(t, "gap"))
		}
	})
}
