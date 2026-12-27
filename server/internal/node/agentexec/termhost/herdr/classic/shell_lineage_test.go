package classic

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/herdr"
)

func TestHarmonyCodexUnderShell(t *testing.T) {
	// tool -> command shell -> Codex -> pane shell -> herdr
	for _, tc := range []struct {
		name string
		line []int
		want bool
	}{
		{"pane", []int{50, 40, 30, 20, 10}, true},
		{"outside", []int{50, 40, 30, 10}, false},
		{"plain shell", []int{50, 40, 20, 10}, false},
		{"another server", []int{50, 40, 30, 20, 11}, false},
		{"unreadable parent", []int{50, 40, 30, 20}, false},
		{"Codex above shell", []int{50, 20, 10, 30}, false},
		{"no kernel peer", nil, false},
		{"cycle through server", []int{50, 10, 30, 20, 10}, false},
		{"repeated program", []int{50, 30, 30, 20, 10}, false},
		{"missing parent", []int{50, 30, 0, 20, 10}, false},
	} {
		isCodex := func(pid int) bool { return pid == 30 }
		if got := programUnderShell(tc.line, 20, 10, []int{99}, isCodex); got != tc.want {
			t.Errorf("%s = %t", tc.name, got)
		}
		if programUnderShell(tc.line, 20, 10, []int{99, 20}, isCodex) {
			t.Errorf("%s accepted node ancestor", tc.name)
		}
	}
}

func TestHarmonyCodexExecutableIdentity(t *testing.T) {
	install := filepath.Join(t.TempDir(), "codex")
	impostor := filepath.Join(t.TempDir(), "codex")
	for _, path := range []string{install, impostor} {
		if err := os.WriteFile(path, []byte("fixture"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(install)
	if err != nil {
		t.Fatal(err)
	}
	if !sameProgramFile(info, install) || sameProgramFile(info, impostor) || sameProgramFile(info, "") {
		t.Fatal("require the installed executable even with identical names")
	}
}

// Model a process tree by following parent edges from the caller, rather
// than searching for the first occurrence of the shell in the input.
func TestProgramUnderShellProperty(t *testing.T) {
	rapid.Check(t, func(r *rapid.T) {
		pid := rapid.IntRange(-1, 16)
		line := rapid.SliceOfN(pid, 0, 16).Draw(r, "line")
		shell, server := pid.Draw(r, "shell"), pid.Draw(r, "server")
		program := pid.Draw(r, "program")
		node := rapid.SliceOfN(pid, 0, 4).Draw(r, "node")
		// Also generate well-formed trees so positives and near misses are common.
		if rapid.Bool().Draw(r, "tree") {
			line = rapid.SliceOfNDistinct(rapid.IntRange(2, 32), 3, 16, rapid.ID[int]).Draw(r, "tree path")
			i := rapid.IntRange(1, len(line)-2).Draw(r, "shell index")
			shell, server = line[i], line[i+1]
			program = line[rapid.IntRange(1, i).Draw(r, "program index")]
			switch rapid.IntRange(0, 5).Draw(r, "mutation") {
			case 1:
				line = line[:i+1]
			case 2:
				line = append(line, line[0])
			case 3:
				server = 33
			case 4:
				node = append(node, shell)
			case 5:
				program = line[0]
			}
		}
		valid, seenProgram, matched := true, false, false
		seen := make(map[int]bool)
		for i, p := range line {
			if p <= 1 || seen[p] {
				valid = false
			}
			seen[p] = true
			if i > 0 && line[i-1] == shell && p == server && seenProgram {
				matched = true
			}
			if i > 0 && p == program {
				seenProgram = true
			}
		}
		want := valid && matched && !slices.Contains(node, shell)
		got := programUnderShell(line, shell, server, node, func(p int) bool { return p == program })
		if got != want {
			r.Fatalf("line=%v shell=%d server=%d program=%d node=%v: got %t, want %t", line, shell, server, program, node, got, want)
		}
	})
}

func TestMatchesShellLineageProperty(t *testing.T) {
	f := newFakeHerdr(t)
	installed := filepath.Join(t.TempDir(), "codex")
	impostor := filepath.Join(t.TempDir(), "codex")
	for _, path := range []string{installed, impostor} {
		if err := os.WriteFile(path, nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	rapid.Check(t, func(r *rapid.T) {
		server := os.Getpid()
		shell := server + 1
		program := server + 2
		line := []int{server + 3, program, shell, server}
		rpc := rapid.SampledFrom([]string{"ok", "foreground", "failure", "missing shell"}).Draw(r, "report")
		translate := rapid.SampledFrom([]string{"ok", "failed", "wrong"}).Draw(r, "translation")
		exe := rapid.SampledFrom([]string{"installed", "impostor", "unreadable"}).Draw(r, "executable")
		// Exercise each check in isolation as well as in combination.
		switch rapid.IntRange(0, 4).Draw(r, "vary") {
		case 0:
			rpc, translate, exe = "ok", "ok", "installed"
		case 1:
			translate, exe = "ok", "installed"
		case 2:
			rpc, exe = "ok", "installed"
		case 3:
			rpc, translate = "ok", "ok"
		}
		info := map[string]any{"shell_pid": 42}
		switch rpc {
		case "foreground":
			info["foreground_processes"] = []herdr.Process{{PID: program}}
		case "missing shell":
			delete(info, "shell_pid")
		}
		if rpc == "failure" {
			f.reply("pane.process_info", herdrFail{"unavailable", "no report"})
		} else {
			f.reply("pane.process_info", map[string]any{"process_info": info})
		}
		translated := false
		h := NewHost(&herdr.Client{Socket: f.sock}, nil, WithTranslatePID(func(_ *herdr.Client, pid int) (int, bool) {
			translated = true
			if pid != 42 {
				r.Fatalf("translated invalid shell %d", pid)
			}
			if translate == "wrong" {
				return shell + 10, true
			}
			return shell, translate == "ok"
		}))
		got := h.MatchesShellLineage(t.Context(), "w1:p1", line, nil, installed, func(pid int) (string, error) {
			if pid != program || exe == "unreadable" {
				return "", os.ErrPermission
			}
			if exe == "impostor" {
				return impostor, nil
			}
			return installed, nil
		})
		// Only the Linux client records the Unix socket's SO_PEERCRED PID.
		want := runtime.GOOS == "linux" && server > 1 && rpc == "ok" && translate == "ok" && exe == "installed"
		if translated != (rpc == "ok") || got != want {
			r.Fatalf("report=%s translation=%s executable=%s: translated=%t got=%t want=%t", rpc, translate, exe, translated, got, want)
		}
	})
}
