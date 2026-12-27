package usagezst_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/node/usagezst/zsttest"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/tokenuse/usageparse"
)

func scanLines(r io.Reader, fn func([]byte) bool) int64 {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	var total int64
	for sc.Scan() {
		b := sc.Bytes()
		total += int64(len(b)) + 1
		if !fn(bytes.TrimSpace(b)) {
			break
		}
	}
	return total
}

func TestFirstCwd(t *testing.T) {
	for in, want := range map[string]string{
		`{"type":"mode"}` + "\n" + `{"parentUuid":null,"cwd":"/Users/me/code/app","message":{"content":"cd /tmp && \"cwd\":\"/x\""}}`: "/Users/me/code/app",
		`{"type":"session_meta","payload":{"id":"t","cwd":"/work/a \"quoted\" dir","originator":"codex"}}`:                            `/work/a "quoted" dir`,
		`{"type":"session","id":"s","cwd":"/srv/pi"}`:                                                                                 "/srv/pi",
		`{"message":{"content":"he said \"cwd\":\"/no\""}}`:                                                                           "",
		`{"cwd":"/cut-of`: "",
	} {
		if got := usagezst.FirstCwd([]byte(in)); got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
}

func TestReadHeadAndHeadCwdStepBounded(t *testing.T) {
	dir := t.TempDir()
	ts := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	workDir := "/work/step-bounded"
	body := fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"instructions":%q,"cwd":%q}}`+"\n",
		ts.Format(time.RFC3339Nano), strings.Repeat("p", 80<<10), workDir)
	p := filepath.Join(dir, "rollout-head.jsonl.zst")
	if err := os.WriteFile(p, zsttest.Encode(t, body), 0o600); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64<<10)
	gotTS, gotCwd := usagezst.ReadHead(context.Background(), p, os.Open, buf, nil, nil)
	if !gotTS.Equal(ts) {
		t.Fatalf("ReadHead ts = %v, want %v", gotTS, ts)
	}
	if gotCwd != "" {
		t.Fatalf("expected cwd past 64 KiB head to be empty, got %q", gotCwd)
	}
	if cwd := usagezst.HeadCwd(p, os.Open, 256<<10); cwd != workDir {
		t.Fatalf("HeadCwd = %q, want %q", cwd, workDir)
	}
}

func TestBackfillStateSinglePassBudgetAndCancel(t *testing.T) {
	dir := t.TempDir()
	w1 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	w2 := w1.Add(7 * 24 * time.Hour)
	w3 := w2.Add(7 * 24 * time.Hour)
	horizon := w3.Add(7 * 24 * time.Hour)

	var sb strings.Builder
	fmt.Fprintf(&sb, `{"timestamp":%q,"type":"turn_context","payload":{"model":"gpt-6-codex"}}`+"\n", w1.Add(time.Hour).Format(time.RFC3339Nano))
	for i, at := range []time.Time{w1.Add(time.Hour), w2.Add(time.Hour), w3.Add(time.Hour)} {
		sb.WriteString(zsttest.TokenCountLine(at, int64((i+1)*1000), 100, 50, int64((i+1)*10)))
	}
	p := filepath.Join(dir, "rollout-multi.jsonl.zst")
	if err := os.WriteFile(p, zsttest.Encode(t, sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}

	var opens atomic.Int64
	open := func(name string) (*os.File, error) {
		opens.Add(1)
		return os.Open(name)
	}
	runWeeks := func(limit int) ([]int64, *usagezst.BackfillState, *usagezst.BackfillBudget) {
		budget := usagezst.NewBackfillBudget(limit)
		state := usagezst.NewBackfillState(budget)
		if _, ok := state.CachedDir(); ok {
			t.Fatal("fresh BackfillState unexpectedly had cached dir")
		}
		state.SetDir("~/repo")
		var outputs []int64
		for _, span := range [][2]time.Time{{w1, w2}, {w2, w3}, {w3, horizon}} {
			parser := usageparse.CodexParser(tokenuse.Codex)
			if _, err := state.ScanSlice(context.Background(), p, st.Size(), open, nil, scanLines, parser.Line, func(r tokenuse.Record) {
				recTime := time.Unix(0, r.TimeNanos).UTC()
				if !recTime.Before(span[0]) && recTime.Before(span[1]) {
					outputs = append(outputs, r.Tokens.Output)
				}
			}, span[0], span[1], horizon, 50); err != nil {
				t.Fatal(err)
			}
		}
		return outputs, state, budget
	}

	outputs, state, budget := runWeeks(100)
	if opens.Load() != 1 {
		t.Fatalf("opens across 3 weeks = %d, want 1", opens.Load())
	}
	if len(outputs) != 3 || outputs[0] != 10 || outputs[1] != 20 || outputs[2] != 30 {
		t.Fatalf("outputs = %v, want [10 20 30]", outputs)
	}
	if dir, ok := state.CachedDir(); !ok || dir != "~/repo" {
		t.Fatalf("CachedDir = (%q, %v), want (~/repo, true)", dir, ok)
	}
	if budget.Used() != 0 {
		t.Fatalf("budget.Used() after draining all weeks = %d, want 0", budget.Used())
	}

	// Budget exhaustion degrades cleanly and preserves exact totals across all weeks.
	opens.Store(0)
	fallbackOut, _, fallbackBudget := runWeeks(1)
	if len(fallbackOut) != 3 || fallbackOut[0] != 10 || fallbackOut[1] != 20 || fallbackOut[2] != 30 || fallbackBudget.Used() != 0 {
		t.Fatalf("budget fallback outputs=%v used=%d", fallbackOut, fallbackBudget.Used())
	}

	// Cancelled ctx never marks BackfillState scanned.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelState := usagezst.NewBackfillState(usagezst.NewBackfillBudget(100))
	parser := usageparse.CodexParser(tokenuse.Codex)
	if _, err := cancelState.ScanSlice(cancelledCtx, p, st.Size(), open, nil, scanLines, parser.Line, func(tokenuse.Record) {}, w1, w2, horizon, 50); err == nil || cancelState.Scanned() {
		t.Fatalf("cancelled ScanSlice err=%v scanned=%v", err, cancelState.Scanned())
	}
}

func TestStreamLiveStampCaching(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC().Truncate(time.Minute)
	p := filepath.Join(dir, "rollout-live.jsonl.zst")
	zsttest.WriteRollout(t, p, zsttest.SyntheticCodexRollout("019b7000-0000-7000-8000-000000000001", "/work/app", now, "gpt-6-codex", 2, time.Second), true, now)

	var opens atomic.Int64
	open := func(name string) (*os.File, error) {
		opens.Add(1)
		return os.Open(name)
	}
	var stamp usagezst.LiveStamp
	scan := func() int {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if stamp.Unchanged(st.Size(), st.ModTime()) {
			return 0
		}
		parser := usageparse.CodexParser(tokenuse.Codex)
		var reqs int
		_, ok := usagezst.StreamLive(p, st.Size(), open, func(r io.Reader, fn func([]byte)) int64 {
			return scanLines(r, func(b []byte) bool { fn(b); return true })
		}, func(line []byte) {
			if _, ok := parser.Line(line); ok {
				reqs++
			}
		})
		if !ok {
			t.Fatal("StreamLive failed on valid .zst")
		}
		stamp.Mark(st.Size(), st.ModTime())
		return reqs
	}

	if got := scan(); got != 2 || opens.Load() != 1 {
		t.Fatalf("initial scan reqs=%d opens=%d, want 2/1", got, opens.Load())
	}
	opens.Store(0)
	for range 4 {
		if got := scan(); got != 0 {
			t.Fatalf("unchanged tick emitted %d reqs", got)
		}
	}
	if opens.Load() != 0 {
		t.Fatalf("unchanged .zst reopened %d times, want 0", opens.Load())
	}
	zsttest.WriteRollout(t, p, zsttest.SyntheticCodexRollout("019b7000-0000-7000-8000-000000000001", "/work/app", now, "gpt-6-codex", 3, time.Second), true, now.Add(time.Second))
	if got := scan(); got != 3 || opens.Load() != 1 {
		t.Fatalf("updated scan reqs=%d opens=%d, want 3/1", got, opens.Load())
	}
}

func TestWindowCapDecompressionLimitAndPoolRecovery(t *testing.T) {
	dir := t.TempDir()
	// Valid RFC 8878 frame requesting a 64 MiB window (> MaxWindow 32 MiB).
	bigWindow := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x80, 0x01, 0x00, 0x00}
	bigPath := filepath.Join(dir, "rollout-big-window.jsonl.zst")
	if err := os.WriteFile(bigPath, bigWindow, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	r, closeR, err := usagezst.OpenFile(f)
	if err != nil {
		f.Close()
		t.Fatalf("OpenFile: %v", err)
	}
	_, readErr := io.ReadAll(r)
	closeR()
	f.Close()
	if !errors.Is(readErr, zstd.ErrWindowSizeExceeded) && !errors.Is(readErr, zstd.ErrDecoderSizeExceeded) {
		t.Fatalf("oversized window err = %v, want ErrWindowSizeExceeded or ErrDecoderSizeExceeded", readErr)
	}

	// Decompression bomb hits ErrLimitExceeded and does NOT mark BackfillState scanned.
	t.Cleanup(usagezst.SetLimitsForTest(16<<10, 2, 0))
	start := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	bombPath := filepath.Join(dir, "rollout-bomb.jsonl.zst")
	zsttest.WriteRollout(t, bombPath, zsttest.BombRollout("019b8000-0000-7000-8000-000000000001", "/work/ok", start, 128<<10), true, time.Time{})
	st, _ := os.Stat(bombPath)
	state := usagezst.NewBackfillState(usagezst.NewBackfillBudget(10))
	end := start.Add(7 * 24 * time.Hour)
	parser := usageparse.CodexParser(tokenuse.Codex)
	if _, err := state.ScanSlice(context.Background(), bombPath, st.Size(), os.Open, nil, scanLines, parser.Line, func(tokenuse.Record) {}, start, end, end, 50); !errors.Is(err, usagezst.ErrLimitExceeded) {
		t.Fatalf("bomb ScanSlice err = %v, want ErrLimitExceeded", err)
	}
	if state.Scanned() {
		t.Fatal("bomb ScanSlice marked state scanned")
	}

	// Pool recovers cleanly for a valid .jsonl.zst immediately afterwards.
	validPath := filepath.Join(dir, "rollout-ok.jsonl.zst")
	validLine := `{"timestamp":"2026-02-03T04:05:06Z","type":"session_meta","payload":{"cwd":"/work/ok"}}` + "\n"
	if err := os.WriteFile(validPath, zsttest.Encode(t, validLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if cwd := usagezst.HeadCwd(validPath, os.Open, 64<<10); cwd != "/work/ok" {
		t.Fatalf("HeadCwd after errors = %q, want /work/ok", cwd)
	}
}

func TestStartOffsetFromLongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	oldTS := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	cutoff := oldTS.Add(24 * time.Hour)
	newTS := cutoff.Add(time.Hour)
	var b strings.Builder
	// Prefix with old records.
	for range 20 {
		b.WriteString(`{"timestamp":"` + oldTS.Format(time.RFC3339) + `","type":"response_item","payload":{"text":"` + strings.Repeat("a", 64<<10) + `"}}` + "\n")
	}
	// A >512 KiB line (larger than StartOffsetFrom's 256 KiB probe window) right around the step-back boundary.
	b.WriteString(`{"timestamp":"` + oldTS.Add(time.Hour).Format(time.RFC3339) + `","type":"response_item","payload":{"blob":"` + strings.Repeat("b", 600<<10) + `"}}` + "\n")
	afterBig := int64(b.Len())
	b.WriteString(`{"timestamp":"` + oldTS.Add(2*time.Hour).Format(time.RFC3339) + `","type":"event_msg","payload":{"type":"token_count"}}` + "\n")
	for range 10 {
		b.WriteString(`{"timestamp":"` + newTS.Format(time.RFC3339) + `","type":"response_item","payload":{"text":"` + strings.Repeat("c", 64<<10) + `"}}` + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	off, probed := usagezst.StartOffsetFrom(path, st.Size(), cutoff, 256<<10)
	if off <= 0 || off > afterBig {
		t.Fatalf("StartOffsetFrom = (%d, probed=%d), want > 0 and <= %d", off, probed, afterBig)
	}
}

func TestScanSliceDoesNotLeakOutOfSliceMoreRecords(t *testing.T) {
	dir := t.TempDir()
	w1 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	w2 := w1.Add(7 * 24 * time.Hour)
	w3 := w2.Add(7 * 24 * time.Hour)
	w4 := w3.Add(7 * 24 * time.Hour)

	type syntheticLine struct {
		ts   time.Time
		more bool
		out  int64
	}
	lines := []syntheticLine{
		{ts: w1.Add(time.Hour), out: 10},
		{more: true, out: 11},
		{ts: w2.Add(time.Hour), out: 20},
		{more: true, out: 21},
		{more: true, out: 22},
		{ts: w3.Add(time.Hour), out: 30},
		{more: true, out: 31},
	}
	var sb strings.Builder
	for i, l := range lines {
		if l.more {
			fmt.Fprintf(&sb, "M:%d:%d\n", i, l.out)
		} else {
			fmt.Fprintf(&sb, `{"timestamp":%q,"idx":%d,"out":%d}`+"\n", l.ts.Format(time.RFC3339Nano), i, l.out)
		}
	}
	p := filepath.Join(dir, "more-leak.jsonl.zst")
	if err := os.WriteFile(p, zsttest.Encode(t, sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	parseSynthetic := func(b []byte) (tokenuse.Record, bool) {
		s := string(b)
		r := tokenuse.NewRecord()
		if strings.HasPrefix(s, "M:") {
			parts := strings.Split(s, ":")
			out, _ := strconv.ParseInt(parts[2], 10, 64)
			r.More = true
			r.Output = out
			return r, true
		}
		ts := usagezst.FirstTime(b)
		if ts.IsZero() {
			return r, false
		}
		_, after, ok := strings.Cut(s, `"out":`)
		if !ok {
			return r, false
		}
		out, _ := strconv.ParseInt(strings.TrimSuffix(after, "}"), 10, 64)
		r.TimeNanos = ts.UnixNano()
		r.Output = out
		return r, true
	}

	// Case 1: horizon = w3; w3's base record is beyond horizon and its More must not leak into [w1, w2).
	t.Run("beyond_horizon", func(t *testing.T) {
		budget := usagezst.NewBackfillBudget(100)
		state := usagezst.NewBackfillState(budget)
		var gotW1 []int64
		if _, err := state.ScanSlice(context.Background(), p, st.Size(), os.Open, nil, scanLines, parseSynthetic, func(r tokenuse.Record) {
			gotW1 = append(gotW1, r.Output)
		}, w1, w2, w3, 50); err != nil {
			t.Fatal(err)
		}
		if want := []int64{10, 11}; !slices.Equal(gotW1, want) {
			t.Fatalf("w1 emitted %v, want %v", gotW1, want)
		}
		var gotW2 []int64
		if _, err := state.ScanSlice(context.Background(), p, st.Size(), os.Open, nil, scanLines, parseSynthetic, func(r tokenuse.Record) {
			gotW2 = append(gotW2, r.Output)
		}, w2, w3, w3, 50); err != nil {
			t.Fatal(err)
		}
		if want := []int64{20, 21, 22}; !slices.Equal(gotW2, want) {
			t.Fatalf("w2 emitted %v, want %v", gotW2, want)
		}
		if budget.Used() != 0 {
			t.Fatalf("budget.Used() = %d, want 0", budget.Used())
		}
	})

	// Case 2: non-caching single slice (end == horizon) must not emit w2/w3 More continuations into [w1, w2).
	t.Run("non_caching", func(t *testing.T) {
		var gotW1 []int64
		if _, err := (*usagezst.BackfillState)(nil).ScanSlice(context.Background(), p, st.Size(), os.Open, nil, scanLines, parseSynthetic, func(r tokenuse.Record) {
			gotW1 = append(gotW1, r.Output)
		}, w1, w2, w2, 50); err != nil {
			t.Fatal(err)
		}
		if want := []int64{10, 11}; !slices.Equal(gotW1, want) {
			t.Fatalf("non-caching w1 emitted %v, want %v", gotW1, want)
		}
	})

	// Case 3: budget overflow on a stashed More record (limit=1 fits w2 base, overflows on first w2 More)
	// must not emit the second w2 More or w3 More into [w1, w2), and must release budget cleanly.
	t.Run("budget_overflow_on_more", func(t *testing.T) {
		budget := usagezst.NewBackfillBudget(1)
		state := usagezst.NewBackfillState(budget)
		var gotW1 []int64
		if _, err := state.ScanSlice(context.Background(), p, st.Size(), os.Open, nil, scanLines, parseSynthetic, func(r tokenuse.Record) {
			gotW1 = append(gotW1, r.Output)
		}, w1, w2, w4, 50); err != nil {
			t.Fatal(err)
		}
		if want := []int64{10, 11}; !slices.Equal(gotW1, want) {
			t.Fatalf("overflow w1 emitted %v, want %v", gotW1, want)
		}
		if budget.Used() != 0 {
			t.Fatalf("budget.Used() after overflow = %d, want 0", budget.Used())
		}
	})
}

func TestScanSliceBudgetAccountingRescanCancelAndHorizon(t *testing.T) {
	dir := t.TempDir()
	w1 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	w2 := w1.Add(7 * 24 * time.Hour)
	w3 := w2.Add(7 * 24 * time.Hour)
	w4 := w3.Add(7 * 24 * time.Hour)

	var sb strings.Builder
	fmt.Fprintf(&sb, `{"timestamp":%q,"type":"turn_context","payload":{"model":"gpt-6-codex"}}`+"\n", w1.Add(time.Hour).Format(time.RFC3339Nano))
	for i, at := range []time.Time{w1.Add(time.Hour), w2.Add(time.Hour), w2.Add(2 * time.Hour), w3.Add(time.Hour)} {
		sb.WriteString(zsttest.TokenCountLine(at, int64((i+1)*1000), 100, 50, int64((i+1)*10)))
	}
	p := filepath.Join(dir, "accounting.jsonl.zst")
	if err := os.WriteFile(p, zsttest.Encode(t, sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}

	// Re-scanning an already-scanned state with an earlier start must release old pending slots from budget.
	t.Run("rescan_releases_budget", func(t *testing.T) {
		budget := usagezst.NewBackfillBudget(10)
		state := usagezst.NewBackfillState(budget)
		parser := usageparse.CodexParser(tokenuse.Codex)
		if _, err := state.ScanSlice(context.Background(), p, st.Size(), os.Open, nil, scanLines, parser.Line, func(tokenuse.Record) {}, w1, w2, w4, 50); err != nil {
			t.Fatal(err)
		}
		if budget.Used() != 3 {
			t.Fatalf("after first scan budget.Used() = %d, want 3", budget.Used())
		}
		// Rewind to w1 again: old 3 stashed entries must be freed rather than accumulated to 6.
		parser2 := usageparse.CodexParser(tokenuse.Codex)
		if _, err := state.ScanSlice(context.Background(), p, st.Size(), os.Open, nil, scanLines, parser2.Line, func(tokenuse.Record) {}, w1, w2, w4, 50); err != nil {
			t.Fatal(err)
		}
		if budget.Used() != 3 {
			t.Fatalf("after rescan budget.Used() = %d, want 3", budget.Used())
		}
	})

	// Mid-replay cancellation trims already-emitted entries and releases their budget slots.
	t.Run("mid_replay_cancel", func(t *testing.T) {
		budget := usagezst.NewBackfillBudget(10)
		state := usagezst.NewBackfillState(budget)
		parser := usageparse.CodexParser(tokenuse.Codex)
		if _, err := state.ScanSlice(context.Background(), p, st.Size(), os.Open, nil, scanLines, parser.Line, func(tokenuse.Record) {}, w1, w2, w4, 50); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		var emitted int
		_, err := state.ScanSlice(ctx, p, st.Size(), os.Open, nil, scanLines, parser.Line, func(tokenuse.Record) {
			emitted++
			cancel()
		}, w2, w3, w4, 50)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("mid-replay err = %v, want context.Canceled", err)
		}
		if emitted != 1 {
			t.Fatalf("emitted = %d, want 1", emitted)
		}
		if budget.Used() != 2 {
			t.Fatalf("budget.Used() after mid-replay cancel = %d, want 2", budget.Used())
		}
	})

	// Skipping a week during replay must drop [w2, w3) entries instead of emitting them into [w3, w4).
	t.Run("skipped_week_replay", func(t *testing.T) {
		budget := usagezst.NewBackfillBudget(10)
		state := usagezst.NewBackfillState(budget)
		parser := usageparse.CodexParser(tokenuse.Codex)
		if _, err := state.ScanSlice(context.Background(), p, st.Size(), os.Open, nil, scanLines, parser.Line, func(tokenuse.Record) {}, w1, w2, w4, 50); err != nil {
			t.Fatal(err)
		}
		var gotW3 []int64
		if _, err := state.ScanSlice(context.Background(), p, st.Size(), os.Open, nil, scanLines, parser.Line, func(r tokenuse.Record) {
			gotW3 = append(gotW3, r.Output)
		}, w3, w4, w4, 50); err != nil {
			t.Fatal(err)
		}
		if want := []int64{40}; !slices.Equal(gotW3, want) {
			t.Fatalf("skipped-week w3 emitted %v, want %v", gotW3, want)
		}
		if budget.Used() != 0 {
			t.Fatalf("budget.Used() = %d, want 0", budget.Used())
		}
	})

	// Scanning beyond the prior scan's horizon (including end == horizon) must re-read disk instead of returning empty.
	t.Run("beyond_previous_horizon_rescan", func(t *testing.T) {
		budget := usagezst.NewBackfillBudget(10)
		state := usagezst.NewBackfillState(budget)
		parser1 := usageparse.CodexParser(tokenuse.Codex)
		if _, err := state.ScanSlice(context.Background(), p, st.Size(), os.Open, nil, scanLines, parser1.Line, func(tokenuse.Record) {}, w1, w2, w2, 50); err != nil {
			t.Fatal(err)
		}
		var gotW2 []int64
		parser2 := usageparse.CodexParser(tokenuse.Codex)
		if _, err := state.ScanSlice(context.Background(), p, st.Size(), os.Open, nil, scanLines, parser2.Line, func(r tokenuse.Record) {
			if !time.Unix(0, r.TimeNanos).UTC().Before(w2) {
				gotW2 = append(gotW2, r.Output)
			}
		}, w2, w3, w3, 50); err != nil {
			t.Fatal(err)
		}
		if want := []int64{20, 30}; !slices.Equal(gotW2, want) {
			t.Fatalf("beyond-horizon w2 emitted %v, want %v", gotW2, want)
		}
	})
}

func TestLimitReaderSaturatesMaxInt64(t *testing.T) {
	lr := usagezst.LimitReader(strings.NewReader("hello"), math.MaxInt64)
	if lr.N <= 0 {
		t.Fatalf("LimitReader(..., math.MaxInt64).N = %d, want > 0", lr.N)
	}
	got, err := io.ReadAll(lr)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("ReadAll = %q, want %q", got, "hello")
	}
}

func TestHeadCwdAndReadHeadNonPositiveBounds(t *testing.T) {
	dir := t.TempDir()
	line := `{"timestamp":"2026-02-03T04:05:06Z","cwd":"/work/ok"}` + "\n"
	plain := filepath.Join(dir, "rollout.jsonl")
	zstPath := filepath.Join(dir, "rollout.jsonl.zst")
	if err := os.WriteFile(plain, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zstPath, zsttest.Encode(t, line), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{plain, zstPath} {
		for _, limit := range []int{-10, -1, 0} {
			if got := usagezst.HeadCwd(p, os.Open, limit); got != "" {
				t.Fatalf("HeadCwd(%q, %d) = %q, want empty", p, limit, got)
			}
		}
	}
	var opens atomic.Int64
	open := func(name string) (*os.File, error) {
		opens.Add(1)
		return os.Open(name)
	}
	if ts, cwd := usagezst.ReadHead(context.Background(), zstPath, open, nil, nil, nil); !ts.IsZero() || cwd != "" || opens.Load() != 0 {
		t.Fatalf("ReadHead(empty buf) = (%v, %q, opens=%d), want zero/empty/0", ts, cwd, opens.Load())
	}
}

func TestStartOffsetFromNonPositiveSmall(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "rollout.jsonl")
	if err := os.WriteFile(plain, []byte(`{"timestamp":"2026-02-03T04:05:06Z"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(plain)
	if err != nil {
		t.Fatal(err)
	}
	cutoff := time.Date(2026, 2, 4, 0, 0, 0, 0, time.UTC)
	for _, small := range []int64{-100, -1, 0} {
		off, probed := usagezst.StartOffsetFrom(plain, st.Size(), cutoff, small)
		if off != 0 || probed != 0 {
			t.Fatalf("StartOffsetFrom(..., small=%d) = (%d, %d), want (0, 0)", small, off, probed)
		}
	}
}

