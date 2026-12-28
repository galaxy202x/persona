// Package agyprocs reads which processes of Antigravity run on this computer: when the longest running agy started, and
// when the commands started that agy left running, by conversation. Antigravity's companion asks for it when a
// conversation may have died at work (integrations/antigravity/src/dead-conversations.ts), and decides by itself what
// that means.
//
//persona:layer library
package agyprocs

import (
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
)

// look is what runs. Times are milliseconds: on Linux since the host started, a moment the companion knows by the
// earliest clock it was read with, so that a clock set forward makes nothing look newer; on a Mac Unix time.
type look struct {
	OldestAgy *started `json:"oldest_agy"` // null: none runs
	// OldestUnplaced leaves out every agy that holds the presence lock of a conversation: those say what they are at.
	OldestUnplaced *started           `json:"oldest_unplaced"`
	Commands       map[string][]int64 `json:"commands"` // null: that cannot be told here; "": of whatever does not say whose it is
}

type started struct {
	PID int   `json:"pid"`
	At  int64 `json:"at"`
}

// process is one that may be agy, by its names, or a command of a conversation.
type process struct {
	pid, parent int
	at          int64
	names       []string // its program and the first words of its command: a script runs under its interpreter
	// conversation is the one that its environment names. known: it names one, or cannot be read (conversation "").
	conversation string
	known        bool
	placed       bool // it holds the presence lock of a conversation, as an agy in a terminal does
}

// Write writes what runs as JSON. program is what Persona starts Antigravity with. An error means that it cannot be told.
func Write(out io.Writer, program string) error {
	all, commands, err := read()
	if err != nil {
		return err
	}
	for i := range all {
		all[i].placed = isAgy(all[i].names, program) && holdsPresence(all[i].pid)
	}
	return json.NewEncoder(out).Encode(lookOf(all, commands, program))
}

func lookOf(all []process, commands bool, program string) look {
	var l look
	byPID := map[int]process{}
	for _, p := range all {
		if p.known {
			byPID[p.pid] = p
		}
		// Also one that runs as agy.real under a wrapper: one too many only delays a verdict.
		if !isAgy(p.names, program) {
			continue
		}
		if l.OldestAgy == nil || p.at < l.OldestAgy.At {
			l.OldestAgy = &started{PID: p.pid, At: p.at}
		}
		if !p.placed && (l.OldestUnplaced == nil || p.at < l.OldestUnplaced.At) {
			l.OldestUnplaced = &started{PID: p.pid, At: p.at}
		}
	}
	if !commands {
		return l
	}
	l.Commands = map[string][]int64{}
	for _, p := range all {
		// What a command starts itself has the same conversation in its environment, and is no other command.
		if parent, ok := byPID[p.parent]; p.known && (p.conversation == "" || !ok || parent.conversation != p.conversation) {
			l.Commands[p.conversation] = append(l.Commands[p.conversation], p.at)
		}
	}
	return l
}

func isAgy(names []string, program string) bool {
	for _, name := range names {
		if base := filepath.Base(name); name != "" && (strings.HasPrefix(strings.ToLower(base), "agy") || base == filepath.Base(program)) {
			return true
		}
	}
	return false
}
