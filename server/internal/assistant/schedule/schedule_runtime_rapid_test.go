package schedule

// Rapid independent-oracle property tests for the scheduled-task runtime,
// IANA DST next-fire rules, backoff/retry cancellation, skip-next fencing,
// CAS merge and terminal settlement (Refs #40625).
//
// Deterministic witnesses run outside rapid.Check and only touch witnessHits.
// Inside rapid.Check, genHits is incremented only after the real production
// branch result has been checked against the independent oracle. Each test
// owns its hit maps locally; no package-level state is shared and there are no
// skips or sleeps.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type scheduleRapidTB interface {
	Fatalf(format string, args ...any)
}

func scheduleRapidRequireHits(t *testing.T, witnessHits, genHits map[string]int, names []string) {
	t.Helper()
	var missingWitness []string
	for _, name := range names {
		if witnessHits[name] == 0 {
			missingWitness = append(missingWitness, name)
		}
	}
	if len(missingWitness) > 0 {
		t.Fatalf("deterministic witness branches never executed: %v (all hits: %v)", missingWitness, witnessHits)
	}
	if testing.Short() {
		return
	}
	var missingGen []string
	for _, name := range names {
		if genHits[name] == 0 {
			missingGen = append(missingGen, name)
		}
	}
	if len(missingGen) > 0 {
		t.Fatalf("generator branches never executed: %v (all hits: %v)", missingGen, genHits)
	}
}

var scheduleRapidZones = []string{
	"America/New_York", "Europe/London", "Australia/Sydney", "Asia/Shanghai", "UTC",
}

func scheduleRapidZone(tb scheduleRapidTB, name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		tb.Fatalf("LoadLocation(%q): %v", name, err)
	}
	return loc
}

// ---------------------------------------------------------------------------
// Independent DST wall-clock and next-fire oracles
// ---------------------------------------------------------------------------

func scheduleRapidShowsWall(t time.Time, wall time.Time, loc *time.Location) bool {
	l := t.In(loc)
	return l.Year() == wall.Year() && l.Month() == wall.Month() && l.Day() == wall.Day() &&
		l.Hour() == wall.Hour() && l.Minute() == wall.Minute()
}

// scheduleRapidWallInstant maps a wall time written in UTC to an instant in
// loc using independent offset probes: valid instants use the earliest pass of
// a repeated hour; a skipped time shifts by the transition gap.
func scheduleRapidWallInstant(wall time.Time, loc *time.Location) (time.Time, string) {
	probes := []time.Duration{-36 * time.Hour, -24 * time.Hour, -12 * time.Hour, -2 * time.Hour,
		0, 2 * time.Hour, 12 * time.Hour, 24 * time.Hour, 36 * time.Hour}
	seen := map[int]bool{}
	var offsets []int
	for _, d := range probes {
		_, off := wall.Add(d).In(loc).Zone()
		if !seen[off] {
			seen[off] = true
			offsets = append(offsets, off)
		}
	}
	var valid []time.Time
	for _, off := range offsets {
		cand := wall.Add(-time.Duration(off) * time.Second)
		if scheduleRapidShowsWall(cand, wall, loc) {
			valid = append(valid, cand)
		}
	}
	if len(valid) > 0 {
		best := valid[0]
		for _, cand := range valid[1:] {
			if cand.Before(best) {
				best = cand
			}
		}
		if len(valid) > 1 {
			return best, "ambiguous"
		}
		return best, "normal"
	}
	_, before := wall.Add(-12 * time.Hour).In(loc).Zone()
	return wall.Add(-time.Duration(before) * time.Second), "gap"
}

func scheduleRapidParseHHMM(s string) (int, int, bool) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 || len(parts[1]) != 2 || len(parts[0]) < 1 || len(parts[0]) > 2 {
		return 0, 0, false
	}
	hh, err1 := strconv.Atoi(parts[0])
	mm, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, 0, false
	}
	return hh, mm, true
}

func scheduleRapidNextDailyOracle(timeOfDay string, weekdays []int, after time.Time, loc *time.Location) time.Time {
	hh, mm, ok := scheduleRapidParseHHMM(timeOfDay)
	if !ok {
		return time.Time{}
	}
	at := after.In(loc)
	for i := 0; i < 8; i++ {
		wall := time.Date(at.Year(), at.Month(), at.Day()+i, hh, mm, 0, 0, time.UTC)
		inst, _ := scheduleRapidWallInstant(wall, loc)
		if !inst.After(after) {
			continue
		}
		wd := int(wall.Weekday())
		if wd == 0 {
			wd = 7
		}
		if len(weekdays) == 0 {
			return inst
		}
		for _, d := range weekdays {
			if d == wd {
				return inst
			}
		}
	}
	return time.Time{}
}

func scheduleRapidTransitionAnchor(zone, season string, loc *time.Location) time.Time {
	switch zone {
	case "America/New_York":
		if season == "spring" {
			return time.Date(2026, 3, 8, 0, 0, 0, 0, loc)
		}
		return time.Date(2026, 11, 1, 0, 0, 0, 0, loc)
	case "Europe/London":
		if season == "spring" {
			return time.Date(2026, 3, 29, 0, 0, 0, 0, loc)
		}
		return time.Date(2026, 10, 25, 0, 0, 0, 0, loc)
	case "Australia/Sydney":
		if season == "spring" {
			return time.Date(2026, 10, 4, 0, 0, 0, 0, loc)
		}
		return time.Date(2026, 4, 5, 0, 0, 0, 0, loc)
	default:
		return time.Date(2026, 12, 15, 0, 0, 0, 0, loc)
	}
}

func scheduleRapidDSTZone(zone string) bool {
	return zone == "America/New_York" || zone == "Europe/London" || zone == "Australia/Sydney"
}

func scheduleRapidSpringGapTime(zone string) string {
	if zone == "Europe/London" {
		return "01:30"
	}
	return "02:30"
}

func scheduleRapidFallRepeatTime(zone string) string {
	if zone == "Australia/Sydney" {
		return "02:30"
	}
	return "01:30"
}

func scheduleRapidDailyCheck(rt scheduleRapidTB, hits map[string]int, zone, timeOfDay string, weekdays []int, after time.Time) time.Time {
	loc := scheduleRapidZone(rt, zone)
	hits["zone_"+zone]++
	hh, mm, valid := scheduleRapidParseHHMM(timeOfDay)
	wallTag := "normal"
	if valid && scheduleRapidDSTZone(zone) {
		probe := time.Date(after.In(loc).Year(), after.In(loc).Month(), after.In(loc).Day(), hh, mm, 0, 0, time.UTC)
		if _, tag := scheduleRapidWallInstant(probe, loc); tag == "gap" {
			wallTag = "gap"
		} else if _, tag := scheduleRapidWallInstant(probe, loc); tag == "ambiguous" {
			wallTag = "ambiguous"
		}
	}
	real := schedulebackoff.NextDailyRun(timeOfDay, weekdays, after, loc)
	want := scheduleRapidNextDailyOracle(timeOfDay, weekdays, after, loc)
	if !real.Equal(want) {
		rt.Fatalf("NextDailyRun(%q, %v, %v, %s) = %v, oracle %v", timeOfDay, weekdays, after, zone, real, want)
	}
	task := Task{Repeat: RepeatDaily, Time: timeOfDay, Weekdays: weekdays, Enabled: true}
	if got := task.Next(after, loc); !got.Equal(want) {
		rt.Fatalf("Task.Next(%q) = %v, oracle %v", timeOfDay, got, want)
	}
	if !want.IsZero() && !want.After(after) {
		rt.Fatalf("NextDailyRun not strictly after: %v <= %v", want, after)
	}
	if !want.IsZero() {
		hits["next_nonzero"]++
		at := after.In(loc)
		nextLocal := want.In(loc)
		if want.Year() != at.Year() || want.Month() != at.Month() || want.Day() != at.Day() {
			hits["next_later_day"]++
		} else {
			hits["next_same_day"]++
		}
		if wallTag == "gap" {
			hits["wall_gap"]++
		}
		if wallTag == "ambiguous" {
			hits["wall_ambiguous"]++
		}
		if valid {
			wall := time.Date(nextLocal.Year(), nextLocal.Month(), nextLocal.Day(), hh, mm, 0, 0, time.UTC)
			inst, tag := scheduleRapidWallInstant(wall, loc)
			if tag == "gap" {
				hits["gap_shifted_result"]++
			}
			if tag == "ambiguous" {
				hits["first_pass_result"]++
			}
			if !inst.Equal(want) && tag != "gap" {
				rt.Fatalf("oracle wall mapping %v != %v", inst, want)
			}
		}
		if len(weekdays) > 0 && after.In(loc).Weekday() == time.Friday && nextLocal.Weekday() == time.Monday {
			hits["weekday_skip"]++
		}
		if nextLocal.Day() == 29 && nextLocal.Month() == time.February {
			hits["leap_day"]++
		}
		if nextLocal.Day() == 1 && at.Day() >= 28 {
			hits["month_end"]++
		}
	}
	if !valid {
		hits["invalid_time"]++
	}
	return want
}

func TestRapidNextDailyRunDST(t *testing.T) {
	required := []string{
		"zone_America/New_York", "zone_Europe/London", "zone_Australia/Sydney",
		"zone_Asia/Shanghai", "zone_UTC", "wall_gap", "wall_ambiguous",
		"gap_shifted_result", "first_pass_result", "weekday_skip", "leap_day",
		"month_end", "invalid_time", "next_same_day", "next_later_day",
	}
	witnessHits := map[string]int{}
	nySpring := time.Date(2026, 3, 8, 0, 0, 0, 0, scheduleRapidZone(t, "America/New_York"))
	nyFall := time.Date(2026, 11, 1, 0, 0, 0, 0, scheduleRapidZone(t, "America/New_York"))
	lonSpring := time.Date(2026, 3, 29, 0, 0, 0, 0, scheduleRapidZone(t, "Europe/London"))
	sydFall := time.Date(2026, 4, 5, 0, 0, 0, 0, scheduleRapidZone(t, "Australia/Sydney"))
	friday := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	leap := time.Date(2028, 2, 28, 12, 0, 0, 0, time.UTC)
	monthEnd := time.Date(2026, 1, 31, 10, 0, 0, 0, time.UTC)
	for _, w := range []struct {
		zone, timeOfDay string
		weekdays        []int
		after           time.Time
	}{
		{"America/New_York", "02:30", nil, nySpring},
		{"America/New_York", "01:30", nil, nyFall},
		{"Europe/London", "01:30", nil, lonSpring},
		{"Australia/Sydney", "02:30", nil, sydFall},
		{"Asia/Shanghai", "09:00", []int{1, 2, 3, 4, 5}, friday},
		{"UTC", "00:00", nil, monthEnd},
		{"UTC", "09:00", nil, leap},
		{"UTC", "9am", nil, leap},
		{"UTC", "09:00", nil, time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)},
	} {
		scheduleRapidDailyCheck(t, witnessHits, w.zone, w.timeOfDay, w.weekdays, w.after)
	}

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		cases := []struct{ kind, zone string }{
			{"spring_gap", "America/New_York"},
			{"spring_gap", "Europe/London"},
			{"spring_gap", "Australia/Sydney"},
			{"fall_ambiguous", "America/New_York"},
			{"fall_ambiguous", "Europe/London"},
			{"fall_ambiguous", "Australia/Sydney"},
			{"weekday_skip", "Asia/Shanghai"},
			{"leap_day", "UTC"},
			{"month_end", "Europe/London"},
			{"invalid_time", "UTC"},
			{"plain_same", "Asia/Shanghai"},
			{"plain_later", "America/New_York"},
		}
		offset := rapid.IntRange(0, len(cases)-1).Draw(rt, "offset")
		for i := 0; i < len(cases); i++ {
			c := cases[(i+offset)%len(cases)]
			loc := scheduleRapidZone(rt, c.zone)
			label := func(name string) string { return fmt.Sprintf("%s_%d", name, i) }
			var after time.Time
			var timeOfDay string
			var weekdays []int
			switch c.kind {
			case "spring_gap":
				after = scheduleRapidTransitionAnchor(c.zone, "spring", loc).Add(time.Duration(rapid.IntRange(0, 30).Draw(rt, label("offset"))) * time.Minute)
				timeOfDay = scheduleRapidSpringGapTime(c.zone)
			case "fall_ambiguous":
				after = scheduleRapidTransitionAnchor(c.zone, "fall", loc).Add(time.Duration(rapid.IntRange(0, 120).Draw(rt, label("offset"))) * time.Minute)
				timeOfDay = scheduleRapidFallRepeatTime(c.zone)
			case "weekday_skip":
				fridayLoc := time.Date(2026, 12, 18, 10, 0, 0, 0, loc)
				after = fridayLoc.Add(time.Duration(rapid.IntRange(0, 180).Draw(rt, label("offset"))) * time.Minute)
				timeOfDay = rapid.SampledFrom([]string{"09:00", "02:30", "23:30"}).Draw(rt, label("time"))
				weekdays = []int{1, 2, 3, 4, 5}
			case "leap_day":
				after = time.Date(2028, 2, 28, rapid.IntRange(0, 23).Draw(rt, label("hour")), 0, 0, 0, loc)
				timeOfDay = "09:00"
			case "month_end":
				after = time.Date(2026, 1, 31, rapid.IntRange(1, 23).Draw(rt, label("hour")), 0, 0, 0, loc)
				timeOfDay = "00:00"
			case "invalid_time":
				after = time.Date(2026, 12, 15, rapid.IntRange(0, 23).Draw(rt, label("hour")), 0, 0, 0, loc)
				timeOfDay = rapid.SampledFrom([]string{"9am", "24:00", "12:60", "", "ab:cd"}).Draw(rt, label("badtime"))
			case "plain_same":
				hour := rapid.IntRange(0, 22).Draw(rt, label("hour"))
				after = time.Date(2026, 12, 15, hour, 0, 0, 0, loc)
				timeOfDay = fmt.Sprintf("%02d:%02d", hour+1, rapid.IntRange(0, 59).Draw(rt, label("minute")))
			default:
				after = time.Date(2026, 12, 15, 23, 0, 0, 0, loc)
				timeOfDay = "09:00"
			}
			scheduleRapidDailyCheck(rt, genHits, c.zone, timeOfDay, weekdays, after)
		}
	})
	scheduleRapidRequireHits(t, witnessHits, genHits, required)
}

// cronMatcher is a small independent matcher for the fixed cron expressions
// exercised by the DST oracle.
type scheduleRapidCron struct {
	expr                 string
	minutes, hours       []int
	dom, month, dow      []int
	domRestricted        bool
	dowRestricted        bool
	subDaily             bool
	fixedMinute, fixedHH int
}

