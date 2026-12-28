package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-rayneo/transport"
	"github.com/nwverse/persona/sdk/go/ext"
)

func TestLocalDayBoundsDSTMidnightGap(t *testing.T) {
	cases := []struct {
		zone string
		day  string
	}{
		{"America/Santiago", "2026-09-06"},
		{"America/Havana", "2026-03-08"},
		{"Atlantic/Azores", "2026-03-29"},
	}
	for _, tc := range cases {
		t.Run(tc.zone, func(t *testing.T) {
			z := zoneOf(tc.zone)
			parsed, err := time.Parse(time.DateOnly, tc.day)
			if err != nil {
				t.Fatal(err)
			}
			start, end := localDayBounds(parsed.Year(), parsed.Month(), parsed.Day(), z)
			if start.In(z).Format(time.DateOnly) != tc.day || start.In(z).Hour() != 1 {
				t.Fatalf("day start = %v", start.In(z))
			}
			if prev := start.Add(-time.Millisecond).In(z); prev.Format(time.DateOnly) == tc.day {
				t.Fatalf("day start is not the first instant of %s: prev=%v", tc.day, prev)
			}
			next := parsed.AddDate(0, 0, 1)
			if end.In(z).Format(time.DateOnly) != next.Format(time.DateOnly) || end.In(z).Hour() != 0 || end.Sub(start) != 23*time.Hour {
				t.Fatalf("day end = %v (span %v)", end.In(z), end.Sub(start))
			}
			if start, end := localDayBounds(2026, 9, 7, z); end.Sub(start) != 24*time.Hour {
				t.Fatalf("normal day span = %v", end.Sub(start))
			}
		})
	}
	apia := zoneOf("Pacific/Apia")
	start, end := localDayBounds(2011, 12, 30, apia)
	if !start.Equal(end) {
		t.Fatalf("skipped local date has a non-empty window: %v to %v", start, end)
	}
}

func TestCalendarAvoidsDSTMidnightGap(t *testing.T) {
	havana := zoneOf("America/Havana")
	today := time.Date(2026, 3, 20, 0, 0, 0, 0, havana)
	filter := calendar(today, today)
	if len(filter.Choices) != timelineKeep {
		t.Fatalf("choices = %d", len(filter.Choices))
	}
	seen := map[string]bool{}
	for _, c := range filter.Choices {
		if seen[c.Value] {
			t.Fatalf("duplicate calendar date %s", c.Value)
		}
		seen[c.Value] = true
	}
	if !seen["2026-03-08"] || !seen["2026-03-20"] || filter.Value != "2026-03-20" {
		t.Fatalf("calendar lost dates: %v", seen)
	}
	tabs := weekTabs(today, today)
	for _, item := range tabs.Items {
		if !seen[item.Value] {
			t.Fatalf("week tab %s outside retention", item.Value)
		}
	}
}

func TestReadDayDSTGapWindow(t *testing.T) {
	z := zoneOf("America/Santiago")
	base := filepath.Join(t.TempDir(), "journal")
	start := time.Date(2026, 9, 6, 1, 0, 0, 0, z)
	inside := line{Key: hashID("inside-gap-day"), At: time.Date(2026, 9, 6, 23, 30, 0, 0, z).UnixMilli(), End: time.Date(2026, 9, 6, 23, 30, 1, 0, z).UnixMilli(), Text: "inside", Session: "session"}
	outside := line{Key: hashID("outside-gap-day"), At: time.Date(2026, 9, 7, 0, 30, 0, 0, z).UnixMilli(), End: time.Date(2026, 9, 7, 0, 30, 1, 0, z).UnixMilli(), Text: "outside", Session: "session"}
	if err := saveLine(base, inside); err != nil {
		t.Fatal(err)
	}
	if err := saveLine(base, outside); err != nil {
		t.Fatal(err)
	}
	rows, err := readDay(base, start, map[string]annotation{})
	if err != nil || len(rows) != 1 || rows[0].Key != inside.Key {
		t.Fatalf("DST day window: rows=%d err=%v", len(rows), err)
	}
}

