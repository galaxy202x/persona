package channelpace_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAdmissionNodeRecovery(t *testing.T) {
	for _, code := range []string{"node_restarting", "machine_offline", "busy"} {
		t.Run(code, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var recovery channelpace.Recovery
				loop := recovery.NewDeliveryLoop()
				run := channel.Run{MachineID: "worker", SessionID: "conversation", MsgIDs: []string{"input"}, Started: time.Now()}
				attempts := 0
				deliver := func(context.Context) error {
					loop.Watch(run.MachineID)
					return (channelpace.DispatchState{}).DispatchSend(run, false, func() error {
						attempts++
						if attempts == 1 {
							return &rpc.Error{Code: code}
						}
						return nil
					}, nil, nil)
				}
				prev := make(chan struct{})
				done := make(chan struct{})
				go func() {
					defer close(done)
					loop.Run(t.Context(), prev, deliver, nil, func(err error) {
						if _, ok := errors.AsType[*channelpace.Retry](err); !ok {
							t.Errorf("terminal failure: %v", err)
						}
					})
				}()
				synctest.Wait()
				if attempts != 0 {
					t.Fatal("overtook predecessor")
				}
				close(prev)
				synctest.Wait()
				recovery.NodeRecovered("other")
				synctest.Wait()
				if attempts != 1 {
					t.Fatalf("attempts before recovery = %d", attempts)
				}
				recovery.NodeRecovered("worker")
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("matching reconnect did not interrupt backoff")
				}
				if attempts != 2 || time.Since(run.Started) != 0 {
					t.Fatalf("attempts = %d, elapsed = %v", attempts, time.Since(run.Started))
				}
			})
		})
	}
}

func TestAdmissionUncertainCheckpointOnlyReadsEcho(t *testing.T) {
	run := channel.Run{SessionID: "conversation", MsgIDs: []string{"input"}, Started: time.Now()}
	var checkpoint []byte
	var saved struct {
		CheckSince    time.Time `json:"check_since,omitzero"`
		RenewStart    bool      `json:"renew_start,omitempty"`
		LeaseIssuedAt time.Time `json:"lease_issued_at,omitzero"`
	}
	save := func(state channelpace.DispatchState) error {
		var err error
		saved.CheckSince, saved.RenewStart, saved.LeaseIssuedAt = state.Checkpoint()
		checkpoint, err = json.Marshal(saved)
		return err
	}
	sends, reads := 0, 0
	send := func() error {
		sends++
		return &rpc.Error{Code: "node_restarting", Data: []byte(`{"delivered":"unknown"}`)}
	}
	seen := func(p proto.SessionEchoParams) bool {
		if p.SessionID != "conversation" || p.ClientMsgID != "input" {
			t.Fatal("wrong echo key")
		}
		reads++
		return reads == 2
	}
	var state channelpace.DispatchState
	err := state.DispatchSend(run, false, send, save, seen)
	if _, ok := errors.AsType[*channelpace.Retry](err); !ok {
		t.Fatalf("expected pending lookup, got %v", err)
	}
	saved.CheckSince = time.Time{}
	if err := json.Unmarshal(checkpoint, &saved); err != nil {
		t.Fatal(err)
	}
	state = channelpace.RestoreDispatch(saved.CheckSince, saved.RenewStart, saved.LeaseIssuedAt)
	if err := state.DispatchSend(run, true, send, save, seen); err != nil || sends != 1 || reads != 2 {
		t.Fatalf("after restore: sends=%d reads=%d error=%v", sends, reads, err)
	}
}

