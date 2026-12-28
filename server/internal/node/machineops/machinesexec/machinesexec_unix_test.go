//go:build !windows

package machinesexec_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/node/machineops/machinesexec"
)

func TestMachinesExecArgvAndCommand(t *testing.T) {
	// 1. argv runs directly without shell expansion: "$HOME" must stay literal.
	raw, _ := json.Marshal(wire.MachinesExecParams{
		MachineID: "local",
		Argv:      []string{"/bin/echo", "$HOME", "hello"},
	})
	res, err := machinesexec.Run(context.Background(), raw, "", "")
	if err != nil {
		t.Fatalf("argv machinesExec: %v", err)
	}
	if res.ExitCode != 0 || strings.TrimSpace(res.Output) != "$HOME hello" || res.Truncated || res.TimedOut || res.Cancelled {
		t.Fatalf("unexpected argv result: %+v", res)
	}

	// 2. command executes through /bin/sh -c and merges stdout + stderr.
	raw, _ = json.Marshal(wire.MachinesExecParams{
		MachineID: "local",
		Command:   `echo out-line; echo err-line >&2; exit 7`,
	})
	res, err = machinesexec.Run(context.Background(), raw, "", "")
	if err != nil {
		t.Fatalf("command machinesExec: %v", err)
	}
	if res.ExitCode != 7 || !strings.Contains(res.Output, "out-line") || !strings.Contains(res.Output, "err-line") {
		t.Fatalf("unexpected command result: %+v", res)
	}
}

func TestMachinesExecTruncationAndProcessTreeKill(t *testing.T) {
	// Output truncation at max_output_bytes.
	raw, _ := json.Marshal(wire.MachinesExecParams{
		MachineID:      "local",
		Command:        `head -c 4096 /dev/zero | tr '\0' 'A'`,
		MaxOutputBytes: 128,
	})
	res, err := machinesexec.Run(context.Background(), raw, "", "")
	if err != nil {
		t.Fatalf("truncation machinesExec: %v", err)
	}
	if res.ExitCode != 0 || !res.Truncated || len(res.Output) != 128 || res.Output != strings.Repeat("A", 128) {
		t.Fatalf("unexpected truncation result: exit=%d truncated=%v len=%d", res.ExitCode, res.Truncated, len(res.Output))
	}

	// Timeout kills the entire process group, including backgrounded child processes (no orphans).
	pidFile := t.TempDir() + "/child.pid"
	raw, _ = json.Marshal(wire.MachinesExecParams{
		MachineID: "local",
		Command:   `sleep 30 & echo $! > "` + pidFile + `"; wait`,
		TimeoutMs: 350,
	})
	start := time.Now()
	res, err = machinesexec.Run(context.Background(), raw, "", "")
	if err != nil {
		t.Fatalf("timeout machinesExec: %v", err)
	}
	if !res.TimedOut {
		t.Fatalf("expected timed_out=true, got %+v", res)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout took too long (%v); child likely orphaned", elapsed)
	}
	pidBytes, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read child pid file: %v", err)
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil || childPID <= 0 {
		t.Fatalf("bad child pid %q: %v", string(pidBytes), err)
	}
	// The kernel reaps the killed process group shortly after the call returns.
	for deadline := time.Now().Add(2 * time.Second); !errors.Is(syscall.Kill(childPID, 0), syscall.ESRCH); {
		if time.Now().After(deadline) {
			t.Fatalf("child pid %d survived the process group kill", childPID)
		}
		runtime.Gosched()
	}
}

func TestMachinesExecInteriorInvalidUTF8PreservesTrailingOutput(t *testing.T) {
	// Interior invalid UTF-8 must not erase subsequent valid output or trigger O(N^2) trimming.
	raw, _ := json.Marshal(wire.MachinesExecParams{
		MachineID:      "local",
		Command:        `printf 'prefix\377'; head -c 4096 /dev/zero | tr '\0' 'A'; printf 'suffix'`,
		MaxOutputBytes: 8192,
	})
	res, err := machinesexec.Run(t.Context(), raw, "", "")
	if err != nil {
		t.Fatalf("machinesexec.Run: %v", err)
	}
	if res.ExitCode != 0 || res.Truncated {
		t.Fatalf("unexpected result: exit=%d truncated=%v", res.ExitCode, res.Truncated)
	}
	if !utf8.ValidString(res.Output) {
		t.Fatalf("output is not valid UTF-8")
	}
	if !strings.HasPrefix(res.Output, "prefix") || !strings.HasSuffix(res.Output, strings.Repeat("A", 4096)+"suffix") {
		t.Fatalf("valid output after invalid UTF-8 byte was truncated: len=%d", len(res.Output))
	}

	// Splitting a valid multi-byte UTF-8 rune at max_output_bytes still trims the partial trailing rune cleanly.
	raw, _ = json.Marshal(wire.MachinesExecParams{
		MachineID:      "local",
		Command:        `printf '你好'`,
		MaxOutputBytes: 5,
	})
	res, err = machinesexec.Run(t.Context(), raw, "", "")
	if err != nil {
		t.Fatalf("utf8 boundary machinesexec.Run: %v", err)
	}
	if !res.Truncated || res.Output != "你" {
		t.Fatalf("got truncated=%v output=%q, want truncated=true output=%q", res.Truncated, res.Output, "你")
	}
}