func TestGatewayReaderDayDSTGapWindow(t *testing.T) {
	z := zoneOf("America/Santiago")
	s := &importer{dir: t.TempDir()}
	s.cfg.Gateway = true
	s.portal.kb, s.portal.client, s.portal.since = true, func(context.Context, int, *string) (transport.Page, *ext.Error) { return transport.Page{}, nil }, 1
	start := time.Date(2026, 9, 6, 1, 0, 0, 0, z)
	writeRecord := func(name string, at time.Time) string {
		id := hashID("rayneo/lifelog/v1/" + name)
		key := hashID(id + "/clip")
		rec := gatewayRecord{Clips: map[string]gatewayClip{key: {Row: line{
			Key: key, Session: id, Speaker: "unknown", Text: "合成片段",
			At: at.UnixMilli(), End: at.Add(time.Second).UnixMilli(),
		}}}}
		if err := writePrivate(filepath.Join(s.gatewayBase(), id+".json"), rec); err != nil {
			t.Fatal(err)
		}
		return id
	}
	inside := writeRecord("inside", time.Date(2026, 9, 6, 23, 30, 0, 0, z))
	writeRecord("outside", time.Date(2026, 9, 7, 0, 30, 0, 0, z))
	groups, err := s.readerDay(start)
	if err != nil || len(groups) != 1 || groups[0].Key != inside {
		t.Fatalf("gateway DST day window: groups=%d err=%v", len(groups), err)
	}
}

func TestPreviewDayBoundsDSTGap(t *testing.T) {
	z := zoneOf("America/Santiago")
	now := time.Date(2026, 9, 6, 12, 0, 0, 0, z)
	start, end := previewDayBounds(now, z)
	wantStart := time.Date(2026, 9, 6, 1, 0, 0, 0, z).UnixMilli()
	wantEnd := time.Date(2026, 9, 7, 0, 0, 0, 0, z).UnixMilli()
	if start != wantStart || end != wantEnd || end-start != int64(23*time.Hour/time.Millisecond) {
		t.Fatalf("preview day bounds = %d..%d", start, end)
	}
}

func TestLocalDayBoundsRepeatedMidnight(t *testing.T) {
	z := zoneOf("Antarctica/Casey")
	plus11 := time.FixedZone("UTC+11", 11*3600)
	plus8 := time.FixedZone("UTC+8", 8*3600)
	start := localDayStart(2023, 3, 9, z)
	end := localDayEnd(start)
	wantStart := time.Date(2023, 3, 9, 0, 0, 0, 0, plus11)
	wantEnd := time.Date(2023, 3, 10, 0, 0, 0, 0, plus8)
	if !start.Equal(wantStart) || !end.Equal(wantEnd) || end.Sub(start) != 27*time.Hour {
		t.Fatalf("repeated midnight bounds = %v .. %v (span %v)", start.In(z), end.In(z), end.Sub(start))
	}
	if prev := start.Add(-time.Millisecond).In(z); prev.Format(time.DateOnly) != "2023-03-08" {
		t.Fatalf("start is not the first instant of 2023-03-09: prev=%v", prev)
	}
	if prev := end.Add(-time.Millisecond).In(z); prev.Format(time.DateOnly) != "2023-03-09" {
		t.Fatalf("end is not the first instant of 2023-03-10: prev=%v", prev)
	}
	prevStart, prevEnd := localDayBounds(2023, 3, 8, z)
	wantPrevStart := time.Date(2023, 3, 8, 0, 0, 0, 0, plus11)
	if !prevStart.Equal(wantPrevStart) || !prevEnd.Equal(wantStart) {
		t.Fatalf("previous day bounds = %v .. %v", prevStart.In(z), prevEnd.In(z))
	}
	nextStart, nextEnd := localDayBounds(2023, 3, 10, z)
	wantNextEnd := time.Date(2023, 3, 11, 0, 0, 0, 0, plus8)
	if !nextStart.Equal(wantEnd) || !nextEnd.Equal(wantNextEnd) {
		t.Fatalf("next day bounds = %v .. %v", nextStart.In(z), nextEnd.In(z))
	}
}

func TestReadDayRepeatedMidnightWindow(t *testing.T) {
	z := zoneOf("Antarctica/Casey")
	plus11 := time.FixedZone("UTC+11", 11*3600)
	plus8 := time.FixedZone("UTC+8", 8*3600)
	base := filepath.Join(t.TempDir(), "journal")
	write := func(name string, at time.Time) line {
		x := line{Key: hashID(name), At: at.UnixMilli(), End: at.Add(time.Second).UnixMilli(), Text: name, Session: "session"}
		if err := saveLine(base, x); err != nil {
			t.Fatal(err)
		}
		return x
	}
	prevLate := write("prev-late", time.Date(2023, 3, 8, 23, 30, 0, 0, plus11))
	early := write("early-plus11", time.Date(2023, 3, 9, 0, 30, 0, 0, plus11))
	late := write("late-plus8", time.Date(2023, 3, 9, 0, 30, 0, 0, plus8))
	nextEarly := write("next-early", time.Date(2023, 3, 10, 0, 30, 0, 0, plus8))
	rows8, err := readDay(base, localDayStart(2023, 3, 8, z), map[string]annotation{})
	if err != nil || len(rows8) != 1 || rows8[0].Key != prevLate.Key {
		t.Fatalf("2023-03-08 rows=%d err=%v", len(rows8), err)
	}
	rows9, err := readDay(base, localDayStart(2023, 3, 9, z), map[string]annotation{})
	if err != nil || len(rows9) != 2 || rows9[0].Key != early.Key || rows9[1].Key != late.Key {
		t.Fatalf("2023-03-09 rows=%d err=%v", len(rows9), err)
	}
	rows10, err := readDay(base, localDayStart(2023, 3, 10, z), map[string]annotation{})
	if err != nil || len(rows10) != 1 || rows10[0].Key != nextEarly.Key {
		t.Fatalf("2023-03-10 rows=%d err=%v", len(rows10), err)
	}
}