func TestDispatchSendCallTimeoutStillCheckpointsOnParentCtx(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run := channel.Run{SessionID: "conversation", MsgIDs: []string{"input"}, Started: time.Now()}
		parentCtx := t.Context()
		callCtx, cancel := context.WithTimeout(parentCtx, 3*time.Minute)
		defer cancel()
		var persisted channelpace.DispatchState
		sends, reads := 0, 0
		send := func() error {
			sends++
			<-callCtx.Done()
			return callCtx.Err()
		}
		save := func(next channelpace.DispatchState) error {
			if callCtx.Err() == nil {
				t.Fatal("expected callCtx to be expired")
			}
			saveCtx, saveCancel := context.WithTimeout(parentCtx, 10*time.Second)
			defer saveCancel()
			if saveCtx.Err() != nil {
				return saveCtx.Err()
			}
			persisted = next
			return nil
		}
		seen := func(proto.SessionEchoParams) bool {
			probeCtx, probeCancel := context.WithTimeout(parentCtx, 10*time.Second)
			defer probeCancel()
			if probeCtx.Err() != nil {
				t.Fatalf("probeCtx expired: %v", probeCtx.Err())
			}
			reads++
			return reads == 2
		}
		err := (channelpace.DispatchState{}).DispatchSend(run, false, send, save, seen)
		if _, ok := errors.AsType[*channelpace.Retry](err); !ok {
			t.Fatalf("expected retry after timeout checkpoint, got %v", err)
		}
		checkSince, _, _ := persisted.Checkpoint()
		if checkSince.IsZero() {
			t.Fatal("check_since was not persisted after call timeout")
		}
		// Retry using the persisted state must only probe echo and never call send again.
		if err := persisted.DispatchSend(run, true, send, save, seen); err != nil || sends != 1 || reads != 2 {
			t.Fatalf("retry after timeout: err=%v sends=%d reads=%d", err, sends, reads)
		}
	})
}

func TestAdmissionStartRenewsOnlyDefiniteRefusal(t *testing.T) {
	var state channelpace.DispatchState
	saves, leases := 0, 0
	save := func(next channelpace.DispatchState) error { state = next; saves++; return nil }
	renew := func() (bool, error) { leases++; return true, nil }
	lang := func() i18n.Lang { return i18n.En }
	start := func() (proto.Session, error) { return proto.Session{}, &rpc.Error{Code: "machine_offline"} }
	_, err := state.DispatchStart(time.Now(), true, false, renew, start, save, lang)
	_, renewStart, _ := state.Checkpoint()
	if _, ok := errors.AsType[*channelpace.Retry](err); !ok || !renewStart {
		t.Fatalf("lost refusal: %v", err)
	}
	// After definite refusal, the next attempt renews the lease first.
	// When that start is in doubt with a valid epoch, it retries the SAME lease without renewing.
	_, err = state.DispatchStart(time.Now(), true, true, renew, func() (proto.Session, error) {
		if _, renew, issued := state.Checkpoint(); renew || issued.IsZero() || saves != 2 || leases != 1 {
			t.Fatal("replacement lease was not committed first")
		}
		return proto.Session{}, rpc.ErrDropped
	}, save, lang)
	_, renewAfter, _ := state.Checkpoint()
	if _, ok := errors.AsType[*channelpace.Retry](err); !ok || renewAfter || leases != 1 {
		t.Fatalf("in-doubt start with epoch must retry same lease without renewing: err=%v renew=%v leases=%d", err, renewAfter, leases)
	}
	// Subsequent retry on the same lease retrieves the cached receipt.
	sess, err := state.DispatchStart(time.Now(), true, true, renew, func() (proto.Session, error) {
		return proto.Session{SessionID: "sess-1", MachineID: "worker"}, nil
	}, save, lang)
	if err != nil || sess.SessionID != "sess-1" || leases != 1 {
		t.Fatalf("lease receipt retrieval failed: sess=%+v err=%v leases=%d", sess, err, leases)
	}
}

