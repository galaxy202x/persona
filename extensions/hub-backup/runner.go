//persona:layer library
package main

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const triggerTimeout = 5 * time.Second

// TriggerOutcome is the typed result of attempting an on-demand systemd backup start.
type TriggerOutcome string

const (
	TriggerStarted       TriggerOutcome = "started"
	TriggerDisabled      TriggerOutcome = "disabled"
	TriggerUnsupportedOS TriggerOutcome = "unsupported_os"
	TriggerBinaryMissing TriggerOutcome = "binary_missing"
	TriggerFailed        TriggerOutcome = "failed"
)

// TriggerResult captures the outcome and sanitized message of a manual backup trigger.
type TriggerResult struct {
	Outcome TriggerOutcome
	Detail  string
}

// TriggerRunner starts a validated systemd user backup service on demand.
type TriggerRunner interface {
	Start(ctx context.Context, unit SystemdUnit) TriggerResult
}

type systemdRunner struct {
	goos     string
	lookPath func(string) (string, error)
	runCmd   func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func newSystemdRunner() TriggerRunner {
	return &systemdRunner{
		goos:     runtime.GOOS,
		lookPath: exec.LookPath,
		runCmd: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).CombinedOutput()
		},
	}
}

func (r *systemdRunner) Start(ctx context.Context, unit SystemdUnit) TriggerResult {
	if !unit.Enabled() {
		return TriggerResult{Outcome: TriggerDisabled}
	}
	if r.goos != "linux" {
		return TriggerResult{
			Outcome: TriggerUnsupportedOS,
			Detail:  r.goos,
		}
	}
	systemctl, err := r.lookPath("systemctl")
	if err != nil {
		return TriggerResult{
			Outcome: TriggerBinaryMissing,
			Detail:  "systemctl not found on PATH",
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, triggerTimeout)
	defer cancel()
	out, err := r.runCmd(runCtx, systemctl, "--user", "start", "--no-block", unit.String())
	if err != nil {
		detail := strings.TrimSpace(RedactSensitive(string(out)))
		if detail == "" {
			detail = RedactSensitive(err.Error())
		}
		return TriggerResult{
			Outcome: TriggerFailed,
			Detail:  detail,
		}
	}
	return TriggerResult{Outcome: TriggerStarted}
}
