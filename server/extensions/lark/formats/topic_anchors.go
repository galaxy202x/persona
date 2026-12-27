package formats

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxTopicAnchorFallbacks caps backup visible message IDs kept behind a topic's primary anchor.
	MaxTopicAnchorFallbacks = 5
	// TopicAnchorsKeep bounds the number of topics whose reply anchors are persisted in chat state.
	TopicAnchorsKeep = 200
	// TopicAnchorsKeepFor bounds how long an idle topic's reply anchors are retained.
	TopicAnchorsKeepFor = 30 * 24 * time.Hour

	codeTopicMessageRecalled  = 230011
	codeTopicMessageDeleted   = 230110
	codeTopicMessageInvisible = 230050

	maxTopicFallbackKeyLen = 50
)

// IsUnusableTopicAnchorCode reports whether a Feishu/Lark error code means the targeted reply anchor
// cannot be replied to: recalled (230011), deleted (230110), or invisible to the operator (230050,
// such as a thread root message that predates the bot joining the group).
func IsUnusableTopicAnchorCode(code int) bool {
	switch code {
	case codeTopicMessageRecalled, codeTopicMessageDeleted, codeTopicMessageInvisible:
		return true
	default:
		return false
	}
}

// PushTopicAnchor records id as the primary visible anchor for a topic, shifting the previous
// primary into fallbacks, deduplicating, and keeping at most MaxTopicAnchorFallbacks backups.
func PushTopicAnchor(primary string, fallbacks []string, id string) (string, []string) {
	id = strings.TrimSpace(id)
	primary = strings.TrimSpace(primary)
	if id == "" || id == primary {
		return primary, trimTopicFallbacks(primary, fallbacks)
	}
	next := make([]string, 0, min(len(fallbacks)+1, MaxTopicAnchorFallbacks))
	if primary != "" {
		next = append(next, primary)
	}
	for _, f := range fallbacks {
		f = strings.TrimSpace(f)
		if f == "" || f == id || slices.Contains(next, f) {
			continue
		}
		if len(next) >= MaxTopicAnchorFallbacks {
			break
		}
		next = append(next, f)
	}
	if len(next) == 0 {
		return id, nil
	}
	return id, next
}

// DropTopicAnchor removes bad from a topic's primary anchor or fallbacks. When the primary anchor
// is dropped, the newest remaining fallback is promoted to primary.
func DropTopicAnchor(primary string, fallbacks []string, bad string) (string, []string, bool) {
	bad = strings.TrimSpace(bad)
	primary = strings.TrimSpace(primary)
	if bad == "" {
		return primary, fallbacks, false
	}
	if primary == bad {
		remaining := trimTopicFallbacks(bad, fallbacks)
		if len(remaining) == 0 {
			return "", nil, true
		}
		if len(remaining) == 1 {
			return remaining[0], nil, true
		}
		return remaining[0], remaining[1:], true
	}
	changed := false
	next := make([]string, 0, min(len(fallbacks), MaxTopicAnchorFallbacks))
	for _, f := range fallbacks {
		f = strings.TrimSpace(f)
		if f == bad {
			changed = true
			continue
		}
		if f == "" || f == primary || slices.Contains(next, f) {
			continue
		}
		if len(next) >= MaxTopicAnchorFallbacks {
			break
		}
		next = append(next, f)
	}
	if !changed {
		return primary, fallbacks, false
	}
	if len(next) == 0 {
		return primary, nil, true
	}
	return primary, next, true
}

// NextTopicAnchor returns the newest usable anchor from primary and fallbacks that differs from exclude.
func NextTopicAnchor(primary string, fallbacks []string, exclude string) string {
	exclude = strings.TrimSpace(exclude)
	if primary = strings.TrimSpace(primary); primary != "" && primary != exclude {
		return primary
	}
	for _, f := range fallbacks {
		if f = strings.TrimSpace(f); f != "" && f != exclude {
			return f
		}
	}
	return ""
}

// TopicFallbackKey derives a retry idempotency key for a fallback topic anchor, clipped to Feishu's
// 50-character uuid limit. Returns "" when base is empty.
func TopicFallbackKey(base string) string {
	if base == "" {
		return ""
	}
	const suffix = ":fb"
	limit := maxTopicFallbackKeyLen - len(suffix)
	if len(base) > limit {
		n := limit
		for n > 0 && !utf8.RuneStart(base[n]) {
			n--
		}
		base = base[:n]
	}
	return base + suffix
}

