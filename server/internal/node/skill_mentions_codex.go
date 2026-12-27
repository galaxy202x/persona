package node

import (
	"context"
	"io"
	"os"
	"os/exec"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/osproc"
)

// codexSkillList is the codex app-server skills/list reply shape; the pure
// projection lives in node/localext (W8-1b #33387).
type codexSkillList = localext.CodexSkillList

func (n *Node) codexSkillCatalog(ctx context.Context, in skillCatalogRequest) ([]assistantskills.Entry, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var out codexSkillList
	n.mu.Lock()
	p := n.processes.Session(in.SessionID)
	n.mu.Unlock()
	cwd := n.realDir(in.Cwd)
	params := map[string]any{"cwds": []string{cwd}, "forceReload": true}
	if p != nil && p.alive() && p.cx != nil && p.launcher == in.Launcher && p.cwd == in.Cwd {
		if err := p.cx.call(ctx, "skills/list", params, &out); err != nil {
			return nil, false, err
		}
	} else if err := n.probeCodexSkills(ctx, in.Launcher, cwd, params, &out); err != nil {
		return nil, false, err
	}
	return n.codexSkillEntries(cwd, out)
}

func (n *Node) codexSkillEntries(cwd string, out codexSkillList) ([]assistantskills.Entry, bool, error) {
	return localext.CodexSkillEntries(cwd, n.home, out)
}

// probeCodexSkills initializes the selected launcher's app-server without opening a thread or running a model.
// This preserves wrapper CODEX_HOME/config/profile flags instead of guessing roots from the node's HOME.
func (n *Node) probeCodexSkills(ctx context.Context, launcher, cwd string, params map[string]any, out *codexSkillList) error {
	shell, err := interactiveShell()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, shell, shellFlag(shell), codexShell(n.launcherCommand(launcher)), "persona")
	if runtime.GOOS == "windows" {
		cmd = shellCLICommand(ctx, shell, n.launcherCommand(launcher)+" app-server", nil)
	}
	cmd.Dir, cmd.Env = cwd, os.Environ()
	cmd.SysProcAttr = osproc.SessionGroupAttr()
	cmd.Cancel = func() error { return osproc.StopGroup(cmd.Process.Pid, true) }
	cmd.WaitDelay = time.Second
	cmd.Stderr = io.Discard // a shell environment can contain private configuration; never publish its diagnostics
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() {
		stdin.Close()
		_ = osproc.StopGroup(cmd.Process.Pid, true)
		_ = cmd.Wait()
	}()
	return localext.QueryCodexSkills(stdin, stdout, cwd, params, out)
}
