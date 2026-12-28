package devicestest

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/server/internal/tunnel"
	"github.com/tailscale/tailcat"
	"tailscale.com/derp/derpserver"
	"tailscale.com/types/key"
)

// Only this test's ephemeral manager key is accepted. Both processes use the
// same node identity, with a fresh in-memory peer table on every start.
func localTailcat(t *testing.T) (*tunnel.NodeKey, *tunnel.Dialer) {
	t.Helper()
	logf := func(string, ...any) {}
	relay := derpserver.New(key.NewNode(), logf)
	t.Cleanup(func() { relay.Close() })
	srv := httptest.NewTLSServer(derpserver.Handler(relay))
	t.Cleanup(srv.Close)
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	regions := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"Regions":{"900":{"RegionID":900,"RegionCode":"test","Nodes":[{"Name":"test","RegionID":900,"HostName":"127.0.0.1","IPv4":"127.0.0.1","IPv6":"none","STUNPort":-1,"DERPPort":%d,"InsecureForTests":true}]}}}`, port)
	}))
	t.Cleanup(regions.Close)
	hub := key.NewNode()
	dialer := &tunnel.Dialer{Key: hub, DERPMapURL: regions.URL, Logf: logf}
	t.Cleanup(dialer.Close)
	return &tunnel.NodeKey{Key: key.NewNode(), PresharedKey: tailcat.NewPresharedKey(), RegionID: 900, DERPMapURL: regions.URL, Hubs: []key.NodePublic{hub.Public()}}, dialer
}