func TestRapidScanSliceMatchesOracleAndPreservesBudget(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
		const week = 7 * 24 * time.Hour
		nRecs := rapid.IntRange(1, 20).Draw(rt, "nRecs")
		type ev struct {
			week int
			more bool
			id   int64
		}
		var events []ev
		curWeek := 0
		for i := range nRecs {
			isMore := i > 0 && rapid.Bool().Draw(rt, "more")
			if !isMore {
				curWeek = min(3, curWeek+rapid.IntRange(0, 1).Draw(rt, "stepWeek"))
			}
			events = append(events, ev{week: curWeek, more: isMore, id: int64(i + 1)})
		}
		var sb strings.Builder
		for _, e := range events {
			if e.more {
				fmt.Fprintf(&sb, "M:%d\n", e.id)
			} else {
				ts := base.Add(time.Duration(e.week)*week + time.Duration(e.id)*time.Minute)
				fmt.Fprintf(&sb, `{"timestamp":%q,"id":%d}`+"\n", ts.Format(time.RFC3339Nano), e.id)
			}
		}
		p := filepath.Join(t.TempDir(), "rapid.jsonl.zst")
		if err := os.WriteFile(p, zsttest.Encode(t, sb.String()), 0o600); err != nil {
			rt.Fatal(err)
		}
		st, err := os.Stat(p)
		if err != nil {
			rt.Fatal(err)
		}
		parseEv := func(b []byte) (tokenuse.Record, bool) {
			s := string(b)
			r := tokenuse.NewRecord()
			if strings.HasPrefix(s, "M:") {
				id, _ := strconv.ParseInt(strings.TrimPrefix(s, "M:"), 10, 64)
				r.More = true
				r.Output = id
				return r, true
			}
			ts := usagezst.FirstTime(b)
			if ts.IsZero() {
				return r, false
			}
			_, after, _ := strings.Cut(s, `"id":`)
			id, _ := strconv.ParseInt(strings.TrimSuffix(after, "}"), 10, 64)
			r.TimeNanos = ts.UnixNano()
			r.Output = id
			return r, true
		}

		budgetLimit := rapid.IntRange(0, 12).Draw(rt, "budgetLimit")
		horizonWeeks := rapid.IntRange(1, 4).Draw(rt, "horizonWeeks")
		budget := usagezst.NewBackfillBudget(budgetLimit)
		state := usagezst.NewBackfillState(budget)

		// Exercise forward weeks (possibly skipping one) plus an optional rewind.
		schedule := []int{0, 1, 2, 3}
		if rapid.Bool().Draw(rt, "skipW1") {
			schedule = []int{0, 2, 3}
		}
		if rapid.Bool().Draw(rt, "rewind") {
			schedule = append(schedule, 0, 1, 2, 3)
		}
		horizon := base.Add(time.Duration(horizonWeeks) * week)
		for _, w := range schedule {
			wStart := base.Add(time.Duration(w) * week)
			wEnd := wStart.Add(week)
			var got []int64
			var keepMore bool
			if _, err := state.ScanSlice(context.Background(), p, st.Size(), os.Open, nil, scanLines, parseEv, func(r tokenuse.Record) {
				if !r.More {
					keepMore = !time.Unix(0, r.TimeNanos).UTC().Before(wStart)
					if keepMore {
						got = append(got, r.Output)
					}
				} else if keepMore {
					got = append(got, r.Output)
				}
			}, wStart, wEnd, horizon, 50); err != nil {
				rt.Fatal(err)
			}
			var want []int64
			for _, e := range events {
				if e.week == w {
					want = append(want, e.id)
				}
			}
			if !slices.Equal(got, want) {
				rt.Fatalf("week %d (budget=%d horizon=%d): got %v, want %v", w, budgetLimit, horizonWeeks, got, want)
			}
			if budget.Used() < 0 || budget.Used() > budgetLimit {
				rt.Fatalf("budget.Used() = %d out of [0, %d]", budget.Used(), budgetLimit)
			}
		}
		if budget.Used() != 0 {
			rt.Fatalf("final budget.Used() = %d, want 0", budget.Used())
		}
	})
}