func TestAdmissionStartInDoubtTerminals(t *testing.T) {
	lang := func() i18n.Lang { return i18n.En }
	save := func(channelpace.DispatchState) error { return nil }
	renew := func() (bool, error) { t.Fatal("must not renew lease"); return false, nil }

	// 1. Expired epoch (CodeChannelStartEpoch) terminates immediately with Unconfirmed.
	_, err := (channelpace.DispatchState{}).DispatchStart(time.Now(), true, false, renew, func() (proto.Session, error) {
		return proto.Session{}, &rpc.Error{Code: assistantwire.CodeChannelStartEpoch}
	}, save, lang)
	if !errors.Is(err, channelpace.Unconfirmed{}) {
		t.Fatalf("expired epoch err=%v, want Unconfirmed", err)
	}

	// 2. Legacy node without epoch terminates immediately with Unconfirmed on DeliveryInDoubt.
	_, err = (channelpace.DispatchState{}).DispatchStart(time.Now(), false, false, renew, func() (proto.Session, error) {
		return proto.Session{}, rpc.ErrDropped
	}, save, lang)
	if !errors.Is(err, channelpace.Unconfirmed{}) {
		t.Fatalf("no-epoch in-doubt err=%v, want Unconfirmed", err)
	}

	// 3. Past channel.QueuedMost terminates with Unconfirmed even with epoch.
	_, err = (channelpace.DispatchState{}).DispatchStart(time.Now().Add(-channel.QueuedMost-time.Second), true, true, renew, func() (proto.Session, error) {
		return proto.Session{}, rpc.ErrDropped
	}, save, lang)
	if !errors.Is(err, channelpace.Unconfirmed{}) {
		t.Fatalf("expired QueuedMost err=%v, want Unconfirmed", err)
	}

	// 4. Replay of in-flight start encountering transient offline keeps renewStart=false.
	var state channelpace.DispatchState
	_, err = state.DispatchStart(time.Now(), true, true, renew, func() (proto.Session, error) {
		return proto.Session{}, &rpc.Error{Code: "machine_offline"}
	}, func(next channelpace.DispatchState) error {
		state = next
		t.Fatal("in-flight replay must not save renewStart=true")
		return nil
	}, lang)
	_, renewStart, _ := state.Checkpoint()
	if _, ok := errors.AsType[*channelpace.Retry](err); !ok || renewStart {
		t.Fatalf("in-flight transient err=%v renewStart=%v, want Retry and renewStart=false", err, renewStart)
	}
}

