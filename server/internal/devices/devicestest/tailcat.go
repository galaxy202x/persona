// Package devicestest runs isolated node upgrade and delivery checks.
//
//persona:layer testkit
package devicestest

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tunnel"
)

// TailcatManager is the real manager side of a two-binary upgrade.
type TailcatManager struct {
	Changed      <-chan struct{}
	Snapshot     func() proto.Machine
	Call         func(context.Context, string, any, any) error
	Deploy       func() error
	Disconnected func() <-chan struct{}
	BinaryDir    func() string
}

func CheckTailcatUpgrade(t *testing.T, open func(context.Context, string, io.Writer) TailcatManager) {
	t.Helper()
	v1, v2 := os.Getenv("PERSONA_TEST_V1"), os.Getenv("PERSONA_TEST_V2")
	if os.Getenv("PERSONA_TEST_TAILCAT") != "1" || v1 == "" || v2 == "" {
		t.Skip("needs the network and two personad builds: see the comment")
	}
	short := func(prefix string) string { // unix socket paths must stay short (node-attach.sock)
		d, err := os.MkdirTemp("/tmp", prefix)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(d) })
		return d
	}
	hubHome, nodeHome := short("jh"), short("jn")
	t.Setenv("HOME", hubHome)        // the hub's key file and node builds live under its home
	t.Setenv("USERPROFILE", hubHome) // os.UserHomeDir on Windows
	hk, err := tunnel.LoadOrCreateHubKey(tunnel.HubKeyPath())
	if err != nil {
		t.Fatal(err)
	}

	// The node's machine: personad v1 installed where deploy puts it, set up for tailcat with this hub's key.
	nodeBin := filepath.Join(nodeHome, ".persona", "bin", "personad")
	CopyFile(t, v1, nodeBin)
	nodeEnv := append(os.Environ(), "HOME="+nodeHome, "XDG_CONFIG_HOME="+filepath.Join(nodeHome, ".config"))
	initCmd := exec.Command(nodeBin, "node", "tailcat", "init", "--hub", hk.Public())
	initCmd.Env = nodeEnv
	var stderr bytes.Buffer
	initCmd.Stderr = &stderr
	out, err := initCmd.Output()
	if err != nil {
		t.Fatalf("tailcat init: %v %s", err, stderr.String())
	}
	addr := strings.TrimSpace(string(out))
	if !strings.HasPrefix(addr, "tc") {
		t.Fatalf("init printed %q", addr)
	}
	addrCmd := exec.Command(nodeBin, "node", "tailcat", "addr")
	addrCmd.Env = nodeEnv
	if again, err := addrCmd.Output(); err != nil || strings.TrimSpace(string(again)) != addr {
		t.Fatalf("tailcat addr: %q %v, want what init printed", again, err)
	}

	// The resident node, restarted when it exits (what launchd / systemd do).
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exited := make(chan struct{}, 4)
	resident := func() {
		cmd := exec.CommandContext(ctx, nodeBin, "node", "--attach")
		cmd.Env = nodeEnv
		cmd.Stderr = logTo(t)
		if err := cmd.Start(); err != nil {
			t.Error(err)
			return
		}
		go func() { _ = cmd.Wait(); exited <- struct{}{} }()
	}
	resident()
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		for {
			select {
			case <-ctx.Done():
				return
			case <-exited:
				if ctx.Err() != nil {
					return
				}
				t.Log("resident node exited: starting it again")
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
				resident()
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-watchDone })

	m := open(ctx, addr, logTo(t))
	snap := WaitMachine(t, m.Snapshot, m.Changed, 3*time.Minute, func(s proto.Machine) bool { return s.Online })
	if snap.Transport != "tailcat" || snap.NodeVersion != "v1" || !snap.NodeMismatch {
		t.Fatalf("connected: transport %q node %q mismatch %v, want tailcat, v1, a mismatch", snap.Transport, snap.NodeVersion, snap.NodeMismatch)
	}
	if snap.Hostname == "" {
		t.Fatalf("no node info over tailcat: %+v", snap)
	}
	t.Logf("online over tailcat (%s), path %q", snap.Hostname, snap.TailcatPath)
	var list struct {
		Sessions []proto.Session `json:"sessions"`
	}
	cctx, ccancel := context.WithTimeout(ctx, 30*time.Second)
	if err := m.Call(cctx, "sessions.list", map[string]any{}, &list); err != nil {
		t.Fatalf("a call over tailcat: %v", err)
	}
	ccancel()

	// "Redeploy" over tailcat: the hub's build v2 replaces v1, the node restarts on it and comes back.
	CopyFile(t, v2, filepath.Join(m.BinaryDir(), "personad-"+runtime.GOOS+"-"+runtime.GOARCH))
	ended := m.Disconnected()
	if err := m.Deploy(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Minute)
	select {
	case <-ended:
	case <-time.After(time.Until(deadline)):
		t.Fatal("the original peer did not disconnect")
	}
	start := time.Now()
	WaitMachine(t, m.Snapshot, m.Changed, 15*time.Second, func(s proto.Machine) bool { return s.Online && s.NodeVersion == "v2" })
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("tailcat reconnect took %s", elapsed)
	} else {
		t.Logf("tailcat reconnect_ms=%d", elapsed.Milliseconds())
	}
	snap = WaitMachine(t, m.Snapshot, m.Changed, time.Until(deadline), func(s proto.Machine) bool { return !s.Deploying && s.Online && s.NodeVersion == "v2" })
	if snap.DeployError != "" || snap.NodeMismatch || snap.Transport != "tailcat" {
		t.Fatalf("after deploy: %+v", snap)
	}
	if b, _ := exec.Command(nodeBin, "version").Output(); strings.TrimSpace(string(b)) != "v2" {
		t.Fatalf("installed binary says %q, want v2", b)
	}
}

// WaitMachine listens to the fixture's state notifications. The channel is
// buffered so a transition between the snapshot and the select is retained.
func WaitMachine(t *testing.T, snapshot func() proto.Machine, changed <-chan struct{}, within time.Duration, ok func(proto.Machine) bool) proto.Machine {
	t.Helper()
	timer := time.NewTimer(within)
	defer timer.Stop()
	for {
		if s := snapshot(); ok(s) {
			return s
		}
		select {
		case <-changed:
		case <-timer.C:
			s := snapshot()
			if !ok(s) {
				t.Fatalf("timed out: %+v", s)
			}
			return s
		}
	}
}

func CopyFile(t *testing.T, from, to string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// logTo is a writer into the test log that goes quiet once the test is over (the node's stderr may still be
// draining then, and logging after the end panics).
func logTo(t *testing.T) io.Writer {
	w := &testLog{t: t}
	t.Cleanup(func() { w.mu.Lock(); w.done = true; w.mu.Unlock() })
	return w
}

type testLog struct {
	t    *testing.T
	mu   sync.Mutex
	done bool
}

func (w *testLog) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.done {
		w.t.Log(strings.TrimRight(string(p), "\n"))
	}
	return len(p), nil
}
