package updateprogram

// NodeConnection pairs a previously online computer's current connection kind with its live status.
type NodeConnection struct {
	id, kind  string
	connected bool
}

func NewNodeConnection(id, kind string, connected bool) NodeConnection {
	return NodeConnection{id: id, kind: kind, connected: connected}
}

func (u *coordinator) missingNodes(ids []string) (missing, blocked []string) {
	nodes := make([]NodeConnection, 0, len(ids))
	for _, id := range ids {
		if n, ok := u.hub.Activity.NodeConnection(id); ok {
			nodes = append(nodes, n)
		}
	}
	return missingNodes(nodes)
}

// missingNodes lists everyone still away and the subset that blocks confirmation at the deadline.
// A connection proves only its own kind works. Keep both lists in the original order for diagnostics.
func missingNodes(nodes []NodeConnection) (missing, blocked []string) {
	connected := make(map[string]bool)
	for _, n := range nodes {
		if n.connected {
			connected[n.kind] = true
		}
	}
	for _, n := range nodes {
		if !n.connected {
			missing = append(missing, n.id)
			if !connected[n.kind] {
				blocked = append(blocked, n.id)
			}
		}
	}
	return missing, blocked
}
