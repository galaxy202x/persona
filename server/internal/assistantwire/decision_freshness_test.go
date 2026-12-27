package assistantwire

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestDecisionFreshness(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		state   OverviewLifecycleState
		expires time.Time
		since   time.Time
		waiting bool
		group   TodoFreshnessGroup
		reason  string
	}{
		{"active young", OverviewLifecycleActive, now.Add(time.Hour), now.Add(-47 * time.Hour), true, TodoFreshnessCurrent, ""},
		{"needs recheck 48h boundary", OverviewLifecycleNeedsRecheck, time.Time{}, now.Add(-DecisionNeedsRecheckAfter), true, TodoFreshnessRecheck, "needs_recheck_age"},
		{"needs recheck just under", OverviewLifecycleNeedsRecheck, time.Time{}, now.Add(-DecisionNeedsRecheckAfter + time.Second), true, TodoFreshnessCurrent, ""},
		{"needs recheck not waiting", OverviewLifecycleNeedsRecheck, time.Time{}, now.Add(-72 * time.Hour), false, TodoFreshnessCurrent, ""},
		{"expired state", OverviewLifecycleExpired, time.Time{}, now.Add(-time.Hour), true, TodoFreshnessRecheck, "lifecycle_state"},
		{"recipient invalid", OverviewLifecycleRecipientInvalid, time.Time{}, time.Time{}, false, TodoFreshnessRecheck, "lifecycle_state"},
		{"expires at passed", OverviewLifecycleActive, now.Add(-time.Minute), now.Add(-time.Hour), true, TodoFreshnessRecheck, "source_expired"},
		{"aged seven days boundary", OverviewLifecycleActive, time.Time{}, now.Add(-OverviewRecheckAfter), true, TodoFreshnessRecheck, "aged"},
		{"just under seven days", OverviewLifecycleActive, time.Time{}, now.Add(-OverviewRecheckAfter + time.Second), true, TodoFreshnessCurrent, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			group, reason := (DecisionCheck{}).DecisionFreshness(tc.state, tc.expires, tc.since, tc.waiting, now)
			if group != tc.group || reason != tc.reason {
				t.Fatalf("DecisionFreshness = (%q, %q), want (%q, %q)", group, reason, tc.group, tc.reason)
			}
		})
	}
}

func TestDecisionFreshnessNextChange(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		state   OverviewLifecycleState
		expires time.Time
		since   time.Time
		waiting bool
		want    time.Time
	}{
		{"needs recheck 48h boundary", OverviewLifecycleNeedsRecheck, time.Time{}, now.Add(-47 * time.Hour), true, now.Add(time.Hour)},
		{"needs recheck already past 48h", OverviewLifecycleNeedsRecheck, time.Time{}, now.Add(-49 * time.Hour), true, now.Add(-49*time.Hour + 7*24*time.Hour)},
		{"active seven day boundary", OverviewLifecycleActive, time.Time{}, now.Add(-6 * 24 * time.Hour), true, now.Add(24 * time.Hour)},
		{"expires sooner", OverviewLifecycleActive, now.Add(30 * time.Minute), now.Add(-6 * 24 * time.Hour), true, now.Add(30 * time.Minute)},
		{"terminal state never changes", OverviewLifecycleExpired, time.Time{}, now.Add(-time.Hour), true, time.Time{}},
		{"not waiting", OverviewLifecycleNeedsRecheck, time.Time{}, now.Add(-47 * time.Hour), false, time.Time{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := (DecisionCheck{}).DecisionFreshnessNextChange(tc.state, tc.expires, tc.since, now, tc.waiting)
			if !got.Equal(tc.want) {
				t.Fatalf("DecisionFreshnessNextChange = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOwnerCheckValidityIsBoundedAndCannotOverruleExpiry(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	since := now.Add(-8 * 24 * time.Hour)
	current, stale := TodoFreshnessCurrent, TodoFreshnessRecheck
	var zero time.Time
	for _, tc := range []struct {
		name    string
		state   OverviewLifecycleState
		expires time.Time
		outcome DecisionCheckOutcome
		at      time.Time
		group   TodoFreshnessGroup
		reason  string
		next    time.Time
	}{
		{"still valid for one nanosecond", OverviewLifecycleNeedsRecheck, zero, DecisionCheckValid, now.Add(-24*time.Hour + time.Nanosecond), current, "source_valid", now.Add(time.Nanosecond)},
		{"validity boundary", OverviewLifecycleActive, zero, DecisionCheckValid, now.Add(-24 * time.Hour), stale, "source_check_due", zero},
		{"unconfirmed", OverviewLifecycleActive, zero, DecisionCheckUnknown, now, stale, "source_unknown", zero},
		{"expires first", OverviewLifecycleActive, now.Add(time.Minute), DecisionCheckValid, now, current, "source_valid", now.Add(time.Minute)},
		{"expired clock", OverviewLifecycleNeedsRecheck, now, DecisionCheckValid, now, stale, "source_expired", zero},
		{"expired state", OverviewLifecycleExpired, zero, DecisionCheckValid, now, stale, "lifecycle_state", zero},
		{"invalid recipient", OverviewLifecycleRecipientInvalid, zero, DecisionCheckValid, now, stale, "lifecycle_state", zero},
		{"prior round", OverviewLifecycleActive, zero, DecisionCheckValid, since.Add(-time.Minute), stale, "aged", zero},
		{"future check", OverviewLifecycleActive, zero, DecisionCheckValid, now.Add(time.Minute), stale, "aged", zero},
		{"unrecognized report", OverviewLifecycleActive, zero, "unrecognized", now, stale, "aged", zero},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := DecisionCheck{At: tc.at, Outcome: tc.outcome}
			group, reason := c.DecisionFreshness(tc.state, tc.expires, since, true, now)
			next := c.DecisionFreshnessNextChange(tc.state, tc.expires, since, now, true)
			if group != tc.group || reason != tc.reason || !next.Equal(tc.next) {
				t.Fatalf("got %s/%s next=%s; want %s/%s next=%s", group, reason, next, tc.group, tc.reason, tc.next)
			}
		})
	}
}

func TestSourceCheckCannotExtendAnEarlierDeadline(t *testing.T) {
	at := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	rapid.Check(t, func(r *rapid.T) {
		since := at.Add(-time.Duration(rapid.IntRange(48, 600).Draw(r, "waiting hours")) * time.Hour)
		expires := at.Add(time.Duration(rapid.IntRange(1, 48*60).Draw(r, "source minutes")) * time.Minute)
		deadline := at.Add(24 * time.Hour)
		if expires.Before(deadline) {
			deadline = expires
		}
		c := DecisionCheck{At: at, Outcome: DecisionCheckValid}
		for _, now := range []time.Time{at, deadline.Add(-time.Nanosecond), deadline, deadline.Add(time.Hour)} {
			group, _ := c.DecisionFreshness(OverviewLifecycleNeedsRecheck, expires, since, true, now)
			if (group == TodoFreshnessCurrent) != now.Before(deadline) {
				r.Fatalf("%s at %s, deadline %s", group, now, deadline)
			}
			if next := c.DecisionFreshnessNextChange(OverviewLifecycleNeedsRecheck, expires, since, now, true); now.Before(deadline) && !next.Equal(deadline) {
				r.Fatalf("next %s, want %s", next, deadline)
			}
		}
	})
}
