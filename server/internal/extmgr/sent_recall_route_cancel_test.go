package extmgr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"pgregory.net/rapid"
)

func (e *recallEnv) postAs(ctx context.Context, device string, id int64) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", recallPath(id), strings.NewReader(`{"confirm":true}`))
	rec := httptest.NewRecorder()
	e.h.apiMux.ServeHTTP(rec, req.WithContext(withPrincipal(ctx, principal{ID: device, Role: roleFull})))
	return rec
}

func TestRecallRouteLeaderCancelDoesNotAbortLiveWaiterAndStillAudits(t *testing.T) {
	needsLarkModule(t)
	e := newRecallEnv(t)
	aud := newAuditingStore()
	e.h.store = auditedLedger{e.st, aud}
	e.h.routes()
	id := e.send(0)

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var ctxCanceled atomic.Bool
	e.c.recall = func(ctx context.Context, _ connector.SentMessage) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			ctxCanceled.Store(true)
			return ctx.Err()
		}
	}

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	leaderRes := make(chan *httptest.ResponseRecorder, 1)
	go func() { leaderRes <- e.postAs(leaderCtx, "dev_phone", id) }()
	<-entered

	waiterRes := make(chan *httptest.ResponseRecorder, 1)
	go func() { waiterRes <- e.postAs(context.Background(), "dev_desktop", id) }()
	eventually(t, 2*time.Second, "waiter joins active recall flight", func() bool {
		e.h.recalls.mu.Lock()
		defer e.h.recalls.mu.Unlock()
		f := e.h.recalls.busy[id]
		return f != nil && f.waiters == 2
	})

	// Cancel the leader while the waiter is still live.
	cancelLeader()
	select {
	case rec := <-leaderRes:
		if rec.Code < 400 {
			t.Fatalf("canceled leader got %d %s, want error status", rec.Code, rec.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled leader hung waiting for flight")
	}

	if ctxCanceled.Load() {
		close(release)
		t.Fatal("canceling the leader aborted the shared connector recall while a live waiter was waiting")
	}

	close(release)
	select {
	case rec := <-waiterRes:
		if rec.Code != http.StatusOK || bodyOf(t, rec)["ok"] != true {
			t.Fatalf("live waiter got %d %s, want 200 ok", rec.Code, rec.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("live waiter did not receive recall result")
	}

	if e.c.askedCount() != 1 {
		t.Fatalf("connector asked %d times, want 1", e.c.askedCount())
	}
	if e.recalledAt(id) == nil {
		t.Fatal("ledger row was not marked recalled")
	}
	rows := aud.take()
	if len(rows) != 1 || rows[0].Action != auditConnectorRecall {
		t.Fatalf("audit rows = %+v, want 1 %s record even when leader canceled before completion", rows, auditConnectorRecall)
	}
}

func TestRecallRouteAllCallersCancelCancelsFlightAndNextCallerRecovers(t *testing.T) {
	needsLarkModule(t)
	e := newRecallEnv(t)
	e.h.routes()
	id := e.send(0)

	var calls, inside, maxInside atomic.Int32
	firstEntered := make(chan struct{}, 1)
	firstCanceled := make(chan struct{}, 1)
	allowFirstExit := make(chan struct{})
	e.c.recall = func(ctx context.Context, _ connector.SentMessage) error {
		n := inside.Add(1)
		defer inside.Add(-1)
		for m := maxInside.Load(); n > m && !maxInside.CompareAndSwap(m, n); m = maxInside.Load() {
		}
		if calls.Add(1) == 1 {
			firstEntered <- struct{}{}
			<-ctx.Done()
			firstCanceled <- struct{}{}
			<-allowFirstExit
			return ctx.Err()
		}
		return nil
	}

	ctxA, cancelA := context.WithCancel(context.Background())
	ctxB, cancelB := context.WithCancel(context.Background())
	resA := make(chan *httptest.ResponseRecorder, 1)
	resB := make(chan *httptest.ResponseRecorder, 1)
	go func() { resA <- e.postAs(ctxA, "dev_a", id) }()
	<-firstEntered
	go func() { resB <- e.postAs(ctxB, "dev_b", id) }()
	eventually(t, 2*time.Second, "waiter B joins active recall flight", func() bool {
		e.h.recalls.mu.Lock()
		defer e.h.recalls.mu.Unlock()
		f := e.h.recalls.busy[id]
		return f != nil && f.waiters == 2
	})

	// Cancel leader A only: flight must NOT be canceled while B is live.
	cancelA()
	select {
	case <-resA:
	case <-time.After(2 * time.Second):
		t.Fatal("leader A did not exit on cancel")
	}
	select {
	case <-firstCanceled:
		close(allowFirstExit)
		t.Fatal("flight canceled while waiter B was still live")
	default:
	}

	// Now cancel waiter B: all callers are gone so flight MUST cancel.
	cancelB()
	select {
	case <-resB:
	case <-time.After(2 * time.Second):
		t.Fatal("waiter B did not exit on cancel")
	}
	select {
	case <-firstCanceled:
	case <-time.After(2 * time.Second):
		close(allowFirstExit)
		t.Fatal("flight was not canceled after all callers canceled")
	}

	// Start a fresh caller C while the canceled flight is still unwinding.
	resC := make(chan *httptest.ResponseRecorder, 1)
	go func() { resC <- e.postAs(context.Background(), "dev_c", id) }()
	close(allowFirstExit)

	select {
	case rec := <-resC:
		if rec.Code != http.StatusOK || bodyOf(t, rec)["ok"] != true {
			t.Fatalf("caller C got %d %s, want 200 ok after canceled flight unwound", rec.Code, rec.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("caller C timed out")
	}
	if maxInside.Load() != 1 {
		t.Fatalf("max concurrent connector recalls = %d, want 1", maxInside.Load())
	}
	if e.recalledAt(id) == nil {
		t.Fatal("row not marked recalled after caller C succeeded")
	}
}

func TestRapidRecallRouteLeaderAndWaiterCancellation(t *testing.T) {
	needsLarkModule(t)
	e := newRecallEnv(t)
	aud := newAuditingStore()
	e.h.store = auditedLedger{e.st, aud}
	e.h.routes()

	rapid.Check(t, func(rt *rapid.T) {
		aud.take()
		id := e.send(0)
		n := rapid.IntRange(2, 4).Draw(rt, "callers")
		cancelMask := make([]bool, n)
		for i := range cancelMask {
			cancelMask[i] = rapid.Bool().Draw(rt, "cancel")
		}
		// Keep at least one live caller in most draws and test all-cancel too.
		anyLive := false
		for _, c := range cancelMask {
			if !c {
				anyLive = true
			}
		}

		var inside, maxInside, flightCanceled atomic.Int32
		started := make(chan struct{}, 1)
		flightDone := make(chan struct{})
		release := make(chan struct{})
		e.c.recall = func(ctx context.Context, _ connector.SentMessage) error {
			defer close(flightDone)
			cur := inside.Add(1)
			defer inside.Add(-1)
			for m := maxInside.Load(); cur > m && !maxInside.CompareAndSwap(m, cur); m = maxInside.Load() {
			}
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				flightCanceled.Store(1)
				return ctx.Err()
			}
		}

		ctxs := make([]context.Context, n)
		cancels := make([]context.CancelFunc, n)
		for i := range n {
			ctxs[i], cancels[i] = context.WithCancel(context.Background())
		}
		defer func() {
			for _, c := range cancels {
				c()
			}
		}()

		recs := make([]*httptest.ResponseRecorder, n)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			recs[0] = e.postAs(ctxs[0], "dev_0", id)
		}()
		<-started

		for i := 1; i < n; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				recs[idx] = e.postAs(ctxs[idx], "dev_w", id)
			}(i)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			e.h.recalls.mu.Lock()
			f := e.h.recalls.busy[id]
			ready := f != nil && f.waiters == n
			e.h.recalls.mu.Unlock()
			if ready {
				break
			}
			runtime.Gosched()
		}

		for i, doCancel := range cancelMask {
			if doCancel {
				cancels[i]()
			}
		}
		if anyLive {
			close(release)
		}
		wg.Wait()
		select {
		case <-flightDone:
		case <-time.After(2 * time.Second):
			close(release)
			rt.Fatalf("recall flight did not finish")
		}

		if !anyLive {
			if flightCanceled.Load() == 0 {
				close(release)
				rt.Fatalf("all callers canceled but connector recall was not canceled")
			}
			return
		}
		if flightCanceled.Load() != 0 {
			rt.Fatalf("live caller existed (cancelMask=%v) but shared recall context was canceled", cancelMask)
		}
		for i, canceled := range cancelMask {
			if !canceled && (recs[i] == nil || recs[i].Code != http.StatusOK) {
				rt.Fatalf("live caller %d got %d, want 200 (cancelMask=%v)", i, recs[i].Code, cancelMask)
			}
		}
		if maxInside.Load() > 1 {
			rt.Fatalf("maxInside=%d, want <= 1", maxInside.Load())
		}
		if e.recalledAt(id) == nil {
			rt.Fatalf("row %d not marked recalled", id)
		}
		if rows := aud.take(); len(rows) != 1 || rows[0].Action != auditConnectorRecall {
			rt.Fatalf("audit rows=%+v, want 1 %s", rows, auditConnectorRecall)
		}
	})
}
