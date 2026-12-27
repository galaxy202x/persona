package meetings

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingwire"
	"pgregory.net/rapid"
)

func TestSeriesConsolidationSucceedsAtMaxBookings(t *testing.T) {
	r := newRig(t)
	start := base.Add(2 * time.Hour)
	cal := make([]meetingwire.Occurrence, 0, maxBookings+2)
	// Two occurrences of series s_0 plus maxBookings-2 unrelated events, plus one extra unrelated event.
	cal = append(cal,
		occ("s_1", "s_0", "Weekly", start, time.Hour, "111111111"),
		occ("s_2", "s_0", "Weekly", start.Add(7*24*time.Hour), time.Hour, "111111111"),
	)
	for i := range maxBookings - 1 {
		cal = append(cal, occ(fmt.Sprintf("u_%03d", i), "", fmt.Sprintf("M%d", i), start.Add(time.Duration(i+1)*2*time.Hour), time.Hour, fmt.Sprintf("%09d", 200000000+i)))
	}
	r.setCalendar(cal...)

	// Fill to exactly maxBookings: 2 once bookings of s_0 + (maxBookings - 2) unrelated once bookings.
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s_1"})
	r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: "s_2"})
	for i := range maxBookings - 2 {
		r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: meetingwire.MeetingEventID(fmt.Sprintf("u_%03d", i))})
	}
	if got := r.svc.kept().count(); got != maxBookings {
		t.Fatalf("count = %d, want %d", got, maxBookings)
	}

	// An unrelated booking must still be refused with ErrLimit.
	if _, err := r.svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{
		Provider: "fake", EventID: meetingwire.MeetingEventID(fmt.Sprintf("u_%03d", maxBookings-2)),
	})); !errors.Is(err, meetingwire.ErrLimit) {
		t.Fatalf("unrelated booking at cap answered %v, want ErrLimit", err)
	}

	// Booking series s_0 folds the two existing owner once bookings into one series booking (net count = maxBookings-1).
	gotSeries, err := r.svc.Book(t.Context(), OwnerBooking(series(meetingwire.MeetingBookingRequest{
		Provider: "fake", EventID: "s_1",
	})))
	if err != nil {
		t.Fatalf("consolidating series at maxBookings failed: %v", err)
	}
	if gotSeries.Repeat != meetingwire.MeetingBookingRepeatSeries {
		t.Fatalf("booking repeat = %q, want series", gotSeries.Repeat)
	}
	if got := r.svc.kept().count(); got != maxBookings-1 {
		t.Fatalf("count after folding 2 into 1 = %d, want %d", got, maxBookings-1)
	}
}

