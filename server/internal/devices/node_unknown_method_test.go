package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The one-time usage re-split was removed, but nodes from v0.10.1 still ask
// usage.resplit.status on connect. The manager's default path forwards it to
// the hub, which answers an unknown-method error; the error reply must not
// end the connection, the following request must still be served, and the
// manager must not log an error line per call.
func TestRemovedUsageResplitRequestsGetUnknownMethodAndConnectionStays(t *testing.T) {
	d := newTestDevices(t)
	var logs logLines
	d.logf = logs.logf

	var asked []string
	d.host().request = func(_ context.Context, p devicewire.NodeCall) (json.RawMessage, error) {
		asked = append(asked, p.Method)
		return nil, &rpc.Error{Message: "unknown method " + p.Method}
	}
	m := newMachine(d, MachineConfig{ID: "box", Name: "box"})

	managerConn, nodeConn := net.Pipe()
	defer managerConn.Close()
	defer nodeConn.Close()
	managerPeer := rpc.New("manager", managerConn)
	nodePeer := rpc.New("node", nodeConn)
	managerPeer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return m.onRequest(ctx, method, params)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { _ = managerPeer.Serve(ctx, managerConn) }()
	go func() { _ = nodePeer.Serve(ctx, nodeConn) }()

	for _, method := range []string{"usage.resplit.status", "usage.resplit"} {
		var out map[string]any
		err := nodePeer.Call(ctx, method, json.RawMessage(`{}`), &out)
		var re *rpc.Error
		if !errors.As(err, &re) || !strings.HasPrefix(re.Message, "unknown method ") {
			t.Fatalf("%s = %v, want an unknown-method error", method, err)
		}
	}
	if len(asked) != 2 {
		t.Fatalf("hub was asked %v, want both methods", asked)
	}

	var features map[string]any
	if err := nodePeer.Call(ctx, "usage.features", json.RawMessage(`{}`), &features); err != nil {
		t.Fatalf("the connection did not serve the next request: %v", err)
	}
	if features["dirs"] != true || features["temp_dirs"] != true {
		t.Fatalf("features = %v", features)
	}
	if len(logs.lines) != 0 {
		t.Fatalf("the manager logged per unknown request: %q", logs.lines)
	}
}
