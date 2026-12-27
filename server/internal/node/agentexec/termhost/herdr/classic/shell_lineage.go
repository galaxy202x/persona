package classic

import (
	"context"
	"os"
	"slices"
)

// MatchesShellLineage checks a shell-only process report against the kernel
// peer of the herdr RPC. HiShell can omit the foreground group even with
// a program running. Never replace contrary foreground evidence with a shell.
func (h *Host) MatchesShellLineage(ctx context.Context, pane string, line, node []int, program string, execPath func(int) (string, error)) bool {
	if h.deps.translatePID == nil || execPath == nil {
		return false
	}
	route, err := h.Target(ctx, pane)
	if err != nil {
		return false
	}
	c := route.Client()
	shell, fg, err := c.PaneShellProcesses(ctx, route.PaneID())
	if err != nil || shell <= 1 || len(fg) != 0 {
		return false
	}
	shell, ok := h.deps.translatePID(c, shell)
	if !ok {
		return false
	}
	// Compare against the node's installation, never a basename or the
	// calling shell's PATH. Follow symlinks used by package managers.
	installed, err := os.Stat(program)
	if err != nil {
		return false
	}
	return programUnderShell(line, shell, c.PeerPID(), node, func(pid int) bool {
		path, err := execPath(pid)
		if err != nil {
			return false
		}
		return sameProgramFile(installed, path)
	})
}

func sameProgramFile(installed os.FileInfo, path string) bool {
	exe, err := os.Stat(path)
	return err == nil && os.SameFile(installed, exe)
}

func programUnderShell(line []int, shell, server int, node []int, isProgram func(int) bool) bool {
	i := slices.Index(line, shell)
	if shell <= 1 || server <= 1 || i < 1 || i+1 >= len(line) || line[i+1] != server || slices.Contains(node, shell) {
		return false
	}
	// A kernel ancestry walk excludes init and cannot visit a PID twice.
	// Reject the whole observation if the process tree changed under us.
	seen := make(map[int]bool, len(line))
	for _, pid := range line {
		if pid <= 1 || seen[pid] {
			return false
		}
		seen[pid] = true
	}
	return slices.ContainsFunc(line[1:i+1], isProgram)
}