func TestMachinesExecPreCanceledContextDoesNotExecute(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	// Non-existent binary proves cmd.Start is never invoked on an already-canceled context.
	raw, _ := json.Marshal(wire.MachinesExecParams{
		MachineID: "local",
		Argv:      []string{filepath.Join(t.TempDir(), "does-not-exist")},
	})
	res, err := machinesexec.Run(ctx, raw, "", "")
	if err != nil {
		t.Fatalf("expected cancelled result without error, got err=%v", err)
	}
	if !res.Cancelled || res.TimedOut || res.ExitCode != -1 {
		t.Fatalf("unexpected result for pre-canceled ctx: %+v", res)
	}

	// Shell side effect must never run either.
	marker := filepath.Join(t.TempDir(), "ran")
	raw, _ = json.Marshal(wire.MachinesExecParams{
		MachineID: "local",
		Command:   `touch "` + marker + `"`,
	})
	res, err = machinesexec.Run(ctx, raw, "", "")
	if err != nil {
		t.Fatalf("expected cancelled result without error, got err=%v", err)
	}
	if !res.Cancelled || res.ExitCode != -1 {
		t.Fatalf("unexpected result for pre-canceled shell cmd: %+v", res)
	}
	if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("command ran despite pre-canceled context: statErr=%v", statErr)
	}
}

func TestDetachedGrandchildHelper(t *testing.T) {
	if os.Getenv("MACHINESEXEC_DETACHED_SLEEPER") == "1" {
		<-time.After(30 * time.Second)
		return
	}
	pidFile := os.Getenv("MACHINESEXEC_DETACHED_HELPER")
	if pidFile == "" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}
	child := exec.Command(exe, "-test.run=^TestDetachedGrandchildHelper$")
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	child.Env = append(os.Environ(), "MACHINESEXEC_DETACHED_HELPER=", "MACHINESEXEC_DETACHED_SLEEPER=1")
	if err := child.Start(); err != nil {
		t.Fatalf("start detached grandchild: %v", err)
	}
	tmp := pidFile + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
		t.Fatalf("write pid tmp: %v", err)
	}
	if err := os.Rename(tmp, pidFile); err != nil {
		t.Fatalf("rename pid file: %v", err)
	}
	<-time.After(30 * time.Second)
}

func TestMachinesExecDetachedGrandchildDoesNotHangOnCancel(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	t.Setenv("MACHINESEXEC_DETACHED_HELPER", pidFile)

	killGrandchild := func() {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	t.Cleanup(killGrandchild)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	raw, _ := json.Marshal(wire.MachinesExecParams{
		MachineID: "local",
		Argv:      []string{exe, "-test.run=^TestDetachedGrandchildHelper$"},
		TimeoutMs: 15000,
	})
	type outcome struct {
		res wire.MachinesExecResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, runErr := machinesexec.Run(ctx, raw, "", "")
		done <- outcome{res, runErr}
	}()

	// Wait until the detached grandchild is running and holding stdout/stderr open.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, statErr := os.Stat(pidFile); statErr == nil {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatal("detached grandchild helper never wrote pid file")
		}
		select {
		case out := <-done:
			t.Fatalf("Run exited prematurely before grandchild started: res=%+v err=%v", out.res, out.err)
		case <-time.After(10 * time.Millisecond):
		}
	}

	cancel()
	select {
	case out := <-done:
		if out.err != nil {
			t.Fatalf("Run returned error: %v", out.err)
		}
		if !out.res.Cancelled || out.res.TimedOut || out.res.ExitCode != -1 {
			t.Fatalf("unexpected result after cancel: %+v", out.res)
		}
	case <-time.After(4 * time.Second):
		killGrandchild()
		<-done
		t.Fatal("machinesexec.Run hung after cancel while detached grandchild held stdout/stderr open")
	}
}
