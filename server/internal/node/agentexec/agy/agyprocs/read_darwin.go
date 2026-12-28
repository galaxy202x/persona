//go:build darwin

package agyprocs

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// read is every process, by ps. In UTC, so that a computer that went to another time zone is read right. A Mac does not
// tell which command belongs to which conversation.
func read() (all []process, commands bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ps := exec.CommandContext(ctx, "/bin/ps", "-axwwo", "pid=,lstart=,comm=")
	ps.Env = []string{"LC_ALL=C", "TZ=UTC"}
	out, err := ps.Output()
	if err != nil {
		return nil, false, err
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		p, err := parseLine(line)
		if err != nil {
			return nil, false, err
		}
		all = append(all, p)
	}
	return all, false, nil
}

// holdsPresence: which files a process has open takes lsof here, which is slow, so an agy says nothing of itself.
func holdsPresence(int) bool { return false }

// parseLine reads "  412 Sat Dec 12 04:10:01 2026     /usr/local/bin/agy".
func parseLine(line string) (process, error) {
	id, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
	pid, err := strconv.Atoi(id)
	if err != nil {
		return process{}, err
	}
	rest = strings.TrimSpace(rest)
	at, err := time.Parse(time.ANSIC, rest[:min(len(rest), len(time.ANSIC))])
	if err != nil {
		return process{}, err
	}
	return process{pid: pid, at: at.UnixMilli(), names: []string{strings.TrimSpace(rest[len(time.ANSIC):])}}, nil
}
