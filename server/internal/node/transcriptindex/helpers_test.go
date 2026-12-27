package transcriptindex

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/transcript/diskindex"
	"pgregory.net/rapid"
)

func diskindexMetaForTest(tb testing.TB, ino uint64, size int64, at time.Time) diskindex.Meta {
	tb.Helper()
	return diskindex.NewMeta(ino, size, at, at.Add(time.Second), 42, []byte{1})
}

func TestFlightGroupInvalidateCancelPreventsStalePublish(t *testing.T) {
	var fg FlightGroup[string, string]
	// Positive control: normal non-invalidated flight returns its value.
	if v, err := fg.Do(t.Context(), "ok", 5*time.Second, nil, func(_ context.Context) (string, error) {
		return "fresh-data", nil
	}); err != nil || v != "fresh-data" {
		t.Fatalf("normal flight = (%q, %v), want (\"fresh-data\", nil)", v, err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	type result struct {
		val string
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		v, err := fg.Do(t.Context(), "k1", 5*time.Second, nil, func(_ context.Context) (string, error) {
			close(started)
			<-release
			// Even if the worker finishes with a nil error after cancellation, invalidated flights must never publish stale data.
			return "stale-data", nil
		})
		resCh <- result{v, err}
	}()
	<-started
	fg.InvalidateCancel(func(k string) bool { return k == "k1" })
	close(release)
	got := <-resCh
	if !errors.Is(got.err, context.Canceled) || got.val != "" {
		t.Fatalf("invalidated flight returned (%q, %v), want (\"\", context.Canceled)", got.val, got.err)
	}
}

func TestFlightGroupInvalidateThenInvalidateCancelCancelsDetachedWorker(t *testing.T) {
	var fg FlightGroup[string, string]
	started := make(chan struct{})
	workerCanceled := make(chan struct{})
	release := make(chan struct{})
	type result struct {
		val string
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		v, err := fg.Do(t.Context(), "connA:sess1", 5*time.Second, nil, func(fctx context.Context) (string, error) {
			close(started)
			<-fctx.Done()
			close(workerCanceled)
			<-release
			return "", errors.New("stale pre-rotation error")
		})
		resCh <- result{v, err}
	}()
	<-started
	// Soft session invalidation detaches the key from future coalescing without cancelling the worker.
	fg.Invalidate(func(k string) bool { return k == "connA:sess1" })
	// Subsequent hard connection invalidation MUST still reach and cancel the detached worker.
	fg.InvalidateCancel(func(k string) bool { return k == "connA:sess1" })
	select {
	case <-workerCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("InvalidateCancel did not cancel worker previously detached by soft Invalidate")
	}
	close(release)
	got := <-resCh
	if !errors.Is(got.err, context.Canceled) || got.val != "" {
		t.Fatalf("detached invalidated flight returned (%q, %v), want (\"\", context.Canceled)", got.val, got.err)
	}
}

func TestFlightGroupNilAndPanicRecovery(t *testing.T) {
	var fg FlightGroup[string, string]
	// Nil match functions must be safe no-ops.
	fg.Invalidate(nil)
	fg.InvalidateCancel(nil)

	// Nil fn must return an error instead of panicking inside a goroutine.
	if v, err := fg.Do(t.Context(), "k-nil", time.Second, nil, nil); err == nil || v != "" {
		t.Fatalf("Do(nil fn) = (%q, %v), want error", v, err)
	}

	// Nil FlightGroup falls back to direct execution instead of panicking.
	var nilFG *FlightGroup[string, string]
	if v, err := nilFG.Do(t.Context(), "k", time.Second, nil, func(_ context.Context) (string, error) {
		return "direct", nil
	}); err != nil || v != "direct" {
		t.Fatalf("nil FlightGroup.Do = (%q, %v), want (\"direct\", nil)", v, err)
	}

	// A panicking worker must deliver an error (not (zero, nil)) and clean up the flight.
	v, err := fg.Do(t.Context(), "k-panic", time.Second, nil, func(_ context.Context) (string, error) {
		panic("worker crash")
	})
	if err == nil || !strings.Contains(err.Error(), "worker crash") || v != "" {
		t.Fatalf("panicking Do = (%q, %v), want panic error", v, err)
	}
	if w := fg.Waiters("k-panic"); w != 0 {
		t.Fatalf("Waiters after panic = %d, want 0", w)
	}
	// Subsequent flight on the same key works normally.
	if v, err := fg.Do(t.Context(), "k-panic", time.Second, nil, func(_ context.Context) (string, error) {
		return "recovered", nil
	}); err != nil || v != "recovered" {
		t.Fatalf("Do after panic = (%q, %v), want (\"recovered\", nil)", v, err)
	}
}

func TestFlightGroupTimeoutPreservesDeadlineExceeded(t *testing.T) {
	var fg FlightGroup[string, string]

	// When the bounded flight timeout elapses and fn returns (val, nil) afterward,
	// Do must report context.DeadlineExceeded instead of rewriting it to context.Canceled.
	v, err := fg.Do(t.Context(), "k-timeout-nil", time.Millisecond, nil, func(fctx context.Context) (string, error) {
		<-fctx.Done()
		return "late-result", nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || v != "" {
		t.Fatalf("timed-out flight with nil err = (%q, %v), want (\"\", context.DeadlineExceeded)", v, err)
	}

	// Explicit invalidation still reports context.Canceled even if the flight also timed out.
	timedOut := make(chan struct{})
	release := make(chan struct{})
	type result struct {
		val string
		err error
	}
	resCh := make(chan result, 1)
	go func() {
		val, err := fg.Do(t.Context(), "k-timeout-invalidated", time.Millisecond, nil, func(fctx context.Context) (string, error) {
			<-fctx.Done()
			close(timedOut)
			<-release
			return "stale", nil
		})
		resCh <- result{val, err}
	}()
	<-timedOut
	fg.InvalidateCancel(func(k string) bool { return k == "k-timeout-invalidated" })
	close(release)
	got := <-resCh
	if !errors.Is(got.err, context.Canceled) || got.val != "" {
		t.Fatalf("invalidated timed-out flight = (%q, %v), want (\"\", context.Canceled)", got.val, got.err)
	}

	// A non-nil worker error on a non-invalidated timed-out flight is preserved.
	sentinel := errors.New("backend failure")
	v, err = fg.Do(t.Context(), "k-timeout-err", time.Millisecond, nil, func(fctx context.Context) (string, error) {
		<-fctx.Done()
		return "", sentinel
	})
	if !errors.Is(err, sentinel) || v != "" {
		t.Fatalf("timed-out flight with explicit err = (%q, %v), want (\"\", sentinel)", v, err)
	}
}

func TestAgyScreenErrorBookBoundsAndDefaultCleanPath(t *testing.T) {
	var book AgyScreenErrorBook
	step := AgyScreenErrorStep("conv-1", 1, "err", time.Now())

	// Negative maxConvs and non-positive maxKept must not panic or bump version.
	if added := book.Record("k1", 1, false, true, step, 3, 0, -5); added {
		t.Fatal("Record with maxKept=0 reported added=true")
	}
	if steps, ver := book.Steps("k1"); len(steps) != 0 || ver != 0 {
		t.Fatalf("Steps after maxKept=0 = (%d, %d), want (0, 0)", len(steps), ver)
	}
	if added := book.Record("k1", 1, false, true, step, 3, -2, -5); added {
		t.Fatal("Record with maxKept=-2 reported added=true")
	}

	// Default(dir) must share the same *Store for equivalent uncleaned paths.
	dir := filepath.Join(t.TempDir(), "cache")
	s1, err := Default(dir)
	if err != nil {
		t.Fatalf("Default(dir): %v", err)
	}
	s2, err := Default(dir + string(filepath.Separator) + ".")
	if err != nil {
		t.Fatalf("Default(dir/.): %v", err)
	}
	if s1 != s2 {
		t.Fatal("Default returned distinct *Store instances for equivalent uncleaned paths")
	}
}

func TestRapidAgyScreenErrorBookCapAndVersionOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var book AgyScreenErrorBook
		maxConvs := rapid.IntRange(-2, 4).Draw(rt, "maxConvs")
		maxKept := rapid.IntRange(-2, 4).Draw(rt, "maxKept")
		steps := rapid.IntRange(1, 25).Draw(rt, "ops")
		for i := range steps {
			key := rapid.SampledFrom([]string{"c1", "c2", "c3", "c4", "c5"}).Draw(rt, "key")
			seq := rapid.IntRange(1, 10).Draw(rt, "seq")
			st := AgyScreenErrorStep(key, seq, "err", time.Unix(int64(i+1), 0))
			added := book.Record(key, seq, false, true, st, 2, maxKept, maxConvs)
			gotSteps, ver := book.Steps(key)
			if maxKept <= 0 {
				if added || len(gotSteps) != 0 || ver != 0 {
					rt.Fatalf("maxKept=%d added=%v len=%d ver=%d", maxKept, added, len(gotSteps), ver)
				}
			} else if len(gotSteps) > maxKept {
				rt.Fatalf("len(steps)=%d exceeds maxKept=%d", len(gotSteps), maxKept)
			}
		}
	})
}

func TestProbeAgyMetaFilesTraversalAndNilGuards(t *testing.T) {
	dir := t.TempDir()
	// Create a valid logs tree at <dir>/.system_generated/logs/transcript.jsonl so ".." would resolve if unguarded.
	escapedLogs := filepath.Join(dir, ".system_generated", "logs")
	if err := os.MkdirAll(escapedLogs, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "brain"), 0o700); err != nil {
		t.Fatal(err)
	}
	escapedFile := filepath.Join(escapedLogs, "transcript.jsonl")
	if err := os.WriteFile(escapedFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctime := func(os.FileInfo) time.Time { return time.Unix(1_700_000_000, 0) }
	for _, bad := range []string{"", ".", "..", "../", "a/b", `a\b`} {
		got := ProbeAgyMetaFiles(dir, bad, escapedFile, escapedFile, escapedFile, ctime)
		if got.File() != nil || got.ConversationMissing() {
			t.Fatalf("ProbeAgyMetaFiles(conv=%q) unexpectedly probed outside brain/: %+v", bad, got)
		}
	}
	// Nil fileChangeTime must not panic.
	if got := ProbeAgyMetaFiles(dir, "valid-conv", escapedFile, escapedFile, escapedFile, nil); got.File() != nil {
		t.Fatalf("ProbeAgyMetaFiles(nil fileChangeTime) = %+v, want empty", got)
	}

	// Nil callbacks in Matches must return false without panicking.
	info, err := os.Stat(escapedFile)
	if err != nil {
		t.Fatal(err)
	}
	var dirs AgyMetaDirs
	for i := range dirs {
		dirs[i] = info
	}
	if dirs.Matches(dirs, nil) {
		t.Fatal("AgyMetaDirs.Matches(nil fileChangeTime) = true, want false")
	}
	mf := AgyMetaFiles{file: info, path: escapedFile}
	if mf.Matches(escapedFile, info, nil) {
		t.Fatal("AgyMetaFiles.Matches(nil sameFile) = true, want false")
	}
	if mf.Matches(escapedFile, nil, os.SameFile) {
		t.Fatal("AgyMetaFiles.Matches(nil info) = true, want false")
	}

	// Nil/zero Store and nil AgyScreenErrorBook must not panic.
	for _, st := range []*Store{nil, {}} {
		if st.Dir() != "" {
			t.Fatalf("uninitialized Store.Dir = %q, want empty", st.Dir())
		}
		if err := st.Save("k", diskindex.Meta{}, []byte("x")); err == nil {
			t.Fatal("uninitialized Store.Save returned nil error")
		}
		if _, _, ok := st.Load("k"); ok {
			t.Fatal("uninitialized Store.Load returned hit")
		}
		st.Delete("k")
	}

	var nilBook *AgyScreenErrorBook
	if !nilBook.Due("k", 1, 10) {
		t.Fatal("nil AgyScreenErrorBook.Due = false, want true")
	}
	if nilBook.Record("k", 1, false, true, AgyScreenErrorStep("c", 1, "e", time.Now()), 3, 4, 8) {
		t.Fatal("nil AgyScreenErrorBook.Record = true, want false")
	}
	if steps, ver := nilBook.Steps("k"); steps != nil || ver != 0 {
		t.Fatalf("nil AgyScreenErrorBook.Steps = (%v, %d), want (nil, 0)", steps, ver)
	}
	var ev agytranscript.AgyTurnEvidence
	if _, ver := nilBook.TurnWithScreenErrors("k", ev); ver != 0 {
		t.Fatalf("nil AgyScreenErrorBook.TurnWithScreenErrors ver = %d, want 0", ver)
	}
}

func TestRapidProbeAgyMetaFilesRejectsUnsafeConversation(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("ProbeAgyMetaFiles is unix-only")
	}
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "brain"), 0o700)
	_ = os.MkdirAll(filepath.Join(dir, ".system_generated", "logs"), 0o700)
	p := filepath.Join(dir, ".system_generated", "logs", "transcript.jsonl")
	_ = os.WriteFile(p, []byte("{}\n"), 0o600)
	ctime := func(os.FileInfo) time.Time { return time.Unix(1_700_000_000, 0) }
	rapid.Check(t, func(rt *rapid.T) {
		conv := rapid.SampledFrom([]string{"", ".", "..", "../logs", "a/b", `a\b`, "a/../b"}).Draw(rt, "conv")
		got := ProbeAgyMetaFiles(dir, conv, p, p, p, ctime)
		if got.File() != nil || got.ConversationMissing() {
			rt.Fatalf("unsafe conversation %q was not rejected: %+v", conv, got)
		}
	})
}

