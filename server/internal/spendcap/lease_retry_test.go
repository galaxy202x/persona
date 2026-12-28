package spendcap_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/spendcap"
)

type leasedWindows struct {
	memWindowStore
	epoch, takeBackFrom int64
	expires             time.Time
	renewed             chan struct{}
	checks              chan time.Time
	attempts            int
}

func (w *leasedWindows) SpendCapWriter() (int64, int64, time.Time, <-chan struct{}) {
	w.mu.Lock()
	epoch, from, expires, renewed, checks := w.epoch, w.takeBackFrom, w.expires, w.renewed, w.checks
	at := time.Now()
	w.mu.Unlock()
	checks <- at
	return epoch, from, expires, renewed
}

func (w *leasedWindows) snapshot() (int, map[string]assistantwire.SpendingCapWindowUsage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.attempts, maps.Clone(w.rows)
}

func (w *leasedWindows) UpsertSpendCapWindows(ctx context.Context, windows []assistantwire.SpendingCapWindowUsage, epoch int64) error {
	w.mu.Lock()
	w.attempts++
	lost := w.epoch != epoch || !w.expires.After(time.Now())
	w.mu.Unlock()
	if lost {
		return fmt.Errorf("write: %w", db.ErrWriterLeaseLost)
	}
	return w.memWindowStore.UpsertSpendCapWindows(ctx, windows, epoch)
}

func (w *leasedWindows) bind(epoch, takeBackFrom int64) {
	w.mu.Lock()
	w.epoch, w.takeBackFrom, w.expires = epoch, takeBackFrom, time.Now().Add(time.Minute)
	old := w.renewed
	w.renewed = make(chan struct{})
	w.mu.Unlock()
	close(old)
}

func lostWriter(t *testing.T) (*leasedWindows, *spendcap.Limiter, func()) {
	w := &leasedWindows{epoch: 1, expires: time.Now(), renewed: make(chan struct{}), checks: make(chan time.Time, 64)}
	l := spendcap.New(spendcap.WithWindowStore(w), spendcap.WithWriterLeaseLoss(db.ErrWriterLeaseLost))
	record := func() { l.RecordModelCall(t.Context(), "model", "test", aiwire.Usage{InputTokens: 1}, false) }
	record()
	return w, l, record
}

func TestSpendCapLeaseRetryCoalescesAndWakesOnRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, l, record := lostWriter(t)
		w.mu.Lock()
		checks := w.checks
		w.mu.Unlock()
		last := <-checks
		for _, delay := range []time.Duration{2, 4, 8, 8} {
			for range 10 {
				record()
			}
			select {
			case checked := <-checks:
				if checked.Sub(last) != delay*time.Second {
					t.Fatalf("lease check after %v, want %v", checked.Sub(last), delay*time.Second)
				}
				last = checked
			case <-time.After(9 * time.Second):
				t.Fatal("no lease check by the retry ceiling")
			}
			synctest.Wait()
			if attempts, _ := w.snapshot(); attempts != 1 {
				t.Fatalf("unrenewed writer tried %d writes", attempts)
			}
		}
		l.Reset(assistantwire.SpendingCapWindowDaily)
		record()
		w.bind(1, 0)
		synctest.Wait()
		attempts, rows := w.snapshot()
		if attempts != 2 || len(rows) != 2 {
			t.Fatalf("renewal did not flush both windows immediately: %d attempts, %v", attempts, rows)
		}
		for _, row := range rows {
			want := 42
			if row.Window == assistantwire.SpendingCapWindowDaily {
				want = 1
			}
			if int(row.Calls) != want {
				t.Fatalf("%s calls = %d, want %d", row.Window, row.Calls, want)
			}
		}
		<-checks // the renewal check
		select {
		case <-checks:
			t.Fatal("stale retry fired after recovery")
		case <-time.After(10 * time.Second):
		}
	})
}

