package node

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// RunCodexHook is invoked by an async hook. Its deadline covers stdin and the socket, and it produces no output.
func RunCodexHook(ctx context.Context, args []string, stdin io.Reader, getenv func(string) string) {
	if len(args) == 2 && args[0] == nodeclient.HomeFlag {
		_ = os.Setenv("PERSONA_HOME", args[1])
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	at, pid := time.Now(), os.Getppid()
	read := make(chan codexhooks.Report, 1)
	go func() {
		defer close(read)
		var report codexhooks.Report
		if json.NewDecoder(io.LimitReader(stdin, 1<<20)).Decode(&report) == nil {
			read <- report
		}
	}()
	var report codexhooks.Report
	select {
	case report = <-read:
	case <-ctx.Done():
		return
	}
	if !rolloutUUID(report.SessionID) {
		return
	}
	report.Home, report.Terminal = getenv("CODEX_HOME"), getenv("TERM_SESSION_ID")
	report.OrcaHandle = getenv(orcaTerminalHandleEnv)
	report.ParentPID, report.At = pid, at
	report.ShellParentPID = codexhooks.ShellParentPID(pid)
	pane := nodeclient.HookPane(getenv)
	if pane == "" {
		if id := getenv("ORCA_PANE_ID"); id != "" {
			pane = host.PaneRef{Kind: host.Orca, ID: id}.String()
		} else {
			pane = tmuxPaneOf(getenv(tmuxPaneEnv), tmuxSocket(getenv(tmuxEnv)))
		}
	}
	if body, err := json.Marshal(report); err == nil {
		_, _ = nodeclient.Dial(ctx, nodeclient.Request{Kind: nodeclient.CodexHookKind, Input: body, Pane: pane, ReportOnly: true})
	}
}