func TestFirstTimeAndFirstCwdScanPastInvalidOrEmptyMatches(t *testing.T) {
	wantTS := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	tsInput := `{"timestamp":"","note":"example"}` + "\n" +
		`{"timestamp":"not-a-timestamp","created_at":"bad"}` + "\n" +
		`{"timestamp":"2026-02-03T04:05:06Z"}` + "\n"
	if got := usagezst.FirstTime([]byte(tsInput)); !got.Equal(wantTS) {
		t.Fatalf("FirstTime = %v, want %v", got, wantTS)
	}

	cwdInput := `{"cwd":"","type":"init"}` + "\n" +
		`{"cwd":"/work/real-project"}` + "\n"
	if got := usagezst.FirstCwd([]byte(cwdInput)); got != "/work/real-project" {
		t.Fatalf("FirstCwd = %q, want /work/real-project", got)
	}

	// Still ignore escaped quotes inside string content before a real cwd.
	escapedThenReal := `{"msg":"\"cwd\":\"/fake\""}` + "\n" + `{"cwd":"/work/ok"}` + "\n"
	if got := usagezst.FirstCwd([]byte(escapedThenReal)); got != "/work/ok" {
		t.Fatalf("FirstCwd(escapedThenReal) = %q, want /work/ok", got)
	}
}

