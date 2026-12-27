package startreceipt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestResumeReceiptReplaysWithoutAnotherWake(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	request := func(session string) json.RawMessage {
		raw, err := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": session, "resume_automatic": true})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var wakes atomic.Int32
	dispatch := func(json.RawMessage) (any, error) {
		wakes.Add(1)
		return map[string]any{"session": proto.Session{SessionID: "uuid"}}, nil
	}
	first := &Store{}
	if _, err := first.Resume(ctx, dir, request("placeholder"), dispatch); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the first RPC ran and saved its result, but its reply was lost
		got, err := (&Store{}).Resume(ctx, dir, request("placeholder"), dispatch)
		raw, _ := json.Marshal(got)
		var result struct{ Session proto.Session }
		if err != nil || json.Unmarshal(raw, &result) != nil || result.Session.SessionID != "uuid" || wakes.Load() != 1 {
			t.Fatalf("wake replay: %s, calls=%d, error=%v", raw, wakes.Load(), err)
		}
	}
	if _, err := (&Store{}).Resume(ctx, dir, request("other-session"), dispatch); err == nil || wakes.Load() != 1 {
		t.Fatalf("replayed the same key on another target: calls=%d, error=%v", wakes.Load(), err)
	}
	// An ordinary start with the same raw key has its own independent receipt.
	replay, complete, err := (&Store{}).Begin(ctx, dir, key)
	if err != nil || replay != nil || complete == nil {
		t.Fatalf("resume polluted ordinary start receipts: %s, %v", replay, err)
	}
}

func TestResumeReceiptTakesOverPreparedWakeOnce(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	// The first node exited immediately after persisting its reservation.
	_, first, err := (&Store{}).beginFor(ctx, dir, key, "placeholder")
	if err != nil || first == nil {
		t.Fatalf("reserve: %v", err)
	}
	request := func(target string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": target, "resume_automatic": true})
		return raw
	}
	wakes := 0
	dispatch := func(json.RawMessage) (any, error) {
		wakes++
		return map[string]any{"session": proto.Session{SessionID: "placeholder"}}, nil
	}
	if _, err := (&Store{}).Resume(ctx, dir, request("other"), dispatch); err == nil || wakes != 0 {
		t.Fatalf("mismatched takeover: wakes=%d, err=%v", wakes, err)
	}
	for range 2 {
		got, err := (&Store{}).Resume(ctx, dir, request("placeholder"), dispatch)
		if err != nil || got == nil || wakes != 1 {
			t.Fatalf("prepared replay: result=%v, wakes=%d, err=%v", got, wakes, err)
		}
	}
}

func TestResumeReceiptCompetingNodesConsumePreparedOnce(t *testing.T) {
	const childKey = "PERSONA_TEST_RESUME_KEY"
	if key := os.Getenv(childKey); key != "" {
		competeForPreparedResume(t, key)
		return
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	_, claim, err := (&Store{}).beginFor(ctx, dir, key, "placeholder")
	if err != nil || claim == nil {
		t.Fatalf("prepare: %v", err)
	}
	claim.release()

	// Hold the real dispatch lock until both processes have read the same
	// prepared receipt. Each must recheck ownership when it gets the lock.
	release, err := link.LockFile(filepath.Join(dir, DirName, resumeDispatchLock), true)
	if err != nil {
		t.Fatal(err)
	}
	unlock := sync.OnceFunc(release)
	defer unlock()
	const nodes = 2
	results := make(chan error, nodes)
	for range nodes {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestResumeReceiptCompetingNodesConsumePreparedOnce$")
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), childKey+"="+string(key))
		go func() {
			output, err := cmd.CombinedOutput()
			if err != nil {
				err = fmt.Errorf("%w: %s", err, output)
			}
			results <- err
		}()
	}
	for {
		if ready, _ := filepath.Glob(filepath.Join(dir, "ready-*")); len(ready) == nodes {
			break
		}
		select {
		case err := <-results:
			t.Fatalf("resume process exited before the lock was released: %v", err)
		case <-ctx.Done():
			t.Fatal("both processes did not reach the dispatch lock")
		case <-time.After(5 * time.Millisecond):
		}
	}
	unlock()
	for range nodes {
		if err := <-results; err != nil {
			t.Errorf("resume child: %v", err)
		}
	}
	if calls, err := filepath.Glob(filepath.Join(dir, "dispatch-*")); err != nil || len(calls) != 1 {
		t.Fatalf("dispatcher calls = %v, want one: %v", calls, err)
	}
}

