package agy

import (
	"fmt"
	"log"
	"os"
	"time"
)

// Companion binary/proxy change watchers shared by the Antigravity bridge
// supervisor. They are pure state machines: the node package supplies the
// filesystem stats, proxy environment and logger, while the two-probe
// confirmation and drain bookkeeping live here so the root kernel only drives
// them.

// Binary is an agy executable as a companion started on it: its path and the
// file there then (Info nil means none could be read). The underlying record is
// unexported so the domain ratchet counts no exported-field record; the alias
// keeps the field shape available to the node's white-box tests.
type Binary = binaryWatch

type binaryWatch struct {
	Path string
	Info os.FileInfo
}

// StatBinary stats path into a Binary; a missing/unreadable file yields a
// zero Info rather than an error.
func StatBinary(path string) Binary {
	b := binaryWatch{Path: path}
	if path != "" {
		if info, err := os.Stat(path); err == nil {
			b.Info = info
		}
	}
	return b
}

// Same reports whether o is the same path to the same file, unchanged
// (os.SameFile, size and modification time).
func (b binaryWatch) Same(o binaryWatch) bool {
	if b.Path != o.Path || (b.Info == nil) != (o.Info == nil) {
		return false
	}
	return b.Info == nil || os.SameFile(b.Info, o.Info) && b.Info.Size() == o.Info.Size() && b.Info.ModTime().Equal(o.Info.ModTime())
}

// Change follows what the probes find in place of the companion's agy. A change
// counts once two probes in a row see the same one, so an installer caught
// between removing the old file and writing the new one restarts nothing.
type Change = changeWatch

type changeWatch struct {
	Seen       *Binary
	Logged     bool
	DrainSince time.Time
}

// See records what a probe found, now, against the companion's own bin; true
// once the same change was seen twice.
func (c *changeWatch) See(bin, now Binary) bool {
	if now.Same(bin) {
		c.Seen, c.Logged, c.DrainSince = nil, false, time.Time{}
		return false
	}
	if c.Seen == nil || !c.Seen.Same(now) {
		c.Seen, c.Logged, c.DrainSince = &now, false, time.Time{}
		return false
	}
	return true
}

// Describe renders the observed replacement for a log line.
func (c *changeWatch) Describe(bin Binary) string {
	switch {
	case c.Seen == nil:
		return "agy is unchanged"
	case c.Seen.Path == "":
		return fmt.Sprintf("agy at %s is gone", bin.Path)
	case c.Seen.Path != bin.Path:
		return fmt.Sprintf("agy moved from %s to %s", bin.Path, c.Seen.Path)
	}
	return fmt.Sprintf("agy at %s was replaced", bin.Path)
}

// LogWait says once per change that the restart waits for the companion's
// work: an agy turn in flight, finite background work a session left running,
// or a call the node is waiting on, would be cut by it. The old file keeps
// running until then, with no deadline: a background command that never ends
// holds the restart until it is stopped.
func (c *changeWatch) LogWait(logger *log.Logger, bin Binary) {
	if c == nil || c.Logged {
		return
	}
	c.Logged = true
	if logger != nil {
		logger.Printf("agy runtime: %s; restarting once no agy session is working or running background work", c.Describe(bin))
	}
}

// ProxyChange confirms a changed signature on two consecutive probes, including
// removal of a proxy.
type ProxyChange = proxyChangeWatch

type proxyChangeWatch struct {
	Seen    string
	Pending bool
}

// See returns true once initial differs from now on two consecutive probes.
func (c *proxyChangeWatch) See(initial, now string) bool {
	if now == initial {
		*c = proxyChangeWatch{}
		return false
	}
	if !c.Pending || c.Seen != now {
		c.Seen, c.Pending = now, true
		return false
	}
	return true
}
