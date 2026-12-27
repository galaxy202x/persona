package formats

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestIsUnusableTopicAnchorCode(t *testing.T) {
	for _, code := range []int{230011, 230110, 230050} {
		if !IsUnusableTopicAnchorCode(code) {
			t.Errorf("IsUnusableTopicAnchorCode(%d) = false, want true", code)
		}
	}
	for _, code := range []int{0, 230002, 230013, 230020, 230028, 230099, 99991400, 99991663} {
		if IsUnusableTopicAnchorCode(code) {
			t.Errorf("IsUnusableTopicAnchorCode(%d) = true, want false", code)
		}
	}
}

func TestPushTopicAnchor(t *testing.T) {
	primary, fallbacks := PushTopicAnchor("", nil, "om_1")
	if primary != "om_1" || len(fallbacks) != 0 {
		t.Fatalf("first push = (%q, %v), want (om_1, nil)", primary, fallbacks)
	}

	// Pushing the same primary is idempotent.
	primary, fallbacks = PushTopicAnchor(primary, fallbacks, "om_1")
	if primary != "om_1" || len(fallbacks) != 0 {
		t.Fatalf("duplicate primary = (%q, %v)", primary, fallbacks)
	}

	// Pushing more than MaxTopicAnchorFallbacks+1 keeps newest primary and 5 bounded backups.
	for i := 2; i <= 8; i++ {
		primary, fallbacks = PushTopicAnchor(primary, fallbacks, fmt.Sprintf("om_%d", i))
	}
	wantFallbacks := []string{"om_7", "om_6", "om_5", "om_4", "om_3"}
	if primary != "om_8" || !slices.Equal(fallbacks, wantFallbacks) {
		t.Fatalf("after 8 pushes = (%q, %v), want (om_8, %v)", primary, fallbacks, wantFallbacks)
	}

	// Re-pushing an existing fallback promotes it without duplication.
	primary, fallbacks = PushTopicAnchor(primary, fallbacks, "om_5")
	wantPromoted := []string{"om_8", "om_7", "om_6", "om_4", "om_3"}
	if primary != "om_5" || !slices.Equal(fallbacks, wantPromoted) {
		t.Fatalf("after re-push om_5 = (%q, %v), want (om_5, %v)", primary, fallbacks, wantPromoted)
	}

	// Empty push leaves state intact.
	primary, fallbacks = PushTopicAnchor(primary, fallbacks, "  ")
	if primary != "om_5" || !slices.Equal(fallbacks, wantPromoted) {
		t.Fatalf("after empty push = (%q, %v)", primary, fallbacks)
	}
}

func TestDropTopicAnchor(t *testing.T) {
	// Dropping primary promotes fallbacks in order until empty.
	primary, fallbacks := "om_3", []string{"om_2", "om_1"}
	var changed bool
	primary, fallbacks, changed = DropTopicAnchor(primary, fallbacks, "om_3")
	if !changed || primary != "om_2" || !slices.Equal(fallbacks, []string{"om_1"}) {
		t.Fatalf("drop primary 1 = (%q, %v, %v)", primary, fallbacks, changed)
	}
	primary, fallbacks, changed = DropTopicAnchor(primary, fallbacks, "om_2")
	if !changed || primary != "om_1" || fallbacks != nil {
		t.Fatalf("drop primary 2 = (%q, %v, %v)", primary, fallbacks, changed)
	}
	primary, fallbacks, changed = DropTopicAnchor(primary, fallbacks, "om_1")
	if !changed || primary != "" || fallbacks != nil {
		t.Fatalf("drop last primary = (%q, %v, %v)", primary, fallbacks, changed)
	}

	// Dropping a middle fallback leaves primary and remaining order intact.
	primary, fallbacks, changed = DropTopicAnchor("om_4", []string{"om_3", "om_2", "om_1"}, "om_2")
	if !changed || primary != "om_4" || !slices.Equal(fallbacks, []string{"om_3", "om_1"}) {
		t.Fatalf("drop middle = (%q, %v, %v)", primary, fallbacks, changed)
	}

	// Dropping an unknown or empty id reports unchanged.
	primary, fallbacks, changed = DropTopicAnchor("om_4", []string{"om_3"}, "om_other")
	if changed || primary != "om_4" || !slices.Equal(fallbacks, []string{"om_3"}) {
		t.Fatalf("drop unknown = (%q, %v, %v)", primary, fallbacks, changed)
	}
	if _, _, changed = DropTopicAnchor("om_4", []string{"om_3"}, ""); changed {
		t.Fatal("drop empty should be unchanged")
	}
}

func TestNextTopicAnchor(t *testing.T) {
	if got := NextTopicAnchor("om_3", []string{"om_2", "om_1"}, ""); got != "om_3" {
		t.Fatalf("next without exclude = %q, want om_3", got)
	}
	if got := NextTopicAnchor("om_3", []string{"om_2", "om_1"}, "om_3"); got != "om_2" {
		t.Fatalf("next excluding primary = %q, want om_2", got)
	}
	if got := NextTopicAnchor("om_1", nil, "om_1"); got != "" {
		t.Fatalf("next exhausted = %q, want empty", got)
	}
}