func TestSpendCapLeaseRetryRejectsSuccessor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, l, record := lostWriter(t)
		w.bind(2, 0)
		synctest.Wait()
		record()
		if err := l.Flush(t.Context()); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Fatalf("explicit flush crossed epochs: %v", err)
		}
		if err := l.Shutdown(t.Context()); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Fatalf("shutdown crossed epochs: %v", err)
		}
		if attempts, _ := w.snapshot(); attempts != 1 || l.Snapshot().Daily.Calls != 2 {
			t.Fatalf("successor received stale totals or pending usage was lost: %d attempts", attempts)
		}
	})
}

func TestSpendCapLeaseRetryExplicitFlushAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, l, record := lostWriter(t)
		if err := l.Flush(t.Context()); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Fatalf("flush did not report the lost lease: %v", err)
		}
		record()
		if attempts, _ := w.snapshot(); attempts != 2 {
			t.Fatalf("automatic write bypassed the explicit failure: %d", attempts)
		}
		w.mu.Lock()
		w.expires = time.Now().Add(time.Minute)
		w.mu.Unlock()
		if err := l.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		w.bind(1, 0)
		synctest.Wait()
		if attempts, rows := w.snapshot(); attempts != 3 || len(rows) != 2 {
			t.Fatalf("shutdown did not drain exactly once: %d writes", attempts)
		}
	})
}

func TestSpendCapLeaseRetryCannotMoveToAnotherStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old, l, record := lostWriter(t)
		next := &leasedWindows{epoch: 2, expires: time.Now().Add(time.Minute), checks: make(chan time.Time, 8)}
		l.Configure(spendcap.WithWindowStore(nil))
		l.Configure(spendcap.WithWindowStore(next))
		old.bind(1, 0)
		synctest.Wait()
		record()
		if err := l.Flush(t.Context()); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Fatalf("replacement store accepted a stale flush: %v", err)
		}
		nextAttempts, _ := next.snapshot()
		oldAttempts, _ := old.snapshot()
		if nextAttempts != 0 || next.upserts.Load() != 0 || oldAttempts != 1 || l.Snapshot().Daily.Calls != 2 {
			t.Fatal("replacement replayed or dropped dirty usage")
		}
	})
}

func TestSpendCapLeaseRetryUsesDatabaseClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, l, _ := lostWriter(t)
		l.Configure(spendcap.WithClock(func() time.Time { return time.Now().Add(time.Hour) }))
		w.bind(1, 0)
		synctest.Wait()
		if attempts, rows := w.snapshot(); attempts != 2 || len(rows) != 2 {
			t.Fatalf("local clock suppressed a valid renewal: %d writes, %d rows", attempts, len(rows))
		}
	})
}

func TestSpendCapLeaseRetryResumesOnlyVerifiedParent(t *testing.T) {
	for _, tc := range []struct {
		name        string
		epoch, from int64
		wantRows    int
	}{
		{"before adoption", 2, 1, 2},
		{"after probation", 3, 1, 2},
		{"different parent", 3, 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, l, record := lostWriter(t)
				record()
				w.bind(tc.epoch, tc.from)
				synctest.Wait()
				attempts, rows := w.snapshot()
				if attempts != 1+tc.wantRows/2 || len(rows) != tc.wantRows {
					t.Fatalf("rollback: %d attempts, %d rows", attempts, len(rows))
				}
				for _, row := range rows {
					if row.Calls != 2 {
						t.Fatalf("pending calls = %d, want 2", row.Calls)
					}
				}
				record()
				err := l.Flush(t.Context())
				if tc.wantRows == 0 {
					if !errors.Is(err, db.ErrWriterLeaseLost) {
						t.Fatalf("unrelated rollback accepted: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if attempts, _ := w.snapshot(); attempts != 3 {
					t.Fatalf("later writes remained fenced: %d attempts", attempts)
				}
			})
		})
	}
}
