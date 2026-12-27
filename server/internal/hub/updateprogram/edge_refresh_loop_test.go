//go:build unix

package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/update"
)

func mustRefresh(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestConfirmedRefreshSurvivesSlotRestart(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "er-")
	mustRefresh(t, err)
	defer os.RemoveAll(home)
	control := filepath.Join(home, "edge.sock")
	ln, err := net.Listen("unix", control)
	mustRefresh(t, err)
	defer ln.Close()
	dir := filepath.Join(home, "update")
	path := filepath.Join(home, "personad")
	mustRefresh(t, os.WriteFile(path, []byte("v2"), 0700))
	build := update.Build{Version: "v2", Number: 2, Commit: "confirmed"}
	var saved Settings
	self := func() (string, error) { return path, nil }
	confirmations, requests := 0, 0
	confirm := func() { confirmations++ }
	refresh := func(context.Context, string) error {
		requests++
		if confirmations != 1 {
			t.Errorf("refresh before confirmed restart: %d", confirmations)
		}
		if requests == 1 {
			return hubedge.ErrBusy
		}
		return nil
	}
	record := HistoryRecord{Result: "updated", Started: time.Now(), Ended: time.Now(), ToBuild: build.Number, ToVersion: build.Version}
	proof := EdgeRefreshProof(build, record.Started, path)
	if proof == "" {
		t.Skip("parent start mark unavailable")
	}
	saved.Record(record, proof)
	stored, err := json.Marshal(saved)
	mustRefresh(t, err)
	saved = Settings{}
	mustRefresh(t, json.Unmarshal(stored, &saved))
	if saved.EdgeRefreshProof != proof {
		t.Fatal("no durable proof of the confirmed install")
	}
	saved.Record(HistoryRecord{Result: "held"}, "")
	// A previous slot lost its retry after confirmation. The new one sees no pending journal.
	status := hubedge.Msg{T: hubedge.MsgStatus, Proto: hubedge.Proto, PID: os.Getpid(), Slot: "a", Binary: path, Version: build.Version, Build: build.Number, RecoveryGate: true, EdgeReplaced: true, EdgeRefresh: true}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var ask hubedge.Msg
			if err = json.NewDecoder(c).Decode(&ask); err == nil && ask.T == hubedge.MsgStatus {
				err = json.NewEncoder(c).Encode(status)
			}
			c.Close()
			if err != nil {
				return
			}
		}
	}()
	defer func() { ln.Close(); <-done }()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	checking := false
	run := func() {
		t.Helper()
		reserve := func() (Confirmation, func(), bool) {
			if checking {
				t.Fatal("leaked reservation")
			}
			checking = true
			return saved.Confirmation(build), func() { checking = false }, true
		}
		attempt := RefreshAttempt(ctx, true, dir, control, "a", build, self, func() error { return nil }, confirm, refresh)
		mustRefresh(t, WaitForRefresh(ctx, time.Millisecond, true, func(context.Context) error { return nil }, reserve, attempt, nil))
	}
	run()
	if confirmations != 1 || requests != 2 {
		t.Fatalf("confirmations=%d refresh attempts=%d", confirmations, requests)
	}
	// A new recovery marker appearing during idle wait must stop further attempts.
	refresh = func(context.Context, string) error {
		requests++
		mustRefresh(t, update.Save(update.PendingPath(dir), update.Pending{ToBuild: 3}))
		return hubedge.ErrBusy
	}
	run()
	if confirmations != 2 || requests != 3 || checking {
		t.Fatalf("retried through a pending install: %d, %d", confirmations, requests)
	}
	mustRefresh(t, os.Remove(update.PendingPath(dir)))
	for _, result := range []string{"failed", "rolled_back"} {
		record.Result = result
		saved.Record(record, "")
		run()
		if confirmations != 2 || requests != 3 || checking {
			t.Fatalf("%s allowed replay or retained admission", result)
		}
	}
	record.Result = "updated"
	record.Reason = "package recovery required"
	saved.Record(record, "")
	if saved.EdgeRefreshProof != "" {
		t.Fatal("incomplete publication recorded a successful refresh")
	}
}