func competeForPreparedResume(t *testing.T, key string) {
	record := func(pattern string) error {
		f, err := os.CreateTemp(".", pattern)
		if err != nil {
			return err
		}
		return f.Close()
	}
	store := &Store{}
	raw, _ := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": "placeholder", "resume_automatic": true})
	done := make(chan error, 1)
	go func() {
		_, err := store.Resume(t.Context(), ".", raw, func(json.RawMessage) (any, error) {
			return map[string]any{"session": proto.Session{SessionID: "placeholder"}}, record("dispatch-*")
		})
		done <- err
	}()
	for {
		store.mu.Lock()
		prepared := store.running[resumePrefix+key] != nil
		store.mu.Unlock()
		if prepared {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("resume returned before the parent released the lock: %v", err)
		case <-time.After(time.Millisecond):
		}
	}
	if err := record("ready-*"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		if refusal, ok := errors.AsType[*rpc.Error](err); !ok || refusal.Code != proto.CodeStartOutcomeUnknown {
			t.Fatalf("contending resume: %v", err)
		}
	}
}

func TestResumeReceiptLeavesInterruptedExecutionUnknown(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	raw, _ := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": "placeholder", "resume_automatic": true})
	wakes := 0
	for range 2 {
		_, err := (&Store{}).Resume(ctx, dir, raw, func(json.RawMessage) (any, error) {
			wakes++
			return nil, context.Canceled // the wake ran but no result reached the node
		})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeStartOutcomeUnknown || wakes != 1 {
			t.Fatalf("interrupted dispatch: wakes=%d, err=%v", wakes, err)
		}
	}
}

func TestResumeReceiptNeverTakesOverUnprovenReservation(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, DirName), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, record := range []string{"", "{}", `{"resume_target":"placeholder"}`,
		`{"resume_target":"placeholder","resume_phase":"unknown"}`,
		`{"resume_target":"placeholder","resume_phase":"prepared","result":{}}`} {
		key := proto.NewStartIdempotencyKey(time.Now())
		if err := os.WriteFile(filepath.Join(dir, DirName, resumePrefix+string(key)), []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": "placeholder", "resume_automatic": true})
		_, err := (&Store{}).Resume(t.Context(), dir, raw, func(json.RawMessage) (any, error) {
			t.Fatalf("dispatched an ambiguous receipt %q", record)
			return nil, nil
		})
		if refusal, ok := errors.AsType[*rpc.Error](err); !ok || refusal.Code != proto.CodeStartOutcomeUnknown {
			t.Fatalf("receipt %q: %v", record, err)
		}
	}
}

