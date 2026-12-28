package assistantwire_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The prepare route is registered through the Wave 0 S2 twin list; the hub relays it so the manager can run the
// workspace lifecycle. The legacy /api/v1/todos entry was retired with the other backend-workspace routes.
func TestBackendWorkspacePrepareRouteIsRelayed(t *testing.T) {
	if !slices.Contains(assistantwire.Routes, assistantwire.RouteTaskBackendWorkspacePrepare) {
		t.Fatalf("Routes does not have %q: the hub would not relay the manager's prepare route", assistantwire.RouteTaskBackendWorkspacePrepare)
	}
}