func TestStartOffsetFromReReadsLongTruncatedProbeLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-tail-ts.jsonl")
	oldTS := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	cutoff := oldTS.Add(24 * time.Hour)
	newTS := cutoff.Add(time.Hour)

	// Build a file where the first step-back (size - small) lands inside a prefix line,
	// its first '\n' leaves >= 256 bytes of the next line in the 256 KiB probe chunk,
	// and that next line's "timestamp" appears AFTER the chunk boundary (at ~2000 bytes).
	var b strings.Builder
	// Old prefix (~600 KiB)
	for range 6 {
		b.WriteString(`{"timestamp":"` + oldTS.Format(time.RFC3339) + `","pad":"` + strings.Repeat("a", 100<<10) + `"}` + "\n")
	}
	// Construct a line whose '\n' precedes a 4 KiB line with "timestamp" at the end.
	// Position the '\n' about 512 bytes before the end of the 256 KiB chunk read at size - 256 KiB.
	const small = 256 << 10
	// After this target line, add a small tail of new records so size - small falls inside the preceding line.
	padBeforeNL := strings.Repeat("p", small-512)
	b.WriteString(`{"pad":"` + padBeforeNL + `"}` + "\n")
	wantOff := int64(b.Len())
	b.WriteString(`{"payload":"` + strings.Repeat("x", 4096) + `","timestamp":"` + oldTS.Add(time.Hour).Format(time.RFC3339) + `"}` + "\n")
	// Add remaining bytes so (size - small) lands right inside the padBeforeNL line, ~512 bytes from its '\n'.
	// Specifically: size - small = wantOff - (small - 512) => size = wantOff + 512.
	// Wait: after wantOff we already wrote ~4150 bytes (> 512), so size - small = wantOff + 4150 - small,
	// meaning the 256 KiB read starting at (size - small) spans [size-small, size), and ends right at EOF.
	// To make the 256 KiB read end ~512 bytes INTO the 4 KiB target line (cutting off its trailing timestamp!),
	// we need size > (size - small) + 256 KiB, i.e., step = small = 512 KiB while buf = 256 KiB!
	// Let's write ~260 KiB of new records after the 4 KiB line and use small = 512 KiB.
	for range 4 {
		b.WriteString(`{"timestamp":"` + newTS.Format(time.RFC3339) + `","pad":"` + strings.Repeat("n", 64<<10) + `"}` + "\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Choose small so pos = size - small is (wantOff - (256<<10 - 512)), so the 256 KiB read
	// ends exactly 512 bytes into the 4 KiB line at wantOff (cutting off its trailing timestamp!).
	probeSmall := st.Size() - (wantOff - (256<<10 - 512))
	off, _ := usagezst.StartOffsetFrom(path, st.Size(), cutoff, probeSmall)
	if off != wantOff {
		t.Fatalf("StartOffsetFrom = %d, want %d (missed timestamp past truncated 256 KiB probe window)", off, wantOff)
	}
}

func TestNilFileAndCallbackGuards(t *testing.T) {
	if _, _, err := usagezst.OpenFile(nil); err == nil {
		t.Fatal("OpenFile(nil) returned nil error, want error")
	}
	if n, ok := usagezst.StreamLive("x.zst", 10, nil, nil, nil); n != 0 || ok {
		t.Fatalf("StreamLive(nil) = (%d, %v), want (0, false)", n, ok)
	}
	if got := usagezst.HeadCwd("x.zst", nil, 64); got != "" {
		t.Fatalf("HeadCwd(nil) = %q, want empty", got)
	}
	if ts, cwd := usagezst.ReadHead(context.Background(), "x.zst", nil, make([]byte, 64), nil, nil); !ts.IsZero() || cwd != "" {
		t.Fatalf("ReadHead(nil) = (%v, %q), want zero", ts, cwd)
	}
}
