//go:build linux

package agyprocs

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// A command that Antigravity left running is found by its environment, once, with what it started itself; another user's
// or one that says nothing of itself is listed as such.
func TestWriteFindsACommand(t *testing.T) {
	id := uuid.NewString() // its own: the same test may run twice on one computer
	command := start(t, conversationEnv+strings.ToUpper(id), "sh", "-c", "sleep 60; true")
	bare := start(t, "", "env", "-i", "sleep", "60")
	eventually(t, "they are not found", func() bool {
		own, runs, err := readProcess(command.Process.Pid) // its command line is there once it runs its program
		other, otherRuns, otherErr := readProcess(bare.Process.Pid)
		all, _, allErr := read()
		started := slices.ContainsFunc(all, func(p process) bool { return p.parent == command.Process.Pid && p.conversation == id })
		l := written(t, "agy")
		return err == nil && runs && otherErr == nil && otherRuns && allErr == nil && started &&
			slices.Equal(l.Commands[id], []int64{own.at}) && slices.Contains(l.Commands[""], other.at)
	})
}
