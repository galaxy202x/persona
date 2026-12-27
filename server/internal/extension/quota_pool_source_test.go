package extension

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The contract cannot import this package, so it repeats the manifest's ID rule for a launcher group's quota source:
// every extension and contribution the manifest admits can be bound, and nothing else.
func TestQuotaPoolSourceFollowsManifestIDs(t *testing.T) {
	for _, id := range []string{"a", "0", "example-usage", "team_pool", "a-", strings.Repeat("z", 32),
		"", "-a", "_a", "A", "a.b", "a b", "a/b", "a:b", "é", "a\n", strings.Repeat("z", 33)} {
		for _, source := range []string{"extension:" + id + "/pool", "extension:example/" + id} {
			if got := (assistantwire.GatewayQuotaPool{Source: source, Provider: "claude"}).Valid(); got != ValidID(id) {
				t.Errorf("source %q valid = %v, manifest ID %q valid = %v", source, got, id, ValidID(id))
			}
		}
	}
}
