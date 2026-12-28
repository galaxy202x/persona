package noderunner

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/noderunner/runnerproto"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/testhome"
	"pgregory.net/rapid"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "runner" && os.Getenv("PERSONA_TEST_BOOTSTRAP_HELPER") != "" {
		runBootstrapTestHelper(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "runner" && os.Getenv("PERSONA_TEST_REAL_RUNNER") == "1" { // the real runner
		if err := Command(context.Background(), os.Args[2:], "test"); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(testhome.Main(m.Run))
}

func TestTestsRunInAThrowAwayHome(t *testing.T) {
	current, legacy := compat.EnvNames("PERSONA_HOME")
	if !testhome.Active() || os.Getenv(current) != "" || os.Getenv(legacy) != "" {
		t.Fatalf("not isolated: active %v, %s=%q, %s=%q", testhome.Active(), current, os.Getenv(current), legacy, os.Getenv(legacy))
	}
}

func runBootstrapTestHelper(args []string) {
	mode := os.Getenv("PERSONA_TEST_BOOTSTRAP_HELPER")
	if mode == "exit-before-connect" {
		os.Exit(2)
	}
	fs := flag.NewFlagSet("runner", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	_ = fs.String("data-dir", "", "")
	_ = fs.String("log-dir", "", "")
	_ = fs.String("conv", "", "")
	bootstrap := fs.String("bootstrap", "", "")
	if err := fs.Parse(args); err != nil {
		os.Exit(3)
	}
	writeIdentity := func() {
		pidFile := os.Getenv("PERSONA_TEST_BOOTSTRAP_PIDFILE")
		if pidFile == "" {
			os.Exit(4)
		}
		pid := os.Getpid()
		id := osproc.Identify(pid)
		tmp := pidFile + ".tmp"
		if err := os.WriteFile(tmp, []byte(fmt.Sprintf("%d %s", pid, id.Start)), 0600); err != nil {
			os.Exit(5)
		}
		if err := os.Rename(tmp, pidFile); err != nil {
			os.Exit(6)
		}
	}
	switch mode {
	case "hang-before-connect":
		writeIdentity()
		<-time.NewTimer(time.Hour).C
	case "hang-after-connect", "bad-endpoints-and-hang":
		c, err := net.DialTimeout("unix", *bootstrap, 5*time.Second)
		if err != nil {
			os.Exit(7)
		}
		defer c.Close()
		var res runnerproto.Resources
		if err := json.NewDecoder(c).Decode(&res); err != nil {
			os.Exit(8)
		}
		writeIdentity()
		if mode == "bad-endpoints-and-hang" {
			_, _ = io.WriteString(c, "not-json\n")
		}
		<-time.NewTimer(time.Hour).C
	case "endpoints-and-hang", "endpoints-then-hang-on-child":
		c, err := net.DialTimeout("unix", *bootstrap, 5*time.Second)
		if err != nil {
			os.Exit(7)
		}
		defer c.Close()
		var res runnerproto.Resources
		if err := json.NewDecoder(c).Decode(&res); err != nil {
			os.Exit(8)
		}
		writeIdentity()
		if err := json.NewEncoder(c).Encode(runnerproto.Endpoints{}); err != nil {
			os.Exit(10)
		}
		if mode == "endpoints-and-hang" {
			<-time.NewTimer(time.Hour).C
		}
		var child runnerproto.Child
		if err := json.NewDecoder(c).Decode(&child); err != nil {
			<-time.NewTimer(time.Hour).C
		}
		<-time.NewTimer(time.Hour).C
	default:
		os.Exit(9)
	}
}

func readBootstrapIdentity(t *testing.T, pidFile string) (int, osproc.ProcIdentity, bool) {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	if err != nil {
		return 0, osproc.ProcIdentity{}, false
	}
	parts := strings.SplitN(strings.TrimSpace(string(b)), " ", 2)
	pid, err := strconv.Atoi(parts[0])
	if err != nil || pid <= 1 {
		t.Fatalf("invalid helper identity %q: %v", string(b), err)
	}
	var id osproc.ProcIdentity
	if len(parts) == 2 {
		id.Start = parts[1]
	}
	t.Cleanup(func() {
		if id.Start != "" {
			if id.StillIs(pid) {
				_ = osproc.StopGroup(pid, true)
				_ = id.KillIfStill(pid)
			}
			return
		}
		_ = osproc.StopGroup(pid, true)
		_ = osproc.Kill(pid)
	})
	return pid, id, true
}

func waitBootstrapIdentity(t *testing.T, pidFile string, prepErr <-chan error) (int, osproc.ProcIdentity) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case err := <-prepErr:
			t.Fatalf("Prepare returned before helper started: %v", err)
		case <-deadline.C:
			t.Fatalf("timed out waiting for helper pid file %s", pidFile)
		case <-tick.C:
			if pid, id, ok := readBootstrapIdentity(t, pidFile); ok {
				return pid, id
			}
		}
	}
}

