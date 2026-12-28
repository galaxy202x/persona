package osproc

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/procinfo"
)

// A local slot switch and a service stop both send release. Only a switch has
// a checked standby and a live edge holding traffic for the outgoing slot.
type localIdentity struct {
	PID   int
	Start string
}

func localProcess(pid int) localIdentity {
	return localIdentity{pid, Identify(pid).Start}
}

func (p localIdentity) live() bool {
	return p.PID > 1 && (ProcIdentity{Start: p.Start}).StillIs(p.PID)
}

type localOffer struct {
	Version  int
	Dir      string
	From, To localIdentity
	At       time.Time
}

func (o localOffer) valid(dir string, active localIdentity, heldPID int, now time.Time) bool {
	return o.Version == 2 && o.Dir == dir && o.From == active && o.From != o.To && active.live() && o.To.live() &&
		!now.Before(o.At) && now.Sub(o.At) < time.Minute && heldPID == active.PID
}

func localRead(dir, name string, v any) bool {
	b, err := os.ReadFile(filepath.Join(dir, "run", name))
	return err == nil && json.Unmarshal(b, v) == nil
}

func localWrite(dir, name string, v any) bool {
	run := filepath.Join(dir, "run")
	f, err := os.CreateTemp(run, "."+name+".*.tmp")
	if err != nil {
		return false
	}
	err = json.NewEncoder(f).Encode(v)
	if closeErr := f.Close(); err != nil || closeErr != nil || os.Rename(f.Name(), filepath.Join(run, name)) != nil {
		_ = os.Remove(f.Name())
		return false
	}
	return true
}

// OfferLocalTransfer runs after the standby's last health check, before it
// announces readiness. The offer is withdrawn on activation or abandonment.
func OfferLocalTransfer(dir string) func() {
	var active localIdentity
	self := localProcess(os.Getpid())
	if !localRead(dir, "slot-active", &active) || !active.live() || !self.live() {
		return func() {}
	}
	o := localOffer{2, dir, active, self, time.Now()}
	// A candidate withdraws only its own proof. Never unlink the shared
	// pointer after reading it: another standby may already have replaced it.
	withdraw := func() { _ = os.Remove(filepath.Join(dir, "run", o.proof())) }
	if !localWrite(dir, o.proof(), o) || !localWrite(dir, "slot-offer", o) {
		withdraw()
		return func() {}
	}
	return withdraw
}

func (o localOffer) proof() string {
	return fmt.Sprintf("slot-offer-%d-%d", o.To.PID, o.At.UnixNano())
}

func publishedOffer(dir string, o *localOffer) bool {
	var proof localOffer
	return localRead(dir, "slot-offer", o) && localRead(dir, o.proof(), &proof) && proof == *o
}

// OwnLocalSlot identifies the process at the root of the slot -> built-in
// manager -> standalone node chain. Relays and remote nodes do not participate.
func OwnLocalSlot(dir string) func() {
	self := localProcess(os.Getpid())
	if !self.live() || !localWrite(dir, "slot-active", self) {
		return func() {}
	}
	return func() {
		_ = os.Remove(filepath.Join(dir, "run", "slot-active"))
		_ = os.Remove(filepath.Join(dir, "run", "slot-release"))
	}
}

// ConfirmLocalTransfer runs before cancelling the slot. A broken control
// pipe, SIGTERM or release during edge shutdown must never authorize detach.
func ConfirmLocalTransfer(dir string, heldPID int) {
	var o localOffer
	if publishedOffer(dir, &o) && o.valid(dir, localProcess(os.Getpid()), heldPID, time.Now()) {
		localWrite(dir, "slot-release", o)
	}
}

// LocalSlotRelease returns nil outside the active slot's local node. Check
// again at detach, since a standby can die during the manager's drain.
func LocalSlotRelease(dir string) func() bool {
	parent, err := procinfo.Parent(os.Getppid())
	var active localIdentity
	if err != nil || !localRead(dir, "slot-active", &active) || parent != active.PID || !active.live() {
		return nil
	}
	return func() bool {
		var offer, release localOffer
		return localRead(dir, "slot-release", &release) && publishedOffer(dir, &offer) && offer == release &&
			release.valid(dir, active, active.PID, time.Now())
	}
}