func TestDispatchStartLeaseAndWaitWindows(t *testing.T) {
	lang := func() i18n.Lang { return i18n.En }
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	now := t0
	clock := func() time.Time { return now }

	// 1. AdoptLease stamps lease_issued_at before prepare and persists via omitzero JSON.
	var cp struct {
		CheckSince    time.Time `json:"check_since,omitzero"`
		RenewStart    bool      `json:"renew_start,omitempty"`
		LeaseIssuedAt time.Time `json:"lease_issued_at,omitzero"`
	}
	zeroRaw, err := json.Marshal(cp)
	if err != nil || string(zeroRaw) != "{}" {
		t.Fatalf("zero checkpoint json = %s err=%v, want {}", zeroRaw, err)
	}
	var observedBefore time.Time
	if err := channelpace.AdoptLease(&cp.LeaseIssuedAt, func() error {
		observedBefore = time.Now().UTC()
		return nil
	}); err != nil || cp.LeaseIssuedAt.IsZero() || cp.LeaseIssuedAt.After(observedBefore) {
		t.Fatalf("AdoptLease issued=%v observed=%v err=%v", cp.LeaseIssuedAt, observedBefore, err)
	}
	raw, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	cp.LeaseIssuedAt = time.Time{}
	if err := json.Unmarshal(raw, &cp); err != nil || cp.LeaseIssuedAt.IsZero() {
		t.Fatalf("lease_issued_at reload failed: cp=%+v raw=%s err=%v", cp, raw, err)
	}

	// 2. Renew at t=11m (<15m) stamps lease_issued_at BEFORE RPC, upgrades hasEpoch false->true,
	//    allows in-flight recovery past 15m (at t=16m, 5m < 10m lease window) without renewing,
	//    and refuses pre-check at t=21m (>= 10m lease window) with zero starts.
	var persisted channelpace.DispatchState
	save := func(next channelpace.DispatchState) error { persisted = next; return nil }
	now = t0.Add(11 * time.Minute)
	renews, starts := 0, 0
	state := channelpace.RestoreDispatch(time.Time{}, true, t0).WithClock(clock)
	_, err = state.DispatchStart(t0, false, true, func() (bool, error) {
		renews++
		now = now.Add(30 * time.Second) // RPC takes 30s; lease_issued_at must stay pre-RPC (11m).
		return true, nil
	}, func() (proto.Session, error) {
		starts++
		return proto.Session{}, rpc.ErrDropped
	}, save, lang)
	_, renewAfter, issued := persisted.Checkpoint()
	if _, ok := errors.AsType[*channelpace.Retry](err); !ok || renewAfter || !issued.Equal(t0.Add(11*time.Minute)) || renews != 1 || starts != 1 {
		t.Fatalf("renew+in-doubt: err=%v renew=%v issued=%v renews=%d starts=%d", err, renewAfter, issued, renews, starts)
	}
	// Cross 15m overall wait (t=16m, 5m into 10m lease): transient refusal retries same lease without renewing.
	now = t0.Add(16 * time.Minute)
	reloaded := channelpace.RestoreDispatch(persisted.Checkpoint()).WithClock(clock)
	_, err = reloaded.DispatchStart(t0, true, true, func() (bool, error) {
		t.Fatal("must not renew an in-flight lease past 15m")
		return false, nil
	}, func() (proto.Session, error) {
		starts++
		return proto.Session{}, &rpc.Error{Code: "machine_offline"}
	}, func(channelpace.DispatchState) error {
		t.Fatal("in-flight transient refusal must not flip renewStart")
		return nil
	}, lang)
	if _, ok := errors.AsType[*channelpace.Retry](err); !ok || starts != 2 {
		t.Fatalf("in-flight past 15m within 10m: err=%v starts=%d", err, starts)
	}
	// Still at t=16m10s: retrieves cached receipt on same lease.
	now = t0.Add(16*time.Minute + 10*time.Second)
	sess, err := reloaded.DispatchStart(t0, true, true, func() (bool, error) {
		t.Fatal("must not renew when retrieving cached receipt")
		return false, nil
	}, func() (proto.Session, error) {
		starts++
		return proto.Session{SessionID: "sess-cached", MachineID: "worker"}, nil
	}, save, lang)
	if err != nil || sess.SessionID != "sess-cached" || starts != 3 {
		t.Fatalf("cached receipt past 15m: sess=%+v err=%v starts=%d", sess, err, starts)
	}
	// At t=21m (10m >= channel.QueuedMost from 11m lease): pre-check returns Unconfirmed with 0 starts.
	now = t0.Add(21 * time.Minute)
	expiredStarts := 0
	_, err = reloaded.DispatchStart(t0, true, true, func() (bool, error) {
		t.Fatal("expired in-flight lease must not renew")
		return false, nil
	}, func() (proto.Session, error) {
		expiredStarts++
		return proto.Session{}, nil
	}, save, lang)
	if !errors.Is(err, channelpace.Unconfirmed{}) || expiredStarts != 0 {
		t.Fatalf("expired 10m lease pre-check: err=%v starts=%d, want Unconfirmed/0", err, expiredStarts)
	}

	// 3. Renewal pre-check at t=15m rejects before calling renew or start.
	now = t0.Add(15 * time.Minute)
	rCalls, sCalls := 0, 0
	_, err = channelpace.RestoreDispatch(time.Time{}, true, t0).WithClock(clock).DispatchStart(t0, true, true,
		func() (bool, error) { rCalls++; return true, nil },
		func() (proto.Session, error) { sCalls++; return proto.Session{}, nil },
		save, lang)
	if err == nil || rCalls != 0 || sCalls != 0 {
		t.Fatalf("15m renewal pre-check: err=%v renews=%d starts=%d", err, rCalls, sCalls)
	}

	// 4. Save failure during renewal aborts with zero start calls.
	now = t0.Add(2 * time.Minute)
	saveErr := errors.New("checkpoint write failed")
	sCalls = 0
	_, err = channelpace.RestoreDispatch(time.Time{}, true, t0).WithClock(clock).DispatchStart(t0, true, true,
		func() (bool, error) { return true, nil },
		func() (proto.Session, error) { sCalls++; return proto.Session{}, nil },
		func(channelpace.DispatchState) error { return saveErr }, lang)
	if !errors.Is(err, saveErr) || sCalls != 0 {
		t.Fatalf("save failure during renew: err=%v starts=%d, want saveErr/0", err, sCalls)
	}

	// 5. Legacy checkpoint (zero lease_issued_at) falls back to started; both-zero expires immediately.
	now = t0.Add(channel.QueuedMost)
	sCalls = 0
	_, err = channelpace.RestoreDispatch(time.Time{}, false, time.Time{}).WithClock(clock).DispatchStart(t0, true, true,
		func() (bool, error) { t.Fatal("no renew"); return false, nil },
		func() (proto.Session, error) { sCalls++; return proto.Session{}, nil },
		save, lang)
	if !errors.Is(err, channelpace.Unconfirmed{}) || sCalls != 0 {
		t.Fatalf("legacy fallback at 10m: err=%v starts=%d", err, sCalls)
	}
	rCalls, sCalls = 0, 0
	_, err = channelpace.RestoreDispatch(time.Time{}, false, time.Time{}).WithClock(clock).DispatchStart(time.Time{}, true, true,
		func() (bool, error) { rCalls++; return true, nil },
		func() (proto.Session, error) { sCalls++; return proto.Session{}, nil },
		save, lang)
	if !errors.Is(err, channelpace.Unconfirmed{}) || rCalls != 0 || sCalls != 0 {
		t.Fatalf("both-zero in-flight: err=%v renews=%d starts=%d", err, rCalls, sCalls)
	}
	_, err = channelpace.RestoreDispatch(time.Time{}, true, time.Time{}).WithClock(clock).DispatchStart(time.Time{}, true, true,
		func() (bool, error) { rCalls++; return true, nil },
		func() (proto.Session, error) { sCalls++; return proto.Session{}, nil },
		save, lang)
	if err == nil || rCalls != 0 || sCalls != 0 {
		t.Fatalf("both-zero renew: err=%v renews=%d starts=%d", err, rCalls, sCalls)
	}
}