func assertHelperGone(t *testing.T, pid int, id osproc.ProcIdentity, where string) {
	t.Helper()
	if id.Start != "" {
		if id.StillIs(pid) {
			t.Fatalf("detached helper pid %d still alive after %s", pid, where)
		}
		return
	}
	if osproc.AliveMine(pid) {
		t.Fatalf("detached helper pid %d still alive after %s", pid, where)
	}
}

func TestPrepareCancelBeforeConnectKillsChild(t *testing.T) {
	dir, err := os.MkdirTemp("", "nrp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	pidFile := filepath.Join(dir, "helper.pid")
	t.Setenv("PERSONA_TEST_BOOTSTRAP_HELPER", "hang-before-connect")
	t.Setenv("PERSONA_TEST_BOOTSTRAP_PIDFILE", pidFile)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		p, err := Prepare(ctx, os.Args[0], dir, filepath.Join(dir, "logs"), "cancel-accept", runnerproto.Resources{})
		if p != nil {
			_ = p.Close()
		}
		errCh <- err
	}()

	pid, id := waitBootstrapIdentity(t, pidFile, errCh)
	cancel()

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("Prepare succeeded despite cancellation")
		}
	case <-timer.C:
		t.Fatal("Prepare did not return after context cancellation")
	}

	assertHelperGone(t, pid, id, "Prepare failed on Accept")
}

func TestPrepareExitBeforeConnectUnblocksAccept(t *testing.T) {
	dir, err := os.MkdirTemp("", "nrp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("PERSONA_TEST_BOOTSTRAP_HELPER", "exit-before-connect")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		p, err := Prepare(ctx, os.Args[0], dir, filepath.Join(dir, "logs"), "early-exit", runnerproto.Resources{})
		if p != nil {
			_ = p.Close()
		}
		errCh <- err
	}()

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("Prepare succeeded despite helper exiting immediately")
		}
	case <-timer.C:
		cancel()
		t.Fatal("Prepare hung in Accept after child exited without connecting")
	}
}

func TestPrepareCancelDuringResourceExchangeKillsChild(t *testing.T) {
	dir, err := os.MkdirTemp("", "nrp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	pidFile := filepath.Join(dir, "helper.pid")
	t.Setenv("PERSONA_TEST_BOOTSTRAP_HELPER", "hang-after-connect")
	t.Setenv("PERSONA_TEST_BOOTSTRAP_PIDFILE", pidFile)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		p, err := Prepare(ctx, os.Args[0], dir, filepath.Join(dir, "logs"), "cancel-exchange", runnerproto.Resources{})
		if p != nil {
			_ = p.Close()
		}
		errCh <- err
	}()

	pid, id := waitBootstrapIdentity(t, pidFile, errCh)
	cancel()

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("Prepare succeeded despite cancellation during resource exchange")
		}
	case <-timer.C:
		t.Fatal("Prepare ignored context cancellation during resource exchange")
	}

	assertHelperGone(t, pid, id, "Prepare failed on cancel during resource exchange")
}

func TestPrepareDecodeErrorKillsChild(t *testing.T) {
	dir, err := os.MkdirTemp("", "nrp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	pidFile := filepath.Join(dir, "helper.pid")
	t.Setenv("PERSONA_TEST_BOOTSTRAP_HELPER", "bad-endpoints-and-hang")
	t.Setenv("PERSONA_TEST_BOOTSTRAP_PIDFILE", pidFile)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		p, err := Prepare(ctx, os.Args[0], dir, filepath.Join(dir, "logs"), "bad-endpoints", runnerproto.Resources{})
		if p != nil {
			_ = p.Close()
		}
		errCh <- err
	}()

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("Prepare succeeded despite malformed endpoints payload")
		}
	case <-timer.C:
		t.Fatal("Prepare did not return after malformed endpoints payload")
	}

	pid, id, ok := readBootstrapIdentity(t, pidFile)
	if !ok {
		t.Fatalf("missing helper identity file %s", pidFile)
	}
	assertHelperGone(t, pid, id, "Prepare failed decoding endpoints")
}

