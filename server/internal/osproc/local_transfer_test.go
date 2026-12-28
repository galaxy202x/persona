//go:build linux || darwin

package osproc

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/procinfo"
)

func TestLocalTransferRequiresLiveStandbyAndSwitch(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	active := localProcess(os.Getppid())
	offer := localOffer{Version: 2, Dir: dir, From: active, To: localProcess(os.Getpid()), At: now}
	status := active.PID
	if !offer.valid(dir, active, status, now) {
		t.Fatal("healthy standby refused")
	}
	for name, change := range map[string]func(*localOffer, *int){
		"stop during standby": func(_ *localOffer, s *int) { *s = 0 },
		"edge gone":           func(_ *localOffer, s *int) { *s = -1 },
		"other slot":          func(_ *localOffer, s *int) { (*s)++ },
		"expired":             func(o *localOffer, _ *int) { o.At = now.Add(-time.Minute) },
		"future":              func(o *localOffer, _ *int) { o.At = now.Add(time.Second) },
		"pid reuse":           func(o *localOffer, _ *int) { o.To.Start = "linux:1" },
		"old slot reused":     func(o *localOffer, _ *int) { o.From.Start = "linux:1" },
		"other directory":     func(o *localOffer, _ *int) { o.Dir += "x" },
		"unknown format":      func(o *localOffer, _ *int) { o.Version++ },
	} {
		t.Run(name, func(t *testing.T) {
			o, s := offer, status
			change(&o, &s)
			if o.valid(dir, active, s, now) {
				t.Fatal("unsafe release")
			}
		})
	}
}

func TestLocalTransferRevocation(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	pid, err := procinfo.Parent(os.Getppid())
	if err != nil || pid <= 1 {
		t.Skip("test harness has no grandparent")
	}
	active := localProcess(pid)
	if !localWrite(dir, "slot-active", active) {
		t.Fatal("active marker")
	}
	release := LocalSlotRelease(dir)
	if release == nil {
		t.Fatal("local node not recognized")
	}
	revoke := OfferLocalTransfer(dir)
	if release() {
		t.Fatal("standby alone authorized release")
	}
	var offer localOffer
	if !localRead(dir, "slot-offer", &offer) || !localWrite(dir, "slot-release", offer) {
		t.Fatal("confirm")
	}
	if !release() {
		t.Fatal("confirmed live offer refused")
	}
	revoke()
	if release() {
		t.Fatal("late release after revocation")
	}
	if !localWrite(dir, "slot-active", localProcess(os.Getpid())) || LocalSlotRelease(dir) != nil {
		t.Fatal("unrelated node matched")
	}
}

// A delayed withdrawal must never revoke a later publication, even if
// the standby retried from the same process.
func TestLocalTransferWithdrawsOnlyOwnOffer(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "run"), 0700); err != nil {
		t.Fatal(err)
	}
	if !localWrite(dir, "slot-active", localProcess(os.Getppid())) {
		t.Fatal("active")
	}
	first := OfferLocalTransfer(dir)
	defer OfferLocalTransfer(dir)()
	first()
	var current localOffer
	if !publishedOffer(dir, &current) || !current.valid(dir, localProcess(os.Getppid()), os.Getppid(), time.Now()) {
		t.Fatal("earlier withdrawal revoked successor")
	}
}
