package db

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"testing/synctest"
	"time"
)

func TestControlContextRoutesToControlPool(t *testing.T) {
	fg := &rolePool{role: PoolForeground}
	bg := &rolePool{role: PoolBackground}
	ctl := &rolePool{role: PoolControl}
	lease := &rolePool{role: PoolLease}

	g := &guardedPool{
		primary: fg,
		roles: map[PoolRole]*rolePool{
			PoolBackground: bg,
			PoolControl:    ctl,
			PoolLease:      lease,
		},
	}

	if got := g.pick(t.Context()); got != fg {
		t.Fatalf("default context picked %v, want fg", got.role)
	}
	if got := g.pick(Background(t.Context())); got != bg {
		t.Fatalf("Background context picked %v, want bg", got.role)
	}
	if got := g.pick(Control(t.Context())); got != ctl {
		t.Fatalf("Control context picked %v, want ctl", got.role)
	}
	// Writer lease reclaim callers often carry a background runCtx; Control(ctx) must override it.
	if got := g.pick(Control(Background(t.Context()))); got != ctl {
		t.Fatalf("Control(Background(ctx)) picked %v, want ctl", got.role)
	}
	if got := g.pick(WithRole(t.Context(), PoolLease)); got != lease {
		t.Fatalf("lease context picked %v, want lease", got.role)
	}

	// A database without the dedicated lease role falls back to control.
	legacy := &guardedPool{primary: fg, roles: map[PoolRole]*rolePool{PoolControl: ctl}}
	if got := legacy.pick(WithRole(t.Context(), PoolLease)); got != ctl {
		t.Fatalf("lease fallback picked %v, want ctl", got.role)
	}
	// Without its own pool extension work goes to the background one, never the foreground.
	if got := g.pick(WithRole(t.Context(), PoolExtension)); got != bg {
		t.Fatalf("extension fallback picked %v, want bg", got.role)
	}

	// Single-pool databases without a control role fall back to primary.
	single := &guardedPool{primary: fg}
	if got := single.pick(Control(Background(t.Context()))); got != fg {
		t.Fatalf("single-pool Control context picked %v, want primary", got.role)
	}
}

