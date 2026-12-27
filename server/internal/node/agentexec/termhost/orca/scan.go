package orca

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// Scan lists this user's supported agent processes in front in Orca's terminals, by pane key: not stopped, in their
// terminal's foreground process group (a suspended or background agent is not what the terminal shows), not inside a
// nested herdr / herdr-core. Claude first, lowest pid first within an agent (a wrapper before the program it starts).
// Linux reads /proc; macOS asks ps twice: the command lines of all, then the environments of the agents only. Windows
// reads the process table through the node adapter (ScanOS), which has its own idea of in front.
func Scan() (map[string][]Proc, error) {
	switch runtime.GOOS {
	case "linux":
		return scanLinux()
	case "windows":
		return nil, errScanUnsupported
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "ps", "-ww", "-o", "pid=,stat=,etime=,args=", "-U", strconv.Itoa(os.Getuid())).Output()
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	cands := ParsePSArgs(string(b), time.Now())
	if len(cands) == 0 {
		return map[string][]Proc{}, nil
	}
	// Every process (not only the user's: /usr/bin/login sits between Orca's terminal host and the shell), for the
	// owner of each candidate's pty (ptyOwner).
	t, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,ppid=,tty=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps -A: %w", err)
	}
	tree := parsePSTree(string(t))
	owners := map[int]int{}
	pids := make([]string, 0, 2*len(cands))
	for pid := range cands {
		p := cands[pid]
		p.birth = procinfo.StartMark(pid)
		cands[pid] = p
		pids = append(pids, strconv.Itoa(pid))
		if q := ptyOwner(tree, pid); q > 0 {
			owners[pid] = q
			pids = append(pids, strconv.Itoa(q))
		}
	}
	slices.Sort(pids)
	pids = slices.Compact(pids)
	b, err = exec.CommandContext(ctx, "ps", "-E", "-ww", "-o", "pid=,command=", "-p", strings.Join(pids, ",")).Output()
	if err != nil && len(b) == 0 { // ps exits 1 when one of the pids is gone; the others are still listed
		return nil, fmt.Errorf("ps -E: %w", err)
	}
	return ParsePSEnv(string(b), cands, owners), nil
}

// errScanUnsupported is returned on a platform whose scan lives in the node adapter (Windows).
var errScanUnsupported = fmt.Errorf("orca scan: platform scanner is not in the execution package")

// psNode is a process in `ps -A -o pid=,ppid=,tty=`: its parent and its controlling terminal ("??" for none).
type psNode struct {
	ppid int
	tty  string
}

// parsePSTree parses `ps -A -o pid=,ppid=,tty=`.
func parsePSTree(s string) map[int]psNode {
	out := map[int]psNode{}
	for line := range strings.SplitSeq(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil {
			out[pid] = psNode{ppid: ppid, tty: f[2]}
		}
	}
	return out
}

// ptyOwner is the process that owns pid's pty: the first ancestor on another terminal (or none). For an agent in an
// Orca pane that is Orca's terminal host; for one inside tmux, zellij, screen, script or any other pty a program in
// the pane made, it is that program, which inherited the pane's ORCA_PANE_KEY (#5463). 0 when the chain is broken.
func ptyOwner(tree map[int]psNode, pid int) int {
	tty := tree[pid].tty
	if tty == "" || tty == "??" {
		return 0
	}
	for cur, i := pid, 0; i < 64; i++ {
		p := tree[cur].ppid
		node, ok := tree[p]
		if !ok || p == cur {
			return 0
		}
		if node.tty != tty {
			return p
		}
		cur = p
	}
	return 0
}

// ParsePSArgs reads `ps -o pid=,stat=,etime=,args=`: the supported agent processes in front (stat holds "+", the
// foreground process group, and does not start with T, stopped), with their start times.
func ParsePSArgs(s string, now time.Time) map[int]Proc {
	out := map[int]Proc{}
	for line := range strings.SplitSeq(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		stat := f[1]
		if !strings.Contains(stat, "+") || strings.HasPrefix(stat, "T") {
			continue
		}
		agent := agentOfCmdWithAgy(f[3:])
		if agent == "" {
			continue
		}
		p := Proc{pid: pid, agent: agent}
		if d, ok := ParseEtime(f[2]); ok {
			p.start = now.Add(-d).Truncate(time.Second)
		}
		out[pid] = p
	}
	return out
}

