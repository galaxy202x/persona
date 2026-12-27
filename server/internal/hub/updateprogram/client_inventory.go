package updateprogram

import (
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

const (
	// ClientAppsMax is how many client reports the Hub keeps, newest first.
	ClientAppsMax = 32
	// ClientAppsMaxAge is how long a device not seen again stays in the inventory.
	ClientAppsMaxAge = installupgrade.ClientAppsMaxAge
)

// PruneClientApps drops the devices not seen for ClientAppsMaxAge and keeps the newest ClientAppsMax.
func PruneClientApps(m map[string]assistantwire.ClientApp, now time.Time) {
	creds := make([]string, 0, len(m))
	for k, v := range m {
		if now.Sub(v.SeenAt) > ClientAppsMaxAge {
			delete(m, k)
			continue
		}
		creds = append(creds, k)
	}
	if len(creds) <= ClientAppsMax {
		return
	}
	sort.Slice(creds, func(i, j int) bool { return m[creds[i]].SeenAt.After(m[creds[j]].SeenAt) })
	for _, k := range creds[ClientAppsMax:] {
		delete(m, k)
	}
}
