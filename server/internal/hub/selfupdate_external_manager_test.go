//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func committedHubPending(t *testing.T, h *Hub, online []string) update.Pending {
	t.Helper()
	h.build.Number = 202611021700
	state, pending := prepareControlledAttemptTo(t, h.upd.Dir, h.build.Number)
	id, err := installupgrade.ParseAttemptID(pending.ControlledAttempt)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.MarkMayCommit(id); err != nil {
		t.Fatal(err)
	}
	if err := state.RecordCommitted(id); err != nil {
		t.Fatal(err)
	}
	pending.FromVersion, pending.ToVersion, pending.Started = "v1-202611021500", h.version, time.Now()
	pending.Online, pending.ControlledReady, pending.InstallComplete = online, true, true
	path := update.PendingPath(h.upd.Dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := update.Save(path, pending); err != nil {
		t.Fatal(err)
	}
	h.upd.Confirmed.Store(false)
	return pending
}

func TestCommittedReleaseResumesConfirmationOnRestart(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		name := "pending"
		if claimed {
			name = "confirmation receipt"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newTestHub(t)
				h.cfg.Assistant.Mode = AssistantModeService
				p := committedHubPending(t, h, nil)
				dir := h.upd.Dir
				marker := update.PendingPath(dir)
				if claimed {
					if err := update.ClaimConfirmation(dir); err != nil {
						t.Fatal(err)
					}
					marker = update.DevelopmentAdoptionPath(dir)
				}
				before, err := os.ReadFile(marker)
				if err != nil {
					t.Fatal(err)
				}
				for _, unrelated := range []int64{p.FromBuild, p.ToBuild + 1} {
					h.build.Number = unrelated
					if _, err := h.upd.boot(); !errors.Is(err, installupgrade.ErrInstallState) {
						t.Fatalf("build %d bypassed the commit fence: %v", unrelated, err)
					}
					if _, err := updateprogram.AdmitEdgeStart(dir, p.RunPath(), unrelated); !errors.Is(err, installupgrade.ErrInstallState) {
						t.Fatalf("Edge admitted unrelated build %d: %v", unrelated, err)
					}
				}
				if _, err := updateprogram.AdmitEdgeStart(dir, filepath.Join(dir, "other"), 0); !errors.Is(err, installupgrade.ErrInstallState) {
					t.Fatalf("Edge admitted a different executable: %v", err)
				}
				h.build.Number = p.ToBuild
				if controlled, err := updateprogram.AdmitEdgeStart(dir, p.RunPath(), 0); err != nil || controlled {
					t.Fatalf("Edge did not admit a confirmation-only restart: controlled=%t, %v", controlled, err)
				}
				u := newUpdater(h)
				u.Dir, u.Exec = dir, h.upd.Exec // newTestHub's: a rollback must fail the test, not exec
				h.upd = u
				if updating, err := u.boot(); err != nil || !updating || u.controlledBoot != nil {
					t.Fatalf("boot did not resume confirmation: updating=%t controlled=%v err=%v", updating, u.controlledBoot, err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				u.start(ctx)
				synctest.Wait()
				status, err := installState(dir).Inspect()
				if err != nil || status.Phase() != installupgrade.Committed() || !status.BlocksRollback() || u.View().Confirmed {
					t.Fatalf("restart retired the fence without the Manager: %v, %v", status.Phase(), err)
				}
				if after, err := os.ReadFile(marker); err != nil || string(after) != string(before) {
					t.Fatalf("restart changed the confirmation record: %v", err)
				}
				h.bus.mu.Lock()
				h.bus.current = map[string]*busConn{busAssistant: {presence: busPresence{Version: p.ToVersion}}}
				h.bus.mu.Unlock()
				timer := time.NewTimer(3 * time.Second)
				defer timer.Stop()
				<-timer.C
				synctest.Wait()
				status, err = installState(dir).Inspect()
				id, _ := installupgrade.ParseAttemptID(p.ControlledAttempt)
				if err != nil || !status.Resolved(id) || !u.View().Confirmed || update.AdoptionUnresolved(dir) || update.HasPendingRecovery(dir) {
					t.Fatalf("confirmation failed after the Manager handshake: %v, %v", status.Phase(), err)
				}
			})
		})
	}
}

func TestControlledHubConfirmsWhileExternalNodeIsOffline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		h.byID["box"] = newMachine(h, MachineConfig{ID: "box", Name: "Box", Kind: "ssh"})
		h.bus.current = map[string]*busConn{busAssistant: {presence: busPresence{Version: h.version}}}
		p := committedHubPending(t, h, []string{"box"})
		if n, ok := (hubActivity{h}).NodeConnection("box"); !ok || n != updateprogram.NewNodeConnection("box", kindSSH, false) {
			t.Fatalf("connection = %+v, %t, want the sleeping Node in diagnostics", n, ok)
		}
		h.upd.Confirm(t.Context(), p)
		if !h.upd.View().Confirmed {
			t.Fatal("controlled confirmation waited for a sleeping Node")
		}
		if _, err := os.Stat(update.PendingPath(h.upd.Dir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Hub pending marker remained: %v", err)
		}
	})
}

func TestControlledHubWaitsForBuiltinManagerWithoutAnyNodes(t *testing.T) {
	for _, mode := range []string{AssistantModeChild, AssistantModeService} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newTestHub(t)
				h.cfg.Assistant.Mode = mode
				p := committedHubPending(t, h, nil)
				h.upd.ConfirmIn = time.Second
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan struct{})
				go func() {
					defer close(done)
					h.upd.Confirm(ctx, p)
				}()
				synctest.Wait()
				if h.upd.View().Confirmed {
					t.Fatal("confirmed without a built-in Manager")
				}
				h.bus.mu.Lock()
				h.bus.current = map[string]*busConn{busAssistant: {presence: busPresence{Version: p.FromVersion}}}
				h.bus.mu.Unlock()
				timer := time.NewTimer(3 * time.Second)
				defer timer.Stop()
				<-timer.C
				synctest.Wait()
				if h.upd.View().Confirmed {
					t.Fatal("confirmed with the previous built-in Manager")
				}
				status, err := installState(h.upd.Dir).Inspect()
				if err != nil || status.Phase() != installupgrade.Committed() {
					t.Fatalf("slow Manager changed commit state: %s, %v", status.Phase(), err)
				}
				h.bus.mu.Lock()
				h.bus.current[busAssistant].presence.Version = p.ToVersion
				h.bus.mu.Unlock()
				<-done
				if !h.upd.View().Confirmed {
					t.Fatal("committed Hub did not confirm after its Manager became ready")
				}
			})
		})
	}
}
