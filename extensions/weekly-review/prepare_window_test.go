package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestPrepareKeepsCanonicalWindowTimestamps(t *testing.T) {
	fixture := testService(t, friday)
	ctx := t.Context()
	settings := defaultSettings()
	settings.Sources = reviewSettingsSources{Assistant: true}
	must(t, fixture.save(ctx, settingKey, settings, ""))
	_, err := fixture.begin(ctx, friday, false)
	must(t, err)
	must(t, fixture.prepareWaiting(ctx))
	record, err := fixture.review(ctx, weekID("2026-W49"))
	must(t, err)
	if record.State != reviewStateReady || record.From != "2026-11-28T00:00:00Z" || record.To != "2026-12-04T17:00:00Z" {
		t.Fatalf("canonical window changed: state=%s from=%s to=%s", record.State, record.From, record.To)
	}
	rhythm := pageForReview(t, record.reviewData, reviewPageKindRhythm)
	if len(rhythm.Days) != 7 || rhythm.Days[0].Date != "2026-11-28" || rhythm.Days[6].Date != "2026-12-04" {
		t.Fatalf("rhythm days %+v", rhythm.Days)
	}
}

// A review begun before the home zone changed keeps its end instant but is rebuilt in the
// current zone, so the saved timestamps and rhythm days describe the same seven-day week.
func TestPrepareReanchorsWindowToCurrentZone(t *testing.T) {
	fixture := testService(t, friday)
	ctx := t.Context()
	settings := defaultSettings()
	settings.Sources = reviewSettingsSources{Assistant: true}
	must(t, fixture.save(ctx, settingKey, settings, ""))
	_, err := fixture.begin(ctx, friday, false)
	must(t, err)
	fixture.host.Answer("hub.context", func(json.RawMessage) (any, error) {
		return wire.HubInfo{Timezone: "Asia/Shanghai", Locale: "en"}, nil
	})
	must(t, fixture.current(ctx).prepareWaiting(ctx))
	record, err := fixture.review(ctx, weekID("2026-W49"))
	must(t, err)
	if record.State != reviewStateReady || record.From != "2026-11-29T00:00:00+08:00" || record.To != "2026-12-05T01:00:00+08:00" {
		t.Fatalf("window not rebuilt in current zone: state=%s from=%s to=%s", record.State, record.From, record.To)
	}
	rhythm := pageForReview(t, record.reviewData, reviewPageKindRhythm)
	if len(rhythm.Days) != 7 || rhythm.Days[0].Date != "2026-11-29" || rhythm.Days[6].Date != "2026-12-05" {
		t.Fatalf("rhythm days %+v", rhythm.Days)
	}
	if _, ok := savedWindow(record.reviewData); !ok {
		t.Fatal("stored window invalid after rebuilding")
	}
	point := extractPoint(record.reviewData)
	if point.state != "ready" || point.value(activeDays) != observed(0) || point.value(weekendMessages) != observed(0) || point.value(ownerMessages) != observed(0) {
		t.Fatalf("archive metrics %+v", point.measures)
	}
}

// When the zone change moves the end instant into another ISO week, the stored review
// cannot describe a consistent seven-day window and preparation must fail cleanly.
func TestPrepareRejectsWindowWhoseISOWeekChanges(t *testing.T) {
	fixture := testService(t, friday)
	ctx := t.Context()
	settings := defaultSettings()
	settings.Sources = reviewSettingsSources{Assistant: true}
	must(t, fixture.save(ctx, settingKey, settings, ""))
	end := time.Date(2026, 12, 6, 23, 0, 0, 0, time.UTC)
	created, err := fixture.begin(ctx, end, false)
	must(t, err)
	if created.ID != weekID("2026-W49") {
		t.Fatalf("created %s", created.ID)
	}
	fixture.host.Answer("hub.context", func(json.RawMessage) (any, error) {
		return wire.HubInfo{Timezone: "Asia/Shanghai", Locale: "en"}, nil
	})
	must(t, fixture.current(ctx).prepareWaiting(ctx))
	record, err := fixture.review(ctx, weekID("2026-W49"))
	must(t, err)
	if record.State != reviewStateFailed || record.Problem != textFor("en", "problem_window") || len(record.Pages) != 0 {
		t.Fatalf("state=%s problem=%q pages=%d", record.State, record.Problem, len(record.Pages))
	}
	if extractPoint(record.reviewData).state != "failed" {
		t.Fatal("failed window archived as readable")
	}
}

// A zone change can rebuild the window so that its first civil day begins at 01:00
// after a midnight DST gap; the rewritten timestamps must remain readable.
func TestPrepareReanchorsOntoMidnightDSTDay(t *testing.T) {
	fixture := testService(t, friday)
	ctx := t.Context()
	settings := defaultSettings()
	settings.Sources = reviewSettingsSources{Assistant: true}
	must(t, fixture.save(ctx, settingKey, settings, ""))
	end := time.Date(2026, 3, 14, 17, 0, 0, 0, time.UTC)
	_, err := fixture.begin(ctx, end, false)
	must(t, err)
	fixture.host.Answer("hub.context", func(json.RawMessage) (any, error) {
		return wire.HubInfo{Timezone: "America/Havana", Locale: "en"}, nil
	})
	must(t, fixture.current(ctx).prepareWaiting(ctx))
	record, err := fixture.review(ctx, weekID("2026-W11"))
	must(t, err)
	if record.State != reviewStateReady || record.From != "2026-03-08T01:00:00-04:00" || record.To != "2026-03-14T13:00:00-04:00" {
		t.Fatalf("window state=%s from=%s to=%s", record.State, record.From, record.To)
	}
	if _, ok := savedWindow(record.reviewData); !ok {
		t.Fatal("rebuilt DST window invalid")
	}
	point := extractPoint(record.reviewData)
	if point.state != "ready" || point.value(activeDays) != observed(0) || point.value(ownerMessages) != observed(0) {
		t.Fatalf("archive metrics %+v", point.measures)
	}
}

func TestPrepareRejectsMalformedStoredWindow(t *testing.T) {
	fixture := testService(t, friday)
	ctx := t.Context()
	settings := defaultSettings()
	settings.Sources = reviewSettingsSources{Assistant: true}
	must(t, fixture.save(ctx, settingKey, settings, ""))
	broken := sampleReview()
	broken.State = reviewStatePreparing
	broken.Version = 1
	broken.From = "2026-11-28T03:00:00Z"
	broken.Pages = nil
	must(t, fixture.saveReview(ctx, storedReview{reviewData: broken}))
	must(t, fixture.prepareWaiting(ctx))
	record, err := fixture.review(ctx, weekID("2026-W49"))
	must(t, err)
	if record.State != reviewStateFailed || record.Problem != textFor("en", "problem_window") {
		t.Fatalf("state=%s problem=%q", record.State, record.Problem)
	}
}
