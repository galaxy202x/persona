package codexdiscovery_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
)

func TestSessionVersionCache(t *testing.T) {
	cache := codexdiscovery.NewSessionVersionCache()
	reads := 0
	read := func(path string) string {
		reads++
		return "0.172.0"
	}

	if v := cache.Version("rollout-a", read); v != "0.172.0" {
		t.Fatalf("version = %q", v)
	}
	if v := cache.Version("rollout-a", read); v != "0.172.0" {
		t.Fatalf("cached version = %q", v)
	}
	if reads != 1 {
		t.Fatalf("reader called %d times, want 1", reads)
	}

	// An empty version is not cached: the rollout may lack session_meta yet.
	emptyReads := 0
	empty := func(string) string { emptyReads++; return "" }
	if v := cache.Version("rollout-b", empty); v != "" {
		t.Fatalf("empty version = %q", v)
	}
	cache.Version("rollout-b", empty)
	if emptyReads != 2 {
		t.Fatalf("empty result cached; reader called %d times, want 2", emptyReads)
	}
}

func TestSessionVersionCacheZeroValue(t *testing.T) {
	var cache codexdiscovery.SessionVersionCache
	reads := 0
	read := func(string) string {
		reads++
		return "0.175.0"
	}
	if v := cache.Version("rollout-z", read); v != "0.175.0" {
		t.Fatalf("zero-value Version = %q, want 0.175.0", v)
	}
	if v := cache.Version("rollout-z", read); v != "0.175.0" || reads != 1 {
		t.Fatalf("second lookup = (%q, reads=%d), want (0.175.0, 1)", v, reads)
	}
}
