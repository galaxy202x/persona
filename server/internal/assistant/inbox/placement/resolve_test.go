package placement_test

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inbox/placement"
)

func TestOnlyConfirmedPhysicalOutageUsesBackups(t *testing.T) {
	link := func(_ context.Context, machine string) (bool, bool, bool) {
		return machine != "offline" && machine != "reconnecting", machine == "reconnecting", machine != "unknown"
	}
	var tried []string
	ready := func(_ context.Context, machine string) bool {
		tried = append(tried, machine)
		return machine == "ready"
	}
	backups := []string{"unknown", "reconnecting", "offline", "unhealthy", "ready", "later"}
	for _, primary := range []string{"", "unknown", "online", "reconnecting"} {
		if got := placement.Resolve(t.Context(), primary, backups, link, ready); got != primary || len(tried) != 0 {
			t.Fatalf("%q moved to %q after %v", primary, got, tried)
		}
	}
	if got := placement.Resolve(t.Context(), "offline", backups, link, ready); got != "ready" || !slices.Equal(tried, []string{"unhealthy", "ready"}) {
		t.Fatalf("selected %q after %v", got, tried)
	}
}
