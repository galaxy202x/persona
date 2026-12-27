package classic

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// restingHost is a host of f's herdr whose shell pids are this machine's, with procs as its process table.
func restingHost(f *fakeHerdr, procs hostproc.Lister) *Host {
	return NewHost(&herdr.Client{Socket: f.sock}, nil, WithProcLister(procs),
		WithTranslatePID(func(_ *herdr.Client, pid int) (int, bool) { return pid, true }))
}

func TestHerdrPaneShellAtRest(t *testing.T) {
	const shell = 4100
	for _, tc := range []struct {
		name  string
		info  map[string]any
		procs map[int]hostproc.Proc
		want  bool
	}{
		{"shell alone, no shell pid", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}}}, nil, true},
		{"argv only (herdr 0.9.5+)", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "", "argv": []any{"bash"}}}}, nil, true},
		{"nothing in front", map[string]any{"foreground_processes": []any{}}, nil, false},
		{"editor in front", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}, map[string]any{"pid": 2, "name": "vim", "argv0": "vim"}}}, nil, false},
		{"shell running a command", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "bash", "argv0": "bash", "argv": []any{"bash", "-c", "make watch"}}}}, nil, false},
		{"shell running a script", map[string]any{"foreground_processes": []any{
			map[string]any{"pid": 1, "name": "bash", "argv0": "bash", "argv": []any{"bash", "build.sh"}}}}, nil, false},
		{"background job behind the shell", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]hostproc.Proc{shell: hostproc.NewProc(1, "", "zsh"), shell + 1: hostproc.NewProc(shell, "", "sleep")}, false},
		{"stopped job behind the shell", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]hostproc.Proc{shell: hostproc.NewProc(1, "", "zsh"), shell + 2: hostproc.NewProc(shell, "", "vim")}, false},
		{"only a prompt helper behind the shell", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]hostproc.Proc{shell: hostproc.NewProc(1, "", "zsh"), shell + 3: hostproc.NewProc(shell, "", "gitstatusd-linu")}, true},
		{"grandchild of another process", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]hostproc.Proc{shell: hostproc.NewProc(1, "", "zsh"), 9000: hostproc.NewProc(1, "", "node")}, true},
		{"shell pid not on this machine", map[string]any{"shell_pid": shell, "foreground_processes": []any{
			map[string]any{"pid": shell, "name": "zsh", "argv0": "-zsh"}}},
			map[int]hostproc.Proc{1: hostproc.NewProc(0, "", "init")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHerdr(t)
			f.reply("pane.process_info", map[string]any{"process_info": tc.info})
			h := restingHost(f, func(context.Context) (map[int]hostproc.Proc, error) {
				if tc.procs == nil {
					t.Error("read the process table without a shell pid")
				}
				return tc.procs, nil
			})
			got, err := h.PaneShellAtRest(t.Context(), host.ParsePane("w1:p1"))
			if err != nil || got != tc.want {
				t.Fatalf("PaneShellAtRest = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// A process table that cannot be read is an error, never "at rest".
func TestHerdrPaneShellAtRestProcessTableError(t *testing.T) {
	f := newFakeHerdr(t)
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"shell_pid": 4100, "foreground_processes": []any{
		map[string]any{"pid": 4100, "name": "zsh", "argv0": "-zsh"}}}})
	h := restingHost(f, func(context.Context) (map[int]hostproc.Proc, error) {
		return nil, errors.New("no process table")
	})
	if got, err := h.PaneShellAtRest(t.Context(), host.ParsePane("w1:p1")); err == nil || got {
		t.Fatalf("PaneShellAtRest = %v, %v; want an error", got, err)
	}
}