func TestDispatchSendReplayPreCheckAndPostCheckOrder(t *testing.T) {
	run := channel.Run{SessionID: "conversation", MsgIDs: []string{"input"}, Started: time.Now()}

	// 1. Replay pre-check hit: confirms delivery without sending (sends==0, reads==1).
	sends, reads := 0, 0
	err := (channelpace.DispatchState{}).DispatchSend(run, true,
		func() error { sends++; return nil },
		func(channelpace.DispatchState) error { t.Fatal("unexpected save"); return nil },
		func(p proto.SessionEchoParams) bool {
			reads++
			return p.SessionID == "conversation" && p.ClientMsgID == "input"
		})
	if err != nil || sends != 0 || reads != 1 {
		t.Fatalf("replay pre-check hit: err=%v sends=%d reads=%d, want nil/0/1", err, sends, reads)
	}

	// 2. Replay pre-check miss + refusal + post-check hit (sends==1, reads==2).
	sends, reads = 0, 0
	err = (channelpace.DispatchState{}).DispatchSend(run, true,
		func() error { sends++; return &rpc.Error{Code: "client_msg_id_reused"} },
		func(channelpace.DispatchState) error { t.Fatal("unexpected save on refusal"); return nil },
		func(proto.SessionEchoParams) bool { reads++; return reads == 2 })
	if err != nil || sends != 1 || reads != 2 {
		t.Fatalf("replay post-check refusal hit: err=%v sends=%d reads=%d, want nil/1/2", err, sends, reads)
	}

	// 3. Replay pre-check miss + DeliveryInDoubt persists check_since BEFORE post-check (both hit and miss).
	for _, postHit := range []bool{true, false} {
		var events []string
		var savedSince time.Time
		sends, reads = 0, 0
		err = (channelpace.DispatchState{}).DispatchSend(run, true,
			func() error {
				sends++
				events = append(events, "send")
				return context.DeadlineExceeded
			},
			func(next channelpace.DispatchState) error {
				savedSince, _, _ = next.Checkpoint()
				if savedSince.IsZero() {
					t.Fatal("save called with zero check_since")
				}
				events = append(events, "save")
				return nil
			},
			func(proto.SessionEchoParams) bool {
				reads++
				events = append(events, "seen")
				return postHit && reads == 2
			})
		wantOrder := []string{"seen", "send", "save", "seen"}
		if !slices.Equal(events, wantOrder) || sends != 1 || reads != 2 || savedSince.IsZero() {
			t.Fatalf("postHit=%v: events=%v sends=%d reads=%d savedSince=%v", postHit, events, sends, reads, savedSince)
		}
		if postHit && err != nil {
			t.Fatalf("postHit=true err=%v, want nil", err)
		}
		if !postHit {
			if _, ok := errors.AsType[*channelpace.Retry](err); !ok {
				t.Fatalf("postHit=false err=%v, want Retry", err)
			}
		}
	}
}

