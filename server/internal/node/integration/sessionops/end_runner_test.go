package sessionops_test

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// fakeClaudeStart is how every fake Claude begins: it signs in and notes each start in ~/starts: its profile, its
// directory, its arguments and its settings. The node also runs Claude to read the account's usage, soon after it
// connects. That is no conversation's start, so it is not noted. A note is one write: two starts at once stay apart.
const fakeClaudeStart = `#!/bin/sh
case " $* " in *" auth status "*) echo '{"loggedIn":true}'; exit 0 ;; *" --version "*) echo '2.1.353 (Claude Code)'; exit 0 ;; *" --no-session-persistence "*) exit 1 ;; esac
note=$(printf '%s %s' "$CLAUDE_CONFIG_DIR" "$PWD"; printf ' [%s]' "$@"; for a; do [ ! -f "$a" ] || cat "$a"; done)
printf '%s\n==\n' "$note" >> "$HOME/starts"
`

// fakeClaude answers no message, so its turn runs until it is stopped.
const fakeClaude = fakeClaudeStart + `
echo '{"type":"system","subtype":"init"}'
while read -r line; do :; done
`

// startClaude has the node start a conversation on the fake Claude, and returns it with its runner.
func (n *testNode) startClaude() (string, runnerproto.Metadata) {
	n.t.Helper()
	home := os.Getenv("HOME")
	n.t.Setenv("SHELL", "/bin/sh")
	n.t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		n.t.Fatal(err)
	}
	fakeexe.WriteMode(n.t, filepath.Join(bin, "claude"), fakeClaude, 0o700)
	got := n.call("assistant.send", map[string]any{"launcher": "claude", "cwd": filepath.Join(home, ".persona", "assistant"), "text": "hello"})
	var started struct {
		ID string `json:"session_id"`
	}
	if json.Unmarshal([]byte(got.result), &started) != nil || started.ID == "" {
		n.t.Fatalf("assistant.send: %+v", got)
	}
	meta, err := noderunner.ReadMetadata(filepath.Join(n.runners(), started.ID+".json"))
	if err != nil {
		n.t.Fatal(err)
	}
	return started.ID, meta
}

// runners is where the runners of the node's conversations keep their files.
func (n *testNode) runners() string {
	return filepath.Join(filepath.Dir(n.socket), "run", "runners")
}

// A standalone node returns only once the runners of its conversations are done with their files. A runner reports its
// CLI's exit before it writes and removes those files, and the node used to return on that report.
func TestStandaloneEndWaitsForRunnerCleanup(t *testing.T) { checkEndWaitsForRunner(t, false) }

// The same for a conversation the user stopped just before: the node no longer runs it, but its runner is not done.
func TestStandaloneEndWaitsForAJustStoppedRunner(t *testing.T) { checkEndWaitsForRunner(t, true) }

func checkEndWaitsForRunner(t *testing.T, stopFirst bool) {
	n := startNode(t, nil)
	n.configure()
	id, meta := n.startClaude()
	hold, err := net.Dial("unix", meta.Socket) // a controller that says nothing keeps the runner from finishing
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	cliGone := func() bool { return !(osproc.ProcIdentity{Start: meta.ChildStartTime}).StillIs(meta.ChildPID) }
	if stopFirst {
		if got := n.ask("session.interrupt", id, nil); got.message != "" { // answers with the runner still held
			t.Fatalf("session.interrupt: %+v", got)
		}
		n.until("the stopped CLI to exit", cliGone)
		<-time.After(200 * time.Millisecond) // the node hears of the exit, and no longer lists the process
	}
	n.hangUp()
	n.until("the CLI to exit", cliGone)
	select {
	case <-n.ended:
		t.Error("the node returned before its runner was done")
	case <-time.After(500 * time.Millisecond):
	}
	_ = hold.Close()
	select {
	case <-n.ended:
	case <-time.After(patience):
		t.Fatal("the node did not return")
	}
	if (osproc.ProcIdentity{Start: meta.StartTime}).StillIs(meta.PID) {
		t.Error("the node returned while the runner still ran")
	}
	for _, name := range []string{".sock", ".json", ".events"} {
		if _, err := os.Lstat(filepath.Join(n.runners(), id+name)); err == nil {
			t.Errorf("the node returned with the runner's %s left", name)
		}
	}
}