func TestResumeReceiptReleasesOnlyConfirmedPreflightRefusals(t *testing.T) {
	for _, refusal := range []*rpc.Error{
		{Code: proto.CodeStaleRoute, Data: json.RawMessage(`{"delivered":"none"}`)},
		{Code: proto.MachineUnhealthy, Data: json.RawMessage(`{"delivered":"none"}`)},
		{Code: "runtime_busy", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)},
		{Code: "resume_not_allowed", Data: json.RawMessage(`{"delivered":"none","retryable":true}`)},
		{Code: "resume_not_allowed", Data: json.RawMessage(`{"delivered":"none"}`)},
	} {
		t.Run(refusal.Code+"/"+string(refusal.Data), func(t *testing.T) {
			dir := t.TempDir()
			key := proto.NewStartIdempotencyKey(time.Now())
			raw, _ := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": "placeholder", "resume_automatic": true})
			_, err := (&Store{}).Resume(t.Context(), dir, raw, func(json.RawMessage) (any, error) { return nil, refusal })
			if received, ok := errors.AsType[*rpc.Error](err); !ok || received.Code != refusal.Code {
				t.Fatalf("initial refusal = %v", err)
			}
			wakes := 0
			dispatch := func(json.RawMessage) (any, error) {
				wakes++
				return map[string]any{"session": proto.Session{SessionID: "placeholder"}}, nil
			}
			other, _ := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": "other", "resume_automatic": true})
			_, err = (&Store{}).Resume(t.Context(), dir, other, dispatch)
			if conflict, ok := errors.AsType[*rpc.Error](err); !ok || conflict.Code != "invalid_params" || wakes != 0 {
				t.Fatalf("refused resume changed target: wakes=%d, err=%v", wakes, err)
			}
			_, err = (&Store{}).Resume(t.Context(), dir, raw, dispatch)
			permanent := refusal.Code == "resume_not_allowed" && string(refusal.Data) == `{"delivered":"none"}`
			if permanent && (wakes != 0 || err == nil) || !permanent && (wakes != 1 || err != nil) {
				t.Fatalf("preflight replay: wakes=%d, err=%v", wakes, err)
			}
		})
	}
}

func TestResumeNilLaunchDoesNotWedgeReceiptFinishAndStatusNilGuards(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	raw, _ := json.Marshal(map[string]any{"resume_key": key, "resume_session_id": "s1", "resume_automatic": true})

	// Nil launch must fail before persisting resumeDispatching so a later valid call succeeds.
	if _, err := (&Store{}).Resume(ctx, dir, raw, nil); err == nil {
		t.Fatal("Resume(nil launch) returned nil error")
	}
	wakes := 0
	got, err := (&Store{}).Resume(ctx, dir, raw, func(json.RawMessage) (any, error) {
		wakes++
		return map[string]any{"session": proto.Session{SessionID: "s1"}}, nil
	})
	if err != nil || got == nil || wakes != 1 {
		t.Fatalf("Resume after nil-launch rejection failed: got=%v wakes=%d err=%v", got, wakes, err)
	}

	// Finish with nil logf must still convert save failure into UnknownOutcome without panicking.
	var out any = "ok"
	var callErr error
	Finish(func(any, *error) error { return errors.New("disk full") }, &out, &callErr, nil)
	if out != nil {
		t.Fatalf("Finish did not clear out on save failure: %v", out)
	}
	if re, ok := errors.AsType[*rpc.Error](callErr); !ok || re.Code != proto.CodeStartOutcomeUnknown {
		t.Fatalf("Finish error = %v, want UnknownOutcome", callErr)
	}
	Finish(nil, &out, &callErr, nil)

	// Status with nil opened callback must not panic.
	unknownKey := proto.NewStartIdempotencyKey(time.Now())
	st, err := (&Store{}).Status(ctx, dir, unknownKey, nil)
	if err != nil || st.State != proto.StartStatusUnknown {
		t.Fatalf("Status(nil opened) = (%+v, %v), want unknown", st, err)
	}

	// Nil Store receiver must return errors rather than panicking.
	var nilStore *Store
	if _, _, err := nilStore.Begin(ctx, dir, unknownKey); err == nil {
		t.Fatal("nil Store.Begin returned nil error")
	}
	if _, err := nilStore.Resume(ctx, dir, raw, func(json.RawMessage) (any, error) { return nil, nil }); err == nil {
		t.Fatal("nil Store.Resume returned nil error")
	}
	if _, err := nilStore.Status(ctx, dir, unknownKey, nil); err == nil {
		t.Fatal("nil Store.Status returned nil error")
	}
}
