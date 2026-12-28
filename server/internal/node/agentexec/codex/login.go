package codex

import (
	"context"
	"errors"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// LoginStatusTimeout bounds the `codex login status` probe.
const LoginStatusTimeout = 15 * time.Second

// LoginStatusDetail runs `codex login status` through the node's login-shell
// runner: exit 0 is a login (ChatGPT or API key), another exit says none; no
// codex there (exit 3) is missing, which the launcher check distinguishes
// from "not logged in". The runner keeps the node's shell profile and command
// construction; this package owns the Codex-specific interpretation.
func LoginStatusDetail(ctx context.Context, st proto.OwnServiceState, goos string, run func(context.Context, string) error) (out proto.OwnServiceState, missing bool) {
	cctx, cancel := context.WithTimeout(ctx, LoginStatusTimeout)
	defer cancel()
	script := "command -v codex >/dev/null 2>&1 || exit 3; codex login status </dev/null"
	if goos == "windows" {
		script = "if (-not (Get-Command codex -ErrorAction SilentlyContinue)) { exit 3 }; & 'codex' login status"
	}
	err := run(cctx, script)
	if cctx.Err() != nil {
		return st, false // timed out: not known
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
		st.Known, st.Own, st.Via = true, true, "login"
	case errors.As(err, &ee):
		st.Known = true // not signed in, or no codex
		missing = ee.ExitCode() == 3
	}
	return st, missing
}
