// Package sessionops holds black-box tests of the operations the manager asks of a session: each request goes in
// through the manager's side of a real node's connection and takes the node's own dispatch to whoever owns the session,
// here a fake plugin runtime (fakeplugin_test.go) or a fake Codex app-server (fakecodex_test.go).
//
//persona:layer testkit
package sessionops