func scheduleRapidParseField(field string, lo, hi int) ([]int, bool, bool) {
	if field == "*" {
		out := make([]int, 0, hi-lo+1)
		for v := lo; v <= hi; v++ {
			out = append(out, v)
		}
		return out, false, true
	}
	if strings.HasPrefix(field, "*/") {
		step, err := strconv.Atoi(strings.TrimPrefix(field, "*/"))
		if err != nil || step <= 0 {
			return nil, true, false
		}
		var out []int
		for v := lo; v <= hi; v += step {
			out = append(out, v)
		}
		return out, true, true
	}
	var out []int
	for _, part := range strings.Split(field, ",") {
		if strings.Contains(part, "-") {
			ab := strings.Split(part, "-")
			if len(ab) != 2 {
				return nil, true, false
			}
			a, e1 := strconv.Atoi(ab[0])
			b, e2 := strconv.Atoi(ab[1])
			if e1 != nil || e2 != nil || b < a {
				return nil, true, false
			}
			for v := a; v <= b; v++ {
				if v == 7 && hi == 6 {
					v = 0
				}
				out = append(out, v)
			}
			continue
		}
		v, err := strconv.Atoi(part)
		if err != nil {
			return nil, true, false
		}
		if v == 7 && hi == 6 {
			v = 0
		}
		out = append(out, v)
	}
	return out, true, true
}

func scheduleRapidParseCron(expr string) (scheduleRapidCron, bool) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return scheduleRapidCron{}, false
	}
	c := scheduleRapidCron{expr: expr}
	var ok bool
	c.minutes, _, ok = scheduleRapidParseField(fields[0], 0, 59)
	if !ok {
		return scheduleRapidCron{}, false
	}
	c.hours, _, ok = scheduleRapidParseField(fields[1], 0, 23)
	if !ok {
		return scheduleRapidCron{}, false
	}
	c.dom, c.domRestricted, ok = scheduleRapidParseField(fields[2], 1, 31)
	if !ok {
		return scheduleRapidCron{}, false
	}
	c.month, _, ok = scheduleRapidParseField(fields[3], 1, 12)
	if !ok {
		return scheduleRapidCron{}, false
	}
	c.dow, c.dowRestricted, ok = scheduleRapidParseField(fields[4], 0, 6)
	if !ok {
		return scheduleRapidCron{}, false
	}
	c.subDaily = fields[0] == "*/30" && fields[1] == "*" && fields[2] == "*" && fields[3] == "*" && fields[4] == "*"
	if len(c.minutes) == 1 && len(c.hours) == 1 {
		c.fixedMinute, c.fixedHH = c.minutes[0], c.hours[0]
	} else {
		c.fixedMinute, c.fixedHH = -1, -1
	}
	return c, true
}

func scheduleRapidContains(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func scheduleRapidCronMatchesDay(c scheduleRapidCron, wall time.Time) bool {
	if !scheduleRapidContains(c.month, int(wall.Month())) {
		return false
	}
	domOK := scheduleRapidContains(c.dom, wall.Day())
	dow := int(wall.Weekday())
	if dow == 0 {
		dow = 7
	}
	if dow == 7 {
		dow = 0
	}
	dowOK := scheduleRapidContains(c.dow, dow)
	if c.domRestricted && c.dowRestricted {
		return domOK || dowOK
	}
	if c.domRestricted {
		return domOK
	}
	if c.dowRestricted {
		return dowOK
	}
	return true
}

func scheduleRapidCronOracle(expr string, after time.Time, loc *time.Location) time.Time {
	c, ok := scheduleRapidParseCron(expr)
	if !ok {
		return time.Time{}
	}
	if c.subDaily {
		at := after.In(loc)
		startWall := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
		var insts []time.Time
		seen := map[int64]bool{}
		for wall := startWall; wall.Before(startWall.AddDate(0, 0, 4)); wall = wall.Add(30 * time.Minute) {
			inst, _ := scheduleRapidWallInstant(wall, loc)
			if seen[inst.Unix()] {
				continue
			}
			seen[inst.Unix()] = true
			insts = append(insts, inst)
		}
		for i := 0; i < len(insts); i++ {
			for j := i + 1; j < len(insts); j++ {
				if insts[j].Before(insts[i]) {
					insts[i], insts[j] = insts[j], insts[i]
				}
			}
		}
		var kept []time.Time
		for _, inst := range insts {
			if len(kept) == 0 || inst.Sub(kept[len(kept)-1]) >= 30*time.Minute {
				kept = append(kept, inst)
			}
		}
		for _, inst := range kept {
			if inst.After(after) {
				return inst
			}
		}
		return time.Time{}
	}
	at := after.In(loc)
	startDate := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	maxDays := 1500
	if c.month == nil || len(c.month) == 0 {
		maxDays = 370
	}
	for i := 0; i < maxDays; i++ {
		day := startDate.AddDate(0, 0, i)
		if !scheduleRapidCronMatchesDay(c, day) {
			continue
		}
		var candidates []time.Time
		for _, h := range c.hours {
			for _, m := range c.minutes {
				wall := time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, time.UTC)
				inst, _ := scheduleRapidWallInstant(wall, loc)
				candidates = append(candidates, inst)
			}
		}
		for i := 0; i < len(candidates); i++ {
			for j := i + 1; j < len(candidates); j++ {
				if candidates[j].Before(candidates[i]) {
					candidates[i], candidates[j] = candidates[j], candidates[i]
				}
			}
		}
		for _, inst := range candidates {
			if inst.After(after) {
				return inst
			}
		}
	}
	return time.Time{}
}

var scheduleRapidCronRules = []string{
	"30 2 * * *", "30 1 * * *", "*/30 * * * *", "0 9 * * 1-5",
	"0 0 29 2 *", "0 0 31 * *", "0 0 1 1 *",
}

func scheduleRapidCronCheck(rt scheduleRapidTB, hits map[string]int, zone, expr string, after time.Time) time.Time {
	loc := scheduleRapidZone(rt, zone)
	hits["rule_"+expr]++
	hits["zone_"+zone]++
	want := scheduleRapidCronOracle(expr, after, loc)
	task := Task{Repeat: RepeatCron, Cron: expr, Enabled: true}
	got := task.Next(after, loc)
	if !got.Equal(want) {
		rt.Fatalf("Task.Next cron %q after %v in %s = %v, oracle %v", expr, after, zone, got, want)
	}
	if !want.IsZero() && !want.After(after) {
		rt.Fatalf("cron next not strictly after: %v <= %v", want, after)
	}
	if !want.IsZero() {
		hits["rule_next_ok"]++
		nextLocal := want.In(loc)
		if nextLocal.Day() == 29 && nextLocal.Month() == time.February {
			hits["cron_leap_day"]++
		}
		if nextLocal.Day() == 31 || (nextLocal.Day() == 1 && after.In(loc).Day() >= 28) {
			hits["cron_month_end"]++
		}
		if expr == "30 2 * * *" && scheduleRapidDSTZone(zone) && scheduleRapidSpringGapTime(zone) == "02:30" {
			afterLocal := after.In(loc)
			if nextLocal.Hour() == 3 && nextLocal.Minute() == 30 && nextLocal.Year() == afterLocal.Year() && nextLocal.Month() == afterLocal.Month() && nextLocal.Day() == afterLocal.Day() {
				hits["cron_spring_shift"]++
			}
		}
		if expr == "30 1 * * *" && scheduleRapidDSTZone(zone) {
			again := task.Next(want, loc)
			if !again.After(want) || again.Sub(want) < 23*time.Hour {
				rt.Fatalf("fall daily repeated on the same civil day: %v then %v", want, again)
			}
			if wantsSameFallDay(want, again, loc) {
				hits["cron_fall_once"]++
			}
		}
		if expr == "*/30 * * * *" && zone == "America/New_York" {
			fall := time.Date(2026, 11, 1, 4, 45, 0, 0, time.UTC)
			if want.Equal(time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC)) {
				second := task.Next(want, loc)
				third := task.Next(second, loc)
				if want.Equal(time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC)) &&
					second.Equal(time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)) &&
					third.Equal(time.Date(2026, 11, 1, 7, 0, 0, 0, time.UTC)) {
					hits["cron_fall_skip_second_pass"]++
				}
			}
			_ = fall
		}
	}
	if expr == "0 9 * * 1-5" && after.In(loc).Weekday() == time.Friday {
		hits["cron_weekday_skip"]++
	}
	return want
}

func wantsSameFallDay(a, b time.Time, loc *time.Location) bool {
	la, lb := a.In(loc), b.In(loc)
	return lb.After(la) && lb.Day() != la.Day()
}

func TestRapidCronNextDST(t *testing.T) {
	required := []string{
		"zone_America/New_York", "zone_Europe/London", "zone_Australia/Sydney",
		"zone_Asia/Shanghai", "zone_UTC", "rule_next_ok",
		"rule_30 2 * * *", "rule_30 1 * * *", "rule_*/30 * * * *",
		"rule_0 9 * * 1-5", "rule_0 0 29 2 *", "rule_0 0 31 * *", "rule_0 0 1 1 *",
		"cron_spring_shift", "cron_fall_once", "cron_fall_skip_second_pass",
		"cron_leap_day", "cron_month_end", "cron_weekday_skip",
	}
	witnessHits := map[string]int{}
	nySpring := time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC)
	nyFall := time.Date(2026, 11, 1, 4, 45, 0, 0, time.UTC)
	for _, w := range []struct {
		zone, expr string
		after      time.Time
	}{
		{"America/New_York", "30 2 * * *", nySpring},
		{"America/New_York", "30 1 * * *", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		{"America/New_York", "*/30 * * * *", nyFall},
		{"Europe/London", "30 2 * * *", time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC)},
		{"Australia/Sydney", "30 2 * * *", time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC)},
		{"Asia/Shanghai", "0 9 * * 1-5", time.Date(2026, 12, 18, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))},
		{"UTC", "0 0 29 2 *", time.Date(2028, 2, 28, 12, 0, 0, 0, time.UTC)},
		{"UTC", "0 0 31 * *", time.Date(2026, 1, 30, 12, 0, 0, 0, time.UTC)},
		{"UTC", "0 0 1 1 *", time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)},
	} {
		scheduleRapidCronCheck(t, witnessHits, w.zone, w.expr, w.after)
	}

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		type cronCase struct {
			kind, zone, expr string
		}
		cases := []cronCase{
			{"spring_daily", "America/New_York", "30 2 * * *"},
			{"spring_daily", "Australia/Sydney", "30 2 * * *"},
			{"fall_daily", "America/New_York", "30 1 * * *"},
			{"fall_daily", "Europe/London", "30 1 * * *"},
			{"fall_cron", "America/New_York", "*/30 * * * *"},
			{"spring_cron", "America/New_York", "*/30 * * * *"},
			{"weekday", "Asia/Shanghai", "0 9 * * 1-5"},
			{"leap", "UTC", "0 0 29 2 *"},
			{"month_end", "UTC", "0 0 31 * *"},
			{"new_year", "UTC", "0 0 1 1 *"},
		}
		offset := rapid.IntRange(0, len(cases)-1).Draw(rt, "offset")
		for i := 0; i < len(cases); i++ {
			c := cases[(i+offset)%len(cases)]
			loc := scheduleRapidZone(rt, c.zone)
			label := func(name string) string { return fmt.Sprintf("%s_%d", name, i) }
			var after time.Time
			switch c.kind {
			case "spring_daily":
				after = scheduleRapidTransitionAnchor(c.zone, "spring", loc).Add(time.Duration(rapid.IntRange(1, 30).Draw(rt, label("minute"))) * time.Minute)
			case "fall_daily":
				after = scheduleRapidTransitionAnchor(c.zone, "fall", loc).Add(time.Duration(rapid.IntRange(1, 30).Draw(rt, label("minute"))) * time.Minute)
			case "fall_cron":
				after = time.Date(2026, 11, 1, 4, 45, 0, 0, time.UTC)
			case "spring_cron":
				after = time.Date(2026, 3, 8, 6, 30, 0, 0, time.UTC).Add(time.Duration(rapid.IntRange(0, 30).Draw(rt, label("minute"))) * time.Minute)
			case "weekday":
				after = time.Date(2026, 12, 18, 10, 0, 0, 0, loc).Add(time.Duration(rapid.IntRange(0, 180).Draw(rt, label("minute"))) * time.Minute)
			case "leap":
				after = time.Date(2028, 2, 28, rapid.IntRange(0, 23).Draw(rt, label("hour")), 0, 0, 0, loc)
			case "month_end":
				after = time.Date(2026, 1, 30+rapid.IntRange(0, 1).Draw(rt, label("day")), rapid.IntRange(0, 23).Draw(rt, label("hour")), 0, 0, 0, loc)
			default:
				after = time.Date(2026, 12, 31, rapid.IntRange(0, 23).Draw(rt, label("hour")), 0, 0, 0, loc)
			}
			scheduleRapidCronCheck(rt, genHits, c.zone, c.expr, after)
		}
	})
	_ = nySpring
	scheduleRapidRequireHits(t, witnessHits, genHits, required)
}

// ---------------------------------------------------------------------------
// Lifecycle oracle: create / plan due / claim / fire / settle / pause /
// resume / re-arm / delete / manual run / stale drop
// ---------------------------------------------------------------------------

type scheduleRapidLifecycleOracle struct {
	repeat                 string
	enabled, deleted       bool
	clock, at, lastRun     int
	phase                  string
	occ                    int
	claimed, fired         []int
	claimCount, firedCount int
	planAnchor, planAt     int
	wait                   DelayedWait
	started                time.Time
	planDue                time.Time
	haveWait               bool
	base                   time.Time
	loc                    *time.Location
}

func (o *scheduleRapidLifecycleOracle) modeOk() bool {
	if o.repeat == "once" {
		return !o.enabled
	}
	return o.enabled
}

func (o *scheduleRapidLifecycleOracle) valid() bool {
	if o.deleted || o.lastRun != o.planAnchor {
		return false
	}
	if o.repeat == "once" {
		return !o.enabled && o.at == o.planAt
	}
	return o.enabled
}

func (o *scheduleRapidLifecycleOracle) executing() bool {
	return o.phase == "claimed" && scheduleRapidIntIn(o.fired, o.occ)
}

