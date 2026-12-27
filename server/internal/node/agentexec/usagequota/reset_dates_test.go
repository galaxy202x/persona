package usagequota

import (
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestParseCursorResetDateYearRolloverLeapAndFormatting(t *testing.T) {
	t.Parallel()

	t.Run("Dec 31 stale reset on Jan 1 resolves to prior year and expires", func(t *testing.T) {
		now := time.Date(2027, time.January, 1, 6, 0, 0, 0, time.UTC)
		got, ok := ParseCursorResetDate("Dec 31", now)
		want := time.Date(2026, time.December, 31, 23, 59, 59, 0, time.UTC)
		if !ok || !got.Equal(want) {
			t.Fatalf("ParseCursorResetDate(Dec 31, %v) = (%v, %v), want (%v, true)", now, got, ok, want)
		}

		// End-to-end: ClassifyCursorUsagePanel drops the expired window instead of keeping it for +365d.
		raw := []byte("Usage • Pro\nIncluded  100% used\nResets Dec 31\nEsc to close\n")
		if _, status := ClassifyCursorUsagePanel(raw, CursorAbout{tier: "Pro"}, now); status != CursorUsagePanelIncomplete {
			t.Fatalf("ClassifyCursorUsagePanel(stale Dec 31 on Jan 1) status = %v, want incomplete", status)
		}
	})

	t.Run("Dec -> Jan forward rollover still resolves to next year", func(t *testing.T) {
		now := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)
		got, ok := ParseCursorResetDate("Jan 11", now)
		want := time.Date(2027, time.January, 11, 23, 59, 59, 0, time.UTC)
		if !ok || !got.Equal(want) {
			t.Fatalf("ParseCursorResetDate(Jan 11, %v) = (%v, %v), want (%v, true)", now, got, ok, want)
		}
	})

	t.Run("Feb 29 never overflows to March 1 in non-leap years", func(t *testing.T) {
		nonLeap := time.Date(2026, time.February, 20, 12, 0, 0, 0, time.UTC)
		if got, ok := ParseCursorResetDate("Feb 29", nonLeap); ok {
			t.Fatalf("ParseCursorResetDate(Feb 29, %v) = (%v, true), want false", nonLeap, got)
		}

		nearLeap := time.Date(2027, time.February, 20, 12, 0, 0, 0, time.UTC)
		got, ok := ParseCursorResetDate("Feb 29", nearLeap)
		want := time.Date(2028, time.February, 29, 23, 59, 59, 0, time.UTC)
		if !ok || !got.Equal(want) {
			t.Fatalf("ParseCursorResetDate(Feb 29, %v) = (%v, %v), want (%v, true)", nearLeap, got, ok, want)
		}
	})

	t.Run("compact comma and extra whitespace forms matched by cursorPanelResetsRE parse cleanly", func(t *testing.T) {
		now := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
		cases := []struct {
			in   string
			want time.Time
		}{
			{"Jan 11,2027", time.Date(2027, time.January, 11, 23, 59, 59, 0, time.UTC)},
			{"January 11,2027", time.Date(2027, time.January, 11, 23, 59, 59, 0, time.UTC)},
			{"Jan  5", time.Date(2027, time.January, 5, 23, 59, 59, 0, time.UTC)},
			{"Jan  11 ,  2027", time.Date(2027, time.January, 11, 23, 59, 59, 0, time.UTC)},
		}
		for _, tc := range cases {
			got, ok := ParseCursorResetDate(tc.in, now)
			if !ok || !got.Equal(tc.want) {
				t.Fatalf("ParseCursorResetDate(%q, %v) = (%v, %v), want (%v, true)", tc.in, now, got, ok, tc.want)
			}
		}
	})
}

func TestParseClaudeResetTimeFeb29NonLeapGuard(t *testing.T) {
	t.Parallel()

	nonLeap := time.Date(2027, time.February, 28, 12, 0, 0, 0, time.UTC)
	if got, ok := parseClaudeResetTime("Feb 29 at 6:30pm (UTC)", nonLeap, 7*24*time.Hour); ok {
		t.Fatalf("parseClaudeResetTime(Feb 29 in non-leap year) = (%v, true), want false", got)
	}

	leap := time.Date(2028, time.February, 28, 12, 0, 0, 0, time.UTC)
	got, ok := parseClaudeResetTime("Feb 29 at 6:30pm (UTC)", leap, 7*24*time.Hour)
	want := time.Date(2028, time.February, 29, 18, 30, 0, 0, time.UTC)
	if !ok || !got.Equal(want) {
		t.Fatalf("parseClaudeResetTime(Feb 29 in leap year) = (%v, %v), want (%v, true)", got, ok, want)
	}
}

func TestRapidResetDateCalendarAndRolloverInvariants(t *testing.T) {
	t.Parallel()

	t.Run("Cursor stale Dec 31 on Jan 1 always resolves to prior year", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			year := rapid.IntRange(2025, 2035).Draw(rt, "year")
			hour := rapid.IntRange(0, 23).Draw(rt, "hour")
			minute := rapid.IntRange(0, 59).Draw(rt, "minute")
			monthFmt := rapid.SampledFrom([]string{"Dec", "December"}).Draw(rt, "month")
			now := time.Date(year, time.January, 1, hour, minute, 0, 0, time.UTC)
			got, ok := ParseCursorResetDate(monthFmt+" 31", now)
			want := time.Date(year-1, time.December, 31, 23, 59, 59, 0, time.UTC)
			if !ok || !got.Equal(want) {
				rt.Fatalf("ParseCursorResetDate(%q 31, %v) = (%v, %v), want (%v, true)", monthFmt, now, got, ok, want)
			}
		})
	})

	t.Run("parsed month/day never silently overflows calendar day", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			year := rapid.IntRange(2025, 2035).Draw(rt, "year")
			month := time.Month(rapid.IntRange(1, 12).Draw(rt, "month"))
			day := rapid.IntRange(1, 28).Draw(rt, "day")
			now := time.Date(year, month, day, 12, 0, 0, 0, time.UTC)

			if got, ok := ParseCursorResetDate("Feb 29", now); ok {
				if got.Month() != time.February || got.Day() != 29 {
					rt.Fatalf("ParseCursorResetDate(Feb 29, %v) overflowed to %v", now, got)
				}
			}
			if got, ok := parseClaudeResetTime("Feb 29 at 3pm (UTC)", now, 7*24*time.Hour); ok {
				if got.Month() != time.February || got.Day() != 29 {
					rt.Fatalf("parseClaudeResetTime(Feb 29, %v) overflowed to %v", now, got)
				}
			}
		})
	})

	t.Run("compact explicit-year strings round-trip exact calendar date", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			year := rapid.IntRange(2025, 2035).Draw(rt, "year")
			month := time.Month(rapid.IntRange(1, 12).Draw(rt, "month"))
			day := rapid.IntRange(1, 28).Draw(rt, "day")
			commaSep := rapid.SampledFrom([]string{",", ", ", " , ", ",  "}).Draw(rt, "comma")
			midSpace := rapid.SampledFrom([]string{" ", "  "}).Draw(rt, "mid")
			in := fmt.Sprintf("%s%s%d%s%d", month.String()[:3], midSpace, day, commaSep, year)
			now := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
			got, ok := ParseCursorResetDate(in, now)
			want := time.Date(year, month, day, 23, 59, 59, 0, time.UTC)
			if !ok || !got.Equal(want) {
				rt.Fatalf("ParseCursorResetDate(%q) = (%v, %v), want (%v, true)", in, got, ok, want)
			}
		})
	})
}