func makeTestStep(seq int, errText string) agytranscript.AgyStep {
	var s agytranscript.AgyStep
	s.SetSeq(seq).SetError(errText)
	return s
}

func TestWithAgyScreenErrorsDoesNotMutateCallerSlice(t *testing.T) {
	// Allocate spare capacity (cap > len), matching typical append-built cached slices.
	backing := make([]agytranscript.AgyStep, 3, 6)
	backing[0] = makeTestStep(1, "s1")
	backing[1] = makeTestStep(5, "s5")
	backing[2] = makeTestStep(10, "s10")
	before := slices.Clone(backing)

	errs := []agytranscript.AgyStep{
		makeTestStep(2, "err2"),
		makeTestStep(7, "err7"),
		makeTestStep(5, "dup5"), // occupied seq must not overwrite
	}
	merged := WithAgyScreenErrors(backing, errs)

	// Caller slice must remain completely untouched.
	for i := range before {
		if backing[i].Seq() != before[i].Seq() || backing[i].Error() != before[i].Error() {
			t.Fatalf("caller slice mutated at index %d: got (%d, %q), want (%d, %q)",
				i, backing[i].Seq(), backing[i].Error(), before[i].Seq(), before[i].Error())
		}
	}

	// Merged result must contain all original steps plus unoccupied errors in ascending seq order.
	wantSeqs := []int{1, 2, 5, 7, 10}
	if len(merged) != len(wantSeqs) {
		t.Fatalf("merged len = %d, want %d", len(merged), len(wantSeqs))
	}
	for i, wantSeq := range wantSeqs {
		if merged[i].Seq() != wantSeq {
			t.Fatalf("merged[%d].Seq = %d, want %d", i, merged[i].Seq(), wantSeq)
		}
	}
	if merged[2].Error() != "s5" {
		t.Fatalf("occupied seq 5 was overwritten: got %q, want %q", merged[2].Error(), "s5")
	}

	// Extreme signed seq values must not overflow BinarySearchFunc subtraction.
	extreme := make([]agytranscript.AgyStep, 2, 4)
	extreme[0] = makeTestStep(math.MinInt+10, "lo")
	extreme[1] = makeTestStep(math.MaxInt-10, "hi")
	extMerged := WithAgyScreenErrors(extreme, []agytranscript.AgyStep{makeTestStep(0, "mid")})
	if len(extMerged) != 3 || extMerged[0].Seq() != math.MinInt+10 || extMerged[1].Seq() != 0 || extMerged[2].Seq() != math.MaxInt-10 {
		t.Fatalf("extreme seq merge order wrong: got [%d, %d, %d]", extMerged[0].Seq(), extMerged[1].Seq(), extMerged[2].Seq())
	}
}