func scheduleRapidIntIn(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func (o *scheduleRapidLifecycleOracle) task() Task {
	t := Task{ID: "rapid-life", Title: "Rapid", Prompt: "Check", Repeat: o.repeat, Enabled: o.enabled, EveryMinutes: 60}
	if o.at > 0 {
		t.At = o.base.Add(time.Duration(o.at) * time.Hour)
	}
	if o.lastRun > 0 {
		t.LastRun = o.base.Add(time.Duration(o.lastRun) * time.Hour)
	}
	return t
}

func (o *scheduleRapidLifecycleOracle) now(clock int) time.Time {
	return o.base.Add(time.Duration(clock) * time.Hour)
}

func (o *scheduleRapidLifecycleOracle) invariants() error {
	if o.claimCount != len(o.claimed) {
		return fmt.Errorf("claimCount=%d claimed=%v", o.claimCount, o.claimed)
	}
	if o.firedCount != len(o.fired) {
		return fmt.Errorf("firedCount=%d fired=%v", o.firedCount, o.fired)
	}
	for _, f := range o.fired {
		if !scheduleRapidIntIn(o.claimed, f) {
			return fmt.Errorf("fired %d not claimed %v", f, o.claimed)
		}
	}
	for _, c := range o.claimed {
		if c < 1 || c > o.occ {
			return fmt.Errorf("claimed %d outside occurrence %d", c, o.occ)
		}
	}
	if o.repeat == "once" && (o.phase == "pending" || o.phase == "claimed" || o.phase == "done" || o.phase == "failed") && o.enabled {
		return fmt.Errorf("one-shot enabled in phase %s", o.phase)
	}
	if o.repeat == "interval" && o.occ > 0 && o.at <= o.lastRun {
		return fmt.Errorf("interval at=%d not after lastRun=%d", o.at, o.lastRun)
	}
	if (o.phase == "done" || o.phase == "failed") && !scheduleRapidIntIn(o.fired, o.occ) {
		return fmt.Errorf("settled phase %s without firing occurrence %d", o.phase, o.occ)
	}
	if o.phase == "claimed" && scheduleRapidIntIn(o.fired, o.occ) {
		if !o.valid() {
			return fmt.Errorf("executing occurrence with invalid anchor/mode at=%d anchor=%d last=%d", o.at, o.planAnchor, o.lastRun)
		}
	}
	if o.deleted && (o.enabled || o.phase != "idle") {
		return fmt.Errorf("deleted enabled=%v phase=%s", o.enabled, o.phase)
	}
	return nil
}

func scheduleRapidPermission(tasks []Task, started time.Time, wait DelayedWait) error {
	sc := &Schedule{Tasks: tasks, Loaded: true}
	kernel := dispatchKernel{
		state:   sc,
		verify:  func(context.Context, *scheduledDispatchTracker) error { return nil },
		stopped: func() bool { return false },
		logf:    func(string, ...any) {},
	}
	definition := ""
	taskID, repeat := "", ""
	if wait.Dispatch != nil {
		definition = wait.Dispatch.Definition
		taskID, repeat = wait.Dispatch.TaskID, wait.Dispatch.Repeat
	}
	dispatch := &scheduledDispatchTracker{
		ctx:        context.Background(),
		occurrence: started,
		definition: definition,
	}
	pt := Task{ID: taskID, Repeat: repeat, LastRun: started}
	if len(tasks) > 0 {
		pt = tasks[0]
	}
	return kernel.permission(pt, dispatch)(context.Background())
}

func scheduleRapidLifecycleChecks() dueChecks {
	return dueChecks{
		lang:      func() i18n.Lang { return i18n.En },
		blocked:   func(Task) bool { return false },
		backoff:   func(Task) (bool, bool) { return false, false },
		busy:      func(*Task, map[string]time.Time) bool { return false },
		ownerHold: func(Task, time.Time) time.Duration { return 0 },
		retire:    func(Task) bool { return true },
	}
}

func scheduleRapidLifecycleEnabled(o *scheduleRapidLifecycleOracle) []string {
	var acts []string
	add := func(cond bool, name string) {
		if cond {
			acts = append(acts, name)
		}
	}
	add(o.clock < 3, "tick")
	add(o.enabled && !o.deleted && (o.phase == "idle" || o.phase == "done" || o.phase == "failed") && o.at <= o.clock && o.occ < 2, "plan")
	add(o.phase == "pending" && !o.deleted && o.modeOk() && o.lastRun == o.planAnchor && (o.repeat != "once" || o.at == o.planAt), "claim")
	add(o.phase == "claimed" && scheduleRapidIntIn(o.claimed, o.occ) && !scheduleRapidIntIn(o.fired, o.occ), "fire")
	add(o.phase == "claimed" && scheduleRapidIntIn(o.fired, o.occ), "settle_ok")
	add(o.phase == "claimed" && scheduleRapidIntIn(o.fired, o.occ), "settle_fail")
	add(o.enabled && !o.deleted && !o.executing(), "pause")
	add(!o.enabled && !o.deleted && !o.executing() && (o.repeat == "interval" || (o.repeat == "once" && o.lastRun == 0 && o.phase == "idle")), "resume")
	add(o.repeat == "once" && !o.enabled && !o.deleted && o.lastRun > 0 && (o.phase == "done" || o.phase == "failed") && o.occ < 2 && o.clock < 3, "rearm_once")
	add(!o.deleted && !o.executing(), "delete")
	add(!o.deleted && (o.phase == "pending" || o.phase == "claimed") && !scheduleRapidIntIn(o.fired, o.occ) && o.clock > o.planAnchor, "manual_run")
	add((o.phase == "pending" || o.phase == "claimed") && !scheduleRapidIntIn(o.fired, o.occ) && !o.valid(), "drop_stale")
	add(o.phase == "claimed" && o.haveWait, "dup_claim")
	return acts
}

func scheduleRapidLifecycleStep(tb scheduleRapidTB, o *scheduleRapidLifecycleOracle, action string, hits map[string]int) {
	now := o.now(o.clock)
	switch action {
	case "tick":
		o.clock++
		hits["tick"]++
	case "plan":
		oldAt := o.at
		oldRepeat := o.repeat
		oldClock := o.clock
		oldOcc := o.occ
		task := o.task()
		sc := &Schedule{Tasks: []Task{task}}
		batch := sc.planDue(now, o.loc, scheduleRapidLifecycleChecks())
		if len(batch.due) != 1 || len(batch.tasks) != 1 {
			tb.Fatalf("planDue due=%d tasks=%d", len(batch.due), len(batch.tasks))
		}
		planned := batch.tasks[0]
		o.occ++
		o.phase = "pending"
		o.lastRun = oldClock
		o.planAnchor = oldClock
		o.planAt = oldAt
		if oldRepeat == "once" {
			o.enabled = false
			o.at = oldAt
			hits["plan_once"]++
		} else {
			o.at = oldAt + 1
			if o.at <= oldClock {
				o.at = oldClock + 1
			}
			o.enabled = true
			hits["plan_interval"]++
		}
		if o.phase != "pending" || o.occ != oldOcc+1 || planned.Enabled != o.enabled || !planned.LastRun.Equal(now) {
			tb.Fatalf("plan mismatch oracle=%+v planned=%+v", o, planned)
		}
		if !planned.At.Equal(o.base.Add(time.Duration(o.at) * time.Hour)) {
			tb.Fatalf("plan At=%v oracle at=%d", planned.At, o.at)
		}
		started := o.base.Add(time.Duration(oldClock) * time.Hour)
		dueAt := o.base.Add(time.Duration(oldAt) * time.Hour)
		wait := NewScheduledDispatchWait(planned, dueAt, started, now)
		if wait.ID == "" || wait.Dispatch == nil || wait.Dispatch.Definition == "" {
			tb.Fatalf("empty scheduled wait: %+v", wait)
		}
		o.wait, o.started, o.planDue, o.haveWait = wait, started, dueAt, true
		hits["plan"]++
	case "claim":
		if !o.haveWait {
			tb.Fatalf("claim without a planned wait")
		}
		o.phase = "claimed"
		o.claimed = append(o.claimed, o.occ)
		o.claimCount++
		hits["claim"]++
	case "fire":
		if !scheduleRapidIntIn(o.claimed, o.occ) || scheduleRapidIntIn(o.fired, o.occ) {
			tb.Fatalf("fire guard inconsistent oracle=%+v", o)
		}
		task := o.task()
		err := scheduleRapidPermission([]Task{task}, o.started, o.wait)
		if o.valid() {
			if err != nil {
				tb.Fatalf("valid fire permission = %v", err)
			}
			o.fired = append(o.fired, o.occ)
			o.firedCount++
			hits["fire_ok"]++
		} else {
			if !errors.Is(err, errOccurrenceCancelled) {
				tb.Fatalf("stale fire permission = %v, want errOccurrenceCancelled", err)
			}
			hits["fire_cancelled"]++
		}
		hits["fire"]++
	case "settle_ok", "settle_fail":
		cur := ScheduleRun{ID: "run", RefID: "rapid-life", Phase: assistantwire.ScheduleRunning, At: now}
		status := RunOK
		wantPhase := assistantwire.ScheduleSucceeded
		if action == "settle_fail" {
			status = RunFailed
			wantPhase = assistantwire.ScheduleFailed
		}
		if !cur.settle(ScheduleRun{Phase: assistantwire.ScheduleSucceeded}, status, "") || cur.Phase != wantPhase {
			tb.Fatalf("%s settle phase=%q want=%q", action, cur.Phase, wantPhase)
		}
		if action == "settle_ok" {
			o.phase = "done"
			hits["settle_ok"]++
		} else {
			o.phase = "failed"
			hits["settle_fail"]++
		}
	case "pause":
		task := o.task()
		next := task
		next.Enabled = false
		DisabledTransition(task, &next, now)
		if next.Enabled || next.DisabledAt.IsZero() {
			tb.Fatalf("pause enabled=%v disabledAt=%v", next.Enabled, next.DisabledAt)
		}
		o.enabled = false
		hits["pause"]++
	case "resume":
		task := o.task()
		task.Enabled = false
		task.DeterministicFails = 1
		task.FailureBackoffUntil = now.Add(time.Hour)
		next := task
		next.Enabled = true
		DisabledTransition(task, &next, now)
		if !next.Enabled || !next.DisabledAt.IsZero() || next.DeterministicFails != 0 || !next.FailureBackoffUntil.IsZero() {
			tb.Fatalf("resume enabled=%v disabledAt=%v fails=%d until=%v", next.Enabled, next.DisabledAt, next.DeterministicFails, next.FailureBackoffUntil)
		}
		o.enabled = true
		hits["resume"]++
	case "rearm_once":
		task := o.task()
		in := task
		in.Enabled = true
		in.At = o.base.Add(time.Duration(o.clock+1) * time.Hour)
		out := editTask(task, in, now)
		if err := CheckTask(&out, now); err != nil {
			tb.Fatalf("rearm CheckTask: %v", err)
		}
		if !out.Enabled || !out.At.Equal(in.At) {
			tb.Fatalf("rearm enabled=%v at=%v", out.Enabled, out.At)
		}
		o.enabled = true
		o.at = o.clock + 1
		o.phase = "idle"
		hits["rearm_once"]++
	case "delete":
		if o.haveWait && (o.phase == "pending" || o.phase == "claimed") {
			if err := scheduleRapidPermission(nil, o.started, o.wait); !errors.Is(err, errOccurrenceCancelled) {
				tb.Fatalf("deleted permission = %v", err)
			}
			hits["delete_permission"]++
		}
		o.deleted = true
		o.enabled = false
		o.phase = "idle"
		hits["delete"]++
	case "manual_run":
		task := o.task()
		task.startManual(now)
		if o.repeat == RepeatInterval && !task.At.After(now) {
			task.advanceInterval(now)
		}
		if !task.LastRun.Equal(now) {
			tb.Fatalf("manual lastRun=%v", task.LastRun)
		}
		if o.repeat == "once" {
			o.enabled = false
		}
		if o.repeat == "interval" && !(o.at > o.clock) {
			o.at = o.clock + 1
		}
		o.lastRun = o.clock
		if !task.At.Equal(o.base.Add(time.Duration(o.at) * time.Hour)) {
			tb.Fatalf("manual At=%v oracle at=%d", task.At, o.at)
		}
		if o.haveWait {
			if err := scheduleRapidPermission([]Task{task}, o.started, o.wait); !errors.Is(err, errOccurrenceCancelled) {
				tb.Fatalf("manual fenced permission = %v", err)
			}
			hits["manual_fence"]++
		}
		hits["manual_run"]++
	case "drop_stale":
		if err := scheduleRapidPermission([]Task{o.task()}, o.started, o.wait); !errors.Is(err, errOccurrenceCancelled) {
			tb.Fatalf("drop stale permission = %v", err)
		}
		o.phase = "idle"
		hits["drop_stale"]++
	case "dup_claim":
		task := o.task()
		first := NewScheduledDispatchWait(task, o.planDue, o.started, o.started)
		again := NewScheduledDispatchWait(task, o.planDue, o.started, now)
		if first.ID == "" || first.ID != o.wait.ID || again.ID != first.ID {
			tb.Fatalf("wait identity changed: first=%s again=%s want=%s", first.ID, again.ID, o.wait.ID)
		}
		hits["dup_claim"]++
	default:
		tb.Fatalf("unknown lifecycle action %q", action)
	}
	if err := o.invariants(); err != nil {
		tb.Fatalf("invariants after %s: %v", action, err)
	}
}

func scheduleRapidLifecycleScript(t *testing.T, hits map[string]int, zone, repeat string, actions []string) {
	t.Helper()
	loc := scheduleRapidZone(t, zone)
	o := &scheduleRapidLifecycleOracle{
		repeat: repeat, enabled: true, phase: "idle", at: 1,
		base: time.Date(2026, 12, 15, 10, 0, 0, 0, loc), loc: loc,
	}
	for _, action := range actions {
		scheduleRapidLifecycleStep(t, o, action, hits)
	}
	hits["zone_"+zone]++
}

func TestRapidLifecycleSequences(t *testing.T) {
	required := []string{
		"tick", "plan", "plan_once", "plan_interval", "claim", "fire",
		"fire_ok", "fire_cancelled", "settle_ok", "settle_fail", "pause",
		"resume", "rearm_once", "delete", "delete_permission", "manual_run",
		"manual_fence", "drop_stale", "dup_claim",
		"zone_America/New_York", "zone_Europe/London", "zone_Australia/Sydney",
		"zone_Asia/Shanghai", "zone_UTC",
	}
	witnessHits := map[string]int{}
	scripts := []struct {
		zone, repeat string
		actions      []string
	}{
		{"America/New_York", "once", []string{
			"tick", "plan", "claim", "fire", "settle_ok", "rearm_once",
			"tick", "plan", "claim", "fire", "settle_fail",
		}},
		{"Europe/London", "interval", []string{
			"tick", "plan", "claim", "fire", "settle_fail", "tick", "plan",
			"claim", "fire", "settle_ok",
		}},
		{"Australia/Sydney", "interval", []string{
			"tick", "plan", "claim", "dup_claim", "pause", "fire", "drop_stale",
			"resume", "claim", "fire", "settle_ok",
		}},
		{"Asia/Shanghai", "interval", []string{
			"tick", "plan", "claim", "tick", "manual_run", "fire", "drop_stale",
		}},
		{"UTC", "once", []string{"tick", "plan", "claim", "delete"}},
	}
	for _, s := range scripts {
		scheduleRapidLifecycleScript(t, witnessHits, s.zone, s.repeat, s.actions)
	}

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		cases := []struct {
			kind, zone string
		}{
			{"once_chain", "America/New_York"},
			{"interval_chain", "Europe/London"},
			{"pause_chain", "Australia/Sydney"},
			{"manual_chain", "Asia/Shanghai"},
			{"delete_chain", "UTC"},
			{"random_walk", "America/New_York"},
		}
		offset := rapid.IntRange(0, len(cases)-1).Draw(rt, "offset")
		for i := 0; i < len(cases); i++ {
			c := cases[(i+offset)%len(cases)]
			label := func(name string) string { return fmt.Sprintf("%s_%d", name, i) }
			zone, repeat := c.zone, "interval"
			var actions []string
			switch c.kind {
			case "once_chain":
				repeat = "once"
				actions = []string{"tick", "plan", "claim", "fire", "settle_ok", "rearm_once", "tick", "plan", "claim", "fire"}
				if rapid.Bool().Draw(rt, label("dup")) {
					actions = append(actions[:3], append([]string{"dup_claim"}, actions[3:]...)...)
				}
			case "interval_chain":
				repeat = "interval"
				actions = []string{"tick", "plan", "claim", "fire", "settle_fail", "tick", "plan", "claim", "fire", "settle_ok"}
			case "pause_chain":
				repeat = "interval"
				actions = []string{"tick", "plan", "claim", "dup_claim", "pause", "fire", "drop_stale", "resume", "claim", "fire", "settle_ok"}
			case "manual_chain":
				repeat = "interval"
				actions = []string{"tick", "plan", "claim", "tick", "manual_run", "fire", "drop_stale"}
			case "delete_chain":
				repeat = rapid.SampledFrom([]string{"once", "interval"}).Draw(rt, label("repeat"))
				actions = []string{"tick", "plan", "claim", "delete"}
			default:
				zone = rapid.SampledFrom(scheduleRapidZones).Draw(rt, label("zone"))
				repeat = rapid.SampledFrom([]string{"once", "interval"}).Draw(rt, label("repeat"))
				scheduleRapidLifecycleRandom(rt, genHits, zone, repeat, rapid.IntRange(4, 12).Draw(rt, label("steps")))
				continue
			}
			scheduleRapidLifecycleScriptRapid(rt, genHits, zone, repeat, actions)
		}
	})
	scheduleRapidRequireHits(t, witnessHits, genHits, required)
}

