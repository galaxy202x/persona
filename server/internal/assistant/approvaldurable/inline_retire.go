package approvaldurable

import "time"

// IsConsumedInline reports whether a queued relay message is the inline retry instruction of a consumed detached
// grant: it is marked as a continuation, sent from the result attribution for exactly id, and its digest or cutoff
// matches the consumed grant. resultFromPrefix is the root's fixed approval-result attribution prefix. The root maps
// its relay message's facts to these arguments; the matching rule stays here.
func IsConsumedInline(resultFromPrefix, id, from string, continuation bool, digest string, at time.Time, matches func(digest string, cutoff time.Time) bool) bool {
	return continuation && from == resultFromPrefix+id && matches(digest, at)
}
