package budget

import (
	"math"
	"math/bits"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

func writeTruncatedFile(t *testing.T, path string, size int64) {
	t.Helper()
	fh, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cerr := fh.Close(); cerr != nil {
			t.Errorf("close %s: %v", path, cerr)
		}
	}()
	if err := fh.Truncate(size); err != nil {
		t.Fatal(err)
	}
}

func TestBudgetStatusOverflowDoesNotWrapOrSuppressAlerts(t *testing.T) {
	now := nowAt("2026-11-13 12:00")
	ts := nowAt("2026-11-13 09:00").Unix()
	st := &store.State{Format: 2, Days: []store.Day{{
		Date:    "2026-11-13",
		Machine: "m-a",
		Buckets: []store.Bucket{
			{Minute: ts, Model: "alpha", Input: math.MaxInt64 - 10},
			{Minute: ts + 60, Model: "alpha", Input: 100},
		},
	}}}

	f := Open("")
	if err := f.Set(Budget{Span: Daily, Model: "alpha", Limit: 1000}); err != nil {
		t.Fatal(err)
	}
	statuses, err := f.Statuses(st, now, loc)
	if err != nil || len(statuses) != 1 {
		t.Fatalf("Statuses: %+v, %v", statuses, err)
	}
	if statuses[0].Used != math.MaxInt64 {
		t.Fatalf("overflowed Used = %d, want saturated MaxInt64", statuses[0].Used)
	}
	if statuses[0].Balance != nil {
		t.Fatalf("overflowed Balance = %+v, want nil", statuses[0].Balance)
	}
	if statuses[0].Ratio < 1.0 {
		t.Fatalf("overflowed Ratio = %v, want >= 1.0", statuses[0].Ratio)
	}

	notes, err := f.Alerts(st, now, loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || notes[0].Key != "budget:day:alpha:100" {
		t.Fatalf("overflowed usage suppressed 100%% alert: got %+v", notes)
	}
}

func TestBudgetAlertsExactThresholdsNearInt64Boundary(t *testing.T) {
	now := nowAt("2026-11-13 12:00")
	ts := nowAt("2026-11-13 09:00").Unix()

	// 1 token below a >2^53 limit: float64 ratio rounds to 1.0, must only fire 80% warning, not 100% reached.
	f1 := Open("")
	if err := f1.Set(Budget{Span: Daily, Model: "alpha", Limit: (1 << 53) + 1}); err != nil {
		t.Fatal(err)
	}
	stBelowLimit := &store.State{Format: 2, Days: []store.Day{{
		Date:    "2026-11-13",
		Machine: "m-a",
		Buckets: []store.Bucket{{Minute: ts, Model: "alpha", Input: 1 << 53}},
	}}}
	notes, err := f1.Alerts(stBelowLimit, now, loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || notes[0].Key != "budget:day:alpha:80" {
		t.Fatalf("1 token below limit fired wrong alert: %+v, want budget:day:alpha:80", notes)
	}

	// Strictly below 80% of a >2^53 limit: 5*7205759403792794 < 4*9007199254740993, float64 rounds to 0.8.
	f2 := Open("")
	if err := f2.Set(Budget{Span: Daily, Model: "alpha", Limit: 9007199254740993}); err != nil {
		t.Fatal(err)
	}
	stBelowWarn := &store.State{Format: 2, Days: []store.Day{{
		Date:    "2026-11-13",
		Machine: "m-a",
		Buckets: []store.Bucket{{Minute: ts, Model: "alpha", Input: 7205759403792794}},
	}}}
	notes, err = f2.Alerts(stBelowWarn, now, loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 0 {
		t.Fatalf("strictly below 80%% fired false warning: %+v", notes)
	}
}

func TestSpikesMidnightDSTWindowAndFallBackHour(t *testing.T) {
	t.Run("midnight spring-forward does not include eighth prior day", func(t *testing.T) {
		havana, err := time.LoadLocation("America/Havana")
		if err != nil {
			t.Fatal(err)
		}
		// 2024-03-10 skips 00:00..00:59 in America/Havana. Seven days later at 00:30, the 7-day baseline
		// is 2024-03-10..2024-03-16; 2024-03-09 is 8 days ago and must be excluded.
		now := time.Date(2024, time.March, 17, 0, 30, 0, 0, havana)
		eightDaysAgo := time.Date(2024, time.March, 9, 0, 15, 0, 0, havana)
		twoDaysAgo := time.Date(2024, time.March, 15, 0, 15, 0, 0, havana)
		st := &store.State{Format: 2, Days: []store.Day{
			{Date: "2024-03-09", Machine: "m-a", Buckets: []store.Bucket{{Minute: eightDaysAgo.Unix(), Model: "alpha", Input: 10000}}},
			{Date: "2024-03-15", Machine: "m-a", Buckets: []store.Bucket{{Minute: twoDaysAgo.Unix(), Model: "alpha", Input: 100}}},
			{Date: "2024-03-17", Machine: "m-a", Buckets: []store.Bucket{{Minute: now.Unix(), Model: "alpha", Input: 1500}}},
		}}
		notes, err := Open("").Alerts(st, now, havana)
		if err != nil {
			t.Fatal(err)
		}
		if len(notes) != 1 || notes[0].Key != "spike:alpha" {
			t.Fatalf("8th prior day polluted midnight-DST spike baseline: got %+v, want spike:alpha", notes)
		}
	})

	t.Run("fall-back repeated hour counts only current offset hour", func(t *testing.T) {
		ny, err := time.LoadLocation("America/New_York")
		if err != nil {
			t.Fatal(err)
		}
		// 2024-11-03 01:00..01:59 occurs twice: EDT (-04:00, 05:xxZ) then EST (-05:00, 06:xxZ).
		firstHour := time.Date(2024, time.November, 3, 5, 30, 0, 0, time.UTC)  // 01:30 EDT
		secondHour := time.Date(2024, time.November, 3, 6, 30, 0, 0, time.UTC) // 01:30 EST
		priorDay := time.Date(2024, time.November, 2, 1, 30, 0, 0, ny)         // 01:30 EDT
		st := &store.State{Format: 2, Days: []store.Day{
			{Date: "2024-11-02", Machine: "m-a", Buckets: []store.Bucket{{Minute: priorDay.Unix(), Model: "alpha", Input: 500}}},
			{Date: "2024-11-03", Machine: "m-a", Buckets: []store.Bucket{
				{Minute: firstHour.Unix(), Model: "alpha", Input: 1500},
				{Minute: secondHour.Unix(), Model: "alpha", Input: 1500},
			}},
		}}
		// Each hour is 3x the prior baseline (1500 vs 500), well below 5x; merging both would make 3000 (6x).
		notes, err := Open("").Alerts(st, secondHour, ny)
		if err != nil {
			t.Fatal(err)
		}
		if len(notes) != 0 {
			t.Fatalf("DST fall-back repeated hour merged previous hour into current hour: %+v", notes)
		}

		// The next day (2024-11-04 01:30 EST): 2024-11-03 had two distinct 01:xx hours (1500 each -> mean 1500, not 3000).
		// Usage of 8000 is > 5*1500 (7500), so it must spike; treating both hours as one 3000-token day would hide it.
		nextDay := time.Date(2024, time.November, 4, 1, 30, 0, 0, ny)
		stNext := &store.State{Format: 2, Days: []store.Day{
			{Date: "2024-11-03", Machine: "m-a", Buckets: []store.Bucket{
				{Minute: firstHour.Unix(), Model: "alpha", Input: 1500},
				{Minute: secondHour.Unix(), Model: "alpha", Input: 1500},
			}},
			{Date: "2024-11-04", Machine: "m-a", Buckets: []store.Bucket{{Minute: nextDay.Unix(), Model: "alpha", Input: 8000}}},
		}}
		if notes, err := Open("").Alerts(stNext, nextDay, ny); err != nil || len(notes) != 1 || notes[0].Key != "spike:alpha" {
			t.Fatalf("past DST fall-back hours collapsed into one day: got %+v, err=%v", notes, err)
		}
	})

	t.Run("spike threshold avoids float64 rounding, cancellation errors, and overflow", func(t *testing.T) {
		now := nowAt("2026-11-13 09:30")
		d1 := nowAt("2026-11-10 09:15").Unix()
		d2 := nowAt("2026-11-11 09:15").Unix()
		past := nowAt("2026-11-12 09:15").Unix()
		cur := nowAt("2026-11-13 09:15").Unix()

		// mean = (3*(1<<51)+1)/3, so 5*mean = 5*(1<<51) + 5/3; cur = 5*(1<<51)+1 is strictly below 5*mean.
		st := &store.State{Format: 2, Days: []store.Day{
			{Date: "2026-11-10", Machine: "m-a", Buckets: []store.Bucket{{Minute: d1, Model: "alpha", Input: 1 << 51}}},
			{Date: "2026-11-11", Machine: "m-a", Buckets: []store.Bucket{{Minute: d2, Model: "alpha", Input: 1 << 51}}},
			{Date: "2026-11-12", Machine: "m-a", Buckets: []store.Bucket{{Minute: past, Model: "alpha", Input: (1 << 51) + 1}}},
			{Date: "2026-11-13", Machine: "m-a", Buckets: []store.Bucket{{Minute: cur, Model: "alpha", Input: 5*(1<<51) + 1}}},
		}}
		if notes, err := Open("").Alerts(st, now, loc); err != nil || len(notes) != 0 {
			t.Fatalf("cur below 5*mean triggered false spike: %+v, err=%v", notes, err)
		}

		// Overflow in current hour buckets vs small baseline must still trigger spike.
		stOver := &store.State{Format: 2, Days: []store.Day{
			{Date: "2026-11-12", Machine: "m-a", Buckets: []store.Bucket{{Minute: past, Model: "alpha", Input: 1000}}},
			{Date: "2026-11-13", Machine: "m-a", Buckets: []store.Bucket{
				{Minute: cur, Model: "alpha", Input: math.MaxInt64 - 10},
				{Minute: cur + 60, Model: "alpha", Input: 500},
			}},
		}}
		if notes, err := Open("").Alerts(stOver, now, loc); err != nil || len(notes) != 1 || notes[0].Key != "spike:alpha" {
			t.Fatalf("overflowed current hour suppressed spike: %+v, err=%v", notes, err)
		}

		// Current hour = 2*MaxInt64 vs past = MaxInt64 is only 2x (NOT >5x), must NOT false-fire!
		stTwoX := &store.State{Format: 2, Days: []store.Day{
			{Date: "2026-11-12", Machine: "m-a", Buckets: []store.Bucket{{Minute: past, Model: "alpha", Input: math.MaxInt64}}},
			{Date: "2026-11-13", Machine: "m-a", Buckets: []store.Bucket{
				{Minute: cur, Model: "alpha", Input: math.MaxInt64},
				{Minute: cur + 60, Model: "alpha", Input: math.MaxInt64},
			}},
		}}
		if notes, err := Open("").Alerts(stTwoX, now, loc); err != nil || len(notes) != 0 {
			t.Fatalf("2x large baseline falsely triggered spike: %+v, err=%v", notes, err)
		}

		// Positive+negative components canceling out (MaxInt64 + 10 - MaxInt64 = 10) must NOT look like overflow.
		stCancel := &store.State{Format: 2, Days: []store.Day{
			{Date: "2026-11-12", Machine: "m-a", Buckets: []store.Bucket{{Minute: past, Model: "alpha", Input: 100}}},
			{Date: "2026-11-13", Machine: "m-a", Buckets: []store.Bucket{
				{Minute: cur, Model: "alpha", Input: math.MaxInt64, CacheWrite: 10, Output: -math.MaxInt64},
			}},
		}}
		if notes, err := Open("").Alerts(stCancel, now, loc); err != nil || len(notes) != 0 {
			t.Fatalf("canceling large components falsely triggered spike: %+v, err=%v", notes, err)
		}
	})
}

func TestBudgetStatusIgnoresMalformedDates(t *testing.T) {
	now := nowAt("2026-11-13 12:00") // Friday; Monday is 2026-11-09
	st := &store.State{Format: 2, Days: []store.Day{
		{Date: "2026-11-10", Machine: "m-a", Buckets: []store.Bucket{{Model: "alpha", Input: 400}}},
		{Date: "2026-11-10-extra", Machine: "m-a", Buckets: []store.Bucket{{Model: "alpha", Input: 9000}}},
	}}
	f := Open("")
	if err := f.Set(Budget{Span: Weekly, Model: "alpha", Limit: 1000}); err != nil {
		t.Fatal(err)
	}
	statuses, err := f.Statuses(st, now, loc)
	if err != nil || len(statuses) != 1 {
		t.Fatalf("Statuses: %+v, %v", statuses, err)
	}
	if statuses[0].Used != 400 {
		t.Fatalf("malformed date polluted weekly budget: Used=%d, want 400", statuses[0].Used)
	}
}

func TestBudgetFileRejectsOversizedDocument(t *testing.T) {
	dir := t.TempDir()
	f := Open(dir)
	oversized := filepath.Join(dir, fileName)
	writeTruncatedFile(t, oversized, (8<<20)+1)
	if _, err := f.List(); err == nil || !strings.Contains(err.Error(), "超过大小限制") {
		t.Fatalf("expected oversized budget file rejection, got err=%v", err)
	}
	if info, err := os.Stat(oversized); err != nil || info.Size() != (8<<20)+1 {
		t.Fatalf("oversized budget file was altered: info=%v err=%v", info, err)
	}
}

func TestBudgetThresholdAndSpikeProperties(t *testing.T) {
	const numSeeds = 16
	var hitBelowWarn, hitWarn, hitLimit, hitOverflow, hitSpike, hitNoSpike int

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*31+7))
		for iter := 0; iter < 30; iter++ {
			span := Daily
			if rng.IntN(2) == 1 {
				span = Weekly
			}
			var limit int64
			switch iter % 5 {
			case 0:
				limit = 1 + rng.Int64N(5000)
			case 1:
				limit = (1 << 53) + 1 + rng.Int64N(100)
			case 2:
				limit = 5 * (1 + rng.Int64N(1000))
			case 3:
				limit = math.MaxInt64 - rng.Int64N(1000)
			default:
				limit = 1 + rng.Int64N(1_000_000)
			}

			var used int64
			var buckets []store.Bucket
			now := nowAt("2026-11-13 12:00")
			ts := nowAt("2026-11-13 09:00").Unix()
			if iter%10 == 9 {
				buckets = []store.Bucket{
					{Minute: ts, Model: "m", Input: math.MaxInt64 - 50},
					{Minute: ts + 60, Model: "m", Input: 100 + rng.Int64N(500)},
				}
			} else {
				switch iter % 4 {
				case 0:
					used = (limit / 5) * 3
				case 1:
					used = limit - 1
				case 2:
					used = limit
				default:
					if limit < math.MaxInt64/2 {
						used = limit + 1 + rng.Int64N(limit)
					} else {
						used = limit
					}
				}
				buckets = []store.Bucket{{Minute: ts, Model: "m", Input: used}}
			}

			st := &store.State{Format: 2, Days: []store.Day{{Date: "2026-11-13", Machine: "host", Buckets: buckets}}}
			f := Open("")
			if err := f.Set(Budget{Span: span, Model: "m", Limit: limit}); err != nil {
				t.Fatalf("seed=%d iter=%d Set: %v", seed, iter, err)
			}
			statuses, err := f.Statuses(st, now, loc)
			if err != nil || len(statuses) != 1 {
				t.Fatalf("seed=%d iter=%d Statuses: %+v %v", seed, iter, statuses, err)
			}
			s := statuses[0]
			notes, err := f.Alerts(st, now, loc)
			if err != nil {
				t.Fatalf("seed=%d iter=%d Alerts: %v", seed, iter, err)
			}
			var keys []string
			for _, n := range notes {
				keys = append(keys, n.Key)
			}
			if iter%10 == 9 {
				if s.Used != math.MaxInt64 || s.Balance != nil || !slices.Contains(keys, "budget:"+span+":m:100") {
					t.Fatalf("seed=%d iter=%d overflow mismatch: status=%+v keys=%v", seed, iter, s, keys)
				}
				hitOverflow++
				continue
			}
			if s.Used != used || s.Balance == nil || s.Remaining != max(0, limit-used) || s.OverBy != max(0, used-limit) {
				t.Fatalf("seed=%d iter=%d exact balance mismatch: used=%d limit=%d status=%+v", seed, iter, used, limit, s)
			}
			wantLimit := used >= limit
			uHi, uLo := bits.Mul64(uint64(used), 5)
			lHi, lLo := bits.Mul64(uint64(limit), 4)
			wantWarn := !wantLimit && (uHi > lHi || (uHi == lHi && uLo >= lLo))
			switch {
			case wantLimit:
				if !slices.Contains(keys, "budget:"+span+":m:100") {
					t.Fatalf("seed=%d iter=%d missed 100%% alert for used=%d limit=%d: %v", seed, iter, used, limit, keys)
				}
				hitLimit++
			case wantWarn:
				if !slices.Contains(keys, "budget:"+span+":m:80") || slices.Contains(keys, "budget:"+span+":m:100") {
					t.Fatalf("seed=%d iter=%d wrong warn alerts for used=%d limit=%d: %v", seed, iter, used, limit, keys)
				}
				hitWarn++
			default:
				if len(keys) != 0 {
					t.Fatalf("seed=%d iter=%d unexpected alert below 80%% for used=%d limit=%d: %v", seed, iter, used, limit, keys)
				}
				hitBelowWarn++
			}
		}

		pastDays := 1 + int(rng.IntN(7))
		var pastSum int64
		var days []store.Day
		for d := 1; d <= pastDays; d++ {
			dt := nowAt("2026-11-13 09:00").AddDate(0, 0, -d)
			v := 200 + rng.Int64N(1000)
			pastSum += v
			days = append(days, store.Day{
				Date:    dt.Format("2006-01-02"),
				Machine: "host",
				Buckets: []store.Bucket{{Minute: dt.Unix(), Model: "m", Input: v}},
			})
		}
		for _, mult := range []int64{4, 6} {
			cur := (pastSum*mult)/int64(pastDays) + 1
			if cur < SpikeMin {
				cur = SpikeMin
			}
			st := &store.State{Format: 2, Days: append(slices.Clone(days), store.Day{
				Date:    "2026-11-13",
				Machine: "host",
				Buckets: []store.Bucket{{Minute: nowAt("2026-11-13 09:10").Unix(), Model: "m", Input: cur}},
			})}
			notes, err := Open("").Alerts(st, nowAt("2026-11-13 09:30"), loc)
			if err != nil {
				t.Fatalf("seed=%d spike Alerts: %v", seed, err)
			}
			wantSpike := cur >= SpikeMin && cur*int64(pastDays) > SpikeTimes*pastSum
			if wantSpike {
				if len(notes) != 1 || notes[0].Key != "spike:m" {
					t.Fatalf("seed=%d expected spike for cur=%d pastSum=%d days=%d, got %+v", seed, cur, pastSum, pastDays, notes)
				}
				hitSpike++
			} else {
				if len(notes) != 0 {
					t.Fatalf("seed=%d unexpected spike for cur=%d pastSum=%d days=%d: %+v", seed, cur, pastSum, pastDays, notes)
				}
				hitNoSpike++
			}
		}
	}

	// Anti-vacuity coverage gates on post-call verified outcomes.
	if hitBelowWarn < numSeeds || hitWarn < numSeeds || hitLimit < numSeeds || hitOverflow < numSeeds || hitSpike < numSeeds || hitNoSpike < numSeeds/2 {
		t.Fatalf("insufficient property coverage: belowWarn=%d warn=%d limit=%d overflow=%d spike=%d noSpike=%d",
			hitBelowWarn, hitWarn, hitLimit, hitOverflow, hitSpike, hitNoSpike)
	}
}