func scheduleRapidLifecycleScriptRT(rt *rapid.T, hits map[string]int, zone, repeat string, actions []string) {
	scheduleRapidLifecycleScriptRapid(rt, hits, zone, repeat, actions)
}

func scheduleRapidLifecycleScriptRapid(tb scheduleRapidTB, hits map[string]int, zone, repeat string, actions []string) {
	loc := scheduleRapidZone(tb, zone)
	o := &scheduleRapidLifecycleOracle{
		repeat: repeat, enabled: true, phase: "idle", at: 1,
		base: time.Date(2026, 12, 15, 10, 0, 0, 0, loc), loc: loc,
	}
	for _, action := range actions {
		scheduleRapidLifecycleStep(tb, o, action, hits)
	}
	hits["zone_"+zone]++
}

func scheduleRapidLifecycleRandom(tb scheduleRapidTB, hits map[string]int, zone, repeat string, steps int) {
	loc := scheduleRapidZone(tb, zone)
	o := &scheduleRapidLifecycleOracle{
		repeat: repeat, enabled: true, phase: "idle", at: 1,
		base: time.Date(2026, 12, 15, 10, 0, 0, 0, loc), loc: loc,
	}
	rt, ok := tb.(*rapid.T)
	for i := 0; i < steps; i++ {
		acts := scheduleRapidLifecycleEnabled(o)
		if len(acts) == 0 {
			break
		}
		action := acts[0]
		if ok {
			action = rapid.SampledFrom(acts).Draw(rt, fmt.Sprintf("action%d", i))
		}
		scheduleRapidLifecycleStep(tb, o, action, hits)
	}
	hits["zone_"+zone]++
}

// ---------------------------------------------------------------------------
// Retry oracle: deterministic backoff and RetryCancelled
// ---------------------------------------------------------------------------

type scheduleRapidLaterRun struct {
	clock    int
	evidence string
}

type scheduleRapidRetryOracle struct {
	repeat                     string
	enabled, deleted           bool
	clock, fails, backoffUntil int
	failClock                  int
	admitted                   bool
	admittedAt                 int
	retryState                 string
	retries, failures          int
	laterRuns                  []scheduleRapidLaterRun
	loc                        *time.Location
	base                       time.Time
}

func (o *scheduleRapidRetryOracle) now() time.Time {
	return o.base.Add(time.Duration(o.clock) * 5 * time.Minute)
}

func (o *scheduleRapidRetryOracle) slot(t time.Time) int {
	return int(t.Sub(o.base) / (5 * time.Minute))
}

func (o *scheduleRapidRetryOracle) modeOk() bool {
	if o.repeat == "once" {
		return !o.enabled
	}
	return o.enabled
}

func (o *scheduleRapidRetryOracle) task() Task {
	return Task{
		ID: "rapid-retry", Title: "Retry", Prompt: "Check", Repeat: o.repeat, Enabled: o.enabled,
		At: o.now().Add(time.Hour), DeterministicFails: o.fails,
		FailureBackoffUntil: o.base.Add(time.Duration(o.backoffUntil) * 5 * time.Minute),
	}
}

func (o *scheduleRapidRetryOracle) failedRun() ScheduleRun {
	return ScheduleRun{
		ID: "run-f", RefID: "rapid-retry", At: o.base.Add(time.Duration(o.failClock) * 5 * time.Minute),
		Status: RunFailed, Phase: assistantwire.ScheduleFailed,
	}
}

func (o *scheduleRapidRetryOracle) provenLater() bool {
	for _, row := range o.laterRuns {
		if row.clock > o.failClock && (row.evidence == "session" || row.evidence == "delivery_unknown") {
			return true
		}
	}
	return false
}

func (o *scheduleRapidRetryOracle) proofEvidence() string {
	for i := len(o.laterRuns) - 1; i >= 0; i-- {
		row := o.laterRuns[i]
		if row.clock > o.failClock && (row.evidence == "session" || row.evidence == "delivery_unknown") {
			return row.evidence
		}
	}
	return ""
}

func (o *scheduleRapidRetryOracle) latestLaterEvidence() string {
	for i := len(o.laterRuns) - 1; i >= 0; i-- {
		if o.laterRuns[i].clock > o.failClock {
			return o.laterRuns[i].evidence
		}
	}
	return ""
}

func (o *scheduleRapidRetryOracle) runs() []ScheduleRun {
	runs := []ScheduleRun{o.failedRun()}
	for _, row := range o.laterRuns {
		later := ScheduleRun{
			ID: "run-later", RefID: "rapid-retry", At: o.base.Add(time.Duration(row.clock) * 5 * time.Minute),
			Status: RunOK, SessionID: "s1", Phase: assistantwire.ScheduleSucceeded,
		}
		switch row.evidence {
		case "skipped":
			later.Status, later.SessionID, later.Phase = RunSkipped, "", assistantwire.ScheduleSkipped
		case "unproven":
			later.Status, later.SessionID = RunOK, ""
		case "delivery_unknown":
			later.SessionID, later.DeliveryUnknown = "", true
		}
		runs = append(runs, later)
	}
	return runs
}

func scheduleRapidScheduledRetryCancelled(task Task, found bool, failed ScheduleRun, runs []ScheduleRun, now time.Time) string {
	projected := make([]scheduledrun.RetryRun, len(runs))
	for i, run := range runs {
		projected[i] = scheduledrun.NewRetryRun(run.RefID, run.At, run.Status, run.SessionID, run.DeliveryUnknown)
	}
	return scheduledrun.RetryCancelled(
		scheduledrun.NewRetryTask(task.ID, task.At, task.Enabled, task.Repeat == RepeatOnce), found,
		scheduledrun.NewRetryRun(failed.RefID, failed.At, failed.Status, failed.SessionID, failed.DeliveryUnknown),
		projected, now)
}

func (o *scheduleRapidRetryOracle) invariants() error {
	if o.fails == 0 && (o.backoffUntil != 0 || o.failClock != 0) {
		return fmt.Errorf("fails=0 backoff=%d failClock=%d", o.backoffUntil, o.failClock)
	}
	if o.fails > 0 {
		delay := 2
		if o.fails == 1 {
			delay = 1
		}
		if o.backoffUntil <= o.failClock || o.backoffUntil != o.failClock+delay {
			return fmt.Errorf("fails=%d failClock=%d backoff=%d", o.fails, o.failClock, o.backoffUntil)
		}
	}
	if o.admitted && (o.fails == 0 || o.admittedAt < o.backoffUntil || o.clock < o.backoffUntil) {
		return fmt.Errorf("admitted=%v fails=%d admittedAt=%d clock=%d backoff=%d", o.admitted, o.fails, o.admittedAt, o.clock, o.backoffUntil)
	}
	for _, row := range o.laterRuns {
		if row.clock <= o.failClock {
			return fmt.Errorf("later evidence=%q at clock=%d without a newer run (failClock=%d)", row.evidence, row.clock, o.failClock)
		}
		switch row.evidence {
		case "skipped", "unproven", "session", "delivery_unknown":
		default:
			return fmt.Errorf("unknown later evidence %q", row.evidence)
		}
	}
	if o.retryState == "done" {
		if o.deleted || o.provenLater() || !o.modeOk() {
			return fmt.Errorf("done retry with deleted=%v proof=%v failClock=%d modeOk=%v", o.deleted, o.provenLater(), o.failClock, o.modeOk())
		}
		if !o.admitted || o.admittedAt < o.backoffUntil || o.clock < o.backoffUntil || o.retries == 0 {
			return fmt.Errorf("done retry before admission: admitted=%v admittedAt=%d clock=%d backoff=%d retries=%d", o.admitted, o.admittedAt, o.clock, o.backoffUntil, o.retries)
		}
	}
	if o.retryState == "cancelled" && !(o.deleted || o.provenLater() || !o.modeOk()) {
		return fmt.Errorf("cancelled retry still permitted")
	}
	if o.retries > o.failures || o.retries > 2 || o.failures > 2 {
		return fmt.Errorf("retries=%d failures=%d", o.retries, o.failures)
	}
	return nil
}

func scheduleRapidRetryEnabled(o *scheduleRapidRetryOracle) []string {
	var acts []string
	add := func(cond bool, name string) {
		if cond {
			acts = append(acts, name)
		}
	}
	add(o.clock < 3, "tick")
	add((o.retryState == "none" || o.retryState == "pending") && o.failures < 2 && o.fails < 2, "fail")
	add(o.fails > 0 && o.retryState == "pending" && o.clock >= o.backoffUntil, "admit")
	add(o.retryState == "pending" && o.admitted, "settle_ok")
	add(o.enabled && !o.deleted && (o.retryState == "none" || o.retryState == "pending"), "pause")
	add(!o.enabled && !o.deleted && o.repeat == "interval" && (o.retryState == "none" || o.retryState == "pending"), "resume")
	add(o.repeat == "once" && !o.enabled && !o.deleted && (o.retryState == "none" || o.retryState == "pending") && o.clock < 3, "rearm_once")
	add(!o.deleted && (o.retryState == "none" || o.retryState == "pending"), "delete")
	if o.retryState == "pending" && o.clock > o.failClock {
		acts = append(acts, "later_skipped", "later_unproven", "later_session", "later_delivery_unknown")
	}
	add(o.retryState == "pending" && o.retries < 2 && !o.deleted && o.admitted && o.clock >= o.backoffUntil && !o.provenLater() && o.modeOk(), "retry_attempt")
	add(o.retryState == "pending" && (o.deleted || o.provenLater() || !o.modeOk()), "cancel_retry")
	return acts
}

func scheduleRapidRetryStep(tb scheduleRapidTB, o *scheduleRapidRetryOracle, action string, hits map[string]int) {
	now := o.now()
	switch action {
	case "tick":
		o.clock++
		hits["tick"]++
	case "fail":
		fails, until := o.fails, o.task().FailureBackoffUntil
		failures := o.failures
		code := schedulebackoff.Apply(&fails, &until, RunFailed, proto.TurnErrorModelRoute, now)
		if code != proto.TurnErrorModelRoute {
			tb.Fatalf("backoff code = %q", code)
		}
		oldFails := o.fails
		o.fails++
		o.failures++
		o.failClock = o.clock
		delay := 2
		if o.fails == 1 {
			delay = 1
		}
		o.backoffUntil = o.clock + delay
		o.admitted = false
		o.retryState = "pending"
		o.laterRuns = nil
		if o.repeat == "once" {
			o.enabled = false
		}
		wantUntil := o.base.Add(time.Duration(o.backoffUntil) * 5 * time.Minute)
		if fails != oldFails+1 || failures+1 != o.failures || !until.Equal(wantUntil) {
			tb.Fatalf("Apply = (%d, %v) want (%d, %v)", fails, until, oldFails+1, wantUntil)
		}
		hits["fail"]++
	case "admit":
		task := o.task()
		if schedulebackoff.Active(task.FailureBackoffUntil, now) {
			tb.Fatalf("Active true when admitted")
		}
		next := now.Add(10 * time.Minute)
		if got := schedulebackoff.ClampNext(true, next, task.FailureBackoffUntil, now); !got.Equal(next) {
			tb.Fatalf("ClampNext = %v, want %v", got, next)
		}
		o.admitted = true
		o.admittedAt = o.clock
		hits["admit"]++
	case "settle_ok":
		fails := o.fails
		until := o.task().FailureBackoffUntil
		if code := schedulebackoff.Apply(&fails, &until, RunOK, "", now); code != "" || fails != 0 || !until.IsZero() {
			tb.Fatalf("settle reset = (%d, %v, %q)", fails, until, code)
		}
		o.fails = 0
		o.backoffUntil = 0
		o.failClock = 0
		o.admitted = false
		o.admittedAt = 0
		o.retryState = "none"
		o.laterRuns = nil
		hits["settle_ok"]++
	case "pause":
		task := o.task()
		next := task
		next.Enabled = false
		DisabledTransition(task, &next, now)
		if next.Enabled || next.DisabledAt.IsZero() {
			tb.Fatalf("retry pause enabled=%v", next.Enabled)
		}
		if o.retryState == "pending" && o.repeat == "interval" {
			why := scheduleRapidScheduledRetryCancelled(next, true, o.failedRun(), o.runs(), now)
			want := "switched off"
			if o.provenLater() {
				want = "run again"
			}
			if why != want {
				tb.Fatalf("paused retry reason = %q, want %q", why, want)
			}
		}
		o.enabled = false
		hits["pause"]++
	case "resume":
		task := o.task()
		task.Enabled = false
		next := task
		next.Enabled = true
		DisabledTransition(task, &next, now)
		if !next.Enabled || next.DeterministicFails != 0 || !next.FailureBackoffUntil.IsZero() {
			tb.Fatalf("retry resume enabled=%v fails=%d until=%v", next.Enabled, next.DeterministicFails, next.FailureBackoffUntil)
		}
		o.enabled = true
		o.fails = 0
		o.backoffUntil = 0
		o.failClock = 0
		o.admitted = false
		o.admittedAt = 0
		hits["resume"]++
	case "rearm_once":
		task := o.task()
		in := task
		in.Enabled = true
		in.At = now.Add(time.Hour)
		out := editTask(task, in, now)
		if !out.Enabled || out.DeterministicFails != 0 || !out.FailureBackoffUntil.IsZero() {
			tb.Fatalf("retry rearm = %+v", out)
		}
		o.enabled = true
		o.fails = 0
		o.backoffUntil = 0
		o.failClock = 0
		o.admitted = false
		o.admittedAt = 0
		hits["rearm_once"]++
	case "delete":
		o.deleted = true
		o.enabled = false
		hits["delete"]++
	case "later_skipped", "later_unproven", "later_session", "later_delivery_unknown":
		if o.retryState != "pending" || o.clock <= o.failClock {
			tb.Fatalf("later run unavailable at clock=%d failClock=%d state=%s", o.clock, o.failClock, o.retryState)
		}
		ev := strings.TrimPrefix(action, "later_")
		if o.provenLater() && (ev == "skipped" || ev == "unproven") {
			hits["proof_overwritten_by_"+ev]++
		}
		o.laterRuns = append(o.laterRuns, scheduleRapidLaterRun{clock: o.clock, evidence: ev})
		hits["later_"+ev]++
	case "retry_attempt":
		task := o.task()
		if schedulebackoff.Active(task.FailureBackoffUntil, now) {
			tb.Fatalf("retry attempt while backoff active at clock=%d until=%v", o.clock, task.FailureBackoffUntil)
		}
		if !o.admitted || o.clock < o.backoffUntil {
			tb.Fatalf("retry attempt before admission: admitted=%v clock=%d backoff=%d", o.admitted, o.clock, o.backoffUntil)
		}
		if why := scheduleRapidScheduledRetryCancelled(task, true, o.failedRun(), o.runs(), now); why != "" {
			tb.Fatalf("retry rejected: %q", why)
		}
		if o.provenLater() {
			tb.Fatalf("retry permitted after proven newer run %q", o.proofEvidence())
		}
		if ev := o.latestLaterEvidence(); ev != "" {
			hits["retry_after_later_"+ev]++
		}
		o.retryState = "done"
		o.retries++
		hits["retry_attempt"]++
		hits["retry_after_admission"]++
	case "cancel_retry":
		task := o.task()
		found := !o.deleted
		why := scheduleRapidScheduledRetryCancelled(task, found, o.failedRun(), o.runs(), now)
		if why == "" {
			tb.Fatalf("cancel retry permitted")
		}
		if o.deleted {
			if why != "deleted" {
				tb.Fatalf("deleted cancel reason = %q", why)
			}
			hits["cancel_deleted"]++
		} else if o.provenLater() {
			if why != "run again" {
				tb.Fatalf("proven later cancellation reason = %q", why)
			}
			hits["cancel_later_"+o.proofEvidence()]++
		} else if o.repeat == "once" && o.enabled {
			if !strings.HasPrefix(why, "moved to ") && why != "re-armed and already due" {
				tb.Fatalf("rearmed cancel reason = %q", why)
			}
			hits["cancel_rearmed"]++
		} else if o.repeat == "interval" && !o.enabled {
			if why != "switched off" {
				tb.Fatalf("switched off cancel reason = %q", why)
			}
			hits["cancel_switched_off"]++
		} else {
			tb.Fatalf("unexpected cancellation reason %q state=%+v", why, o)
		}
		o.retryState = "cancelled"
		hits["cancel_retry"]++
	default:
		tb.Fatalf("unknown retry action %q", action)
	}
	if err := o.invariants(); err != nil {
		tb.Fatalf("invariants after %s: %v", action, err)
	}
}

