// Package netdiag converges the Node network and machine-diagnostics domain
// under Plan X+ (tracking issue #33387, W8-1c). Besides plain functions, it owns
// the state of one connection's tunnels (Tunnels), which the node root creates
// and closes in Serve. It covers:
//
//   - local port inventory, listener/proc parsing and platform port readers;
//   - system/shell proxy resolution, URL/no-proxy validation and dead-proxy
//     pruning;
//   - exposed-port persistence and normalization;
//   - one connection's tunnels between computers (Tunnels): their state, the net.*
//     answers and the loopback dial;
//   - the tailcat endpoint reader;
//   - machine health snapshots, health-deny rules and change rendering;
//   - the read-only doctor check library and generated-config checks;
//   - the bounded machine diagnosis / cache-cleanup catalog.
//
// The parsers and rules are plain functions over injected readers and are
// tested on every OS. The other *Node-coupled watchers and launch wiring stay in
// the node root and call this package through its exported API.
//
//persona:layer library
package netdiag
