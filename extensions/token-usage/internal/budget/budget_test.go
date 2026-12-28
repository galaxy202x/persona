package budget

import (
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

var loc = time.FixedZone("UTC+8", 8*3600)

func nowAt(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		panic(err)
	}
	return t
}

// stateWith builds a state from "date hour model tokens" lines.
func stateWith(lines ...string) *store.State {
	st := &store.State{Format: 1}
	for _, l := range lines {
		f := strings.Fields(l)
		t, _ := time.ParseInLocation("2006-01-02 15", f[0]+" "+f[1], loc)
		var n int64
		for _, c := range f[3] {
			n = n*10 + int64(c-'0')
		}
		b := store.Bucket{Minute: t.Unix(), Model: f[2], Input: n}
		placed := false
		for i := range st.Days {
			if st.Days[i].Date == f[0] {
				st.Days[i].Buckets = append(st.Days[i].Buckets, b)
				placed = true
			}
		}
		if !placed {
			st.Days = append(st.Days, store.Day{Date: f[0], Machine: "m-a", Buckets: []store.Bucket{b}})
		}
	}
	return st
}

func TestIndependentWritersPreserveBudgetsAndAlerts(t *testing.T) {
	dir := t.TempDir()
	daily := func(model string) Budget { return Budget{Span: Daily, Model: model, Limit: 1000} }
	for _, model := range []string{"active", "obsolete"} {
		if err := Open(dir).Set(daily(model)); err != nil {
			t.Fatal(err)
		}
	}

	// The assistant and the running extension have separate handles to the same files.
	st := stateWith("2026-11-13 09 active 850")
	now := nowAt("2026-11-13 09:30")
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, model := range []string{"alpha", "beta", "gamma"} {
		wg.Go(func() {
			<-start
			if err := Open(dir).Set(daily(model)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Go(func() {
		<-start
		if deleted, err := Open(dir).DeleteIfPresent(Daily, "obsolete"); err != nil || !deleted {
			t.Errorf("delete: %t, %v", deleted, err)
		}
	})
	var counts [2]int
	for i := range counts {
		wg.Go(func() {
			<-start
			notes, err := Open(dir).Alerts(st, now, loc)
			if err != nil {
				t.Error(err)
			}
			counts[i] = len(notes)
		})
	}
	close(start)
	wg.Wait()

	reopened := Open(dir)
	got, err := reopened.List()
	if err != nil || len(got) != 4 {
		t.Errorf("saved budgets: %+v, %v", got, err)
	}
	for _, model := range []string{"active", "alpha", "beta", "gamma"} {
		if !slices.Contains(got, daily(model)) {
			t.Errorf("lost budget for %s", model)
		}
	}
	if notes, err := reopened.Alerts(st, now, loc); err != nil || counts[0]+counts[1] != 1 || len(notes) != 0 {
		t.Errorf("want one alert across both writers and none on reopen, got %v and %+v, %v", counts, notes, err)
	}
}

func TestBudgetThresholdsOncePerDay(t *testing.T) {
	f := Open("")
	if err := f.Set(Budget{Span: Daily, Limit: 1000}); err != nil {
		t.Fatal(err)
	}
	now := nowAt("2026-11-13 12:00")

	st := stateWith("2026-11-13 09 alpha 700")
	got, err := f.Alerts(st, now, loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("700 of 1000 alerted: %+v", got)
	}

	st = stateWith("2026-11-13 09 alpha 850")
	got, err = f.Alerts(st, now, loc)
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Title, "八成") {
		t.Fatalf("850 of 1000: %+v %v", got, err)
	}
	got, err = f.Alerts(st, now, loc)
	if err != nil || len(got) != 0 {
		t.Fatalf("the 80%% alert fired again the same day: %+v", got)
	}

	st = stateWith("2026-11-13 09 alpha 1200")
	got, err = f.Alerts(st, now, loc)
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Title, "已用完") {
		t.Fatalf("1200 of 1000: %+v %v", got, err)
	}
	got, _ = f.Alerts(st, now, loc)
	if len(got) != 0 {
		t.Fatalf("the 100%% alert fired again: %+v", got)
	}

	// The next day both can fire again, and the higher one wins.
	got, err = f.Alerts(stateWith("2026-11-14 09 alpha 5000"), nowAt("2026-11-14 12:00"), loc)
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Title, "已用完") {
		t.Fatalf("next day: %+v %v", got, err)
	}
}

func TestModelBudgetCountsOnlyThatModel(t *testing.T) {
	f := Open("")
	if err := f.Set(Budget{Model: "beta", Span: Daily, Limit: 100}); err != nil {
		t.Fatal(err)
	}
	got, err := f.Alerts(stateWith("2026-11-13 09 alpha 9000"), nowAt("2026-11-13 12:00"), loc)
	if err != nil || len(got) != 0 {
		t.Fatalf("alpha's usage alerted beta's budget: %+v %v", got, err)
	}
	got, err = f.Alerts(stateWith("2026-11-13 09 beta 100"), nowAt("2026-11-13 12:00"), loc)
	if err != nil || len(got) != 1 {
		t.Fatalf("beta at its limit: %+v %v", got, err)
	}
}

func TestWeeklyBudgetStartsMonday(t *testing.T) {
	f := Open("")
	if err := f.Set(Budget{Span: Weekly, Limit: 1000}); err != nil {
		t.Fatal(err)
	}
	// 2026-11-13 is a Friday. Monday the 9th counts; Sunday the 8th does not.
	st := stateWith("2026-11-08 09 alpha 900", "2026-11-09 09 alpha 600", "2026-11-13 09 alpha 300")
	ss, err := f.Statuses(st, nowAt("2026-11-13 12:00"), loc)
	if err != nil {
		t.Fatal(err)
	}
	if ss[0].Used != 900 {
		t.Fatalf("week so far %d, want 900", ss[0].Used)
	}
}

func TestSpikeOverFiveTimesTheHourMean(t *testing.T) {
	f := Open("")
	// The same hour on three earlier days averaged 1000; today it is 6000.
	st := stateWith(
		"2026-11-10 09 alpha 1000",
		"2026-11-11 09 alpha 1000",
		"2026-11-12 09 alpha 1000",
		"2026-11-13 09 alpha 6000",
	)
	got, err := f.Alerts(st, nowAt("2026-11-13 09:30"), loc)
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Title, "异常") {
		t.Fatalf("6x the mean: %+v %v", got, err)
	}
	got, _ = f.Alerts(st, nowAt("2026-11-13 09:45"), loc)
	if len(got) != 0 {
		t.Fatalf("the spike fired twice: %+v", got)
	}

	// Four times the mean is not a spike, and a small hour is not one either.
	g := Open("")
	small := stateWith("2026-11-12 09 alpha 100", "2026-11-13 09 alpha 900")
	got, err = g.Alerts(small, nowAt("2026-11-13 09:30"), loc)
	if err != nil || len(got) != 0 {
		t.Fatalf("below 1000 tokens spiked: %+v %v", got, err)
	}
}