func scheduleRapidRetryRun(tb scheduleRapidTB, hits map[string]int, zone, repeat string, actions []string) {
	loc := scheduleRapidZone(tb, zone)
	o := &scheduleRapidRetryOracle{
		repeat: repeat, enabled: true, retryState: "none",
		base: time.Date(2026, 12, 15, 10, 0, 0, 0, loc), loc: loc,
	}
	for _, action := range actions {
		scheduleRapidRetryStep(tb, o, action, hits)
	}
	hits["zone_"+zone]++
}

func TestRapidRetryBackoffCancellation(t *testing.T) {
	required := []string{
		"tick", "fail", "admit", "settle_ok", "pause", "resume", "rearm_once",
		"delete", "later_skipped", "later_unproven", "later_session", "later_delivery_unknown",
		"retry_attempt", "retry_after_admission", "retry_after_later_skipped", "retry_after_later_unproven",
		"proof_overwritten_by_skipped", "proof_overwritten_by_unproven",
		"cancel_retry", "cancel_deleted", "cancel_later_session", "cancel_later_delivery_unknown",
		"cancel_rearmed", "cancel_switched_off",
		"zone_America/New_York", "zone_Europe/London", "zone_Australia/Sydney",
		"zone_Asia/Shanghai", "zone_UTC",
	}
	witnessHits := map[string]int{}
	scripts := []struct {
		zone, repeat string
		actions      []string
	}{
		{"America/New_York", "interval", []string{"fail", "tick", "admit", "retry_attempt"}},
		{"Europe/London", "interval", []string{"fail", "tick", "admit", "settle_ok"}},
		{"Australia/Sydney", "interval", []string{"fail", "pause", "resume"}},
		{"Asia/Shanghai", "once", []string{"fail", "rearm_once", "cancel_retry"}},
		{"UTC", "once", []string{"fail", "delete", "cancel_retry"}},
		{"UTC", "interval", []string{"fail", "tick", "later_skipped", "admit", "retry_attempt"}},
		{"UTC", "interval", []string{"fail", "tick", "later_unproven", "admit", "retry_attempt"}},
		{"UTC", "interval", []string{"fail", "tick", "later_session", "cancel_retry"}},
		{"UTC", "interval", []string{"fail", "tick", "later_delivery_unknown", "cancel_retry"}},
		{"UTC", "interval", []string{"fail", "tick", "later_session", "later_skipped", "cancel_retry"}},
		{"UTC", "interval", []string{"fail", "tick", "later_delivery_unknown", "later_unproven", "cancel_retry"}},
		{"UTC", "interval", []string{"pause", "resume"}},
		{"UTC", "interval", []string{"fail", "pause", "cancel_retry"}},
	}
	for _, s := range scripts {
		scheduleRapidRetryRun(t, witnessHits, s.zone, s.repeat, s.actions)
	}

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		cases := []struct {
			kind, zone, repeat string
		}{
			{"done", "America/New_York", "once"},
			{"admit_success", "Europe/London", "interval"},
			{"pause_resume", "Australia/Sydney", "interval"},
			{"rearm_cancel", "Asia/Shanghai", "once"},
			{"delete_cancel", "UTC", "once"},
			{"later_skipped_done", "UTC", "interval"},
			{"later_unproven_done", "UTC", "interval"},
			{"later_session_cancel", "UTC", "interval"},
			{"later_delivery_cancel", "UTC", "interval"},
			{"overwrite_session_skipped", "UTC", "interval"},
			{"overwrite_delivery_unproven", "UTC", "interval"},
			{"switched_off_cancel", "America/New_York", "interval"},
			{"random_walk", "Europe/London", "interval"},
		}
		offset := rapid.IntRange(0, len(cases)-1).Draw(rt, "offset")
		for i := 0; i < len(cases); i++ {
			c := cases[(i+offset)%len(cases)]
			label := func(name string) string { return fmt.Sprintf("%s_%d", name, i) }
			zone, repeat := c.zone, c.repeat
			switch c.kind {
			case "done":
				scheduleRapidRetryRun(rt, genHits, zone, repeat, []string{"fail", "tick", "admit", "retry_attempt"})
			case "admit_success":
				scheduleRapidRetryRun(rt, genHits, zone, repeat, []string{"fail", "tick", "admit", "settle_ok"})
			case "pause_resume":
				scheduleRapidRetryRun(rt, genHits, zone, repeat, []string{"fail", "pause", "resume"})
			case "rearm_cancel":
				scheduleRapidRetryRun(rt, genHits, zone, repeat, []string{"fail", "rearm_once", "cancel_retry"})
			case "delete_cancel":
				repeat = rapid.SampledFrom([]string{"once", "interval"}).Draw(rt, label("repeat"))
				scheduleRapidRetryRun(rt, genHits, zone, repeat, []string{"fail", "delete", "cancel_retry"})
			case "later_skipped_done":
				scheduleRapidRetryRun(rt, genHits, zone, repeat, []string{"fail", "tick", "later_skipped", "admit", "retry_attempt"})
			case "later_unproven_done":
				scheduleRapidRetryRun(rt, genHits, zone, repeat, []string{"fail", "tick", "later_unproven", "admit", "retry_attempt"})
			case "later_session_cancel":
				scheduleRapidRetryRun(rt, genHits, zone, repeat, []string{"fail", "tick", "later_session", "cancel_retry"})
			case "later_delivery_cancel":
				scheduleRapidRetryRun(rt, genHits, zone, repeat, []string{"fail", "tick", "later_delivery_unknown", "cancel_retry"})
			case "overwrite_session_skipped":
				scheduleRapidRetryRun(rt, genHits, zone, repeat, []string{"fail", "tick", "later_session", "later_skipped", "cancel_retry"})
			case "overwrite_delivery_unproven":
				scheduleRapidRetryRun(rt, genHits, zone, repeat, []string{"fail", "tick", "later_delivery_unknown", "later_unproven", "cancel_retry"})
			case "switched_off_cancel":
				scheduleRapidRetryRun(rt, genHits, zone, repeat, []string{"fail", "pause", "cancel_retry"})
			default:
				zone = rapid.SampledFrom(scheduleRapidZones).Draw(rt, label("zone"))
				repeat = rapid.SampledFrom([]string{"once", "interval"}).Draw(rt, label("repeat"))
				scheduleRapidRetryRandom(rt, genHits, zone, repeat, rapid.IntRange(3, 8).Draw(rt, label("steps")))
			}
		}
	})
	scheduleRapidRequireHits(t, witnessHits, genHits, required)
}

func scheduleRapidRetryRandom(rt *rapid.T, hits map[string]int, zone, repeat string, steps int) {
	loc := scheduleRapidZone(rt, zone)
	o := &scheduleRapidRetryOracle{
		repeat: repeat, enabled: true, retryState: "none",
		base: time.Date(2026, 12, 15, 10, 0, 0, 0, loc), loc: loc,
	}
	for i := 0; i < steps; i++ {
		acts := scheduleRapidRetryEnabled(o)
		if len(acts) == 0 {
			break
		}
		action := rapid.SampledFrom(acts).Draw(rt, fmt.Sprintf("action%d", i))
		scheduleRapidRetryStep(rt, o, action, hits)
	}
	hits["zone_"+zone]++
}

// ---------------------------------------------------------------------------
// Settle and CAS merge oracles
// ---------------------------------------------------------------------------

func TestRapidSettleOracle(t *testing.T) {
	required := []string{
		"progress_running", "mark_unconfirmed", "finish_success",
		"finish_failure", "skip_run", "late_rejected", "phase_overtaken_true",
		"phase_overtaken_false", "merge_confirmed_wins",
	}
	witnessHits := map[string]int{}
	check := func(tb scheduleRapidTB, hits map[string]int, seed string, actions []string) {
		phase := "accepted"
		seen := map[string]bool{}
		cur := ScheduleRun{ID: "rapid-settle", RefID: "t1", Phase: assistantwire.ScheduleAccepted}
		for _, action := range actions {
			switch action {
			case "start":
				if phase != "accepted" {
					tb.Fatalf("%s: start from %s", seed, phase)
				}
				if !cur.settle(ScheduleRun{Phase: assistantwire.ScheduleRunning}, "", "") || cur.Phase != assistantwire.ScheduleRunning {
					tb.Fatalf("%s: progress running phase=%q", seed, cur.Phase)
				}
				phase = "running"
				hits["progress_running"]++
			case "unconfirmed":
				if phase != "accepted" && phase != "running" {
					tb.Fatalf("%s: unconfirmed from %s", seed, phase)
				}
				if !cur.settle(ScheduleRun{Phase: assistantwire.ScheduleUnconfirmed}, "", "") || cur.Phase != assistantwire.ScheduleUnconfirmed {
					tb.Fatalf("%s: unconfirmed phase=%q", seed, cur.Phase)
				}
				phase = "unconfirmed"
				hits["mark_unconfirmed"]++
			case "success":
				if phase == "succeeded" || phase == "failed" || phase == "skipped" {
					tb.Fatalf("%s: success from terminal %s", seed, phase)
				}
				if !cur.settle(ScheduleRun{Phase: assistantwire.ScheduleSucceeded}, RunOK, "") || cur.Phase != assistantwire.ScheduleSucceeded {
					tb.Fatalf("%s: success phase=%q", seed, cur.Phase)
				}
				phase = "succeeded"
				seen["succeeded"] = true
				hits["finish_success"]++
			case "failure":
				if phase == "succeeded" || phase == "failed" || phase == "skipped" {
					tb.Fatalf("%s: failure from terminal %s", seed, phase)
				}
				if !cur.settle(ScheduleRun{Phase: assistantwire.ScheduleFailed}, RunFailed, "boom") || cur.Phase != assistantwire.ScheduleFailed {
					tb.Fatalf("%s: failure phase=%q", seed, cur.Phase)
				}
				phase = "failed"
				seen["failed"] = true
				hits["finish_failure"]++
			case "skip":
				if phase != "accepted" && phase != "running" {
					tb.Fatalf("%s: skip from %s", seed, phase)
				}
				if !cur.settle(ScheduleRun{}, RunSkipped, "until") || cur.Phase != assistantwire.ScheduleSkipped {
					tb.Fatalf("%s: skip phase=%q", seed, cur.Phase)
				}
				phase = "skipped"
				seen["skipped"] = true
				hits["skip_run"]++
			case "late":
				if len(seen) == 0 {
					tb.Fatalf("%s: late before terminal", seed)
				}
				before := cur.Phase
				if cur.settle(ScheduleRun{Phase: assistantwire.ScheduleRunning}, "", "") || cur.Phase != before {
					tb.Fatalf("%s: late progress overwrote %s", seed, before)
				}
				hits["late_rejected"]++
			}
			if len(seen) > 1 {
				tb.Fatalf("%s: multiple terminal outcomes %v", seed, seen)
			}
			if term := phase == "succeeded" || phase == "failed" || phase == "skipped"; term && !seen[phase] {
				tb.Fatalf("%s: terminal %s not recorded", seed, phase)
			}
		}
		if phase == "succeeded" || phase == "failed" || phase == "skipped" {
			merged := mergeRunsDelta(
				[]ScheduleRun{{ID: "r", RefID: "t1", Phase: assistantwire.ScheduleAccepted, Status: RunOK}},
				[]ScheduleRun{{ID: "r", RefID: "t1", Phase: assistantwire.ScheduleFailed, Status: RunFailed}},
				[]ScheduleRun{{ID: "r", RefID: "t1", Phase: assistantwire.ScheduleRunning, Status: RunOK}},
				nil,
			)
			if len(merged) != 1 || merged[0].Phase != assistantwire.ScheduleFailed {
				tb.Fatalf("%s: confirmed merge = %+v", seed, merged)
			}
			hits["merge_confirmed_wins"]++
			base := ScheduleRun{ID: "r", RefID: "t1", Phase: assistantwire.ScheduleAccepted, Status: RunOK}
			if phaseOvertaken(base.Phase, assistantwire.ScheduleRunning, assistantwire.ScheduleFailed) {
				hits["phase_overtaken_true"]++
			} else {
				tb.Fatalf("%s: phaseOvertaken missed confirmed failure", seed)
			}
			if phaseOvertaken(base.Phase, assistantwire.ScheduleFailed, assistantwire.ScheduleRunning) {
				tb.Fatalf("%s: phaseOvertaken accepted stale progress", seed)
			}
			hits["phase_overtaken_false"]++
		}
	}
	for _, script := range [][]string{
		{"start", "unconfirmed", "success", "late"},
		{"failure", "late"},
		{"skip", "late"},
		{"success", "late"},
	} {
		check(t, witnessHits, "witness", script)
	}
	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		scripts := [][]string{
			{"start", "unconfirmed", "success", "late"},
			{"failure", "late"},
			{"skip", "late"},
			{"success", "late"},
		}
		offset := rapid.IntRange(0, len(scripts)-1).Draw(rt, "offset")
		for i := 0; i < len(scripts); i++ {
			check(rt, genHits, fmt.Sprintf("script%d", i), scripts[(i+offset)%len(scripts)])
		}
		check(rt, genHits, "walk", scheduleRapidSettleRandomActions(rt, rapid.IntRange(2, 6).Draw(rt, "steps")))
	})
	scheduleRapidRequireHits(t, witnessHits, genHits, required)
}

