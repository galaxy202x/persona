package meetingroom

import (
	"testing"
	"time"
)

func clockNow() time.Time { return time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC) }

const second = time.Second

func TestCaptionAskIDGolden(t *testing.T) {
	// Deterministic UUID shape and stability.
	id1 := CaptionAskID("rec", "key-1")
	id2 := CaptionAskID("rec", "key-1")
	if id1 != id2 || len(id1) != 36 || id1[14] != '4' {
		t.Fatalf("caption id = %q", id1)
	}
	if CaptionAskID("rec", "key-2") == id1 {
		t.Fatal("different key must differ")
	}
}

func TestAddCaptionAskReusesDedup(t *testing.T) {
	s := New()
	now := clockNow()
	a1, new1, err := s.AddCaptionAsk("rec", "k1", 12.5, now)
	if err != nil || !new1 {
		t.Fatalf("first caption ask a=%v new=%v err=%v", a1, new1, err)
	}
	// Same deterministic id replays the stored ask (no new runner).
	a2, new2, err := s.AddCaptionAsk("rec", "k1", 12.5, now.Add(second))
	if err != nil || new2 || a2 != a1 {
		t.Fatalf("replay a=%v new=%v err=%v", a2, new2, err)
	}
}