func TestSpikeWaitsUntilUsageExceedsFiveTimesTheMean(t *testing.T) {
	f := Open("")
	for _, pull := range []struct {
		at, tokens string
		want       int
	}{
		{"09:10", "5000", 0},
		{"09:20", "5001", 1},
		{"09:30", "6000", 0},
	} {
		st := stateWith(
			"2026-11-11 09 alpha 900",
			"2026-11-12 09 alpha 1100",
			"2026-11-13 09 alpha "+pull.tokens,
		)
		got, err := f.Alerts(st, nowAt("2026-11-13 "+pull.at), loc)
		if err != nil || len(got) != pull.want || (len(got) == 1 && got[0].Key != "spike:alpha") {
			t.Errorf("%s tokens: want %d spike alerts, got %+v, err %v", pull.tokens, pull.want, got, err)
		}
	}
}

func TestSetRejectsBadBudgets(t *testing.T) {
	f := Open("")
	if err := f.Set(Budget{Span: "month", Limit: 10}); err == nil {
		t.Fatal("a month span was accepted")
	}
	if err := f.Set(Budget{Span: Daily, Limit: 0}); err == nil {
		t.Fatal("a zero limit was accepted")
	}
}

func TestMissingBudgetDoesNotCreateFile(t *testing.T) {
	f := Open(t.TempDir())
	if deleted, err := f.DeleteIfPresent(Daily, "alpha"); err != nil || deleted {
		t.Fatalf("missing budget: deleted=%t, err=%v", deleted, err)
	}
	if _, err := os.Stat(f.path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no budget file, got %v", err)
	}
}

func TestDelete(t *testing.T) {
	f := Open("")
	_ = f.Set(Budget{Model: "alpha", Span: Daily, Limit: 10})
	_ = f.Set(Budget{Span: Weekly, Limit: 20})
	if err := f.Delete(Daily, "alpha"); err != nil {
		t.Fatal(err)
	}
	left, _ := f.List()
	if len(left) != 1 || left[0].Span != Weekly {
		t.Fatalf("left %+v, want only the weekly budget", left)
	}
}