func TestManagerWriterLeaseUsesDedicatedLeasePoolWhenControlIsSaturated(t *testing.T) {
	d, _ := guardedTestDB(t, ManagerSet,
		WithPoolRole(PoolForeground), WithMaxConns(1),
		WithRolePool(PoolBackground, 1),
		WithRolePool(PoolControl, 1),
		WithRolePool(PoolLease, 1),
	)
	ctx := t.Context()
	lease, err := d.TakeoverManagerWriterLease(ctx, "mgr-dedicated-lease", 5*time.Second)
	if err != nil || lease == nil {
		t.Fatalf("takeover lease: %+v %v", lease, err)
	}
	d.SetWriterLease(lease)

	fgTx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fgTx.Rollback(context.Background()) }()
	bgTx, err := d.pool.Begin(Background(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bgTx.Rollback(context.Background()) }()
	ctlTx, err := d.pool.Begin(Control(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ctlTx.Rollback(context.Background()) }()

	opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var timing WriterLeaseTiming
	if err := d.RenewManagerWriterLease(WithWriterLeaseTiming(opCtx, &timing), lease, 5*time.Second); err != nil {
		t.Fatalf("renew with fg+bg+ctl saturated: %v", err)
	}
	if timing.PoolRole != PoolLease {
		t.Fatalf("renew pool=%v, want dedicated lease", timing.PoolRole)
	}
	if err := d.ReleaseManagerWriterLease(opCtx, lease); err != nil {
		t.Fatalf("release: %v", err)
	}
}

func TestManagerBackgroundLeaseUsesControlWhenBackgroundIsSaturated(t *testing.T) {
	d, _ := guardedTestDB(t, ManagerSet,
		WithPoolRole(PoolForeground), WithMaxConns(1),
		WithRolePool(PoolBackground, 1),
		WithRolePool(PoolControl, 1),
	)
	ctx := t.Context()
	fgTx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fgTx.Rollback(context.Background()) }()
	bgTx, err := d.pool.Begin(Background(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bgTx.Rollback(context.Background()) }()

	opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	lease, err := d.AcquireManagerBackgroundLease(opCtx, "background-sweep", "holder", 5*time.Second)
	if err != nil || lease == nil {
		t.Fatalf("acquire background lease with fg+bg saturated: %+v %v", lease, err)
	}
	if err := d.RenewManagerBackgroundLease(Background(opCtx), lease, 5*time.Second); err != nil {
		t.Fatalf("renew background lease: %v", err)
	}
	if err := d.ReleaseManagerBackgroundLease(opCtx, lease); err != nil {
		t.Fatalf("release background lease: %v", err)
	}
}

func TestManagerWriterLeaseUsesControlPoolUnderSaturation(t *testing.T) {
	d, _ := guardedTestDB(t, ManagerSet,
		WithPoolRole(PoolForeground), WithMaxConns(1),
		WithRolePool(PoolBackground, 1),
		WithRolePool(PoolControl, 1),
	)
	ctx := t.Context()

	lease, err := d.TakeoverManagerWriterLease(ctx, "mgr-ctl-pool", 5*time.Second)
	if err != nil || lease == nil {
		t.Fatalf("takeover lease: %+v %v", lease, err)
	}
	d.SetWriterLease(lease)

	// Saturate both foreground and background pools with open transactions.
	fgTx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin fg tx: %v", err)
	}
	defer func() { _ = fgTx.Rollback(context.Background()) }()

	bgTx, err := d.pool.Begin(Background(ctx))
	if err != nil {
		t.Fatalf("begin bg tx: %v", err)
	}
	defer func() { _ = bgTx.Rollback(context.Background()) }()

	// Renew, reclaim (even from a Background context), and release must run on PoolControl
	// without blocking on either saturated pool.
	opCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := d.RenewManagerWriterLease(opCtx, lease, 5*time.Second); err != nil {
		t.Fatalf("renew under fg+bg saturation: %v", err)
	}
	if err := d.ReclaimManagerWriterLease(Background(opCtx), lease, 5*time.Second); err != nil {
		t.Fatalf("reclaim from background ctx under fg+bg saturation: %v", err)
	}
	if err := d.ReleaseManagerWriterLease(Background(opCtx), lease); err != nil {
		t.Fatalf("release from background ctx under fg+bg saturation: %v", err)
	}
}

func TestManagerBackgroundLeaseCollectsHeartbeats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var group backgroundRenewals
		calls := 0
		write := func(req []renewalRequest) (map[backgroundLeaseKey]time.Time, error) {
			calls++
			if len(req) != 2 {
				t.Errorf("batch length=%d", len(req))
			}
			return nil, nil
		}
		first := group.join(renewalRequest{key: backgroundLeaseKey{"first", "one"}}, write)
		second := group.join(renewalRequest{key: backgroundLeaseKey{"second", "two"}}, write)
		<-first.done
		if first != second || calls != 1 {
			t.Fatalf("distinct batches, writes=%d", calls)
		}
	})
}