// A child the runner cannot start (here its working directory is gone) fails the launch with why, as a direct start's
// error says it: the node shows it in the conversation's start failure (start claude: …).
func TestLaunchSaysWhyTheChildCouldNotStart(t *testing.T) {
	t.Setenv("PERSONA_TEST_REAL_RUNNER", "1")
	dir, err := os.MkdirTemp("", "nr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p, err := Prepare(ctx, binary, dir, filepath.Join(dir, "logs"), "launch-error", runnerproto.Resources{})
	if err != nil {
		t.Fatal(err)
	}
	_, m, err := p.Launch(ctx, runnerproto.Child{Argv: []string{binary, "-test.run=^$"}, Cwd: filepath.Join(dir, "gone")})
	if err == nil {
		t.Fatal("a child launched in a directory that is gone")
	}
	cause, ok := strings.CutPrefix(err.Error(), "runner child launch failed: ")
	if !ok || cause == "" || runtime.GOOS != "windows" && !strings.Contains(cause, syscall.ENOENT.Error()) {
		t.Fatalf("launch error %q, want why the child could not start", err)
	}
	if m.ChildPID != 0 || m.LaunchFailure == nil || m.LaunchFailure.Code != runnerproto.LaunchFailureChildStart {
		t.Fatalf("a child that never started: metadata %+v, failure %+v", m, m.LaunchFailure)
	}
	p.Wait() // the runner ends by itself
}

func TestPreparedCloseAbortsHungRunner(t *testing.T) {
	dir, err := os.MkdirTemp("", "nrp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	pidFile := filepath.Join(dir, "helper.pid")
	t.Setenv("PERSONA_TEST_BOOTSTRAP_HELPER", "endpoints-and-hang")
	t.Setenv("PERSONA_TEST_BOOTSTRAP_PIDFILE", pidFile)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, err := Prepare(ctx, os.Args[0], dir, filepath.Join(dir, "logs"), "close-hung", runnerproto.Resources{})
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	pid, id, ok := readBootstrapIdentity(t, pidFile)
	if !ok {
		t.Fatalf("missing helper identity file %s", pidFile)
	}
	_ = p.Close()
	assertHelperGone(t, pid, id, "Prepared.Close")
	// Repeated Close calls remain idempotent.
	if err := p.Close(); err != nil {
		t.Fatalf("second Close returned unexpected error: %v", err)
	}
}

func TestPreparedLaunchFailureAbortsHungRunner(t *testing.T) {
	dir, err := os.MkdirTemp("", "nrp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	pidFile := filepath.Join(dir, "helper.pid")
	t.Setenv("PERSONA_TEST_BOOTSTRAP_HELPER", "endpoints-then-hang-on-child")
	t.Setenv("PERSONA_TEST_BOOTSTRAP_PIDFILE", pidFile)

	prepCtx, prepCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer prepCancel()
	p, err := Prepare(prepCtx, os.Args[0], dir, filepath.Join(dir, "logs"), "launch-hung", runnerproto.Resources{})
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	pid, id, ok := readBootstrapIdentity(t, pidFile)
	if !ok {
		t.Fatalf("missing helper identity file %s", pidFile)
	}
	launchCtx, launchCancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer launchCancel()
	if _, _, err := p.Launch(launchCtx, runnerproto.Child{Argv: []string{"true"}}); err == nil {
		t.Fatal("Launch succeeded despite hung helper")
	}
	assertHelperGone(t, pid, id, "Prepared.Launch timeout")
}

func TestPreparedLaunchDoesNotInheritExpiredPrepareDeadline(t *testing.T) {
	dir, err := os.MkdirTemp("", "nrp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "boot.sock")
	ln, err := osproc.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	done := make(chan struct{})
	peerErr := make(chan error, 1)
	go func() {
		defer close(done)
		c, err := net.DialTimeout("unix", sock, 5*time.Second)
		if err != nil {
			peerErr <- err
			return
		}
		defer c.Close()
		dec := json.NewDecoder(c)
		var res runnerproto.Resources
		if err := dec.Decode(&res); err != nil {
			peerErr <- err
			return
		}
		if err := json.NewEncoder(c).Encode(runnerproto.Endpoints{CacheBase: "http://127.0.0.1:1"}); err != nil {
			peerErr <- err
			return
		}
		var child runnerproto.Child
		if err := dec.Decode(&child); err != nil {
			peerErr <- err
			return
		}
		if err := json.NewEncoder(c).Encode(runnerproto.Metadata{Conv: "prep-deadline", PID: 42}); err != nil {
			peerErr <- err
			return
		}
		var ack bool
		if err := dec.Decode(&ack); err != nil || !ack {
			peerErr <- fmt.Errorf("ack=%v err=%v", ack, err)
			return
		}
		peerErr <- nil
	}()

	srvConn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}

	prepCtx, prepCancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer prepCancel()
	var aborted atomic.Bool
	p := &Prepared{
		conn:       srvConn,
		dec:        json.NewDecoder(io.LimitReader(srvConn, maxFrame)),
		done:       done,
		abortFn:    func() { aborted.Store(true) },
		abortGrace: 50 * time.Millisecond,
		dialFn: func(context.Context, runnerproto.Metadata, uint64) (*Client, error) {
			a, b := net.Pipe()
			_ = b.Close()
			return &Client{conn: &controlConn{Conn: a}}, nil
		},
	}
	if err := prepareAcceptedConn(prepCtx, p, runnerproto.Resources{}); err != nil {
		t.Fatalf("prepareAcceptedConn: %v", err)
	}

	// Wait deterministically for prepCtx's deadline to expire before invoking Launch.
	<-prepCtx.Done()

	launchCtx, launchCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer launchCancel()
	client, meta, err := p.Launch(launchCtx, runnerproto.Child{Argv: []string{"true"}})
	if err != nil || client == nil || meta.Conv != "prep-deadline" {
		t.Fatalf("Launch failed under fresh launchCtx after prepCtx expired: client=%v meta=%+v err=%v", client, meta, err)
	}
	if err := <-peerErr; err != nil {
		t.Fatalf("peer handshake failed: %v", err)
	}
	if aborted.Load() {
		t.Fatal("successful Launch must not abort runner")
	}
	// Post-launch Close must remain a non-destructive no-op on the live runner.
	_ = p.Close()
	if aborted.Load() {
		t.Fatal("Close after successful Launch aborted live runner")
	}
}

func TestPreparedCloseAfterSuccessfulLaunchKeepsRealRunnerAlive(t *testing.T) {
	t.Setenv("PERSONA_TEST_REAL_RUNNER", "1")
	dir, err := os.MkdirTemp("", "nr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p, err := Prepare(ctx, binary, dir, filepath.Join(dir, "logs"), "keep-alive", runnerproto.Resources{})
	if err != nil {
		t.Fatal(err)
	}
	// Run a short sleeping test-helper child (reusing hang-before-connect helper? Use test binary sleep-free via -test.run or helper).
	childEnv := append(os.Environ(), "PERSONA_TEST_BOOTSTRAP_HELPER=hang-before-connect", "PERSONA_TEST_BOOTSTRAP_PIDFILE="+filepath.Join(dir, "child.pid"))
	c, m, err := p.Launch(ctx, runnerproto.Child{
		Argv: []string{binary, "runner"},
		Env:  childEnv,
		Cwd:  dir,
	})
	if err != nil {
		t.Fatalf("Launch failed: %v", err)
	}
	defer func() {
		_ = c.Send(runnerproto.Request{Type: runnerproto.RequestSignal, Signal: "kill"})
		_ = c.Close()
		p.Wait()
	}()

	// Closing Prepared after Launch succeeded must NOT tear down the live runner or child.
	_ = p.Close()
	if !(osproc.ProcIdentity{Start: m.StartTime}).StillIs(m.PID) {
		t.Fatalf("runner pid %d died after post-Launch Prepared.Close", m.PID)
	}
	// A second Launch call on the already-launched Prepared must fail without killing the runner.
	if _, _, err := p.Launch(ctx, runnerproto.Child{Argv: []string{"true"}}); err == nil {
		t.Fatal("second Launch unexpectedly succeeded")
	}
	if !(osproc.ProcIdentity{Start: m.StartTime}).StillIs(m.PID) {
		t.Fatalf("runner pid %d died after rejected second Launch", m.PID)
	}
}

func TestPreparedLaunchDialFailureAbortsAndCleansOnlyOwnRendezvous(t *testing.T) {
	dir, err := os.MkdirTemp("", "nrp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "dial-fail.sock")
	metaPath := filepath.Join(dir, "dial-fail.json")
	if err := os.WriteFile(sock, []byte("stale-sock"), 0600); err != nil {
		t.Fatal(err)
	}
	// Use a dead PID (999999999 is non-existent, StartTime non-empty) so StillIs returns false.
	const deadPID = 999999999
	const deadStart = "fake-start-time-token"
	metaBytes, err := json.Marshal(runnerproto.Metadata{
		Conv:           "dial-fail",
		PID:            deadPID,
		StartTime:      deadStart,
		RunnerProtocol: runnerproto.Protocol,
		Socket:         sock,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath, metaBytes, 0600); err != nil {
		t.Fatal(err)
	}

	c1, c2 := net.Pipe()
	defer c2.Close()
	done := make(chan struct{})
	go func() {
		var child runnerproto.Child
		if err := json.NewDecoder(c2).Decode(&child); err != nil {
			return
		}
		_ = json.NewEncoder(c2).Encode(runnerproto.Metadata{
			Conv:           "dial-fail",
			PID:            deadPID,
			StartTime:      deadStart,
			RunnerProtocol: runnerproto.Protocol,
			Socket:         sock,
		})
		var ack bool
		_ = json.NewDecoder(c2).Decode(&ack)
		// Simulate a hung/cached runner that does not exit on its own until abortFn runs.
		<-done
	}()

	var aborted atomic.Bool
	p := &Prepared{
		conn:       c1,
		dec:        json.NewDecoder(io.LimitReader(c1, maxFrame)),
		done:       done,
		socket:     sock,
		conv:       "dial-fail",
		pid:        deadPID,
		procID:     osproc.ProcIdentity{Start: deadStart},
		abortGrace: 20 * time.Millisecond,
		abortFn: func() {
			aborted.Store(true)
			close(done)
		},
		dialFn: func(context.Context, runnerproto.Metadata, uint64) (*Client, error) {
			return nil, fmt.Errorf("injected dial failure")
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := p.Launch(ctx, runnerproto.Child{Argv: []string{"true"}}); err == nil {
		t.Fatal("Launch succeeded despite injected dial failure")
	}
	if !aborted.Load() {
		t.Fatal("failed Dial did not abort hung runner")
	}
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("stale socket %s still exists after failed Launch teardown: err=%v", sock, err)
	}
	if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
		t.Fatalf("stale metadata %s still exists after failed Launch teardown: err=%v", metaPath, err)
	}

	// Verify cleanupStaleRendezvous never deletes a replacement runner's files with a different identity.
	otherSock := filepath.Join(dir, "other.sock")
	otherMeta := filepath.Join(dir, "other.json")
	if err := os.WriteFile(otherSock, []byte("other-sock"), 0600); err != nil {
		t.Fatal(err)
	}
	otherBytes, _ := json.Marshal(runnerproto.Metadata{
		Conv:           "other",
		PID:            deadPID,
		StartTime:      "different-runner-start",
		RunnerProtocol: runnerproto.Protocol,
		Socket:         otherSock,
	})
	if err := os.WriteFile(otherMeta, otherBytes, 0600); err != nil {
		t.Fatal(err)
	}
	cleanupStaleRendezvous(otherSock, "other", deadPID, deadStart)
	if _, err := os.Stat(otherSock); err != nil {
		t.Fatalf("cleanupStaleRendezvous deleted another launch's socket: %v", err)
	}
	if _, err := os.Stat(otherMeta); err != nil {
		t.Fatalf("cleanupStaleRendezvous deleted another launch's metadata: %v", err)
	}
}

func TestRunBootstrapClearsPrepareDeadlineBeforeLaunch(t *testing.T) {
	origTimeout := bootstrapExchangeTimeout
	bootstrapExchangeTimeout = 40 * time.Millisecond
	t.Cleanup(func() { bootstrapExchangeTimeout = origTimeout })

	dir, err := os.MkdirTemp("", "nr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket, _, err := paths(dir, "runner-prep-deadline")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
		t.Fatal(err)
	}
	bootSock := socket + ".boot"
	ln, err := osproc.Listen("unix", bootSock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	defer os.Remove(bootSock)

	runnerCtx, runnerCancel := context.WithCancel(context.Background())
	defer runnerCancel()
	done := make(chan struct{})
	runnerErr := make(chan error, 1)
	go func() {
		defer close(done)
		runnerErr <- runBootstrap(runnerCtx, bootSock, dir, "runner-prep-deadline", "test")
	}()

	srvConn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	p := &Prepared{
		conn:       srvConn,
		dec:        json.NewDecoder(io.LimitReader(srvConn, maxFrame)),
		done:       done,
		abortFn:    runnerCancel,
		abortGrace: 500 * time.Millisecond,
	}
	// Let both prepCtx and the 40ms runner-side bootstrapExchangeTimeout expire between Prepare and Launch.
	prepCtx, prepCancel := context.WithTimeout(context.Background(), 90*time.Millisecond)
	defer prepCancel()
	if err := prepareAcceptedConn(prepCtx, p, runnerproto.Resources{}); err != nil {
		t.Fatalf("prepareAcceptedConn: %v", err)
	}
	<-prepCtx.Done()

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launchCtx, launchCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer launchCancel()
	_, m, err := p.Launch(launchCtx, runnerproto.Child{
		Argv: []string{binary, "-test.run=^$"},
		Cwd:  filepath.Join(dir, "gone"),
	})
	if err == nil || m.LaunchFailure == nil || m.LaunchFailure.Code != runnerproto.LaunchFailureChildStart {
		t.Fatalf("expected Launch to reach Run and report LaunchFailureChildStart after Prepare timeout elapsed, got meta=%+v err=%v", m, err)
	}
	<-done
	_ = <-runnerErr
}

func TestLaunchRejectsExpiredContextDuringControlHandshake(t *testing.T) {
	// 1. dialHandshake itself must abort promptly when ctx cancels while awaiting EventReady.
	dir, err := os.MkdirTemp("", "nrp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "hs.sock")
	ln, err := osproc.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	hsReceived := make(chan struct{})
	releasePeer := make(chan struct{})
	defer close(releasePeer)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var hs runnerproto.Handshake
		if err := json.NewDecoder(c).Decode(&hs); err == nil {
			close(hsReceived)
			<-releasePeer
		}
	}()

	dialCtx, dialCancel := context.WithCancel(context.Background())
	dialErrCh := make(chan error, 1)
	go func() {
		_, err := Dial(dialCtx, runnerproto.Metadata{Conv: "hs", PID: 42, StartTime: "s", Socket: sock}, 0)
		dialErrCh <- err
	}()
	select {
	case <-hsReceived:
	case <-time.After(2 * time.Second):
		dialCancel()
		t.Fatal("handshake was never received by test listener")
	}
	dialCancel()
	select {
	case err := <-dialErrCh:
		if err == nil {
			t.Fatal("Dial succeeded despite context cancellation during handshake")
		}
	case <-time.After(1 * time.Second):
		t.Fatal("Dial ignored context cancellation and waited for the 5s handshake deadline")
	}

	// 2. Even if dialFn returns a client right as launchCtx expires, Launch must reject
	// committing, close the client, and execute incomplete-launch teardown.
	c1, c2 := net.Pipe()
	defer c2.Close()
	done := make(chan struct{})
	go func() {
		var child runnerproto.Child
		if err := json.NewDecoder(c2).Decode(&child); err != nil {
			return
		}
		_ = json.NewEncoder(c2).Encode(runnerproto.Metadata{Conv: "cancel-commit", PID: 42})
		var ack bool
		_ = json.NewDecoder(c2).Decode(&ack)
		<-done
	}()

	launchCtx, launchCancel := context.WithCancel(context.Background())
	var aborted atomic.Bool
	clientClosed := make(chan struct{})
	p := &Prepared{
		conn:       c1,
		dec:        json.NewDecoder(io.LimitReader(c1, maxFrame)),
		done:       done,
		abortGrace: 20 * time.Millisecond,
		abortFn: func() {
			aborted.Store(true)
			close(done)
		},
		dialFn: func(context.Context, runnerproto.Metadata, uint64) (*Client, error) {
			launchCancel()
			a, b := net.Pipe()
			go func() {
				defer close(clientClosed)
				var buf [1]byte
				_, _ = b.Read(buf[:])
				_ = b.Close()
			}()
			return &Client{conn: &controlConn{Conn: a}}, nil
		},
	}

	c, _, err := p.Launch(launchCtx, runnerproto.Child{Argv: []string{"true"}})
	if !errors.Is(err, context.Canceled) || c != nil {
		t.Fatalf("expected Launch to reject canceled context before commit, got c=%v err=%v", c, err)
	}
	if !aborted.Load() {
		t.Fatal("Launch did not tear down runner after rejecting post-dial canceled context")
	}
	select {
	case <-clientClosed:
	case <-time.After(time.Second):
		t.Fatal("Launch did not close the dialed client after rejecting canceled context")
	}
	// Calling Close after rejected commit must stay safe and idempotent.
	_ = p.Close()
}

func TestCleanupStaleRendezvousPreMetadataOwnerStamp(t *testing.T) {
	dir, err := os.MkdirTemp("", "nrp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	const deadPID = 999999999
	const deadStart = "pre-meta-start-token"

	// 1. Pre-metadata socket with matching owner stamp is cleaned so a retry can bind the same socket.
	sock := filepath.Join(dir, "pre-meta.sock")
	ownerPath := sock + ".owner"
	ln, err := osproc.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if unix, ok := ln.(*osproc.UnixListener); ok {
		unix.SetUnlinkOnClose(false)
	}
	_ = ln.Close()
	if err := writeSocketOwner(ownerPath, deadPID, deadStart); err != nil {
		t.Fatal(err)
	}
	cleanupStaleRendezvous(sock, "pre-meta", deadPID, deadStart)
	if _, err := os.Lstat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pre-metadata stale socket was not removed: err=%v", err)
	}
	if _, err := os.Lstat(ownerPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pre-metadata owner stamp was not removed: err=%v", err)
	}
	// Retry binding the exact same conversation socket must now succeed.
	retryLn, err := osproc.Listen("unix", sock)
	if err != nil {
		t.Fatalf("retry listen failed after pre-metadata cleanup: %v", err)
	}
	_ = retryLn.Close()

	// 2. Pre-metadata socket owned by a DIFFERENT runner identity must never be deleted.
	foreignSock := filepath.Join(dir, "foreign.sock")
	foreignOwner := foreignSock + ".owner"
	if err := os.WriteFile(foreignSock, []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeSocketOwner(foreignOwner, deadPID, "other-runner-start"); err != nil {
		t.Fatal(err)
	}
	cleanupStaleRendezvous(foreignSock, "foreign", deadPID, deadStart)
	if _, err := os.Lstat(foreignSock); err != nil {
		t.Fatalf("cleanupStaleRendezvous deleted foreign pre-metadata socket: %v", err)
	}
	if _, err := os.Lstat(foreignOwner); err != nil {
		t.Fatalf("cleanupStaleRendezvous deleted foreign owner stamp: %v", err)
	}

	// 3. Unstamped socket without metadata must never be deleted.
	unstampedSock := filepath.Join(dir, "unstamped.sock")
	if err := os.WriteFile(unstampedSock, []byte("unstamped"), 0600); err != nil {
		t.Fatal(err)
	}
	cleanupStaleRendezvous(unstampedSock, "unstamped", deadPID, deadStart)
	if _, err := os.Lstat(unstampedSock); err != nil {
		t.Fatalf("cleanupStaleRendezvous deleted unstamped socket: %v", err)
	}
}

func TestPreparedLifecycleRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.SampledFrom([]string{
			"ok",
			"skip_launch",
			"ctx_canceled_before",
			"peer_hang_on_child",
			"launch_failure",
			"dial_fail",
		}).Draw(rt, "mode")
		peerHungOnClose := rapid.Bool().Draw(rt, "peer_hung_on_close")
		closeBeforeLaunch := rapid.Bool().Draw(rt, "close_before_launch")
		concurrentClose := rapid.Bool().Draw(rt, "concurrent_close")
		extraCloseCount := rapid.IntRange(0, 2).Draw(rt, "extra_close_count")
		secondLaunch := rapid.Bool().Draw(rt, "second_launch")

		c1, c2 := net.Pipe()
		done := make(chan struct{})
		var doneOnce sync.Once
		finishPeer := func() { doneOnce.Do(func() { close(done) }) }
		var aborted atomic.Bool
		var peerWG sync.WaitGroup
		peerWG.Go(func() {
			defer c2.Close()
			if !peerHungOnClose {
				defer finishPeer()
			}
			dec := json.NewDecoder(c2)
			var res runnerproto.Resources
			if err := dec.Decode(&res); err != nil {
				return
			}
			if err := json.NewEncoder(c2).Encode(runnerproto.Endpoints{}); err != nil {
				return
			}
			if mode == "skip_launch" || closeBeforeLaunch || mode == "ctx_canceled_before" {
				// Wait for EOF or abort.
				var child runnerproto.Child
				_ = dec.Decode(&child)
				return
			}
			var child runnerproto.Child
			if err := dec.Decode(&child); err != nil {
				return
			}
			switch mode {
			case "peer_hang_on_child":
				<-done
				return
			case "launch_failure":
				_ = json.NewEncoder(c2).Encode(runnerproto.Metadata{
					LaunchFailure: &runnerproto.LaunchFailure{Code: runnerproto.LaunchFailureChildStart, Message: "boom"},
				})
				return
			case "ok", "dial_fail":
				if err := json.NewEncoder(c2).Encode(runnerproto.Metadata{Conv: "rapid-conv", PID: 1}); err != nil {
					return
				}
				var ack bool
				_ = dec.Decode(&ack)
				if mode == "dial_fail" && peerHungOnClose {
					<-done
				}
			}
		})

		p := &Prepared{
			conn:       c1,
			dec:        json.NewDecoder(io.LimitReader(c1, maxFrame)),
			done:       done,
			abortGrace: 10 * time.Millisecond,
			abortFn: func() {
				aborted.Store(true)
				finishPeer()
			},
			dialFn: func(context.Context, runnerproto.Metadata, uint64) (*Client, error) {
				if mode == "dial_fail" {
					return nil, fmt.Errorf("dial failed")
				}
				a, b := net.Pipe()
				_ = b.Close()
				return &Client{conn: &controlConn{Conn: a}}, nil
			},
		}

		prepCtx, prepCancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := prepareAcceptedConn(prepCtx, p, runnerproto.Resources{}); err != nil {
			prepCancel()
			finishPeer()
			peerWG.Wait()
			rt.Fatalf("prepareAcceptedConn failed: %v", err)
		}
		prepCancel()

		if closeBeforeLaunch {
			_ = p.Close()
		}

		var launchErr error
		launchAttempted := mode != "skip_launch"
		var concWG sync.WaitGroup
		if launchAttempted {
			if concurrentClose {
				concWG.Go(func() { _ = p.Close() })
			}
			launchCtx, launchCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			if mode == "ctx_canceled_before" {
				launchCancel()
			} else if mode == "peer_hang_on_child" {
				launchCancel()
				launchCtx, launchCancel = context.WithTimeout(context.Background(), 20*time.Millisecond)
			}
			_, _, launchErr = p.Launch(launchCtx, runnerproto.Child{Argv: []string{"true"}})
			launchCancel()
			concWG.Wait()
		} else {
			_ = p.Close()
		}

		if secondLaunch {
			if _, _, err2 := p.Launch(context.Background(), runnerproto.Child{Argv: []string{"true"}}); err2 == nil {
				rt.Fatal("second Launch must never succeed")
			}
		}
		for range extraCloseCount {
			_ = p.Close()
		}

		launchSucceeded := launchAttempted && launchErr == nil
		if launchSucceeded {
			if aborted.Load() {
				rt.Fatalf("successful Launch (mode=%s) was aborted", mode)
			}
			// Clean up test goroutine for the live peer.
			finishPeer()
		} else {
			// Incomplete launch MUST have terminated/aborted the runner before returning.
			select {
			case <-done:
			default:
				rt.Fatalf("incomplete launch (mode=%s closeBefore=%v concClose=%v hung=%v) returned with runner still alive",
					mode, closeBeforeLaunch, concurrentClose, peerHungOnClose)
			}
		}
		peerWG.Wait()
	})
}
