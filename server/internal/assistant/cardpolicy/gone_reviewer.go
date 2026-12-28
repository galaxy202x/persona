package cardpolicy

import "time"

// OccurrenceCreatedAtMatches reports whether the wake's card occurrence is the live card's. A zero wake identity never
// matches, so a legacy wake cannot close or replace a same-ID newer card.
func OccurrenceCreatedAtMatches(wakeCreatedAt, cardCreatedAt time.Time) bool {
	return !wakeCreatedAt.IsZero() && wakeCreatedAt.Equal(cardCreatedAt)
}

// GenerationCurrent reports whether the ownership generation sampled before off-lock resolution is still the one under
// the lock. A move in between must keep the old head and retry rather than commit against stale ownership.
func GenerationCurrent(sampled, current uint64) bool { return sampled == current }