func TestManagerBackgroundLeaseBatchFencingAndExpiry(t *testing.T) {
	d, ctx := open(t), t.Context()
	const ttl = 2 * time.Minute
	acquire := func(name string) *ManagerBackgroundLease {
		t.Helper()
		l, err := d.AcquireManagerBackgroundLease(ctx, name, "worker", ttl)
		if err != nil || l == nil {
			t.Fatalf("acquire %s: %v", name, err)
		}
		return l
	}
	a, b, expired := acquire("a"), acquire("b"), acquire("expired")
	before := a.ExpiresAt
	if err := d.CheckManagerBackgroundLease(ctx, a, ttl); err != nil || a.ExpiresAt != before {
		t.Fatalf("unexpected early renewal: %v", err)
	}
	if _, err := d.pool.Exec(ctx, `UPDATE manager_background_leases SET acquired_at=now()-interval '3 minutes',
		expires_at=now()-interval '1 second' WHERE name='expired'`); err != nil {
		t.Fatal(err)
	}
	request := func(l *ManagerBackgroundLease) renewalRequest {
		return renewalRequest{backgroundLeaseKey{l.Name, l.Token}, ttl, ctx}
	}
	one, two, stale := request(a), request(b), request(a)
	two.ttl = 2 * ttl
	stale.key.token = "stale"
	got, err := d.renewBackgroundBatch([]renewalRequest{one, two, stale, request(expired)})
	if err != nil || len(got) != 2 || !got[one.key].After(before) || !got[two.key].After(b.ExpiresAt.Add(ttl)) {
		t.Fatalf("renewed %d leases, err=%v", len(got), err)
	}
	var transactions int
	if err := d.pool.QueryRow(ctx, "SELECT count(DISTINCT xmin::text) FROM manager_background_leases WHERE name IN ('a','b')").Scan(&transactions); err != nil || transactions != 1 {
		t.Fatalf("transactions=%d err=%v", transactions, err)
	}
	if _, err := d.pool.Exec(ctx, "UPDATE manager_background_leases SET expires_at=clock_timestamp()+interval '75 seconds' WHERE name='a'"); err != nil {
		t.Fatal(err)
	}
	if err := d.CheckManagerBackgroundLease(ctx, a, ttl); err != nil || !a.ExpiresAt.After(got[one.key]) {
		t.Fatalf("due heartbeat: %v", err)
	}
	if err := d.RenewManagerBackgroundLease(ctx, expired, ttl); !errors.Is(err, ErrConversationLeaseLost) {
		t.Fatalf("expired lease: %v", err)
	}
	next, err := d.AcquireManagerBackgroundLease(ctx, expired.Name, "replacement", ttl)
	if err != nil || next == nil {
		t.Fatalf("reclaim: %v", err)
	}
	if err := d.CheckManagerBackgroundLease(ctx, expired, ttl); !errors.Is(err, ErrConversationLeaseLost) {
		t.Fatalf("fenced checkpoint: %v", err)
	}
}

func TestManagerBackgroundLeaseMixedTimeout(t *testing.T) {
	short := renewalBatchTimeout(0, time.Second)
	if short != time.Second/3 || renewalBatchTimeout(0, 0) != short {
		t.Fatalf("unexpected heartbeat budget floor %v", short)
	}
	medium := renewalBatchTimeout(short, 9*time.Second)
	if medium != 3*time.Second || renewalBatchTimeout(medium, time.Second) != medium {
		t.Fatal("short heartbeat shortened another lease's timeout")
	}
	if renewalBatchTimeout(medium, time.Minute) != 5*time.Second {
		t.Fatal("batch timeout exceeded the control query limit")
	}
}

func TestManagerBackgroundLeaseAbortedWriteReleasesWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var group backgroundRenewals
		fail := func([]renewalRequest) (map[backgroundLeaseKey]time.Time, error) {
			// Exercise deferred cleanup without suppressing a panic in production.
			runtime.Goexit()
			return nil, nil
		}
		first := group.join(renewalRequest{}, fail)
		second := group.join(renewalRequest{}, fail)
		<-first.done
		<-second.done
		if first != second || first.expires != nil {
			t.Fatal("failed batch did not notify all waiters")
		}
		next := group.join(renewalRequest{}, func([]renewalRequest) (map[backgroundLeaseKey]time.Time, error) {
			return nil, nil
		})
		<-next.done
		if next == first || next.err != nil {
			t.Fatal("failed batch affected the next heartbeat")
		}
	})
}
