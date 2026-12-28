package meetingroom

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestGuardQuietReminderAndAutoEndRearmAfterSpeechResumes(t *testing.T) {
	t.Run("audio edge path rearms quiet reminder and auto-end after resumed speech", func(t *testing.T) {
		g := newMeetingGuard()
		pol := defaultGuardPolicy()
		pol.AutoEnd = true
		start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)

		// 1. Recording starts 11 minutes before anyone speaks -> first quiet reminder fires.
		t1 := start.Add(11 * time.Minute)
		res := g.Check(guardInput{CreatedAt: start, EdgeSeconds: 660, SpeechTo: 0, SpeechSeq: 0}, pol, t1)
		if len(res.Due) != 1 || res.Due[0].Reason != ReminderQuiet || res.AutoEnd {
			t.Fatalf("initial quiet check = %+v, want 1 quiet reminder", res)
		}

		// 2. Participants join and speak before auto-end fires (no Keep Recording tapped).
		t2 := start.Add(15 * time.Minute)
		res = g.Check(guardInput{CreatedAt: start, EdgeSeconds: 900, SpeechTo: 890, SpeechSeq: 4}, pol, t2)
		if len(res.Due) != 0 || res.AutoEnd {
			t.Fatalf("active speech check = %+v, want none", res)
		}

		// 3. Meeting ends at 20m (SpeechTo=1200, SpeechSeq=12), then stays silent for 11m.
		t3 := start.Add(31 * time.Minute)
		res = g.Check(guardInput{CreatedAt: start, EdgeSeconds: 1860, SpeechTo: 1200, SpeechSeq: 12}, pol, t3)
		if len(res.Due) != 1 || res.Due[0].Reason != ReminderQuiet || res.AutoEnd {
			t.Fatalf("second quiet stretch check = %+v, want re-armed quiet reminder", res)
		}

		// 4. 10 minutes later with no further speech -> auto-end must fire.
		t4 := t3.Add(10 * time.Minute)
		res = g.Check(guardInput{CreatedAt: start, EdgeSeconds: 2460, SpeechTo: 1200, SpeechSeq: 12}, pol, t4)
		if !res.AutoEnd {
			t.Fatalf("auto-end did not fire after re-armed quiet reminder went unanswered: %+v", res)
		}
	})

	t.Run("wall-clock no-audio path rearms quiet reminder and auto-end after resumed speech", func(t *testing.T) {
		g := newMeetingGuard()
		pol := defaultGuardPolicy()
		start := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

		// Bot recording goes quiet before first speech -> quiet reminder fires.
		t1 := start.Add(11 * time.Minute)
		res := g.Check(guardInput{CreatedAt: start, SpeechSeq: 0, Bot: true}, pol, t1)
		if len(res.Due) != 1 || res.Due[0].Reason != ReminderQuiet {
			t.Fatalf("initial wall quiet = %+v", res)
		}

		// Speech arrives -> cancels pending auto-end and re-arms guard.
		t2 := start.Add(14 * time.Minute)
		res = g.Check(guardInput{CreatedAt: start, SpeechTo: 10, SpeechSeq: 1, Bot: true}, pol, t2)
		if len(res.Due) != 0 || res.AutoEnd {
			t.Fatalf("resumed speech check = %+v", res)
		}

		// Quiet for 10m after resumed speech -> second quiet reminder fires.
		t3 := t2.Add(10 * time.Minute)
		res = g.Check(guardInput{CreatedAt: start, SpeechTo: 10, SpeechSeq: 1, Bot: true}, pol, t3)
		if len(res.Due) != 1 || res.Due[0].Reason != ReminderQuiet || res.AutoEnd {
			t.Fatalf("second wall quiet = %+v, want quiet reminder", res)
		}

		// 10m unanswered -> bot auto-ends.
		t4 := t3.Add(10 * time.Minute)
		res = g.Check(guardInput{CreatedAt: start, SpeechTo: 10, SpeechSeq: 1, Bot: true}, pol, t4)
		if !res.AutoEnd {
			t.Fatalf("bot wall-clock auto-end did not fire after resumed speech: %+v", res)
		}
	})

	t.Run("resumed speech still respects active Keep Recording silence window", func(t *testing.T) {
		g := newMeetingGuard()
		pol := defaultGuardPolicy()
		pol.AutoEnd = true
		start := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)

		t1 := start.Add(11 * time.Minute)
		g.Check(guardInput{CreatedAt: start, EdgeSeconds: 660}, pol, t1)
		if !g.Keep(ReminderQuiet, t1, pol.Keep, 660) {
			t.Fatal("Keep must succeed")
		}
		// Speech resumes inside Keep window, then stops for 15m (still inside 1h Keep).
		g.Check(guardInput{CreatedAt: start, EdgeSeconds: 900, SpeechTo: 890, SpeechSeq: 2}, pol, start.Add(15*time.Minute))
		res := g.Check(guardInput{CreatedAt: start, EdgeSeconds: 1800, SpeechTo: 890, SpeechSeq: 2}, pol, start.Add(30*time.Minute))
		if len(res.Due) != 0 || res.AutoEnd {
			t.Fatalf("quiet fired during Keep window after resumed speech: %+v", res)
		}
	})
}

func TestRapidGuardQuietCycleInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		g := newMeetingGuard()
		pol := guardPolicy{
			Quiet:       10 * time.Minute,
			Limit:       0,
			Keep:        time.Hour,
			AutoEnd:     true,
			AutoEndWait: 10 * time.Minute,
		}
		start := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
		now := start
		edge := 0.0
		speechTo := 0.0
		var speechSeq int64
		var remindedSeq int64 = -1
		var remindedSpeechTo float64 = -1
		var remindedAt time.Time
		var keptUntil time.Time
		quietFrom := 0.0

		steps := rapid.IntRange(5, 30).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			stepMins := rapid.IntRange(1, 15).Draw(rt, "mins")
			now = now.Add(time.Duration(stepMins) * time.Minute)
			edge += float64(stepMins * 60)

			op := rapid.IntRange(0, 2).Draw(rt, "op")
			switch op {
			case 0: // speech occurs near edge
				speechTo = edge - 5
				speechSeq++
				if !remindedAt.IsZero() && (speechSeq != remindedSeq || speechTo > remindedSpeechTo) {
					remindedAt = time.Time{}
				}
			case 1: // keep recording tapped
				g.Keep(ReminderQuiet, now, pol.Keep, edge)
				remindedAt = time.Time{}
				keptUntil = now.Add(pol.Keep)
				quietFrom = edge
			case 2: // silence continues
			}

			res := g.Check(guardInput{
				CreatedAt:   start,
				EdgeSeconds: edge,
				SpeechTo:    speechTo,
				SpeechSeq:   speechSeq,
			}, pol, now)

			wantQuietDue := edge-max(speechTo, quietFrom) >= pol.Quiet.Seconds() &&
				remindedAt.IsZero() && !now.Before(keptUntil)
			gotQuietDue := len(res.Due) == 1 && res.Due[0].Reason == ReminderQuiet
			if gotQuietDue != wantQuietDue {
				rt.Fatalf("step %d: gotQuietDue=%v want=%v (edge=%.0f speechTo=%.0f quietFrom=%.0f reminded=%v keptUntil=%v now=%v)",
					i, gotQuietDue, wantQuietDue, edge, speechTo, quietFrom, remindedAt, keptUntil, now)
			}
			if wantQuietDue {
				remindedAt = now
				remindedSeq = speechSeq
				remindedSpeechTo = speechTo
			}
			wantAutoEnd := !remindedAt.IsZero() && now.Sub(remindedAt) >= pol.AutoEndWait &&
				speechTo <= remindedSpeechTo && speechSeq == remindedSeq
			if res.AutoEnd != wantAutoEnd {
				rt.Fatalf("step %d: AutoEnd=%v want=%v", i, res.AutoEnd, wantAutoEnd)
			}
		}

		// After any sequence, advancing past Keep + Quiet + AutoEndWait without further speech
		// must eventually trigger AutoEnd (guard can never become permanently dead).
		if !keptUntil.IsZero() && now.Before(keptUntil) {
			jump := keptUntil.Sub(now) + time.Minute
			now = now.Add(jump)
			edge += jump.Seconds()
		}
		now = now.Add(pol.Quiet + time.Minute)
		edge += (pol.Quiet + time.Minute).Seconds()
		res1 := g.Check(guardInput{CreatedAt: start, EdgeSeconds: edge, SpeechTo: speechTo, SpeechSeq: speechSeq}, pol, now)
		if !res1.AutoEnd {
			now = now.Add(pol.AutoEndWait)
			edge += pol.AutoEndWait.Seconds()
			res2 := g.Check(guardInput{CreatedAt: start, EdgeSeconds: edge, SpeechTo: speechTo, SpeechSeq: speechSeq}, pol, now)
			if !res2.AutoEnd {
				rt.Fatalf("guard permanently failed to auto-end after extended silence: res1=%+v res2=%+v", res1, res2)
			}
		}
	})
}