func TestTopicFallbackKey(t *testing.T) {
	if got := TopicFallbackKey(""); got != "" {
		t.Fatalf("empty base = %q", got)
	}
	base := FeishuThreadPostKey("todo_1", 1, time.Unix(100, 0))
	fb := TopicFallbackKey(base)
	if fb != base+":fb" || len(fb) > 50 {
		t.Fatalf("fallback key = %q (len %d)", fb, len(fb))
	}
	longASCII := strings.Repeat("a", 60)
	longFB := TopicFallbackKey(longASCII)
	if len(longFB) != 50 || !strings.HasSuffix(longFB, ":fb") {
		t.Fatalf("clipped ASCII fallback key = %q (len %d)", longFB, len(longFB))
	}
	longUTF8 := strings.Repeat("中", 20) // 60 bytes
	utf8FB := TopicFallbackKey(longUTF8)
	if len(utf8FB) > 50 || !strings.HasSuffix(utf8FB, ":fb") {
		t.Fatalf("clipped UTF-8 fallback key = %q (len %d)", utf8FB, len(utf8FB))
	}
}

func TestPruneTopicAnchors(t *testing.T) {
	type entry struct{ at time.Time }
	now := time.Unix(100_000_000, 0)
	m := map[string]*entry{
		"nil": nil,
		"old": {at: now.Add(-TopicAnchorsKeepFor - time.Minute)},
	}
	for i := 0; i < TopicAnchorsKeep+5; i++ {
		m[fmt.Sprintf("k%03d", i)] = &entry{at: now.Add(-time.Duration(i) * time.Minute)}
	}
	PruneTopicAnchors(m, now, func(e *entry) time.Time { return e.at })
	if len(m) != TopicAnchorsKeep || m["nil"] != nil || m["old"] != nil || m["k000"] == nil || m[fmt.Sprintf("k%03d", TopicAnchorsKeep+4)] != nil {
		t.Fatalf("pruned len=%d, nil=%v, old=%v, newest=%v", len(m), m["nil"], m["old"], m["k000"])
	}
}

func TestRetryTopicAnchor(t *testing.T) {
	errCode := func(err error) int {
		if err == nil {
			return 0
		}
		switch err.Error() {
		case "230011":
			return 230011
		case "230050":
			return 230050
		case "230002":
			return 230002
		default:
			return 0
		}
	}

	t.Run("retries once with visible fallback", func(t *testing.T) {
		var attempts, forgotten []string
		var keys []string
		res, used, err := RetryTopicAnchor("om_bad", "tp:abc",
			func(anchor, uuid string, retried bool) (string, error) {
				attempts = append(attempts, anchor)
				keys = append(keys, uuid)
				if anchor == "om_bad" {
					if retried {
						t.Fatal("first attempt marked retried")
					}
					return "", errors.New("230050")
				}
				if !retried {
					t.Fatal("second attempt not marked retried")
				}
				return "om_sent", nil
			},
			errCode,
			func(bad string) { forgotten = append(forgotten, bad) },
			func(exclude string) string {
				if exclude == "om_bad" {
					return "om_visible"
				}
				return ""
			},
		)
		if err != nil || res != "om_sent" || used != "om_visible" {
			t.Fatalf("got (%q, %q, %v)", res, used, err)
		}
		if !slices.Equal(attempts, []string{"om_bad", "om_visible"}) || !slices.Equal(forgotten, []string{"om_bad"}) || !slices.Equal(keys, []string{"tp:abc", "tp:abc:fb"}) {
			t.Fatalf("attempts=%v forgotten=%v keys=%v", attempts, forgotten, keys)
		}
	})

	t.Run("does not retry non-anchor error", func(t *testing.T) {
		var attempts, forgotten []string
		_, _, err := RetryTopicAnchor("om_a", "tp:abc",
			func(anchor, _ string, _ bool) (string, error) {
				attempts = append(attempts, anchor)
				return "", errors.New("230002")
			},
			errCode,
			func(bad string) { forgotten = append(forgotten, bad) },
			func(string) string { return "om_b" },
		)
		if err == nil || len(attempts) != 1 || len(forgotten) != 0 {
			t.Fatalf("attempts=%v forgotten=%v err=%v", attempts, forgotten, err)
		}
	})

	t.Run("forgets failed fallback and stops after one retry", func(t *testing.T) {
		var attempts, forgotten []string
		_, used, err := RetryTopicAnchor("om_a", "tp:abc",
			func(anchor, _ string, _ bool) (string, error) {
				attempts = append(attempts, anchor)
				return "", errors.New("230011")
			},
			errCode,
			func(bad string) { forgotten = append(forgotten, bad) },
			func(exclude string) string {
				if exclude == "om_a" {
					return "om_b"
				}
				return "om_c"
			},
		)
		if err == nil || used != "om_b" || !slices.Equal(attempts, []string{"om_a", "om_b"}) || !slices.Equal(forgotten, []string{"om_a", "om_b"}) {
			t.Fatalf("attempts=%v forgotten=%v used=%q err=%v", attempts, forgotten, used, err)
		}
	})
}