func scheduleRapidSettleRandomActions(rt *rapid.T, steps int) []string {
	phase := "accepted"
	var actions []string
	for i := 0; i < steps; i++ {
		label := fmt.Sprintf("step%d", i)
		switch phase {
		case "accepted":
			next := rapid.SampledFrom([]string{"start", "unconfirmed", "success", "failure", "skip"}).Draw(rt, label)
			actions = append(actions, next)
			switch next {
			case "start":
				phase = "running"
			case "unconfirmed":
				phase = "unconfirmed"
			case "success":
				phase = "succeeded"
			case "failure":
				phase = "failed"
			default:
				phase = "skipped"
			}
		case "running":
			next := rapid.SampledFrom([]string{"unconfirmed", "success", "failure", "skip"}).Draw(rt, label)
			actions = append(actions, next)
			switch next {
			case "unconfirmed":
				phase = "unconfirmed"
			case "success":
				phase = "succeeded"
			case "failure":
				phase = "failed"
			default:
				phase = "skipped"
			}
		case "unconfirmed":
			next := rapid.SampledFrom([]string{"success", "failure"}).Draw(rt, label)
			actions = append(actions, next)
			if next == "success" {
				phase = "succeeded"
			} else {
				phase = "failed"
			}
		default:
			actions = append(actions, "late")
		}
	}
	return actions
}

type scheduleRapidCASOracle struct {
	storeRev, writerRev, writes int
	storeTitle, baseTitle       string
	storeStatus, baseStatus     string
	targetStatus                string
	titleEdited                 bool
	staleMerges, loaded         int
	staleRejects                int
}

func (o *scheduleRapidCASOracle) invariants() error {
	if o.storeRev != o.writes {
		return fmt.Errorf("storeRev=%d writes=%d", o.storeRev, o.writes)
	}
	if o.writerRev > o.storeRev {
		return fmt.Errorf("writerRev=%d > storeRev=%d", o.writerRev, o.storeRev)
	}
	if o.titleEdited && o.storeTitle != "v2" {
		return fmt.Errorf("titleEdited but storeTitle=%s", o.storeTitle)
	}
	if o.staleMerges > 0 && o.storeStatus == "none" {
		return fmt.Errorf("stale merge kept none status")
	}
	if o.loaded == 0 {
		if !(o.writerRev < o.storeRev && o.staleRejects > 0) {
			return fmt.Errorf("unloaded writerRev=%d storeRev=%d rejects=%d", o.writerRev, o.storeRev, o.staleRejects)
		}
	}
	if o.staleRejects > 0 && o.writerRev < o.storeRev && o.loaded == 1 {
		return fmt.Errorf("stale snapshot stayed loaded")
	}
	return nil
}

func TestRapidCASMergeOracle(t *testing.T) {
	required := []string{
		"load_writer", "concurrent_edit", "stage_ok", "stage_failed",
		"direct_commit", "stale_replay", "verify_stale", "reload",
		"merge_title_preserved", "merge_status_applied",
	}
	witnessHits := map[string]int{}
	check := func(tb scheduleRapidTB, hits map[string]int, seed string, actions []string, status string) {
		base := Task{ID: "cas", Title: "v1", Prompt: "Check", Repeat: RepeatInterval, EveryMinutes: 60}
		o := scheduleRapidCASOracle{
			storeTitle: "v1", baseTitle: "v1", storeStatus: "none",
			baseStatus: "none", targetStatus: "none", loaded: 1,
		}
		staleCheck := func() {
			// Merge diff replay matches mergeTasksDelta semantics on independent fields.
			if o.targetStatus != "none" {
				fresh := base
				fresh.Title = o.storeTitle
				if o.titleEdited {
					fresh.Title = "v2"
				}
				target := base
				target.Title = o.baseTitle
				target.LastStatus = o.targetStatus
				if o.targetStatus == "failed" {
					target.LastStatus = RunFailed
				} else {
					target.LastStatus = RunOK
				}
				merged := mergeTasksDelta([]Task{base}, []Task{target}, []Task{fresh})
				if len(merged) != 1 {
					tb.Fatalf("%s: merge len=%d", seed, len(merged))
				}
				if o.titleEdited && merged[0].Title != "v2" {
					tb.Fatalf("%s: merge lost fresh title: %+v", seed, merged[0])
				}
				if merged[0].LastStatus != target.LastStatus {
					tb.Fatalf("%s: merge status=%q want %q", seed, merged[0].LastStatus, target.LastStatus)
				}
				hits["merge_title_preserved"]++
				hits["merge_status_applied"]++
			}
		}
		execute := func(action string) {
			switch action {
			case "load":
				if o.loaded == 0 {
					tb.Fatalf("%s: load while unloaded", seed)
				}
				o.writerRev = o.storeRev
				o.baseTitle = o.storeTitle
				o.baseStatus = o.storeStatus
				o.targetStatus = "none"
				hits["load_writer"]++
			case "edit":
				if o.loaded == 0 || o.storeTitle != "v1" || o.storeRev >= 2 {
					tb.Fatalf("%s: concurrent edit unavailable storeTitle=%s rev=%d loaded=%d", seed, o.storeTitle, o.storeRev, o.loaded)
				}
				o.storeTitle = "v2"
				o.titleEdited = true
				o.storeRev++
				o.writes++
				hits["concurrent_edit"]++
			case "stage":
				if o.loaded == 0 || o.targetStatus != "none" {
					tb.Fatalf("%s: stage unavailable target=%s", seed, o.targetStatus)
				}
				o.targetStatus = status
				if status == "ok" {
					hits["stage_ok"]++
				} else {
					hits["stage_failed"]++
				}
			case "direct":
				if o.loaded == 0 || o.writerRev != o.storeRev || o.targetStatus == "none" || o.storeRev >= 2 {
					tb.Fatalf("%s: direct commit unavailable writerRev=%d storeRev=%d target=%s", seed, o.writerRev, o.storeRev, o.targetStatus)
				}
				staleCheck()
				if o.baseTitle != o.storeTitle {
					tb.Fatalf("%s: fresh direct title %s != %s", seed, o.baseTitle, o.storeTitle)
				}
				// Exercise the real atomic admission commit on the success path, not only stale CAS rejection.
				store := &traceAdmissionStore{tasksRev: int64(o.storeRev), waitsRev: 0, tasks: []Task{{
					ID: "cas", Title: o.storeTitle, Prompt: "Check", Repeat: RepeatInterval, EveryMinutes: 60,
				}}}
				sc := &Schedule{Tasks: cloneTasks(store.tasks), Loaded: true, tasksRev: int64(o.storeRev)}
				next := sc.Tasks[0]
				if o.targetStatus == "ok" {
					next.LastStatus = RunOK
				} else {
					next.LastStatus = RunFailed
				}
				if err := sc.commitDue(context.Background(), store, dueBatch{tasks: []Task{next}}, nil); err != nil || !sc.Loaded {
					tb.Fatalf("%s: direct commitDue=(%v, loaded=%v)", seed, err, sc.Loaded)
				}
				if store.saves != 1 || store.tasksRev != int64(o.storeRev+1) || sc.tasksRev != store.tasksRev ||
					len(store.tasks) != 1 || store.tasks[0].Title != o.storeTitle || store.tasks[0].LastStatus != next.LastStatus {
					tb.Fatalf("%s: direct commit persisted store=%+v sc.tasksRev=%d next=%+v", seed, store, sc.tasksRev, next)
				}
				o.storeStatus = o.targetStatus
				o.storeRev++
				o.writes++
				o.writerRev = o.storeRev
				o.baseStatus = o.targetStatus
				o.targetStatus = "none"
				hits["direct_commit"]++
			case "replay":
				if o.loaded == 0 || o.writerRev >= o.storeRev || o.targetStatus == "none" || o.storeRev >= 2 {
					tb.Fatalf("%s: stale replay unavailable writerRev=%d storeRev=%d target=%s", seed, o.writerRev, o.storeRev, o.targetStatus)
				}
				staleCheck()
				o.storeStatus = o.targetStatus
				o.storeRev++
				o.writes++
				o.writerRev = o.storeRev
				o.baseTitle = o.storeTitle
				o.baseStatus = o.targetStatus
				o.targetStatus = "none"
				o.staleMerges++
				hits["stale_replay"]++
			case "verify":
				if o.loaded == 0 || o.writerRev >= o.storeRev {
					tb.Fatalf("%s: verify unavailable writerRev=%d storeRev=%d", seed, o.writerRev, o.storeRev)
				}
				store := &traceAdmissionStore{tasksRev: int64(o.storeRev + 1), waitsRev: 1}
				sc := &Schedule{Tasks: []Task{base}, Loaded: true}
				err := sc.commitDue(context.Background(), store, dueBatch{tasks: sc.Tasks}, nil)
				if !errors.Is(err, ErrScheduleCASConflict) || sc.Loaded {
					tb.Fatalf("%s: stale commitDue=(%v, loaded=%v)", seed, err, sc.Loaded)
				}
				o.loaded = 0
				o.staleRejects++
				hits["verify_stale"]++
			case "reload":
				if o.loaded == 1 {
					tb.Fatalf("%s: reload while loaded", seed)
				}
				o.loaded = 1
				o.writerRev = o.storeRev
				o.baseTitle = o.storeTitle
				o.baseStatus = o.storeStatus
				o.targetStatus = "none"
				hits["reload"]++
			default:
				tb.Fatalf("%s: unknown cas action %q", seed, action)
			}
			if err := o.invariants(); err != nil {
				tb.Fatalf("%s after %s: %v", seed, action, err)
			}
		}
		for _, action := range actions {
			execute(action)
		}
	}
	script := func(string) []string {
		return []string{"load", "edit", "stage", "replay"}
	}
	check(t, witnessHits, "w1", script("ok"), "ok")
	check(t, witnessHits, "w2", []string{"edit", "load", "stage", "direct"}, "ok")
	check(t, witnessHits, "w3", []string{"edit", "verify", "reload"}, "ok")
	check(t, witnessHits, "w4", []string{"stage", "direct"}, "failed")
	check(t, witnessHits, "w5", []string{"load", "edit", "stage", "replay"}, "failed")

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		cases := []struct {
			actions []string
			status  string
		}{
			{[]string{"load", "edit", "stage", "replay"}, "ok"},
			{[]string{"edit", "load", "stage", "direct"}, "ok"},
			{[]string{"edit", "verify", "reload"}, "ok"},
			{[]string{"stage", "direct"}, "failed"},
			{[]string{"load", "edit", "stage", "replay"}, "failed"},
		}
		offset := rapid.IntRange(0, len(cases)-1).Draw(rt, "offset")
		for i := 0; i < len(cases); i++ {
			c := cases[(i+offset)%len(cases)]
			check(rt, genHits, fmt.Sprintf("case%d", i), c.actions, c.status)
		}
	})
	scheduleRapidRequireHits(t, witnessHits, genHits, required)
}

// ---------------------------------------------------------------------------
// Skip-next fence oracle and calendar until/busy planner checks
// ---------------------------------------------------------------------------

type scheduleRapidSkipOracle struct {
	repeat                string
	enabled               bool
	timeOfDay, cron, zone string
	weekdays              []int
	everyMinutes          int
	at, skipNext, until   time.Time
	skipToken, skipZone   string
	armedAt               time.Time
}

func (o *scheduleRapidSkipOracle) task() Task {
	t := Task{
		ID: "rapid-skip", Title: "Skip", Prompt: "Check", Repeat: o.repeat,
		Enabled: o.enabled, Time: o.timeOfDay, Weekdays: append([]int{}, o.weekdays...),
		Cron: o.cron, EveryMinutes: o.everyMinutes, At: o.at, Until: o.until,
		SkipNextAt: o.skipNext, SkipNextToken: o.skipToken, SkipNextZone: o.skipZone,
		ArmedAt: o.armedAt,
	}
	return t
}

func (o *scheduleRapidSkipOracle) skipMatches(loc *time.Location) bool {
	if o.skipNext.IsZero() || o.skipToken == "" || !o.enabled {
		return false
	}
	if !o.until.IsZero() && !o.skipNext.Before(o.until) {
		return false
	}
	if o.repeat == RepeatInterval {
		return o.everyMinutes >= minEvery && o.everyMinutes <= MaxEvery && o.skipNext.Equal(o.at)
	}
	return (o.repeat == RepeatDaily || o.repeat == RepeatCron) && o.skipZone == loc.String() && !o.armedAt.After(o.skipNext)
}

func (o *scheduleRapidSkipOracle) keepSkipFrom(old Task) {
	// Oracle state computes what a title/prompt/rule edit preserves.
	if old.SkipNextAt.IsZero() || old.Repeat != o.repeat || old.Enabled != o.enabled || !o.enabled {
		o.skipNext, o.skipToken, o.skipZone = time.Time{}, "", ""
		return
	}
	if !o.until.IsZero() && !old.SkipNextAt.Before(o.until) {
		o.skipNext, o.skipToken, o.skipZone = time.Time{}, "", ""
		return
	}
	switch o.repeat {
	case RepeatDaily:
		if old.Time != o.timeOfDay || !scheduleRapidEqualInts(old.Weekdays, o.weekdays) {
			o.skipNext, o.skipToken, o.skipZone = time.Time{}, "", ""
			return
		}
	case RepeatCron:
		if old.Cron != o.cron {
			o.skipNext, o.skipToken, o.skipZone = time.Time{}, "", ""
			return
		}
	case RepeatInterval:
		if old.EveryMinutes != o.everyMinutes || !old.At.Equal(o.at) {
			o.skipNext, o.skipToken, o.skipZone = time.Time{}, "", ""
			return
		}
	default:
		o.skipNext, o.skipToken, o.skipZone = time.Time{}, "", ""
		return
	}
	o.skipNext, o.skipToken, o.skipZone = old.SkipNextAt, old.SkipNextToken, old.SkipNextZone
}

func scheduleRapidEqualInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func scheduleRapidSkipCheck(tb scheduleRapidTB, hits map[string]int, o *scheduleRapidSkipOracle, old Task, loc *time.Location) {
	task := o.task()
	task.keepSkipFrom(old)
	o.keepSkipFrom(old)
	if task.SkipNextAt != o.skipNext || task.SkipNextToken != o.skipToken || task.SkipNextZone != o.skipZone {
		tb.Fatalf("keepSkipFrom skip=(%v,%q,%q), oracle=(%v,%q,%q)", task.SkipNextAt, task.SkipNextToken, task.SkipNextZone, o.skipNext, o.skipToken, o.skipZone)
	}
	if task.SkipNextAt.IsZero() {
		hits["skip_cleared"]++
	} else {
		hits["skip_kept"]++
	}
	if got, want := task.skipMatches(loc), o.skipMatches(loc); got != want {
		tb.Fatalf("skipMatches=%v want %v", got, want)
	}
	if o.skipMatches(loc) {
		hits["skip_matches"]++
		run := task.ConsumeOwnerSkip(i18n.En)
		if !run.OwnerSkipped || run.Status != RunSkipped || !run.Due.Equal(o.skipNext) {
			tb.Fatalf("ConsumeOwnerSkip run=%+v want due=%v", run, o.skipNext)
		}
		if o.repeat == RepeatInterval {
			if !task.At.Equal(o.skipNext.Add(time.Duration(o.everyMinutes) * time.Minute)) {
				tb.Fatalf("owner skip interval At=%v", task.At)
			}
			hits["skip_consume_interval"]++
		} else if task.CalendarCursor != nil {
			hits["skip_consume_calendar_cursor"]++
		} else if !task.LastRun.IsZero() {
			hits["skip_consume_calendar_run"]++
		}
		if task.SkipNextAt.IsZero() && task.SkipNextToken == "" && task.SkipNextZone == "" {
			hits["skip_marker_cleared"]++
		}
	} else {
		hits["skip_miss"]++
	}
	if (o.repeat == RepeatDaily || o.repeat == RepeatCron) && !task.SkipNextAt.IsZero() {
		other := ""
		for _, z := range scheduleRapidZones {
			if z != task.SkipNextZone {
				other = z
				break
			}
		}
		otherLoc := scheduleRapidZone(tb, other)
		if task.skipMatches(otherLoc) {
			tb.Fatalf("calendar skip matched foreign zone %s (marker %s)", other, task.SkipNextZone)
		}
		hits["skip_zone_fenced"]++
	}
}

func scheduleRapidSkipCursorCheck(tb scheduleRapidTB, hits map[string]int) {
	loc := time.UTC
	due := time.Date(2026, 12, 16, 9, 0, 0, 0, loc)
	earlier := time.Date(2026, 12, 15, 9, 0, 0, 0, loc)
	task := Task{ID: "cursor", Repeat: RepeatDaily, Enabled: true, Time: "09:00",
		LastRun: due.Add(2 * time.Hour), CalendarCursor: &earlier,
		SkipNextAt: due, SkipNextToken: "tok", SkipNextZone: "UTC"}
	run := task.ConsumeOwnerSkip(i18n.En)
	if !run.OwnerSkipped || task.CalendarCursor == nil || !task.CalendarCursor.Equal(due) || !task.LastRun.Equal(due.Add(2*time.Hour)) {
		tb.Fatalf("owner skip cursor = %+v lastRun=%v cursor=%v", run, task.LastRun, task.CalendarCursor)
	}
	hits["skip_consume_calendar_cursor"]++
	hits["skip_marker_cleared"]++
}

func scheduleRapidSkipCase(tb scheduleRapidTB, hits map[string]int, repeat, edit, zone string) {
	loc := scheduleRapidZone(tb, zone)
	after := time.Date(2026, 12, 15, 10, 0, 0, 0, loc)
	o := &scheduleRapidSkipOracle{
		repeat: repeat, enabled: true, timeOfDay: "09:00", cron: "0 9 * * *",
		everyMinutes: 30, at: after.Add(30 * time.Minute),
		until: after.Add(48 * time.Hour), armedAt: after.Add(-time.Hour),
	}
	if repeat == RepeatInterval {
		o.skipNext, o.skipToken = o.at, "tok"
	} else {
		o.skipNext, o.skipToken, o.skipZone = after.Add(24*time.Hour), "tok", loc.String()
	}
	old := o.task()
	switch edit {
	case "title":
		hits["keep_title_edit"]++
	case "time":
		o.timeOfDay = "10:00"
		hits["clear_time_change"]++
	case "cron":
		o.cron = "30 9 * * *"
		hits["clear_cron_change"]++
	case "every":
		o.everyMinutes = 60
		hits["clear_every_change"]++
	case "at":
		o.at = o.at.Add(time.Hour)
		hits["clear_at_change"]++
	case "repeat":
		switch repeat {
		case RepeatDaily:
			o.repeat = RepeatCron
		case RepeatCron:
			o.repeat = RepeatDaily
		default:
			o.repeat = RepeatOnce
		}
		hits["clear_repeat_change"]++
	case "disabled":
		o.enabled = false
		hits["clear_disabled"]++
	case "until":
		o.until = o.skipNext.Add(-time.Minute)
		hits["clear_until"]++
	case "disabled_until":
		o.enabled = false
		o.until = o.skipNext.Add(-time.Minute)
		hits["clear_disabled"]++
		hits["clear_until"]++
	default:
		tb.Fatalf("unknown skip edit %q", edit)
	}
	// Oracle prediction: rule changes clear the marker through keepSkipFrom.
	scheduleRapidSkipCheck(tb, hits, o, old, loc)
}

func scheduleRapidSkipZoneChange(tb scheduleRapidTB, hits map[string]int, zone string) {
	loc := scheduleRapidZone(tb, zone)
	after := time.Date(2026, 12, 15, 10, 0, 0, 0, loc)
	o := &scheduleRapidSkipOracle{
		repeat: RepeatDaily, enabled: true, timeOfDay: "09:00",
		until: after.Add(48 * time.Hour), armedAt: after.Add(-time.Hour),
		skipNext: after.Add(24 * time.Hour), skipToken: "tok", skipZone: loc.String(),
	}
	old := o.task()
	foreign := "UTC"
	if zone == "UTC" {
		foreign = "America/New_York"
	}
	foreignLoc := scheduleRapidZone(tb, foreign)
	scheduleRapidSkipCheck(tb, hits, o, old, foreignLoc)
	hits["skip_zone_mismatch"]++
}

func scheduleRapidSkipPlanCheck(tb scheduleRapidTB, hits map[string]int, zone string) {
	loc := scheduleRapidZone(tb, zone)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, loc)
	checks := scheduleRapidLifecycleChecks()
	foreign := "UTC"
	if zone == "UTC" {
		foreign = "America/New_York"
	}
	foreignLoc := scheduleRapidZone(tb, foreign)
	// A marker saved in another zone does not match here; real planDue clears it.
	daily := Task{
		ID: "plan-skip-clear", Repeat: RepeatDaily, Enabled: true, Time: "09:00",
		Weekdays: []int{1, 2, 3, 4, 5, 6, 7}, ArmedAt: now.Add(-time.Hour),
		SkipNextAt: now.Add(24 * time.Hour), SkipNextToken: "tok", SkipNextZone: loc.String(),
	}
	clearSchedule := &Schedule{Tasks: []Task{daily}, Loaded: true}
	cleared := clearSchedule.planDue(now, foreignLoc, checks)
	if !cleared.changed || len(cleared.ownerSkips) != 0 || len(cleared.tasks) != 1 ||
		!cleared.tasks[0].SkipNextAt.IsZero() || cleared.tasks[0].SkipNextToken != "" || cleared.tasks[0].SkipNextZone != "" {
		tb.Fatalf("planDue foreign-zone skip clear: changed=%v ownerSkips=%v tasks=%+v", cleared.changed, cleared.ownerSkips, cleared.tasks)
	}
	hits["plan_clears_foreign_skip"]++
	// A matching marker whose instant has arrived is consumed by real planDue.
	dueSkip := time.Date(2026, 12, 15, 9, 0, 0, 0, loc)
	owed := Task{
		ID: "plan-skip-consume", Repeat: RepeatDaily, Enabled: true, Time: "09:00",
		Weekdays: []int{1, 2, 3, 4, 5, 6, 7}, ArmedAt: now.Add(-2 * time.Hour),
		SkipNextAt: dueSkip, SkipNextToken: "tok", SkipNextZone: loc.String(),
	}
	consumeSchedule := &Schedule{Tasks: []Task{owed}, Loaded: true}
	consumed := consumeSchedule.planDue(now, loc, checks)
	if !consumed.changed || len(consumed.ownerSkips) != 1 || len(consumed.tasks) != 1 {
		tb.Fatalf("planDue owner skip consume: changed=%v ownerSkips=%v tasks=%+v", consumed.changed, consumed.ownerSkips, consumed.tasks)
	}
	run := consumed.ownerSkips[0]
	if !run.OwnerSkipped || run.Status != RunSkipped || !run.Due.Equal(dueSkip.UTC()) {
		tb.Fatalf("planDue owner skip run = %+v, want due %v", run, dueSkip.UTC())
	}
	if !consumed.tasks[0].SkipNextAt.IsZero() || consumed.tasks[0].SkipNextToken != "" || consumed.tasks[0].SkipNextZone != "" {
		tb.Fatalf("planDue owner skip marker not cleared: %+v", consumed.tasks[0])
	}
	hits["plan_consumes_due_skip"]++
}

func TestRapidSkipNextAndUntil(t *testing.T) {
	required := []string{
		"skip_kept", "skip_cleared", "skip_matches", "skip_miss",
		"skip_consume_interval", "skip_consume_calendar_run",
		"skip_consume_calendar_cursor", "skip_marker_cleared", "skip_zone_fenced",
		"keep_title_edit", "clear_repeat_change", "clear_disabled",
		"clear_until", "clear_time_change", "clear_cron_change",
		"clear_every_change", "clear_at_change", "skip_zone_mismatch",
		"plan_clears_foreign_skip", "plan_consumes_due_skip",
	}
	type skipDeckCase struct{ repeat, edit string }
	deck := []skipDeckCase{
		{RepeatDaily, "title"}, {RepeatDaily, "time"}, {RepeatDaily, "disabled"},
		{RepeatDaily, "until"}, {RepeatDaily, "repeat"},
		{RepeatCron, "title"}, {RepeatCron, "cron"}, {RepeatCron, "disabled"},
		{RepeatCron, "until"}, {RepeatCron, "repeat"},
		{RepeatInterval, "title"}, {RepeatInterval, "every"}, {RepeatInterval, "at"},
		{RepeatInterval, "disabled"}, {RepeatInterval, "until"}, {RepeatInterval, "repeat"},
	}
	witnessHits := map[string]int{}
	for i, c := range deck {
		scheduleRapidSkipCase(t, witnessHits, c.repeat, c.edit, scheduleRapidZones[i%len(scheduleRapidZones)])
	}
	scheduleRapidSkipCursorCheck(t, witnessHits)
	scheduleRapidSkipZoneChange(t, witnessHits, "America/New_York")
	scheduleRapidSkipPlanCheck(t, witnessHits, "America/New_York")

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		offset := rapid.IntRange(0, len(deck)-1).Draw(rt, "offset")
		zone := rapid.SampledFrom(scheduleRapidZones).Draw(rt, "zone")
		for i := 0; i < len(deck); i++ {
			c := deck[(i+offset)%len(deck)]
			scheduleRapidSkipCase(rt, genHits, c.repeat, c.edit, zone)
		}
		scheduleRapidSkipCursorCheck(rt, genHits)
		zone = rapid.SampledFrom(scheduleRapidZones).Draw(rt, "zone_change")
		scheduleRapidSkipZoneChange(rt, genHits, zone)
		scheduleRapidSkipPlanCheck(rt, genHits, zone)
	})
	scheduleRapidRequireHits(t, witnessHits, genHits, required)
}

// ---------------------------------------------------------------------------
// Task edit and re-arm oracle (create/update transitions)
// ---------------------------------------------------------------------------

func scheduleRapidResetDeterministicOracle(t *Task) {
	t.DeterministicFails = 0
	t.FailureBackoffUntil = time.Time{}
}

func scheduleRapidResetBackoffOracle(t *Task) {
	scheduleRapidResetDeterministicOracle(t)
	t.EmptyAnswerFails = 0
	t.EmptyAnswerUntil = time.Time{}
	t.EmptyAnswerInput = ""
}

func scheduleRapidDisabledOracle(old Task, t *Task, now time.Time) {
	if t.Enabled {
		t.DisabledAt = time.Time{}
		if !old.Enabled {
			scheduleRapidResetBackoffOracle(t)
		}
		return
	}
	created := old.ID == "" || (!old.CreatedAt.IsZero() && old.CreatedAt.Equal(now) && old.LastRun.IsZero())
	if old.Enabled || created {
		t.DisabledAt = now.UTC()
	}
}

func scheduleRapidKeepSkipOracle(old Task, t *Task) {
	t.SkipNextAt, t.SkipNextZone, t.SkipNextToken = time.Time{}, "", ""
	if old.SkipNextAt.IsZero() || old.Repeat != t.Repeat || old.Enabled != t.Enabled || !t.Enabled {
		return
	}
	if !t.Until.IsZero() && !old.SkipNextAt.Before(t.Until) {
		return
	}
	switch t.Repeat {
	case RepeatDaily:
		if old.Time != t.Time || !scheduleRapidEqualInts(old.Weekdays, t.Weekdays) {
			return
		}
	case RepeatCron:
		if old.Cron != t.Cron {
			return
		}
	case RepeatInterval:
		if old.EveryMinutes != t.EveryMinutes || !old.At.Equal(t.At) {
			return
		}
	default:
		return
	}
	t.SkipNextAt, t.SkipNextZone, t.SkipNextToken = old.SkipNextAt, old.SkipNextZone, old.SkipNextToken
}

func scheduleRapidEditOracle(old, in Task, now time.Time) Task {
	t := old
	if old.Mode == "" || old.Mode == proto.TaskModeAgent {
		t.Mode = in.Mode
	}
	t.Title = in.Title
	if in.Tags == nil {
		t.Tags = nil
	} else {
		t.Tags = append([]string{}, in.Tags...)
	}
	t.Repeat, t.Enabled = in.Repeat, in.Enabled
	if in.Prompt != old.Prompt {
		t.Prompt, t.PromptSelections = in.Prompt, false
	}
	t.Time = in.Time
	t.Weekdays = in.Weekdays
	t.EveryMinutes, t.Cron = in.EveryMinutes, in.Cron
	t.CatchUpMinutes = in.CatchUpMinutes
	t.PermissionMode = in.PermissionMode
	t.Launcher, t.Model, t.Effort = "", "", ""
	scheduleRapidDisabledOracle(old, &t, now)
	if in.SessionID == "" {
		t.SessionID = ""
	}
	switch t.Repeat {
	case RepeatOnce:
		t.At = in.At
	case RepeatInterval:
		every := time.Duration(t.EveryMinutes) * time.Minute
		switch {
		case !in.At.IsZero() && in.At.After(now) && !in.At.Equal(old.At) && in.At.Before(now.Add(every)):
			t.At = in.At
			t.ArmedAt = now.UTC()
		case old.Repeat != RepeatInterval || old.EveryMinutes != t.EveryMinutes || !old.At.After(now) || (!old.Enabled && t.Enabled):
			t.At = now.Add(every)
		}
	}
	return t
}

func scheduleRapidRearmOracle(old Task, t *Task, now time.Time) {
	scheduleRapidDisabledOracle(old, t, now)
	scheduleRapidKeepSkipOracle(old, t)
	scheduleRapidResetDeterministicOracle(t)
	if t.Repeat != RepeatDaily && t.Repeat != RepeatCron {
		return
	}
	if !t.Enabled {
		return
	}
	if !old.Enabled || old.Repeat != t.Repeat || old.Time != t.Time ||
		!scheduleRapidEqualInts(old.Weekdays, t.Weekdays) || old.Cron != t.Cron {
		t.ArmedAt = now.UTC().Truncate(time.Minute).Add(-time.Nanosecond)
	}
}

