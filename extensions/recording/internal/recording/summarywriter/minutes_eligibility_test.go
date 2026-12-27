package summarywriter_test

import (
	"context"
	"testing"

	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
)

func TestMinutesSkipsPlainVoiceNotesUnlessAskedOrMatched(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.defaultForPurpose[sw.PurposeMeetingMinutes] = validMinutesAnswer
	svc := newTestService(t, st, model, nil)

	const noteID = "00000000-0000-4000-8000-000000000091"
	const askedNoteID = "00000000-0000-4000-8000-000000000092"
	const matchedNoteID = "00000000-0000-4000-8000-000000000093"

	seedMeeting(t, st, noteID, func(m map[string]any) {
		m["kind"] = "note"
	})
	seedMeeting(t, st, askedNoteID, func(m map[string]any) {
		m["kind"] = "note"
		m["minutes_asked"] = true
	})
	const shortMatchedNoteID = "00000000-0000-4000-8000-000000000094"
	seedMeeting(t, st, shortMatchedNoteID, func(m map[string]any) {
		m["kind"], m["duration"] = "note", 299.0
		m["meeting"] = map[string]any{"kind": "events", "id": "ev-1", "name": "Sync"}
	})
	seedMeeting(t, st, matchedNoteID, func(m map[string]any) {
		m["kind"], m["duration"] = "note", 300.0
		m["meeting"] = map[string]any{"kind": "events", "id": "ev-1", "name": "Sync"}
	})

	n, err := svc.WriteMinutes(ctx, 10)
	if err != nil {
		t.Fatalf("WriteMinutes: %v", err)
	}
	if n != 2 {
		t.Fatalf("WriteMinutes wrote %d recordings, want 2 (skipping plain voice note)", n)
	}
	if doc, err := svc.ReadMinutes(ctx, noteID); err == nil && doc != nil {
		t.Fatalf("plain voice note unexpectedly received automatic minutes: %+v", doc)
	}
	if doc, err := svc.ReadMinutes(ctx, shortMatchedNoteID); err == nil && doc != nil {
		t.Fatalf("a calendar match one second short of five minutes got minutes: %+v", doc)
	}
	if doc, err := svc.ReadMinutes(ctx, askedNoteID); err != nil || doc == nil {
		t.Fatalf("manually asked voice note did not get minutes: %+v %v", doc, err)
	}
	if doc, err := svc.ReadMinutes(ctx, matchedNoteID); err != nil || doc == nil {
		t.Fatalf("calendar-matched voice note did not get minutes: %+v %v", doc, err)
	}
}