func parseUnsignedInt64(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// ParseEtime reads ps's elapsed time, [[dd-]hh:]mm:ss.
func ParseEtime(s string) (time.Duration, bool) {
	var days int64
	hasDays := false
	if d, rest, ok := strings.Cut(s, "-"); ok {
		n, ok := parseUnsignedInt64(d)
		if !ok {
			return 0, false
		}
		days, s, hasDays = n, rest, true
	}
	parts := strings.Split(s, ":")
	if hasDays {
		if len(parts) != 3 {
			return 0, false
		}
	} else if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	var hours, mins, secs int64
	var ok bool
	if len(parts) == 3 {
		if hours, ok = parseUnsignedInt64(parts[0]); !ok || (hasDays && hours >= 24) {
			return 0, false
		}
		if mins, ok = parseUnsignedInt64(parts[1]); !ok || mins >= 60 {
			return 0, false
		}
		if secs, ok = parseUnsignedInt64(parts[2]); !ok || secs >= 60 {
			return 0, false
		}
	} else {
		if mins, ok = parseUnsignedInt64(parts[0]); !ok || mins >= 60 {
			return 0, false
		}
		if secs, ok = parseUnsignedInt64(parts[1]); !ok || secs >= 60 {
			return 0, false
		}
	}
	const maxSec = math.MaxInt64 / int64(time.Second)
	if days > maxSec/86400 {
		return 0, false
	}
	total := days * 86400
	if hours > (maxSec-total)/3600 {
		return 0, false
	}
	total += hours * 3600
	rem := mins*60 + secs
	if rem > maxSec-total {
		return 0, false
	}
	return time.Duration(total+rem) * time.Second, true
}

// ParsePSEnv reads `ps -E -o pid=,command=` of the candidates and their pty owners (the command line followed by the
// environment): each candidate's Orca pane. owners (candidate → ptyOwner; nil: not checked) drops a candidate
// whose pty is not the pane's own: its owner carries the same pane key (a nested pty), its owner's environment cannot
// be read (ps -E shows none for Apple's own binaries, /usr/bin/script and screen among them: unknown is not "no
// key"), or it has no known owner.
func ParsePSEnv(s string, cands map[int]Proc, owners map[int]int) map[string][]Proc {
	panes, readable := map[int]string{}, map[int]bool{}
	for line := range strings.SplitSeq(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if pid, err := strconv.Atoi(f[0]); err == nil {
			panes[pid] = PaneOf(line)
			readable[pid] = strings.Contains(line, " HOME=") // every login environment has it
		}
	}
	out := map[string][]Proc{}
	for pid, p := range cands {
		pane := panes[pid]
		if pane == "" {
			continue
		}
		if owners != nil {
			if q := owners[pid]; q == 0 || !readable[q] || panes[q] == pane {
				continue
			}
		}
		out[pane] = append(out[pane], p)
	}
	sortProcs(out)
	return out
}

// scanLinux is Scan from /proc: a process is in front when its process group is its terminal's foreground group
// (stat's pgrp = tpgid).
func scanLinux() (map[string][]Proc, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	out := map[string][]Proc{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := "/proc/" + e.Name()
		cmd, err := os.ReadFile(dir + "/cmdline")
		if err != nil {
			continue
		}
		agent := agentOfCmdWithAgy(strings.Split(strings.TrimRight(string(cmd), "\x00"), "\x00"))
		if agent == "" {
			continue
		}
		stat, err := os.ReadFile(dir + "/stat")
		if err != nil || !procInFront(string(stat)) {
			continue
		}
		env, _ := os.ReadFile(dir + "/environ")
		if pane := PaneOf(string(env)); pane != "" {
			// A nested pty (tmux, zellij, script…) a program in the pane made: its owner carries the pane key too.
			q := ptyOwnerLinux(pid)
			if q == 0 {
				continue
			}
			// Unreadable (a setuid / setgid owner such as screen is not dumpable) is not "no key": not taken.
			if qenv, err := os.ReadFile("/proc/" + strconv.Itoa(q) + "/environ"); err != nil || len(qenv) == 0 ||
				PaneOf(string(qenv)) == pane {
				continue
			}
			p := Proc{pid: pid, agent: agent}
			p.cwd, _ = os.Readlink(dir + "/cwd")
			if st, err := os.Stat(dir); err == nil {
				p.start = st.ModTime()
			}
			out[pane] = append(out[pane], p)
		}
	}
	sortProcs(out)
	return out, nil
}

// statPPIDTTY reads /proc/<pid>/stat's ppid and tty_nr.
func statPPIDTTY(pid int) (ppid int, tty string, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, "", false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, "", false
	}
	f := strings.Fields(s[i+1:]) // state ppid pgrp session tty_nr …
	if len(f) < 5 {
		return 0, "", false
	}
	ppid, err = strconv.Atoi(f[1])
	return ppid, f[4], err == nil
}

// ptyOwnerLinux is ptyOwner from /proc: the first ancestor of pid on another terminal, 0 when the chain is broken.
func ptyOwnerLinux(pid int) int {
	_, tty, ok := statPPIDTTY(pid)
	if !ok || tty == "0" {
		return 0
	}
	for cur, i := pid, 0; i < 64; i++ {
		p, _, ok := statPPIDTTY(cur)
		if !ok || p <= 0 || p == cur {
			return 0
		}
		_, t, ok := statPPIDTTY(p)
		if !ok {
			return 0
		}
		if t != tty {
			return p
		}
		cur = p
	}
	return 0
}

// procInFront reads /proc/<pid>/stat: not stopped, and its process group is the terminal's foreground group.
func procInFront(stat string) bool { return termhost.OrcaProcInFront(stat) }