func TestRapidTaskEditUpdate(t *testing.T) {
	required := []string{
		"edit_once", "edit_interval_keep", "edit_interval_new_rule",
		"edit_interval_explicit_start", "edit_interval_reenabled",
		"edit_enable_resets_backoff", "edit_disable_records_time",
		"edit_session_cleared", "edit_session_kept", "edit_launcher_cleared",
		"edit_prompt_changed", "edit_prompt_kept", "rearm_armed_new",
		"rearm_armed_retimed", "rearm_armed_weekdays", "rearm_armed_cron",
		"rearm_armed_reenabled", "rearm_unchanged", "rearm_disabled_unchanged",
		"rearm_interval_unchanged", "rearm_skip_kept", "rearm_skip_cleared",
	}
	witnessHits := map[string]int{}
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	base := Task{
		ID: "edit-task", Title: "Old", Prompt: "Old prompt", Repeat: RepeatInterval,
		EveryMinutes: 30, At: now.Add(20 * time.Minute), Enabled: true,
		SessionID: "s1", Launcher: "claude", Model: "m1", Effort: "high",
		PermissionMode: "default", LastStatus: RunOK, LastRun: now.Add(-time.Hour),
		CreatedBy: "assistant", CreatedAt: now.Add(-time.Hour),
		MachineID: "mac", RunMachineID: "server", RunSessionID: "own",
		DeterministicFails: 2, FailureBackoffUntil: now.Add(time.Hour),
		EmptyAnswerFails: 1, EmptyAnswerUntil: now.Add(time.Hour), EmptyAnswerInput: "fp",
		SkipNextAt: now.Add(20 * time.Minute), SkipNextToken: "tok", SkipNextZone: "",
	}
	edit := func(old, in Task) Task { return editTask(old, in, now) }
	rearm := func(old, in Task) Task {
		t := old
		t.Title, t.Prompt, t.Repeat, t.Enabled = in.Title, in.Prompt, in.Repeat, in.Enabled
		t.Time, t.Weekdays, t.EveryMinutes, t.Cron = in.Time, in.Weekdays, in.EveryMinutes, in.Cron
		t.Until = in.Until
		t.DisabledAt = old.DisabledAt
		Rearm(old, &t, now)
		return t
	}
	checkEdit := func(tb scheduleRapidTB, hits map[string]int, old, in Task) {
		got := edit(old, in)
		want := scheduleRapidEditOracle(old, in, now)
		if !reflect.DeepEqual(got, want) {
			tb.Fatalf("editTask mismatch\n got=%+v\nwant=%+v", got, want)
		}
		switch in.Repeat {
		case RepeatOnce:
			hits["edit_once"]++
		case RepeatInterval:
			if old.Repeat == RepeatInterval && old.EveryMinutes == in.EveryMinutes && old.At.After(now) && in.At.IsZero() {
				hits["edit_interval_keep"]++
			}
			explicitStart := !in.At.IsZero() && in.At.After(now) && !in.At.Equal(old.At) && in.At.Before(now.Add(time.Duration(in.EveryMinutes)*time.Minute))
			if explicitStart {
				hits["edit_interval_explicit_start"]++
			} else if old.Repeat != RepeatInterval || old.EveryMinutes != in.EveryMinutes || !old.At.After(now) || (!old.Enabled && in.Enabled) {
				hits["edit_interval_new_rule"]++
			}
			if !old.Enabled && in.Enabled {
				hits["edit_interval_reenabled"]++
			}
		}
		if old.Enabled && !in.Enabled && !got.DisabledAt.IsZero() {
			hits["edit_disable_records_time"]++
		}
		if !old.Enabled && in.Enabled && got.DeterministicFails == 0 && got.FailureBackoffUntil.IsZero() && got.EmptyAnswerFails == 0 && got.EmptyAnswerUntil.IsZero() && got.EmptyAnswerInput == "" {
			hits["edit_enable_resets_backoff"]++
		}
		if old.SessionID != "" && in.SessionID == "" && got.SessionID == "" {
			hits["edit_session_cleared"]++
		}
		if old.SessionID != "" && in.SessionID != "" && got.SessionID == old.SessionID {
			hits["edit_session_kept"]++
		}
		if old.Launcher != "" && got.Launcher == "" && got.Model == "" && got.Effort == "" {
			hits["edit_launcher_cleared"]++
		}
		if old.Prompt != in.Prompt && got.Prompt == in.Prompt && !got.PromptSelections {
			hits["edit_prompt_changed"]++
		}
		if old.Prompt == in.Prompt && got.Prompt == old.Prompt && got.PromptSelections == old.PromptSelections {
			hits["edit_prompt_kept"]++
		}
	}
	checkRearm := func(tb scheduleRapidTB, hits map[string]int, old, in Task) {
		got := rearm(old, in)
		want := old
		want.Title, want.Prompt, want.Repeat, want.Enabled = in.Title, in.Prompt, in.Repeat, in.Enabled
		want.Time, want.Weekdays, want.EveryMinutes, want.Cron = in.Time, in.Weekdays, in.EveryMinutes, in.Cron
		want.Until = in.Until
		want.Inbox, want.Push, want.Launcher, want.Model, want.Effort = old.Inbox, old.Push, old.Launcher, old.Model, old.Effort
		scheduleRapidRearmOracle(old, &want, now)
		if !reflect.DeepEqual(got, want) {
			tb.Fatalf("Rearm mismatch\n got=%+v\nwant=%+v", got, want)
		}
		calendar := got.Repeat == RepeatDaily || got.Repeat == RepeatCron
		if calendar && got.Enabled && (!old.Enabled || old.Repeat != got.Repeat || old.Time != got.Time || !scheduleRapidEqualInts(old.Weekdays, got.Weekdays) || old.Cron != got.Cron) {
			if old.Repeat != got.Repeat {
				hits["rearm_armed_new"]++
			}
			if old.Cron != got.Cron {
				hits["rearm_armed_cron"]++
			}
			if old.Time != got.Time {
				hits["rearm_armed_retimed"]++
			}
			if !scheduleRapidEqualInts(old.Weekdays, got.Weekdays) {
				hits["rearm_armed_weekdays"]++
			}
			if !old.Enabled {
				hits["rearm_armed_reenabled"]++
			}
		} else if calendar && got.Enabled {
			hits["rearm_unchanged"]++
		} else if calendar && !got.Enabled {
			hits["rearm_disabled_unchanged"]++
		} else {
			hits["rearm_interval_unchanged"]++
		}
		if !old.SkipNextAt.IsZero() && !got.SkipNextAt.IsZero() {
			hits["rearm_skip_kept"]++
		}
		if !old.SkipNextAt.IsZero() && got.SkipNextAt.IsZero() {
			hits["rearm_skip_cleared"]++
		}
	}
	editIn := base
	editIn.At = time.Time{}
	editIn.SessionID = ""
	checkEdit(t, witnessHits, base, editIn)
	keptSession := editIn
	keptSession.SessionID = "other"
	checkEdit(t, witnessHits, base, keptSession)
	checkEdit(t, witnessHits, base, Task{Title: "New", Prompt: "New prompt", Repeat: RepeatInterval, Enabled: true, EveryMinutes: 60})
	explicit := Task{Title: "New", Prompt: "Old prompt", Repeat: RepeatInterval, Enabled: true, EveryMinutes: 30, At: now.Add(10 * time.Minute)}
	checkEdit(t, witnessHits, base, explicit)
	off := base
	off.Enabled = false
	checkEdit(t, witnessHits, off, Task{Title: "New", Prompt: "Old prompt", Repeat: RepeatInterval, Enabled: true, EveryMinutes: 30})
	checkEdit(t, witnessHits, base, Task{Title: "New", Prompt: "Old prompt", Repeat: RepeatOnce, Enabled: false, At: now.Add(time.Hour)})
	daily := base
	daily.Repeat, daily.Time, daily.Weekdays, daily.Cron = RepeatDaily, "09:00", []int{1, 3}, ""
	checkRearm(t, witnessHits, base, Task{Title: "New", Prompt: "Old prompt", Repeat: RepeatDaily, Enabled: true, Time: "09:00"})
	checkRearm(t, witnessHits, daily, Task{Title: "Old", Prompt: "Old prompt", Repeat: RepeatDaily, Enabled: true, Time: "10:00"})
	checkRearm(t, witnessHits, daily, Task{Title: "Old", Prompt: "Old prompt", Repeat: RepeatDaily, Enabled: true, Time: "09:00", Weekdays: []int{1}})
	cron := base
	cron.Repeat, cron.Cron = RepeatCron, "0 9 * * *"
	checkRearm(t, witnessHits, cron, Task{Title: "Old", Prompt: "Old prompt", Repeat: RepeatCron, Enabled: true, Cron: "30 9 * * *"})
	checkRearm(t, witnessHits, off, Task{Title: "Old", Prompt: "Old prompt", Repeat: RepeatCron, Enabled: true, Cron: "0 9 * * *"})
	checkRearm(t, witnessHits, cron, Task{Title: "New", Prompt: "Old prompt", Repeat: RepeatCron, Enabled: true, Cron: "0 9 * * *"})
	checkRearm(t, witnessHits, base, Task{Title: "New", Prompt: "Old prompt", Repeat: RepeatInterval, Enabled: true, EveryMinutes: 30, At: base.At})
	disabledDaily := daily
	disabledDaily.Enabled = false
	checkRearm(t, witnessHits, disabledDaily, Task{Title: "Old", Prompt: "Old prompt", Repeat: RepeatDaily, Enabled: false, Time: "09:00", Weekdays: []int{1, 3}})

	genHits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		kinds := []string{
			"edit_once", "edit_interval_keep", "edit_interval_new",
			"edit_interval_explicit", "edit_interval_reenable",
			"rearm_cron_change", "rearm_daily_retime", "rearm_daily_weekdays",
			"rearm_daily_unchanged", "rearm_daily_reenabled",
			"rearm_daily_disabled", "rearm_interval_unchanged",
			"rearm_repeat_change",
		}
		offset := rapid.IntRange(0, len(kinds)-1).Draw(rt, "offset")
		for i := 0; i < len(kinds); i++ {
			kind := kinds[(i+offset)%len(kinds)]
			label := func(name string) string { return fmt.Sprintf("%s_%d", name, i) }
			old := base
			old.Enabled = rapid.Bool().Draw(rt, label("oldEnabled"))
			old.Title = rapid.SampledFrom([]string{"Old", "New", ""}).Draw(rt, label("oldTitle"))
			in := old
			in.Title = rapid.SampledFrom([]string{"A", "B", ""}).Draw(rt, label("inTitle"))
			in.Prompt = rapid.SampledFrom([]string{old.Prompt, "Changed", "Another"}).Draw(rt, label("inPrompt"))
			in.SessionID = rapid.SampledFrom([]string{"", "s1", "s2"}).Draw(rt, label("inSession"))
			switch kind {
			case "edit_once":
				in.Repeat = RepeatOnce
				in.Enabled = rapid.Bool().Draw(rt, label("enabled"))
				in.At = now.Add(time.Duration(rapid.IntRange(-30, 60).Draw(rt, label("at"))) * time.Minute)
				checkEdit(rt, genHits, old, in)
			case "edit_interval_keep":
				old.Repeat, old.EveryMinutes = RepeatInterval, 30
				old.At = now.Add(20 * time.Minute)
				old.Enabled = true
				in.Enabled = true
				in.Repeat, in.EveryMinutes, in.At = RepeatInterval, 30, time.Time{}
				checkEdit(rt, genHits, old, in)
			case "edit_interval_new":
				old.Repeat, old.EveryMinutes = RepeatInterval, 30
				old.At = now.Add(20 * time.Minute)
				in.Repeat, in.EveryMinutes, in.At = RepeatInterval, 60, time.Time{}
				checkEdit(rt, genHits, old, in)
			case "edit_interval_explicit":
				old.Repeat, old.EveryMinutes = RepeatInterval, 30
				old.At = now.Add(20 * time.Minute)
				in.Repeat, in.EveryMinutes = RepeatInterval, 30
				in.At = now.Add(time.Duration(rapid.IntRange(1, 29).Draw(rt, label("explicit"))) * time.Minute)
				checkEdit(rt, genHits, old, in)
			case "edit_interval_reenable":
				old.Repeat, old.EveryMinutes = RepeatInterval, 30
				old.At = now.Add(20 * time.Minute)
				old.Enabled = false
				in.Enabled = true
				in.Repeat, in.EveryMinutes, in.At = RepeatInterval, 30, time.Time{}
				checkEdit(rt, genHits, old, in)
			case "rearm_cron_change":
				old.Repeat, old.Cron, old.Enabled = RepeatCron, "0 9 * * *", true
				in.Repeat, in.Cron, in.Enabled = RepeatCron, "30 9 * * *", true
				checkRearm(rt, genHits, old, in)
			case "rearm_daily_retime":
				old.Repeat, old.Time, old.Weekdays, old.Enabled = RepeatDaily, "09:00", []int{1, 3}, true
				in.Repeat, in.Time, in.Weekdays, in.Enabled = RepeatDaily, "10:00", []int{1, 3}, true
				checkRearm(rt, genHits, old, in)
			case "rearm_daily_weekdays":
				old.Repeat, old.Time, old.Weekdays, old.Enabled = RepeatDaily, "09:00", []int{1, 3}, true
				in.Repeat, in.Time, in.Weekdays, in.Enabled = RepeatDaily, "09:00", []int{2, 4}, true
				checkRearm(rt, genHits, old, in)
			case "rearm_daily_unchanged":
				old.Repeat, old.Time, old.Weekdays, old.Enabled = RepeatDaily, "09:00", []int{1, 3}, true
				in.Repeat, in.Time, in.Weekdays, in.Enabled = RepeatDaily, "09:00", []int{1, 3}, true
				checkRearm(rt, genHits, old, in)
			case "rearm_daily_reenabled":
				old.Repeat, old.Time, old.Weekdays, old.Enabled = RepeatDaily, "09:00", []int{1, 3}, false
				in.Repeat, in.Time, in.Weekdays, in.Enabled = RepeatDaily, "09:00", []int{1, 3}, true
				checkRearm(rt, genHits, old, in)
			case "rearm_daily_disabled":
				old.Repeat, old.Time, old.Weekdays, old.Enabled = RepeatDaily, "09:00", []int{1, 3}, false
				in.Repeat, in.Time, in.Weekdays, in.Enabled = RepeatDaily, "09:00", []int{1, 3}, false
				checkRearm(rt, genHits, old, in)
			case "rearm_repeat_change":
				old.Repeat, old.Enabled = RepeatInterval, true
				old.At = now.Add(20 * time.Minute)
				in.Repeat, in.Enabled = RepeatDaily, true
				in.Time, in.Weekdays = "09:00", []int{1, 3}
				checkRearm(rt, genHits, old, in)
			default:
				old.Repeat, old.EveryMinutes, old.Enabled = RepeatInterval, 30, true
				old.At = now.Add(20 * time.Minute)
				in.Repeat, in.EveryMinutes, in.At, in.Enabled = RepeatInterval, 30, old.At, true
				checkRearm(rt, genHits, old, in)
			}
		}
	})
	scheduleRapidRequireHits(t, witnessHits, genHits, required)
}
