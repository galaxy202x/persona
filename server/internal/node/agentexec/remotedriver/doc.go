// Package remotedriver adapts one hello'd runtime.sock connection into the
// agentexec capability contracts. One Driver serves one connection: the node
// builds it at each hello (NewNodeHello) and its runtimeConn holds it, on a
// resident and a standalone node alike. A session's operations run on the
// driver of the connection that owns it. The Bridge registers that same Driver's
// capability tables in the process agentexec.Registry, on a resident node only,
// and removes them on disconnect.
//
// The package never imports internal/node, so it stays unit-testable and the
// dependency points inward at the agentexec contracts plus proto types.
//
//persona:layer library
package remotedriver
