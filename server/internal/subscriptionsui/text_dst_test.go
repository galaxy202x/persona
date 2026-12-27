package subscriptionsui

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

func TestWhenRelativeDayLabelsAcrossDST(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatal(err)
	}
	lordHowe, err := time.LoadLocation("Australia/Lord_Howe")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		loc  *time.Location
		now  time.Time
		at   time.Time
		want string
	}{
		{
			name: "spring-forward day: tomorrow is labeled tomorrow, not today",
			loc:  la,
			now:  time.Date(2026, 3, 8, 10, 0, 0, 0, la),
			at:   time.Date(2026, 3, 9, 8, 15, 0, 0, la),
			want: "tomorrow 08:15",
		},
		{
			name: "day after spring-forward: yesterday is labeled yesterday, not today",
			loc:  la,
			now:  time.Date(2026, 3, 9, 10, 0, 0, 0, la),
			at:   time.Date(2026, 3, 8, 20, 30, 0, 0, la),
			want: "yesterday 20:30",
		},
		{
			name: "two days ahead across spring-forward is labeled with date, not tomorrow",
			loc:  la,
			now:  time.Date(2026, 3, 8, 10, 0, 0, 0, la),
			at:   time.Date(2026, 3, 10, 9, 0, 0, 0, la),
			want: "3/10 09:00",
		},
		{
			name: "two days behind across spring-forward is labeled with date, not yesterday",
			loc:  la,
			now:  time.Date(2026, 3, 10, 10, 0, 0, 0, la),
			at:   time.Date(2026, 3, 8, 9, 0, 0, 0, la),
			want: "3/8 09:00",
		},
		{
			name: "fall-back day: tomorrow is labeled tomorrow",
			loc:  la,
			now:  time.Date(2026, 11, 1, 10, 0, 0, 0, la),
			at:   time.Date(2026, 11, 2, 8, 0, 0, 0, la),
			want: "tomorrow 08:00",
		},
		{
			name: "midnight DST spring-forward in America/Havana: tomorrow is tomorrow",
			loc:  havana,
			now:  time.Date(2026, 3, 8, 10, 0, 0, 0, havana),
			at:   time.Date(2026, 3, 9, 8, 0, 0, 0, havana),
			want: "tomorrow 08:00",
		},
		{
			name: "half-hour DST spring-forward in Australia/Lord_Howe: tomorrow is tomorrow",
			loc:  lordHowe,
			now:  time.Date(2026, 10, 4, 10, 0, 0, 0, lordHowe),
			at:   time.Date(2026, 10, 5, 8, 0, 0, 0, lordHowe),
			want: "tomorrow 08:00",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &pages{env: prepared(Env{Now: tc.now, Loc: tc.loc, Lang: i18n.En})}
			if got := p.when(tc.at); got != tc.want {
				t.Fatalf("when(%v) with now=%v in %v = %q, want %q", tc.at, tc.now, tc.loc, got, tc.want)
			}
		})
	}

	// Verify higher-level helpers that delegate to when() across spring-forward.
	t.Run("soon and clock on spring-forward day show tomorrow for next morning", func(t *testing.T) {
		springNow := time.Date(2026, 3, 8, 21, 0, 0, 0, la)
		nextMorning := time.Date(2026, 3, 9, 8, 0, 0, 0, la)
		p := &pages{env: prepared(Env{Now: springNow, Loc: la, Lang: i18n.En})}
		if got := p.soon(&nextMorning); got != "tomorrow 08:00" {
			t.Fatalf("soon() = %q, want %q", got, "tomorrow 08:00")
		}
		if got := p.clock(&nextMorning); got != "tomorrow 08:00" {
			t.Fatalf("clock() = %q, want %q", got, "tomorrow 08:00")
		}
	})

	t.Run("ago on day after spring-forward shows yesterday for prior evening", func(t *testing.T) {
		afterSpringNow := time.Date(2026, 3, 9, 9, 0, 0, 0, la)
		priorEvening := time.Date(2026, 3, 8, 20, 0, 0, 0, la)
		p := &pages{env: prepared(Env{Now: afterSpringNow, Loc: la, Lang: i18n.En})}
		if got := p.ago(&priorEvening); got != "yesterday 20:00" {
			t.Fatalf("ago() = %q, want %q", got, "yesterday 20:00")
		}
	})
}

func TestRapidWhenMatchesLocalCalendarDayDelta(t *testing.T) {
	zoneNames := []string{
		"UTC",
		"America/Los_Angeles",
		"Europe/London",
		"America/Havana",
		"Australia/Lord_Howe",
		"Pacific/Auckland",
	}
	locs := make([]*time.Location, 0, len(zoneNames))
	for _, name := range zoneNames {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Fatalf("LoadLocation(%q): %v", name, err)
		}
		locs = append(locs, loc)
	}

	rapid.Check(t, func(rt *rapid.T) {
		loc := rapid.SampledFrom(locs).Draw(rt, "loc")
		var nowDate time.Time
		if rapid.Bool().Draw(rt, "near_dst_window") {
			// Bias half the draws toward spring-forward / fall-back transition dates across northern & southern hemispheres.
			anchor := rapid.SampledFrom([]time.Time{
				time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC),
				time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC),
				time.Date(2026, 4, 5, 0, 0, 0, 0, time.UTC),
				time.Date(2026, 9, 27, 0, 0, 0, 0, time.UTC),
				time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC),
				time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC),
				time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
			}).Draw(rt, "dst_anchor")
			jitter := rapid.IntRange(-2, 2).Draw(rt, "dst_jitter")
			nowDate = anchor.AddDate(0, 0, jitter)
		} else {
			baseDay := rapid.IntRange(0, 365).Draw(rt, "base_day")
			nowDate = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, baseDay)
		}
		deltaDays := rapid.IntRange(-5, 5).Draw(rt, "delta_days")
		nowHour := rapid.IntRange(0, 23).Draw(rt, "now_hour")
		targetHour := rapid.IntRange(0, 23).Draw(rt, "target_hour")
		targetMin := rapid.IntRange(0, 59).Draw(rt, "target_min")

		targetDate := nowDate.AddDate(0, 0, deltaDays)

		nowTime := time.Date(nowDate.Year(), nowDate.Month(), nowDate.Day(), nowHour, 30, 0, 0, loc)
		targetTime := time.Date(targetDate.Year(), targetDate.Month(), targetDate.Day(), targetHour, targetMin, 0, 0, loc)
		// Normalize expected calendar day delta from the realized local wall dates in loc (handles nonexistent spring-forward wall hours).
		nowLocal := nowTime.In(loc)
		targetLocal := targetTime.In(loc)
		nowUTC := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, time.UTC)
		targetUTC := time.Date(targetLocal.Year(), targetLocal.Month(), targetLocal.Day(), 0, 0, 0, 0, time.UTC)
		hm := targetLocal.Format("15:04")

		var want string
		switch {
		case targetUTC.Equal(nowUTC):
			want = "today " + hm
		case targetUTC.Equal(nowUTC.AddDate(0, 0, -1)):
			want = "yesterday " + hm
		case targetUTC.Equal(nowUTC.AddDate(0, 0, 1)):
			want = "tomorrow " + hm
		default:
			want = fmt.Sprintf("%d/%d %s", int(targetLocal.Month()), targetLocal.Day(), hm)
		}

		p := &pages{env: prepared(Env{Now: nowTime, Loc: loc, Lang: i18n.En})}
		if got := p.when(targetTime); got != want {
			rt.Fatalf("when(%v) with now=%v in %v = %q, want %q", targetTime, nowTime, loc, got, want)
		}
	})
}