func TestGatewayReaderDayRepeatedMidnightWindow(t *testing.T) {
	z := zoneOf("Antarctica/Casey")
	plus11 := time.FixedZone("UTC+11", 11*3600)
	plus8 := time.FixedZone("UTC+8", 8*3600)
	s := &importer{dir: t.TempDir()}
	s.cfg.Gateway = true
	s.portal.kb, s.portal.client, s.portal.since = true, func(context.Context, int, *string) (transport.Page, *ext.Error) { return transport.Page{}, nil }, 1
	writeRecord := func(name string, at time.Time) string {
		id := hashID("rayneo/lifelog/v1/" + name)
		key := hashID(id + "/clip")
		rec := gatewayRecord{Clips: map[string]gatewayClip{key: {Row: line{
			Key: key, Session: id, Speaker: "unknown", Text: "合成片段",
			At: at.UnixMilli(), End: at.Add(time.Second).UnixMilli(),
		}}}}
		if err := writePrivate(filepath.Join(s.gatewayBase(), id+".json"), rec); err != nil {
			t.Fatal(err)
		}
		return id
	}
	prevLate := writeRecord("prev-late", time.Date(2023, 3, 8, 23, 30, 0, 0, plus11))
	early := writeRecord("early-plus11", time.Date(2023, 3, 9, 0, 30, 0, 0, plus11))
	late := writeRecord("late-plus8", time.Date(2023, 3, 9, 0, 30, 0, 0, plus8))
	writeRecord("next-early", time.Date(2023, 3, 10, 0, 30, 0, 0, plus8))
	groups8, err := s.readerDay(localDayStart(2023, 3, 8, z))
	if err != nil || len(groups8) != 1 || groups8[0].Key != prevLate {
		t.Fatalf("gateway 2023-03-08 groups=%d err=%v", len(groups8), err)
	}
	groups9, err := s.readerDay(localDayStart(2023, 3, 9, z))
	if err != nil || len(groups9) != 2 || groups9[0].Key != early || groups9[1].Key != late {
		t.Fatalf("gateway 2023-03-09 groups=%d err=%v", len(groups9), err)
	}
}

func TestPreviewDayBoundsRepeatedMidnight(t *testing.T) {
	z := zoneOf("Antarctica/Casey")
	now := time.Date(2023, 3, 9, 12, 0, 0, 0, z)
	start, end := previewDayBounds(now, z)
	wantStart := time.Date(2023, 3, 9, 0, 0, 0, 0, time.FixedZone("UTC+11", 11*3600)).UnixMilli()
	wantEnd := time.Date(2023, 3, 10, 0, 0, 0, 0, time.FixedZone("UTC+8", 8*3600)).UnixMilli()
	if start != wantStart || end != wantEnd || end-start != int64(27*time.Hour/time.Millisecond) {
		t.Fatalf("preview repeated midnight bounds = %d..%d", start, end)
	}
}

func TestLocalDayBoundsFallbackToPreviousDate(t *testing.T) {
	z := zoneOf("America/Goose_Bay")
	start := localDayStart(1987, 10, 25, z)
	end := localDayEnd(start)
	adt := time.FixedZone("UTC-3", -3*3600)
	ast := time.FixedZone("UTC-4", -4*3600)
	wantStart := time.Date(1987, 10, 25, 0, 0, 0, 0, adt)
	wantEnd := time.Date(1987, 10, 26, 0, 0, 0, 0, ast)
	if !start.Equal(wantStart) || !end.Equal(wantEnd) || end.Sub(start) != 25*time.Hour {
		t.Fatalf("fallback bounds = %v .. %v (span %v)", start.In(z), end.In(z), end.Sub(start))
	}
	if prev := start.Add(-time.Millisecond).In(z); prev.Format(time.DateOnly) != "1987-10-24" {
		t.Fatalf("start is not the first instant of 1987-10-25: prev=%v", prev)
	}
	_, prevEnd := localDayBounds(1987, 10, 24, z)
	if !prevEnd.Equal(start) {
		t.Fatalf("previous day overlaps or leaves a gap: prevEnd=%v start=%v", prevEnd.In(z), start.In(z))
	}
}