func TestRetryPreparationAndObserveSince(t *testing.T) {
	var observed time.Time
	since := channelpace.ObserveSince(&observed, time.Time{})
	if since.IsZero() || !since.Equal(observed) {
		t.Fatalf("zero accepted_at did not fall back to first observation: since=%v observed=%v", since, observed)
	}
	for _, err := range []error{
		context.DeadlineExceeded,
		io.EOF,
		&rpc.Error{Code: "node_restarting"},
		&rpc.Error{Code: "machine_offline"},
	} {
		got := channelpace.RetryPreparation(err, since)
		if _, ok := errors.AsType[*channelpace.Retry](got); !ok {
			t.Errorf("RetryPreparation(%v) = %v, want Retry", err, got)
		}
	}
	if got := channelpace.RetryPreparation(context.Canceled, since); !errors.Is(got, context.Canceled) {
		t.Errorf("RetryPreparation(Canceled) = %v, want Canceled", got)
	}
	if _, ok := errors.AsType[*channelpace.Retry](channelpace.RetryPreparation(context.Canceled, since)); ok {
		t.Error("RetryPreparation must not wrap context.Canceled as Retry")
	}
}

func TestDeliveryLoopWakeDoesNotAdvanceBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var recovery channelpace.Recovery
		loop := recovery.NewDeliveryLoop()
		var times []time.Time
		start := time.Now()
		deliver := func(context.Context) error {
			loop.Watch("worker")
			times = append(times, time.Now())
			if len(times) < 3 {
				return errors.New("still warming")
			}
			return nil
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			loop.Run(t.Context(), nil, deliver, nil, func(error) {})
		}()
		synctest.Wait()
		if len(times) != 1 {
			t.Fatalf("attempt 1 count = %d", len(times))
		}
		// Wake via NodeRecovered after 1s; next wait must stay at 5s (not 10s).
		<-time.After(time.Second)
		recovery.NodeRecovered("alias", "worker")
		synctest.Wait()
		if len(times) != 2 {
			t.Fatalf("attempt 2 count = %d", len(times))
		}
		<-time.After(5 * time.Second)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatalf("backoff jumped past 5s after wake: elapsed=%v attempts=%d", time.Since(start), len(times))
		}
		if len(times) != 3 || times[2].Sub(times[1]) != 5*time.Second {
			t.Fatalf("wait after wake = %v, want 5s", times[2].Sub(times[1]))
		}
	})
}