func TestAgyScreenErrorBookDueGapAndOverflow(t *testing.T) {
	var book AgyScreenErrorBook
	// Record an error step at math.MaxInt for inputSeq 0.
	if !book.Record("k", 0, false, true, makeTestStep(math.MaxInt, "e"), 3, 8, 8) {
		t.Fatal("Record returned false")
	}
	// With negative inputSeq, signed subtraction (math.MaxInt - (-10)) overflows negative and used to satisfy <= gap.
	if !book.Due("k", -10, 32) {
		t.Fatal("Due returned false on signed subtraction overflow")
	}
	// Non-positive gap should never suppress a due read for a new inputSeq.
	if !book.Due("k", math.MaxInt-1, 0) {
		t.Fatal("Due returned false with gap=0")
	}
	if !book.Due("k", math.MaxInt-1, -5) {
		t.Fatal("Due returned false with gap=-5")
	}
	// In-range positive gap suppresses due read.
	if book.Due("k", math.MaxInt-5, 10) {
		t.Fatal("Due returned true within gap")
	}
}

func TestRapidWithAgyScreenErrorsPreservesInputAndSorts(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		baseSeqs := rapid.SliceOfN(rapid.IntRange(-50, 50), 0, 12).Draw(rt, "baseSeqs")
		slices.Sort(baseSeqs)
		baseSeqs = slices.Compact(baseSeqs)
		extraCap := rapid.IntRange(0, 8).Draw(rt, "extraCap")

		steps := make([]agytranscript.AgyStep, len(baseSeqs), len(baseSeqs)+extraCap)
		for i, seq := range baseSeqs {
			steps[i] = makeTestStep(seq, "base")
		}
		orig := slices.Clone(steps)

		errSeqs := rapid.SliceOfN(rapid.IntRange(-50, 50), 0, 8).Draw(rt, "errSeqs")
		errs := make([]agytranscript.AgyStep, len(errSeqs))
		for i, seq := range errSeqs {
			errs[i] = makeTestStep(seq, "err")
		}

		merged := WithAgyScreenErrors(steps, errs)

		// Input slice must never be mutated.
		for i := range orig {
			if steps[i].Seq() != orig[i].Seq() || steps[i].Error() != orig[i].Error() {
				rt.Fatalf("input slice mutated at %d", i)
			}
		}
		// Output must be strictly sorted and preserve existing base steps on collision.
		for i := 1; i < len(merged); i++ {
			if merged[i-1].Seq() >= merged[i].Seq() {
				rt.Fatalf("merged not strictly sorted at %d: %d >= %d", i, merged[i-1].Seq(), merged[i].Seq())
			}
		}
		seen := make(map[int]string, len(merged))
		for _, s := range merged {
			seen[s.Seq()] = s.Error()
		}
		for _, seq := range baseSeqs {
			if seen[seq] != "base" {
				rt.Fatalf("base step at seq %d missing or overwritten: %q", seq, seen[seq])
			}
		}
		for _, seq := range errSeqs {
			if _, ok := seen[seq]; !ok {
				rt.Fatalf("err step at seq %d missing from merged", seq)
			}
		}
	})
}
