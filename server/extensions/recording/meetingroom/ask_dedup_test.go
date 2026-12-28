package meetingroom

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestAskDedupSkipsEmptyQuestionsAndAllowsRetryAfterFailure(t *testing.T) {
	t.Run("distinct anchor-only caption asks inside cooldown are not collapsed", func(t *testing.T) {
		s := New()
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

		a1, created1, err := s.AddCaptionAsk("rec-1", "heard-1", 10.0, now)
		if err != nil || !created1 {
			t.Fatalf("first caption ask: a=%v created=%v err=%v", a1, created1, err)
		}
		a2, created2, err := s.AddCaptionAsk("rec-1", "heard-2", 30.0, now.Add(20*time.Second))
		if err != nil {
			t.Fatalf("second caption ask err = %v", err)
		}
		if !created2 || a2 == a1 || a2.ID == a1.ID {
			t.Fatalf("distinct caption ask collapsed onto first ask: a1=%s a2=%s created2=%v", a1.ID, a2.ID, created2)
		}
	})

	t.Run("failed ask does not block a fresh ask with the same text inside cooldown", func(t *testing.T) {
		b := newAskBook()
		now := time.Date(2026, 12, 28, 12, 10, 0, 0, time.UTC)

		a1, err := ParseAsk(AskRequest{
			ID:          "11111111-1111-4111-8111-111111111111",
			RecordingID: "rec-fail",
			Question:    "What is the launch date?",
		})
		if err != nil {
			t.Fatal(err)
		}
		_, ch1, created1, err := b.start(a1, now)
		if err != nil || !created1 || ch1 == nil {
			t.Fatalf("start a1: ch=%v created=%v err=%v", ch1, created1, err)
		}
		if !b.failFor("rec-fail", a1.ID, AskErrorModelTimeout) {
			t.Fatal("failFor must settle pending ask")
		}
		b.finishFor("rec-fail", a1.ID, ch1)

		a2, err := ParseAsk(AskRequest{
			ID:          "22222222-2222-4222-8222-222222222222",
			RecordingID: "rec-fail",
			Question:    "what is the launch date?",
		})
		if err != nil {
			t.Fatal(err)
		}
		got, ch2, created2, err := b.start(a2, now.Add(15*time.Second))
		if err != nil {
			t.Fatalf("start a2 err = %v", err)
		}
		if !created2 || ch2 == nil || got.ID != a2.ID || got.State != AskPending {
			t.Fatalf("failed ask blocked new ask inside cooldown: got=(%s,%s) ch=%v created=%v", got.ID, got.State, ch2, created2)
		}
		b.finishFor("rec-fail", a2.ID, ch2)
	})

	t.Run("dedup replay of in-flight ask returns its running done channel", func(t *testing.T) {
		b := newAskBook()
		now := time.Date(2026, 12, 28, 12, 20, 0, 0, time.UTC)

		a1, _ := ParseAsk(AskRequest{
			ID:          "33333333-3333-4333-8333-333333333333",
			RecordingID: "rec-inflight",
			Question:    "Who owns rollout?",
		})
		_, ch1, _, err := b.start(a1, now)
		if err != nil || ch1 == nil {
			t.Fatalf("start a1: ch=%v err=%v", ch1, err)
		}

		a2, _ := ParseAsk(AskRequest{
			ID:          "44444444-4444-4444-8444-444444444444",
			RecordingID: "rec-inflight",
			Question:    "who owns rollout?",
		})
		got, ch2, created2, err := b.start(a2, now.Add(5*time.Second))
		if err != nil || created2 || got != a1 || ch2 != ch1 {
			t.Fatalf("in-flight dedup replay: got=%v ch2=%v wantCh=%v created=%v err=%v", got, ch2, ch1, created2, err)
		}
		b.finishFor("rec-inflight", a1.ID, ch1)
	})

	t.Run("backward wall-clock step does not falsely trigger cooldown", func(t *testing.T) {
		b := newAskBook()
		now := time.Date(2026, 12, 28, 12, 30, 0, 0, time.UTC)

		a1, _ := ParseAsk(AskRequest{
			ID:          "55555555-5555-4555-8555-555555555555",
			RecordingID: "rec-clock",
			Question:    "Any blockers?",
		})
		_, ch1, _, err := b.start(a1, now)
		if err != nil || ch1 == nil {
			t.Fatalf("start a1: ch=%v err=%v", ch1, err)
		}
		b.answerFor("rec-clock", a1.ID, "none", nil, now)
		b.finishFor("rec-clock", a1.ID, ch1)

		a2, _ := ParseAsk(AskRequest{
			ID:          "66666666-6666-4666-8666-666666666666",
			RecordingID: "rec-clock",
			Question:    "any blockers?",
		})
		got, ch2, created2, err := b.start(a2, now.Add(-10*time.Second))
		if err != nil || !created2 || ch2 == nil || got.ID != a2.ID {
			t.Fatalf("backward clock falsely blocked new ask: got=%v ch=%v created=%v err=%v", got, ch2, created2, err)
		}
		b.finishFor("rec-clock", a2.ID, ch2)
	})
}

func TestRapidAskDedupInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		b := newAskBook()
		now := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
		recIDs := []string{"rec-a", "rec-b"}
		questions := []string{"", "   ", "what next?", "WHAT  NEXT?", "who owns it?"}

		type activeRun struct {
			recID string
			id    string
			ch    chan struct{}
		}
		var active []activeRun
		nextID := 1

		steps := rapid.IntRange(5, 35).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			delta := rapid.IntRange(-5, 70).Draw(rt, "delta_sec")
			now = now.Add(time.Duration(delta) * time.Second)

			op := rapid.IntRange(0, 2).Draw(rt, "op")
			switch op {
			case 0: // submit a fresh ask with a brand-new UUID
				recID := rapid.SampledFrom(recIDs).Draw(rt, "rec")
				q := rapid.SampledFrom(questions).Draw(rt, "q")
				at := float64(step * 5)
				id := uuidFor(nextID)
				nextID++
				a, err := ParseAsk(AskRequest{
					ID:          id,
					RecordingID: recID,
					Question:    q,
					At:          &at,
					Captions:    q == "" || q == "   ",
				})
				if err != nil {
					rt.Fatalf("ParseAsk: %v", err)
				}
				got, ch, created, err := b.start(a, now)
				if err != nil {
					continue
				}
				// Invariant 1: empty normalized questions must NEVER deduplicate onto a different ID.
				if a.QuestionNorm == "" && (!created || got.ID != id) {
					rt.Fatalf("empty-question ask %s collapsed onto %s (created=%v)", id, got.ID, created)
				}
				// Invariant 2: deduplication must NEVER return an AskFailed ask.
				if !created && got.State == AskFailed {
					rt.Fatalf("dedup returned failed ask %s for new ask %s", got.ID, id)
				}
				// Invariant 3: deduplicating onto a still-pending ask must return its non-nil done channel.
				if !created && got.State == AskPending && ch == nil {
					rt.Fatalf("dedup replay of pending ask %s returned nil done channel", got.ID)
				}
				if created && ch != nil {
					active = append(active, activeRun{recID: recID, id: id, ch: ch})
				}
			case 1: // settle a running ask as answered
				if len(active) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(active)-1).Draw(rt, "ans_idx")
				r := active[idx]
				active = append(active[:idx], active[idx+1:]...)
				b.answerFor(r.recID, r.id, "done", nil, now)
				b.finishFor(r.recID, r.id, r.ch)
			case 2: // settle a running ask as failed
				if len(active) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(active)-1).Draw(rt, "fail_idx")
				r := active[idx]
				active = append(active[:idx], active[idx+1:]...)
				b.failFor(r.recID, r.id, AskErrorModelTimeout)
				b.finishFor(r.recID, r.id, r.ch)
			}
		}
		for _, r := range active {
			b.finishFor(r.recID, r.id, r.ch)
		}
	})
}
