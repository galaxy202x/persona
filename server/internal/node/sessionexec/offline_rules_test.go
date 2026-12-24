package sessionexec_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

func TestOfflineBucketSkipsMetadataReadForNonSpaceTranscripts(t *testing.T) {
	// Ordinary coding transcript inside 7d window with no state -> bucket 0 (no meta/bgScan read needed).
	if got := sessionexec.OfflineBucket(24*time.Hour, "", false, "-src-large-repo"); got != 0 {
		t.Fatalf("ordinary fresh coding project = %d, want 0", got)
	}
	// Ordinary coding transcript past 7d window -> dropped (-1).
	if got := sessionexec.OfflineBucket(10*24*time.Hour, "", false, "-src-large-repo"); got != -1 {
		t.Fatalf("ordinary stale coding project = %d, want -1", got)
	}
	// Known non-space state cwd -> bucket 0 when fresh, -1 when stale.
	if got := sessionexec.OfflineBucket(2*time.Hour, "/src/app", false, "-src-app"); got != 0 {
		t.Fatalf("known non-space fresh state = %d, want 0", got)
	}
	if got := sessionexec.OfflineBucket(10*24*time.Hour, "/src/app", false, "-src-app"); got != -1 {
		t.Fatalf("known non-space stale state = %d, want -1", got)
	}
	// Known health/space state cwd -> bucket 1 even past 7d.
	if got := sessionexec.OfflineBucket(10*24*time.Hour, "/home/u/.persona/health", false, "-home-u--persona-health"); got != 1 {
		t.Fatalf("known space state = %d, want 1", got)
	}
	// Encoded project that may be a Space without state -> 2 (caller uses metaQuick).
	if got := sessionexec.OfflineBucket(24*time.Hour, "", false, "-home-u--persona-tracks-work"); got != 2 {
		t.Fatalf("possible space project = %d, want 2", got)
	}
	if got := sessionexec.OfflineBucket(10*24*time.Hour, "", true, "-home-u--persona-health"); got != 2 {
		t.Fatalf("assistantSpace project = %d, want 2", got)
	}
}
