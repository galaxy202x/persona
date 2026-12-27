package node

import (
	"bufio"
	"context"
	"encoding/json"
	"net"

	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// Tunnels between computers (#18406): netdiag.Tunnels owns one connection's tunnels. The root binds its methods, builds
// it for the connection and checks who is calling on node.sock.

func init() {
	nodeRPC(nodeproto.MethodNetAccept, func(n *Node, ctx context.Context, raw json.RawMessage) (nodeproto.NetAcceptReply, error) {
		return n.tunnels.Accept(ctx, raw)
	})
	nodeRPC(nodeproto.MethodNetExposed, func(n *Node, ctx context.Context, raw json.RawMessage) (nodeproto.NetExposed, error) {
		return n.tunnels.Exposed(ctx, raw)
	})
}

// newTunnels is this connection's tunnels, once n.peer and n.streams are its own.
func (n *Node) newTunnels() *netdiag.Tunnels {
	return netdiag.NewTunnels(n.dir, n.logger.Printf, n.streams, n.peer, n.managerNetTunnel.Load, new(net.Dialer).DialContext)
}

// serveNetSock handles net.* requests on node.sock before serveSock's cancel-on-byte goroutine runs,
// so tunnel bytes on net.dial are never read or discarded by serveSock.
func (n *Node) serveNetSock(ctx context.Context, c net.Conn, r *bufio.Reader, line []byte) {
	if !n.localOwner(ctx, c) {
		netdiag.RefuseNetSock(c, asideScriptRefusal)
		return
	}
	n.tunnels.ServeSock(ctx, c, r, line)
}