func TestRuleTakeoverAndHeldSeriesPromotionRespectMaxBookings(t *testing.T) {
	t.Run("sameIn_rule_takeover_refused_at_cap", func(t *testing.T) {
		r := newRig(t)
		start := base.Add(2 * time.Hour)
		cal := make([]meetingwire.Occurrence, 0, maxBookings+1)
		// Only rule_ev is organized by the owner so the organizer rule books only it.
		cal = append(cal, mine(occ("rule_ev", "", "AutoJoin", start, time.Hour, "111111111")))
		for i := range maxBookings {
			cal = append(cal, occ(fmt.Sprintf("o_%03d", i), "", fmt.Sprintf("Owner%d", i), start.Add(time.Duration(i+1)*2*time.Hour), time.Hour, fmt.Sprintf("%09d", 200000000+i)))
		}
		r.setCalendar(cal...)
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(base.Add(time.Minute))
		if len(r.ruleBookings(t)) != 1 {
			t.Fatalf("ruleBookings = %v, want 1", r.ruleBookings(t))
		}
		for i := range maxBookings {
			r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: meetingwire.MeetingEventID(fmt.Sprintf("o_%03d", i))})
		}
		if got := r.svc.kept().count(); got != maxBookings {
			t.Fatalf("owner count = %d, want %d", got, maxBookings)
		}

		// Taking over the rule booking would make owner count maxBookings+1 and must return ErrLimit.
		if _, err := r.svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{
			Provider: "fake", EventID: "rule_ev",
		})); !errors.Is(err, meetingwire.ErrLimit) {
			t.Fatalf("rule takeover at cap answered %v, want ErrLimit", err)
		}
		if got := r.svc.kept().count(); got != maxBookings {
			t.Fatalf("owner count exceeded maxBookings after takeover: %d > %d", got, maxBookings)
		}
		if len(r.ruleBookings(t)) != 1 {
			t.Fatalf("rule booking was mutated despite ErrLimit: %v", r.ruleBookings(t))
		}
	})

	t.Run("series_promoting_held_rule_occurrence_refused_when_exceeding_cap", func(t *testing.T) {
		r := newRig(t)
		r.p.set(func(p *fakeProvider) { p.joinState = meetingwire.MeetingJoinStateWaiting })
		start := base.Add(time.Hour)
		cal := make([]meetingwire.Occurrence, 0, maxBookings+2)
		// Held rule occurrence s_1 of series s_0 + future occurrence s_2 + (maxBookings-1) owner bookings.
		cal = append(cal,
			mine(occ("s_1", "s_0", "Weekly", start, time.Hour, "111111111")),
			occ("s_2", "s_0", "Weekly", start.Add(7*24*time.Hour), time.Hour, "111111111"),
		)
		for i := range maxBookings - 1 {
			cal = append(cal, occ(fmt.Sprintf("o_%03d", i), "", fmt.Sprintf("Owner%d", i), start.Add(time.Duration(i+2)*2*time.Hour), time.Hour, fmt.Sprintf("%09d", 300000000+i)))
		}
		r.setCalendar(cal...)
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		// Sweep hands over rule booking s_1 so it holds the assistant.
		r.at(start.Add(-5 * time.Minute))
		if st := r.svc.kept(); st.holder == nil || !st.holder.ByRule {
			t.Fatalf("expected held rule booking, holder=%+v", st.holder)
		}
		for i := range maxBookings - 1 {
			r.book(t, meetingwire.MeetingBookingRequest{Provider: "fake", EventID: meetingwire.MeetingEventID(fmt.Sprintf("o_%03d", i))})
		}
		if got := r.svc.kept().count(); got != maxBookings-1 {
			t.Fatalf("owner count = %d, want %d", got, maxBookings-1)
		}

		// Booking series s_0 would promote held rule booking s_1 (+1) AND add series s_0 (+1) = maxBookings+1.
		if _, err := r.svc.Book(t.Context(), OwnerBooking(series(meetingwire.MeetingBookingRequest{
			Provider: "fake", EventID: "s_1",
		}))); !errors.Is(err, meetingwire.ErrLimit) {
			t.Fatalf("series promoting held rule booking at maxBookings-1 answered %v, want ErrLimit", err)
		}
		st := r.svc.kept()
		if got := st.count(); got != maxBookings-1 {
			t.Fatalf("owner count = %d, want %d", got, maxBookings-1)
		}
		if st.holder == nil || !st.holder.ByRule {
			t.Fatalf("holder was mutated despite ErrLimit: %+v", st.holder)
		}
	})
}