// FeishuHashedKey hashes scope and parts into a deterministic Feishu idempotency key under prefix.
func FeishuHashedKey(prefix, scope string, parts ...string) string {
	sum := sha256.Sum256([]byte(scope + ":" + strings.Join(parts, "\x00")))
	return prefix + hex.EncodeToString(sum[:12])
}

// FeishuThreadPostKey generates a unique Feishu idempotency key (<= 50 chars) for a topic line.
func FeishuThreadPostKey(id string, seq uint64, now time.Time) string {
	var salt [4]byte
	_, _ = rand.Read(salt[:])
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d|%s", id, seq, now.UnixNano(), hex.EncodeToString(salt[:]))))
	return "tp:" + hex.EncodeToString(sum[:])[:32]
}

// RememberFor records id in seen at now and deletes entries older than keep.
func RememberFor(seen map[string]time.Time, id string, now time.Time, keep time.Duration) map[string]time.Time {
	for old, at := range seen {
		if now.Sub(at) > keep {
			delete(seen, old)
		}
	}
	if seen == nil {
		seen = map[string]time.Time{}
	}
	seen[id] = now
	return seen
}

// PruneTopicAnchors drops nil entries and entries older than TopicAnchorsKeepFor,
// then removes the oldest remaining entries until at most TopicAnchorsKeep remain.
func PruneTopicAnchors[T any](m map[string]*T, now time.Time, entryTime func(*T) time.Time) {
	PruneTimeBoundedExempt(m, now, TopicAnchorsKeepFor, TopicAnchorsKeep, false, entryTime, nil)
}

// PruneTimeBounded drops nil entries and entries older than keepFor (preserving zero times when
// keepZero is true), then drops the oldest entries until len(m) <= keep.
func PruneTimeBounded[T any](m map[string]*T, now time.Time, keepFor time.Duration, keep int, keepZero bool, entryTime func(*T) time.Time) {
	PruneTimeBoundedExempt(m, now, keepFor, keep, keepZero, entryTime, nil)
}

// PruneTimeBoundedExempt drops nil entries and non-exempt entries older than keepFor (preserving
// zero times when keepZero is true), then drops the oldest non-exempt entries until len(m) <= keep.
func PruneTimeBoundedExempt[T any](
	m map[string]*T, now time.Time, keepFor time.Duration, keep int, keepZero bool,
	entryTime func(*T) time.Time, exempt func(*T) bool,
) {
	for k, v := range m {
		if v == nil {
			delete(m, k)
			continue
		}
		if exempt != nil && exempt(v) {
			continue
		}
		at := entryTime(v)
		if (!keepZero || !at.IsZero()) && now.Sub(at) > keepFor {
			delete(m, k)
		}
	}
	if len(m) <= keep {
		return
	}
	evictable := make([]string, 0, len(m))
	for k, v := range m {
		if exempt != nil && exempt(v) {
			continue
		}
		evictable = append(evictable, k)
	}
	slices.SortFunc(evictable, func(a, b string) int {
		if c := entryTime(m[a]).Compare(entryTime(m[b])); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	drop := min(len(m)-keep, len(evictable))
	for _, k := range evictable[:drop] {
		delete(m, k)
	}
}

// RetryTopicAnchor runs send against replyTo and, when Feishu rejects replyTo as an unusable topic
// anchor (230011 recalled, 230110 deleted, 230050 invisible), drops replyTo, looks up a visible
// fallback anchor in the same topic, and retries once with a derived idempotency key.
func RetryTopicAnchor[T any](
	replyTo, key string,
	send func(anchor, uuid string, retried bool) (T, error),
	errCode func(error) int,
	forget func(bad string),
	nextAnchor func(exclude string) string,
) (res T, usedAnchor string, err error) {
	res, err = send(replyTo, key, false)
	if err == nil || !IsUnusableTopicAnchorCode(errCode(err)) {
		return res, replyTo, err
	}
	forget(replyTo)
	next := nextAnchor(replyTo)
	if next == "" {
		return res, replyTo, err
	}
	res, err = send(next, TopicFallbackKey(key), true)
	if err != nil && IsUnusableTopicAnchorCode(errCode(err)) {
		forget(next)
	}
	return res, next, err
}

func trimTopicFallbacks(exclude string, fallbacks []string) []string {
	var out []string
	for _, f := range fallbacks {
		f = strings.TrimSpace(f)
		if f == "" || f == exclude || slices.Contains(out, f) {
			continue
		}
		if len(out) >= MaxTopicAnchorFallbacks {
			break
		}
		out = append(out, f)
	}
	return out
}
