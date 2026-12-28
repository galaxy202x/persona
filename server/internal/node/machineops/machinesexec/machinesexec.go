// Package machinesexec runs one owner-confirmed, bounded command on this computer for machines.exec (#16741): the
// manager asked the owner first, the hub checked the computer and the caller, and this runs it with no stdin, in a
// process group of its own that a timeout or a cancel kills whole, with its combined output capped.
//
//persona:layer library
package machinesexec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// limitedWriter captures at most limit bytes and records whether any additional bytes were discarded.
// It always returns len(p), nil so the child process never blocks writing stdout/stderr.
type limitedWriter struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rem := w.limit - w.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = w.buf.Write(p)
		} else {
			_, _ = w.buf.Write(p[:rem])
			w.truncated = true
		}
	} else if len(p) > 0 {
		w.truncated = true
	}
	return len(p), nil
}

// trimIncompleteTrailingUTF8 removes a single incomplete multi-byte UTF-8 rune
// split at the end of b (at most utf8.UTFMax-1 bytes).
func trimIncompleteTrailingUTF8(b []byte) []byte {
	n := len(b)
	for back := 1; back <= n && back < utf8.UTFMax; back++ {
		if utf8.RuneStart(b[n-back]) {
			if !utf8.FullRune(b[n-back:]) {
				return b[:n-back]
			}
			return b
		}
	}
	return b
}

func (w *limitedWriter) snapshot() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	b := w.buf.Bytes()
	if w.truncated {
		// Avoid splitting a multi-byte UTF-8 rune at the truncation boundary.
		b = trimIncompleteTrailingUTF8(b)
	}
	if !utf8.Valid(b) {
		return strings.ToValidUTF8(string(b), "\uFFFD"), w.truncated
	}
	return string(b), w.truncated
}

// Run runs a single owner-confirmed command on this computer (machines.exec, #16741), home being the user's home
// directory for a cwd starting with ~ and machineID the id the hub knows this computer by:
//   - Stdin is nil (/dev/null)
//   - argv runs directly without a shell; command runs via /bin/sh -c
//   - Runs inside an isolated process group so timeout/cancel kills the whole process tree
//   - Combined stdout+stderr is bounded by max_output_bytes and marked truncated on overflow
func Run(ctx context.Context, raw json.RawMessage, home, machineID string) (wire.MachinesExecResult, error) {
	var p wire.MachinesExecParams
	if len(bytes.TrimSpace(raw)) == 0 {
		return wire.MachinesExecResult{}, &rpc.Error{Code: "invalid_params", Message: "params are required"}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return wire.MachinesExecResult{}, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	if err := extwire.ValidateMachinesExecParams(&p); err != nil {
		return wire.MachinesExecResult{}, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	timeoutMs := p.TimeoutMs
	if timeoutMs == 0 {
		timeoutMs = extwire.MachinesExecDefaultTimeoutMs
	}
	maxOut := p.MaxOutputBytes
	if maxOut == 0 {
		maxOut = extwire.MachinesExecDefaultOutputBytes
	}

	dir := strings.TrimSpace(p.Cwd)
	if dir != "" {
		if dir == "~" && home != "" {
			dir = home
		} else if strings.HasPrefix(dir, "~/") && home != "" {
			dir = filepath.Join(home, dir[2:])
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			return wire.MachinesExecResult{}, &rpc.Error{Code: "invalid_cwd", Message: "cwd does not exist or is not a directory"}
		}
	}

	id := p.MachineID
	if machineID != "" {
		id = wire.HubMachineID(machineID)
	}
	if ctx.Err() != nil {
		return wire.MachinesExecResult{
			MachineID: id,
			ExitCode:  -1,
			Cancelled: true,
		}, nil
	}

	execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	var cmd *exec.Cmd
	if len(p.Argv) > 0 {
		cmd = exec.CommandContext(execCtx, p.Argv[0], p.Argv[1:]...)
	} else {
		cmd = exec.CommandContext(execCtx, "/bin/sh", "-c", p.Command)
	}
	cmd.Stdin = nil
	if dir != "" {
		cmd.Dir = dir
	}
	setProcGroup(cmd)
	var canceledByCtx atomic.Bool
	cmd.Cancel = func() error {
		canceledByCtx.Store(true)
		if cmd.Process != nil {
			killProcGroup(cmd.Process.Pid)
		}
		return nil
	}
	cmd.WaitDelay = time.Second

	out := &limitedWriter{limit: maxOut}
	cmd.Stdout = out
	cmd.Stderr = out

	start := time.Now()
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return wire.MachinesExecResult{
				MachineID: id,
				ExitCode:  -1,
				Cancelled: true,
			}, nil
		}
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			return wire.MachinesExecResult{
				MachineID: id,
				ExitCode:  -1,
				TimedOut:  true,
			}, nil
		}
		return wire.MachinesExecResult{}, &rpc.Error{Code: "exec_failed", Message: err.Error()}
	}

	waitErr := cmd.Wait()
	var timedOut, cancelled bool
	if canceledByCtx.Load() {
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			timedOut = true
		} else {
			cancelled = true
		}
	}

	durationMs := time.Since(start).Milliseconds()
	exitCode := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			exitCode = ee.ExitCode()
		} else if errors.Is(waitErr, exec.ErrWaitDelay) && cmd.ProcessState != nil {
			exitCode = cmd.ProcessState.ExitCode()
		} else {
			exitCode = -1
		}
	}
	if timedOut || cancelled {
		if exitCode == 0 {
			exitCode = -1
		}
	}
	text, truncated := out.snapshot()
	return wire.MachinesExecResult{
		MachineID:  id,
		ExitCode:   exitCode,
		Output:     text,
		Truncated:  truncated,
		DurationMs: durationMs,
		TimedOut:   timedOut,
		Cancelled:  cancelled,
	}, nil
}