func TestRefreshSettingsReadFailureIsBounded(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	reads := 0
	readErr := errors.New("offline")
	load := func(context.Context) error { reads++; return readErr }
	reserve := func() (Confirmation, func(), bool) { return Confirmation{}, func() {}, true }
	fail := func() { t.Fatal("confirmed without settings") }
	refresh := func(context.Context, string) error { t.Fatal("refreshed without settings"); return nil }
	attempt := RefreshAttempt(ctx, true, "", "", "a", update.Build{}, nil, func() error { return nil }, fail, refresh)
	if err := WaitForRefresh(ctx, time.Millisecond, true, load, reserve, attempt, nil); !errors.Is(err, readErr) || reads != 3 {
		t.Fatalf("err=%v reads=%d", err, reads)
	}
	readErr = nil
	if err := WaitForRefresh(ctx, time.Millisecond, true, load, reserve, attempt, nil); err != nil || reads != 4 {
		t.Fatalf("recovered: err=%v reads=%d", err, reads)
	}
}

func TestWaitForRefreshResetsLoadFailuresAndClearsFrontWaitOnExit(t *testing.T) {
	t.Run("transient_load_errors_reset_after_success", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			readErr := errors.New("transient read")
			// Sequence of load results: 2 errors, success (busy), 2 errors, success (busy), 2 errors, success (done).
			// Total errors = 6, max consecutive = 2, so the refresh loop must survive and finish cleanly.
			loadSeq := []error{readErr, readErr, nil, readErr, readErr, nil, readErr, readErr, nil}
			loadIdx := 0
			attempts := 0
			wait := NewFrontWait(func(m string) string { return m }, func(string, ...any) {})
			err := WaitForRefresh(
				t.Context(),
				time.Second,
				true,
				func(context.Context) error {
					if loadIdx >= len(loadSeq) {
						return nil
					}
					e := loadSeq[loadIdx]
					loadIdx++
					return e
				},
				func() (Confirmation, func(), bool) { return Confirmation{}, func() {}, true },
				func(_ Confirmation, told bool) (bool, error) {
					attempts++
					if attempts < 3 {
						return told, hubedge.ErrBusy
					}
					return true, nil
				},
				wait,
			)
			if err != nil {
				t.Fatalf("WaitForRefresh aborted on non-consecutive load errors: %v (loadIdx=%d, attempts=%d)", err, loadIdx, attempts)
			}
			if attempts != 3 {
				t.Fatalf("attempts = %d, want 3", attempts)
			}
			if wait.View() != nil {
				t.Fatalf("FrontWait.View() = %+v after success, want nil", wait.View())
			}
		})
	})

	t.Run("clears_front_wait_on_consecutive_load_failure", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			readErr := errors.New("storage down")
			calls := 0
			wait := NewFrontWait(func(m string) string { return m }, func(string, ...any) {})
			err := WaitForRefresh(
				t.Context(),
				time.Second,
				true,
				func(context.Context) error {
					calls++
					if calls == 1 {
						return nil
					}
					return readErr
				},
				func() (Confirmation, func(), bool) { return Confirmation{}, func() {}, true },
				func(_ Confirmation, told bool) (bool, error) { return told, hubedge.ErrBusy },
				wait,
			)
			if !errors.Is(err, readErr) {
				t.Fatalf("err = %v, want %v", err, readErr)
			}
			if v := wait.View(); v != nil {
				t.Fatalf("FrontWait.View() remained non-nil after load-failure exit: %+v", v)
			}
		})
	})

	t.Run("clears_front_wait_on_context_cancel", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			wait := NewFrontWait(func(m string) string { return m }, func(string, ...any) {})
			err := WaitForRefresh(
				ctx,
				time.Second,
				false,
				nil,
				func() (Confirmation, func(), bool) { return Confirmation{}, func() {}, true },
				func(_ Confirmation, told bool) (bool, error) {
					cancel()
					return told, hubedge.ErrBusy
				},
				wait,
			)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
			if v := wait.View(); v != nil {
				t.Fatalf("FrontWait.View() remained non-nil after context cancel: %+v", v)
			}
		})
	})
}