func TestRapidBookingLimitAccounting(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := newRig(t)
		start := base.Add(2 * time.Hour)
		const (
			seriesCount = 3
			occPerSer   = 3
		)
		// Build calendar: 3 series * 3 occurrences + maxBookings standalone events + 1 rule-matched event.
		cal := make([]meetingwire.Occurrence, 0, seriesCount*occPerSer+maxBookings+1)
		cal = append(cal, mine(occ("rule_only", "", "RuleOnly", start, time.Hour, "100000000")))
		for s := range seriesCount {
			for k := range occPerSer {
				cal = append(cal, occ(
					fmt.Sprintf("ser%d_%d", s, k),
					fmt.Sprintf("ser%d", s),
					fmt.Sprintf("S%d", s),
					start.Add(time.Duration(s*occPerSer+k+1)*2*time.Hour),
					time.Hour,
					fmt.Sprintf("%09d", 110000000+s*10+k),
				))
			}
		}
		for i := range maxBookings {
			cal = append(cal, occ(
				fmt.Sprintf("ev_%03d", i),
				"",
				fmt.Sprintf("E%d", i),
				start.Add(time.Duration(i+20)*2*time.Hour),
				time.Hour,
				fmt.Sprintf("%09d", 200000000+i),
			))
		}
		r.setCalendar(cal...)
		r.setRules(t, rulesOn(nil, meetingwire.MeetingRuleKindOrganizer))
		r.at(base.Add(time.Minute))

		// Pre-fill near the cap (maxBookings-3 .. maxBookings) in one commit so rapid explores the cap boundary quickly.
		fill := rapid.IntRange(maxBookings-3, maxBookings).Draw(rt, "fill")
		if err := r.svc.commit(t.Context(), func(st *state) error {
			for i := range fill {
				st.meta.Seq++
				ev := meetingwire.MeetingEventID(fmt.Sprintf("ev_%03d", i))
				inst := instance{Start: start.Add(time.Duration(i+20) * 2 * time.Hour), Meeting: fmt.Sprintf("%09d", 200000000+i)}
				id := meetingwire.MeetingBookingID(fmt.Sprintf("seed_%03d", i))
				st.bookings[id] = &booking{
					Kind:     kindBooking,
					ID:       id,
					Seq:      st.meta.Seq,
					Provider: "fake",
					Repeat:   meetingwire.MeetingBookingRepeatOnce,
					Source:   meetingwire.MeetingBookingSourceOwner,
					Owner:    st.binds["fake"].b.Account,
					Gen:      st.binds["fake"].b.Gen,
					Event:    ev,
					First:    inst,
					Next:     inst,
					Created:  base,
				}
			}
			return nil
		}); err != nil {
			rt.Fatalf("prefill %d: %v", fill, err)
		}

		steps := rapid.IntRange(5, 18).Draw(rt, "steps")
		for range steps {
			before := r.svc.kept().count()
			switch rapid.IntRange(0, 3).Draw(rt, "op") {
			case 0: // book a series occurrence (once)
				s := rapid.IntRange(0, seriesCount-1).Draw(rt, "s")
				k := rapid.IntRange(0, occPerSer-1).Draw(rt, "k")
				_, _ = r.svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{
					Provider: "fake", EventID: meetingwire.MeetingEventID(fmt.Sprintf("ser%d_%d", s, k)),
				}))
			case 1: // book a whole series (folds existing owner once bookings)
				s := rapid.IntRange(0, seriesCount-1).Draw(rt, "s")
				serID := meetingwire.MeetingSeriesID(fmt.Sprintf("ser%d", s))
				stBefore := r.svc.kept()
				foldedOwner := 0
				alreadySeries := false
				for _, b := range stBefore.bookings {
					if b.Series == serID && b.acts() {
						if b.series() {
							alreadySeries = true
						} else if !b.byRule() {
							foldedOwner++
						}
					}
				}
				_, err := r.svc.Book(t.Context(), OwnerBooking(series(meetingwire.MeetingBookingRequest{
					Provider: "fake", EventID: meetingwire.MeetingEventID(fmt.Sprintf("ser%d_0", s)),
				})))
				if !alreadySeries && before-foldedOwner+1 <= maxBookings && errors.Is(err, meetingwire.ErrLimit) {
					rt.Fatalf("series booking falsely refused with ErrLimit (before=%d foldedOwner=%d)", before, foldedOwner)
				}
			case 2: // attempt rule takeover
				_, err := r.svc.Book(t.Context(), OwnerBooking(meetingwire.MeetingBookingRequest{
					Provider: "fake", EventID: "rule_only",
				}))
				if before >= maxBookings && err == nil && r.svc.kept().count() > maxBookings {
					rt.Fatalf("rule takeover pushed count to %d > %d", r.svc.kept().count(), maxBookings)
				}
			case 3: // cancel a random owner booking if any
				st := r.svc.kept()
				for _, b := range st.bookings {
					if !b.byRule() {
						_, _ = r.svc.Cancel(t.Context(), b.ID, b.Repeat)
						break
					}
				}
			}
			if got := r.svc.kept().count(); got > maxBookings {
				rt.Fatalf("owner count %d exceeded maxBookings %d", got, maxBookings)
			}
		}
	})
}
