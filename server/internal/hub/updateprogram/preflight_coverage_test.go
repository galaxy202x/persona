package updateprogram

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

type coverageInventory struct {
	apps  map[string]assistantwire.ClientApp
	names map[string]string
}

func (c coverageInventory) Snapshot(context.Context, time.Time) (map[string]assistantwire.ClientApp, bool) {
	return c.apps, true
}

func (c coverageInventory) DeviceNames(context.Context, time.Time) (map[string]string, error) {
	return c.names, nil
}

func (c coverageInventory) IsRevoked(string) bool { return false }
func (c coverageInventory) LiveClients() []LiveClient {
	return nil
}

func candidateFloorPolicy(t *testing.T, minProtocol int) installupgrade.HubPolicy {
	t.Helper()
	p, err := installupgrade.ParseHubPolicy([]byte(`{"format":1,"client":{"min_client_protocol":` +
		strconv.Itoa(minProtocol) + `}}`))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestCollectUpgradeClientsCoverageSplit verifies the online preflight reports newly vs already incompatible and
// only adds newly affected identities to the confirmation impact set (unchanged challenge semantics).
func TestCollectUpgradeClientsCoverageSplit(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	deps := PreflightDeps{
		Now:     func() time.Time { return now },
		Running: installupgrade.RunningHubPolicy(),
		Inventory: coverageInventory{
			names: map[string]string{"phone-new": "New Phone", "phone-old": "Old Phone"},
			apps: map[string]assistantwire.ClientApp{
				// Protocol 2 passes the running floor 2 but fails the candidate floor 3: newly affected.
				"phone-new": {Platform: "android", Version: "2.0", Build: "20", ClientProtocol: 2, MinHubProtocol: 1, SeenAt: now},
				// Protocol 1 already fails the running floor: already incompatible, not a new impact.
				"phone-old": {Platform: "ios", Version: "1.0", Build: "10", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now},
			},
		},
	}
	impact := make(ImpactSet)
	snapshot := installupgrade.HubPolicy{}.NewSnapshot(0, 1)
	rows, coverage, err := CollectUpgradeClients(context.Background(), &snapshot, candidateFloorPolicy(t, 3), 1, impact, deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if coverage.KnownAffected() != 2 || coverage.NewlyAffected() != 1 || coverage.AlreadyIncompatible() != 1 {
		t.Fatalf("coverage = %+v, want 2 known / 1 new / 1 already", coverage)
	}
	if coverage.Recoverable() != 2 {
		t.Fatalf("Recoverable = %d, want 2 app-floor gaps", coverage.Recoverable())
	}
	if coverage.ManageableObserved() != 2 || coverage.ManageableRejected() != 2 || !coverage.LastEntryLockout() {
		t.Fatalf("lockout coverage = %+v, want both observed entries rejected", coverage)
	}
	if len(impact) != 1 {
		t.Fatalf("impact set = %d identities, want only the newly affected one: %+v", len(impact), impact)
	}
}

// TestCollectUpgradeClientsCoverageKeepsLockoutFalseWithCompatibleEntry ensures one compatible management entry
// prevents the last-entry lockout verdict.
func TestCollectUpgradeClientsCoverageKeepsLockoutFalseWithCompatibleEntry(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	deps := PreflightDeps{
		Now:     func() time.Time { return now },
		Running: installupgrade.RunningHubPolicy(),
		Inventory: coverageInventory{
			names: map[string]string{"a": "A", "b": "B", "c": "C"},
			apps: map[string]assistantwire.ClientApp{
				"a": {Platform: "ios", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now},
				"b": {Platform: "android", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now},
				"c": {Platform: "macos", ClientProtocol: 3, MinHubProtocol: 1, SeenAt: now},
			},
		},
	}
	impact := make(ImpactSet)
	snapshot := installupgrade.HubPolicy{}.NewSnapshot(0, 1)
	_, coverage, err := CollectUpgradeClients(context.Background(), &snapshot, candidateFloorPolicy(t, 3), 1, impact, deps)
	if err != nil {
		t.Fatal(err)
	}
	if coverage.LastEntryLockout() {
		t.Fatalf("one compatible entry must prevent lockout: %+v", coverage)
	}
	if coverage.ManageableObserved() != 3 || coverage.ManageableRejected() != 2 {
		t.Fatalf("coverage = %+v, want 3 observed / 2 rejected", coverage)
	}
}
