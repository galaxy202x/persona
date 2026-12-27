package admissionline

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func TestWindowsOverlapCrossTimezoneDSTGapsAndLocalRejected(t *testing.T) {
	t.Run("catches US vs Europe March/October DST-gap overlap missed by Jan/Jul probes", func(t *testing.T) {
		windows := []assistantwire.AdmissionWindow{
			{Name: "london", Start: "09:00", End: "14:00", Timezone: "Europe/London"},
			{Name: "ny", Start: "09:00", End: "14:00", Timezone: "America/New_York"},
		}
		// Sanity check: both windows match at 2026-03-16 13:30 UTC (13:30 GMT in London, 09:30 EDT in NY).
		probe := time.Date(2026, 3, 16, 13, 30, 0, 0, time.UTC)
		if !windowMatches(&windows[0], probe, time.UTC) || !windowMatches(&windows[1], probe, time.UTC) {
			t.Fatalf("expected both windows to match at %v", probe)
		}
		if !WindowsOverlap(&windows[0], &windows[1]) {
			t.Fatalf("WindowsOverlap returned false despite real overlap at %v", probe)
		}
		if err := ValidateWindows(windows, "windows"); err == nil || !strings.Contains(err.Error(), "overlap") {
			t.Fatalf("ValidateWindows = %v, want overlap error", err)
		}
	})

	t.Run("catches weekday-restricted US vs Europe DST-gap overlap", func(t *testing.T) {
		a := assistantwire.AdmissionWindow{Name: "london-mon", Start: "13:00", End: "14:00", Days: []int{1}, Timezone: "Europe/London"}
		b := assistantwire.AdmissionWindow{Name: "ny-mon", Start: "09:00", End: "12:00", Days: []int{1}, Timezone: "America/New_York"}
		// 2026-03-16 is a Monday: 13:30 UTC = 13:30 GMT (Mon) and 09:30 EDT (Mon).
		if !WindowsOverlap(&a, &b) {
			t.Fatalf("expected overlap on Monday during March US/EU DST gap")
		}
	})

	t.Run("keeps genuinely year-round disjoint cross-timezone windows non-overlapping", func(t *testing.T) {
		a := assistantwire.AdmissionWindow{Name: "london", Start: "09:00", End: "12:00", Timezone: "Europe/London"}
		b := assistantwire.AdmissionWindow{Name: "ny", Start: "09:00", End: "12:00", Timezone: "America/New_York"}
		if WindowsOverlap(&a, &b) {
			t.Fatalf("expected London 09-12 and NY 09-12 to stay disjoint all year")
		}
	})

	t.Run("catches Southern Hemisphere transition overlap (Sydney vs Auckland)", func(t *testing.T) {
		// In Jan (+11 vs +13) and Jul (+10 vs +12), Sydney 09:00-11:00 and Auckland 13:00-15:00 are adjacent (2h apart).
		// Between 2026-09-27 (Auckland starts NZDT +13) and 2026-10-04 (Sydney starts AEDT +11), they are 3h apart,
		// so Sydney 10:00-11:00 AEST (00:00-01:00 UTC) overlaps Auckland 13:00-14:00 NZDT (00:00-01:00 UTC).
		a := assistantwire.AdmissionWindow{Name: "sydney", Start: "09:00", End: "11:00", Timezone: "Australia/Sydney"}
		b := assistantwire.AdmissionWindow{Name: "auckland", Start: "13:00", End: "15:00", Timezone: "Pacific/Auckland"}
		probe := time.Date(2026, 9, 29, 0, 30, 0, 0, time.UTC)
		if !windowMatches(&a, probe, time.UTC) || !windowMatches(&b, probe, time.UTC) {
			t.Fatalf("expected Sydney and Auckland windows to overlap at %v", probe)
		}
		if !WindowsOverlap(&a, &b) {
			t.Fatalf("WindowsOverlap missed Sydney/Auckland September DST gap overlap at %v", probe)
		}
	})

	t.Run("rejects Go Local sentinel in ValidateTimezone and ResolveLocation", func(t *testing.T) {
		for _, bad := range []string{"Local", "local", "LOCAL"} {
			if err := ValidateTimezone(bad, "timezone"); err == nil {
				t.Fatalf("ValidateTimezone(%q) = nil, want error", bad)
			}
		}
		if err := ValidateWindows([]assistantwire.AdmissionWindow{{Start: "09:00", End: "10:00", Timezone: "Local"}}, "windows"); err == nil {
			t.Fatalf("ValidateWindows accepted Local timezone")
		}
		assistant := mustLoad(t, "Asia/Shanghai")
		loc, src := ResolveLocation("Local", "Local", "Local", "Local", assistant)
		if loc != assistant || src != TimezoneAssistant {
			t.Fatalf("ResolveLocation(Local...) = (%s, %s), want (Asia/Shanghai, %s)", loc, src, TimezoneAssistant)
		}
	})
}

func TestRapidWindowsOverlapConsistentWithSampledYearInstants(t *testing.T) {
	zones := []string{
		"",
		"UTC",
		"America/New_York",
		"Europe/London",
		"Asia/Tokyo",
		"Australia/Sydney",
		"Australia/Lord_Howe",
		"Pacific/Auckland",
	}
	// Reference weeks across all seasonal DST combinations (Jan, mid-Mar US/EU gap, Jul, late-Sep AU/NZ gap, late-Oct US/EU gap).
	probeWeeks := []time.Time{
		time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 3, 16, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 6, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 9, 28, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC),
	}

	drawWindow := func(rt *rapid.T, label string) assistantwire.AdmissionWindow {
		startH := rapid.IntRange(0, 23).Draw(rt, label+"_sh")
		startM := rapid.SampledFrom([]int{0, 15, 30, 45}).Draw(rt, label+"_sm")
		durMin := rapid.SampledFrom([]int{30, 60, 120, 240, 360}).Draw(rt, label+"_dur")
		endTot := (startH*60 + startM + durMin) % (24 * 60)
		var days []int
		if rapid.Bool().Draw(rt, label+"_restrict_days") {
			days = []int{rapid.IntRange(1, 7).Draw(rt, label+"_d1")}
		}
		return assistantwire.AdmissionWindow{
			Start:    fmt.Sprintf("%02d:%02d", startH, startM),
			End:      fmt.Sprintf("%02d:%02d", endTot/60, endTot%60),
			Days:     days,
			Timezone: rapid.SampledFrom(zones).Draw(rt, label+"_tz"),
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		a := drawWindow(rt, "a")
		b := drawWindow(rt, "b")
		got := WindowsOverlap(&a, &b)
		if rev := WindowsOverlap(&b, &a); rev != got {
			rt.Fatalf("WindowsOverlap asymmetric: (%+v, %+v)=%v, reverse=%v", a, b, got, rev)
		}

		// Sample at 15-minute boundaries (matches all generated start/end/DST offsets) across all 5 seasonal weeks.
		oracleHit := false
		var witness time.Time
		for _, week := range probeWeeks {
			for step := 0; step < 7*24*4 && !oracleHit; step++ {
				cur := week.Add(time.Duration(step*15) * time.Minute)
				if windowMatches(&a, cur, time.UTC) && windowMatches(&b, cur, time.UTC) {
					oracleHit = true
					witness = cur
				}
			}
		}
		if oracleHit && !got {
			rt.Fatalf("WindowsOverlap(%+v, %+v) = false, but both match at %v", a, b, witness)
		}
	})
}
