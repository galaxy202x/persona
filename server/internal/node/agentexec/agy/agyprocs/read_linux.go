//go:build linux

package agyprocs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/nwverse/persona/server/internal/procinfo"
)

const conversationEnv = "ANTIGRAVITY_CONVERSATION_ID="

// read is every process with a command line, and that Linux tells which command belongs to which conversation.
func read() (all []process, commands bool, err error) {
	if first, err := os.ReadFile("/proc/1/cmdline"); err != nil || len(first) == 0 {
		return nil, false, errors.New("the processes of other users are hidden from this one")
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, false, err
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		p, runs, err := readProcess(pid)
		if err != nil {
			return nil, false, err
		}
		if runs {
			all = append(all, p)
		}
	}
	return all, true, nil
}

// readProcess reads pid. runs is false when it ended meanwhile, or has no command line (a kernel thread, a zombie).
func readProcess(pid int) (p process, runs bool, err error) {
	dir := "/proc/" + strconv.Itoa(pid)
	command, err := os.ReadFile(dir + "/cmdline")
	if gone(err) || len(command) == 0 {
		return p, false, nil
	}
	fields, err := procinfo.Stat(pid)
	if gone(err) {
		return p, false, nil
	}
	if err != nil || len(fields) < 20 {
		return p, false, errors.New("a process cannot be read")
	}
	parent, _ := strconv.Atoi(fields[1])
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return p, false, err
	}
	p = process{pid: pid, parent: parent, at: ticks * (1000 / procinfo.UserHZ), names: strings.SplitN(string(command), "\x00", 3)}
	if len(p.names) > 2 {
		p.names = p.names[:2]
	}
	if exe, err := os.Readlink(dir + "/exe"); err == nil {
		p.names = append(p.names, exe)
	}
	env, _ := os.ReadFile(dir + "/environ")
	p.known = len(env) == 0
	for _, e := range strings.Split(string(env), "\x00") {
		if id, ok := strings.CutPrefix(e, conversationEnv); ok && id != "" {
			p.conversation, p.known = strings.ToLower(id), true
		}
	}
	return p, true, nil
}

// holdsPresence reads whether pid has a conversation's presence lock open: agy closes it when it lets go of the lock.
// One whose files cannot be read (another user's) says nothing.
func holdsPresence(pid int) bool {
	dir := "/proc/" + strconv.Itoa(pid) + "/fd/"
	files, _ := os.ReadDir(dir)
	return slices.ContainsFunc(files, func(f os.DirEntry) bool {
		path, err := os.Readlink(dir + f.Name())
		return err == nil && isPresenceLock(path)
	})
}

// isPresenceLock tells the file that an agy in a terminal locks for each conversation it opens, presence/<id>.lock.
func isPresenceLock(path string) bool {
	id, ok := strings.CutSuffix(filepath.Base(path), ".lock")
	return ok && filepath.Base(filepath.Dir(path)) == "presence" && uuid.Validate(id) == nil
}

func gone(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ESRCH) }