func TestSpikeCountsDistinctDaysNotMinuteBuckets(t *testing.T) {
	buildHour := func(date, machine string, perMin int64) store.Day {
		base, _ := time.ParseInLocation("2006-01-02 15", date+" 09", loc)
		var buckets []store.Bucket
		for m := 0; m < 10; m++ {
			buckets = append(buckets, store.Bucket{
				Minute: base.Add(time.Duration(m) * time.Minute).Unix(),
				Model:  "alpha",
				Input:  perMin,
			})
		}
		// Include zero-valued minute buckets (as produced by hub backfill).
		for m := 10; m < 20; m++ {
			buckets = append(buckets, store.Bucket{
				Minute: base.Add(time.Duration(m) * time.Minute).Unix(),
				Model:  "alpha",
				Input:  0,
			})
		}
		return store.Day{Date: date, Machine: machine, Buckets: buckets}
	}

	// Steady usage across two machines: 2,000 tokens/hour total (10x100 per machine) on 3 prior days AND today -> 1x, no spike.
	steady := &store.State{Format: 1, Days: []store.Day{
		buildHour("2026-11-10", "m-a", 100),
		buildHour("2026-11-10", "m-b", 100),
		buildHour("2026-11-11", "m-a", 100),
		buildHour("2026-11-11", "m-b", 100),
		buildHour("2026-11-12", "m-a", 100),
		buildHour("2026-11-12", "m-b", 100),
		buildHour("2026-11-13", "m-a", 100),
		buildHour("2026-11-13", "m-b", 100),
	}}
	f := Open("")
	got, err := f.Alerts(steady, nowAt("2026-11-13 09:30"), loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("steady multi-bucket usage falsely triggered spike alert: %+v", got)
	}

	// Real 6x spike: 12,000 tokens/hour today vs 2,000 tokens/hour mean -> should report 6 倍, not 60+ 倍.
	spiked := &store.State{Format: 1, Days: []store.Day{
		buildHour("2026-11-10", "m-a", 100),
		buildHour("2026-11-10", "m-b", 100),
		buildHour("2026-11-11", "m-a", 100),
		buildHour("2026-11-11", "m-b", 100),
		buildHour("2026-11-12", "m-a", 100),
		buildHour("2026-11-12", "m-b", 100),
		buildHour("2026-11-13", "m-a", 1200),
	}}
	g := Open("")
	got, err = g.Alerts(spiked, nowAt("2026-11-13 09:30"), loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.Contains(got[0].Body, "6 倍") {
		t.Fatalf("expected single 6x spike notice, got %+v", got)
	}
}

// A file that this version cannot interpret must survive both manual edits and
// an automatic alert check. In particular, a missing model means all models.
func TestUnsupportedBudgetFieldsPreserveFile(t *testing.T) {
	for name, raw := range map[string]string{
		"root":     `{"format":1,"future":true,"budgets":[{"span":"day","limit":100}]}`,
		"scope":    `{"format":1,"budgets":[{"model_name":"alpha","span":"day","limit":100}]}`,
		"sent":     `{"format":1,"budgets":[{"span":"day","limit":100}],"sent":[{"future":1}]}`,
		"trailing": `{"format":1,"budgets":[{"span":"day","limit":100}]} {}`,
	} {
		t.Run(name, func(t *testing.T) { checkRejectedFile(t, raw) })
	}
}

func checkRejectedFile(t *testing.T, raw string) {
	t.Helper()
	f := Open(t.TempDir())
	if err := os.WriteFile(f.path(), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if budgets, err := f.List(); err == nil || len(budgets) != 0 {
		t.Errorf("read unsupported budgets: %v, %v", budgets, err)
	}
	st := stateWith("2026-11-13 09 beta 1200")
	if notes, err := f.Alerts(st, nowAt("2026-11-13 09:30"), loc); err == nil || len(notes) != 0 {
		t.Errorf("alert check returned %v, %v", notes, err)
	}
	if err := f.Set(Budget{Span: Weekly, Limit: 800}); err == nil {
		t.Error("set accepted an unsupported file")
	}
	if deleted, err := f.DeleteIfPresent(Daily, ""); err == nil || deleted {
		t.Errorf("delete returned %t, %v", deleted, err)
	}
	if got, err := os.ReadFile(f.path()); err != nil || string(got) != raw {
		t.Fatalf("original file changed: %s, %v", got, err)
	}
}

func TestAmbiguousBudgetScopes(t *testing.T) {
	checkRejectedFile(t, `{"format":1,"budgets":[{"span":"day","limit":100},{"span":"day","model":"","limit":200}]}`)
	checkRejectedFile(t, `{"format":1,"budgets":[{"span":"day","model":"beta","limit":100},{"span":"day","model":"beta","limit":100}]}`)

	f := Open(t.TempDir())
	if err := os.WriteFile(f.path(), []byte(`{"format":1,"future":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.List(); err == nil {
		t.Fatal("unsupported file was accepted")
	}
	raw := `{"format":1,"budgets":[{"span":"day","limit":100},{"span":"day","model":"beta","limit":100},{"span":"week","model":"beta","limit":100}]}`
	if err := os.WriteFile(f.path(), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	st := stateWith("2026-11-13 09 beta 120")
	for _, want := range []int{3, 0} {
		notes, err := f.Alerts(st, nowAt("2026-11-13 09:30"), loc)
		if err != nil || len(notes) != want {
			t.Fatalf("after repair got %v, %v, want %d notices", notes, err, want)
		}
	}
}

func TestUnsupportedBudgetSpanPreservesFile(t *testing.T) {
	for name, raw := range map[string]string{
		"month": `{"format":1,"budgets":[{"span":"month","limit":100}]}`,
		"empty": `{"format":1,"budgets":[{"span":"","limit":100}]}`,
	} {
		t.Run(name, func(t *testing.T) { checkRejectedFile(t, raw) })
	}
}

func TestSpikesDeterministicOrder(t *testing.T) {
	st := stateWith(
		"2026-11-12 09 zeta 100",
		"2026-11-12 09 alpha 100",
		"2026-11-12 09 mid 100",
		"2026-11-12 09 beta 100",
		"2026-11-13 09 zeta 2000",
		"2026-11-13 09 alpha 2000",
		"2026-11-13 09 mid 2000",
		"2026-11-13 09 beta 2000",
	)
	now := nowAt("2026-11-13 09:30")
	want := []string{"spike:alpha", "spike:beta", "spike:mid", "spike:zeta"}
	for i := 0; i < 20; i++ {
		f := Open("")
		notes, err := f.Alerts(st, now, loc)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		got := make([]string, len(notes))
		for j, n := range notes {
			got[j] = n.Key
		}
		if !slices.Equal(got, want) {
			t.Fatalf("run %d: spike order = %v, want %v", i, got, want)
		}
	}
}

func TestBudgetStatusLocalReset(t *testing.T) {
	st := stateWith("2026-12-28 00 alpha 200", "2027-01-03 23 alpha 600", "2027-01-04 00 alpha 100")
	b := Budget{Span: Weekly, Limit: 800}
	for _, tc := range []struct {
		at, reset string
		used      int64
	}{
		{"2027-01-03T15:59:59Z", "2027-01-04", 800},
		{"2027-01-03T16:00:00Z", "2027-01-11", 100},
	} {
		now, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		s := b.status(st, now, loc)
		if s.ResetsOn != tc.reset || s.Used != tc.used || s.Balance == nil || s.Remaining != b.Limit-tc.used {
			t.Errorf("%s: %+v", tc.at, s)
		}
	}
}

func TestBudgetStatusExactBalance(t *testing.T) {
	st := stateWith("2026-11-13 10 alpha 9007199254740992")
	now := nowAt("2026-11-13 12:00")
	b := Budget{Span: Daily, Limit: 1<<53 + 1}
	s := b.status(st, now, loc)
	if s.Ratio != 1 || s.Balance == nil || s.Remaining != 1 || s.OverBy != 0 {
		t.Fatalf("rounded ratio hid the last token: %+v", s)
	}
	bucket := &st.Days[0].Buckets[0]
	bucket.CacheRead, bucket.CacheWrite, bucket.Output, bucket.Requests = 1, 2, 3, 10
	if s := b.status(st, now, loc); s.Balance == nil || s.Remaining != 0 || s.OverBy != 5 {
		t.Fatalf("unexpected overage: %+v", s)
	}
	for _, n := range []int64{-1, 1<<63 - 1} {
		bucket.Input = n
		if s := b.status(st, now, loc); s.Balance != nil {
			t.Errorf("reported a balance for invalid input %d: %+v", n, s)
		}
	}
}
